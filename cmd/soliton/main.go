// soliton baut Kundenseiten und betreibt Kontaktformular und Terminverwaltung.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/aureka-systems/soliton/internal/build"
	"github.com/aureka-systems/soliton/internal/content"
	"github.com/aureka-systems/soliton/internal/mail"
	"github.com/aureka-systems/soliton/internal/store"
	"github.com/aureka-systems/soliton/internal/web"
)

const usage = `soliton <Befehl> [Optionen]

  check               Inhalte aller Sites prüfen
  build [site …]      Seiten bauen und veröffentlichen
  rollback <site>     auf das vorherige Release zurückschalten
  dev <site>          lokal ansehen, inklusive Formular und Terminen
  serve               Dienst für Formular und Termine starten
  keys <site>         Kalenderadresse und API-Schlüssel anzeigen
  retry <site>        gescheiterte Zustellungen erneut versuchen
  caddy               Caddyfile für alle Sites ausgeben
  schema              Blockvertrag als JSON ausgeben

Optionen gelten vor den Argumenten: -root . -data data -out out -addr :8080
`

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) < 2 {
		fmt.Print(usage)
		return nil
	}
	fl := flag.NewFlagSet("soliton", flag.ExitOnError)
	fl.Usage = func() { fmt.Print(usage) }
	root := fl.String("root", env("SOLITON_ROOT", "."), "Ordner mit sites/ und themes/")
	data := fl.String("data", env("SOLITON_DATA", "data"), "Datenbanken und Schlüssel")
	out := fl.String("out", env("SOLITON_OUT", "out"), "gebaute Seiten")
	addr := fl.String("addr", env("SOLITON_ADDR", ":8080"), "Adresse des Dienstes")
	upstream := fl.String("upstream", "soliton:8080", "Adresse des Dienstes aus Sicht von Caddy")
	plain := fl.Bool("http", false, "caddy: nur HTTP, wenn ein vorgelagerter Proxy HTTPS übernimmt")
	if err := fl.Parse(os.Args[2:]); err != nil {
		return err
	}
	sitesDir, themes := filepath.Join(*root, "sites"), filepath.Join(*root, "themes")
	one := func() (*content.Site, error) {
		if fl.NArg() != 1 {
			return nil, errors.New("genau eine Site angeben")
		}
		return content.Load(filepath.Join(sitesDir, filepath.Base(fl.Arg(0))))
	}

	switch os.Args[1] {
	case "schema":
		e := json.NewEncoder(os.Stdout)
		e.SetIndent("", "  ")
		return e.Encode(content.Blocks)
	case "check":
		sites, err := content.LoadAll(sitesDir)
		if err != nil {
			return err
		}
		for _, s := range sites {
			if _, err := build.LoadTheme(themes, s.Theme); err != nil {
				return err
			}
			fmt.Printf("%s: in Ordnung (%d Blöcke, Theme %s)\n", s.Name, len(s.Visible()), s.Theme)
		}
		return nil
	case "build":
		sites, err := content.LoadAll(sitesDir)
		if err != nil {
			return err
		}
		want := map[string]bool{}
		for _, a := range fl.Args() {
			want[a] = true
		}
		for _, s := range sites {
			if fl.NArg() > 0 && !want[s.Name] {
				continue
			}
			delete(want, s.Name)
			dir, err := build.Publish(s, themes, *out)
			if err != nil {
				return fmt.Errorf("%s: %w", s.Name, err)
			}
			fmt.Printf("%s: veröffentlicht (%s)\n", s.Name, filepath.Base(dir))
		}
		for n := range want {
			return fmt.Errorf("Site %q gibt es nicht", n)
		}
		return nil
	case "rollback":
		s, err := one()
		if err != nil {
			return err
		}
		base := filepath.Join(*out, s.Name)
		cur, err := os.Readlink(filepath.Join(base, "current"))
		if err != nil {
			return err
		}
		ids, err := build.Releases(base)
		if err != nil {
			return err
		}
		prev := ""
		for _, id := range ids {
			if id < filepath.Base(cur) {
				prev = id
			}
		}
		if prev == "" {
			return errors.New("es gibt kein älteres Release")
		}
		if err := build.Activate(base, prev); err != nil {
			return err
		}
		fmt.Printf("%s: zurück auf %s\n", s.Name, prev)
		return nil
	case "keys":
		s, err := one()
		if err != nil {
			return err
		}
		dir := filepath.Join(*data, s.Name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		in, err := web.LoadIntegrations(dir)
		if err != nil {
			return err
		}
		fmt.Printf("Kalender-Abo:    %s/api/calendar/%s.ics\nAPI-Schlüssel:   %s\nWebhook-Schlüssel: %s\nEinstellungen:   %s\n",
			s.BaseURL(), in.FeedToken, in.APIKey, in.WebhookSecret, filepath.Join(dir, "integrations.json"))
		return nil
	case "retry":
		s, err := one()
		if err != nil {
			return err
		}
		st, err := store.Open(filepath.Join(*data, s.Name, "soliton.db"))
		if err != nil {
			return err
		}
		defer st.Close()
		n, err := st.RetryFailed(time.Now())
		fmt.Printf("%d Zustellungen neu eingeplant\n", n)
		return err
	case "caddy":
		sites, err := content.LoadAll(sitesDir)
		if err != nil {
			return err
		}
		fmt.Print(caddyfile(sites, *upstream, *plain))
		return nil
	case "serve":
		sites, err := content.LoadAll(sitesDir)
		if err != nil {
			return err
		}
		if len(sites) == 0 {
			return errors.New("keine Sites gefunden")
		}
		s := &mail.SMTP{Host: os.Getenv("SOLITON_SMTP_HOST"), Port: env("SOLITON_SMTP_PORT", "587"), User: os.Getenv("SOLITON_SMTP_USER"),
			Password: os.Getenv("SOLITON_SMTP_PASSWORD"), From: os.Getenv("SOLITON_SMTP_FROM")}
		if s.Host == "" || !content.ValidEmail(s.From) {
			return errors.New("SOLITON_SMTP_HOST und SOLITON_SMTP_FROM sind nötig, sonst kämen Nachrichten nie an")
		}
		srv, err := web.New(sites, web.Options{DataRoot: *data, Sender: func(string) mail.Sender { return s }})
		if err != nil {
			return err
		}
		return listen(*addr, srv, srv)
	case "dev":
		s, err := one()
		if err != nil {
			return err
		}
		a := *addr
		if strings.HasPrefix(a, ":") {
			a = "127.0.0.1" + a
		}
		srv, err := web.New([]*content.Site{s}, web.Options{DataRoot: *data, DevBase: "http://" + a,
			Sender: func(dir string) mail.Sender { return mail.Folder(filepath.Join(dir, "mail")) }})
		if err != nil {
			return err
		}
		p := &preview{dir: s.Dir, themes: themes, out: *out, name: s.Name}
		if err := p.rebuild(); err != nil {
			return err
		}
		mux := http.NewServeMux()
		mux.Handle("/", p)
		mux.Handle("/api/", srv)
		mux.Handle("/termin", srv)
		fmt.Printf("%s: http://%s  (E-Mails landen in %s)\n", s.Name, a, filepath.Join(*data, s.Name, "mail"))
		return listen(a, mux, srv)
	}
	fmt.Print(usage)
	return fmt.Errorf("unbekannter Befehl %q", os.Args[1])
}

