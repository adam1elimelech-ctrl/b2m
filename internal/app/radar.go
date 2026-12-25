package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// The radar looks, once a night, for real public issues the official feeds don't cover:
// burning city problems, government decisions about a city, and budget allocations.
// Everything it finds is saved as a draft with its sources; nothing is published until an admin approves it.

type radarSettings struct {
	Enabled  bool     `json:"enabled"`
	Cities   []string `json:"cities"`
	MaxItems int      `json:"max_items"`
}

type radarItem struct {
	Kind        string `json:"kind"`
	Title       string `json:"title"`
	Summary     string `json:"summary"`
	City        string `json:"city"`
	Color       string `json:"color"`
	StatusLabel string `json:"status_label"`
	Category    string `json:"category"`
	AmountILS   *int64 `json:"amount_ils"`
	Subtype     string `json:"subtype"`
	Sources     []struct {
		Title string `json:"title"`
		URL   string `json:"url"`
	} `json:"sources"`
}

const radarPrompt = `אתה עורך חדשות ניטרלי של B2ME, פלטפורמה שבה תושבים מאומתים מצביעים על נושאים ציבוריים. התאריך היום: %s.
חפש ברשת נושאים אמיתיים ועדכניים (מהשבועיים האחרונים) בשלושה תחומים:
1. city – בעיות ונושאים בוערים בעיר %s שתושבים מדברים עליהם הרבה ועדיין לא נפתרו, או החלטות של העירייה וועדות התכנון שלה.
2. gov – החלטות ממשלה או הצעות שהממשלה דנה בהן ושנוגעות לאזרחים, במיוחד ל%s (תקציב, שטחי בנייה, תחבורה וכדומה).
3. budget – תקציבים והעברות תקציביות שאושרו או מתוכננים, גדולים וקטנים, עם הסכום אם פורסם.
כללים: רק עובדות שמופיעות במקורות אמינים (אתרי ממשלה, העירייה, הכנסת ועיתונות מוכרת). ניסוח ניטרלי לגמרי, בלי עמדה ובלי שמות תואר שיפוטיים. לא לכלול אנשים פרטיים, לא לכלול שמות של אנשים פרטיים, ולא נושאים של פלילים או ביטחון מבצעי.
color: "green" אם הנושא עדיין פתוח, "orange" אם ההחלטה צפויה בימים הקרובים, "red" אם כבר הוחלט או שהכסף כבר הועבר.
החזר בסוף רק מערך JSON תקין, בלי טקסט נוסף, של עד %d פריטים במבנה:
[{"kind":"city|gov|budget","title":"כותרת קצרה עד 90 תווים","summary":"תקציר ניטרלי של 1-3 משפטים","city":"שם העיר או null","color":"green|orange|red","status_label":"סטטוס קצר","category":"תחום","amount_ils":מספר או null,"sources":[{"title":"שם המקור","url":"https://..."}]}]`

var jsonArrayRe = regexp.MustCompile(`(?s)\[\s*\{.*\}\s*\]`)

func (a *App) RunRadar(ctx context.Context) (map[string]any, error) {
	var s radarSettings
	if err := a.freshSetting(ctx, "radar", &s); err != nil {
		return nil, fmt.Errorf("radar settings: %w", err)
	}
	if !s.Enabled {
		return map[string]any{"skipped": "הרדאר כבוי בהגדרות"}, nil
	}
	if a.Cfg.AnthropicKey == "" {
		return map[string]any{"skipped": "אין מפתח ANTHROPIC_API_KEY בשרת"}, nil
	}
	if len(s.Cities) == 0 { // the cities where residents actually live, biggest first
		rows, err := a.DB.QueryContext(ctx, "select city from residents where deleted_at is null and city is not null group by city order by count(*) desc limit 5")
		if err == nil {
			for rows.Next() {
				var c string
				if rows.Scan(&c) == nil {
					s.Cities = append(s.Cities, c)
				}
			}
			rows.Close()
		}
		if len(s.Cities) == 0 {
			s.Cities = []string{"ירושלים"}
		}
	}
	if s.MaxItems <= 0 || s.MaxItems > 15 {
		s.MaxItems = 8
	}
	runID, err := a.startRun(ctx, "radar")
	if err != nil {
		return nil, err
	}
	stats := map[string]any{}
	err = func() error {
		added := 0
		for _, city := range s.Cities {
			items, err := a.radarAsk(ctx, city, s.MaxItems)
			if errors.Is(err, errAIBudget) {
				stats["budget"] = "הגבלת התקציב היומי או החודשי של ה-AI הושגה"
				break
			}
			if err != nil {
				return err
			}
			for _, it := range items {
				ok, err := a.saveRadarItem(ctx, it, city)
				if err != nil {
					return err
				}
				if ok {
					added++
				}
			}
			stats[city] = len(items)
		}
		stats["new_drafts"] = added
		return nil
	}()
	a.endRun(runID, stats, err)
	return stats, err
}

