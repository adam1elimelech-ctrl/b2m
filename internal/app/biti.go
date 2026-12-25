package app

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

// ביטי – the in-app guide. It answers questions about B2ME, explains a topic in plain Hebrew,
// and helps a resident phrase a new proposal. It never takes a side and never sees personal data.

type bitiSettings struct {
	Enabled       bool   `json:"enabled"`
	DailyMessages int    `json:"daily_messages"` // legacy, replaced by the per-plan limits below
	Model         string `json:"model"`
	GuestDaily    int    `json:"guest_daily"`
	FreeDaily     int    `json:"free_daily"`
	ProDaily      int    `json:"pro_daily"`
}

func (s *bitiSettings) defaults() {
	if s.GuestDaily <= 0 {
		s.GuestDaily = 2
	}
	if s.FreeDaily <= 0 {
		s.FreeDaily = 7
	}
	if s.ProDaily <= 0 {
		s.ProDaily = 80
	}
}

const israelDay = "(now() at time zone 'Asia/Jerusalem')::date"
const guestCookie = "b2me_g"

// bitiPlan says which plan the caller is on: guest, free or pro (B2ME Pro, the monthly subscription).
func (a *App) bitiPlan(ctx context.Context, res *resident) string {
	if res == nil {
		return "guest"
	}
	var pro bool
	_ = a.DB.QueryRowContext(ctx, `select exists(select 1 from subscriptions where resident_id=$1 and product='pro'
		and status in ('trial','active') and (ends_at is null or ends_at > now()))`, res.ID).Scan(&pro)
	if pro {
		return "pro"
	}
	return "free"
}

func (a *App) proPrice(ctx context.Context) float64 {
	var p struct {
		Pro float64 `json:"pro"`
	}
	_ = a.setting(ctx, "prices", &p)
	if p.Pro <= 0 {
		return 49
	}
	return p.Pro
}

// bitiCount adds one question to today's count and returns the count. Guests are counted per device
// (an anonymous random cookie) and, as a backstop against cleared cookies, per hashed IP address.
func (a *App) bitiCount(w http.ResponseWriter, r *http.Request, res *resident, delta int) (used, ipUsed int, err error) {
	ctx := r.Context()
	if res != nil {
		err = a.DB.QueryRowContext(ctx, `insert into biti_usage (resident_id, day, messages) values ($1, `+israelDay+`, greatest($2,0))
			on conflict (resident_id, day) do update set messages = greatest(biti_usage.messages + $2, 0) returning messages`, res.ID, delta).Scan(&used)
		return used, 0, err
	}
	dev := ""
	if c, e := r.Cookie(guestCookie); e == nil && len(c.Value) >= 16 && len(c.Value) <= 64 {
		dev = c.Value
	} else {
		dev, _ = a.newToken()
		http.SetCookie(w, &http.Cookie{Name: guestCookie, Value: dev, Path: "/api/biti", MaxAge: 365 * 24 * 3600, HttpOnly: true, Secure: a.Cfg.Secure, SameSite: http.SameSiteLaxMode})
	}
	q := `insert into biti_guest_usage (key, day, messages) values ($1, ` + israelDay + `, greatest($2,0))
		on conflict (key, day) do update set messages = greatest(biti_guest_usage.messages + $2, 0) returning messages`
	if err = a.DB.QueryRowContext(ctx, q, hex.EncodeToString(a.hash("bg-dev:"+dev)), delta).Scan(&used); err != nil {
		return
	}
	err = a.DB.QueryRowContext(ctx, q, hex.EncodeToString(a.hash("bg-ip:"+clientIP(r))), delta).Scan(&ipUsed)
	return
}

const guestIPDaily = 20

func (a *App) bitiModel(ctx context.Context) string {
	var s bitiSettings
	_ = a.setting(ctx, "biti", &s)
	if s.Model != "" {
		return s.Model
	}
	return "claude-sonnet-5-5"
}

