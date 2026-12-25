package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

type aiSettings struct {
	Mode       string  `json:"mode"` // template | ai
	Budget     float64 `json:"monthly_budget_ils"`
	Used       float64 `json:"used_ils"`
	CostLetter float64 `json:"cost_per_letter_ils"`
	SwitchAt   float64 `json:"switch_at"`
	Month      string  `json:"month"`
}

type letterInput struct {
	IssueTitle, IssueDesc, Hood, City, Name string
	Yes, No, Pct                            int
}

// templateLetter is the default: fixed text, only the facts change. Costs nothing.
func templateLetter(in letterInput) string {
	d := time.Now().In(israel()).Format("02.01.2006")
	return fmt.Sprintf(`לכבוד
פניות הציבור, הרשות המקומית %s

הנדון: %s – בקשת תושבי %s

שלום רב,
נכון ל-%s, %d תושבים מאומתים של %s הצביעו בפלטפורמת B2ME על ההצעה "%s", ו-%d%% מהם תמכו בה.

%s

נבקש לקבל תשובה בכתב בתוך 30 יום, הכוללת עמדה, לוח זמנים ואיש קשר. התוצאות המלאות, בפילוח לפי אזורים ובלי פרטים מזהים, פתוחות לעיונכם.

בכבוד רב,
%s, בשם %d תושבים תומכים`, in.City, in.IssueTitle, in.Hood, d, in.Yes+in.No, in.Hood, in.IssueTitle, in.Pct, strings.TrimSpace(in.IssueDesc), in.Name, in.Yes)
}

func israel() *time.Location {
	if l, err := time.LoadLocation("Asia/Jerusalem"); err == nil {
		return l
	}
	return time.FixedZone("IL", 2*3600)
}

// writeLetter applies the AI cost guard: AI only when switched on, a key exists and spend is under the switch point.
func (a *App) writeLetter(ctx context.Context, in letterInput) (body, mode string, err error) {
	body = templateLetter(in)
	var s aiSettings
	if err := a.setting(ctx, "ai", &s); err != nil {
		return body, "template", nil
	}
	month := time.Now().In(israel()).Format("2006-01")
	if s.Month != month { // new month: reset the meter
		s.Used, s.Month = 0, month
		a.saveAI(ctx, s)
	}
	if s.Mode != "ai" || a.Cfg.AnthropicKey == "" || s.Budget <= 0 || s.Used >= s.Budget*s.SwitchAt {
		return body, "template", nil
	}
	para, err := a.aiParagraph(ctx, in)
	if err != nil {
		a.Log.Warn("ai letter fell back to template", "err", err)
		return body, "template", nil
	}
	s.Used += s.CostLetter
	a.saveAI(ctx, s)
	return strings.Replace(body, strings.TrimSpace(in.IssueDesc), para, 1), "ai", nil
}

func (a *App) saveAI(ctx context.Context, s aiSettings) {
	b, _ := json.Marshal(s)
	_, _ = a.DB.ExecContext(ctx, "update settings set value=$1, updated_at=now() where key='ai'", b)
	a.dropSettingsCache()
}

// aiParagraph asks Claude to rewrite only the middle paragraph (the variable part of the template).
func (a *App) aiParagraph(ctx context.Context, in letterInput) (string, error) {
	if !a.aiAllowed(ctx, "letters") {
		return "", errAIBudget
	}
	model := a.Cfg.AnthropicModel
	if model == "" {
		model = "claude-haiku-5-5"
	}
	prompt := fmt.Sprintf("כתוב פסקה אחת, עד 80 מילים, בעברית רשמית ומנומסת, לפנייה לעירייה. נושא: %s. רקע מהתושבים: %s. שכונה: %s, %s. %d%% תומכים מתוך %d מצביעים מאומתים. בלי פתיחה, בלי חתימה ובלי מספרים שלא ניתנו.", in.IssueTitle, in.IssueDesc, in.Hood, in.City, in.Pct, in.Yes+in.No)
	body, _ := json.Marshal(map[string]any{"model": model, "max_tokens": 400, "messages": []map[string]string{{"role": "user", "content": prompt}}})
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, anthropicURL(), bytes.NewReader(body))
	req.Header.Set("x-api-key", a.Cfg.AnthropicKey)
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("content-type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	var out struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		Usage aiUsage `json:"usage"`
	}
	if res.StatusCode != 200 {
		return "", fmt.Errorf("anthropic status %d", res.StatusCode)
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil || len(out.Content) == 0 {
		return "", fmt.Errorf("anthropic: empty answer")
	}
	a.aiRecord(ctx, "letters", out.Usage)
	return strings.TrimSpace(out.Content[0].Text), nil
}
