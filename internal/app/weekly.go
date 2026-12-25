package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Weekly summaries: "השבוע בכנסת", "השבוע בעירך" and "השבוע בשכונה". Counts below the
// privacy threshold are left out, so a quiet week never shows a row of zeros.

type weekItem struct {
	ID    int64  `json:"id"`
	Kind  string `json:"kind"` // item | issue
	Title string `json:"title"`
	Note  string `json:"note,omitempty"`
	Color string `json:"color,omitempty"`
}

type weekSection struct {
	Lines []string   `json:"lines"`
	Items []weekItem `json:"items"`
}

func (a *App) weekItems(ctx context.Context, q string, args ...any) []weekItem {
	rows, err := a.DB.QueryContext(ctx, q, args...)
	if err != nil {
		a.Log.Warn("weekly", "err", err)
		return nil
	}
	defer rows.Close()
	var out []weekItem
	for rows.Next() {
		var it weekItem
		if rows.Scan(&it.ID, &it.Kind, &it.Title, &it.Note, &it.Color) == nil {
			out = append(out, it)
		}
	}
	return out
}

func (a *App) count(ctx context.Context, q string, args ...any) int {
	var n int
	_ = a.DB.QueryRowContext(ctx, q, args...).Scan(&n)
	return n
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func (a *App) weekKnesset(ctx context.Context) weekSection {
	var s weekSection
	passed := a.count(ctx, "select count(*) from civic_items where kind='bill' and color='red' and decided_at >= now() - interval '7 days'")
	orange := a.count(ctx, "select count(*) from civic_items where kind='bill' and color='orange' and published")
	moved := a.count(ctx, "select count(*) from civic_items where kind='bill' and source_updated_at >= now() - interval '7 days'")
	stopped := a.count(ctx, "select count(*) from civic_items where kind='bill' and color='gray' and source_updated_at >= now() - interval '7 days'")
	gov := a.count(ctx, "select count(*) from civic_items where kind in ('gov','budget') and published and created_at >= now() - interval '7 days'")
	if passed > 0 {
		s.Lines = append(s.Lines, "🔒 "+plural(passed, "חוק אחד עבר", "חוקים עברו")+" בקריאה שלישית")
	}
	if orange > 0 {
		s.Lines = append(s.Lines, "⏳ "+plural(orange, "הצעה אחת ממתינה", "הצעות ממתינות")+" להכרעה קרובה")
	}
	if moved > 0 {
		s.Lines = append(s.Lines, "🟢 "+plural(moved, "הצעת חוק אחת התקדמה", "הצעות חוק התקדמו")+" בשלבי החקיקה")
	}
	if stopped > 0 {
		s.Lines = append(s.Lines, "⏸ "+plural(stopped, "הצעה אחת נעצרה", "הצעות נעצרו"))
	}
	if gov > 0 {
		s.Lines = append(s.Lines, "🏛 "+plural(gov, "החלטת ממשלה או תקציב חדש", "החלטות ממשלה ותקציבים חדשים"))
	}
	// most voted on B2ME this week first, then what passed and what is about to be decided
	s.Items = a.weekItems(ctx, `select c.id, 'item', c.title, 'הכי הרבה הצבעות השבוע ב-B2ME', c.color from civic_items c
		join civic_votes v on v.item_id = c.id and v.created_at >= now() - interval '7 days'
		where c.published and c.city is null group by c.id having count(*) >= $1 order by count(*) desc limit 2`, kThresholdVotes)
	s.Items = append(s.Items, a.weekItems(ctx, `(select id, 'item', title, 'עבר בקריאה שלישית', color from civic_items where kind='bill' and color='red' and decided_at >= now() - interval '7 days' order by decided_at desc limit 3)
		union all (select id, 'item', title, 'רגעים אחרונים לפני ההכרעה', color from civic_items where kind='bill' and color='orange' and published order by source_updated_at desc nulls last limit 2)`)...)
	s.Items = dedupeWeek(s.Items, 5)
	return s
}

func (a *App) weekCity(ctx context.Context, city string) weekSection {
	var s weekSection
	topics := a.count(ctx, "select count(*) from civic_items where kind in ('city','news') and published and city=$1 and created_at >= now() - interval '7 days'", city)
	props := a.count(ctx, "select count(*) from issues where city=$1 and created_at >= now() - interval '7 days'", city)
	answers := a.count(ctx, "select count(*) from issues where city=$1 and official_at >= now() - interval '7 days'", city)
	joined := a.count(ctx, "select count(*) from residents where city=$1 and level >= 2 and deleted_at is null and created_at >= now() - interval '7 days'", city)
	if topics > 0 {
		s.Lines = append(s.Lines, "🏙 "+plural(topics, "נושא עירוני חדש", "נושאים עירוניים חדשים")+" להצבעה")
	}
	if props > 0 {
		s.Lines = append(s.Lines, "✍️ "+plural(props, "הצעה חדשה של תושבים", "הצעות חדשות של תושבים"))
	}
	if answers > 0 {
		s.Lines = append(s.Lines, "📬 "+plural(answers, "תגובה רשמית אחת מהרשות", "תגובות רשמיות מהרשות"))
	}
	if joined >= kThresholdVerified {
		s.Lines = append(s.Lines, fmt.Sprintf("👥 %d תושבים מאומתים חדשים", joined))
	}
	s.Items = a.weekItems(ctx, `(select id, 'item', title, 'נושא עירוני חדש', color from civic_items where kind in ('city','news') and published and city=$1 and created_at >= now() - interval '7 days' order by created_at desc limit 3)
		union all (select id, 'issue', title, case when official_at >= now() - interval '7 days' then 'התקבלה תגובה רשמית' else 'הצעת תושבים חדשה' end, '' from issues
			where city=$1 and (created_at >= now() - interval '7 days' or official_at >= now() - interval '7 days') order by greatest(created_at, coalesce(official_at, created_at)) desc limit 3)`, city)
	s.Items = dedupeWeek(s.Items, 5)
	return s
}

func (a *App) weekHood(ctx context.Context, city, hood string) weekSection {
	var s weekSection
	if hood == "" {
		return s
	}
	props := a.count(ctx, "select count(*) from issues where city=$1 and hood=$2 and created_at >= now() - interval '7 days'", city, hood)
	aid := a.count(ctx, "select count(*) from aid_posts p join residents r on r.id = p.resident_id where r.city=$1 and p.hood=$2 and not p.hidden and p.created_at >= now() - interval '7 days'", city, hood)
	moved := a.count(ctx, "select count(*) from issues where city=$1 and hood=$2 and (official_at >= now() - interval '7 days')", city, hood)
	if props > 0 {
		s.Lines = append(s.Lines, "✍️ "+plural(props, "הצעה חדשה בשכונה", "הצעות חדשות בשכונה"))
	}
	if moved > 0 {
		s.Lines = append(s.Lines, "📬 "+plural(moved, "הצעה מהשכונה קיבלה תגובה רשמית", "הצעות מהשכונה קיבלו תגובה רשמית"))
	}
	if aid > 0 {
		s.Lines = append(s.Lines, "🤝 "+plural(aid, "פרסום חדש בעזרה הדדית", "פרסומים חדשים בעזרה הדדית"))
	}
	s.Items = a.weekItems(ctx, `select id, 'issue', title, case when official_at >= now() - interval '7 days' then 'התקבלה תגובה רשמית' else 'הצעה חדשה' end, '' from issues
		where city=$1 and hood=$2 and (created_at >= now() - interval '7 days' or official_at >= now() - interval '7 days') order by created_at desc limit 3`, city, hood)
	return s
}

func dedupeWeek(in []weekItem, max int) []weekItem {
	seen := map[string]bool{}
	out := []weekItem{}
	for _, it := range in {
		k := fmt.Sprintf("%s:%d", it.Kind, it.ID)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, it)
		if len(out) == max {
			break
		}
	}
	return out
}

