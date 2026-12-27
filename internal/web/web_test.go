package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/aureka-systems/soliton/internal/content"
	"github.com/aureka-systems/soliton/internal/mail"
)

type outbox struct {
	mu   sync.Mutex
	mail []mail.Message
	err  error
}

func (o *outbox) Send(m *mail.Message) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.err != nil {
		return o.err
	}
	o.mail = append(o.mail, *m)
	return nil
}

type env struct {
	*testing.T
	srv *Server
	t   *tenant
	box *outbox
	ip  string
}

const siteJSON = `{"theme":"ruhe","domains":["kunde.example"],"brand":{"name":"Kunde"},
"form":{"recipient":"inhaber@kunde.example"},
"booking":{"mode":"MODE","stepMinutes":60,"embedOrigins":["https://andere.example"],
 "hours":{"mon":[["08:00","18:00"]],"tue":[["08:00","18:00"]],"wed":[["08:00","18:00"]],"thu":[["08:00","18:00"]],"fri":[["08:00","18:00"]],"sat":[["08:00","18:00"]],"sun":[["08:00","18:00"]]},
 "services":[{"id":"gespraech","title":"Gespräch","minutes":60}]},
"legal":[{"slug":"datenschutz","title":"Datenschutz","text":"…"}],
"blocks":[{"type":"booking","id":"termin","data":{"title":"Termin"}}]}`

