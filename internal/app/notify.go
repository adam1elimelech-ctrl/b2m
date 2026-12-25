package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/lib/pq"
)

// Notifications: every event is stored in-app first, then delivered on the channels each resident chose
// (web push, email, WhatsApp), never during their quiet hours.

type notice struct {
	Kind     string // votes | discussion | updates | city | digest
	Title    string
	Body     string
	URL      string // in-app path, e.g. /app?open=item:12
	Collapse bool   // skip residents who already have an unread notice with the same kind and URL
	Force    bool   // ignore quiet hours (only for a test the resident asked for)
}

type notifyPrefs struct {
	Push     bool            `json:"push"`
	Email    bool            `json:"email"`
	WhatsApp bool            `json:"whatsapp"`
	Quiet    bool            `json:"quiet"`
	Shabbat  bool            `json:"shabbat"`
	Kinds    map[string]bool `json:"kinds"`
}

var noticeKinds = []string{"votes", "discussion", "updates", "city", "digest"}

func defaultPrefs() notifyPrefs {
	return notifyPrefs{Push: true, Quiet: true, Kinds: map[string]bool{"votes": true, "discussion": true, "updates": true, "city": true, "digest": true}}
}

func (p notifyPrefs) wants(kind string) bool {
	if kind == "updates" {
		return true // personal updates (your document, your proposal) are always shown in the app
	}
	v, ok := p.Kinds[kind]
	return !ok || v
}

// quietNow reports whether external channels should wait: 22:00–07:00, and optionally Shabbat.
func (p notifyPrefs) quietNow(t time.Time) bool {
	if loc, err := time.LoadLocation("Asia/Jerusalem"); err == nil {
		t = t.In(loc)
	}
	h := t.Hour()
	if p.Quiet && (h >= 22 || h < 7) {
		return true
	}
	if p.Shabbat && ((t.Weekday() == time.Friday && h >= 16) || (t.Weekday() == time.Saturday && h < 20)) {
		return true
	}
	return false
}

// notify stores the notice for every resident returned by sel (a query yielding resident ids; its own
// placeholders start at $5) and delivers it in the background.
func (a *App) notify(ctx context.Context, n notice, sel string, args ...any) {
	if a == nil || a.DB == nil {
		return
	}
	q := `insert into notifications (resident_id, kind, title, body, url)
		select r.id, $1, $2, $3, $4 from residents r
		where r.deleted_at is null and r.id in (` + sel + `)
		and ($1 = 'updates' or coalesce((r.notify->'kinds'->>$1)::boolean, true))`
	if n.Collapse {
		q += ` and not exists (select 1 from notifications x where x.resident_id = r.id and x.kind = $1 and x.url = $4 and x.read_at is null)`
	}
	q += ` returning resident_id`
	all := append([]any{n.Kind, clipRunes(n.Title, 120), clipRunes(n.Body, 300), n.URL}, args...)
	rows, err := a.DB.QueryContext(ctx, q, all...)
	if err != nil {
		a.Log.Warn("notify insert", "err", err, "kind", n.Kind)
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	if len(ids) > 0 {
		go a.deliver(ids, n)
	}
}

func (a *App) notifyOne(ctx context.Context, residentID string, n notice) {
	a.notify(ctx, n, "select $5::uuid", residentID)
}

type recipient struct {
	id    string
	prefs notifyPrefs
	phone []byte
	email []byte
}

func (a *App) deliver(ids []string, n notice) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	rows, err := a.DB.QueryContext(ctx, "select id, notify, phone_enc, email_enc from residents where id = any($1::uuid[]) and deleted_at is null", pq.Array(ids))
	if err != nil {
		a.Log.Warn("notify deliver", "err", err)
		return
	}
	var list []recipient
	for rows.Next() {
		var rc recipient
		var pj []byte
		if rows.Scan(&rc.id, &pj, &rc.phone, &rc.email) != nil {
			continue
		}
		rc.prefs = defaultPrefs()
		_ = json.Unmarshal(pj, &rc.prefs)
		list = append(list, rc)
	}
	rows.Close()
	now := time.Now()
	jobs := make(chan recipient)
	var wg sync.WaitGroup
	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for rc := range jobs {
				a.deliverOne(ctx, rc, n)
			}
		}()
	}
	for _, rc := range list {
		if !rc.prefs.wants(n.Kind) || (!n.Force && rc.prefs.quietNow(now)) {
			continue
		}
		jobs <- rc
	}
	close(jobs)
	wg.Wait()
}

