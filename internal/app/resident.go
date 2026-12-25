package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"
)

const residentCookie = "b2me_s"

type resident struct {
	ID        string
	Name      string
	Hood      string
	City      string
	Level     int
	PhoneOK   bool
	LocMethod string
	LocChecks map[string]any
	DocStatus string
	Interests []string
	Onboarded bool
}

func (a *App) residentRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/config", a.h(a.apiConfig))
	m.HandleFunc("GET /api/me", a.h(a.apiMe))
	m.HandleFunc("POST /api/consent", a.h(a.apiConsent))
	m.HandleFunc("PATCH /api/me", a.h(a.apiUpdateMe))
	m.HandleFunc("POST /api/otp/start", a.h(a.apiOTPStart))
	m.HandleFunc("POST /api/otp/check", a.h(a.apiOTPCheck))
	m.HandleFunc("POST /api/location", a.h(a.apiLocation))
	m.HandleFunc("POST /api/doc", a.h(a.apiDoc))
	m.HandleFunc("GET /api/hoods", a.h(a.apiHoods))
	m.HandleFunc("GET /api/issues", a.h(a.apiIssues))
	m.HandleFunc("POST /api/issues", a.h(a.apiNewIssue))
	m.HandleFunc("POST /api/issues/{id}/vote", a.h(a.apiVote))
	m.HandleFunc("POST /api/issues/{id}/letter", a.h(a.apiLetter))
	m.HandleFunc("POST /api/letters/{id}/approve", a.h(a.apiApproveLetter))
	m.HandleFunc("POST /api/issues/{id}/pledge", a.h(a.apiPledge))
	m.HandleFunc("GET /api/commitments", a.h(a.apiCommitments))
	m.HandleFunc("GET /api/aid", a.h(a.apiAid))
	m.HandleFunc("POST /api/aid", a.h(a.apiNewAid))
	m.HandleFunc("POST /api/aid/{id}/reply", a.h(a.apiAidReply))
	m.HandleFunc("GET /api/surveys", a.h(a.apiSurveys))
	m.HandleFunc("POST /api/surveys/{id}/answer", a.h(a.apiAnswer))
	m.HandleFunc("GET /api/businesses", a.h(a.apiBusinesses))
	m.HandleFunc("POST /api/pro/trial", a.h(a.apiProTrial))
	m.HandleFunc("POST /api/pro/cancel", a.h(a.apiProCancel))
	m.HandleFunc("GET /api/me/export", a.h(a.apiExport))
	m.HandleFunc("POST /api/me/delete", a.h(a.apiDeleteMe))
	m.HandleFunc("POST /api/logout", a.h(a.apiLogout))
	m.HandleFunc("POST /api/events", a.h(a.apiEvent))
	m.HandleFunc("POST /api/leads", a.h(a.apiLead))
}

// ---------- session ----------

func (a *App) currentResident(r *http.Request) (*resident, error) {
	c, err := r.Cookie(residentCookie)
	if err != nil || c.Value == "" {
		return nil, nil
	}
	var res resident
	var checks []byte
	var phoneAt sql.NullTime
	var name, hood, loc sql.NullString
	var city sql.NullString
	err = a.DB.QueryRowContext(r.Context(), `select r.id, r.name, r.hood, r.city, r.level, r.phone_verified_at, r.loc_method, r.loc_checks, r.doc_status, r.interests, r.onboarded
		from sessions s join residents r on r.id = s.resident_id
		where s.token_hash = $1 and s.expires_at > now() and r.deleted_at is null`, a.hash("tok:"+c.Value)).
		Scan(&res.ID, &name, &hood, &city, &res.Level, &phoneAt, &loc, &checks, &res.DocStatus, pq.Array(&res.Interests), &res.Onboarded)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	res.Name, res.Hood, res.LocMethod, res.PhoneOK = name.String, hood.String, loc.String, phoneAt.Valid
	res.City = city.String
	if res.City == "" {
		res.City = "ירושלים"
	}
	_ = json.Unmarshal(checks, &res.LocChecks)
	return &res, nil
}

func (a *App) mustResident(r *http.Request) (*resident, error) {
	res, err := a.currentResident(r)
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, errf(http.StatusUnauthorized, "צריך להירשם קודם")
	}
	return res, nil
}

func (a *App) startSession(ctx context.Context, w http.ResponseWriter, residentID string) error {
	tok, h := a.newToken()
	exp := time.Now().Add(180 * 24 * time.Hour)
	if _, err := a.DB.ExecContext(ctx, "insert into sessions (token_hash, resident_id, expires_at) values ($1,$2,$3)", h, residentID, exp); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: residentCookie, Value: tok, Path: "/", Expires: exp, HttpOnly: true, Secure: a.Cfg.Secure, SameSite: http.SameSiteLaxMode})
	return nil
}

