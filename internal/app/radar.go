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
	"sort"
	"strings"
	"sync"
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
				ok, err := a.saveRadarItem(ctx, it, city, true) // goes live straight away, like the news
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
	return a.askJSON(ctx, "radar", a.radarModel(ctx), fmt.Sprintf(radarPrompt, today, city, city, max))
}

// askJSON runs a prompt with web search and returns the JSON array of items at the end of the answer.
func (a *App) askJSON(ctx context.Context, kind, model, prompt string) ([]radarItem, error) {
	if !a.aiAllowed(ctx, kind) {
		return nil, errAIBudget
	}
	body, _ := json.Marshal(map[string]any{
		"model":      model,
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
		if res.StatusCode == 400 || res.StatusCode == 404 {
			// the cheap model may not take the search tool (or may not exist on this account): use ביטי's model instead
			if fb := a.bitiModel(ctx); fb != "" && fb != model {
				a.Log.Warn("radar model fallback", "model", model, "err", e.Error.Message)
				return a.askJSON(ctx, kind, fb, prompt)
			}
		}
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
	a.aiRecordModel(ctx, kind, model, out.Usage)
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
	city = canonCity(city)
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
[{"title":"ההצעה, עד 90 תווים","summary":"רקע ניטרלי במשפט אחד, ואז: התומכים אומרים ש... המתנגדים אומרים ש...","category":"תחום","city":"שם היישוב או null","color":"green|orange","subtype":"חדשות|רשתות חברתיות","sources":[{"title":"שם המקור","url":"https://..."}]}]`

// newsThemes rotate night by night, so over a few weeks every area of public life is covered.
var newsThemes = []string{
	"יוקר המחיה, מחירים, מיסים ושכר", "דיור, שכר דירה, נדל\"ן ותכנון", "תחבורה, כבישים ותחבורה ציבורית", "בריאות ומערכת הבריאות",
	"חינוך, בתי ספר, גנים והשכלה גבוהה", "סביבה, אנרגיה, מים ואקלים", "טכנולוגיה, פרטיות, רשתות חברתיות ובינה מלאכותית",
	"רווחה, קצבאות, גיל שלישי ואנשים עם מוגבלות", "תעסוקה, עובדים, עסקים קטנים ועצמאים", "דת ומדינה, גיוס ושירות לאומי",
	"מערכת המשפט, שלטון החוק וזכויות האזרח", "צרכנות, בנקים, ביטוח ותקשורת", "חקלאות, מזון וביטחון תזונתי",
	"עורף, מיגון, מילואים ומשפחות", "ספורט, תרבות ותקשורת ציבורית", "שלטון מקומי, ארנונה ושירותים עירוניים",
}

type newsSettings struct {
	Enabled        bool   `json:"enabled"`
	MaxItems       int    `json:"max_items"`
	ThemesPerNight int    `json:"themes_per_night"`
	AutoPublish    *bool  `json:"auto_publish"`
	CitiesPerNight int    `json:"cities_per_night"` // cities topped up each night
	CityTarget     int    `json:"city_target"`      // open topics a city should have
	SmallTowns     *bool  `json:"small_towns"`      // one search a night for burning issues in small towns
	Model          string `json:"model"`            // the model for the background searches (cheap by default)
}

// bigCities are always covered, biggest first, even before residents sign up there.
var bigCities = []string{"ירושלים", "תל אביב-יפו", "חיפה", "ראשון לציון", "פתח תקווה", "אשדוד", "נתניה", "באר שבע",
	"בני ברק", "חולון", "רמת גן", "רחובות", "אשקלון", "בת ים", "בית שמש", "כפר סבא", "הרצליה", "חדרה",
	"מודיעין-מכבים-רעות", "נצרת", "לוד", "רמלה", "רעננה", "ראש העין", "הוד השרון", "קריית גת", "נהריה", "אילת",
	"עפולה", "אום אל-פחם", "רהט", "קריית אתא", "טבריה", "צפת", "דימונה", "קריית שמונה", "אלעד", "ביתר עילית", "מעלה אדומים", "אריאל"}

const cityTheme = "כל נושא בוער שמעסיק את תושבי העיר: החלטות העירייה ומועצת העיר, תכנון ובנייה והתחדשות עירונית, תחבורה וחניה, חינוך וגנים, ניקיון ושירותים, ארנונה ותקציב העירייה, סביבה ושטחים פתוחים, ונושאים שהממשלה מחליטה עליהם ונוגעים לעיר"

func (s *newsSettings) defaults() {
	if s.MaxItems <= 0 || s.MaxItems > 15 {
		s.MaxItems = 10
	}
	if s.ThemesPerNight <= 0 || s.ThemesPerNight > len(newsThemes) {
		s.ThemesPerNight = 2
	}
	if s.CitiesPerNight <= 0 || s.CitiesPerNight > 20 {
		s.CitiesPerNight = 4
	}
	if s.CityTarget <= 0 || s.CityTarget > 60 {
		s.CityTarget = 20
	}
	if s.Model == "" {
		s.Model = "claude-haiku-5-5"
	}
}

type newsJob struct {
	city, theme string
	small       bool // the answer names the town of each topic
	max         int
}

type cityCount struct {
	City string `json:"city"`
	Open int    `json:"open"`
}

// cityCoverage counts the open, published topics of every city we cover, fewest first.
func (a *App) cityCoverage(ctx context.Context) ([]cityCount, error) {
	cities := append([]string{}, bigCities...)
	seen := map[string]bool{}
	for _, c := range cities {
		seen[c] = true
	}
	if rows, err := a.DB.QueryContext(ctx, "select city from residents where deleted_at is null and city is not null group by city order by count(*) desc limit 20"); err == nil {
		for rows.Next() {
			var c string
			if rows.Scan(&c) == nil && !seen[canonCity(c)] {
				seen[canonCity(c)] = true
				cities = append(cities, canonCity(c))
			}
		}
		rows.Close()
	}
	counts := map[string]int{}
	rows, err := a.DB.QueryContext(ctx, `select city, count(*) from civic_items where city is not null and published
		and kind in ('city','news') and color in ('green','orange') group by city`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var c string
		var n int
		if rows.Scan(&c, &n) == nil {
			counts[canonCity(c)] += n
		}
	}
	rows.Close()
	out := make([]cityCount, 0, len(cities))
	for _, c := range cities {
		out = append(out, cityCount{c, counts[c]})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Open < out[j].Open })
	return out, nil
}

// cityJobs picks the n cities furthest from the target.
func (a *App) cityJobs(ctx context.Context, s newsSettings, n int) ([]newsJob, error) {
	cov, err := a.cityCoverage(ctx)
	if err != nil {
		return nil, err
	}
	var jobs []newsJob
	for _, c := range cov {
		if len(jobs) >= n {
			break
		}
		if c.Open >= s.CityTarget {
			continue
		}
		max := s.CityTarget - c.Open
		if max > 10 {
			max = 10
		}
		if max < 3 {
			max = 3
		}
		jobs = append(jobs, newsJob{city: c.City, theme: cityTheme, max: max})
	}
	return jobs, nil
}

func (a *App) newsSettings(ctx context.Context) (newsSettings, map[string]any, error) {
	var s newsSettings
	if err := a.freshSetting(ctx, "news", &s); err != nil {
		return s, nil, fmt.Errorf("news settings: %w", err)
	}
	if !s.Enabled {
		return s, map[string]any{"skipped": "החדשות כבויות בהגדרות"}, nil
	}
	if a.Cfg.AnthropicKey == "" {
		return s, map[string]any{"skipped": "אין מפתח ANTHROPIC_API_KEY בשרת"}, nil
	}
	s.defaults()
	return s, nil, nil
}

// RunNews finds topics people are talking about: nationally by rotating themes, in the cities that have
// the fewest open topics (until each has CityTarget), and one search for burning issues in small towns.
// Items go live straight away unless the "news" setting has auto_publish: false.
func (a *App) RunNews(ctx context.Context) (map[string]any, error) {
	s, skip, err := a.newsSettings(ctx)
	if err != nil || skip != nil {
		return skip, err
	}
	var jobs []newsJob
	day := int(time.Now().In(israel()).Unix() / 86400)
	for i := 0; i < s.ThemesPerNight; i++ {
		jobs = append(jobs, newsJob{theme: newsThemes[(day*s.ThemesPerNight+i)%len(newsThemes)], max: s.MaxItems})
	}
	cj, err := a.cityJobs(ctx, s, s.CitiesPerNight)
	if err != nil {
		return nil, err
	}
	jobs = append(jobs, cj...)
	if s.SmallTowns == nil || *s.SmallTowns {
		jobs = append(jobs, newsJob{theme: "נושאים בוערים ורציניים ביישובים קטנים ובינוניים", small: true, max: 8})
	}
	return a.runNewsJobs(ctx, s, jobs)
}

// FillCities tops up the n emptiest cities; the admin calls it again and again until every city is full.
func (a *App) FillCities(ctx context.Context, n int, small bool) (map[string]any, error) {
	s, skip, err := a.newsSettings(ctx)
	if err != nil || skip != nil {
		return skip, err
	}
	jobs, err := a.cityJobs(ctx, s, n)
	if err != nil {
		return nil, err
	}
	if small {
		jobs = append(jobs, newsJob{theme: "נושאים בוערים ורציניים ביישובים קטנים ובינוניים", small: true, max: 8})
	}
	if len(jobs) == 0 {
		return map[string]any{"done": true, "new_items": 0}, nil
	}
	st, err := a.runNewsJobs(ctx, s, jobs)
	if st != nil {
		cov, _ := a.cityCoverage(ctx)
		left := 0
		for _, c := range cov {
			if c.Open < s.CityTarget {
				left++
			}
		}
		st["cities_left"] = left
		st["target"] = s.CityTarget
		st["coverage"] = cov
		st["done"] = left == 0
	}
	return st, err
}

func (a *App) runNewsJobs(ctx context.Context, s newsSettings, jobs []newsJob) (map[string]any, error) {
	publish := s.AutoPublish == nil || *s.AutoPublish
	runID, err := a.startRun(ctx, "news")
	if err != nil {
		return nil, err
	}
	stats := map[string]any{}
	added := 0
	var mu sync.Mutex
	var firstErr error
	sem := make(chan struct{}, 3) // three searches at a time keeps a night inside Cloud Run's request limit
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		go func(j newsJob) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			label, n, err := a.newsJob(ctx, s, j, publish)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case errors.Is(err, errAIBudget):
				stats["budget"] = "הגבלת התקציב היומי או החודשי של ה-AI הושגה"
			case errors.Is(err, errSaveFailed):
				if firstErr == nil {
					firstErr = err
				}
			case err != nil:
				stats["error: "+label] = err.Error()
			default:
				stats[label] = n
				added += n
			}
		}(j)
	}
	wg.Wait()
	stats["new_items"] = added
	stats["published"] = publish
	a.endRun(runID, stats, firstErr)
	return stats, firstErr
}

var errSaveFailed = errors.New("saving a topic failed")

func (a *App) newsJob(ctx context.Context, s newsSettings, j newsJob, publish bool) (string, int, error) {
	where := "בכל הארץ"
	switch {
	case j.small:
		where = "ביישובים קטנים ובינוניים בישראל (מועצות מקומיות ואזוריות, יישובים ערביים, דרוזיים וחרדיים, מושבים וקיבוצים), לא בערים הגדולות. רק נושאים רציניים שהתושבים שם באמת מדברים עליהם, ולכל נושא ציין את שם היישוב בשדה city"
	case j.city != "":
		where = "בעיר " + j.city + " או על העיר " + j.city + " (מהעירייה, מהממשלה, מאתרי החדשות המקומיים ומהרשתות החברתיות של תושבי העיר)"
	}
	label := strings.TrimSpace(j.city + " " + j.theme)
	if j.city != "" {
		label = j.city
	}
	if j.small {
		label = "יישובים קטנים"
	}
	q, arg := "select title from civic_items where coalesce(city,'')=$1 order by created_at desc limit 80", j.city
	if j.small {
		q = "select title from civic_items where $1='' and city is not null and created_at > now() - interval '60 days' order by created_at desc limit 80"
		arg = ""
	}
	var recent []string
	if rows, err := a.DB.QueryContext(ctx, q, arg); err == nil {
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
	items, err := a.askJSON(ctx, "news", s.Model, fmt.Sprintf(newsPrompt, time.Now().In(israel()).Format("02.01.2006"), where, j.theme, avoid, j.max))
	if err != nil {
		return label, 0, err
	}
	n := 0
	for _, it := range items {
		city := j.city
		if j.small {
			city = canonCity(strings.TrimSpace(it.City))
			if city == "" || city == "null" {
				continue
			}
		}
		it.Kind, it.City = "news", city
		if it.Color != "orange" {
			it.Color = "green"
		}
		ok, err := a.saveRadarItem(ctx, it, city, publish)
		if err != nil {
			return label, n, fmt.Errorf("%w: %v", errSaveFailed, err)
		}
		if ok {
			n++
		}
	}
	return label, n, nil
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

// radarModel is the model of the background searches: the news setting's model, cheap Haiku by default.
func (a *App) radarModel(ctx context.Context) string {
	var s newsSettings
	_ = a.setting(ctx, "news", &s)
	s.defaults()
	return s.Model
}

// canonCity gives one spelling for the cities people write in several ways, so topics and residents meet.
func canonCity(c string) string {
	c = strings.TrimSpace(c)
	k := strings.NewReplacer("-", " ", "–", " ", "״", "", "\"", "", "'", "").Replace(c)
	k = strings.Join(strings.Fields(k), " ")
	switch k {
	case "תל אביב", "תל אביב יפו", "תא", "יפו":
		return "תל אביב-יפו"
	case "מודיעין", "מודיעין מכבים רעות":
		return "מודיעין-מכבים-רעות"
	case "פתח תקוה":
		return "פתח תקווה"
	case "קרית גת":
		return "קריית גת"
	case "קרית אתא":
		return "קריית אתא"
	case "קרית שמונה":
		return "קריית שמונה"
	case "אום אל פחם":
		return "אום אל-פחם"
	case "באר שבע", "באר-שבע":
		return "באר שבע"
	}
	return c
}