// tapURL marks links opened from a notification, so the app opens the item without the share-style vote popup.
func tapURL(u string) string {
	if strings.Contains(u, "?open=") {
		return u + "&n=1"
	}
	return u
}

func (a *App) absURL(path string) string {
	base := strings.TrimRight(a.Cfg.BaseURL, "/")
	if path == "" {
		path = "/app"
	}
	return base + tapURL(path)
}

func (a *App) deliverOne(ctx context.Context, rc recipient, n notice) {
	if rc.prefs.Push {
		payload, _ := json.Marshal(map[string]string{"title": n.Title, "body": n.Body, "url": tapURL(n.URL), "tag": n.Kind + ":" + n.URL})
		rows, err := a.DB.QueryContext(ctx, "select id, endpoint, p256dh, auth from push_subs where resident_id = $1", rc.id)
		if err == nil {
			type sub struct {
				id                int64
				ep, p256dh, authK string
			}
			var subs []sub
			for rows.Next() {
				var s sub
				if rows.Scan(&s.id, &s.ep, &s.p256dh, &s.authK) == nil {
					subs = append(subs, s)
				}
			}
			rows.Close()
			for _, s := range subs {
				err := a.sendPush(ctx, s.ep, s.p256dh, s.authK, payload, n.Kind == "votes")
				switch {
				case err == errPushGone:
					_, _ = a.DB.ExecContext(ctx, "delete from push_subs where id = $1", s.id)
				case err != nil:
					a.Log.Warn("push", "err", err)
				default:
					_, _ = a.DB.ExecContext(ctx, "update push_subs set last_ok = now() where id = $1", s.id)
				}
			}
		}
	}
	if rc.prefs.Email && len(rc.email) > 0 && a.Cfg.ResendKey != "" {
		if addr, err := a.openPhone(rc.email); err == nil {
			if err := a.sendEmail(ctx, addr, n); err != nil {
				a.Log.Warn("email", "err", err)
			}
		}
	}
	if rc.prefs.WhatsApp && len(rc.phone) > 0 && a.Cfg.WAToken != "" && a.Cfg.WAPhoneID != "" {
		if ph, err := a.openPhone(rc.phone); err == nil {
			if err := a.sendWhatsApp(ctx, ph, n); err != nil {
				a.Log.Warn("whatsapp", "err", err)
			}
		}
	}
}

// ---------- email (Resend) ----------

var emailTpl = template.Must(template.New("m").Parse(`<!doctype html><html lang="he" dir="rtl"><body style="margin:0;background:#f5f1ea;font-family:Arial,Helvetica,sans-serif;color:#1d1b26">
<table role="presentation" width="100%" cellpadding="0" cellspacing="0"><tr><td align="center" style="padding:24px 12px">
<table role="presentation" width="100%" style="max-width:520px;background:#fff;border-radius:16px;overflow:hidden" cellpadding="0" cellspacing="0">
<tr><td style="background:#1d1b26;padding:18px 22px;color:#fff;font-size:20px;font-weight:bold">B2ME <span style="font-weight:normal;font-size:14px;opacity:.8">· אנחנו הכוח</span></td></tr>
<tr><td style="padding:24px 22px 8px;font-size:22px;font-weight:bold;line-height:1.3">{{.Title}}</td></tr>
<tr><td style="padding:0 22px 18px;font-size:16px;line-height:1.6;white-space:pre-line">{{.Body}}</td></tr>
<tr><td style="padding:0 22px 26px"><a href="{{.Link}}" style="display:inline-block;background:#ff5a4e;color:#fff;text-decoration:none;font-weight:bold;padding:12px 22px;border-radius:999px">לפתיחה ב-B2ME</a></td></tr>
<tr><td style="padding:14px 22px;background:#faf7f2;font-size:12px;color:#6b6676;line-height:1.5">קיבלת את ההודעה כי ביקשת התראות במייל. אפשר לשנות או לבטל בכל רגע: באפליקציה, בלשונית "אני" ← התראות.</td></tr>
</table></td></tr></table></body></html>`))

func (a *App) sendEmail(ctx context.Context, to string, n notice) error {
	var html bytes.Buffer
	if err := emailTpl.Execute(&html, map[string]string{"Title": n.Title, "Body": n.Body, "Link": a.absURL(n.URL)}); err != nil {
		return err
	}
	from := a.Cfg.EmailFrom
	if from == "" {
		from = "B2ME <onboarding@resend.dev>"
	}
	body, _ := json.Marshal(map[string]any{"from": from, "to": []string{to}, "subject": n.Title, "html": html.String(),
		"text": n.Title + "\n\n" + n.Body + "\n\n" + a.absURL(n.URL)})
	return a.postJSON(ctx, "https://api.resend.com/emails", "Bearer "+a.Cfg.ResendKey, body)
}

