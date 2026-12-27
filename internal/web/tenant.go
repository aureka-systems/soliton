package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"bytes"

	"github.com/aureka-systems/soliton/internal/calendar"
	"github.com/aureka-systems/soliton/internal/content"
	"github.com/aureka-systems/soliton/internal/mail"
	"github.com/aureka-systems/soliton/internal/store"
)

// tenant bündelt alles, was zu genau einer Site gehört.
type tenant struct {
	base   string // Adresse für Links; leer: Hauptdomain
	store  *store.Store
	in     *Integrations
	feeds  *calendar.Feeds
	client *http.Client
	sender mail.Sender

	mu    sync.Mutex
	site  *content.Site
	mtime time.Time
}

func openTenant(s *content.Site, dataRoot, base string, sender func(dir string) mail.Sender) (*tenant, error) {
	dir := filepath.Join(dataRoot, s.Name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	in, err := LoadIntegrations(dir)
	if err != nil {
		return nil, err
	}
	st, err := store.Open(filepath.Join(dir, "soliton.db"))
	if err != nil {
		return nil, err
	}
	t := &tenant{base: base, store: st, in: in, site: s, client: calendar.Client(in.AllowPrivate), sender: sender(dir)}
	if fi, err := os.Stat(filepath.Join(s.Dir, "site.json")); err == nil {
		t.mtime = fi.ModTime()
	}
	t.feeds = calendar.NewFeeds(in.BusyCalendars, s.Location, t.client)
	return t, nil
}

// current liefert die Einstellungen und übernimmt Änderungen an site.json ohne
// Neustart. Ist die neue Fassung fehlerhaft, gilt die bisherige weiter.
func (t *tenant) current() *content.Site {
	t.mu.Lock()
	defer t.mu.Unlock()
	fi, err := os.Stat(filepath.Join(t.site.Dir, "site.json"))
	if err == nil && !fi.ModTime().Equal(t.mtime) {
		t.mtime = fi.ModTime()
		if s, err := content.Load(t.site.Dir); err != nil {
			slog.Error("Änderung nicht übernommen", "site", t.site.Name, "error", err)
		} else {
			t.site = s
		}
	}
	return t.site
}

func (t *tenant) link(s *content.Site, b *store.Booking, role string) string {
	base := t.base
	if base == "" {
		base = s.BaseURL()
	}
	return base + "/termin?t=" + t.in.token(b.ID, role)
}

var days = [...]string{"Sonntag", "Montag", "Dienstag", "Mittwoch", "Donnerstag", "Freitag", "Samstag"}
var months = [...]string{"", "Jänner", "Februar", "März", "April", "Mai", "Juni", "Juli", "August", "September", "Oktober", "November", "Dezember"}

func when(s *content.Site, b *store.Booking) string {
	a, e := b.Start.In(s.Location), b.End.In(s.Location)
	m := months[a.Month()]
	if s.Lang != "de-AT" && a.Month() == 1 {
		m = "Januar"
	}
	return fmt.Sprintf("%s, %d. %s %d, %s bis %s Uhr", days[a.Weekday()], a.Day(), m, a.Year(), a.Format("15:04"), e.Format("15:04"))
}

func location(s *content.Site, b *store.Booking) string {
	if s.Booking != nil {
		if v := s.Booking.Service(b.Service); v != nil && v.Location != "" {
			return v.Location
		}
	}
	return s.Contact.Address
}

func (t *tenant) event(s *content.Site, b *store.Booking, names bool) calendar.Event {
	sum := b.Title
	if names {
		sum += ": " + b.Name
	}
	return calendar.Event{ID: b.ID, Summary: sum, Location: location(s, b), Start: b.Start, End: b.End, Stamp: b.Updated,
		Tentative: b.Status == store.Pending, Cancelled: !b.Active(), Sequence: b.Sequence}
}

type webhookJob struct {
	URL  string          `json:"url"`
	ID   string          `json:"id"`
	Body json.RawMessage `json:"body"`
}

type apiBooking struct {
	ID       string    `json:"id"`
	Service  string    `json:"service"`
	Title    string    `json:"title"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
	Status   string    `json:"status"`
	Created  time.Time `json:"created"`
	Updated  time.Time `json:"updated"`
	Customer *customer `json:"customer,omitempty"`
}

type customer struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	Phone string `json:"phone"`
	Note  string `json:"note"`
}

func export(b *store.Booking, personal bool) apiBooking {
	a := apiBooking{ID: b.ID, Service: b.Service, Title: b.Title, Start: b.Start, End: b.End, Status: b.Status, Created: b.Created, Updated: b.Updated}
	if personal {
		a.Customer = &customer{b.Name, b.Email, b.Phone, b.Note}
	}
	return a
}

// jobs erzeugt alle Zustellungen zu einer Terminänderung. actor ist, wer sie
// ausgelöst hat ("gast", "inhaber" oder "api").
func (t *tenant) jobs(s *content.Site, b *store.Booking, actor string) []store.NewJob {
	guest := mail.Message{FromName: s.Brand.Name, To: b.Email, ReplyTo: s.Form.Recipient}
	owner := mail.Message{FromName: "Folio · " + s.Brand.Name, To: s.Form.Recipient, ReplyTo: b.Email}
	facts := b.Title + "\n" + when(s, b) + "\n"
	if l := location(s, b); l != "" {
		facts += l + "\n"
	}
	person := "Name: " + b.Name + "\nE-Mail: " + b.Email + "\n"
	if b.Phone != "" {
		person += "Telefon: " + b.Phone + "\n"
	}
	if b.Note != "" {
		person += "\nNachricht:\n" + b.Note + "\n"
	}
	bye := "\nFreundliche Grüße\n" + s.Brand.Name + "\n"
	hello := "Guten Tag " + b.Name + ",\n\n"
	manage := "\nTermin ansehen oder absagen:\n" + t.link(s, b, "gast") + "\n"
	ics, _ := calendar.Encode("", []calendar.Event{t.event(s, b, false)})

	switch b.Status {
	case store.Pending:
		guest.Subject = "Ihre Terminanfrage: " + when(s, b)
		guest.Text = hello + "Ihre Anfrage ist angekommen. Der Termin ist für Sie reserviert, aber noch nicht bestätigt.\n\n" + facts + manage + bye
		owner.Subject = "Neue Terminanfrage: " + when(s, b)
		owner.Text = facts + "\n" + person + "\nBestätigen oder ablehnen:\n" + t.link(s, b, "inhaber") + "\n"
	case store.Confirmed:
		guest.Subject = "Termin bestätigt: " + when(s, b)
		guest.Text = hello + "Ihr Termin ist bestätigt.\n\n" + facts + manage + bye
		guest.ICS = ics
		owner.Subject = "Termin gebucht: " + when(s, b)
		owner.Text = facts + "\n" + person + "\nTermin verwalten:\n" + t.link(s, b, "inhaber") + "\n"
		owner.ICS = ics
	case store.Declined:
		guest.Subject = "Terminanfrage: " + when(s, b)
		guest.Text = hello + "dieser Termin ist leider nicht möglich:\n\n" + facts + "\nSie können gerne eine andere Zeit wählen.\n" + bye
	case store.Cancelled:
		guest.Subject = "Termin abgesagt: " + when(s, b)
		guest.Text = hello + "dieser Termin wurde abgesagt:\n\n" + facts + bye
		owner.Subject = "Termin abgesagt: " + when(s, b)
		owner.Text = facts + "\n" + person
	}
	out := []store.NewJob{{Kind: "mail", Payload: guest}}
	// Wer selbst geklickt hat, braucht darüber keine Nachricht.
	if owner.Subject != "" && actor != "inhaber" {
		out = append(out, store.NewJob{Kind: "mail", Payload: owner})
	}
	if t.in.CalDAV != nil {
		out = append(out, store.NewJob{Kind: "caldav", Payload: b.ID})
	}
	name := map[string]string{store.Pending: "booking.requested", store.Confirmed: "booking.confirmed", store.Declined: "booking.declined", store.Cancelled: "booking.cancelled"}[b.Status]
	for _, w := range t.in.Webhooks {
		id := store.NewID()
		body, _ := json.Marshal(map[string]any{"id": id, "type": name, "site": s.Name, "actor": actor, "booking": export(b, w.PersonalData)})
		out = append(out, store.NewJob{Kind: "webhook", Payload: webhookJob{w.URL, id, body}})
	}
	return out
}

func (t *tenant) deliver(ctx context.Context, j store.Job) error {
	switch j.Kind {
	case "mail":
		var m mail.Message
		if err := json.Unmarshal(j.Payload, &m); err != nil {
			return err
		}
		return t.sender.Send(&m)
	case "caldav":
		// Es zählt der aktuelle Stand, nicht der beim Anlegen. Verspätete
		// Versuche überschreiben daher nie eine neuere Änderung.
		var id string
		if err := json.Unmarshal(j.Payload, &id); err != nil {
			return err
		}
		if t.in.CalDAV == nil {
			return nil
		}
		b, err := t.store.Get(id)
		if errors.Is(err, store.ErrNotFound) || err == nil && !b.Active() {
			return t.in.CalDAV.Delete(ctx, t.client, id)
		}
		if err != nil {
			return err
		}
		return t.in.CalDAV.Put(ctx, t.client, t.event(t.current(), b, t.in.CalendarNames))
	case "webhook":
		var w webhookJob
		if err := json.Unmarshal(j.Payload, &w); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, "POST", w.URL, bytes.NewReader(w.Body))
		if err != nil {
			return err
		}
		ts := fmt.Sprint(time.Now().Unix())
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Soliton-Delivery", w.ID)
		req.Header.Set("Soliton-Signature", "t="+ts+",v1="+sign(t.in.WebhookSecret, ts+"."+string(w.Body)))
		res, err := t.client.Do(req)
		if err != nil {
			var ue *url.Error
			if errors.As(err, &ue) { // Webhook-Adressen enthalten oft Schlüssel
				err = ue.Err
			}
			return err
		}
		defer res.Body.Close()
		io.Copy(io.Discard, io.LimitReader(res.Body, 1<<16))
		if res.StatusCode/100 != 2 {
			return fmt.Errorf("Webhook: HTTP %d", res.StatusCode)
		}
		return nil
	}
	return fmt.Errorf("unbekannte Zustellung %q", j.Kind)
}

func (t *tenant) work(ctx context.Context) {
	jobs, err := t.store.DueJobs(time.Now())
	if err != nil {
		slog.Error("Zustellungen lesen", "site", t.site.Name, "error", err)
		return
	}
	for _, j := range jobs {
		if ctx.Err() != nil {
			return
		}
		if err := t.deliver(ctx, j); err != nil {
			gaveUp, serr := t.store.JobFailed(j, time.Now(), err)
			level := slog.LevelWarn
			if gaveUp {
				level = slog.LevelError
			}
			slog.Log(ctx, level, "Zustellung fehlgeschlagen", "site", t.site.Name, "kind", j.Kind, "job", j.ID, "attempt", j.Attempts+1, "gave_up", gaveUp, "error", errors.Join(err, serr))
			continue
		}
		if err := t.store.JobDone(j.ID); err != nil {
			slog.Error("Zustellung abschließen", "site", t.site.Name, "job", j.ID, "error", err)
		}
	}
}

func (t *tenant) run(ctx context.Context) {
	refresh := func() {
		if err := t.feeds.Refresh(ctx, time.Now()); err != nil {
			slog.Warn("Kalender nicht gelesen", "site", t.site.Name, "error", err)
		}
	}
	purge := func() {
		s := t.current()
		bd := 90
		if s.Booking != nil {
			bd = s.Booking.RetentionDays
		}
		if err := t.store.Purge(time.Now(), s.Form.RetentionDays, bd); err != nil {
			slog.Error("Löschfristen", "site", s.Name, "error", err)
		}
	}
	purge()
	go func() { // eigener Takt: ein langsamer Mailserver darf den Kalenderabgleich nicht aufhalten
		refresh()
		tick := time.NewTicker(5 * time.Minute)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				refresh()
			}
		}
	}()
	tick, daily := time.NewTicker(2*time.Second), time.NewTicker(6*time.Hour)
	defer tick.Stop()
	defer daily.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			t.work(ctx)
		case <-daily.C:
			purge()
		}
	}
}

func clean(v string, limit int, multiline bool) (string, bool) {
	v = strings.TrimSpace(strings.ReplaceAll(v, "\r\n", "\n"))
	v = strings.Map(func(r rune) rune {
		if r == '\n' && multiline {
			return r
		}
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, v)
	return v, len([]rune(v)) <= limit
}
