package content

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aureka-systems/soliton/internal/booking"
)

type Site struct {
	Name     string            `json:"-"` // Ordnername
	Dir      string            `json:"-"`
	Theme    string            `json:"theme"`
	Lang     string            `json:"lang"`
	Timezone string            `json:"timezone"`
	Domains  []string          `json:"domains"` // der erste Eintrag ist die Hauptadresse
	Public   bool              `json:"public"`  // false: Suchmaschinen werden ausgesperrt
	Tokens   map[string]string `json:"tokens"`  // Farben, die vom Theme abweichen
	Brand    Brand             `json:"brand"`
	SEO      SEO               `json:"seo"`
	Contact  Contact           `json:"contact"`
	Form     Form              `json:"form"`
	Booking  *booking.Config   `json:"booking"`
	Legal    []LegalPage       `json:"legal"`
	Blocks   []Block           `json:"blocks"`

	Location *time.Location `json:"-"`
}

type Brand struct {
	Name    string `json:"name"`
	Tagline string `json:"tagline"`
}

type SEO struct {
	Title       string `json:"title"`
	Description string `json:"description"`
}

type Contact struct {
	Email   string `json:"email"`
	Phone   string `json:"phone"`
	Address string `json:"address"`
}

// Form steuert das Kontaktformular. Ohne Empfänger wird kein Formular gezeigt.
type Form struct {
	Recipient     string `json:"recipient"`
	RetentionDays int    `json:"retentionDays"`
}

type LegalPage struct {
	Slug  string `json:"slug"`
	Title string `json:"title"`
	Text  string `json:"text"`
	Draft bool   `json:"draft"`
}

type Block struct {
	Type   string         `json:"type"`
	ID     string         `json:"id"`
	Nav    string         `json:"nav"`    // Text im Menü, leer: nicht im Menü
	Hidden bool           `json:"hidden"` // ausgeblendet, Inhalte bleiben erhalten
	Data   map[string]any `json:"data"`
}

func (s *Site) Visible() []Block {
	var out []Block
	for _, b := range s.Blocks {
		if !b.Hidden {
			out = append(out, b)
		}
	}
	return out
}

func (s *Site) Has(blockType string) bool {
	return slices.ContainsFunc(s.Visible(), func(b Block) bool { return b.Type == blockType })
}

func (s *Site) BaseURL() string { return "https://" + s.Domains[0] }

var (
	slugRe   = regexp.MustCompile(`^[a-z][a-z0-9-]{0,40}$`)
	domainRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z0-9-]{2,}$`)
	colorRe  = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	langRe   = regexp.MustCompile(`^[a-z]{2}(-[A-Z]{2})?$`)
	phoneRe  = regexp.MustCompile(`^\+?[0-9 ()/\-]{5,30}$`)
	imageRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\.(jpe?g|png|JPE?G|PNG)$`)
)

// Load liest und prüft eine Site. Alle Fehler werden gesammelt gemeldet.
func Load(dir string) (*Site, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "site.json"))
	if err != nil {
		return nil, err
	}
	s := &Site{Name: filepath.Base(dir), Dir: dir, Lang: "de-AT", Timezone: "Europe/Vienna"}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(s); err != nil {
		return nil, fmt.Errorf("%s/site.json: %w", s.Name, err)
	}
	if s.Form.RetentionDays == 0 {
		s.Form.RetentionDays = 90
	}
	if err := s.validate(); err != nil {
		return nil, fmt.Errorf("%s/site.json:\n%w", s.Name, err)
	}
	return s, nil
}

type problems struct{ errs []error }

func (p *problems) add(format string, a ...any) {
	p.errs = append(p.errs, fmt.Errorf("  "+format, a...))
}

func ValidEmail(v string) bool {
	a, err := mail.ParseAddress(v)
	return err == nil && a.Address == v && len(v) <= 254 && !strings.ContainsAny(v, "\r\n")
}

