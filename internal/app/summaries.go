package app

// Every topic needs a short description: it is the lead on the topic page and the text of the
// WhatsApp / share card. Laws from the Knesset feed arrive with a name only, so the missing ones
// are written here in plain neutral Hebrew, in batches, by the cheap model. Items that have a
// source article are written from that article (web search); the others from what the name of
// the law or decision says, without inventing numbers, dates or names.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type sumIn struct {
	ID        int64  `json:"id"`
	Kind      string `json:"kind"`
	Title     string `json:"title"`
	Subtype   string `json:"subtype,omitempty"`
	Status    string `json:"-"`
	Category  string `json:"category,omitempty"`
	City      string `json:"city,omitempty"`
	Outcome   string `json:"outcome,omitempty"`
	SourceURL string `json:"source_url,omitempty"`
}

type sumOut struct {
	ID      int64  `json:"id"`
	Summary string `json:"summary"`
}

const sumBatch = 12

// missingSummaries counts the published topics that still have no description.
func (a *App) missingSummaries(ctx context.Context) (int, error) {
	var n int
	err := a.DB.QueryRowContext(ctx, `select count(*) from civic_items where published and coalesce(trim(summary),'') = ''`).Scan(&n)
	return n, err
}

// FillSummaries writes descriptions for up to batches*20 topics: open ones first, then the rest.
func (a *App) FillSummaries(ctx context.Context, batches int) (map[string]any, error) {
	rows, err := a.DB.QueryContext(ctx, `select id, kind, title, coalesce(subtype,''), coalesce(status_label,''), coalesce(category,''),
		coalesce(city,''), coalesce(outcome,''), coalesce(source_url,'')
		from civic_items where published and coalesce(trim(summary),'') = ''
		order by (color in ('green','orange')) desc, (source_url is not null and kind in ('news','city')) desc, coalesce(source_updated_at, created_at) desc
		limit $1`, (batches+1)*sumBatch)
	if err != nil {
		return nil, err
	}
	var all []sumIn
	for rows.Next() {
		var s sumIn
		if err := rows.Scan(&s.ID, &s.Kind, &s.Title, &s.Subtype, &s.Status, &s.Category, &s.City, &s.Outcome, &s.SourceURL); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, s)
	}
	rows.Close()
	written, failed := 0, 0
	var lastErr string
	var withSrc, plain []sumIn
	for _, it := range all {
		if it.SourceURL != "" && (it.Kind == "news" || it.Kind == "city") {
			withSrc = append(withSrc, it)
		} else {
			it.SourceURL = ""
			plain = append(plain, it)
		}
	}
	var groups [][]sumIn
	for i := 0; i < len(withSrc); i += 5 {
		groups = append(groups, withSrc[i:min(i+5, len(withSrc))])
	}
	for i := 0; i < len(plain); i += sumBatch {
		groups = append(groups, plain[i:min(i+sumBatch, len(plain))])
	}
	if len(groups) > batches+1 {
		groups = groups[:batches+1]
	}
	for _, grp := range groups {
		got, err := a.writeSummaries(ctx, grp)
		if err != nil {
			failed += len(grp)
			lastErr = err.Error()
			if err == errAIBudget {
				break
			}
			continue
		}
		for _, g := range got {
			s := strings.TrimSpace(g.Summary)
			if utf8.RuneCountInString(s) < 40 {
				continue
			}
			res, err := a.DB.ExecContext(ctx, `update civic_items set summary=$2, updated_at=now() where id=$1 and coalesce(trim(summary),'') = ''`, g.ID, s)
			if err == nil {
				if n, _ := res.RowsAffected(); n > 0 {
					written++
				}
			}
		}
	}
	left, _ := a.missingSummaries(ctx)
	out := map[string]any{"written": written, "left": left}
	if failed > 0 {
		out["failed"] = failed
		out["error"] = lastErr
	}
	return out, nil
}

var kindHe = map[string]string{"bill": "הצעת חוק בכנסת", "gov": "החלטת ממשלה", "budget": "העברה תקציבית", "city": "נושא עירוני", "news": "נושא מדיני מהחדשות"}

