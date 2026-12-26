package app

// Topic photos made outside the server (an admin's image tool) and stored in the database:
// a full photo, a square thumbnail and a 1200x630 share card per topic.
// They are served at /assets/t/<id>-<version>.jpg (plus -thumb / -share), so every new photo
// gets a new address and browsers may keep it forever.

import (
	"bytes"
	"io/fs"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

func (a *App) topicImageRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /assets/t/{file}", a.serveTopicImage)
	m.HandleFunc("GET /admin/grok", a.grokBridgePage)
	g := func(pattern string, fn handlerFunc) { m.HandleFunc(pattern, a.h(a.adminOnly(fn))) }
	g("GET /admin/api/topic-image/queue", a.admImageQueue)
	g("GET /admin/api/topic-image/source/{id}", a.admImageSource)
	g("POST /admin/api/topic-image", a.admSaveTopicImage)
}

var topicImgName = regexp.MustCompile(`^(\d+)-(\d+)(-thumb|-share)?\.jpg$`)

func (a *App) serveTopicImage(w http.ResponseWriter, r *http.Request) {
	m := topicImgName.FindStringSubmatch(r.PathValue("file"))
	if m == nil {
		http.NotFound(w, r)
		return
	}
	col := map[string]string{"": "photo", "-thumb": "thumb", "-share": "share"}[m[3]]
	var b []byte
	err := a.DB.QueryRowContext(r.Context(), "select "+col+" from topic_images where item_id=$1 and version=$2", m[1], m[2]).Scan(&b)
	if err != nil || len(b) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	_, _ = w.Write(b)
}

// a topic's photo address -> its share card, when it has one
func topicShareCard(photo string) (string, bool) {
	if strings.HasPrefix(photo, "/assets/t/") && strings.HasSuffix(photo, ".jpg") {
		return strings.TrimSuffix(photo, ".jpg") + "-share.jpg", true
	}
	return "", false
}

type queueItem struct {
	ID        int64   `json:"id"`
	Kind      string  `json:"kind"`
	Title     string  `json:"title"`
	Summary   string  `json:"summary"`
	Category  string  `json:"category"`
	City      string  `json:"city"`
	SourceURL string  `json:"source_url"`
	Image     string  `json:"image"`
	Shared    int     `json:"shared"`
	Sources   []any   `json:"sources"`
	Score     float64 `json:"-"`
}

// topics without a photo of their own: no photo, or a photo that other topics also use.
// News and city topics first, then the newest.
func (a *App) admImageQueue(w http.ResponseWriter, r *http.Request) (any, error) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := a.DB.QueryContext(r.Context(), `
		with p as (select image_url, count(*) n from civic_items where published and image_url is not null group by image_url)
		select c.id, c.kind, c.title, coalesce(c.summary, c.outcome, ''), coalesce(c.category,''), coalesce(c.city,''),
		       coalesce(c.source_url,''), coalesce(c.image_url,''), coalesce(p.n, 0), c.sources
		from civic_items c left join p on p.image_url = c.image_url
		where c.published and not exists (select 1 from topic_images t where t.item_id = c.id)
		  and (c.image_url is null or p.n > 1 or c.image_url like '/assets/topics/ai-bill-%')
		order by (c.kind in ('news','city')) desc, c.color = 'green' desc, coalesce(c.source_updated_at, c.created_at) desc
		limit $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []queueItem{}
	for rows.Next() {
		var q queueItem
		var src []byte
		if err := rows.Scan(&q.ID, &q.Kind, &q.Title, &q.Summary, &q.Category, &q.City, &q.SourceURL, &q.Image, &q.Shared, &src); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(src, &q.Sources)
		out = append(out, q)
	}
	var left, done int
	_ = a.DB.QueryRowContext(r.Context(), `
		with p as (select image_url, count(*) n from civic_items where published and image_url is not null group by image_url)
		select count(*) filter (where not exists (select 1 from topic_images t where t.item_id = c.id)
		         and (c.image_url is null or p.n > 1 or c.image_url like '/assets/topics/ai-bill-%')),
		       (select count(*) from topic_images)
		from civic_items c left join p on p.image_url = c.image_url where c.published`).Scan(&left, &done)
	return map[string]any{"items": out, "left": left, "done": done}, rows.Err()
}

// the original article's picture and title (og:image), to base the new photo on
func (a *App) admImageSource(w http.ResponseWriter, r *http.Request) (any, error) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var src string
	var sources []byte
	if err := a.DB.QueryRowContext(r.Context(), "select coalesce(source_url,''), sources from civic_items where id=$1", id).Scan(&src, &sources); err != nil {
		return nil, err
	}
	urls := []string{}
	if src != "" {
		urls = append(urls, src)
	}
	var list []struct {
		URL string `json:"url"`
	}
	_ = json.Unmarshal(sources, &list)
	for _, s := range list {
		if s.URL != "" && s.URL != src {
			urls = append(urls, s.URL)
		}
	}
	if len(urls) > 3 {
		urls = urls[:3]
	}
	for _, u := range urls {
		img, title, desc := fetchOG(r.Context(), u)
		if img != "" || title != "" {
			return map[string]string{"url": u, "image": img, "title": title, "description": desc}, nil
		}
	}
	return map[string]string{"url": firstOr(urls), "image": "", "title": "", "description": ""}, nil
}

func firstOr(s []string) string {
	if len(s) > 0 {
		return s[0]
	}
	return ""
}

var (
	ogImageRe = regexp.MustCompile(`(?is)<meta[^>]+(?:property|name)=["'](?:og:image|twitter:image)(?::src)?["'][^>]*>`)
	ogTitleRe = regexp.MustCompile(`(?is)<meta[^>]+property=["']og:title["'][^>]*>`)
	ogDescRe  = regexp.MustCompile(`(?is)<meta[^>]+(?:property|name)=["'](?:og:description|description)["'][^>]*>`)
	contentRe = regexp.MustCompile(`(?is)content=["']([^"']*)["']`)
)

func metaContent(re *regexp.Regexp, page string) string {
	tag := re.FindString(page)
	if m := contentRe.FindStringSubmatch(tag); m != nil {
		return strings.TrimSpace(htmlUnescape(m[1]))
	}
	return ""
}

func htmlUnescape(s string) string {
	return strings.NewReplacer("&amp;", "&", "&quot;", `"`, "&#39;", "'", "&#039;", "'", "&lt;", "<", "&gt;", ">").Replace(s)
}

// publicOnly refuses addresses inside private networks, so a topic's source link cannot reach our own systems.
var publicDialer = &net.Dialer{Timeout: 5 * time.Second, Control: nil}

func publicHTTP() *http.Client {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			for _, ip := range ips {
				if ip.IP.IsLoopback() || ip.IP.IsPrivate() || ip.IP.IsLinkLocalUnicast() || ip.IP.IsUnspecified() || ip.IP.IsLinkLocalMulticast() {
					continue
				}
				return publicDialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
			}
			return nil, errors.New("no public address")
		},
		TLSHandshakeTimeout: 5 * time.Second,
	}
	return &http.Client{Transport: tr, Timeout: 8 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > 4 || req.URL.Scheme != "https" && req.URL.Scheme != "http" {
				return errors.New("redirect refused")
			}
			return nil
		}}
}

