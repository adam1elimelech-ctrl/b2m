package app

// A topic can carry a gallery: extra photos and videos added by hand in the admin. Photos arrive
// already resized by the admin page (jpeg, plus a small thumbnail); videos are either a link
// (YouTube, Vimeo or an https file) or an uploaded mp4/webm of up to 30 MB. Stored files are
// served at /assets/m/<id>.<ext> with range support so video can seek.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const maxVideoBytes = 30 << 20

type mediaItem struct {
	ID      int64  `json:"id"`
	Kind    string `json:"kind"`
	URL     string `json:"url"`
	Thumb   string `json:"thumb,omitempty"`
	Embed   string `json:"embed,omitempty"`
	Caption string `json:"caption,omitempty"`
}

func (a *App) mediaRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /assets/m/{file}", a.serveMedia)
	g := func(pattern string, fn handlerFunc) { m.HandleFunc(pattern, a.h(a.adminOnly(fn))) }
	g("GET /admin/api/civic/{id}/media", a.admMediaList)
	g("POST /admin/api/civic/{id}/media", a.admMediaAdd)
	g("POST /admin/api/civic/{id}/media/video", a.admMediaVideo)
	g("POST /admin/api/media/{mid}/cover", a.admMediaCover)
	g("POST /admin/api/media/{mid}/move", a.admMediaMove)
	g("DELETE /admin/api/media/{mid}", a.admMediaDelete)
}

var mediaName = regexp.MustCompile(`^(\d+)(-thumb)?\.(jpg|mp4|webm)$`)

func (a *App) serveMedia(w http.ResponseWriter, r *http.Request) {
	m := mediaName.FindStringSubmatch(r.PathValue("file"))
	if m == nil {
		http.NotFound(w, r)
		return
	}
	col := "body"
	if m[2] != "" {
		col = "thumb"
	}
	var b []byte
	var mime sql.NullString
	var at time.Time
	if err := a.DB.QueryRowContext(r.Context(), "select "+col+", mime, created_at from topic_media where id=$1", m[1]).Scan(&b, &mime, &at); err != nil || len(b) == 0 {
		http.NotFound(w, r)
		return
	}
	ct := "image/jpeg"
	if col == "body" && mime.Valid {
		ct = mime.String
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeContent(w, r, "", at, bytes.NewReader(b))
}

// the gallery of one topic, in order; used by the public topic API and the admin
func (a *App) topicMedia(r *http.Request, itemID int64) []mediaItem {
	rows, err := a.DB.QueryContext(r.Context(), `select id, kind, coalesce(url,''), mime, thumb is not null, coalesce(caption,'')
		from topic_media where item_id=$1 order by sort, id`, itemID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := []mediaItem{}
	for rows.Next() {
		var it mediaItem
		var mime sql.NullString
		var hasThumb bool
		if rows.Scan(&it.ID, &it.Kind, &it.URL, &mime, &hasThumb, &it.Caption) != nil {
			continue
		}
		if it.URL == "" {
			ext := "jpg"
			if it.Kind == "video" {
				ext = map[string]string{"video/webm": "webm"}[mime.String]
				if ext == "" {
					ext = "mp4"
				}
			}
			it.URL = fmt.Sprintf("/assets/m/%d.%s", it.ID, ext)
		}
		if hasThumb {
			it.Thumb = fmt.Sprintf("/assets/m/%d-thumb.jpg", it.ID)
		}
		if it.Kind == "video" {
			it.Embed = videoEmbed(it.URL)
		}
		out = append(out, it)
	}
	return out
}

var fbHost = regexp.MustCompile(`(^|\.)(facebook\.com|fb\.watch|fb\.com)$`)
var igPost = regexp.MustCompile(`instagram\.com/(?:[A-Za-z0-9_.]+/)?(?:p|reel|reels|tv)/([A-Za-z0-9_-]+)`)
var ttVideo = regexp.MustCompile(`tiktok\.com/@[^/]+/video/(\d+)`)

// isSocialVideo: links that are videos even without a file ending
func isSocialVideo(u *url.URL) bool {
	h := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	return fbHost.MatchString(h) || strings.HasSuffix(h, "instagram.com") || strings.HasSuffix(h, "tiktok.com") ||
		strings.Contains(h, "youtu") || strings.HasSuffix(h, "vimeo.com")
}

// resolveShare follows a short share link (facebook.com/share/..., fb.watch, vm.tiktok.com) to the
// real post address, which is what the players need. Best effort: on any failure the link stays as is.
func resolveShare(ctx context.Context, raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	h := strings.ToLower(u.Hostname())
	short := strings.Contains(u.Path, "/share/") || strings.HasSuffix(h, "fb.watch") || strings.HasPrefix(h, "vm.tiktok.com") || strings.HasPrefix(h, "vt.tiktok.com")
	if !short {
		return raw
	}
	c := publicHTTP()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	cur := raw
	for i := 0; i < 4; i++ {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, cur, nil)
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36")
		req.Header.Set("Accept-Language", "he,en;q=0.8")
		res, err := c.Do(req)
		if err != nil {
			break
		}
		res.Body.Close()
		loc := res.Header.Get("Location")
		if res.StatusCode < 300 || res.StatusCode >= 400 || loc == "" {
			break
		}
		next, err := u.Parse(loc)
		if err != nil || next.Scheme != "https" {
			break
		}
		// facebook sends visitors without a session to the login page with the post in "next"
		if strings.Contains(next.Path, "/login") {
			if n := next.Query().Get("next"); strings.HasPrefix(n, "https://") {
				cur = n
			}
			break
		}
		cur, u = next.String(), next
	}
	return cur
}

var ytID = regexp.MustCompile(`(?:youtube\.com/(?:watch\?(?:.*&)?v=|shorts/|embed/|live/)|youtu\.be/)([A-Za-z0-9_-]{11})`)
var vimeoID = regexp.MustCompile(`vimeo\.com/(?:video/)?(\d+)`)

// a YouTube or Vimeo page link -> its embeddable player address; "" for a direct file
func videoEmbed(u string) string {
	if m := ytID.FindStringSubmatch(u); m != nil {
		return "https://www.youtube-nocookie.com/embed/" + m[1] + "?rel=0&playsinline=1"
	}
	if m := vimeoID.FindStringSubmatch(u); m != nil {
		return "https://player.vimeo.com/video/" + m[1]
	}
	if m := igPost.FindStringSubmatch(u); m != nil {
		return "https://www.instagram.com/p/" + m[1] + "/embed"
	}
	if m := ttVideo.FindStringSubmatch(u); m != nil {
		return "https://www.tiktok.com/embed/v2/" + m[1]
	}
	if p, err := url.Parse(u); err == nil && fbHost.MatchString(strings.TrimPrefix(strings.ToLower(p.Hostname()), "www.")) {
		return "https://www.facebook.com/plugins/video.php?href=" + url.QueryEscape(u) + "&show_text=false&width=734"
	}
	return ""
}

func (a *App) admMediaList(w http.ResponseWriter, r *http.Request) (any, error) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var cover sql.NullString
	_ = a.DB.QueryRowContext(r.Context(), "select image_url from civic_items where id=$1", id).Scan(&cover)
	return map[string]any{"items": a.topicMedia(r, id), "cover": cover.String}, nil
}

