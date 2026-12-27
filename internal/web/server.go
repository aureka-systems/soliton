// Package web ist der einzige laufende Dienst: Kontaktformular, Termine und
// Schnittstellen. Die Seiten selbst liefert Caddy statisch aus und bleiben
// auch dann erreichbar, wenn dieser Dienst steht.
package web

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aureka-systems/soliton/internal/booking"
	"github.com/aureka-systems/soliton/internal/calendar"
	"github.com/aureka-systems/soliton/internal/content"
	"github.com/aureka-systems/soliton/internal/mail"
	"github.com/aureka-systems/soliton/internal/store"
)

const maxOpenPerEmail = 3

//go:embed manage.html
var manageHTML string
var manageTpl = template.Must(template.New("").Parse(manageHTML))

type Options struct {
	DataRoot string
	DevBase  string // gesetzt: eine einzige Site für jeden Hostnamen (lokale Entwicklung)
	Sender   func(dir string) mail.Sender
}

type Server struct {
	hosts   map[string]*tenant
	only    *tenant
	tenants []*tenant
	limits  limiter
	mux     *http.ServeMux
	wg      sync.WaitGroup
}

func New(sites []*content.Site, o Options) (*Server, error) {
	srv := &Server{hosts: map[string]*tenant{}, limits: limiter{hits: map[string][]time.Time{}}, mux: http.NewServeMux()}
	for _, s := range sites {
		t, err := openTenant(s, o.DataRoot, o.DevBase, o.Sender)
		if err != nil {
			srv.Close()
			return nil, err
		}
		srv.tenants = append(srv.tenants, t)
		for _, d := range s.Domains {
			srv.hosts[d] = t
		}
	}
	if o.DevBase != "" {
		srv.only = srv.tenants[0]
	}
	srv.mux.HandleFunc("GET /healthz", srv.health)
	h := func(pattern string, f func(http.ResponseWriter, *http.Request, *tenant, *content.Site)) {
		srv.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			t := srv.tenant(r)
			if t == nil {
				http.NotFound(w, r)
				return
			}
			s := t.current()
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Referrer-Policy", "no-referrer")
			if !srv.crossOrigin(w, r, s) {
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
			f(w, r, t, s)
		})
	}
	h("POST /api/contact", srv.contact)
	h("GET /api/booking/services", srv.services)
	h("GET /api/booking/slots", srv.slots)
	h("POST /api/booking", srv.book)
	h("OPTIONS /api/booking/{rest...}", func(w http.ResponseWriter, _ *http.Request, _ *tenant, _ *content.Site) { w.WriteHeader(204) })
	h("OPTIONS /api/booking", func(w http.ResponseWriter, _ *http.Request, _ *tenant, _ *content.Site) { w.WriteHeader(204) })
	h("GET /api/calendar/{file}", srv.feed)
	h("GET /api/v1/bookings", srv.apiList)
	h("PATCH /api/v1/bookings/{id}", srv.apiPatch)
	h("GET /termin", srv.manage)
	h("POST /termin", srv.manage)
	return srv, nil
}

