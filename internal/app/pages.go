package app

import (
	"bytes"
	"html"
	"io/fs"
	"net/http"
	"regexp"
)

// every link to /orgs, with the separator that follows it in running text
var orgsLinkRe = regexp.MustCompile(`<a [^>]*href="/orgs"[^>]*>[^<]*</a>( · )?`)

func (a *App) pageRoutes(m *http.ServeMux) {
	page := func(name string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			b, err := fs.ReadFile(a.Web, name)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			if name == "home.html" {
				b = homeSlogan(b, r)
			}
			if name != "admin.html" && (a.DB == nil || !a.modules(r.Context()).Orgs) {
				b = orgsLinkRe.ReplaceAll(b, nil)
			}
			// link previews (WhatsApp, Facebook) need absolute addresses
			if bytes.Contains(b, []byte("{{BASE}}")) {
				base := a.publicBase(r)
				b = bytes.ReplaceAll(b, []byte("{{BASE}}"), []byte(html.EscapeString(base)))
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			_, _ = w.Write(b)
		}
	}
	m.HandleFunc("GET /{$}", page("home.html"))
	m.HandleFunc("GET /app", page("index.html"))
	m.HandleFunc("GET /v/{id}", page("index.html"))
	m.HandleFunc("GET /orgs", page("orgs.html"))
	m.HandleFunc("GET /admin", page("admin.html"))
	m.HandleFunc("GET /privacy", page("privacy.html"))
	m.HandleFunc("GET /accessibility", page("accessibility.html"))
	sub, _ := fs.Sub(a.Web, "assets")
	assets := http.StripPrefix("/assets/", http.FileServerFS(sub))
	m.Handle("GET /assets/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		assets.ServeHTTP(w, r)
	}))
	m.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		if err := a.DB.PingContext(r.Context()); err != nil {
			http.Error(w, "db down", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	})
}