type mediaIn struct {
	Kind    string `json:"kind"`
	URL     string `json:"url"`
	Full    string `json:"full"`
	Thumb   string `json:"thumb"`
	Caption string `json:"caption"`
	Cover   bool   `json:"cover"`
}

// a photo (resized jpeg from the admin page) or a link to a photo / video
func (a *App) admMediaAdd(w http.ResponseWriter, r *http.Request) (any, error) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	r.Body = http.MaxBytesReader(w, r.Body, 6<<20)
	var in mediaIn
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		return nil, errf(400, "גוף הבקשה לא תקין")
	}
	if in.Kind != "image" && in.Kind != "video" {
		return nil, errf(400, "סוג לא מוכר")
	}
	var body, thumb []byte
	var link, mime any
	if in.Full != "" {
		if in.Kind != "image" {
			return nil, errf(400, "סרטון מעלים כקובץ וידאו")
		}
		var err error
		if body, err = decodeJPEG(in.Full, "full", 3<<20); err != nil {
			return nil, err
		}
		if thumb, err = decodeJPEG(in.Thumb, "thumb", 400<<10); err != nil {
			return nil, err
		}
		mime = "image/jpeg"
	} else {
		u, err := url.Parse(strings.TrimSpace(in.URL))
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return nil, errf(400, "צריך קישור מלא שמתחיל ב-https")
		}
		if isSocialVideo(u) {
			in.Kind = "video"
		}
		link = resolveShare(r.Context(), u.String())
	}
	var mid int64
	err := a.DB.QueryRowContext(r.Context(), `insert into topic_media (item_id, kind, url, body, thumb, mime, caption, sort)
		values ($1,$2,$3,$4,$5,$6,nullif($7,''), coalesce((select max(sort)+1 from topic_media where item_id=$1),0)) returning id`,
		id, in.Kind, link, nilBytes(body), nilBytes(thumb), mime, clipRunes(strings.TrimSpace(in.Caption), 200)).Scan(&mid)
	if err != nil {
		return nil, err
	}
	if in.Cover && in.Kind == "image" {
		a.setCover(r, mid)
	}
	return map[string]any{"ok": true, "id": mid}, nil
}

