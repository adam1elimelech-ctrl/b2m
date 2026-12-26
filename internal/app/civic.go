package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/lib/pq"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// ---------- colours and stages ----------
//
// green  – open: residents vote and discuss.
// orange – the final moments: approved for, or placed before, the decisive vote.
// red    – locked: passed in third reading, decided, or the money already moved. No votes, no comments.
// gray   – stopped, merged into another bill, or converted. Read-only.

var billOrange = map[int]bool{114: true, 117: true, 130: true, 131: true, 178: true, 179: true}
var billGray = map[int]bool{177: true, 122: true, 124: true, 110: true, 176: true, 140: true, 143: true}

// billColor maps a Knesset bill status to a colour and a 0..4 stage on the progress line:
// 0 tabled · 1 preliminary / first reading · 2 in committee · 3 before the final vote · 4 law.
func billColor(status int) (color string, stage int) {
	switch {
	case status == 118:
		return "red", 4
	case billOrange[status]:
		return "orange", 3
	case billGray[status]:
		return "gray", 0
	}
	switch status {
	case 113, 115:
		return "green", 2
	case 150, 101, 108, 109, 111, 141, 167:
		return "green", 1
	}
	return "green", 0
}

var billStages = []string{"הונחה", "דיון מוקדם וקריאה ראשונה", "בוועדה", "לפני ההצבעה הסופית", "חוק"}

// categories are assigned by keywords in the official title, so filtering never depends on anyone's opinion.
var categoryWords = []struct {
	cat   string
	words []string
}{
	{"ביטחון", []string{"ביטחון", "צבא", "שירות צבאי", "גיוס", "מילואים", "חיילים", "צה\"ל", "הגנה", "לוחמה"}},
	{"משפט ושלטון", []string{"בתי המשפט", "שפיטה", "היועץ המשפטי", "בחירות", "הכנסת", "יסוד", "משטרה", "עונשין", "סדר הדין", "שופטים", "ממשלה"}},
	{"כלכלה ומיסים", []string{"מס ", "מס-", "מיסוי", "מס הכנסה", "מע\"מ", "ערך מוסף", "תקציב", "כלכל", "בנק", "אשראי", "ביטוח", "פנסי", "עסקים", "תשלומים", "אגרות", "צרכן", "מחירים"}},
	{"דיור ותכנון", []string{"דיור", "דירות", "תכנון והבנייה", "מקרקעין", "שכירות", "בנייה", "קרקע"}},
	{"בריאות", []string{"בריאות", "רפוא", "חולים", "תרופות", "סיעוד", "נפש"}},
	{"חינוך", []string{"חינוך", "בתי ספר", "בית ספר", "גני ילדים", "סטודנטים", "השכלה", "מורים", "סטודנט"}},
	{"רווחה ועבודה", []string{"עבודה", "עובדים", "שכר", "ביטוח לאומי", "רווחה", "קצב", "נכים", "מוגבלות", "אזרחים ותיקים", "הבטחת הכנסה"}},
	{"תחבורה", []string{"תחבורה", "דרכים", "רכב", "תעבורה", "רכבת", "כבישים", "נמלים", "תעופה"}},
	{"סביבה ואנרגיה", []string{"סביבה", "אנרגיה", "חשמל", "מים", "פסולת", "אקלים", "זיהום", "גז"}},
	{"דת ומדינה", []string{"דת", "שבת", "רבני", "כשרות", "ישיבות", "נישואין", "גיור"}},
	{"תקשורת ודיגיטל", []string{"תקשורת", "שידור", "אינטרנט", "סייבר", "פרטיות", "מידע", "דיגיטל"}},
	{"חקלאות ומזון", []string{"חקלא", "מזון", "בעלי חיים"}},
	{"שלטון מקומי", []string{"רשויות מקומיות", "עיריות", "מועצות", "שלטון מקומי", "ארנונה"}},
}

func categorize(title string) string {
	for _, c := range categoryWords {
		for _, w := range c.words {
			if strings.Contains(title, w) {
				return c.cat
			}
		}
	}
	return "כללי"
}

var hebYearSuffix = regexp.MustCompile(`,?\s*התש[א-ת"״׳']+[-–]\d{4}\s*$`)

func cleanBillTitle(s string) string {
	s = strings.TrimSpace(hebYearSuffix.ReplaceAllString(strings.TrimSpace(s), ""))
	return strings.TrimPrefix(s, "הצעת ")
}

// ---------- routes ----------

