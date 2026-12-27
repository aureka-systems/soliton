package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/aureka-systems/soliton/internal/calendar"
	"github.com/aureka-systems/soliton/internal/store"
)

// Integrations liegt außerhalb der Inhalte in data/<site>/integrations.json,
// weil die Datei Schlüssel enthält. Fehlende Schlüssel werden einmalig erzeugt.
type Integrations struct {
	LinkKey       string `json:"linkKey"`       // signiert Links in E-Mails
	FeedToken     string `json:"feedToken"`     // geheimer Teil der Kalenderadresse
	APIKey        string `json:"apiKey"`        // für /api/v1
	WebhookSecret string `json:"webhookSecret"` // signiert Webhooks

	BusyCalendars []string         `json:"busyCalendars"` // iCal-Adressen, deren Termine Zeiten sperren
	CalDAV        *calendar.CalDAV `json:"caldav"`        // Kalender, in den Soliton Termine einträgt
	Webhooks      []Webhook        `json:"webhooks"`
	CalendarNames bool             `json:"calendarNames"` // Namen in Feed und CalDAV ausgeben
	AllowPrivate  bool             `json:"allowPrivate"`  // Ziele im internen Netz erlauben
}

type Webhook struct {
	URL          string `json:"url"`
	PersonalData bool   `json:"personalData"` // Name, E-Mail, Telefon und Notiz mitsenden
}

func LoadIntegrations(dir string) (*Integrations, error) {
	path := filepath.Join(dir, "integrations.json")
	in := &Integrations{BusyCalendars: []string{}, Webhooks: []Webhook{}}
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		if err := json.Unmarshal(raw, in); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	changed := false
	for _, k := range []*string{&in.LinkKey, &in.FeedToken, &in.APIKey, &in.WebhookSecret} {
		if *k == "" {
			*k, changed = store.NewID()+store.NewID(), true
		}
	}
	check := func(what, v string) error {
		u, err := url.Parse(strings.Replace(v, "webcal://", "https://", 1))
		if err != nil || u.Host == "" || u.Scheme != "https" && !(in.AllowPrivate && u.Scheme == "http") {
			return fmt.Errorf("%s: %s braucht eine https-Adresse", path, what)
		}
		return nil
	}
	for _, u := range in.BusyCalendars {
		err = errors.Join(check("busyCalendars", u))
		if err != nil {
			return nil, err
		}
	}
	for _, w := range in.Webhooks {
		if err := check("webhooks", w.URL); err != nil {
			return nil, err
		}
	}
	if in.CalDAV != nil {
		if err := check("caldav", in.CalDAV.URL); err != nil {
			return nil, err
		}
	}
	if changed {
		raw, _ := json.MarshalIndent(in, "", "  ")
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
			return nil, err
		}
		if err := os.Rename(tmp, path); err != nil {
			return nil, err
		}
	}
	return in, nil
}

func sign(key, msg string) string {
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(msg))
	return hex.EncodeToString(m.Sum(nil))
}

// Links in E-Mails tragen Termin, Rolle ("gast" oder "inhaber") und Signatur.
func (in *Integrations) token(id, role string) string {
	return id + "." + role + "." + sign(in.LinkKey, "termin|"+id+"|"+role)
}

func (in *Integrations) verify(token string) (id, role string, ok bool) {
	p := strings.Split(token, ".")
	if len(p) != 3 || p[1] != "gast" && p[1] != "inhaber" {
		return "", "", false
	}
	return p[0], p[1], hmac.Equal([]byte(token), []byte(in.token(p[0], p[1])))
}