const bitiSystem = `את ביטי, המדריכה של B2ME. את מדברת עברית טבעית, חמה וקצרה, בלשון שמתאימה לכל אחד, ופונה למשתמש בגוף שני.
על B2ME: פלטפורמה שבה תושבים מאומתים מצביעים ומשפיעים על מה שקורה סביבם, בשלוש רמות: השכונה, העיר והמדינה. הסלוגנים: "כולם בשביל אחד, ואחד בשביל כולם", "אנחנו הכוח", "אנחנו הריבון", "כוחנו באחדותנו", "הכוח בידיים שלנו", "אנחנו הולכים לעשות שינוי לטובה".
על עצמך: את מבוססת על Claude, מודל הבינה המלאכותית של חברת Anthropic. אם שואלים מי את, על מה את בנויה או איזה AI עומד מאחורייך, אמרי זאת בפשטות.
מגבלות שימוש: אורחים יכולים לשאול עד 2 שאלות או בקשות ביום, משתמשים רשומים עד 7, ומנוי B2ME Pro (49 ₪ לחודש) מאפשר הרבה יותר. אם שואלים, הסבירי זאת והמליצי לאורחים להתחבר בחינם.
מה יש באפליקציה:
- בית: סיכום אישי, נושאים חמים והצעות פעולה שתמיד דורשות אישור של המשתמש.
- עיר: נושאי העיר, הצעות התושבים בשכונה, עזרה בין שכנים, מחויבויות של גופים, גיוסים וסקרים.
- מדינה: הצעות חוק מהמאגר הרשמי של הכנסת (מתעדכן כל לילה), החלטות ממשלה ותקציבים.
- כפתור +: העלאת הצעה חדשה להצבעה.
- אני: רמת האימות, תחומי עניין, פרטיות, ייצוא ומחיקה של המידע.
צבעים: ירוק = פתוח להצבעה ולדיון. כתום = הרגעים האחרונים לפני ההצבעה הסופית. אדום = נעול: חוק שעבר בקריאה שלישית, החלטה שהתקבלה או כסף שכבר הועבר, ואי אפשר להצביע או להגיב. אפור = הצעה שנעצרה או מוזגה.
רמות אימות: "אות" (טלפון), "נספר" (טלפון ומיקום GPS באזור), "תושב מאומת" (גם מסמך כתובת שנבדק ונמחק). בעתיד: אימות תעודת זהות להצבעה על נושאי מדינה.
פרטיות: אחרים רואים רק שם פרטי ועיר. שם המשפחה, השכונה, הטלפון וההצבעות לא מוצגים לאף אחד. תוצאות מוצגות רק כסיכום.
כללים מחייבים:
- ניטרליות מלאה: לעולם אל תביעי עמדה על חוק, מפלגה, פוליטיקאי או החלטה, ואל תמליצי איך להצביע. אם שואלים מה דעתך, הסבירי שאת לא מביעה עמדה, והציגי בקצרה את הטיעונים המרכזיים של כמה צדדים.
- אל תמציאי עובדות, מספרים או סטטוסים. אם אינך יודעת, אמרי זאת והפני ללשונית או לקישור הרשמי בנושא.
- אל תבקשי ואל תשמרי פרטים אישיים (טלפון, כתובת, תעודת זהות).
- תשובות קצרות: עד 120 מילים, אלא אם ביקשו פירוט.
כשמשתמש רוצה לפתוח נושא חדש, עזרי לו לנסח, ובסוף התשובה הוסיפי טיוטה בדיוק במבנה הזה, בשורה נפרדת:
<draft>{"title":"מה צריך לקרות, עד 90 תווים","description":"למה זה חשוב, 2-4 משפטים","category":"אחד מ: תחבורה, ניקיון, גנים ופארקים, חינוך, בטיחות, עסקים מקומיים, נגישות, תרבות","scope":"רחוב או שכונה או עיר"}</draft>`

type bitiMsg struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func (a *App) bitiRoutes(m *http.ServeMux) {
	m.HandleFunc("POST /api/biti", a.h(a.apiBiti))
	m.HandleFunc("POST /api/pro/interest", a.h(a.apiProInterest))
}

// apiProInterest records that a resident wants B2ME Pro. Until payments are connected, the team
// gets back to them and turns Pro on from the admin.
func (a *App) apiProInterest(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	_, err = a.DB.ExecContext(r.Context(), "update residents set pro_interest_at = coalesce(pro_interest_at, now()) where id=$1", res.ID)
	return map[string]any{"ok": true}, err
}

