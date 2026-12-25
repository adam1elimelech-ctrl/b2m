package app

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Plenum votes from the Knesset's open data (KNS_PlenumVote + KNS_PlenumVoteResult), so each bill can show
// how the Knesset voted next to how B2ME residents voted. Only aggregate counts are stored.

type plenumVote struct {
	ID         int64   `json:"Id"`
	VoteAt     *string `json:"VoteDateTime"`
	Title      *string `json:"VoteTitle"`
	Subject    *string `json:"VoteSubject"`
	Method     *string `json:"VoteMethodDesc"`
	ForDesc    *string `json:"ForOptionDesc"`
	AgainstDsc *string `json:"AgainstOptionDesc"`
}

func sv(p *string) string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(*p)
}

// result codes in KNS_PlenumVoteResult: 7 = for, 8 = against, 9 = abstained
func (a *App) plenumCounts(ctx context.Context, voteID int64) (f, ag, ab int, err error) {
	for skip := 0; skip < 400; skip += 100 {
		var page struct {
			Value []struct {
				Code int `json:"ResultCode"`
			} `json:"value"`
		}
		path := "KNS_PlenumVoteResult?$filter=" + url.PathEscape(fmt.Sprintf("VoteID eq %d", voteID)) + "&$select=ResultCode&$orderby=Id&$top=100&$skip=" + strconv.Itoa(skip) + "&$format=json"
		if err = a.odata(ctx, path, &page); err != nil {
			return
		}
		for _, r := range page.Value {
			switch r.Code {
			case 7:
				f++
			case 8:
				ag++
			case 9:
				ab++
			}
		}
		if len(page.Value) < 100 {
			break
		}
	}
	return
}

// SyncKnessetVotes refreshes plenum votes for bills people care about: ones B2ME residents voted on,
// ones decided in the last two months, and ones about to be decided.
func (a *App) SyncKnessetVotes(ctx context.Context) (map[string]any, error) {
	rows, err := a.DB.QueryContext(ctx, `select c.id, c.external_id from civic_items c
		where c.kind='bill' and c.source='knesset' and (
			exists (select 1 from civic_votes v where v.item_id = c.id)
			or (c.color='red' and c.decided_at > now() - interval '60 days')
			or c.color='orange')
		and (c.kvotes_checked_at is null or c.kvotes_checked_at < c.source_updated_at or c.kvotes_checked_at < now() - interval '7 days')
		order by (exists (select 1 from civic_votes v where v.item_id = c.id)) desc, c.source_updated_at desc nulls last limit 120`)
	if err != nil {
		return nil, err
	}
	type cand struct {
		id  int64
		ext string
	}
	var list []cand
	for rows.Next() {
		var c cand
		if rows.Scan(&c.id, &c.ext) == nil {
			list = append(list, c)
		}
	}
	rows.Close()
	checked, added := 0, 0
	for _, c := range list {
		if ctx.Err() != nil {
			break
		}
		if _, err := strconv.ParseInt(c.ext, 10, 64); err != nil {
			continue
		}
		var page struct {
			Value []plenumVote `json:"value"`
		}
		path := "KNS_PlenumVote?$filter=" + url.PathEscape("ItemID eq "+c.ext) + "&$select=Id,VoteDateTime,VoteTitle,VoteSubject,VoteMethodDesc,ForOptionDesc,AgainstOptionDesc&$top=50&$format=json"
		if err := a.odata(ctx, path, &page); err != nil {
			return map[string]any{"checked": checked, "added": added}, fmt.Errorf("votes for %s: %w", c.ext, err)
		}
		for _, v := range page.Value {
			var have bool
			_ = a.DB.QueryRowContext(ctx, "select exists(select 1 from knesset_votes where vote_id=$1)", v.ID).Scan(&have)
			if have {
				continue
			}
			f, ag, ab, err := a.plenumCounts(ctx, v.ID)
			if err != nil {
				return map[string]any{"checked": checked, "added": added}, fmt.Errorf("results %d: %w", v.ID, err)
			}
			if f+ag+ab == 0 {
				continue // not published yet
			}
			if _, err := a.DB.ExecContext(ctx, `insert into knesset_votes (vote_id, item_id, vote_at, title, subject, method, for_desc, against_desc, for_count, against_count, abstain_count)
				values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) on conflict (vote_id) do nothing`,
				v.ID, c.id, knessetTime(v.VoteAt), sv(v.Title), sv(v.Subject), sv(v.Method), sv(v.ForDesc), sv(v.AgainstDsc), f, ag, ab); err != nil {
				return nil, err
			}
			added++
		}
		_, _ = a.DB.ExecContext(ctx, "update civic_items set kvotes_checked_at=now() where id=$1", c.id)
		checked++
	}
	return map[string]any{"checked": checked, "added": added}, nil
}