func listen(addr string, h http.Handler, srv *web.Server) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv.Run(ctx)
	hs := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: time.Minute}
	errc := make(chan error, 1)
	go func() { errc <- hs.ListenAndServe() }()
	var err error
	select {
	case err = <-errc:
		stop()
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err = hs.Shutdown(sctx)
	}
	srv.Close()
	return err
}

// preview baut die Seite neu, sobald sich Inhalte oder Theme geändert haben.
type preview struct {
	dir, themes, out, name string
	mu                     sync.Mutex
	built                  time.Time
}

func (p *preview) rebuild() error {
	var newest time.Time
	for _, d := range []string{p.dir, p.themes} {
		err := filepath.WalkDir(d, func(_ string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			fi, err := e.Info()
			if err == nil && fi.ModTime().After(newest) {
				newest = fi.ModTime()
			}
			return err
		})
		if err != nil {
			return err
		}
	}
	if !newest.After(p.built) {
		return nil
	}
	s, err := content.Load(p.dir)
	if err != nil {
		return err
	}
	if _, err := build.Publish(s, p.themes, p.out); err != nil {
		return err
	}
	p.built = newest
	return nil
}

func (p *preview) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	err := error(nil)
	if r.URL.Path == "/" || strings.HasSuffix(r.URL.Path, ".html") {
		err = p.rebuild()
	}
	p.mu.Unlock()
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.FileServer(http.Dir(filepath.Join(p.out, p.name, "current"))).ServeHTTP(w, r)
}

func caddyfile(sites []*content.Site, upstream string, plain bool) string {
	var b strings.Builder
	b.WriteString("# Erzeugt von `soliton caddy`. Nicht von Hand ändern.\n{\n\tadmin off\n")
	if plain { // nur hinter einem eigenen Proxy darf X-Forwarded-For zählen
		b.WriteString("\tservers {\n\t\ttrusted_proxies static private_ranges\n\t}\n")
	}
	b.WriteString("}\n")
	b.WriteString(`
(soliton) {
	encode zstd gzip
	header {
		Content-Security-Policy "default-src 'none'; img-src 'self'; style-src 'self'; script-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"
		X-Content-Type-Options nosniff
		Referrer-Policy strict-origin-when-cross-origin
		Permissions-Policy "camera=(), microphone=(), geolocation=()"
		-Server
	}
	@service path /api/* /termin
	handle @service {
		reverse_proxy ` + upstream + ` {
			header_up X-Real-IP {client_ip}
		}
	}
	handle {
		root * /srv/out/{args[0]}/current
		@versioned {
			path /assets/*
			query v=*
		}
		header @versioned Cache-Control "public, max-age=31536000, immutable"
		@images path /assets/img/*
		header @images Cache-Control "public, max-age=31536000, immutable"
		file_server
	}
	handle_errors 404 {
		root * /srv/out/{args[0]}/current
		rewrite * /404.html
		file_server
	}
}
`)
	scheme := ""
	if plain {
		scheme = "http://"
	}
	for _, s := range sites {
		fmt.Fprintf(&b, "\n%s%s {\n\timport soliton %s\n}\n", scheme, s.Domains[0], s.Name)
		for _, d := range s.Domains[1:] {
			fmt.Fprintf(&b, "\n%s%s {\n\tredir https://%s{uri} permanent\n}\n", scheme, d, s.Domains[0])
		}
	}
	return b.String()
}
