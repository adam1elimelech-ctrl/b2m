package app

import (
	"database/sql"
	"html/template"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Share pages: /t/item/{id} and /t/issue/{id}. WhatsApp, Telegram and Facebook read the Open Graph tags
// (title + a designed card "מה דעתך? בעד / נגד"); people are sent on to the app, where a vote window opens.

var shareTpl = template.Must(template.New("share").Parse(`<!DOCTYPE html>
<html lang="he" dir="rtl"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}} · B2ME</title>
<meta name="description" content="{{.Desc}}">
<meta property="og:type" content="website">
<meta property="og:site_name" content="B2ME · אנחנו הכוח">
<meta property="og:title" content="{{.Title}}">
<meta property="og:description" content="{{.Desc}}">
<meta property="og:url" content="{{.URL}}">
<meta property="og:image" content="{{.Image}}">
<meta property="og:image:width" content="1200"><meta property="og:image:height" content="630">
<meta property="og:locale" content="he_IL">
<meta name="twitter:card" content="summary_large_image">
<meta name="theme-color" content="#0e4f4a">
<link rel="icon" href="/assets/favicon.svg" type="image/svg+xml">
<meta http-equiv="refresh" content="0; url={{.App}}">
<style>body{margin:0;min-height:100vh;display:grid;place-items:center;background:#0e4f4a;color:#fff;font:600 18px Assistant,Arial,sans-serif;text-align:center}a{color:#ffc857}</style>
</head><body><p>פותחים את הנושא ב-B2ME…<br><a href="{{.App}}">להמשך</a></p>
<script>location.replace({{.App}});</script></body></html>`))

func (a *App) shareRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /t/{kind}/{id}", a.sharePage)
}

func clipRunes(s string, n int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:n-1])) + "…"
}

func (a *App) sharePage(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || (kind != "item" && kind != "issue") {
		http.NotFound(w, r)
		return
	}
	var title, color string
	var summary, photo sql.NullString
	if kind == "item" {
		err = a.DB.QueryRowContext(r.Context(), "select title, color, coalesce(summary, outcome, status_label), image_url from civic_items where id=$1 and published", id).Scan(&title, &color, &summary, &photo)
	} else {
		color = "issue"
		err = a.DB.QueryRowContext(r.Context(), "select title, description from issues where id=$1", id).Scan(&title, &summary)
	}
	if err != nil {
		http.Redirect(w, r, "/app", http.StatusFound)
		return
	}
	base := a.publicBase(r)
	desc := "מה דעתך? בעד או נגד. הצבעה של תושבים מאומתים ב-B2ME. אנחנו הכוח."
	if summary.Valid && strings.TrimSpace(summary.String) != "" {
		desc = clipRunes(summary.String, 150) + " · מה דעתך? בעד או נגד."
	}
	image := "/assets/share-" + color + ".jpg"
	// a topic with its own photo has a 1200x630 card next to it: name.jpg -> name-share.jpg
	if card, ok := topicShareCard(photo.String); ok {
		image = card
	} else if card := strings.TrimSuffix(photo.String, ".jpg") + "-share.jpg"; photo.String != "" {
		if _, err := fs.Stat(a.Web, strings.TrimPrefix(card, "/")); err == nil {
			image = card
		}
	}
	data := map[string]any{
		"Title": clipRunes(title, 110),
		"Desc":  desc,
		"URL":   base + r.URL.Path,
		"Image": base + image,
		"App":   "/app?open=" + kind + ":" + strconv.FormatInt(id, 10),
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_ = shareTpl.Execute(w, data)
}