// recomputeLevel derives the verification level on the server; the browser can never set it.
// 1 = phone verified · 2 = phone + GPS inside the pilot area (+ Israeli time zone, + IP check when available)
// 3 = level 2 + a document approved by an admin.
func (a *App) recomputeLevel(ctx context.Context, id string) (int, error) {
	var phoneAt sql.NullTime
	var loc sql.NullString
	var checks []byte
	var doc string
	if err := a.DB.QueryRowContext(ctx, "select phone_verified_at, loc_method, loc_checks, doc_status from residents where id=$1", id).Scan(&phoneAt, &loc, &checks, &doc); err != nil {
		return 0, err
	}
	var c map[string]any
	_ = json.Unmarshal(checks, &c)
	lvl := 0
	if phoneAt.Valid {
		lvl = 1
		gpsOK := c["gps_in_area"] == true && c["tz_israel"] == true && c["vpn_or_proxy"] != true
		if loc.String == "gps" && gpsOK {
			lvl = 2
			if doc == "approved" {
				lvl = 3
			}
		}
	}
	if _, err := a.DB.ExecContext(ctx, "update residents set level=$2, updated_at=now() where id=$1", id, lvl); err != nil {
		return 0, err
	}
	_, err := a.DB.ExecContext(ctx, "update votes set counted = ($2 >= 2) where resident_id=$1", id, lvl)
	return lvl, err
}

// ---------- config & profile ----------

func (a *App) apiConfig(w http.ResponseWriter, r *http.Request) (any, error) {
	s, err := a.settings(r.Context())
	if err != nil {
		return nil, err
	}
	hoods := make([]string, len(Hoods))
	for i, h := range Hoods {
		hoods[i] = h.Name
	}
	return map[string]any{
		"app": "B2ME", "modules": s["modules"], "election_mode": s["election_mode"], "quotas": s["quotas"],
		"prices": s["prices"], "consent_version": s["consent_version"], "k_threshold": s["k_threshold"],
		"sms": a.SMS.Name(), "hoods": hoods,
	}, nil
}

func (a *App) apiMe(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.currentResident(r)
	if err != nil || res == nil {
		return map[string]any{"resident": nil}, err
	}
	me, err := a.rowJSON(r.Context(), `select id, name, last_name, city, household, phone_last4, phone_verified_at is not null as phone_ok, phone_method, hood, street,
		loc_method, loc_checks, doc_status, level, interests, onboarded, consent_version, consent_at, marketing_consent, credits, created_at,
		(select count(*) from votes v where v.resident_id = r.id) as votes,
		(select count(*) from letters l where l.resident_id = r.id) as letters,
		(select count(*) from letters l where l.resident_id = r.id and l.created_at > date_trunc('month', now())) as letters_month,
		(select count(*) from votes v join issues i on i.id=v.issue_id where v.resident_id = r.id and i.stage >= 3) as impact_done,
		exists(select 1 from subscriptions s where s.resident_id = r.id and s.product='pro' and s.status in ('trial','active') and (s.ends_at is null or s.ends_at > now())) as pro
		from residents r where id = $1`, res.ID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"resident": me}, nil
}

func (a *App) apiConsent(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		Accept    bool `json:"accept"`
		Marketing bool `json:"marketing"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if !in.Accept {
		return nil, errf(400, "בלי הסכמה לתנאי הפיילוט אי אפשר להמשיך")
	}
	if res, _ := a.currentResident(r); res != nil {
		return map[string]string{"id": res.ID}, nil
	}
	var ver string
	_ = a.setting(r.Context(), "consent_version", &ver)
	var id string
	if err := a.DB.QueryRowContext(r.Context(), "insert into residents (consent_version, consent_at, marketing_consent) values ($1, now(), $2) returning id", ver, in.Marketing).Scan(&id); err != nil {
		return nil, err
	}
	a.privacy(r.Context(), id, "resident", "consent", map[string]any{"version": ver, "marketing": in.Marketing})
	return map[string]string{"id": id}, a.startSession(r.Context(), w, id)
}

var households = map[string]bool{"לבד": true, "זוג": true, "משפחה עם ילדים": true, "שותפים לדירה": true, "מעדיף לא לומר": true}
var topics = map[string]bool{"תחבורה": true, "ניקיון": true, "גנים ופארקים": true, "חינוך": true, "בטיחות": true, "עסקים מקומיים": true, "נגישות": true, "תרבות": true}

func (a *App) apiUpdateMe(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	var in struct {
		Name      *string   `json:"name"`
		LastName  *string   `json:"last_name"`
		Household *string   `json:"household"`
		Interests *[]string `json:"interests"`
		Onboarded *bool     `json:"onboarded"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	ctx := r.Context()
	if in.Name != nil {
		n := strings.TrimSpace(*in.Name)
		if len([]rune(n)) < 2 || len([]rune(n)) > 40 {
			return nil, errf(400, "שם בין 2 ל-40 תווים")
		}
		if _, err := a.DB.ExecContext(ctx, "update residents set name=$2, updated_at=now() where id=$1", res.ID, n); err != nil {
			return nil, err
		}
	}
	if in.LastName != nil {
		n := strings.TrimSpace(*in.LastName)
		if len([]rune(n)) < 2 || len([]rune(n)) > 40 {
			return nil, errf(400, "שם משפחה בין 2 ל-40 תווים")
		}
		if _, err := a.DB.ExecContext(ctx, "update residents set last_name=$2, updated_at=now() where id=$1", res.ID, n); err != nil {
			return nil, err
		}
	}
	if in.Household != nil {
		if !households[*in.Household] {
			return nil, errf(400, "בחירה לא תקינה")
		}
		if _, err := a.DB.ExecContext(ctx, "update residents set household=$2 where id=$1", res.ID, *in.Household); err != nil {
			return nil, err
		}
	}
	if in.Interests != nil {
		var clean []string
		for _, t := range *in.Interests {
			if topics[t] {
				clean = append(clean, t)
			}
		}
		if _, err := a.DB.ExecContext(ctx, "update residents set interests=$2 where id=$1", res.ID, pq.Array(clean)); err != nil {
			return nil, err
		}
	}
	if in.Onboarded != nil && *in.Onboarded {
		if _, err := a.DB.ExecContext(ctx, "update residents set onboarded=true where id=$1", res.ID); err != nil {
			return nil, err
		}
	}
	return a.apiMe(w, r)
}

