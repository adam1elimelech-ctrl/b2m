package app

import (
	"bytes"
	"context"
	"encoding/json"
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
	DailyMessages int    `json:"daily_messages"`
	Model         string `json:"model"`
}

func (a *App) bitiModel(ctx context.Context) string {
	var s bitiSettings
	_ = a.setting(ctx, "biti", &s)
	if s.Model != "" {
		return s.Model
	}
	return "claude-sonnet-5-5"
}

const bitiSystem = `את ביטי, המדריכה של B2ME. את מדברת עברית טבעית, חמה וקצרה, בלשון שמתאימה לכל אחד, ופונה למשתמש בגוף שני.
על B2ME: פלטפורמה שבה תושבים מאומתים מצביעים ומשפיעים על מה שקורה סביבם, בשלוש רמות: השכונה, העיר והמדינה. הסלוגנים: "אנחנו הכוח", "הכוח בידיים שלנו", "כוחנו באחדותנו".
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
}

func (a *App) apiBiti(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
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
	if !s.Enabled || a.Cfg.AnthropicKey == "" {
		return map[string]any{"fallback": true}, nil
	}
	if s.DailyMessages <= 0 {
		s.DailyMessages = 30
	}
	var used int
	if err := a.DB.QueryRowContext(r.Context(), `insert into biti_usage (resident_id, messages) values ($1, 1)
		on conflict (resident_id, day) do update set messages = biti_usage.messages + 1 returning messages`, res.ID).Scan(&used); err != nil {
		return nil, err
	}
	if used > s.DailyMessages {
		return nil, errf(429, "ביטי צריכה הפסקה קטנה. אפשר להמשיך לשוחח איתה מחר")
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
	text, err := a.claude(cctx, a.bitiModel(cctx), system, msgs, 900)
	if err != nil {
		a.Log.Warn("biti", "err", err)
		return nil, errf(502, "ביטי לא זמינה כרגע. נסה שוב בעוד רגע")
	}
	return map[string]any{"text": text, "left": s.DailyMessages - used}, nil
}

func (a *App) claude(ctx context.Context, model, system string, msgs []bitiMsg, maxTokens int) (string, error) {
	body, _ := json.Marshal(map[string]any{"model": model, "max_tokens": maxTokens, "system": system, "messages": msgs})
	cctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(cctx, http.MethodPost, "https://api.anthropic.com/v1/messages", bytes.NewReader(body))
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
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return "", err
	}
	var b strings.Builder
	for _, c := range out.Content {
		if c.Type == "text" {
			b.WriteString(c.Text)
		}
	}
	return strings.TrimSpace(b.String()), nil
}