// readingOf names the stage of a plenum vote from its title, e.g. "קריאה שלישית".
func readingOf(title string) string {
	for _, r := range []string{"קריאה שלישית", "קריאה שנייה", "קריאה ראשונה", "דיון מוקדם"} {
		if strings.Contains(title, r) {
			return r
		}
	}
	if strings.Contains(title, "לחוק כולו") || strings.Contains(title, "החוק כולו") {
		return "קריאה שלישית"
	}
	return ""
}

type gapView struct {
	VoteAt       *time.Time `json:"vote_at"`
	Title        string     `json:"title"`
	Reading      string     `json:"reading"`
	For          int        `json:"for"`
	Against      int        `json:"against"`
	Abstain      int        `json:"abstain"`
	KnessetFor   int        `json:"knesset_for_pct"`
	B2MEVotes    int        `json:"b2me_votes,omitempty"`
	B2MEFor      *int       `json:"b2me_for_pct,omitempty"`
	Gap          *int       `json:"gap,omitempty"`
	VotesInStore int        `json:"votes_count"`
}

// itemGap returns the most meaningful Knesset vote for an item (third reading first, then the latest),
// with the B2ME result next to it when enough residents voted.
func (a *App) itemGap(ctx context.Context, itemID int64) *gapView {
	rows, err := a.DB.QueryContext(ctx, "select vote_at, coalesce(title,''), for_count, against_count, abstain_count from knesset_votes where item_id=$1 order by vote_at desc nulls last", itemID)
	if err != nil {
		return nil
	}
	var all []gapView
	for rows.Next() {
		var g gapView
		var at *time.Time
		if rows.Scan(&at, &g.Title, &g.For, &g.Against, &g.Abstain) == nil {
			g.VoteAt, g.Reading = at, readingOf(g.Title)
			all = append(all, g)
		}
	}
	rows.Close()
	if len(all) == 0 {
		return nil
	}
	pick := all[0]
	for _, g := range all {
		if g.Reading == "קריאה שלישית" {
			pick = g
			break
		}
	}
	pick.VotesInStore = len(all)
	if pick.For+pick.Against > 0 {
		pick.KnessetFor = int(float64(pick.For)*100/float64(pick.For+pick.Against) + 0.5)
	}
	var yes, no int
	_ = a.DB.QueryRowContext(ctx, "select count(*) filter (where value=1), count(*) filter (where value=-1) from civic_votes where item_id=$1", itemID).Scan(&yes, &no)
	if yes+no >= kThresholdVotes {
		p := int(float64(yes)*100/float64(yes+no) + 0.5)
		g := p - pick.KnessetFor
		if g < 0 {
			g = -g
		}
		pick.B2MEVotes, pick.B2MEFor, pick.Gap = yes+no, &p, &g
	}
	return &pick
}

// apiGaps lists the bills where Knesset and B2ME residents differ the most (only with enough B2ME votes).
func (a *App) apiGaps(w http.ResponseWriter, r *http.Request) (any, error) {
	rows, err := a.DB.QueryContext(r.Context(), `select c.id from civic_items c
		where c.kind='bill' and exists (select 1 from knesset_votes k where k.item_id=c.id)
		and (select count(*) from civic_votes v where v.item_id=c.id and v.value <> 0) >= $1
		order by c.decided_at desc nulls last limit 60`, kThresholdVotes)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	type row struct {
		ID    int64    `json:"id"`
		Title string   `json:"title"`
		Color string   `json:"color"`
		Gap   *gapView `json:"gap"`
	}
	out := []row{}
	for _, id := range ids {
		g := a.itemGap(r.Context(), id)
		if g == nil || g.Gap == nil {
			continue
		}
		var rw row
		rw.ID, rw.Gap = id, g
		_ = a.DB.QueryRowContext(r.Context(), "select title, color from civic_items where id=$1", id).Scan(&rw.Title, &rw.Color)
		out = append(out, rw)
	}
	// biggest difference first
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && *out[j].Gap.Gap > *out[j-1].Gap.Gap; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	if len(out) > 10 {
		out = out[:10]
	}
	return map[string]any{"items": out}, nil
}