// ---------- phone verification ----------

func (a *App) apiOTPStart(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	var in struct {
		Phone string `json:"phone"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	phone, err := normalizeILPhone(in.Phone)
	if err != nil {
		return nil, err
	}
	ph := a.hash("phone:" + phone)
	ip := clientIP(r)
	// this device already verified this number: no new SMS
	var already bool
	_ = a.DB.QueryRowContext(r.Context(), "select exists(select 1 from residents where id=$1 and phone_hash=$2 and phone_verified_at is not null)", res.ID, ph).Scan(&already)
	if already {
		return map[string]any{"sent": false, "already": true, "verified": true, "last4": phone[len(phone)-4:]}, nil
	}
	if err := a.otpAllowed(r.Context(), ph, ip); err != nil {
		return nil, err
	}
	if err := a.SMS.Start(r.Context(), phone); err != nil {
		a.Log.Error("sms start", "err", err)
		lastSMSError.Store(time.Now().In(israel()).Format("02.01 15:04") + " · " + err.Error())
		return nil, errf(503, "שליחת ה-SMS נכשלה. נסה שוב בעוד רגע")
	}
	a.smsSent(r.Context(), ph, ip)
	return map[string]any{"sent": true, "provider": a.SMS.Name(), "last4": phone[len(phone)-4:]}, nil
}

func (a *App) apiOTPCheck(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	var in struct{ Phone, Code string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	phone, err := normalizeILPhone(in.Phone)
	if err != nil {
		return nil, err
	}
	ok, err := a.SMS.Check(r.Context(), phone, strings.TrimSpace(in.Code))
	if err != nil {
		return nil, errf(503, "בדיקת הקוד נכשלה. נסה שוב")
	}
	if !ok {
		return nil, errf(400, "הקוד שגוי או שפג תוקפו")
	}
	ctx := r.Context()
	ph := a.hash("phone:" + phone)
	// Returning user on a new device: move this session to the existing resident.
	var existing string
	err = a.DB.QueryRowContext(ctx, "select id from residents where phone_hash=$1 and deleted_at is null", ph).Scan(&existing)
	if err == nil && existing != res.ID {
		_, _ = a.DB.ExecContext(ctx, "update sessions set resident_id=$2 where resident_id=$1", res.ID, existing)
		_, _ = a.DB.ExecContext(ctx, "delete from residents where id=$1 and phone_hash is null", res.ID)
		a.privacy(ctx, existing, "resident", "login-new-device", nil)
		return map[string]any{"verified": true, "returning": true}, nil
	}
	enc, err := a.sealPhone(phone)
	if err != nil {
		return nil, err
	}
	if _, err := a.DB.ExecContext(ctx, `update residents set phone_enc=$2, phone_hash=$3, phone_last4=$4, phone_verified_at=now(), phone_method=$5, updated_at=now() where id=$1`,
		res.ID, enc, ph, phone[len(phone)-4:], a.SMS.Name()); err != nil {
		return nil, err
	}
	lvl, err := a.recomputeLevel(ctx, res.ID)
	return map[string]any{"verified": true, "level": lvl}, err
}

// ---------- location ----------

func (a *App) apiLocation(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	var in struct {
		Method   string  `json:"method"` // gps | manual
		Lat      float64 `json:"lat"`
		Lng      float64 `json:"lng"`
		Accuracy float64 `json:"accuracy"`
		TZ       string  `json:"tz"`
		Hood     string  `json:"hood"`
		City     string  `json:"city"`
		Street   string  `json:"street"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	ctx := r.Context()
	checks := map[string]any{"tz_israel": israelTZ[in.TZ], "checked_at": time.Now().UTC()}
	for k, v := range a.ipCheck(ctx, clientIP(r)) {
		checks["ip_"+k] = v
		if k == "vpn_or_proxy" {
			checks["vpn_or_proxy"] = v
		}
	}
	hood, street, city := "", "", ""
	clip := func(s string, n int) string {
		s = strings.TrimSpace(s)
		if len([]rune(s)) > n {
			s = string([]rune(s)[:n])
		}
		return s
	}
	switch in.Method {
	case "gps":
		if in.Lat == 0 || in.Lng == 0 {
			return nil, errf(400, "לא התקבל מיקום")
		}
		c, h, inIsrael, err := a.locate(ctx, in.Lat, in.Lng)
		if err != nil {
			a.Log.Warn("locate", "err", err)
			return nil, errf(503, "לא הצלחנו לזהות את העיר כרגע. נסה שוב, או הזן כתובת ידנית")
		}
		checks["gps_in_area"] = inIsrael
		checks["gps_accuracy_m"] = int(in.Accuracy)
		if inIsrael {
			city, hood = clip(c, 40), clip(h, 40)
		}
	case "manual":
		city, hood, street = clip(in.City, 40), clip(in.Hood, 40), clip(in.Street, 60)
		if utf8.RuneCountInString(city) < 2 {
			return nil, errf(400, "בחר עיר או יישוב")
		}
	default:
		return nil, errf(400, "שיטת אימות לא מוכרת")
	}
	cb, _ := json.Marshal(checks)
	// The coordinates themselves are discarded here: only the neighbourhood and the check results are stored.
	if _, err := a.DB.ExecContext(ctx, "update residents set loc_method=$2, loc_checks=$3, hood=nullif($4,''), street=nullif($5,''), city=coalesce(nullif($6,''), city), updated_at=now() where id=$1",
		res.ID, in.Method, cb, hood, street, city); err != nil {
		return nil, err
	}
	lvl, err := a.recomputeLevel(ctx, res.ID)
	return map[string]any{"hood": hood, "city": city, "checks": checks, "level": lvl}, err
}

const maxDocBytes = 8 << 20

// apiDoc stores an address document (image or PDF, up to 8 MB) for level-3 verification.
// The file is encrypted before it is written and is deleted once an admin approves or rejects it.
func (a *App) apiDoc(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	if res.Level < 1 {
		return nil, errf(403, "צריך קודם לאמת טלפון")
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxDocBytes+1))
	if err != nil || len(body) > maxDocBytes {
		return nil, errf(413, "הקובץ גדול מדי. עד 8MB")
	}
	mime := docMime(body)
	if mime == "" {
		return nil, errf(415, "אפשר להעלות תמונה (JPG, PNG, HEIC) או PDF בלבד")
	}
	enc, err := sealBytes(a.Cfg.DocKey, body)
	if err != nil {
		return nil, err
	}
	tx, err := a.DB.BeginTx(r.Context(), nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(r.Context(), `insert into resident_docs (resident_id, mime, size_bytes, data_enc) values ($1,$2,$3,$4)
		on conflict (resident_id) do update set created_at=now(), mime=excluded.mime, size_bytes=excluded.size_bytes, data_enc=excluded.data_enc`, res.ID, mime, len(body), enc); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(r.Context(), "update residents set doc_status='claimed' where id=$1 and doc_status <> 'approved'", res.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	a.privacy(r.Context(), res.ID, "resident", "doc-claimed", map[string]any{"stored": true, "encrypted": true, "mime": mime, "bytes": len(body)})
	return map[string]string{"doc_status": "claimed"}, nil
}

func (a *App) apiHoods(w http.ResponseWriter, r *http.Request) (any, error) {
	city := "ירושלים"
	if res, _ := a.currentResident(r); res != nil {
		city = res.City
	} else if c := strings.TrimSpace(r.URL.Query().Get("city")); c != "" && utf8.RuneCountInString(c) <= 40 {
		city = c
	}
	return a.queryJSON(r.Context(), `select hood, count(*) filter (where level >= 2) as verified, count(*) as total
		from residents where deleted_at is null and hood is not null and city = $1 group by hood order by verified desc limit 60`, city)
}

// ---------- issues & votes ----------

func pathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, errf(400, "מזהה לא תקין")
	}
	return id, nil
}

