package calendar

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/aureka-systems/soliton/internal/booking"
)

// Client baut einen HTTP-Client für fremde Adressen. Ohne allowPrivate sind
// Ziele im internen Netz gesperrt, auch nach DNS-Auflösung und Weiterleitung.
func Client(allowPrivate bool) *http.Client {
	d := &net.Dialer{Timeout: 10 * time.Second}
	if !allowPrivate {
		d.Control = func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return err
			}
			if !public(ap.Addr()) {
				return fmt.Errorf("Ziel %s liegt im internen Netz", ap.Addr())
			}
			return nil
		}
	}
	tr := &http.Transport{DialContext: d.DialContext, TLSHandshakeTimeout: 10 * time.Second, ForceAttemptHTTP2: true}
	if allowPrivate {
		tr.Proxy = http.ProxyFromEnvironment
	}
	return &http.Client{Timeout: 30 * time.Second, Transport: tr, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 5 || r.URL.Scheme != "https" && !allowPrivate {
			return errors.New("Weiterleitung nicht erlaubt")
		}
		return nil
	}}
}

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

func public(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsGlobalUnicast() && !a.IsPrivate() && !cgnat.Contains(a)
}

// Feeds hält die belegten Zeiten aus fremden Kalendern im Speicher.
type Feeds struct {
	urls   []string
	loc    *time.Location
	client *http.Client

	mu   sync.RWMutex
	busy map[string][]booking.Interval
	seen map[string]time.Time
}

const staleAfter = 2 * time.Hour

func NewFeeds(urls []string, loc *time.Location, c *http.Client) *Feeds {
	f := &Feeds{loc: loc, client: c, busy: map[string][]booking.Interval{}, seen: map[string]time.Time{}}
	for _, u := range urls {
		f.urls = append(f.urls, strings.Replace(u, "webcal://", "https://", 1))
	}
	return f
}

func (f *Feeds) Refresh(ctx context.Context, now time.Time) error {
	var errs []error
	for i, u := range f.urls {
		iv, err := f.fetch(ctx, u, now)
		if err != nil {
			// Die Adresse ist ein Geheimnis und darf nicht ins Protokoll.
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err
			}
			errs = append(errs, fmt.Errorf("Kalender %d: %w", i+1, err))
			continue
		}
		f.mu.Lock()
		f.busy[u], f.seen[u] = iv, now
		f.mu.Unlock()
	}
	return errors.Join(errs...)
}

func (f *Feeds) fetch(ctx context.Context, u string, now time.Time) ([]booking.Interval, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	res, err := f.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	const limit = 20 << 20
	raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > limit {
		return nil, errors.New("Kalender ist zu groß")
	}
	return ParseBusy(bytes.NewReader(raw), f.loc, now.AddDate(0, 0, -1), now.AddDate(1, 0, 7))
}

// Busy liefert die letzten bekannten Zeiten. fresh ist false, wenn ein Kalender
// noch nie oder zu lange nicht gelesen wurde; dann wird nicht automatisch bestätigt.
func (f *Feeds) Busy(now time.Time) (busy []booking.Interval, fresh bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	fresh = true
	for _, u := range f.urls {
		busy = append(busy, f.busy[u]...)
		if now.Sub(f.seen[u]) > staleAfter {
			fresh = false
		}
	}
	return busy, fresh
}

type CalDAV struct {
	URL      string `json:"url"` // Adresse der Kalendersammlung
	User     string `json:"user"`
	Password string `json:"password"`
}

func (c *CalDAV) do(ctx context.Context, client *http.Client, method, id string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.URL, "/")+"/soliton-"+id+".ics", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.User, c.Password)
	if body != nil {
		req.Header.Set("Content-Type", "text/calendar; charset=utf-8")
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode/100 == 2 || method == "DELETE" && (res.StatusCode == 404 || res.StatusCode == 410) {
		return nil
	}
	return fmt.Errorf("CalDAV %s: HTTP %d", method, res.StatusCode)
}

func (c *CalDAV) Put(ctx context.Context, client *http.Client, e Event) error {
	raw, err := Encode("", []Event{e})
	if err != nil {
		return err
	}
	return c.do(ctx, client, "PUT", e.ID, raw)
}

func (c *CalDAV) Delete(ctx context.Context, client *http.Client, id string) error {
	return c.do(ctx, client, "DELETE", id, nil)
}
