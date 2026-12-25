package app

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"
)

// The AI spend meter. Every Claude call is priced from the usage block of its answer and added
// to ai_spend per day and kind. Two caps keep the monthly bill predictable:
//   - monthly_usd: when the month's total reaches it, every AI call stops (ביטי falls back to its prepared answers).
//   - background_usd: the nightly radar and news may spend at most this much a month, spread evenly
//     over the days left, so a busy night cannot eat the whole month.
// Months follow UTC, like Anthropic's billing.

type aiBudgetSettings struct {
	MonthlyUSD    float64 `json:"monthly_usd"`
	BackgroundUSD float64 `json:"background_usd"`
	InPerM        float64 `json:"in_per_m"`
	OutPerM       float64 `json:"out_per_m"`
	SearchEach    float64 `json:"search_each"`
}

var errAIBudget = errors.New("ai budget reached")

func (a *App) aiBudget(ctx context.Context) aiBudgetSettings {
	s := aiBudgetSettings{MonthlyUSD: 25, BackgroundUSD: 10, InPerM: 2, OutPerM: 10, SearchEach: 0.01}
	_ = a.setting(ctx, "ai_budget", &s)
	if s.MonthlyUSD <= 0 {
		s.MonthlyUSD = 25
	}
	if s.BackgroundUSD < 0 || s.BackgroundUSD > s.MonthlyUSD {
		s.BackgroundUSD = s.MonthlyUSD / 2
	}
	if s.InPerM <= 0 {
		s.InPerM = 2
	}
	if s.OutPerM <= 0 {
		s.OutPerM = 10
	}
	if s.SearchEach <= 0 {
		s.SearchEach = 0.01
	}
	return s
}

type aiUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	ServerToolUse            struct {
		WebSearchRequests int `json:"web_search_requests"`
	} `json:"server_tool_use"`
}

func isBackground(kind string) bool { return kind == "radar" || kind == "news" }

type aiSpendState struct {
	Month, MonthBG, TodayBG, Today float64
	DaysLeft                       int
}

func (a *App) aiSpendNow(ctx context.Context) (aiSpendState, error) {
	var st aiSpendState
	now := time.Now().UTC()
	first := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	last := first.AddDate(0, 1, -1)
	st.DaysLeft = last.Day() - now.Day() + 1
	err := a.DB.QueryRowContext(ctx, `select coalesce(sum(usd),0),
		coalesce(sum(usd) filter (where kind in ('radar','news')),0),
		coalesce(sum(usd) filter (where kind in ('radar','news') and day=$2),0),
		coalesce(sum(usd) filter (where day=$2),0)
		from ai_spend where day >= $1`, first.Format("2006-01-02"), now.Format("2006-01-02")).Scan(&st.Month, &st.MonthBG, &st.TodayBG, &st.Today)
	return st, err
}

// aiAllowed says whether a call of this kind may run now.
func (a *App) aiAllowed(ctx context.Context, kind string) bool {
	if a.Cfg.AnthropicKey == "" {
		return false
	}
	b := a.aiBudget(ctx)
	st, err := a.aiSpendNow(ctx)
	if err != nil {
		a.Log.Warn("ai spend read", "err", err)
		return false // fail closed: never risk the bill
	}
	if st.Month >= b.MonthlyUSD {
		return false
	}
	if isBackground(kind) {
		before := st.MonthBG - st.TodayBG
		allowance := (b.BackgroundUSD - before) / float64(st.DaysLeft)
		if st.TodayBG >= allowance || st.MonthBG >= b.BackgroundUSD {
			return false
		}
	}
	return true
}

// aiRecord prices one answer and adds it to the meter.
func (a *App) aiRecord(ctx context.Context, kind string, u aiUsage) {
	a.aiRecordModel(ctx, kind, "", u)
}

// modelPrices gives the price per million input and output tokens. Haiku 5.5 is priced by prompt
// length ($0.10/$0.50 up to 100K tokens, $0.50/$2.50 above); other models use the ai_budget setting.
func modelPrices(model string, b aiBudgetSettings, promptTokens int) (float64, float64) {
	if strings.Contains(model, "haiku-5-5") {
		if promptTokens > 100_000 {
			return 0.5, 2.5
		}
		return 0.1, 0.5
	}
	return b.InPerM, b.OutPerM
}

func (a *App) aiRecordModel(ctx context.Context, kind, model string, u aiUsage) {
	b := a.aiBudget(ctx)
	in := u.InputTokens + u.CacheCreationInputTokens
	inP, outP := modelPrices(model, b, in+u.CacheReadInputTokens)
	usd := float64(in)/1e6*inP + float64(u.CacheCreationInputTokens)/1e6*inP*0.25 +
		float64(u.CacheReadInputTokens)/1e6*inP*0.1 + float64(u.OutputTokens)/1e6*outP +
		float64(u.ServerToolUse.WebSearchRequests)*b.SearchEach
	_, err := a.DB.ExecContext(context.WithoutCancel(ctx), `insert into ai_spend (day, kind, calls, in_tokens, out_tokens, searches, usd)
		values ($1,$2,1,$3,$4,$5,$6)
		on conflict (day, kind) do update set calls=ai_spend.calls+1, in_tokens=ai_spend.in_tokens+$3, out_tokens=ai_spend.out_tokens+$4,
		searches=ai_spend.searches+$5, usd=ai_spend.usd+$6`,
		time.Now().UTC().Format("2006-01-02"), kind, in+u.CacheReadInputTokens, u.OutputTokens, u.ServerToolUse.WebSearchRequests, usd)
	if err != nil {
		a.Log.Warn("ai spend write", "err", err)
	}
}

// aiSpendReport is shown in the admin: this month by kind, the caps, and today's background allowance.
func (a *App) aiSpendReport(ctx context.Context) (map[string]any, error) {
	b := a.aiBudget(ctx)
	st, err := a.aiSpendNow(ctx)
	if err != nil {
		return nil, err
	}
	first := time.Now().UTC().Format("2006-01") + "-01"
	kinds, err := a.queryJSON(ctx, `select kind, sum(calls) as calls, sum(searches) as searches, round(sum(usd)::numeric, 2) as usd
		from ai_spend where day >= $1 group by kind order by kind`, first)
	if err != nil {
		return nil, err
	}
	return map[string]any{"month_usd": st.Month, "today_usd": st.Today, "monthly_cap": b.MonthlyUSD, "background_cap": b.BackgroundUSD,
		"background_month": st.MonthBG, "kinds": kinds, "key": a.Cfg.AnthropicKey != ""}, nil
}

// anthropicURL is the Messages endpoint; ANTHROPIC_BASE_URL overrides it for local tests.
func anthropicURL() string {
	if u := os.Getenv("ANTHROPIC_BASE_URL"); u != "" {
		return strings.TrimRight(u, "/") + "/v1/messages"
	}
	return "https://api.anthropic.com/v1/messages"
}
