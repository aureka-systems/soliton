// Package booking enthält die Terminlogik: Einstellungen, freie Zeiten und Regeln.
// Es kennt weder HTTP noch Datenbank und lässt sich deshalb vollständig testen.
package booking

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
)

type Config struct {
	// Mode: "request" (Anfrage, Inhaber bestätigt) oder "auto" (sofort fix).
	Mode           string                 `json:"mode"`
	MinNoticeHours int                    `json:"minNoticeHours"`
	MaxDaysAhead   int                    `json:"maxDaysAhead"`
	StepMinutes    int                    `json:"stepMinutes"`
	Hours          map[string][][2]string `json:"hours"` // mon … sun, je Tag mehrere Fenster
	Closed         []Closed               `json:"closed"`
	Extra          []Extra                `json:"extra"`
	Services       []Service              `json:"services"`
	EmbedOrigins   []string               `json:"embedOrigins"` // fremde Seiten, die buchen dürfen
	RetentionDays  int                    `json:"retentionDays"`
}

type Closed struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Label string `json:"label"`
}

type Extra struct {
	Date  string      `json:"date"`
	Hours [][2]string `json:"hours"`
}

type Service struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	Text          string `json:"text"`
	Minutes       int    `json:"minutes"`
	BufferMinutes int    `json:"bufferMinutes"`
	Price         string `json:"price"`
	Location      string `json:"location"`
}

var weekdays = map[string]time.Weekday{"mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6, "sun": 0}
var idRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,40}$`)

func clock(v string) (int, error) {
	t, err := time.Parse("15:04", v)
	if err != nil {
		if v == "24:00" {
			return 1440, nil
		}
		return 0, fmt.Errorf("Uhrzeit %q ist ungültig", v)
	}
	return t.Hour()*60 + t.Minute(), nil
}

func checkHours(at string, hours [][2]string) error {
	last := -1
	for _, w := range hours {
		a, err1 := clock(w[0])
		b, err2 := clock(w[1])
		if err := errors.Join(err1, err2); err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
		if b <= a || a < last {
			return fmt.Errorf("%s: Zeitfenster %s–%s ist ungültig oder überlappt", at, w[0], w[1])
		}
		last = b
	}
	return nil
}

func (c *Config) Validate() error {
	var errs []error
	add := func(f string, a ...any) { errs = append(errs, fmt.Errorf(f, a...)) }
	if c.Mode == "" {
		c.Mode = "request"
	}
	if c.Mode != "request" && c.Mode != "auto" {
		add("mode muss request oder auto sein")
	}
	if c.MaxDaysAhead == 0 {
		c.MaxDaysAhead = 60
	}
	if c.StepMinutes == 0 {
		c.StepMinutes = 30
	}
	if c.RetentionDays == 0 {
		c.RetentionDays = 90
	}
	if c.MaxDaysAhead < 1 || c.MaxDaysAhead > 366 || c.StepMinutes < 5 || c.StepMinutes > 480 || c.MinNoticeHours < 0 || c.RetentionDays < 1 {
		add("maxDaysAhead (1–366), stepMinutes (5–480), minNoticeHours oder retentionDays ist ungültig")
	}
	for d, h := range c.Hours {
		if _, ok := weekdays[d]; !ok {
			add("hours: Tag %q ist unbekannt (mon … sun)", d)
		}
		if err := checkHours("hours."+d, h); err != nil {
			errs = append(errs, err)
		}
	}
	for _, x := range c.Closed {
		a, e1 := time.Parse(time.DateOnly, x.From)
		b, e2 := time.Parse(time.DateOnly, x.To)
		if e1 != nil || e2 != nil || b.Before(a) {
			add("closed %s–%s ist ungültig", x.From, x.To)
		}
	}
	for _, x := range c.Extra {
		if _, err := time.Parse(time.DateOnly, x.Date); err != nil {
			add("extra: Datum %q ist ungültig", x.Date)
		}
		if err := checkHours("extra."+x.Date, x.Hours); err != nil {
			errs = append(errs, err)
		}
	}
	if len(c.Services) == 0 {
		add("services braucht mindestens einen Eintrag")
	}
	seen := map[string]bool{}
	for _, s := range c.Services {
		if !idRe.MatchString(s.ID) || seen[s.ID] || s.Title == "" {
			add("service %q: id (eindeutig) und title sind nötig", s.ID)
		}
		seen[s.ID] = true
		if s.Minutes < 5 || s.Minutes > 1440 || s.BufferMinutes < 0 || s.BufferMinutes > 1440 {
			add("service %q: minutes oder bufferMinutes ist ungültig", s.ID)
		}
	}
	for _, o := range c.EmbedOrigins {
		u, err := url.Parse(o)
		if err != nil || u.Scheme != "https" || u.Host == "" || o != "https://"+strings.ToLower(u.Host) {
			add("embedOrigins %q muss die Form https://example.com haben", o)
		}
	}
	return errors.Join(errs...)
}

func (c *Config) Service(id string) *Service {
	for i := range c.Services {
		if c.Services[i].ID == id {
			return &c.Services[i]
		}
	}
	return nil
}