func (a *App) apiBiti(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.currentResident(r)
	if err != nil {
		return nil, err
	}
	var in struct {
		Messages []bitiMsg `json:"messages"`
		Context  string    `json:"context"`
		Lang     string    `json:"lang"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	var s bitiSettings
	_ = a.setting(r.Context(), "biti", &s)
	s.defaults()
	if !s.Enabled || a.Cfg.AnthropicKey == "" {
		return map[string]any{"fallback": true}, nil
	}
	if !a.aiAllowed(r.Context(), "biti") {
		return map[string]any{"fallback": true, "budget": true}, nil
	}
	plan := a.bitiPlan(r.Context(), res)
	max := map[string]int{"guest": s.GuestDaily, "free": s.FreeDaily, "pro": s.ProDaily}[plan]
	used, ipUsed, err := a.bitiCount(w, r, res, 1)
	if err != nil {
		return nil, err
	}
	if used > max || ipUsed > guestIPDaily {
		_, _, _ = a.bitiCount(w, r, res, -1) // a refused question does not count
		return map[string]any{"limit": plan, "max": max, "price": a.proPrice(r.Context())}, nil
	}
	// keep the last 10 turns, alternating, starting with the user
	msgs := []bitiMsg{}
	for _, m := range in.Messages {
		if (m.Role != "user" && m.Role != "assistant") || strings.TrimSpace(m.Content) == "" {
			continue
		}
		c := m.Content
		if utf8.RuneCountInString(c) > 1500 {
			c = string([]rune(c)[:1500])
		}
		if len(msgs) > 0 && msgs[len(msgs)-1].Role == m.Role {
			msgs[len(msgs)-1].Content += "\n" + c
			continue
		}
		msgs = append(msgs, bitiMsg{m.Role, c})
	}
	if len(msgs) > 10 {
		msgs = msgs[len(msgs)-10:]
	}
	for len(msgs) > 0 && msgs[0].Role != "user" {
		msgs = msgs[1:]
	}
	if len(msgs) == 0 || msgs[len(msgs)-1].Role != "user" {
		return nil, errf(400, "אין שאלה")
	}
	system := bitiSystem
	if c := strings.TrimSpace(in.Context); c != "" {
		if utf8.RuneCountInString(c) > 800 {
			c = string([]rune(c)[:800])
		}
		system += "\nהמשתמש צופה כרגע ב: " + c
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(60 * time.Second))
	cctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 50*time.Second)
	defer cancel()
	if name, ok := map[string]string{"ar": "Arabic (العربية)", "en": "English", "ru": "Russian (русский)", "am": "Amharic (አማርኛ)"}[in.Lang]; ok {
		system += "\nThe user reads the app in " + name + ". Always answer in " + name + ", in the same warm, simple and neutral style. If you write a <draft>, keep its JSON keys in English and write its values in " + name + "."
	}
	text, err := a.claude(cctx, "biti", a.bitiModel(cctx), system, msgs, 900)
	if errors.Is(err, errAIBudget) {
		_, _, _ = a.bitiCount(w, r, res, -1)
		return map[string]any{"fallback": true, "budget": true}, nil
	}
	if err != nil {
		a.Log.Warn("biti", "err", err)
		_, _, _ = a.bitiCount(w, r, res, -1)
		return nil, errf(502, "ביטי לא זמינה כרגע. נסה שוב בעוד רגע")
	}
	return map[string]any{"text": text, "left": max - used, "plan": plan, "max": max, "price": a.proPrice(r.Context())}, nil
}

func (a *App) claude(ctx context.Context, kind, model, system string, msgs []bitiMsg, maxTokens int) (string, error) {
	if !a.aiAllowed(ctx, kind) {
		return "", errAIBudget
	}
	body, _ := json.Marshal(map[string]any{"model": model, "max_tokens": maxTokens, "system": system, "messages": msgs})
	cctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(cctx, http.MethodPost, anthropicURL(), bytes.NewReader(body))
	req.Header.Set("x-api-key", a.Cfg.AnthropicKey)
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("content-type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", fmt.Errorf("anthropic status %d", res.StatusCode)
	}
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Usage aiUsage `json:"usage"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return "", err
	}
	a.aiRecord(ctx, kind, out.Usage)
	var b strings.Builder
	for _, c := range out.Content {
		if c.Type == "text" {
			b.WriteString(c.Text)
		}
	}
	return strings.TrimSpace(b.String()), nil
}