func (a *App) civicRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/civic", a.h(a.apiCivicList))
	m.HandleFunc("GET /api/civic/summary", a.h(a.apiCivicSummary))
	m.HandleFunc("GET /api/civic/gaps", a.h(a.apiGaps))
	m.HandleFunc("GET /api/civic/{id}", a.h(a.apiCivicItem))
	m.HandleFunc("POST /api/civic/{id}/vote", a.h(a.apiCivicVote))
	m.HandleFunc("GET /api/comments", a.h(a.apiComments))
	m.HandleFunc("POST /api/comments", a.h(a.apiNewComment))
	m.HandleFunc("POST /api/comments/{id}/report", a.h(a.apiReportComment))
	m.HandleFunc("POST /internal/cron/nightly", a.cronNightly)
	m.HandleFunc("POST /internal/cron/backup", a.cronBackup)
	m.HandleFunc("POST /internal/cron/weekly", a.cronWeekly)
	m.HandleFunc("GET /api/weekly", a.h(a.apiWeekly))

	g := func(pattern string, fn handlerFunc) { m.HandleFunc(pattern, a.h(a.adminOnly(fn))) }
	g("GET /admin/api/civic", a.admCivicList)
	g("POST /admin/api/civic", a.admCivicNew)
	g("PATCH /admin/api/civic/{id}", a.admCivicPatch)
	g("DELETE /admin/api/civic/{id}", a.admCivicDelete)
	g("GET /admin/api/sync", a.admSyncInfo)
	g("GET /admin/api/comments", a.admComments)
	g("POST /admin/api/comments/{id}/hide", a.admHideComment)
	m.HandleFunc("POST /admin/api/sync/knesset", a.h(a.adminOnly(a.long(a.admSyncKnesset))))
	m.HandleFunc("POST /admin/api/sync/radar", a.h(a.adminOnly(a.long(a.admSyncRadar))))
	m.HandleFunc("POST /admin/api/sync/fill", a.h(a.adminOnly(a.long(a.admFillCities))))
	m.HandleFunc("POST /admin/api/sync/summaries", a.h(a.adminOnly(a.long(a.admFillSummaries))))
	m.HandleFunc("GET /admin/api/sync/summaries", a.h(a.adminOnly(a.admSummariesInfo)))
}

// long lets a handler run for up to four minutes (sync jobs) instead of the usual 15 s / 30 s limits.
func (a *App) long(fn handlerFunc) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(4*time.Minute + 30*time.Second))
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 4*time.Minute)
		defer cancel()
		return fn(w, r.WithContext(ctx))
	}
}

// ---------- public reading ----------

const civicCols = `c.id, c.kind, c.title, c.summary, c.outcome, c.status_label, c.stage, c.color, c.category, c.subtype, c.city,
	c.amount_ils, c.source_url, c.sources, c.reopened_note, c.is_continuation, c.knesset, c.decided_at, c.source_updated_at, c.created_at, c.image_url, c.video_url, c.vote_question,
	(select count(*) filter (where v.value=1) from civic_votes v where v.item_id=c.id) as yes,
	(select count(*) filter (where v.value=-1) from civic_votes v where v.item_id=c.id) as no,
	(select count(*) filter (where v.value=0) from civic_votes v where v.item_id=c.id) as abstain,
	(select count(*) from comments m where m.target='item:'||c.id and not m.hidden) as comments`

func (a *App) residentID(r *http.Request) string {
	if res, _ := a.currentResident(r); res != nil {
		return res.ID
	}
	return ""
}

func (a *App) apiCivicList(w http.ResponseWriter, r *http.Request) (any, error) {
	q := r.URL.Query()
	a.ensureFirstSync(w, r)
	kind := q.Get("kind")
	if kind != "" && kind != "bill" && kind != "gov" && kind != "budget" && kind != "city" && kind != "news" {
		return nil, errf(400, "סוג לא מוכר")
	}
	color := q.Get("color")
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 60 {
		limit = 30
	}
	offset, _ := strconv.Atoi(q.Get("offset"))
	if offset < 0 {
		offset = 0
	}
	where := []string{"c.published"}
	args := []any{a.residentID(r)}
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, strings.ReplaceAll(cond, "?", "$"+strconv.Itoa(len(args))))
	}
	switch kind {
	case "":
	case "city": // the city tab shows city topics and news about that city
		where = append(where, "c.kind in ('city','news')")
	case "news": // the national news tab shows news that is not about one city
		where = append(where, "c.kind = 'news'")
		if q.Get("city") == "" {
			where = append(where, "c.city is null")
		}
	default:
		add("c.kind = ?", kind)
	}
	switch color {
	case "", "open":
		where = append(where, "(c.color in ('green','orange') or c.reopened_note is not null)")
	case "green", "orange", "red", "gray":
		add("c.color = ?", color)
	case "all":
	default:
		return nil, errf(400, "צבע לא מוכר")
	}
	if s := strings.TrimSpace(q.Get("q")); s != "" {
		add("(c.title ilike ? or coalesce(c.summary,'') ilike $"+strconv.Itoa(len(args)+1)+")", "%"+s+"%")
	}
	if cat := q.Get("cat"); cat != "" {
		add("c.category = ?", cat)
	}
	if city := q.Get("city"); city != "" {
		add("c.city = ?", canonCity(city))
	} else if kind == "city" {
		city := "ירושלים"
		if res, _ := a.currentResident(r); res != nil {
			city = res.City
		}
		add("c.city = ?", canonCity(city))
	}
	if q.Get("photo") == "1" {
		where = append(where, "c.image_url is not null and c.image_url <> ''")
	}
	args = append(args, limit+1, offset)
	order := "case c.color when 'orange' then 0 when 'green' then 1 when 'red' then 2 else 3 end, coalesce(c.source_updated_at, c.created_at) desc, c.id desc"
	if color == "red" {
		order = "coalesce(c.decided_at, c.source_updated_at, c.created_at) desc, c.id desc"
	}
	if q.Get("order") == "random" {
		order = "random()"
	}
	query := fmt.Sprintf(`select %s, (select v.value from civic_votes v where v.item_id=c.id and v.resident_id::text=$1) as my_vote
		from civic_items c where %s order by %s limit $%d offset $%d`, civicCols, strings.Join(where, " and "), order, len(args)-1, len(args))
	raw, err := a.queryJSON(r.Context(), query, args...)
	if err != nil {
		return nil, err
	}
	var items []json.RawMessage
	_ = json.Unmarshal(raw, &items)
	more := len(items) > limit
	if more {
		items = items[:limit]
	}
	if items == nil {
		items = []json.RawMessage{}
	}
	return map[string]any{"items": items, "more": more}, nil
}