// ---------- WhatsApp (Meta Cloud API, approved template with two body parameters) ----------

func (a *App) sendWhatsApp(ctx context.Context, phone string, n notice) error {
	tpl := a.Cfg.WATemplate
	if tpl == "" {
		tpl = "b2me_update"
	}
	text := strings.TrimSpace(n.Body + " " + a.absURL(n.URL))
	body, _ := json.Marshal(map[string]any{
		"messaging_product": "whatsapp", "to": strings.TrimPrefix(phone, "+"), "type": "template",
		"template": map[string]any{"name": tpl, "language": map[string]string{"code": "he"},
			"components": []any{map[string]any{"type": "body", "parameters": []any{
				map[string]string{"type": "text", "text": clipRunes(n.Title, 60)},
				map[string]string{"type": "text", "text": clipRunes(text, 400)},
			}}}},
	})
	return a.postJSON(ctx, "https://graph.facebook.com/v21.0/"+a.Cfg.WAPhoneID+"/messages", "Bearer "+a.Cfg.WAToken, body)
}

var extClient = &http.Client{Timeout: 15 * time.Second}

func (a *App) postJSON(ctx context.Context, url, auth string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", auth)
	resp, err := extClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		var b bytes.Buffer
		_, _ = b.ReadFrom(http.MaxBytesReader(nil, resp.Body, 2000))
		return fmt.Errorf("%s: %d %s", url, resp.StatusCode, b.String())
	}
	return nil
}

// ---------- API ----------

func (a *App) notifyRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/notifications", a.h(a.apiNotifications))
	m.HandleFunc("POST /api/notifications/read", a.h(a.apiNotificationsRead))
	m.HandleFunc("GET /api/notify/prefs", a.h(a.apiNotifyPrefs))
	m.HandleFunc("PATCH /api/notify/prefs", a.h(a.apiNotifyPrefsSave))
	m.HandleFunc("POST /api/notify/test", a.h(a.apiNotifyTest))
	m.HandleFunc("POST /api/push/subscribe", a.h(a.apiPushSubscribe))
	m.HandleFunc("POST /api/push/unsubscribe", a.h(a.apiPushUnsubscribe))
	m.HandleFunc("GET /sw.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Service-Worker-Allowed", "/")
		_, _ = w.Write([]byte(serviceWorkerJS))
	})
}

func (a *App) apiNotifications(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.currentResident(r)
	if err != nil {
		return nil, err
	}
	if res == nil {
		return map[string]any{"items": []any{}, "unread": 0}, nil
	}
	items, err := a.queryJSON(r.Context(), `select id, kind, title, body, url, created_at, read_at is not null as read
		from notifications where resident_id = $1 order by created_at desc limit 40`, res.ID)
	if err != nil {
		return nil, err
	}
	var unread int
	_ = a.DB.QueryRowContext(r.Context(), "select count(*) from notifications where resident_id = $1 and read_at is null", res.ID).Scan(&unread)
	return map[string]any{"items": items, "unread": unread}, nil
}

func (a *App) apiNotificationsRead(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	var in struct {
		ID int64 `json:"id"`
	}
	_ = readJSON(r, &in)
	if in.ID > 0 {
		_, err = a.DB.ExecContext(r.Context(), "update notifications set read_at = now() where resident_id = $1 and id = $2 and read_at is null", res.ID, in.ID)
	} else {
		_, err = a.DB.ExecContext(r.Context(), "update notifications set read_at = now() where resident_id = $1 and read_at is null", res.ID)
	}
	return nil, err
}

func (a *App) loadPrefs(ctx context.Context, id string) (notifyPrefs, string, error) {
	var pj []byte
	var hint sql.NullString
	if err := a.DB.QueryRowContext(ctx, "select notify, email_hint from residents where id = $1", id).Scan(&pj, &hint); err != nil {
		return notifyPrefs{}, "", err
	}
	p := defaultPrefs()
	_ = json.Unmarshal(pj, &p)
	for _, k := range noticeKinds {
		if _, ok := p.Kinds[k]; !ok {
			p.Kinds[k] = true
		}
	}
	return p, hint.String, nil
}