func (s *Site) validate() error {
	p := &problems{}
	if !slugRe.MatchString(s.Name) {
		p.add("Ordnername %q: nur Kleinbuchstaben, Ziffern und Bindestrich", s.Name)
	}
	if !slugRe.MatchString(s.Theme) {
		p.add("theme fehlt oder ist ungültig")
	}
	if !langRe.MatchString(s.Lang) {
		p.add("lang %q ist ungültig", s.Lang)
	}
	loc, err := time.LoadLocation(s.Timezone)
	if err != nil || s.Timezone == "" {
		p.add("timezone %q ist unbekannt", s.Timezone)
		loc = time.UTC
	}
	s.Location = loc
	if len(s.Domains) == 0 {
		p.add("domains braucht mindestens einen Eintrag")
	}
	for _, d := range s.Domains {
		if !domainRe.MatchString(d) {
			p.add("Domain %q ist ungültig", d)
		}
	}
	for k, v := range s.Tokens {
		if !slugRe.MatchString(k) || !colorRe.MatchString(v) {
			p.add("tokens.%s: nur Farben im Format #rrggbb", k)
		}
	}
	if s.Brand.Name == "" {
		p.add("brand.name fehlt")
	}
	if s.SEO.Title == "" {
		s.SEO.Title = s.Brand.Name
	}
	if s.Contact.Email != "" && !ValidEmail(s.Contact.Email) {
		p.add("contact.email ist ungültig")
	}
	if s.Contact.Phone != "" && !phoneRe.MatchString(s.Contact.Phone) {
		p.add("contact.phone ist ungültig")
	}
	if s.Form.Recipient != "" && !ValidEmail(s.Form.Recipient) {
		p.add("form.recipient ist ungültig")
	}
	if s.Form.RetentionDays < 1 || s.Form.RetentionDays > 3650 {
		p.add("form.retentionDays muss zwischen 1 und 3650 liegen")
	}

	ids := map[string]bool{}
	for _, b := range s.Blocks {
		if !slugRe.MatchString(b.ID) || b.ID == "inhalt" || b.ID == "navigation" {
			p.add("Block %q: id %q ist ungültig", b.Type, b.ID)
		}
		if ids[b.ID] {
			p.add("Block-id %q ist doppelt", b.ID)
		}
		ids[b.ID] = true
	}
	visible := map[string]bool{}
	for _, b := range s.Visible() {
		visible[b.ID] = true
	}
	if len(visible) == 0 {
		p.add("blocks: mindestens ein sichtbarer Block ist nötig")
	}
	for i := range s.Blocks {
		b := &s.Blocks[i]
		bt := blockType(b.Type)
		if bt == nil {
			p.add("Block %q: unbekannter Typ %q", b.ID, b.Type)
			continue
		}
		if b.Data == nil {
			b.Data = map[string]any{}
		}
		// Ein Link auf einen ausgeblendeten Block wäre für Besucher tot.
		targets := visible
		if b.Hidden {
			targets = ids
		}
		s.checkFields(p, b.ID, bt.Fields, b.Data, targets)
	}
	if s.Has("booking") && s.Booking == nil {
		p.add("Block booking braucht die Einstellungen unter booking")
	}
	if s.Booking != nil {
		if err := s.Booking.Validate(); err != nil {
			p.add("booking: %v", err)
		}
		if s.Form.Recipient == "" {
			p.add("booking braucht form.recipient, damit Buchungen ankommen")
		}
	}
	slugs := map[string]bool{"index": true}
	for _, l := range s.Legal {
		if !slugRe.MatchString(l.Slug) || slugs[l.Slug] || l.Title == "" || l.Text == "" {
			p.add("legal %q: slug (eindeutig), title und text sind nötig", l.Slug)
		}
		slugs[l.Slug] = true
	}
	if (s.Form.Recipient != "" || s.Booking != nil) && !slugs["datenschutz"] {
		p.add("Formular und Terminbuchung brauchen eine legal-Seite mit slug \"datenschutz\"")
	}
	return errors.Join(p.errs...)
}