func (a *App) apiIssues(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.currentResident(r)
	if err != nil {
		return nil, err
	}
	uid, hood, city := "", r.URL.Query().Get("hood"), "ירושלים"
	if c := strings.TrimSpace(r.URL.Query().Get("city")); c != "" && utf8.RuneCountInString(c) <= 40 {
		city = c // guests browse a city of their choice
	}
	if res != nil {
		uid, city = res.ID, res.City
		if hood == "" {
			hood = res.Hood
		}
	}
	election := a.electionMode(r.Context())
	return a.queryJSON(r.Context(), `select i.id, i.title, i.description, i.category, i.scope, i.hood, i.stage, i.fund_goal, i.official_response, i.official_at, i.is_sample, i.created_at,
		count(v.*) filter (where v.value='yes' and v.counted) as yes,
		count(v.*) filter (where v.value='no' and v.counted) as no,
		count(v.*) filter (where not v.counted) as signals,
		(select coalesce(sum(amount),0) from donations d where d.issue_id=i.id) as pledged,
		(select value from votes mv where mv.issue_id=i.id and mv.resident_id::text = $1) as my_vote
		from issues i left join votes v on v.issue_id = i.id
		where i.city = $4 and ($2 = '' or i.hood = $2 or i.scope = 'עיר') and (not $3 or not i.political)
		group by i.id order by i.stage, count(v.*) desc, i.created_at desc limit 200`, uid, hood, election, city)
}