func (srv *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { srv.mux.ServeHTTP(w, r) }

func (srv *Server) Run(ctx context.Context) {
	for _, t := range srv.tenants {
		srv.wg.Go(func() { t.run(ctx) })
	}
}

// Close wartet auf laufende Zustellungen und schließt dann die Datenbanken.
func (srv *Server) Close() {
	srv.wg.Wait()
	for _, t := range srv.tenants {
		t.store.Close()
	}
}

func (srv *Server) tenant(r *http.Request) *tenant {
	if srv.only != nil {
		return srv.only
	}
	host := strings.ToLower(r.Host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return srv.hosts[strings.TrimSuffix(host, ".")]
}

func (srv *Server) health(w http.ResponseWriter, _ *http.Request) {
	failed := 0
	for _, t := range srv.tenants {
		n, err := t.store.FailedJobs()
		if err != nil {
			http.Error(w, "Datenbank nicht erreichbar", 503)
			return
		}
		failed += n
	}
	reply(w, 200, map[string]any{"ok": true, "failedDeliveries": failed})
}

// crossOrigin lässt fremde Seiten nur an die Buchung, und nur wenn sie in
// booking.embedOrigins stehen. Alle übrigen schreibenden Anfragen fremder
// Seiten werden abgewiesen.
func (srv *Server) crossOrigin(w http.ResponseWriter, r *http.Request, s *content.Site) bool {
	p := http.NewCrossOriginProtection()
	if s.Booking != nil && (r.URL.Path == "/api/booking" || strings.HasPrefix(r.URL.Path, "/api/booking/")) {
		w.Header().Add("Vary", "Origin")
		if o := r.Header.Get("Origin"); slices.Contains(s.Booking.EmbedOrigins, o) {
			w.Header().Set("Access-Control-Allow-Origin", o)
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST")
			p.AddTrustedOrigin(o)
		}
	}
	if err := p.Check(r); err != nil {
		fail(w, 403, "Anfrage von einer fremden Seite ist nicht erlaubt.")
		return false
	}
	return true
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	reply(w, code, map[string]string{"error": msg})
}

func (srv *Server) internal(w http.ResponseWriter, s *content.Site, err error) {
	slog.Error("Anfrage fehlgeschlagen", "site", s.Name, "error", err)
	fail(w, 500, "Das hat leider nicht geklappt. Bitte versuchen Sie es später erneut.")
}

// allowed begrenzt Einsendungen je Absender und je Site.
func (srv *Server) allowed(r *http.Request, s *content.Site) bool {
	ip := r.Header.Get("X-Real-IP") // Caddy setzt den Wert immer selbst, siehe deploy
	if ip == "" {
		ip, _, _ = net.SplitHostPort(r.RemoteAddr)
	}
	if a, err := netip.ParseAddr(ip); err == nil && a.Unmap().Is6() {
		p, _ := a.Prefix(64) // ein Anschluss hat meist ein ganzes /64
		ip = p.String()
	}
	return srv.limits.ok(s.Name+"|"+ip, 6, 10*time.Minute) && srv.limits.ok(s.Name, 120, time.Hour)
}

func (srv *Server) contact(w http.ResponseWriter, r *http.Request, t *tenant, s *content.Site) {
	wantsJSON := strings.Contains(r.Header.Get("Accept"), "application/json")
	bad := func(code int, msg string) {
		if wantsJSON {
			fail(w, code, msg)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(code)
		manageTpl.Execute(w, view{Site: s, Title: "Nachricht nicht gesendet", Text: msg + " Mit der Zurück-Taste kommen Sie wieder zu Ihrem Text."})
	}
	done := func() {
		if wantsJSON {
			reply(w, 201, map[string]string{"status": "ok"})
			return
		}
		http.Redirect(w, r, "/danke.html", http.StatusSeeOther)
	}
	if s.Form.Recipient == "" {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		bad(400, "Die Eingaben konnten nicht gelesen werden.")
		return
	}
	if r.PostForm.Get("website") != "" { // Feld ist für Menschen unsichtbar
		done()
		return
	}
	name, ok1 := clean(r.PostForm.Get("name"), 120, false)
	email, ok2 := clean(r.PostForm.Get("email"), 254, false)
	phone, ok3 := clean(r.PostForm.Get("phone"), 40, false)
	text, ok4 := clean(r.PostForm.Get("message"), 5000, true)
	switch {
	case !(ok1 && ok2 && ok3 && ok4):
		bad(422, "Eine Eingabe ist zu lang.")
		return
	case name == "" || text == "":
		bad(422, "Bitte geben Sie Ihren Namen und eine Nachricht ein.")
		return
	case !content.ValidEmail(email):
		bad(422, "Bitte prüfen Sie Ihre E-Mail-Adresse.")
		return
	case !srv.allowed(r, s):
		bad(429, "Es sind gerade zu viele Nachrichten eingegangen. Bitte versuchen Sie es in einigen Minuten erneut.")
		return
	}
	m := &store.Message{ID: store.NewID(), Name: name, Email: email, Phone: phone, Text: text, Created: time.Now()}
	body := "Name: " + name + "\nE-Mail: " + email + "\n"
	if phone != "" {
		body += "Telefon: " + phone + "\n"
	}
	body += "\n" + text + "\n\n--\nGesendet über das Kontaktformular auf " + s.Domains[0] + ". Mit \"Antworten\" schreiben Sie direkt zurück.\n"
	err := t.store.AddMessage(m, []store.NewJob{{Kind: "mail", Payload: mail.Message{
		FromName: "Folio · " + s.Brand.Name, To: s.Form.Recipient, ReplyTo: email, Subject: "Neue Nachricht von " + name, Text: body}}})
	if err != nil {
		slog.Error("Nachricht speichern", "site", s.Name, "error", err)
		bad(500, "Das hat leider nicht geklappt. Bitte versuchen Sie es später erneut.")
		return
	}
	done()
}

func (srv *Server) services(w http.ResponseWriter, r *http.Request, _ *tenant, s *content.Site) {
	if s.Booking == nil {
		http.NotFound(w, r)
		return
	}
	type svc struct {
		ID       string `json:"id"`
		Title    string `json:"title"`
		Text     string `json:"text"`
		Minutes  int    `json:"minutes"`
		Price    string `json:"price"`
		Location string `json:"location"`
	}
	l := []svc{}
	for _, v := range s.Booking.Services {
		l = append(l, svc{v.ID, v.Title, v.Text, v.Minutes, v.Price, v.Location})
	}
	reply(w, 200, map[string]any{"mode": s.Booking.Mode, "timezone": s.Timezone, "lang": s.Lang, "services": l,
		"maxDaysAhead": s.Booking.MaxDaysAhead, "privacyUrl": s.BaseURL() + "/datenschutz.html"})
}

func (t *tenant) busy(from, to, now time.Time) ([]booking.Interval, bool, error) {
	own, err := t.store.Busy(from, to)
	other, fresh := t.feeds.Busy(now)
	return append(own, other...), fresh, err
}

func (srv *Server) slots(w http.ResponseWriter, r *http.Request, t *tenant, s *content.Site) {
	if s.Booking == nil {
		http.NotFound(w, r)
		return
	}
	svc := s.Booking.Service(r.URL.Query().Get("service"))
	from, err := time.Parse(time.DateOnly, r.URL.Query().Get("from"))
	n, _ := strconv.Atoi(r.URL.Query().Get("days"))
	if svc == nil || err != nil || n < 1 || n > 42 {
		fail(w, 400, "service, from (JJJJ-MM-TT) und days (1–42) sind nötig.")
		return
	}
	now := time.Now()
	busy, _, err := t.busy(from.AddDate(0, 0, -2), from.AddDate(0, 0, n+2), now)
	if err != nil {
		srv.internal(w, s, err)
		return
	}
	type day struct {
		Date  string   `json:"date"`
		Slots []string `json:"slots"`
	}
	out := []day{}
	for i := range n {
		d := from.AddDate(0, 0, i)
		x := day{d.Format(time.DateOnly), []string{}}
		for _, at := range s.Booking.DaySlots(svc, d, s.Location, now, busy) {
			x.Slots = append(x.Slots, at.Format(time.RFC3339))
		}
		out = append(out, x)
	}
	reply(w, 200, map[string]any{"timezone": s.Timezone, "days": out})
}

func (srv *Server) book(w http.ResponseWriter, r *http.Request, t *tenant, s *content.Site) {
	if s.Booking == nil {
		http.NotFound(w, r)
		return
	}
	var in struct{ Service, Start, Name, Email, Phone, Note, Website string }
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		fail(w, 400, "Die Eingaben konnten nicht gelesen werden.")
		return
	}
	svc := s.Booking.Service(in.Service)
	start, err := time.Parse(time.RFC3339, in.Start)
	if svc == nil || err != nil {
		fail(w, 400, "Leistung oder Zeit ist ungültig.")
		return
	}
	if in.Website != "" {
		reply(w, 201, map[string]any{"status": store.Pending, "start": in.Start, "text": ""})
		return
	}
	name, ok1 := clean(in.Name, 120, false)
	email, ok2 := clean(in.Email, 254, false)
	phone, ok3 := clean(in.Phone, 40, false)
	note, ok4 := clean(in.Note, 1000, true)
	switch {
	case !(ok1 && ok2 && ok3 && ok4):
		fail(w, 422, "Eine Eingabe ist zu lang.")
		return
	case name == "":
		fail(w, 422, "Bitte geben Sie Ihren Namen ein.")
		return
	case !content.ValidEmail(email):
		fail(w, 422, "Bitte prüfen Sie Ihre E-Mail-Adresse.")
		return
	case !srv.allowed(r, s):
		fail(w, 429, "Es sind gerade zu viele Anfragen eingegangen. Bitte versuchen Sie es in einigen Minuten erneut.")
		return
	}
	now := time.Now()
	busy, fresh, err := t.busy(start.AddDate(0, 0, -2), start.AddDate(0, 0, 2), now)
	if err != nil {
		srv.internal(w, s, err)
		return
	}
	const taken = "Dieser Termin ist leider nicht mehr frei. Bitte wählen Sie eine andere Zeit."
	if !s.Booking.Offers(svc, start, s.Location, now, busy) {
		fail(w, 409, taken)
		return
	}
	b := &store.Booking{ID: store.NewID(), Service: svc.ID, Title: svc.Title, Start: start.UTC(),
		End: start.UTC().Add(time.Duration(svc.Minutes) * time.Minute), BlockEnd: svc.Block(start.UTC()).End,
		Status: store.Pending, Name: name, Email: email, Phone: phone, Note: note, Created: now, Updated: now}
	// Ist ein angebundener Kalender nicht aktuell, entscheidet der Mensch.
	if s.Booking.Mode == "auto" && fresh {
		b.Status = store.Confirmed
	}
	switch err := t.store.Create(b, maxOpenPerEmail, t.jobs(s, b, "gast")); {
	case errors.Is(err, store.ErrTaken):
		fail(w, 409, taken)
	case errors.Is(err, store.ErrTooMany):
		fail(w, 422, "Mit dieser E-Mail-Adresse sind bereits mehrere Termine offen. Bitte melden Sie sich direkt.")
	case err != nil:
		srv.internal(w, s, err)
	default:
		reply(w, 201, map[string]any{"status": b.Status, "start": start.In(s.Location).Format(time.RFC3339), "text": when(s, b)})
	}
}

type view struct {
	Site    *content.Site
	Title   string
	Text    string
	Booking *store.Booking
	When    string
	Where   string
	Owner   bool
	Token   string
	Actions []action
}

type action struct{ Status, Label, Class string }

var statusText = map[string]string{store.Pending: "Angefragt, noch nicht bestätigt", store.Confirmed: "Bestätigt", store.Declined: "Abgelehnt", store.Cancelled: "Abgesagt"}

// manage zeigt einen Termin über den Link aus der E-Mail. Ein GET ändert nie
// etwas, weil Mailprogramme Links zur Prüfung selbst öffnen.
func (srv *Server) manage(w http.ResponseWriter, r *http.Request, t *tenant, s *content.Site) {
	page := func(code int, v view) {
		v.Site = s
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(code)
		if err := manageTpl.Execute(w, v); err != nil {
			slog.Error("Seite ausgeben", "site", s.Name, "error", err)
		}
	}
	token := r.FormValue("t")
	id, role, ok := t.in.verify(token)
	if !ok {
		page(404, view{Title: "Link ungültig", Text: "Dieser Link ist unvollständig. Bitte öffnen Sie ihn direkt aus der E-Mail."})
		return
	}
	b, err := t.store.Get(id)
	if errors.Is(err, store.ErrNotFound) {
		page(404, view{Title: "Termin nicht gefunden", Text: "Dieser Termin liegt zurück und wurde gelöscht."})
		return
	}
	if err != nil {
		srv.internal(w, s, err)
		return
	}
	owner := role == "inhaber"
	msg := ""
	if r.Method == "POST" {
		status := r.PostFormValue("status")
		if status != store.Cancelled && !(owner && (status == store.Confirmed || status == store.Declined)) {
			page(400, view{Title: "Nicht möglich", Text: "Diese Aktion gibt es nicht."})
			return
		}
		nb, err := t.store.SetStatus(id, status, time.Now(), func(b *store.Booking) []store.NewJob { return t.jobs(s, b, role) })
		switch {
		case errors.Is(err, store.ErrState):
			msg = "Der Termin wurde inzwischen geändert oder ist schon vorbei."
			b = nb
		case err != nil:
			srv.internal(w, s, err)
			return
		default:
			b, msg = nb, "Gespeichert."
			if owner {
				msg = "Gespeichert. " + b.Name + " bekommt eine E-Mail."
			}
		}
	}
	v := view{Title: statusText[b.Status], Text: msg, Booking: b, When: when(s, b), Where: location(s, b), Owner: owner, Token: token}
	if b.Start.After(time.Now()) {
		if owner && b.Status == store.Pending {
			v.Actions = []action{{store.Confirmed, "Termin bestätigen", "button"}, {store.Declined, "Ablehnen", "button button-quiet"}}
		} else if b.Active() {
			v.Actions = []action{{store.Cancelled, "Termin absagen", "button button-quiet"}}
		}
	}
	page(200, v)
}

func (srv *Server) feed(w http.ResponseWriter, r *http.Request, t *tenant, s *content.Site) {
	if subtle.ConstantTimeCompare([]byte(r.PathValue("file")), []byte(t.in.FeedToken+".ics")) != 1 {
		http.NotFound(w, r)
		return
	}
	now := time.Now()
	l, err := t.store.List(now.AddDate(0, 0, -30), now.AddDate(1, 1, 0))
	if err != nil {
		srv.internal(w, s, err)
		return
	}
	var ev []calendar.Event
	for _, b := range l {
		if b.Active() {
			ev = append(ev, t.event(s, b, t.in.CalendarNames))
		}
	}
	raw, err := calendar.Encode("Termine "+s.Brand.Name, ev)
	if err != nil {
		srv.internal(w, s, err)
		return
	}
	w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
	w.Write(raw)
}

func (t *tenant) authorized(w http.ResponseWriter, r *http.Request) bool {
	key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || subtle.ConstantTimeCompare([]byte(key), []byte(t.in.APIKey)) != 1 {
		w.Header().Set("WWW-Authenticate", "Bearer")
		fail(w, 401, "API-Schlüssel fehlt oder ist falsch.")
		return false
	}
	return true
}

func (srv *Server) apiList(w http.ResponseWriter, r *http.Request, t *tenant, s *content.Site) {
	if !t.authorized(w, r) {
		return
	}
	from, to := time.Now(), time.Now().AddDate(0, 3, 0)
	for k, p := range map[string]*time.Time{"from": &from, "to": &to} {
		if v := r.URL.Query().Get(k); v != "" {
			x, err := time.Parse(time.RFC3339, v)
			if err != nil {
				fail(w, 400, k+" muss RFC 3339 sein, etwa 2027-01-15T00:00:00Z.")
				return
			}
			*p = x
		}
	}
	l, err := t.store.List(from, to)
	if err != nil {
		srv.internal(w, s, err)
		return
	}
	out := []apiBooking{}
	for _, b := range l {
		out = append(out, export(b, true))
	}
	reply(w, 200, map[string]any{"bookings": out})
}

func (srv *Server) apiPatch(w http.ResponseWriter, r *http.Request, t *tenant, s *content.Site) {
	if !t.authorized(w, r) {
		return
	}
	var in struct{ Status string }
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || !slices.Contains([]string{store.Confirmed, store.Declined, store.Cancelled}, in.Status) {
		fail(w, 400, "status muss confirmed, declined oder cancelled sein.")
		return
	}
	b, err := t.store.SetStatus(r.PathValue("id"), in.Status, time.Now(), func(b *store.Booking) []store.NewJob { return t.jobs(s, b, "api") })
	switch {
	case errors.Is(err, store.ErrNotFound):
		fail(w, 404, "Termin nicht gefunden.")
	case errors.Is(err, store.ErrState):
		fail(w, 409, "Statuswechsel von "+b.Status+" zu "+in.Status+" ist nicht möglich.")
	case err != nil:
		srv.internal(w, s, err)
	default:
		reply(w, 200, export(b, true))
	}
}

type limiter struct {
	mu   sync.Mutex
	hits map[string][]time.Time
}

func (l *limiter) ok(key string, limit int, per time.Duration) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if len(l.hits) > 10000 {
		for k, h := range l.hits {
			if now.Sub(h[len(h)-1]) > time.Hour {
				delete(l.hits, k)
			}
		}
	}
	h := l.hits[key]
	for len(h) > 0 && now.Sub(h[0]) > per {
		h = h[1:]
	}
	if len(h) >= limit {
		l.hits[key] = h
		return false
	}
	l.hits[key] = append(h, now)
	return true
}