func (a *App) prefsView(ctx context.Context, res *resident) (any, error) {
	p, hint, err := a.loadPrefs(ctx, res.ID)
	if err != nil {
		return nil, err
	}
	var subs int
	_ = a.DB.QueryRowContext(ctx, "select count(*) from push_subs where resident_id = $1", res.ID).Scan(&subs)
	return map[string]any{
		"prefs": p, "email_hint": hint, "push_key": a.vapid().public, "push_devices": subs, "phone_ok": res.PhoneOK,
		"channels": map[string]bool{"push": true, "email": a.Cfg.ResendKey != "", "whatsapp": a.Cfg.WAToken != "" && a.Cfg.WAPhoneID != ""},
	}, nil
}

func (a *App) apiNotifyPrefs(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	return a.prefsView(r.Context(), res)
}

var emailRe = regexp.MustCompile(`^[^\s@]{1,64}@[^\s@]{1,190}\.[A-Za-z]{2,24}$`)

func emailHint(e string) string {
	at := strings.LastIndex(e, "@")
	if at < 1 {
		return ""
	}
	return string([]rune(e[:at])[:1]) + "•••" + e[at:]
}

func (a *App) apiNotifyPrefsSave(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	var in struct {
		Push     *bool           `json:"push"`
		Email    *bool           `json:"email"`
		WhatsApp *bool           `json:"whatsapp"`
		Quiet    *bool           `json:"quiet"`
		Shabbat  *bool           `json:"shabbat"`
		Kinds    map[string]bool `json:"kinds"`
		Address  *string         `json:"email_address"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	ctx := r.Context()
	p, _, err := a.loadPrefs(ctx, res.ID)
	if err != nil {
		return nil, err
	}
	if in.Address != nil {
		addr := strings.ToLower(strings.TrimSpace(*in.Address))
		if addr == "" {
			if _, err := a.DB.ExecContext(ctx, "update residents set email_enc = null, email_hint = null where id = $1", res.ID); err != nil {
				return nil, err
			}
			p.Email = false
		} else {
			if !emailRe.MatchString(addr) || len(addr) > 120 {
				return nil, errf(400, "כתובת המייל לא נראית תקינה")
			}
			enc, err := a.sealPhone(addr)
			if err != nil {
				return nil, err
			}
			if _, err := a.DB.ExecContext(ctx, "update residents set email_enc = $2, email_hint = $3 where id = $1", res.ID, enc, emailHint(addr)); err != nil {
				return nil, err
			}
			p.Email = true
		}
	}
	if in.Push != nil {
		p.Push = *in.Push
	}
	if in.Email != nil {
		p.Email = *in.Email
	}
	if in.WhatsApp != nil {
		if *in.WhatsApp && !res.PhoneOK {
			return nil, errf(400, "כדי לקבל וואטסאפ צריך טלפון מאומת")
		}
		p.WhatsApp = *in.WhatsApp
	}
	if in.Quiet != nil {
		p.Quiet = *in.Quiet
	}
	if in.Shabbat != nil {
		p.Shabbat = *in.Shabbat
	}
	for _, k := range noticeKinds {
		if v, ok := in.Kinds[k]; ok && k != "updates" {
			p.Kinds[k] = v
		}
	}
	pj, _ := json.Marshal(p)
	if _, err := a.DB.ExecContext(ctx, "update residents set notify = $2 where id = $1", res.ID, pj); err != nil {
		return nil, err
	}
	return a.prefsView(ctx, res)
}

func (a *App) apiNotifyTest(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	var recent int
	_ = a.DB.QueryRowContext(r.Context(), "select count(*) from notifications where resident_id = $1 and url = '/app#test' and created_at > now() - interval '1 hour'", res.ID).Scan(&recent)
	if recent >= 3 {
		return nil, errf(429, "שלחנו כבר כמה בדיקות. נסה שוב בעוד שעה")
	}
	a.notifyOne(r.Context(), res.ID, notice{Kind: "updates", Title: "ההתראות עובדות 🎉", Body: "מעכשיו נעדכן אותך כשמשהו שחשוב לך זז. כוחנו באחדותנו!", URL: "/app#test", Force: true})
	return nil, nil
}

func (a *App) apiPushSubscribe(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	var in struct {
		Endpoint string `json:"endpoint"`
		Keys     struct {
			P256dh string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if len(in.Endpoint) > 1000 || !pushHostOK(in.Endpoint) {
		return nil, errf(400, "שירות ההתראות של הדפדפן לא נתמך")
	}
	pk, err1 := b64any(in.Keys.P256dh)
	ak, err2 := b64any(in.Keys.Auth)
	if err1 != nil || err2 != nil || len(pk) != 65 || len(ak) != 16 {
		return nil, errf(400, "מפתחות התראה לא תקינים")
	}
	if _, err := a.DB.ExecContext(r.Context(), `insert into push_subs (resident_id, endpoint, p256dh, auth) values ($1,$2,$3,$4)
		on conflict (endpoint) do update set resident_id = excluded.resident_id, p256dh = excluded.p256dh, auth = excluded.auth`,
		res.ID, in.Endpoint, in.Keys.P256dh, in.Keys.Auth); err != nil {
		return nil, err
	}
	// keep at most 10 devices per person
	_, _ = a.DB.ExecContext(r.Context(), `delete from push_subs where resident_id = $1 and id not in (select id from push_subs where resident_id = $1 order by created_at desc limit 10)`, res.ID)
	return a.prefsView(r.Context(), res)
}

func (a *App) apiPushUnsubscribe(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	var in struct {
		Endpoint string `json:"endpoint"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	_, err = a.DB.ExecContext(r.Context(), "delete from push_subs where resident_id = $1 and endpoint = $2", res.ID, in.Endpoint)
	return nil, err
}

// ---------- events ----------

var colorWords = map[string]string{"green": "פתוח להצבעה", "orange": "רגעים אחרונים לפני הכרעה", "red": "הוכרע ונעול", "gray": "נעצר"}

// onItemColor tells everyone who voted on an item that its status moved.
func (a *App) onItemColor(ctx context.Context, id int64, title, color, label string) {
	head := map[string]string{"orange": "⏳ רגעים אחרונים לפני ההכרעה", "red": "🔒 הוכרע: נושא שהצבעת עליו", "gray": "⏸ נעצר: נושא שהצבעת עליו", "green": "🟢 חזר להצבעה: נושא שהצבעת עליו"}[color]
	if head == "" {
		return
	}
	body := clipRunes(title, 140)
	if label != "" {
		body += "\nהסטטוס עכשיו: " + label
	} else {
		body += "\n" + colorWords[color]
	}
	a.notify(ctx, notice{Kind: "votes", Title: head, Body: body, URL: fmt.Sprintf("/app?open=item:%d", id)},
		"select resident_id from civic_votes where item_id = $5", id)
}

// onComment tells people who already took part in a discussion that someone answered.
func (a *App) onComment(ctx context.Context, target, author, firstName, city, body string) {
	m := targetRe.FindStringSubmatch(target)
	if m == nil {
		return
	}
	var title string
	if m[1] == "item" {
		_ = a.DB.QueryRowContext(ctx, "select title from civic_items where id = $1", m[2]).Scan(&title)
	} else {
		_ = a.DB.QueryRowContext(ctx, "select title from issues where id = $1", m[2]).Scan(&title)
	}
	a.notify(ctx, notice{Kind: "discussion", Title: "💬 תגובה חדשה בדיון שהשתתפת בו", Body: clipRunes(title, 90) + "\n" + firstName + " מ" + city + ": " + clipRunes(body, 120),
		URL: "/app?open=" + target, Collapse: true},
		"select distinct resident_id from comments where target = $5 and resident_id is not null and resident_id <> $6::uuid and not hidden", target, author)
}

// onIssueUpdate tells a proposal's author and voters about an official response or a new stage.
func (a *App) onIssueUpdate(ctx context.Context, id int64, head, body string) {
	var title string
	_ = a.DB.QueryRowContext(ctx, "select title from issues where id = $1", id).Scan(&title)
	a.notify(ctx, notice{Kind: "updates", Title: head, Body: clipRunes(title, 100) + "\n" + clipRunes(body, 180), URL: fmt.Sprintf("/app?open=issue:%d", id)},
		"select author_id from issues where id = $5 and author_id is not null union select resident_id from votes where issue_id = $5", id)
}

// onCityTopic announces a newly published city topic to the people of that city.
func (a *App) onCityTopic(ctx context.Context, id int64) {
	var title, city string
	var summary sql.NullString
	if err := a.DB.QueryRowContext(ctx, "select title, coalesce(city,''), summary from civic_items where id = $1 and published and kind in ('city','news')", id).Scan(&title, &city, &summary); err != nil || city == "" {
		return
	}
	a.notify(ctx, notice{Kind: "city", Title: "🏙 נושא חדש ב" + city + ": מה דעתך?", Body: clipRunes(title, 120) + "\n" + clipRunes(summary.String, 140), URL: fmt.Sprintf("/app?open=item:%d", id), Collapse: true},
		"select id from residents where city = $5 and onboarded", city)
}

var issueStages = []string{"הצבעה", "מכתב נשלח", "תשובת הרשות", "בביצוע", "בוצע"}