func (a *App) apiNewIssue(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	if res.Level < 1 {
		return nil, errf(403, "צריך לאמת טלפון לפני שמעלים הצעה")
	}
	var in struct{ Title, Description, Category, Scope string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	in.Title = strings.TrimSpace(in.Title)
	if n := len([]rune(in.Title)); n < 4 || n > 140 {
		return nil, errf(400, "כותרת בין 4 ל-140 תווים")
	}
	if !topics[in.Category] {
		return nil, errf(400, "בחר תחום")
	}
	if in.Scope != "רחוב" && in.Scope != "שכונה" && in.Scope != "עיר" {
		in.Scope = "שכונה"
	}
	if len([]rune(in.Description)) > 1500 {
		return nil, errf(400, "התיאור ארוך מדי")
	}
	mr := moderate(in.Title + "\n" + in.Description)
	if mr.Block {
		return nil, errf(422, "%s", strings.Replace(mr.Msg, "התגובה", "ההצעה", 1))
	}
	var id int64
	if err := a.DB.QueryRowContext(r.Context(), "insert into issues (title, description, category, scope, hood, city, author_id, flag_reason) values ($1,$2,$3,$4,$5,$6,$7,nullif($8,'')) returning id",
		in.Title, strings.TrimSpace(in.Description), in.Category, in.Scope, res.Hood, res.City, res.ID, mr.Reason).Scan(&id); err != nil {
		return nil, err
	}
	return map[string]int64{"id": id}, nil
}

func (a *App) apiVote(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	if res.Level < 1 {
		return nil, errf(403, "צריך לאמת טלפון לפני שמצביעים")
	}
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var in struct{ Value string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if in.Value != "yes" && in.Value != "no" {
		return nil, errf(400, "הצבעה לא תקינה")
	}
	var stage int
	if err := a.DB.QueryRowContext(r.Context(), "select stage from issues where id=$1", id).Scan(&stage); err != nil {
		return nil, err
	}
	if stage > 0 {
		return nil, errf(409, "ההצבעה על הנושא הזה כבר נסגרה")
	}
	_, err = a.DB.ExecContext(r.Context(), `insert into votes (issue_id, resident_id, value, counted) values ($1,$2,$3,$4)
		on conflict (issue_id, resident_id) do update set value=excluded.value, counted=excluded.counted, created_at=now()`, id, res.ID, in.Value, res.Level >= 2)
	return map[string]any{"counted": res.Level >= 2}, err
}

// ---------- letters ----------

func (a *App) apiLetter(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	if res.Level < 1 {
		return nil, errf(403, "צריך לאמת טלפון קודם")
	}
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	ctx := r.Context()
	var q struct {
		Free int `json:"free_letters"`
		Pro  int `json:"pro_letters"`
	}
	_ = a.setting(ctx, "quotas", &q)
	var used int
	var pro bool
	if err := a.DB.QueryRowContext(ctx, `select (select count(*) from letters where resident_id=$1 and created_at > date_trunc('month', now())),
		exists(select 1 from subscriptions where resident_id=$1 and product='pro' and status in ('trial','active') and (ends_at is null or ends_at > now()))`, res.ID).Scan(&used, &pro); err != nil {
		return nil, err
	}
	limit := q.Free
	if pro {
		limit = q.Pro
	}
	if used >= limit {
		return nil, errf(402, "הגעת למכסת המכתבים החודשית. B2ME Pro מאפשר עד %d מכתבים בחודש", q.Pro)
	}
	var in letterInput
	if err := a.DB.QueryRowContext(ctx, `select i.title, coalesce(i.description,''), coalesce(i.hood,''), i.city,
		count(v.*) filter (where v.value='yes' and v.counted), count(v.*) filter (where v.value='no' and v.counted)
		from issues i left join votes v on v.issue_id=i.id where i.id=$1 group by i.id`, id).Scan(&in.IssueTitle, &in.IssueDesc, &in.Hood, &in.City, &in.Yes, &in.No); err != nil {
		return nil, err
	}
	if in.Hood == "" {
		in.Hood = in.City
	}
	if t := in.Yes + in.No; t > 0 {
		in.Pct = in.Yes * 100 / t
	}
	in.Name = res.Name
	body, mode, err := a.writeLetter(ctx, in)
	if err != nil {
		return nil, err
	}
	var lid int64
	if err := a.DB.QueryRowContext(ctx, "insert into letters (issue_id, resident_id, body, mode) values ($1,$2,$3,$4) returning id", id, res.ID, body, mode).Scan(&lid); err != nil {
		return nil, err
	}
	return map[string]any{"id": lid, "body": body, "mode": mode, "used": used + 1, "limit": limit}, nil
}

func (a *App) apiApproveLetter(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	out, err := a.DB.ExecContext(r.Context(), "update letters set status='approved' where id=$1 and resident_id=$2", id, res.ID)
	if err != nil {
		return nil, err
	}
	if n, _ := out.RowsAffected(); n == 0 {
		return nil, sql.ErrNoRows
	}
	return map[string]string{"status": "approved"}, nil
}

// ---------- crowdfunding (pledges; no payment is taken in the pilot) ----------

func (a *App) apiPledge(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	if !a.modules(r.Context()).Crowdfunding {
		return nil, errf(403, "גיוס ההמונים כבוי כרגע")
	}
	if res.Level < 1 {
		return nil, errf(403, "צריך לאמת טלפון קודם")
	}
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var in struct{ Amount float64 }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if in.Amount < 5 || in.Amount > 10000 {
		return nil, errf(400, "סכום בין ₪5 ל-₪10,000")
	}
	var goal sql.NullFloat64
	if err := a.DB.QueryRowContext(r.Context(), "select fund_goal from issues where id=$1", id).Scan(&goal); err != nil {
		return nil, err
	}
	if !goal.Valid {
		return nil, errf(400, "אין גיוס פתוח לנושא הזה")
	}
	_, err = a.DB.ExecContext(r.Context(), "insert into donations (issue_id, resident_id, amount) values ($1,$2,$3)", id, res.ID, in.Amount)
	return map[string]any{"pledged": in.Amount, "fee": in.Amount * 0.05}, err
}

func (a *App) apiCommitments(w http.ResponseWriter, r *http.Request) (any, error) {
	campaign := a.modules(r.Context()).Campaign && !a.electionMode(r.Context())
	return a.queryJSON(r.Context(), `select c.id, c.issue_id, c.org_name, c.org_type, c.body, c.status, c.is_campaign, c.is_sample, i.title as issue_title
		from commitments c left join issues i on i.id=c.issue_id where ($1 or not c.is_campaign) order by c.created_at desc limit 200`, campaign)
}

// ---------- mutual aid ----------

func (a *App) apiAid(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	return a.queryJSON(r.Context(), `select p.id, p.kind, p.skill, p.body, p.author_name, coalesce(rr.city, 'ירושלים') as city, p.created_at, p.resident_id::text = $1 as mine,
		exists(select 1 from aid_replies x where x.post_id=p.id and x.resident_id::text=$1) as replied,
		case when p.resident_id::text = $1 then (select coalesce(json_agg(json_build_object('message', x.message, 'at', x.created_at)), '[]') from aid_replies x where x.post_id=p.id) end as replies
		from aid_posts p left join residents rr on rr.id = p.resident_id
		where not p.hidden and coalesce(rr.city, 'ירושלים') = (select city from residents where id::text = $1) order by p.created_at desc limit 100`, res.ID)
}

func (a *App) apiNewAid(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	if !a.modules(r.Context()).Aid || res.Level < 1 {
		return nil, errf(403, "לוח העזרה פתוח לתושבים עם טלפון מאומת")
	}
	var in struct{ Kind, Skill, Body string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if in.Kind != "offer" && in.Kind != "need" {
		return nil, errf(400, "סוג לא תקין")
	}
	if n := len([]rune(strings.TrimSpace(in.Body))); n < 3 || n > 400 {
		return nil, errf(400, "טקסט בין 3 ל-400 תווים")
	}
	mr := moderate(in.Skill + " " + in.Body)
	if mr.Block {
		return nil, errf(422, "%s", strings.Replace(mr.Msg, "התגובה", "הפרסום", 1))
	}
	first := strings.Fields(res.Name + " ")
	name := ""
	if len(first) > 0 {
		name = first[0]
	}
	_, err = a.DB.ExecContext(r.Context(), "insert into aid_posts (resident_id, author_name, kind, skill, body, hood, flag_reason) values ($1,$2,$3,$4,$5,$6,nullif($7,''))",
		res.ID, name, in.Kind, strings.TrimSpace(in.Skill), strings.TrimSpace(in.Body), res.Hood, mr.Reason)
	return nil, err
}

func (a *App) apiAidReply(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	if res.Level < 1 {
		return nil, errf(403, "צריך לאמת טלפון קודם")
	}
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var in struct{ Message string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	msg := strings.TrimSpace(in.Message)
	if msg == "" {
		msg = "אשמח לעזור. אפשר ליצור איתי קשר דרך B2ME."
	}
	if len([]rune(msg)) > 300 {
		return nil, errf(400, "הודעה ארוכה מדי")
	}
	if mr := moderate(msg); mr.Block {
		return nil, errf(422, "%s", strings.Replace(mr.Msg, "התגובה", "ההודעה", 1))
	}
	ins, err := a.DB.ExecContext(r.Context(), "insert into aid_replies (post_id, resident_id, message) select id, $2, $3 from aid_posts where id=$1 and not hidden and resident_id <> $2", id, res.ID, msg)
	if err != nil {
		return nil, err
	}
	if n, _ := ins.RowsAffected(); n > 0 {
		first := strings.Fields(res.Name + " ")
		who := "מישהו מהשכונה"
		if len(first) > 0 {
			who = first[0]
		}
		a.notify(r.Context(), notice{Kind: "updates", Title: "🤝 " + who + " רוצה לעזור", Body: msg, URL: "/app?open=aid"}, "select resident_id from aid_posts where id = $5", id)
	}
	return nil, err
}

// ---------- verified surveys ----------

func (a *App) apiSurveys(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	if !a.modules(r.Context()).Surveys {
		return json.RawMessage("[]"), nil
	}
	return a.queryJSON(r.Context(), `select s.id, s.client, s.question, s.options, round(s.price_per_response * s.credit_share, 2) as credit,
		exists(select 1 from survey_answers x where x.survey_id=s.id and x.resident_id::text=$1) as answered
		from surveys s where s.active and (s.hood is null or s.hood=$2) and (not $3 or not s.political) order by s.created_at desc`, res.ID, res.Hood, a.electionMode(r.Context()))
}

func (a *App) apiAnswer(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	if res.Level < 2 {
		return nil, errf(403, "סקרים מאומתים פתוחים לתושבים ברמת אימות 'נספר' ומעלה")
	}
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var in struct{ Answer string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	ctx := r.Context()
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var opts []string
	var credit float64
	if err := tx.QueryRowContext(ctx, "select options, round(price_per_response*credit_share,2) from surveys where id=$1 and active", id).Scan(pq.Array(&opts), &credit); err != nil {
		return nil, err
	}
	okOpt := false
	for _, o := range opts {
		okOpt = okOpt || o == in.Answer
	}
	if !okOpt {
		return nil, errf(400, "תשובה לא תקינה")
	}
	out, err := tx.ExecContext(ctx, "insert into survey_answers (survey_id, resident_id, answer, hood) values ($1,$2,$3,$4) on conflict do nothing", id, res.ID, in.Answer, res.Hood)
	if err != nil {
		return nil, err
	}
	if n, _ := out.RowsAffected(); n == 0 {
		return nil, errf(409, "כבר ענית על הסקר הזה")
	}
	if _, err := tx.ExecContext(ctx, "update residents set credits = credits + $2 where id=$1", res.ID, credit); err != nil {
		return nil, err
	}
	return map[string]float64{"credit": credit}, tx.Commit()
}

func (a *App) apiBusinesses(w http.ResponseWriter, r *http.Request) (any, error) {
	if !a.modules(r.Context()).Business {
		return json.RawMessage("[]"), nil
	}
	return a.queryJSON(r.Context(), "select id, name, category, hood, offer from businesses where status='approved' order by created_at desc limit 50")
}

// ---------- Pro ----------

func (a *App) apiProTrial(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	var prices struct {
		Pro float64 `json:"pro"`
	}
	_ = a.setting(r.Context(), "prices", &prices)
	_, err = a.DB.ExecContext(r.Context(), `insert into subscriptions (resident_id, product, price, status, ends_at)
		select $1, 'pro', $2, 'trial', now() + interval '14 days'
		where not exists (select 1 from subscriptions where resident_id=$1 and product='pro')`, res.ID, prices.Pro)
	return nil, err
}

func (a *App) apiProCancel(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	_, err = a.DB.ExecContext(r.Context(), "update subscriptions set status='canceled' where resident_id=$1 and product='pro' and status<>'canceled'", res.ID)
	return nil, err
}

// ---------- privacy rights ----------

func (a *App) apiExport(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	ctx := r.Context()
	out := map[string]json.RawMessage{}
	parts := map[string]string{
		"profile":       "select id, created_at, name, last_name, city, household, phone_last4, hood, street, loc_method, loc_checks, doc_status, level, interests, consent_version, consent_at, marketing_consent, credits from residents where id=$1",
		"votes":         "select v.created_at, i.title, v.value, v.counted from votes v join issues i on i.id=v.issue_id where v.resident_id=$1",
		"letters":       "select created_at, body, status from letters where resident_id=$1",
		"pledges":       "select created_at, issue_id, amount from donations where resident_id=$1",
		"aid_posts":     "select created_at, kind, body from aid_posts where resident_id=$1",
		"surveys":       "select a.created_at, s.question, a.answer from survey_answers a join surveys s on s.id=a.survey_id where a.resident_id=$1",
		"shares":        "select created_at, action, meta from privacy_log where resident_id=$1",
		"civic_votes":   "select v.created_at, c.title, v.value from civic_votes v join civic_items c on c.id=v.item_id where v.resident_id=$1",
		"comments":      "select created_at, target, body from comments where resident_id=$1",
		"notify":        "select notify, email_hint from residents where id=$1",
		"notifications": "select created_at, title, body, read_at from notifications where resident_id=$1 order by created_at desc limit 200",
	}
	for k, q := range parts {
		v, err := a.queryJSON(ctx, q, res.ID)
		if err != nil {
			return nil, err
		}
		out[k] = v
	}
	a.privacy(ctx, res.ID, "resident", "export", nil)
	return out, nil
}

func (a *App) eraseResident(ctx context.Context, id, actor string) error {
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		"delete from votes where resident_id=$1", "delete from letters where resident_id=$1", "delete from donations where resident_id=$1",
		"delete from aid_replies where resident_id=$1", "delete from aid_posts where resident_id=$1", "delete from survey_answers where resident_id=$1",
		"delete from subscriptions where resident_id=$1", "delete from sessions where resident_id=$1", "delete from resident_docs where resident_id=$1",
		"update events set resident_id=null where resident_id=$1", "update verify_requests set resident_id=null where resident_id=$1",
		"delete from civic_votes where resident_id=$1", "delete from comments where resident_id=$1", "delete from comment_reports where resident_id=$1",
		"delete from notifications where resident_id=$1", "delete from push_subs where resident_id=$1", "delete from biti_usage where resident_id=$1",
		`update residents set name=null, last_name=null, email_enc=null, email_hint=null, household=null, phone_enc=null, phone_hash=null, phone_last4=null, street=null, hood=null,
		 interests='{}', loc_checks='{}', level=0, credits=0, doc_status='none', deleted_at=now() where id=$1`,
	} {
		if _, err := tx.ExecContext(ctx, q, id); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "insert into privacy_log (resident_id, actor, action) values ($1,$2,'delete')", id, actor); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *App) apiDeleteMe(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	if err := a.eraseResident(r.Context(), res.ID, "resident"); err != nil {
		return nil, err
	}
	http.SetCookie(w, &http.Cookie{Name: residentCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: a.Cfg.Secure})
	return nil, nil
}

func (a *App) apiLogout(w http.ResponseWriter, r *http.Request) (any, error) {
	if c, err := r.Cookie(residentCookie); err == nil {
		_, _ = a.DB.ExecContext(r.Context(), "delete from sessions where token_hash=$1", a.hash("tok:"+c.Value))
	}
	http.SetCookie(w, &http.Cookie{Name: residentCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: a.Cfg.Secure})
	return nil, nil
}

// ---------- funnel events & organisation leads ----------

var funnelSteps = map[string]bool{"welcome": true, "consent": true, "name": true, "household": true, "phone": true, "otp": true, "location": true, "doc": true, "interests": true, "done": true, "orgs_view": true, "lead_sent": true}

func (a *App) apiEvent(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		Session string         `json:"session"`
		Step    string         `json:"step"`
		Meta    map[string]any `json:"meta"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if !funnelSteps[in.Step] || len(in.Session) < 8 || len(in.Session) > 64 {
		return nil, errf(400, "אירוע לא תקין")
	}
	var rid any
	if res, _ := a.currentResident(r); res != nil {
		rid = res.ID
	}
	meta, _ := json.Marshal(in.Meta)
	if in.Meta == nil {
		meta = []byte("{}")
	}
	_, err := a.DB.ExecContext(r.Context(), "insert into events (session_id, resident_id, step, meta) values ($1,$2,$3,$4)", in.Session, rid, in.Step, meta)
	return nil, err
}

var leadProducts = map[string]bool{"b2g": true, "business": true, "survey": true, "campaign": true, "data": true, "verify_api": true, "verify_wl": true}

func (a *App) apiLead(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		Product, OrgName, ContactName, Email, Phone, Website string
		Details                                              map[string]any
		PriceQuote                                           float64
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if in.Website != "" { // honeypot field, invisible to people
		return nil, nil
	}
	if !leadProducts[in.Product] {
		return nil, errf(400, "מוצר לא מוכר")
	}
	if strings.TrimSpace(in.OrgName) == "" || (!strings.Contains(in.Email, "@") && len(in.Phone) < 9) {
		return nil, errf(400, "צריך שם ארגון ומייל או טלפון")
	}
	if in.Product == "campaign" && a.electionMode(r.Context()) {
		return nil, errf(403, "מסלול Campaign מוקפא בתקופת בחירות")
	}
	det, _ := json.Marshal(in.Details)
	if in.Details == nil {
		det = []byte("{}")
	}
	_, err := a.DB.ExecContext(r.Context(), "insert into leads (product, org_name, contact_name, email, phone, details, price_quote) values ($1,$2,$3,$4,$5,$6,$7)",
		in.Product, trim(in.OrgName, 120), trim(in.ContactName, 80), trim(in.Email, 120), trim(in.Phone, 30), det, in.PriceQuote)
	return nil, err
}

func trim(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
