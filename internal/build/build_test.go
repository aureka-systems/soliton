package build

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/aureka-systems/soliton/internal/content"
)

const root = "../.."

func themes(t *testing.T) (l []string) {
	files, _ := filepath.Glob(root + "/themes/*/theme.json")
	for _, f := range files {
		l = append(l, filepath.Base(filepath.Dir(f)))
	}
	if len(l) < 2 {
		t.Fatal("zu wenige Themes gefunden")
	}
	return
}

// Jede Site muss in jedem Theme alle Inhalte zeigen. Das ist die Zusage,
// auf der der Stilwechsel beruht.
func TestEveryThemeShowsAllContent(t *testing.T) {
	sites, err := content.LoadAll(root + "/sites")
	if err != nil {
		t.Fatal(err)
	}
	tags := regexp.MustCompile(`<[^>]*>`)
	for _, s := range sites {
		for _, th := range themes(t) {
			s.Theme, s.Tokens = th, nil
			out := t.TempDir()
			if err := Render(s, root+"/themes", out); err != nil {
				t.Fatalf("%s in %s: %v", s.Name, th, err)
			}
			raw, _ := os.ReadFile(out + "/index.html")
			html := string(raw)
			norm := func(v string) string { return strings.Join(strings.Fields(v), " ") }
			text := norm(strings.NewReplacer("&#34;", `"`, "&#39;", "'", "&amp;", "&", "&#43;", "+").Replace(tags.ReplaceAllString(html, " ")))
			var walk func(any)
			walk = func(v any) {
				switch x := v.(type) {
				case string:
					if strings.HasPrefix(x, "#") || strings.HasSuffix(x, ".jpg") {
						return
					}
					if x = norm(x); !strings.Contains(text, x) && !strings.Contains(html, x) {
						t.Errorf("%s in %s: %q fehlt", s.Name, th, x)
					}
				case map[string]any:
					for _, e := range x {
						walk(e)
					}
				case []any:
					for _, e := range x {
						walk(e)
					}
				}
			}
			for _, b := range s.Visible() {
				walk(b.Data)
			}
			if n := strings.Count(html, "<h1"); n != 1 {
				t.Errorf("%s in %s: %d h1", s.Name, th, n)
			}
			if strings.Contains(html, "ZgotmplZ") {
				t.Errorf("%s in %s: Template hat einen Wert verworfen", s.Name, th)
			}
			for _, m := range regexp.MustCompile(`(?:src|href)="(/assets/[^"?]+)`).FindAllStringSubmatch(html, -1) {
				if _, err := os.Stat(out + m[1]); err != nil {
					t.Errorf("%s in %s: %s fehlt", s.Name, th, m[1])
				}
			}
		}
	}
}

func demo(t *testing.T) *content.Site {
	s, err := content.Load(root + "/sites/praxis-lindenhof")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestContentIsEscaped(t *testing.T) {
	s, out := demo(t), t.TempDir()
	s.Blocks[0].Data["title"] = `<script>alert(1)</script>`
	s.Blocks[0].Data["image"].(map[string]any)["alt"] = `" onload="x`
	if err := Render(s, root+"/themes", out); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(out + "/index.html")
	if bytes.Contains(raw, []byte("<script>alert")) || bytes.Contains(raw, []byte(`" onload="x`)) {
		t.Fatal("Inhalt wurde als HTML ausgegeben")
	}
}

func TestUnreadableColorsRejected(t *testing.T) {
	s := demo(t)
	s.Tokens = map[string]string{"accent": "#ffee88"}
	if err := Render(s, root+"/themes", t.TempDir()); err == nil || !strings.Contains(err.Error(), "Kontrast") {
		t.Fatalf("got %v", err)
	}
}

func TestPublishKeepsOldSiteOnError(t *testing.T) {
	s, out := demo(t), t.TempDir()
	first, err := Publish(s, root+"/themes", out)
	if err != nil {
		t.Fatal(err)
	}
	s.Theme = "gibt-es-nicht"
	if _, err := Publish(s, root+"/themes", out); err == nil {
		t.Fatal("Fehler erwartet")
	}
	cur, _ := os.Readlink(filepath.Join(out, s.Name, "current"))
	if filepath.Base(cur) != filepath.Base(first) {
		t.Fatal("alte Fassung ist nicht mehr aktiv")
	}
	if l, _ := Releases(filepath.Join(out, s.Name)); len(l) != 1 {
		t.Fatalf("Reste eines gescheiterten Builds: %v", l)
	}
}

func TestPhotoIsRotatedAndStripped(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 60, 30)) // links rot, rechts blau
	for y := range 30 {
		for x := range 60 {
			c := color.RGBA{220, 0, 0, 255}
			if x >= 30 {
				c = color.RGBA{0, 0, 220, 255}
			}
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	jpeg.Encode(&buf, img, nil)
	tiff := []byte("II*\x00\x08\x00\x00\x00\x01\x00\x12\x01\x03\x00\x01\x00\x00\x00\x06\x00\x00\x00\x00\x00\x00\x00GPSGEHEIM")
	seg := append([]byte("Exif\x00\x00"), tiff...)
	raw := append([]byte{0xFF, 0xD8, 0xFF, 0xE1}, binary.BigEndian.AppendUint16(nil, uint16(len(seg)+2))...)
	raw = append(append(raw, seg...), buf.Bytes()[2:]...)
	dir := t.TempDir()
	os.WriteFile(dir+"/a.jpg", raw, 0o600)
	p, err := processImage(dir+"/a.jpg", dir)
	if err != nil {
		t.Fatal(err)
	}
	if p.Width != 30 || p.Height != 60 {
		t.Fatalf("Größe %d × %d", p.Width, p.Height)
	}
	out, _ := os.ReadFile(filepath.Join(dir, filepath.Base(p.Variants[0].Path)))
	if bytes.Contains(out, []byte("GEHEIM")) || bytes.Contains(out, []byte("Exif")) {
		t.Fatal("Metadaten sind noch enthalten")
	}
	got, _ := jpeg.Decode(bytes.NewReader(out))
	if r, _, b, _ := got.At(15, 10).RGBA(); r < b { // Orientierung 6: links wird oben
		t.Fatal("falsch gedreht")
	}
}