func (a *App) apiCivicSummary(w http.ResponseWriter, r *http.Request) (any, error) {
	a.ensureFirstSync(w, r)
	return a.rowJSON(r.Context(), `select
		(select coalesce(json_object_agg(k, n), '{}') from (select kind||':'||color as k, count(*) as n from civic_items where published group by 1) t) as counts,
		(select count(*) from civic_votes) as votes,
		(select count(*) from comments where not hidden) as comments,
		(select count(*) from residents where level >= 2 and deleted_at is null) as verified,
		(select max(finished_at) from sync_runs where job='knesset' and ok) as last_sync,
		(select coalesce(json_agg(distinct category), '[]') from civic_items where published and category is not null) as categories`)
}

func (a *App) apiCivicItem(w http.ResponseWriter, r *http.Request) (any, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return nil, errf(404, "לא נמצא")
	}
	raw, err := a.civicItem(r.Context(), id, a.residentID(r))
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return raw, nil
	}
	if g := a.itemGap(r.Context(), id); g != nil {
		m["gap"] = g
	}
	if md := a.topicMedia(r, id); len(md) > 0 {
		m["media"] = md
	}
	return m, nil
}

func (a *App) civicItem(ctx context.Context, id int64, residentID string) (json.RawMessage, error) {
	return a.rowJSON(ctx, fmt.Sprintf(`select %s, (select v.value from civic_votes v where v.item_id=c.id and v.resident_id::text=$2) as my_vote,
		(select coalesce(json_object_agg(city, n), '{}') from (select r.city, count(*) as n from civic_votes v join residents r on r.id=v.resident_id
			where v.item_id=c.id group by r.city having count(*) >= (select (value#>>'{}')::int from settings where key='k_threshold')) t) as by_city
		from civic_items c where c.id=$1 and c.published`, civicCols), id, residentID)
}

func locked(color string, reopened sql.NullString) bool {
	return (color == "red" || color == "gray") && !reopened.Valid
}

