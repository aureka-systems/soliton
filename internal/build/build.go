// Package build erzeugt aus Inhalten und Theme eine rein statische Website.
package build

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/aureka-systems/soliton/internal/content"
)

const keepReleases = 5

type Theme struct {
	Name        string            `json:"-"`
	Label       string            `json:"label"`
	Description string            `json:"description"`
	Tokens      map[string]string `json:"tokens"`
}

func LoadTheme(themesDir, name string) (*Theme, error) {
	raw, err := os.ReadFile(filepath.Join(themesDir, name, "theme.json"))
	if err != nil {
		return nil, fmt.Errorf("Theme %q: %w", name, err)
	}
	t := &Theme{Name: name}
	if err := json.Unmarshal(raw, t); err != nil {
		return nil, fmt.Errorf("Theme %q: %w", name, err)
	}
	return t, nil
}

type page struct {
	Site  *content.Site
	Theme *Theme
	Legal *content.LegalPage
	Asset map[string]string
	Year  int
}

type blockView struct {
	content.Block
	Site *content.Site
}

// templates lädt zuerst die gemeinsamen Vorlagen und danach die des Themes.
// Ein Theme überschreibt nur, was es wirklich anders macht.
func templates(themesDir, theme string, funcs template.FuncMap) (*template.Template, error) {
	t := template.New("").Funcs(funcs).Option("missingkey=error")
	for _, dir := range []string{"base", theme} {
		files, err := filepath.Glob(filepath.Join(themesDir, dir, "templates", "*.html"))
		if err != nil {
			return nil, err
		}
		if len(files) > 0 {
			if t, err = t.ParseFiles(files...); err != nil {
				return nil, err
			}
		}
	}
	for _, b := range content.Blocks {
		if t.Lookup("block-"+b.Type) == nil {
			return nil, fmt.Errorf("Theme %q: Vorlage für Block %q fehlt", theme, b.Type)
		}
	}
	return t, nil
}

// Render baut eine Site vollständig in ein leeres Verzeichnis.
func Render(s *content.Site, themesDir, out string) error {
	theme, err := LoadTheme(themesDir, s.Theme)
	if err != nil {
		return err
	}
	for k := range s.Tokens {
		if _, ok := theme.Tokens[k]; !ok {
			return fmt.Errorf("Theme %q kennt die Farbe %q nicht", s.Theme, k)
		}
		theme.Tokens[k] = s.Tokens[k]
	}
	if err := os.MkdirAll(filepath.Join(out, "assets", "img"), 0o755); err != nil {
		return err
	}
	assets := map[string]string{}
	writeAsset := func(name string, data []byte) error {
		sum := sha256.Sum256(data)
		assets[name] = "/assets/" + name + "?v=" + hex.EncodeToString(sum[:5])
		return os.WriteFile(filepath.Join(out, "assets", name), data, 0o644)
	}
	css, err := stylesheet(s, theme, themesDir)
	if err != nil {
		return err
	}
	if err := writeAsset("style.css", css); err != nil {
		return err
	}
	for _, js := range []string{"site.js", "booking.js", "booking.css"} {
		b, err := os.ReadFile(filepath.Join(themesDir, "base", "assets", js))
		if err != nil {
			return err
		}
		if err := writeAsset(js, b); err != nil {
			return err
		}
	}

	icon := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><rect width="64" height="64" rx="12" fill="%s"/><text x="32" y="45" text-anchor="middle" font-family="sans-serif" font-weight="700" font-size="38" fill="%s">%s</text></svg>`,
		theme.Tokens["accent"], theme.Tokens["on-accent"], template.HTMLEscapeString(strings.ToUpper(string([]rune(s.Brand.Name)[:1]))))
	if err := writeAsset("icon.svg", []byte(icon)); err != nil {
		return err
	}

	cache := map[string]*Picture{}
	funcs := template.FuncMap{
		"paragraphs": func(v any) []string {
			t, _ := v.(string)
			var ps []string
			for _, p := range strings.Split(strings.ReplaceAll(t, "\r\n", "\n"), "\n\n") {
				if p = strings.TrimSpace(p); p != "" {
					ps = append(ps, p)
				}
			}
			return ps
		},
		"tel": func(v string) template.URL {
			return template.URL("tel:" + strings.NewReplacer(" ", "", "/", "", "-", "", "(", "", ")", "").Replace(v))
		},
		"href": func(v any) template.URL { u, _ := v.(string); return template.URL(u) }, // Ziel ist in content geprüft
		"last": func(i int, l any) bool { x, _ := l.([]any); return i == len(x)-1 },
		"inc":  func(i int) int { return i + 1 },
		"even": func(i int) bool { return i%2 == 0 },
		"picture": func(v any, sizes string, eager bool) (template.HTML, error) {
			m, ok := v.(map[string]any)
			if !ok {
				return "", nil
			}
			file := m["file"].(string)
			pic := cache[file]
			if pic == nil {
				var err error
				if pic, err = processImage(filepath.Join(s.Dir, "media", file), filepath.Join(out, "assets", "img")); err != nil {
					return "", err
				}
				cache[file] = pic
			}
			var set []string
			for _, x := range pic.Variants {
				set = append(set, fmt.Sprintf("%s %dw", x.Path, x.Width))
			}
			load := `loading="lazy" decoding="async"`
			if eager {
				load = `fetchpriority="high"`
			}
			mid := pic.Variants[min(1, len(pic.Variants)-1)]
			return template.HTML(fmt.Sprintf(`<img src="%s" srcset="%s" sizes="%s" width="%d" height="%d" alt="%s" %s>`,
				mid.Path, strings.Join(set, ", "), template.HTMLEscapeString(sizes), pic.Width, pic.Height,
				template.HTMLEscapeString(m["alt"].(string)), load)), nil
		},
	}
	var tpl *template.Template
	funcs["renderBlock"] = func(b content.Block) (template.HTML, error) {
		var buf bytes.Buffer
		err := tpl.ExecuteTemplate(&buf, "block-"+b.Type, blockView{b, s})
		return template.HTML(buf.String()), err
	}
	if tpl, err = templates(themesDir, s.Theme, funcs); err != nil {
		return err
	}

	render := func(name, file string, legal *content.LegalPage) error {
		var buf bytes.Buffer
		if err := tpl.ExecuteTemplate(&buf, name, page{s, theme, legal, assets, time.Now().In(s.Location).Year()}); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(out, file), buf.Bytes(), 0o644)
	}
	if err := render("page-home", "index.html", nil); err != nil {
		return err
	}
	for i := range s.Legal {
		if err := render("page-legal", s.Legal[i].Slug+".html", &s.Legal[i]); err != nil {
			return err
		}
	}
	for _, name := range []string{"404", "danke"} {
		if err := render("page-"+name, name+".html", nil); err != nil {
			return err
		}
	}
	robots := "User-agent: *\nDisallow: /\n"
	if s.Public {
		robots = "User-agent: *\nDisallow: /api/\nDisallow: /termin\nSitemap: " + s.BaseURL() + "/sitemap.xml\n"
		var sm strings.Builder
		sm.WriteString(`<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"><url><loc>` + s.BaseURL() + `/</loc></url>`)
		for _, l := range s.Legal {
			sm.WriteString(`<url><loc>` + s.BaseURL() + "/" + l.Slug + `.html</loc></url>`)
		}
		sm.WriteString("</urlset>\n")
		if err := os.WriteFile(filepath.Join(out, "sitemap.xml"), []byte(sm.String()), 0o644); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(out, "robots.txt"), []byte(robots), 0o644)
}