func nilBytes(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return b
}

// an uploaded video file: the raw bytes in the body (Content-Type video/mp4 or video/webm)
func (a *App) admMediaVideo(w http.ResponseWriter, r *http.Request) (any, error) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	mime := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0]))
	if mime != "video/mp4" && mime != "video/webm" && mime != "video/quicktime" {
		return nil, errf(400, "אפשר להעלות סרטון MP4 או WebM")
	}
	if mime == "video/quicktime" {
		mime = "video/mp4"
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxVideoBytes+1))
	if err != nil || len(b) > maxVideoBytes {
		return nil, errf(413, "הסרטון גדול מ-30MB. אפשר להעלות אותו ליוטיוב ולהדביק קישור")
	}
	if len(b) < 2000 {
		return nil, errf(400, "קובץ הסרטון ריק")
	}
	var mid int64
	err = a.DB.QueryRowContext(r.Context(), `insert into topic_media (item_id, kind, body, mime, caption, sort)
		values ($1,'video',$2,$3,nullif($4,''), coalesce((select max(sort)+1 from topic_media where item_id=$1),0)) returning id`,
		id, b, mime, clipRunes(r.URL.Query().Get("caption"), 200)).Scan(&mid)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "id": mid}, nil
}

func (a *App) setCover(r *http.Request, mid int64) error {
	var item int64
	var kind, link string
	var hasBody bool
	if err := a.DB.QueryRowContext(r.Context(), "select item_id, kind, coalesce(url,''), body is not null from topic_media where id=$1", mid).Scan(&item, &kind, &link, &hasBody); err != nil {
		return errf(404, "לא נמצא")
	}
	if kind != "image" {
		return errf(400, "רק תמונה יכולה להיות התמונה הראשית")
	}
	u := link
	if hasBody {
		u = fmt.Sprintf("/assets/m/%d.jpg", mid)
	}
	_, err := a.DB.ExecContext(r.Context(), "update civic_items set image_url=$2, updated_at=now() where id=$1", item, u)
	return err
}

func (a *App) admMediaCover(w http.ResponseWriter, r *http.Request) (any, error) {
	mid, _ := strconv.ParseInt(r.PathValue("mid"), 10, 64)
	if err := a.setCover(r, mid); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

// move one place earlier (dir=-1) or later (dir=1)
func (a *App) admMediaMove(w http.ResponseWriter, r *http.Request) (any, error) {
	mid, _ := strconv.ParseInt(r.PathValue("mid"), 10, 64)
	dir := 1
	if r.URL.Query().Get("dir") == "-1" {
		dir = -1
	}
	var item int64
	if err := a.DB.QueryRowContext(r.Context(), "select item_id from topic_media where id=$1", mid).Scan(&item); err != nil {
		return nil, errf(404, "לא נמצא")
	}
	rows, err := a.DB.QueryContext(r.Context(), "select id from topic_media where item_id=$1 order by sort, id", item)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var x int64
		if rows.Scan(&x) == nil {
			ids = append(ids, x)
		}
	}
	rows.Close()
	for i, x := range ids {
		if x == mid && i+dir >= 0 && i+dir < len(ids) {
			ids[i], ids[i+dir] = ids[i+dir], ids[i]
			break
		}
	}
	for i, x := range ids {
		_, _ = a.DB.ExecContext(r.Context(), "update topic_media set sort=$2 where id=$1", x, i)
	}
	return map[string]any{"ok": true}, nil
}

func (a *App) admMediaDelete(w http.ResponseWriter, r *http.Request) (any, error) {
	mid, _ := strconv.ParseInt(r.PathValue("mid"), 10, 64)
	var item int64
	if err := a.DB.QueryRowContext(r.Context(), "delete from topic_media where id=$1 returning item_id", mid).Scan(&item); err != nil {
		return nil, errf(404, "לא נמצא")
	}
	// if it was the cover, the topic goes back to having no own photo
	_, _ = a.DB.ExecContext(r.Context(), "update civic_items set image_url=null where id=$1 and image_url=$2", item, fmt.Sprintf("/assets/m/%d.jpg", mid))
	return map[string]any{"ok": true}, nil
}