// same thresholds as the app (MIN_VOTES, MIN_VERIFIED)
const (
	kThresholdVotes    = 10
	kThresholdVerified = 100
)

func weekRange() string {
	now := time.Now()
	if loc, err := time.LoadLocation("Asia/Jerusalem"); err == nil {
		now = now.In(loc)
	}
	from := now.AddDate(0, 0, -6)
	return fmt.Sprintf("%d.%d–%d.%d", from.Day(), int(from.Month()), now.Day(), int(now.Month()))
}

func (a *App) apiWeekly(w http.ResponseWriter, r *http.Request) (any, error) {
	ctx := r.Context()
	city, hood := strings.TrimSpace(r.URL.Query().Get("city")), ""
	if res, _ := a.currentResident(r); res != nil {
		city, hood = res.City, res.Hood
	}
	if city == "" {
		city = "ירושלים"
	}
	return map[string]any{"range": weekRange(), "city": city, "hood": hood,
		"knesset": a.weekKnesset(ctx), "cityweek": a.weekCity(ctx, city), "hoodweek": a.weekHood(ctx, city, hood)}, nil
}

// cronWeekly sends the weekly summary to everyone who wants it (schedule it for Thursday afternoon).
func (a *App) cronWeekly(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Cron-Token") != a.CronToken() {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Minute)
	defer cancel()
	if a.count(ctx, "select count(*) from sync_runs where job='weekly' and ok and started_at >= now() - interval '5 days'") > 0 {
		writeJSON(w, http.StatusOK, map[string]any{"skipped": "already sent this week"})
		return
	}
	var runID int64
	_ = a.DB.QueryRowContext(ctx, "insert into sync_runs (job) values ('weekly') returning id").Scan(&runID)
	kn := a.weekKnesset(ctx)
	rows, err := a.DB.QueryContext(ctx, "select distinct city from residents where onboarded and deleted_at is null and city is not null")
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	var cities []string
	for rows.Next() {
		var c string
		if rows.Scan(&c) == nil {
			cities = append(cities, c)
		}
	}
	rows.Close()
	sent := 0
	for _, c := range cities {
		cw := a.weekCity(ctx, c)
		parts := []string{}
		if len(kn.Lines) > 0 {
			parts = append(parts, "בכנסת: "+strings.Join(trimEmoji(kn.Lines, 2), " · "))
		}
		if len(cw.Lines) > 0 {
			parts = append(parts, "ב"+c+": "+strings.Join(trimEmoji(cw.Lines, 2), " · "))
		}
		if len(parts) == 0 {
			continue
		}
		a.notify(ctx, notice{Kind: "digest", Title: "🗞 השבוע ב-B2ME · " + weekRange(), Body: strings.Join(parts, "\n"), URL: "/app?open=week"},
			"select id from residents where city = $5 and onboarded", c)
		sent++
	}
	st, _ := json.Marshal(map[string]any{"cities": sent})
	_, _ = a.DB.ExecContext(ctx, "update sync_runs set finished_at=now(), ok=true, stats=$2 where id=$1", runID, st)
	writeJSON(w, http.StatusOK, map[string]any{"cities": sent})
}

func trimEmoji(lines []string, max int) []string {
	out := []string{}
	for _, l := range lines {
		if i := strings.Index(l, " "); i > 0 && i <= 8 {
			l = l[i+1:]
		}
		out = append(out, l)
		if len(out) == max {
			break
		}
	}
	return out
}