func (a *App) radarAsk(ctx context.Context, city string, max int) ([]radarItem, error) {
	today := time.Now().In(israel()).Format("02.01.2006")
	return a.askJSON(ctx, "radar", fmt.Sprintf(radarPrompt, today, city, city, max))
}

// askJSON runs a prompt with web search and returns the JSON array of items at the end of the answer.
func (a *App) askJSON(ctx context.Context, kind, prompt string) ([]radarItem, error) {
	if !a.aiAllowed(ctx, kind) {
		return nil, errAIBudget
	}
	body, _ := json.Marshal(map[string]any{
		"model":      a.bitiModel(ctx),
		"max_tokens": 9000,
		"tools":      []map[string]any{{"type": "web_search_20250305", "name": "web_search", "max_uses": 5}}, // no user_location: Anthropic web search does not support country IL
		"messages":   []map[string]string{{"role": "user", "content": prompt}},
	})
	cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	req, _ := http.NewRequestWithContext(cctx, http.MethodPost, anthropicURL(), bytes.NewReader(body))
	req.Header.Set("x-api-key", a.Cfg.AnthropicKey)
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("content-type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		var e struct {
			Error struct{ Message string } `json:"error"`
		}
		_ = json.NewDecoder(res.Body).Decode(&e)
		return nil, fmt.Errorf("anthropic status %d: %s", res.StatusCode, e.Error.Message)
	}
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Usage aiUsage `json:"usage"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return nil, err
	}
	a.aiRecord(ctx, kind, out.Usage)
	var text strings.Builder
	for _, c := range out.Content {
		if c.Type == "text" {
			text.WriteString(c.Text)
		}
	}
	return parseRadarJSON(text.String())
}

// parseRadarJSON takes the JSON array out of the answer. When the answer was cut off (a long Hebrew
// list can reach max_tokens), it keeps every item that arrived whole.
func parseRadarJSON(t string) ([]radarItem, error) {
	var items []radarItem
	if m := jsonArrayRe.FindString(t); m != "" && json.Unmarshal([]byte(m), &items) == nil {
		return items, nil
	}
	start := strings.Index(t, "[")
	if start < 0 {
		return nil, fmt.Errorf("radar: no JSON in answer")
	}
	body := t[start:]
	for end := strings.LastIndex(body, "}"); end > 0; end = strings.LastIndex(body[:end], "}") {
		if json.Unmarshal([]byte(body[:end+1]+"]"), &items) == nil {
			return items, nil
		}
	}
	return nil, fmt.Errorf("radar: JSON in answer is broken")
}

func (a *App) saveRadarItem(ctx context.Context, it radarItem, defaultCity string, publish ...bool) (bool, error) {
	it.Title = strings.TrimSpace(it.Title)
	if utf8.RuneCountInString(it.Title) < 6 || (it.Kind != "city" && it.Kind != "gov" && it.Kind != "budget" && it.Kind != "news") {
		return false, nil
	}
	if it.Color != "green" && it.Color != "orange" && it.Color != "red" {
		it.Color = "green"
	}
	var sources []map[string]string
	for _, s := range it.Sources {
		if strings.HasPrefix(s.URL, "https://") {
			sources = append(sources, map[string]string{"title": strings.TrimSpace(s.Title), "url": s.URL})
		}
	}
	if len(sources) == 0 {
		return false, nil // no source, no item
	}
	city := strings.TrimSpace(it.City)
	if it.Kind == "city" && city == "" {
		city = defaultCity
	}
	if it.Kind == "news" {
		city = defaultCity // "" means national
		if it.Subtype != "רשתות חברתיות" {
			it.Subtype = "חדשות"
		}
	}
	if mr := moderate(it.Title + "\n" + it.Summary); mr.Block {
		return false, nil
	}
	if city == "null" {
		city = ""
	}
	sb, _ := json.Marshal(sources)
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(it.Kind+"|"+normTitle(it.Title))))[:24]
	var decided any
	if it.Color == "red" {
		decided = time.Now()
	}
	res, err := a.DB.ExecContext(ctx, `insert into civic_items (kind, source, external_id, title, summary, color, status_label, category, city, amount_ils, source_url, sources, published, decided_at, source_updated_at, subtype)
		values ($1,'radar',$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$14,$12,now(),$13) on conflict (source, external_id) do nothing`,
		it.Kind, key, it.Title, nz(&it.Summary), it.Color, nz(&it.StatusLabel), nz(&it.Category), nz(&city), it.AmountILS, sources[0]["url"], sb, decided, nz(&it.Subtype), len(publish) > 0 && publish[0])
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func normTitle(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

// ---------- news & social networks ----------

const newsPrompt = `אתה עורך ניטרלי ורגיש של B2ME, פלטפורמה שבה כל תושבי ישראל, מכל דת, מגדר, עדה ודעה, מצביעים בעד או נגד על נושאים ציבוריים. B2ME עצמה לא מביעה עמדה. התאריך היום: %s.
חפש ברשת, באתרי החדשות המובילים בישראל (בעברית, בערבית, ברוסית ובאנגלית) וברשתות החברתיות, נושאים ציבוריים שמדברים עליהם בשבועות האחרונים %s.
תחום החיפוש הפעם: %s.
כל נושא ציבורי שיש עליו ויכוח או החלטה שממתינה מתאים, גם נושאים שנויים במחלוקת (למשל דת ומדינה, גיוס, מערכת המשפט, כלכלה), כל עוד הוא מנוסח כמדיניות שכל אזרח יכול להביע עליה דעה.
לכל נושא נסח הצעה אחת ברורה שאפשר להגיד עליה "בעד" או "נגד" (למשל "להאריך את שעות הפעילות של התחבורה הציבורית בלילות").
כללים מחייבים:
- ניטרליות מלאה: בלי עמדה, בלי שמות תואר שיפוטיים, בלי לייחס כוונות. בתקציר: רקע עובדתי במשפט אחד, ואז "התומכים אומרים ש..." ו"המתנגדים אומרים ש..." באיזון.
- בלי מועמדים, מפלגות או בחירות, בלי שמות של אנשים פרטיים, ובלי ניסוח שפוגע או מכליל קבוצה כלשהי (דת, עדה, לאום, מגדר, נטייה).
- רגישות: בלי פיגועים, מוות, נפגעים, פשיעה, אסונות או מבצעים צבאיים. מדיניות אזרחית בנושאי ביטחון (למשל מיגון או מילואים) מותרת.
- רק עובדות שמופיעות במקורות אמינים (אתרי ממשלה ורשויות, הכנסת ועיתונות מוכרת), עם קישור https אמיתי לכל נושא.
- אל תחזור על נושאים שכבר קיימים: %s
color: "green" אם הנושא פתוח, "orange" אם ההחלטה צפויה בימים הקרובים.
subtype: "חדשות" אם הנושא עלה בעיקר בעיתונות, או "רשתות חברתיות" אם הוא מדובר בעיקר ברשתות.
החזר בסוף רק מערך JSON תקין, בלי טקסט נוסף, של עד %d פריטים במבנה:
[{"title":"ההצעה, עד 90 תווים","summary":"רקע ניטרלי במשפט אחד, ואז: התומכים אומרים ש... המתנגדים אומרים ש...","category":"תחום","color":"green|orange","subtype":"חדשות|רשתות חברתיות","sources":[{"title":"שם המקור","url":"https://..."}]}]`

// newsThemes rotate night by night, so over a few weeks every area of public life is covered.
var newsThemes = []string{
	"יוקר המחיה, מחירים, מיסים ושכר", "דיור, שכר דירה, נדל\"ן ותכנון", "תחבורה, כבישים ותחבורה ציבורית", "בריאות ומערכת הבריאות",
	"חינוך, בתי ספר, גנים והשכלה גבוהה", "סביבה, אנרגיה, מים ואקלים", "טכנולוגיה, פרטיות, רשתות חברתיות ובינה מלאכותית",
	"רווחה, קצבאות, גיל שלישי ואנשים עם מוגבלות", "תעסוקה, עובדים, עסקים קטנים ועצמאים", "דת ומדינה, גיוס ושירות לאומי",
	"מערכת המשפט, שלטון החוק וזכויות האזרח", "צרכנות, בנקים, ביטוח ותקשורת", "חקלאות, מזון וביטחון תזונתי",
	"עורף, מיגון, מילואים ומשפחות", "ספורט, תרבות ותקשורת ציבורית", "שלטון מקומי, ארנונה ושירותים עירוניים",
}

type newsSettings struct {
	Enabled        bool  `json:"enabled"`
	MaxItems       int   `json:"max_items"`
	ThemesPerNight int   `json:"themes_per_night"`
	AutoPublish    *bool `json:"auto_publish"`
}

// RunNews finds topics people are talking about, nationally (by rotating themes) and in the cities where residents live.
// Items go live straight away unless the "news" setting has auto_publish: false, in which case they wait as drafts.
func (a *App) RunNews(ctx context.Context) (map[string]any, error) {
	var s newsSettings
	if err := a.freshSetting(ctx, "news", &s); err != nil {
		return nil, fmt.Errorf("news settings: %w", err)
	}
	if !s.Enabled {
		return map[string]any{"skipped": "החדשות כבויות בהגדרות"}, nil
	}
	if a.Cfg.AnthropicKey == "" {
		return map[string]any{"skipped": "אין מפתח ANTHROPIC_API_KEY בשרת"}, nil
	}
	if s.MaxItems <= 0 || s.MaxItems > 15 {
		s.MaxItems = 10
	}
	if s.ThemesPerNight <= 0 || s.ThemesPerNight > len(newsThemes) {
		s.ThemesPerNight = 2
	}
	publish := s.AutoPublish == nil || *s.AutoPublish
	type job struct{ city, theme string }
	var jobs []job
	day := int(time.Now().In(israel()).Unix() / 86400)
	for i := 0; i < s.ThemesPerNight; i++ {
		jobs = append(jobs, job{"", newsThemes[(day*s.ThemesPerNight+i)%len(newsThemes)]})
	}
	if rows, err := a.DB.QueryContext(ctx, "select city from residents where deleted_at is null and city is not null group by city order by count(*) desc limit 3"); err == nil {
		for rows.Next() {
			var c string
			if rows.Scan(&c) == nil {
				jobs = append(jobs, job{c, "כל נושא שמעסיק את תושבי העיר"})
			}
		}
		rows.Close()
	}
	runID, err := a.startRun(ctx, "news")
	if err != nil {
		return nil, err
	}
	stats := map[string]any{}
	added := 0
	for _, j := range jobs {
		if ctx.Err() != nil {
			break
		}
		where := "בכל הארץ"
		if j.city != "" {
			where = "בעיר " + j.city + " ובסביבתה"
		}
		var recent []string
		if rows, err := a.DB.QueryContext(ctx, "select title from civic_items where kind='news' and coalesce(city,'')=$1 order by created_at desc limit 80", j.city); err == nil {
			for rows.Next() {
				var t string
				if rows.Scan(&t) == nil {
					recent = append(recent, t)
				}
			}
			rows.Close()
		}
		avoid := "אין עדיין"
		if len(recent) > 0 {
			avoid = strings.Join(recent, " | ")
		}
		label := strings.TrimSpace(j.city + " " + j.theme)
		items, err := a.askJSON(ctx, "news", fmt.Sprintf(newsPrompt, time.Now().In(israel()).Format("02.01.2006"), where, j.theme, avoid, s.MaxItems))
		if errors.Is(err, errAIBudget) {
			stats["budget"] = "הגבלת התקציב היומי או החודשי של ה-AI הושגה"
			break
		}
		if err != nil {
			stats["error: "+label] = err.Error()
			continue
		}
		for _, it := range items {
			it.Kind, it.City = "news", j.city
			if it.Color != "orange" {
				it.Color = "green"
			}
			ok, err := a.saveRadarItem(ctx, it, j.city, publish)
			if err != nil {
				a.endRun(runID, stats, err)
				return stats, err
			}
			if ok {
				added++
			}
		}
		stats[label] = len(items)
	}
	stats["new_items"] = added
	stats["published"] = publish
	a.endRun(runID, stats, nil)
	return stats, nil
}

// freshSetting reads a setting, and if that fails (a dropped database connection, a stale cache)
// tries once more straight from the database, so a passing glitch is not reported as "disabled".
func (a *App) freshSetting(ctx context.Context, key string, v any) error {
	if err := a.setting(ctx, key, v); err == nil {
		return nil
	}
	a.dropSettingsCache()
	time.Sleep(300 * time.Millisecond)
	return a.setting(ctx, key, v)
}