// contrast prüft die lesbaren Farbpaare, damit eigene Farben eines Kunden die
// Seite nie unlesbar machen (WCAG AA, 4,5 : 1).
func contrast(tokens map[string]string) error {
	lum := func(name string) float64 {
		var c [3]float64
		var r, g, b uint8
		fmt.Sscanf(tokens[name], "#%02x%02x%02x", &r, &g, &b)
		for i, v := range []uint8{r, g, b} {
			x := float64(v) / 255
			if x <= 0.04045 {
				c[i] = x / 12.92
			} else {
				c[i] = math.Pow((x+0.055)/1.055, 2.4)
			}
		}
		return 0.2126*c[0] + 0.7152*c[1] + 0.0722*c[2]
	}
	for _, p := range [][2]string{{"ink", "paper"}, {"ink", "surface"}, {"muted", "paper"}, {"muted", "surface"}, {"accent", "paper"}, {"accent", "surface"}, {"on-accent", "accent"}} {
		a, b := lum(p[0]), lum(p[1])
		if r := (max(a, b) + 0.05) / (min(a, b) + 0.05); r < 4.5 {
			return fmt.Errorf("Farben %s (%s) und %s (%s) haben zu wenig Kontrast: %.1f statt 4,5", p[0], tokens[p[0]], p[1], tokens[p[1]], r)
		}
	}
	return nil
}

func stylesheet(s *content.Site, theme *Theme, themesDir string) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(":root{")
	keys := make([]string, 0, len(theme.Tokens))
	for k := range theme.Tokens {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "--%s:%s;", k, theme.Tokens[k])
	}
	if err := contrast(theme.Tokens); err != nil {
		return nil, err
	}
	b.WriteString("}\n")
	for _, f := range []string{
		filepath.Join(themesDir, "base", "assets", "base.css"),
		filepath.Join(themesDir, "base", "assets", "booking.css"),
		filepath.Join(themesDir, s.Theme, "style.css"),
	} {
		raw, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	return b.Bytes(), nil
}

// Publish baut in ein neues Release und schaltet erst danach um. Schlägt der
// Build fehl, bleibt die bisherige Seite unverändert online.
func Publish(s *content.Site, themesDir, outRoot string) (string, error) {
	base := filepath.Join(outRoot, s.Name)
	releases := filepath.Join(base, "releases")
	if err := os.MkdirAll(releases, 0o755); err != nil {
		return "", err
	}
	id := time.Now().UTC().Format("20060102T150405.000000000")
	dir := filepath.Join(releases, id)
	if err := Render(s, themesDir, dir); err != nil {
		return "", errors.Join(err, os.RemoveAll(dir))
	}
	if err := Activate(base, id); err != nil {
		return "", err
	}
	return dir, prune(releases, id)
}

// Activate schaltet per atomarem Umbenennen auf ein vorhandenes Release um.
func Activate(base, id string) error {
	if id != filepath.Base(id) || strings.HasPrefix(id, ".") {
		return fmt.Errorf("Release %q ist ungültig", id)
	}
	if _, err := os.Stat(filepath.Join(base, "releases", id, "index.html")); err != nil {
		return fmt.Errorf("Release %q: %w", id, err)
	}
	tmp := filepath.Join(base, ".current-new")
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Symlink(filepath.Join("releases", id), tmp); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(base, "current"))
}

func Releases(base string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(base, "releases"))
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		ids = append(ids, e.Name())
	}
	slices.Sort(ids)
	return ids, nil
}

func prune(releases, active string) error {
	ids, err := Releases(filepath.Dir(releases))
	if err != nil {
		return err
	}
	for len(ids) > keepReleases {
		if ids[0] != active {
			if err := os.RemoveAll(filepath.Join(releases, ids[0])); err != nil {
				return err
			}
		}
		ids = ids[1:]
	}
	return nil
}