func (a *App) apiCivicVote(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	if res.Level < 1 {
		return nil, errf(403, "צריך לאמת טלפון כדי להצביע")
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return nil, errf(404, "לא נמצא")
	}
	var in struct {
		Value *int `json:"value"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if in.Value == nil || *in.Value < -1 || *in.Value > 1 {
		return nil, errf(400, "בחירה לא תקינה")
	}
	var color string
	var reopened sql.NullString
	if err := a.DB.QueryRowContext(r.Context(), "select color, reopened_note from civic_items where id=$1 and published", id).Scan(&color, &reopened); err != nil {
		return nil, err
	}
	if locked(color, reopened) {
		return nil, errf(409, "הנושא נעול. ההחלטה כבר התקבלה, ולכן אי אפשר להצביע עליו")
	}
	if _, err := a.DB.ExecContext(r.Context(), `insert into civic_votes (item_id, resident_id, value, level) values ($1,$2,$3,$4)
		on conflict (item_id, resident_id) do update set value=excluded.value, level=excluded.level, updated_at=now()`, id, res.ID, *in.Value, res.Level); err != nil {
		return nil, err
	}
	return a.civicItem(r.Context(), id, res.ID)
}

// ---------- discussion ----------

var targetRe = regexp.MustCompile(`^(item|issue):(\d{1,12})$`)

// targetOpen reports whether a discussion target exists and is still open for comments.
func (a *App) targetOpen(ctx context.Context, target string) (bool, error) {
	mm := targetRe.FindStringSubmatch(target)
	if mm == nil {
		return false, errf(400, "נושא לא תקין")
	}
	if mm[1] == "issue" {
		var ok bool
		err := a.DB.QueryRowContext(ctx, "select true from issues where id=$1", mm[2]).Scan(&ok)
		return ok, err
	}
	var color string
	var reopened sql.NullString
	if err := a.DB.QueryRowContext(ctx, "select color, reopened_note from civic_items where id=$1 and published", mm[2]).Scan(&color, &reopened); err != nil {
		return false, err
	}
	return !locked(color, reopened), nil
}

func (a *App) apiComments(w http.ResponseWriter, r *http.Request) (any, error) {
	target := r.URL.Query().Get("target")
	if !targetRe.MatchString(target) {
		return nil, errf(400, "נושא לא תקין")
	}
	return a.queryJSON(r.Context(), `select c.id, c.first_name, c.city, c.body, c.created_at, c.resident_id::text = $2 as mine,
		exists(select 1 from comment_reports x where x.comment_id=c.id and x.resident_id::text=$2) as reported
		from comments c where c.target=$1 and not c.hidden order by c.created_at asc limit 300`, target, a.residentID(r))
}

func (a *App) apiNewComment(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	if res.Level < 1 {
		return nil, errf(403, "צריך לאמת טלפון כדי להשתתף בדיון")
	}
	var in struct{ Target, Body string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	body := strings.TrimSpace(in.Body)
	if n := utf8.RuneCountInString(body); n < 2 || n > 600 {
		return nil, errf(400, "תגובה בין 2 ל-600 תווים")
	}
	mr := moderate(body)
	if mr.Block {
		return nil, errf(422, "%s", mr.Msg)
	}
	open, err := a.targetOpen(r.Context(), in.Target)
	if err != nil {
		return nil, err
	}
	if !open {
		return nil, errf(409, "הנושא נעול לתגובות")
	}
	var today int
	_ = a.DB.QueryRowContext(r.Context(), "select count(*) from comments where resident_id=$1 and created_at > now() - interval '24 hours'", res.ID).Scan(&today)
	if today >= 30 {
		return nil, errf(429, "הגעת למגבלת התגובות היומית. אפשר להמשיך מחר")
	}
	city := res.City
	first := strings.Fields(res.Name + " ")[0]
	var id int64
	if err := a.DB.QueryRowContext(r.Context(), "insert into comments (target, resident_id, first_name, city, body, flag_reason) values ($1,$2,$3,$4,$5,nullif($6,'')) returning id",
		in.Target, res.ID, first, city, body, mr.Reason).Scan(&id); err != nil {
		return nil, err
	}
	a.onComment(r.Context(), in.Target, res.ID, first, city, body)
	return map[string]any{"id": id}, nil
}

func (a *App) apiReportComment(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	id := r.PathValue("id")
	rr, err := a.DB.ExecContext(r.Context(), "insert into comment_reports (comment_id, resident_id) select id, $2 from comments where id::text=$1 on conflict do nothing", id, res.ID)
	if err != nil {
		return nil, err
	}
	if n, _ := rr.RowsAffected(); n > 0 {
		// Three separate reports hide a comment until an admin looks at it.
		_, _ = a.DB.ExecContext(r.Context(), "update comments set reports=reports+1, hidden = hidden or reports+1 >= 3, hidden_reason = case when reports+1 >= 3 then 'דווח 3 פעמים' else hidden_reason end where id::text=$1", id)
	}
	return nil, nil
}

// ---------- Knesset sync ----------

var knessetOData = func() string {
	if v := os.Getenv("KNESSET_ODATA_URL"); v != "" { // tests point this at a local fake
		return v
	}
	return "https://knesset.gov.il/OdataV4/ParliamentInfo/"
}()

type knessetBill struct {
	ID                 int64   `json:"Id"`
	KnessetNum         int     `json:"KnessetNum"`
	Name               string  `json:"Name"`
	SubTypeDesc        *string `json:"SubTypeDesc"`
	StatusID           *int    `json:"StatusID"`
	PublicationDate    *string `json:"PublicationDate"`
	IsContinuationBill *bool   `json:"IsContinuationBill"`
	SummaryLaw         *string `json:"SummaryLaw"`
	LastUpdatedDate    *string `json:"LastUpdatedDate"`
}

func (a *App) odata(ctx context.Context, path string, out any) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, knessetOData+path, nil)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "B2ME civic sync (+https://b2me.info)")
	client := &http.Client{Timeout: 45 * time.Second}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		res, err := client.Do(req)
		if err == nil {
			func() {
				defer res.Body.Close()
				if res.StatusCode != 200 {
					err = fmt.Errorf("knesset status %d", res.StatusCode)
					return
				}
				err = json.NewDecoder(res.Body).Decode(out)
			}()
		}
		if err == nil {
			return nil
		}
		lastErr = err
		time.Sleep(time.Duration(attempt+1) * 2 * time.Second)
	}
	return lastErr
}

func knessetTime(s *string) any {
	if s == nil || *s == "" {
		return nil
	}
	for _, f := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02T15:04:05"} {
		if t, err := time.ParseInLocation(f, *s, israel()); err == nil {
			return t
		}
	}
	return nil
}

func (a *App) startRun(ctx context.Context, job string) (int64, error) {
	var running bool
	_ = a.DB.QueryRowContext(ctx, "select exists(select 1 from sync_runs where job=$1 and finished_at is null and started_at > now() - interval '10 minutes')", job).Scan(&running)
	if running {
		return 0, errf(409, "סנכרון כבר רץ כרגע")
	}
	var id int64
	err := a.DB.QueryRowContext(ctx, "insert into sync_runs (job) values ($1) returning id", job).Scan(&id)
	return id, err
}

func (a *App) endRun(id int64, stats map[string]any, runErr error) {
	b, _ := json.Marshal(stats)
	var msg any
	if runErr != nil {
		msg = runErr.Error()
	}
	_, _ = a.DB.ExecContext(context.Background(), "update sync_runs set finished_at=now(), ok=$2, stats=$3, error=$4 where id=$1", id, runErr == nil, b, msg)
}

// SyncKnesset pulls every bill of the current (26th) Knesset and every law the 25th Knesset passed,
// and upserts them as civic items. It is idempotent and safe to run as often as wanted.
func (a *App) SyncKnesset(ctx context.Context) (map[string]any, error) {
	runID, err := a.startRun(ctx, "knesset")
	if err != nil {
		return nil, err
	}
	stats := map[string]any{}
	err = a.syncKnesset(ctx, stats)
	a.endRun(runID, stats, err)
	return stats, err
}

func (a *App) syncKnesset(ctx context.Context, stats map[string]any) error {
	var st struct {
		Value []struct {
			ID   int    `json:"Id"`
			Desc string `json:"Desc"`
		} `json:"value"`
	}
	if err := a.odata(ctx, "KNS_Status?$filter=TypeID%20eq%202&$select=Id,Desc&$format=json", &st); err != nil {
		return fmt.Errorf("statuses: %w", err)
	}
	labels := map[int]string{}
	for _, s := range st.Value {
		labels[s.ID] = s.Desc
	}
	sel := "$select=Id,KnessetNum,Name,SubTypeDesc,StatusID,PublicationDate,IsContinuationBill,SummaryLaw,LastUpdatedDate"
	sets := []struct{ name, filter string }{
		{"k26", "KnessetNum eq 26"},
		{"k25_laws", "KnessetNum eq 25 and StatusID eq 118"},
	}
	total := 0
	for _, set := range sets {
		n := 0
		for skip := 0; skip < 20000; skip += 100 {
			var page struct {
				Value []knessetBill `json:"value"`
			}
			path := "KNS_Bill?$filter=" + url.PathEscape(set.filter) + "&" + sel + "&$orderby=Id&$top=100&$skip=" + strconv.Itoa(skip) + "&$format=json"
			if err := a.odata(ctx, path, &page); err != nil {
				return fmt.Errorf("%s at %d: %w", set.name, skip, err)
			}
			if err := a.upsertBills(ctx, page.Value, labels); err != nil {
				return fmt.Errorf("%s page %d: %w", set.name, skip, err)
			}
			n += len(page.Value)
			if len(page.Value) < 100 {
				break
			}
		}
		stats[set.name] = n
		total += n
	}
	stats["total"] = total
	return nil
}

// upsertBills writes one page of bills in a single statement (one round trip to the database).
func (a *App) upsertBills(ctx context.Context, bills []knessetBill, labels map[int]string) error {
	if len(bills) == 0 {
		return nil
	}
	const cols = 14
	vals := make([]string, 0, len(bills))
	args := make([]any, 0, len(bills)*cols+1)
	ext := make([]string, 0, len(bills))
	for k, b := range bills {
		status := 0
		if b.StatusID != nil {
			status = *b.StatusID
		}
		color, stage := billColor(status)
		label := labels[status]
		if label == "" {
			label = billStages[stage]
		}
		subtype := ""
		if b.SubTypeDesc != nil {
			subtype = *b.SubTypeDesc
		}
		cont := b.IsContinuationBill != nil && *b.IsContinuationBill
		var outcome, decided any
		if color == "red" {
			decided = knessetTime(b.PublicationDate)
			if decided == nil {
				decided = knessetTime(b.LastUpdatedDate)
			}
			if b.SummaryLaw != nil && strings.TrimSpace(*b.SummaryLaw) != "" {
				outcome = strings.TrimSpace(*b.SummaryLaw)
			} else {
				outcome = fmt.Sprintf("החוק התקבל בקריאה שלישית בכנסת ה-%d.", b.KnessetNum)
			}
		}
		link := fmt.Sprintf("https://main.knesset.gov.il/Activity/Legislation/Laws/Pages/LawBill.aspx?t=lawsuggestionssearch&lawitemid=%d", b.ID)
		ph := make([]string, cols)
		for c := 0; c < cols; c++ {
			ph[c] = "$" + strconv.Itoa(k*cols+c+1)
		}
		vals = append(vals, "('bill','knesset',"+strings.Join(ph, ",")+")")
		ext = append(ext, strconv.FormatInt(b.ID, 10))
		args = append(args, strconv.FormatInt(b.ID, 10), b.KnessetNum, cleanBillTitle(b.Name), status, label, stage, color, categorize(b.Name), subtype,
			link, cont, outcome, decided, knessetTime(b.LastUpdatedDate))
	}
	args = append(args, pq.Array(ext))
	// "old" sees the rows as they were before this statement, so we can tell whose colour changed.
	rows, err := a.DB.QueryContext(ctx, `with old as (select external_id, color from civic_items where source='knesset' and external_id = any($`+strconv.Itoa(len(args))+`)),
		up as (insert into civic_items (kind, source, external_id, knesset, title, status_code, status_label, stage, color, category, subtype,
			source_url, is_continuation, outcome, decided_at, source_updated_at)
		values `+strings.Join(vals, ",")+`
		on conflict (source, external_id) do update set knesset=excluded.knesset, title=excluded.title, status_code=excluded.status_code,
			status_label=excluded.status_label, stage=excluded.stage, color=excluded.color, subtype=excluded.subtype, source_url=excluded.source_url,
			is_continuation=excluded.is_continuation, outcome=coalesce(civic_items.outcome, excluded.outcome), decided_at=coalesce(excluded.decided_at, civic_items.decided_at),
			source_updated_at=excluded.source_updated_at, updated_at=now()
		where civic_items.status_code is distinct from excluded.status_code or civic_items.source_updated_at is distinct from excluded.source_updated_at
		returning id, external_id, title, color, status_label, published)
		select up.id, up.title, up.color, coalesce(up.status_label,'') from up join old using (external_id)
		where old.color is distinct from up.color and up.published`, args...)
	if err != nil {
		return err
	}
	type change struct {
		id                  int64
		title, color, label string
	}
	var changed []change
	for rows.Next() {
		var c change
		if rows.Scan(&c.id, &c.title, &c.color, &c.label) == nil {
			changed = append(changed, c)
		}
	}
	rows.Close()
	for _, c := range changed {
		a.onItemColor(ctx, c.id, c.title, c.color, c.label)
	}
	return rows.Err()
}

// ensureFirstSync fills the database once, so the first visitor after a fresh install sees real data.
func (a *App) ensureFirstSync(w http.ResponseWriter, r *http.Request) {
	// Runs only until the first successful sync; after that the nightly job keeps the data fresh.
	var synced, recent bool
	if err := a.DB.QueryRowContext(r.Context(), `select exists(select 1 from sync_runs where job='knesset' and ok),
		exists(select 1 from sync_runs where job='knesset' and finished_at is null and started_at > now() - interval '10 minutes')`).Scan(&synced, &recent); err != nil || synced || recent {
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(4 * time.Minute))
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Minute)
	defer cancel()
	if _, err := a.SyncKnesset(ctx); err != nil {
		a.Log.Warn("first knesset sync", "err", err)
	}
}

// ---------- cron ----------

// CronToken is derived from the server keys; the admin screen shows it for setting up Cloud Scheduler.
func (a *App) CronToken() string {
	return fmt.Sprintf("%x", a.hash("cron-nightly"))[:40]
}

func (a *App) cronNightly(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Cron-Token") != a.CronToken() {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(9 * time.Minute))
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 8*time.Minute)
	defer cancel()
	out := map[string]any{}
	if st, err := a.SyncKnesset(ctx); err != nil {
		out["knesset_error"] = err.Error()
	} else {
		out["knesset"] = st
	}
	if st, err := a.SyncKnessetVotes(ctx); err != nil {
		out["votes_error"] = err.Error()
	} else {
		out["votes"] = st
	}
	if st, err := a.RunRadar(ctx); err != nil {
		out["radar_error"] = err.Error()
	} else {
		out["radar"] = st
	}
	if st, err := a.RunNews(ctx); err != nil {
		out["news_error"] = err.Error()
	} else {
		out["news"] = st
	}
	if st, err := a.FillSummaries(ctx, 5); err != nil {
		out["summaries_error"] = err.Error()
	} else {
		out["summaries"] = st
	}
	writeJSON(w, http.StatusOK, out)
}

// ---------- admin ----------

func (a *App) admCivicList(w http.ResponseWriter, r *http.Request) (any, error) {
	q := r.URL.Query()
	where := []string{"true"}
	args := []any{}
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, strings.ReplaceAll(cond, "?", "$"+strconv.Itoa(len(args))))
	}
	if k := q.Get("kind"); k != "" {
		add("kind = ?", k)
	}
	switch q.Get("view") {
	case "drafts":
		where = append(where, "not published")
	case "open":
		where = append(where, "published and color in ('green','orange')")
	}
	if s := strings.TrimSpace(q.Get("q")); s != "" {
		add("title ilike ?", "%"+s+"%")
	}
	return a.queryJSON(r.Context(), `select id, kind, source, title, summary, outcome, status_label, color, category, city, amount_ils, source_url, sources,
		published, reopened_note, knesset, created_at, source_updated_at,
		(select count(*) from civic_votes v where v.item_id=c.id) as votes,
		(select count(*) from comments m where m.target='item:'||c.id) as comments
		from civic_items c where `+strings.Join(where, " and ")+` order by published, coalesce(source_updated_at, created_at) desc limit 300`, args...)
}

type civicInput struct {
	Kind         *string `json:"kind"`
	Title        *string `json:"title"`
	Summary      *string `json:"summary"`
	Outcome      *string `json:"outcome"`
	Color        *string `json:"color"`
	StatusLabel  *string `json:"status_label"`
	Category     *string `json:"category"`
	City         *string `json:"city"`
	AmountILS    *int64  `json:"amount_ils"`
	SourceURL    *string `json:"source_url"`
	Published    *bool   `json:"published"`
	ReopenedNote *string `json:"reopened_note"`
	Subtype      *string `json:"subtype"`
	ImageURL     *string `json:"image_url"`
	VideoURL     *string `json:"video_url"`
	VoteQuestion *string `json:"vote_question"`
	Sources      []struct {
		Title string `json:"title"`
		URL   string `json:"url"`
	} `json:"sources"`
}

// photos and videos of topics are files of the site itself
var topicMediaRe = regexp.MustCompile(`^/assets/topics/[a-z0-9-]+\.(jpg|mp4)$`)

func (in civicInput) validate() error {
	for _, u := range []*string{in.ImageURL, in.VideoURL} {
		if u != nil && *u != "" && !topicMediaRe.MatchString(*u) {
			return errf(400, "תמונה או סרטון חייבים להיות קובץ מתוך /assets/topics/")
		}
	}
	if in.Kind != nil && *in.Kind != "bill" && *in.Kind != "gov" && *in.Kind != "budget" && *in.Kind != "city" && *in.Kind != "news" {
		return errf(400, "סוג לא מוכר")
	}
	if in.Color != nil && *in.Color != "green" && *in.Color != "orange" && *in.Color != "red" && *in.Color != "gray" {
		return errf(400, "צבע לא מוכר")
	}
	if in.Title != nil && utf8.RuneCountInString(strings.TrimSpace(*in.Title)) < 4 {
		return errf(400, "כותרת קצרה מדי")
	}
	if in.SourceURL != nil && *in.SourceURL != "" && !strings.HasPrefix(*in.SourceURL, "https://") {
		return errf(400, "קישור למקור חייב להתחיל ב-https://")
	}
	return nil
}

func (a *App) admCivicNew(w http.ResponseWriter, r *http.Request) (any, error) {
	var in civicInput
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if in.Kind == nil || in.Title == nil {
		return nil, errf(400, "חסרים סוג וכותרת")
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	color := "green"
	if in.Color != nil {
		color = *in.Color
	}
	pub := in.Published == nil || *in.Published
	srcs := []map[string]string{}
	for _, s := range in.Sources {
		if strings.HasPrefix(s.URL, "https://") && len(s.URL) < 600 {
			srcs = append(srcs, map[string]string{"title": clipRunes(strings.TrimSpace(s.Title), 80), "url": s.URL})
		}
	}
	if in.SourceURL == nil && len(srcs) > 0 {
		u := srcs[0]["url"]
		in.SourceURL = &u
	}
	sb, _ := json.Marshal(srcs)
	var id int64
	err := a.DB.QueryRowContext(r.Context(), `insert into civic_items (kind, source, external_id, title, summary, outcome, color, status_label, category, city, amount_ils, source_url, published, source_updated_at, subtype, sources, image_url, video_url, vote_question)
		values ($1,'admin',gen_random_uuid()::text,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,now(),$12,$13,$14,$15,$16) returning id`,
		*in.Kind, strings.TrimSpace(*in.Title), nz(in.Summary), nz(in.Outcome), color, nz(in.StatusLabel), nz(in.Category), nz(in.City), in.AmountILS, nz(in.SourceURL), pub, nz(in.Subtype), sb, nz(in.ImageURL), nz(in.VideoURL), nz(in.VoteQuestion)).Scan(&id)
	if err == nil && pub && (*in.Kind == "city" || *in.Kind == "news") {
		a.onCityTopic(r.Context(), id)
	}
	return map[string]any{"id": id}, err
}

func nz(s *string) any {
	if s == nil || strings.TrimSpace(*s) == "" {
		return nil
	}
	return strings.TrimSpace(*s)
}

func (a *App) admCivicPatch(w http.ResponseWriter, r *http.Request) (any, error) {
	var in civicInput
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	sets := []string{}
	args := []any{r.PathValue("id")}
	set := func(col string, v any) {
		args = append(args, v)
		sets = append(sets, col+"=$"+strconv.Itoa(len(args)))
	}
	if in.Title != nil {
		set("title", strings.TrimSpace(*in.Title))
	}
	if in.Summary != nil {
		set("summary", nz(in.Summary))
	}
	if in.Outcome != nil {
		set("outcome", nz(in.Outcome))
	}
	if in.Color != nil {
		set("color", *in.Color)
		if *in.Color == "red" {
			sets = append(sets, "decided_at=coalesce(decided_at, now())")
		}
	}
	if in.StatusLabel != nil {
		set("status_label", nz(in.StatusLabel))
	}
	if in.Category != nil {
		set("category", nz(in.Category))
	}
	if in.City != nil {
		set("city", nz(in.City))
	}
	if in.AmountILS != nil {
		set("amount_ils", *in.AmountILS)
	}
	if in.SourceURL != nil {
		set("source_url", nz(in.SourceURL))
	}
	if in.Subtype != nil {
		set("subtype", nz(in.Subtype))
	}
	if in.ImageURL != nil {
		set("image_url", nz(in.ImageURL))
	}
	if in.VideoURL != nil {
		set("video_url", nz(in.VideoURL))
	}
	if in.VoteQuestion != nil {
		set("vote_question", nz(in.VoteQuestion))
	}
	if in.Published != nil {
		set("published", *in.Published)
	}
	if in.ReopenedNote != nil {
		set("reopened_note", nz(in.ReopenedNote))
	}
	if len(sets) == 0 {
		return nil, nil
	}
	ctx := r.Context()
	var oldColor, kind string
	var oldPub bool
	_ = a.DB.QueryRowContext(ctx, "select color, published, kind from civic_items where id::text=$1", r.PathValue("id")).Scan(&oldColor, &oldPub, &kind)
	var id int64
	var title, color, label string
	var pub bool
	if err := a.DB.QueryRowContext(ctx, "update civic_items set "+strings.Join(sets, ", ")+", updated_at=now() where id::text=$1 returning id, title, color, coalesce(status_label,''), published", args...).Scan(&id, &title, &color, &label, &pub); err != nil {
		return nil, err
	}
	if pub && oldPub && color != oldColor {
		a.onItemColor(ctx, id, title, color, label)
	}
	if pub && !oldPub && (kind == "city" || kind == "news") {
		a.onCityTopic(ctx, id)
	}
	return nil, nil
}

func (a *App) admCivicDelete(w http.ResponseWriter, r *http.Request) (any, error) {
	_, err := a.DB.ExecContext(r.Context(), "delete from civic_items where id::text=$1 and source <> 'knesset'", r.PathValue("id"))
	return nil, err
}

func (a *App) admSyncInfo(w http.ResponseWriter, r *http.Request) (any, error) {
	runs, err := a.queryJSON(r.Context(), "select id, job, started_at, finished_at, ok, stats, error from sync_runs order by id desc limit 20")
	if err != nil {
		return nil, err
	}
	base := a.publicBase(r)
	spend, _ := a.aiSpendReport(r.Context())
	cov, _ := a.cityCoverage(r.Context())
	var ns newsSettings
	_ = a.setting(r.Context(), "news", &ns)
	ns.defaults()
	return map[string]any{"coverage": cov, "city_target": ns.CityTarget, "runs": runs, "cron_url": base + "/internal/cron/nightly", "weekly_url": base + "/internal/cron/weekly", "backup_url": base + "/internal/cron/backup", "cron_token": a.CronToken(), "ai_key": a.Cfg.AnthropicKey != "", "spend": spend}, nil
}

func (a *App) admSyncKnesset(w http.ResponseWriter, r *http.Request) (any, error) {
	st, err := a.SyncKnesset(r.Context())
	if err != nil {
		return st, err
	}
	if vs, err := a.SyncKnessetVotes(r.Context()); err != nil {
		st["votes_error"] = err.Error()
	} else {
		st["votes"] = vs
	}
	return st, nil
}

// admFillCities tops up two of the emptiest cities per call; the admin page calls it again and again.
func (a *App) admFillCities(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		Small bool `json:"small"`
	}
	_ = readJSON(r, &in)
	return a.FillCities(r.Context(), 2, in.Small)
}

func (a *App) admSyncRadar(w http.ResponseWriter, r *http.Request) (any, error) {
	st, err := a.RunRadar(r.Context())
	if err != nil {
		a.Log.Warn("radar", "err", err)
		st = map[string]any{"skipped": "שגיאה: " + err.Error()}
	}
	if ns, err := a.RunNews(r.Context()); err != nil {
		st["news_error"] = err.Error()
	} else {
		st["news"] = ns
	}
	return st, nil
}

func (a *App) admComments(w http.ResponseWriter, r *http.Request) (any, error) {
	return a.queryJSON(r.Context(), `select c.id, c.target, c.first_name, c.city, c.body, c.reports, c.hidden, c.hidden_reason, c.flag_reason, c.created_at,
		coalesce((select title from civic_items i where 'item:'||i.id = c.target), (select title from issues s where 'issue:'||s.id = c.target)) as topic
		from comments c order by ((c.reports > 0 or c.flag_reason is not null) and not c.hidden) desc, c.created_at desc limit 300`)
}

func (a *App) admHideComment(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Hidden bool }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	_, err := a.DB.ExecContext(r.Context(), "update comments set hidden=$2, hidden_reason=case when $2 then 'הוסתר על ידי מנהל' else null end, reports=case when $2 then reports else 0 end, flag_reason=case when $2 then flag_reason else null end where id::text=$1", r.PathValue("id"), in.Hidden)
	return nil, err
}