func fetchOG(ctx context.Context, raw string) (img, title, desc string) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", raw, nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; B2MEbot/1.0; +https://b2me.info)")
	req.Header.Set("Accept-Language", "he,en;q=0.8")
	res, err := publicHTTP().Do(req)
	if err != nil {
		return
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 600<<10))
	page := string(b)
	img, title, desc = metaContent(ogImageRe, page), metaContent(ogTitleRe, page), metaContent(ogDescRe, page)
	if img != "" {
		if iu, err := res.Request.URL.Parse(img); err == nil {
			img = iu.String()
		}
	}
	return
}

type topicImageIn struct {
	ID     int64  `json:"id"`
	Full   string `json:"full"`
	Thumb  string `json:"thumb"`
	Share  string `json:"share"`
	Prompt string `json:"prompt"`
}

func decodeJPEG(s, name string, max int) ([]byte, error) {
	if i := strings.Index(s, ","); strings.HasPrefix(s, "data:") && i > 0 {
		s = s[i+1:]
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b) < 1000 || !bytes.HasPrefix(b, []byte{0xFF, 0xD8, 0xFF}) {
		return nil, errf(400, "תמונה לא תקינה (%s)", name)
	}
	if len(b) > max {
		return nil, errf(400, "התמונה גדולה מדי (%s)", name)
	}
	return b, nil
}

func (a *App) admSaveTopicImage(w http.ResponseWriter, r *http.Request) (any, error) {
	r.Body = http.MaxBytesReader(w, r.Body, 6<<20)
	var in topicImageIn
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		return nil, errf(400, "גוף הבקשה לא תקין")
	}
	full, err := decodeJPEG(in.Full, "full", 2<<20)
	if err != nil {
		return nil, err
	}
	thumb, err := decodeJPEG(in.Thumb, "thumb", 300<<10)
	if err != nil {
		return nil, err
	}
	share, err := decodeJPEG(in.Share, "share", 2<<20)
	if err != nil {
		return nil, err
	}
	ver := time.Now().Unix()
	tx, err := a.DB.BeginTx(r.Context(), nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(r.Context(), "update civic_items set image_url=$2, updated_at=now() where id=$1",
		in.ID, fmt.Sprintf("/assets/t/%d-%d.jpg", in.ID, ver))
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, sql.ErrNoRows
	}
	if _, err := tx.ExecContext(r.Context(), `insert into topic_images (item_id, version, photo, thumb, share, prompt)
		values ($1,$2,$3,$4,$5,$6)
		on conflict (item_id) do update set version=excluded.version, photo=excluded.photo, thumb=excluded.thumb,
		  share=excluded.share, prompt=excluded.prompt, updated_at=now()`,
		in.ID, ver, full, thumb, share, clipRunes(in.Prompt, 4000)); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "image_url": fmt.Sprintf("/assets/t/%d-%d.jpg", in.ID, ver)}, nil
}

// the bridge page talks to the image tool's tab with postMessage, so it gets its own policy:
// pictures from any https site (the original articles), blob: for received photos.
func (a *App) grokBridgePage(w http.ResponseWriter, r *http.Request) {
	b, err := readWeb(a, "grok.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; font-src https://fonts.gstatic.com; img-src 'self' data: blob: https:; connect-src 'self'; frame-ancestors 'none'")
	_, _ = w.Write(b)
}

func readWeb(a *App, name string) ([]byte, error) { return fs.ReadFile(a.Web, name) }