func setup(t *testing.T, mode, integrations string) *env {
	root := t.TempDir()
	dir := filepath.Join(root, "sites", "kunde")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "site.json"), []byte(strings.Replace(siteJSON, "MODE", mode, 1)), 0o644)
	s, err := content.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if integrations != "" {
		os.MkdirAll(filepath.Join(root, "data", "kunde"), 0o700)
		os.WriteFile(filepath.Join(root, "data", "kunde", "integrations.json"), []byte(integrations), 0o600)
	}
	box := &outbox{}
	srv, err := New([]*content.Site{s}, Options{DataRoot: filepath.Join(root, "data"), Sender: func(string) mail.Sender { return box }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	return &env{t, srv, srv.tenants[0], box, "203.0.113.1"}
}

func (e *env) do(method, path, ctype, body string, h map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://kunde.example"+path, strings.NewReader(body))
	r.Header.Set("X-Real-IP", e.ip)
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	for k, v := range h {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	e.srv.ServeHTTP(w, r)
	return w
}

func (e *env) slots() []string {
	e.Helper()
	w := e.do("GET", "/api/booking/slots?service=gespraech&days=1&from="+time.Now().AddDate(0, 0, 3).Format(time.DateOnly), "", "", nil)
	var r struct{ Days []struct{ Slots []string } }
	if json.Unmarshal(w.Body.Bytes(), &r); w.Code != 200 || len(r.Days) != 1 {
		e.Fatalf("slots: %d %s", w.Code, w.Body)
	}
	return r.Days[0].Slots
}

func (e *env) book(start, email string, h map[string]string) *httptest.ResponseRecorder {
	b, _ := json.Marshal(map[string]string{"service": "gespraech", "start": start, "name": "Erika Gast", "email": email, "note": "Knie"})
	return e.do("POST", "/api/booking", "application/json", string(b), h)
}

func (e *env) mails() []mail.Message {
	e.t.work(context.Background())
	e.box.mu.Lock()
	defer e.box.mu.Unlock()
	m := e.box.mail
	e.box.mail = nil
	return m
}

func (e *env) want(w *httptest.ResponseRecorder, code int) {
	e.Helper()
	if w.Code != code {
		e.Fatalf("Status %d statt %d: %s", w.Code, code, w.Body)
	}
}

var linkRe = regexp.MustCompile(`https://kunde\.example/termin\?t=(\S+)`)

func TestRequestConfirmCancel(t *testing.T) {
	e := setup(t, "request", "")
	free := e.slots()
	e.want(e.book(free[0], "gast@example.com", nil), 201)
	if n := len(e.slots()); n != len(free)-1 {
		t.Fatalf("Anfrage reserviert den Platz nicht: %d von %d", n, len(free))
	}
	e.want(e.book(free[0], "zwei@example.com", nil), 409)
	m := e.mails()
	if len(m) != 2 || m[0].To != "gast@example.com" || m[1].To != "inhaber@kunde.example" || m[1].ReplyTo != "gast@example.com" {
		t.Fatalf("%+v", m)
	}
	guest, owner := linkRe.FindStringSubmatch(m[0].Text)[1], linkRe.FindStringSubmatch(m[1].Text)[1]
	form := "application/x-www-form-urlencoded"
	act := func(tok, status string) *httptest.ResponseRecorder {
		return e.do("POST", "/termin", form, url.Values{"t": {tok}, "status": {status}}.Encode(), nil)
	}
	// Ein Aufruf des Links allein ändert nichts.
	e.want(e.do("GET", "/termin?status=confirmed&t="+owner, "", "", nil), 200)
	if len(e.mails()) != 0 {
		t.Fatal("GET hat etwas ausgelöst")
	}
	// Der Gast darf nicht selbst bestätigen, auch nicht mit umgeschriebener Rolle.
	e.want(act(guest, "confirmed"), 400)
	e.want(act(strings.Replace(guest, ".gast.", ".inhaber.", 1), "confirmed"), 404)
	if w := e.do("GET", "/termin?t="+guest, "", "", nil); strings.Contains(w.Body.String(), "Knie") {
		t.Fatal("Gastansicht zeigt interne Angaben")
	}
	e.want(act(owner, "confirmed"), 200)
	if m := e.mails(); len(m) != 1 || !strings.HasPrefix(m[0].Subject, "Termin bestätigt") || !strings.Contains(string(m[0].ICS), "STATUS:CONFIRMED") {
		t.Fatalf("%+v", m)
	}
	e.want(act(guest, "cancelled"), 200)
	if m := e.mails(); len(m) != 2 {
		t.Fatalf("Absage: %+v", m)
	}
	if len(e.slots()) != len(free) {
		t.Fatal("abgesagter Termin ist nicht wieder frei")
	}
}

func TestConcurrentBookingsGetOneSlot(t *testing.T) {
	e := setup(t, "auto", "")
	slot := e.slots()[2]
	var wg sync.WaitGroup
	codes := make(chan int, 20)
	for i := range 20 {
		wg.Go(func() {
			codes <- e.book(slot, string(rune('a'+i))+"@example.com", map[string]string{"X-Real-IP": "198.51.100." + string(rune('0'+i%10))}).Code
		})
	}
	wg.Wait()
	close(codes)
	n := 0
	for c := range codes {
		if c == 201 {
			n++
		} else if c != 409 {
			t.Errorf("unerwarteter Status %d", c)
		}
	}
	if n != 1 {
		t.Fatalf("%d Buchungen für einen Platz", n)
	}
}

func TestStaleCalendarNeverAutoConfirms(t *testing.T) {
	e := setup(t, "auto", `{"busyCalendars":["https://kalender.example/a.ics"]}`)
	w := e.book(e.slots()[0], "a@example.com", nil)
	e.want(w, 201)
	if !strings.Contains(w.Body.String(), `"pending"`) {
		t.Fatal(w.Body)
	}
}

func TestContact(t *testing.T) {
	e := setup(t, "auto", "")
	form := "application/x-www-form-urlencoded"
	v := url.Values{"name": {"Eva\r\nBcc: x@example.com"}, "email": {"eva@example.com"}, "message": {"Hallo\nzweite Zeile"}}
	w := e.do("POST", "/api/contact", form, v.Encode(), nil)
	e.want(w, 303)
	if w.Header().Get("Location") != "/danke.html" {
		t.Fatal(w.Header())
	}
	m := e.mails()
	if len(m) != 1 || m[0].ReplyTo != "eva@example.com" || strings.ContainsAny(m[0].Subject, "\r\n") || !strings.Contains(m[0].Text, "Hallo\nzweite") {
		t.Fatalf("%+v", m)
	}
	raw, err := mail.Build(&m[0], "soliton@kunde.example")
	if err != nil || strings.Contains(string(raw), "\r\nBcc:") {
		t.Fatalf("Kopfzeile eingeschleust: %v\n%s", err, raw)
	}
	bot := url.Values{"name": {"x"}, "email": {"x@example.com"}, "message": {"x"}, "website": {"spam"}}
	e.want(e.do("POST", "/api/contact", form, bot.Encode(), nil), 303)
	if len(e.mails()) != 0 {
		t.Fatal("Spam wurde zugestellt")
	}
	v.Set("email", "kaputt")
	e.want(e.do("POST", "/api/contact", form, v.Encode(), map[string]string{"Accept": "application/json"}), 422)
	v.Set("email", "eva@example.com")
	last := 0
	for range 8 {
		last = e.do("POST", "/api/contact", form, v.Encode(), nil).Code
	}
	if last != 429 {
		t.Fatalf("keine Begrenzung: %d", last)
	}
}

func TestForeignOrigins(t *testing.T) {
	e := setup(t, "auto", "")
	slot := e.slots()
	cross := func(o string) map[string]string {
		return map[string]string{"Origin": o, "Sec-Fetch-Site": "cross-site"}
	}
	e.want(e.book(slot[0], "a@example.com", cross("https://boese.example")), 403)
	w := e.book(slot[0], "a@example.com", cross("https://andere.example"))
	e.want(w, 201)
	if w.Header().Get("Access-Control-Allow-Origin") != "https://andere.example" {
		t.Fatal(w.Header())
	}
	e.want(e.do("OPTIONS", "/api/booking", "", "", cross("https://andere.example")), 204)
	e.want(e.do("POST", "/api/contact", "application/x-www-form-urlencoded", "name=a&email=a@example.com&message=a", cross("https://andere.example")), 403)
}

func TestRetryAfterMailFailure(t *testing.T) {
	e := setup(t, "auto", "")
	e.box.err = io.ErrUnexpectedEOF
	e.want(e.book(e.slots()[0], "a@example.com", nil), 201)
	if len(e.mails()) != 0 {
		t.Fatal("Fehler erwartet")
	}
	e.box.err = nil
	if len(e.mails()) != 0 {
		t.Fatal("Wartezeit wurde nicht eingehalten")
	}
	j, err := e.t.store.DueJobs(time.Now().Add(2 * time.Minute))
	if err != nil || len(j) != 2 || j[0].Attempts != 1 {
		t.Fatalf("%v %+v", err, j)
	}
}

func TestIntegrations(t *testing.T) {
	type call struct{ method, path, body, sig string }
	var mu sync.Mutex
	var calls []call
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, call{r.Method, r.URL.Path, string(b), r.Header.Get("Soliton-Signature")})
		mu.Unlock()
		if u, p, _ := r.BasicAuth(); strings.HasPrefix(r.URL.Path, "/dav") && (u != "u" || p != "p") {
			w.WriteHeader(401)
		}
	}))
	defer peer.Close()
	e := setup(t, "auto", `{"allowPrivate":true,"webhooks":[{"url":"`+peer.URL+`/hook"}],"caldav":{"url":"`+peer.URL+`/dav/","user":"u","password":"p"}}`)
	e.want(e.book(e.slots()[0], "a@example.com", nil), 201)
	e.mails()
	if len(calls) != 2 {
		t.Fatalf("%+v", calls)
	}
	dav, hook := calls[0], calls[1]
	if dav.method != "PUT" || !strings.HasSuffix(dav.path, ".ics") || !strings.Contains(dav.body, "SUMMARY:Gespräch") {
		t.Fatalf("%+v", dav)
	}
	if !strings.Contains(hook.body, `"booking.confirmed"`) || strings.Contains(hook.body, "Erika") || strings.Contains(dav.body, "Erika") {
		t.Fatalf("Webhook falsch oder mit Personendaten: %s", hook.body)
	}
	ts, mac, _ := strings.Cut(strings.TrimPrefix(hook.sig, "t="), ",v1=")
	if mac != sign(e.t.in.WebhookSecret, ts+"."+hook.body) {
		t.Fatal("Signatur stimmt nicht")
	}

	e.want(e.do("GET", "/api/calendar/falsch.ics", "", "", nil), 404)
	w := e.do("GET", "/api/calendar/"+e.t.in.FeedToken+".ics", "", "", nil)
	e.want(w, 200)
	if strings.Count(w.Body.String(), "BEGIN:VEVENT") != 1 || strings.Contains(w.Body.String(), "Erika") {
		t.Fatal(w.Body)
	}

	e.want(e.do("GET", "/api/v1/bookings", "", "", nil), 401)
	auth := map[string]string{"Authorization": "Bearer " + e.t.in.APIKey}
	w = e.do("GET", "/api/v1/bookings", "", "", auth)
	var r struct{ Bookings []apiBooking }
	if json.Unmarshal(w.Body.Bytes(), &r); len(r.Bookings) != 1 || r.Bookings[0].Customer.Name != "Erika Gast" {
		t.Fatal(w.Body)
	}
	calls = nil
	e.want(e.do("PATCH", "/api/v1/bookings/"+r.Bookings[0].ID, "application/json", `{"status":"cancelled"}`, auth), 200)
	e.want(e.do("PATCH", "/api/v1/bookings/"+r.Bookings[0].ID, "application/json", `{"status":"confirmed"}`, auth), 409)
	e.mails()
	if len(calls) != 2 || calls[0].method != "DELETE" {
		t.Fatalf("%+v", calls)
	}
}

func TestUnknownHostAndRetention(t *testing.T) {
	e := setup(t, "auto", "")
	r := httptest.NewRequest("GET", "https://fremd.example/api/booking/services", nil)
	w := httptest.NewRecorder()
	e.srv.ServeHTTP(w, r)
	e.want(w, 404)
	e.want(e.book(e.slots()[0], "a@example.com", nil), 201)
	if err := e.t.store.Purge(time.Now().AddDate(0, 0, 120), 90, 90); err != nil {
		t.Fatal(err)
	}
	if l, _ := e.t.store.List(time.Now(), time.Now().AddDate(1, 0, 0)); len(l) != 0 {
		t.Fatal("Löschfrist greift nicht")
	}
}