// checkFields prüft Daten gegen den Vertrag und füllt fehlende Felder auf,
// damit Templates nie auf nicht vorhandene Felder treffen.
func (s *Site) checkFields(p *problems, path string, fields []Field, data map[string]any, ids map[string]bool) {
	known := map[string]bool{}
	for _, f := range fields {
		known[f.Name] = true
		at := path + "." + f.Name
		v, ok := data[f.Name]
		if !ok || v == nil {
			if f.Required {
				p.add("%s (%s) fehlt", at, f.Label)
			}
			data[f.Name] = nil
			if f.Kind == Text || f.Kind == LongText {
				data[f.Name] = ""
			}
			continue
		}
		switch f.Kind {
		case Text, LongText:
			t, ok := v.(string)
			switch {
			case !ok:
				p.add("%s muss Text sein", at)
			case f.Required && strings.TrimSpace(t) == "":
				p.add("%s (%s) ist leer", at, f.Label)
			case f.Max > 0 && utf8.RuneCountInString(t) > f.Max:
				p.add("%s ist länger als %d Zeichen", at, f.Max)
			case f.Kind == Text && strings.ContainsAny(t, "\r\n"):
				p.add("%s darf keinen Zeilenumbruch enthalten", at)
			}
		case Image:
			m, _ := v.(map[string]any)
			file, _ := m["file"].(string)
			alt, _ := m["alt"].(string)
			if !imageRe.MatchString(file) {
				p.add("%s: Dateiname %q ist ungültig (jpg oder png)", at, file)
			} else if _, err := os.Stat(filepath.Join(s.Dir, "media", file)); err != nil {
				p.add("%s: media/%s fehlt", at, file)
			}
			if strings.TrimSpace(alt) == "" {
				p.add("%s: Bildbeschreibung (alt) fehlt", at)
			}
		case Link:
			m, _ := v.(map[string]any)
			label, _ := m["label"].(string)
			target, _ := m["target"].(string)
			if label == "" {
				p.add("%s: label fehlt", at)
			}
			switch {
			case strings.HasPrefix(target, "#"):
				if !ids[target[1:]] {
					p.add("%s: Sprungziel %q gibt es nicht oder es ist ausgeblendet", at, target)
				}
			case strings.HasPrefix(target, "https://"), strings.HasPrefix(target, "mailto:"), strings.HasPrefix(target, "tel:"):
			default:
				p.add("%s: Ziel %q ist nicht erlaubt (#id, https://, mailto:, tel:)", at, target)
			}
		case List:
			l, ok := v.([]any)
			if !ok || (f.Required && len(l) == 0) {
				p.add("%s braucht mindestens einen Eintrag", at)
				continue
			}
			if f.Max > 0 && len(l) > f.Max {
				p.add("%s hat mehr als %d Einträge", at, f.Max)
			}
			for i, e := range l {
				m, ok := e.(map[string]any)
				if !ok {
					p.add("%s[%d] ist kein Eintrag", at, i)
					continue
				}
				s.checkFields(p, fmt.Sprintf("%s[%d]", at, i), f.Fields, m, ids)
			}
		}
	}
	for k := range data {
		if !known[k] {
			p.add("%s.%s ist kein bekanntes Feld", path, k)
		}
	}
}

// LoadAll lädt alle Sites unter root und verhindert doppelt vergebene Domains.
func LoadAll(root string) ([]*Site, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var sites []*Site
	var errs []error
	owner := map[string]string{}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		s, err := Load(filepath.Join(root, e.Name()))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, d := range s.Domains {
			if o := owner[d]; o != "" {
				errs = append(errs, fmt.Errorf("Domain %s ist bei %s und %s eingetragen", d, o, s.Name))
			}
			owner[d] = s.Name
		}
		sites = append(sites, s)
	}
	return sites, errors.Join(errs...)
}
