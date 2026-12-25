package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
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
	if err := a.setting(ctx, "radar", &s); err != nil || !s.Enabled {
		return map[string]any{"skipped": "radar disabled"}, nil
	}
	if a.Cfg.AnthropicKey == "" {
		return map[string]any{"skipped": "no ANTHROPIC_API_KEY"}, nil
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
	return a.askJSON(ctx, fmt.Sprintf(radarPrompt, today, city, city, max))
}

// askJSON runs a prompt with web search and returns the JSON array of items at the end of the answer.
func (a *App) askJSON(ctx context.Context, prompt string) ([]radarItem, error) {
	body, _ := json.Marshal(map[string]any{
		"model":      a.bitiModel(ctx),
		"max_tokens": 4000,
		"tools":      []map[string]any{{"type": "web_search_20250305", "name": "web_search", "max_uses": 8, "user_location": map[string]string{"type": "approximate", "country": "IL", "city": "Jerusalem", "timezone": "Asia/Jerusalem"}}},
		"messages":   []map[string]string{{"role": "user", "content": prompt}},
	})
	cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	req, _ := http.NewRequestWithContext(cctx, http.MethodPost, "https://api.anthropic.com/v1/messages", bytes.NewReader(body))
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
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return nil, err
	}
	var text strings.Builder
	for _, c := range out.Content {
		if c.Type == "text" {
			text.WriteString(c.Text)
		}
	}
	m := jsonArrayRe.FindString(text.String())
	if m == "" {
		return nil, fmt.Errorf("radar: no JSON in answer")
	}
	var items []radarItem
	if err := json.Unmarshal([]byte(m), &items); err != nil {
		return nil, fmt.Errorf("radar json: %w", err)
	}
	return items, nil
}

func (a *App) saveRadarItem(ctx context.Context, it radarItem, defaultCity string) (bool, error) {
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
		values ($1,'radar',$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,false,$12,now(),$13) on conflict (source, external_id) do nothing`,
		it.Kind, key, it.Title, nz(&it.Summary), it.Color, nz(&it.StatusLabel), nz(&it.Category), nz(&city), it.AmountILS, sources[0]["url"], sb, decided, nz(&it.Subtype))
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

const newsPrompt = `אתה עורך ניטרלי ורגיש של B2ME, פלטפורמה שבה כל תושבי ישראל, מכל דת, מגדר, עדה ודעה, מצביעים בעד או נגד על נושאים ציבוריים. התאריך היום: %s.
חפש ברשת, באתרי החדשות המובילים בישראל וברשתות החברתיות, נושאים ציבוריים שמדברים עליהם השבוע %s.
בחר רק נושאים שמשפיעים על חיי היומיום של כל האזרחים: יוקר המחיה, דיור, תחבורה, בריאות, חינוך, סביבה, צרכנות, שירותים עירוניים, תעסוקה, רווחה, טכנולוגיה.
לכל נושא נסח הצעה אחת ברורה שאפשר להגיד עליה "בעד" או "נגד" (למשל "להאריך את שעות הפעילות של התחבורה הציבורית בלילות").
כללים מחייבים:
- ניטרליות מלאה: בלי עמדה, בלי שמות תואר שיפוטיים, בלי לייחס כוונות. בתקציר הצג בקצרה ובאיזון את הטיעון של התומכים ואת הטיעון של המתנגדים.
- בלי פוליטיקה מפלגתית, בלי שמות של פוליטיקאים או מפלגות, בלי בחירות, ובלי נושאים שמפרידים בין דתות, עדות, מגדרים או לאומים.
- רגישות: בלי טרור, מלחמה, פיגועים, מוות, פשיעה, אסונות, נפגעים או אנשים פרטיים. בלי נושאים שעלולים להכאיב לקבוצה כלשהי.
- רק עובדות שמופיעות במקורות אמינים (אתרי ממשלה ורשויות, הכנסת, ועיתונות מוכרת), עם קישור https לכל נושא.
color: "green" אם הנושא פתוח, "orange" אם ההחלטה צפויה בימים הקרובים.
subtype: "חדשות" אם הנושא עלה בעיקר בעיתונות, או "רשתות חברתיות" אם הוא מדובר בעיקר ברשתות.
החזר בסוף רק מערך JSON תקין, בלי טקסט נוסף, של עד %d פריטים במבנה:
[{"title":"ההצעה, עד 90 תווים","summary":"רקע ניטרלי במשפט אחד, ואז: התומכים אומרים ש... המתנגדים אומרים ש...","category":"תחום","color":"green|orange","subtype":"חדשות|רשתות חברתיות","sources":[{"title":"שם המקור","url":"https://..."}]}]`

type newsSettings struct {
	Enabled  bool `json:"enabled"`
	MaxItems int  `json:"max_items"`
}

// RunNews finds topics people are talking about, nationally and in the cities where residents live, and saves them as drafts.
func (a *App) RunNews(ctx context.Context) (map[string]any, error) {
	var s newsSettings
	if err := a.setting(ctx, "news", &s); err != nil || !s.Enabled {
		return map[string]any{"skipped": "news disabled"}, nil
	}
	if a.Cfg.AnthropicKey == "" {
		return map[string]any{"skipped": "no ANTHROPIC_API_KEY"}, nil
	}
	if s.MaxItems <= 0 || s.MaxItems > 12 {
		s.MaxItems = 6
	}
	scopes := []string{""}
	if rows, err := a.DB.QueryContext(ctx, "select city from residents where deleted_at is null and city is not null group by city order by count(*) desc limit 3"); err == nil {
		for rows.Next() {
			var c string
			if rows.Scan(&c) == nil {
				scopes = append(scopes, c)
			}
		}
		rows.Close()
	}
	runID, err := a.startRun(ctx, "news")
	if err != nil {
		return nil, err
	}
	stats := map[string]any{}
	err = func() error {
		added := 0
		for _, city := range scopes {
			where := "בכל הארץ"
			if city != "" {
				where = "בעיר " + city + " ובסביבתה"
			}
			prompt := fmt.Sprintf(newsPrompt, time.Now().In(israel()).Format("02.01.2006"), where, s.MaxItems)
			items, err := a.askJSON(ctx, prompt)
			if err != nil {
				return err
			}
			for _, it := range items {
				it.Kind, it.City = "news", city
				if it.Color != "orange" {
					it.Color = "green"
				}
				ok, err := a.saveRadarItem(ctx, it, city)
				if err != nil {
					return err
				}
				if ok {
					added++
				}
			}
			key := city
			if key == "" {
				key = "national"
			}
			stats[key] = len(items)
		}
		stats["new_drafts"] = added
		return nil
	}()
	a.endRun(runID, stats, err)
	return stats, err
}