func (a *App) writeSummaries(ctx context.Context, items []sumIn) ([]sumOut, error) {
	if !a.aiAllowed(ctx, "summary") {
		return nil, errAIBudget
	}
	withSrc := false
	for i := range items {
		if items[i].SourceURL != "" {
			withSrc = true
		}
		items[i].Kind = kindHe[items[i].Kind]
	}
	list, _ := json.Marshal(items)
	// laws are explained from their name alone, which needs real knowledge of Israeli law: the stronger
	// model. Items with an article are grounded in it, so the cheap model is enough.
	model := "claude-sonnet-5-5"
	if withSrc {
		model = "claude-haiku-5-5"
	}
	prompt := `אתה עורך חדשות ומתמלל עברי מקצועי. לכל נושא ברשימה כתוב תיאור קצר בעברית תקנית וברורה, 2 עד 3 משפטים (בין 180 ל-380 תווים), שמסביר לאזרח מן השורה במה מדובר ומה ההצעה או ההחלטה באה לשנות.

כללים מחייבים:
- ניטרלי לגמרי: בלי עמדה, בלי "חשוב", "מבורך", "שנוי במחלוקת" ובלי שיפוט.
- אל תמציא עובדות: בלי מספרים, סכומים, תאריכים, שמות של חברי כנסת או גופים שלא מופיעים בנתונים או במקור.
- לנושא עם source_url: חפש את הכתבה וכתוב לפי מה שכתוב בה בפועל, במילים שלך (בלי ציטוט ארוך).
- לחוק בלי מקור: הסבר מה החוק המוצע עושה לפי שמו ולפי מה שבסוגריים (למשל "תיקון - ..."), ומה המשמעות המעשית לאזרחים. אם השם לא מספיק כדי להבין את הפרטים, כתוב רק את מה שהשם אומר בבירור.
- כתוב כמו כתב חדשות שמסביר את הנושא, לא כמו מי שמתאר נתונים: אסור לכתוב "לפי השם", "לפי שמו", "בנתונים", "לא מופיע", "לא ידוע", "פרטים נוספים" וכדומה. פשוט הסבר את מה שברור.
- דייק במונחים של החוק הישראלי (למשל "מס רכוש וקרן פיצויים" עוסק בפיצוי על נזקי מלחמה ופעולות איבה, לא בפיצויי פיטורים). אם אינך בטוח מה מונח מסוים אומר, תאר רק את השינוי עצמו בלי להסביר השלכות.
- אל תכתוב באיזה שלב החקיקה נמצאת ואל תזכיר קריאה ראשונה, דיון מוקדם וכדומה: זה מוצג בנפרד.
- כל תיאור מתחיל במשפט שלם ועומד בפני עצמו. אל תתחיל במילים "הצעת החוק" בכל פעם; גוון. אל תחזור על הכותרת מילה במילה.
- כל התיאור בשורה אחת, בלי ירידת שורה.

פורמט התשובה: שורה אחת לכל נושא, בדיוק כך: <id>|||<התיאור>
בלי מספור, בלי כותרות ובלי שום טקסט נוסף לפני השורות או אחריהן. בראשי תיבות השתמש בסימן ״ (למשל מע״מ).

הנושאים:
` + string(list)
	body := map[string]any{
		"model":      model,
		"max_tokens": 6000,
		"messages":   []map[string]string{{"role": "user", "content": prompt}},
	}
	if withSrc {
		body["tools"] = []map[string]any{{"type": "web_search_20250305", "name": "web_search", "max_uses": 6}}
	}
	return a.askSummaries(ctx, body, true)
}

func (a *App) askSummaries(ctx context.Context, body map[string]any, retry bool) ([]sumOut, error) {
	raw, _ := json.Marshal(body)
	cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	req, _ := http.NewRequestWithContext(cctx, http.MethodPost, anthropicURL(), bytes.NewReader(raw))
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
		if retry && (res.StatusCode == 400 || res.StatusCode == 404) {
			if fb := a.bitiModel(ctx); fb != "" && fb != body["model"] {
				body["model"] = fb
				return a.askSummaries(ctx, body, false)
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
	model, _ := body["model"].(string)
	a.aiRecordModel(ctx, "summary", model, out.Usage)
	var text strings.Builder
	for _, c := range out.Content {
		if c.Type == "text" {
			text.WriteString(c.Text)
		}
	}
	var got []sumOut
	for _, line := range strings.Split(text.String(), "\n") {
		k := strings.Index(line, "|||")
		if k <= 0 {
			continue
		}
		id, err := strconv.ParseInt(strings.Trim(strings.TrimSpace(line[:k]), "*-#. "), 10, 64)
		if err != nil {
			continue
		}
		got = append(got, sumOut{ID: id, Summary: strings.Trim(strings.TrimSpace(line[k+3:]), "\"")})
	}
	if len(got) > 0 {
		return got, nil
	}
	return nil, fmt.Errorf("summaries: no JSON in answer")
}

func (a *App) admFillSummaries(w http.ResponseWriter, r *http.Request) (any, error) {
	// one batch per call: the Cloudflare edge cuts a request after 100 seconds; the admin page calls again and again
	return a.FillSummaries(r.Context(), 0)
}

func (a *App) admSummariesInfo(w http.ResponseWriter, r *http.Request) (any, error) {
	n, err := a.missingSummaries(r.Context())
	return map[string]any{"left": n}, err
}
