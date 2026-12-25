package app

import (
	"crypto/subtle"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"
)

const adminCookie = "b2me_a"

func (a *App) adminRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /admin/api/state", a.h(a.admState))
	m.HandleFunc("POST /admin/api/setup", a.h(a.admSetup))
	m.HandleFunc("POST /admin/api/login", a.h(a.admLogin))
	m.HandleFunc("POST /admin/api/logout", a.h(a.admLogout))

	g := func(pattern string, fn handlerFunc) { m.HandleFunc(pattern, a.h(a.adminOnly(fn))) }
	g("GET /admin/api/overview", a.admOverview)
	g("GET /admin/api/funnel", a.admFunnel)
	g("GET /admin/api/residents", a.admResidents)
	g("POST /admin/api/residents/{id}/phone", a.admRevealPhone)
	g("POST /admin/api/residents/{id}/doc", a.admDoc)
	g("GET /admin/api/residents/{id}/doc/file", a.admDocFile)
	g("POST /admin/api/residents/{id}/delete", a.admDeleteResident)
	g("POST /admin/api/residents/{id}/plan", a.admPlan)
	g("GET /admin/api/ai/spend", func(w http.ResponseWriter, r *http.Request) (any, error) { return a.aiSpendReport(r.Context()) })
	g("GET /admin/api/issues", a.admIssues)
	g("POST /admin/api/issues", a.admNewIssue)
	g("PATCH /admin/api/issues/{id}", a.admPatchIssue)
	g("DELETE /admin/api/issues/{id}", a.admDeleteIssue)
	g("GET /admin/api/commitments", a.admCommitments)
	g("POST /admin/api/commitments", a.admNewCommitment)
	g("PATCH /admin/api/commitments/{id}", a.admPatchCommitment)
	g("DELETE /admin/api/commitments/{id}", a.admDeleteCommitment)
	g("GET /admin/api/activity", a.admActivity)
	g("POST /admin/api/aid/{id}/hide", a.admHideAid)
	g("GET /admin/api/leads", a.admLeads)
	g("PATCH /admin/api/leads/{id}", a.admPatchLead)
	g("POST /admin/api/leads/{id}/convert", a.admConvertLead)
	g("GET /admin/api/subscriptions", a.admSubs)
	g("PATCH /admin/api/subscriptions/{id}", a.admPatchSub)
	g("GET /admin/api/businesses", a.admBusinesses)
	g("POST /admin/api/businesses", a.admNewBusiness)
	g("PATCH /admin/api/businesses/{id}", a.admPatchBusiness)
	g("GET /admin/api/surveys", a.admSurveys)
	g("POST /admin/api/surveys", a.admNewSurvey)
	g("PATCH /admin/api/surveys/{id}", a.admPatchSurvey)
	g("GET /admin/api/surveys/{id}/report", a.admSurveyReport)
	g("GET /admin/api/verify", a.admVerify)
	g("POST /admin/api/verify/clients", a.admNewClient)
	g("PATCH /admin/api/verify/clients/{id}", a.admPatchClient)
	g("POST /admin/api/verify/sandbox", a.admSandbox)
	g("GET /admin/api/reports/hoods", a.admHoodReport)
	g("GET /admin/api/settings", a.admSettings)
	g("PUT /admin/api/settings/{key}", a.admPutSetting)
	g("GET /admin/api/privacy", a.admPrivacy)
	m.HandleFunc("GET /admin/api/export/{what}", a.adminCSV)
}

// ---------- auth ----------

type adminUser struct {
	ID    int64
	Email string
}

func (a *App) currentAdmin(r *http.Request) (*adminUser, error) {
	c, err := r.Cookie(adminCookie)
	if err != nil || c.Value == "" {
		return nil, nil
	}
	var u adminUser
	err = a.DB.QueryRowContext(r.Context(), `select u.id, u.email from admin_sessions s join admin_users u on u.id=s.admin_id
		where s.token_hash=$1 and s.expires_at > now()`, a.hash("adm:"+c.Value)).Scan(&u.ID, &u.Email)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &u, err
}

func (a *App) adminOnly(fn handlerFunc) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		u, err := a.currentAdmin(r)
		if err != nil {
			return nil, err
		}
		if u == nil {
			return nil, errf(401, "צריך להתחבר")
		}
		return fn(w, r)
	}
}

func (a *App) admState(w http.ResponseWriter, r *http.Request) (any, error) {
	var n int
	if err := a.DB.QueryRowContext(r.Context(), "select count(*) from admin_users").Scan(&n); err != nil {
		return nil, err
	}
	u, err := a.currentAdmin(r)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"needs_setup": n == 0, "logged_in": u != nil, "sms": a.SMS.Name(), "ai_key": a.Cfg.AnthropicKey != "", "ip_check": a.Cfg.IPInfoToken != ""}
	if u != nil {
		out["email"] = u.Email
		var on bool
		_ = a.DB.QueryRowContext(r.Context(), "select totp_on from admin_users where id=$1", u.ID).Scan(&on)
		out["totp_on"] = on
		if n, err := a.smsThisMonth(r.Context()); err == nil {
			out["sms_month"] = n
		}
		out["sms_cap"] = a.smsQuota(r.Context()).MonthlyCap
		if e, ok := lastSMSError.Load().(string); ok {
			out["sms_error"] = e
		}
	}
	return out, nil
}

func (a *App) admSetup(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Token, Email, Password string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if a.Cfg.AdminSetupToken == "" || subtle.ConstantTimeCompare([]byte(strings.TrimSpace(in.Token)), []byte(a.Cfg.AdminSetupToken)) != 1 {
		return nil, errf(403, "קוד ההקמה שגוי")
	}
	if len(in.Password) < 12 {
		return nil, errf(400, "סיסמה של 12 תווים לפחות")
	}
	var n int
	if err := a.DB.QueryRowContext(r.Context(), "select count(*) from admin_users").Scan(&n); err != nil {
		return nil, err
	}
	if n > 0 {
		return nil, errf(409, "כבר קיים מנהל. התחבר עם הסיסמה")
	}
	ph, err := hashPassword(in.Password)
	if err != nil {
		return nil, err
	}
	var id int64
	if err := a.DB.QueryRowContext(r.Context(), "insert into admin_users (email, pass_hash) values (lower($1), $2) returning id", strings.TrimSpace(in.Email), ph).Scan(&id); err != nil {
		return nil, err
	}
	return nil, a.adminSession(w, r, id)
}

func (a *App) adminSession(w http.ResponseWriter, r *http.Request, id int64) error {
	b, _ := a.newToken()
	exp := time.Now().Add(12 * time.Hour)
	if _, err := a.DB.ExecContext(r.Context(), "insert into admin_sessions (token_hash, admin_id, expires_at) values ($1,$2,$3)", a.hash("adm:"+b), id, exp); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: adminCookie, Value: b, Path: "/admin", Expires: exp, HttpOnly: true, Secure: a.Cfg.Secure, SameSite: http.SameSiteStrictMode})
	return nil
}

func (a *App) admLogin(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Email, Password, Code string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	email, ip := strings.TrimSpace(in.Email), clientIP(r)
	if a.loginLocked(r.Context(), email, ip) {
		return nil, errf(429, "יותר מדי ניסיונות כניסה. אפשר לנסות שוב בעוד רבע שעה")
	}
	var id int64
	var ph string
	var on bool
	err := a.DB.QueryRowContext(r.Context(), "select id, pass_hash, totp_on from admin_users where email=lower($1)", email).Scan(&id, &ph, &on)
	if err != nil || !checkPassword(ph, in.Password) {
		a.loginFailed(r.Context(), email, ip)
		time.Sleep(400 * time.Millisecond)
		return nil, errf(401, "מייל או סיסמה שגויים")
	}
	if on {
		if strings.TrimSpace(in.Code) == "" {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "צריך את הקוד מאפליקציית האימות", "need_code": true})
			return nil, errWritten
		}
		sec, last, err := a.adminSecret(r.Context(), "totp_secret", id)
		if err != nil {
			return nil, err
		}
		step := totpCheck(sec, in.Code, time.Now(), last)
		if step == 0 {
			a.loginFailed(r.Context(), email, ip)
			time.Sleep(400 * time.Millisecond)
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "הקוד לא נכון או שכבר השתמשו בו. מחכים לקוד הבא", "need_code": true})
			return nil, errWritten
		}
		if _, err := a.DB.ExecContext(r.Context(), "update admin_users set totp_last_step=$2 where id=$1", id, step); err != nil {
			return nil, err
		}
	}
	return nil, a.adminSession(w, r, id)
}

func (a *App) admLogout(w http.ResponseWriter, r *http.Request) (any, error) {
	if c, err := r.Cookie(adminCookie); err == nil {
		_, _ = a.DB.ExecContext(r.Context(), "delete from admin_sessions where token_hash=$1", a.hash("adm:"+c.Value))
	}
	http.SetCookie(w, &http.Cookie{Name: adminCookie, Value: "", Path: "/admin", MaxAge: -1, HttpOnly: true, Secure: a.Cfg.Secure})
	return nil, nil
}

// ---------- overview & funnel ----------

func (a *App) admOverview(w http.ResponseWriter, r *http.Request) (any, error) {
	return a.rowJSON(r.Context(), `select
	  (select count(*) from residents where deleted_at is null) as residents,
	  (select count(*) from residents where deleted_at is null and level=0) as lvl0,
	  (select count(*) from residents where deleted_at is null and level=1) as lvl1,
	  (select count(*) from residents where deleted_at is null and level=2) as lvl2,
	  (select count(*) from residents where deleted_at is null and level=3) as lvl3,
	  (select count(*) from residents where deleted_at is null and created_at > now() - interval '1 day') as new_today,
	  (select count(*) from residents where doc_status='claimed' and deleted_at is null) as docs_waiting,
	  (select count(*) from civic_items where not published) as civic_drafts,
	  (select count(*) from comments where (reports > 0 or flag_reason is not null) and not hidden) as comments_reported,
	  (select count(*) from votes where counted) as votes_counted,
	  (select count(*) from votes where not counted) as votes_signals,
	  (select count(*) from issues) as issues,
	  (select count(*) from issues where stage=1 and official_response is null) as awaiting_response,
	  (select count(*) from letters) as letters,
	  (select coalesce(sum(amount),0) from donations) as pledged,
	  (select coalesce(sum(fee),0) from donations) as pledge_fees,
	  (select count(*) from leads where status='new') as leads_new,
	  (select coalesce(sum(price_quote),0) from leads where status in ('new','contacted','pilot')) as pipeline,
	  (select coalesce(sum(price),0) from subscriptions where status='active') as mrr,
	  (select count(*) from subscriptions where status='trial') as trials,
	  (select coalesce(sum(charged),0) from verify_requests where status='approved' and completed_at > date_trunc('month', now())) as verify_month,
	  (select coalesce(sum(s.price_per_response),0) from survey_answers x join surveys s on s.id=x.survey_id) as survey_revenue,
	  (select coalesce(sum(credits),0) from residents where deleted_at is null) as credits_owed,
	  (select count(*) from privacy_log where action='delete') as deletions,
	  (select count(*) from aid_posts where not hidden) as aid_posts,
	  (select value from settings where key='ai') as ai,
	  (select value from settings where key='election_mode') as election_mode`)
}

func (a *App) admFunnel(w http.ResponseWriter, r *http.Request) (any, error) {
	return a.queryJSON(r.Context(), `select step, count(distinct session_id) as sessions from events
		where created_at > now() - interval '90 days' group by step`)
}

// ---------- residents ----------

func (a *App) admResidents(w http.ResponseWriter, r *http.Request) (any, error) {
	q := "%" + strings.TrimSpace(r.URL.Query().Get("q")) + "%"
	return a.queryJSON(r.Context(), `select id, created_at, name, last_name, city, household, phone_last4, phone_method, phone_verified_at is not null as phone_ok, hood, street,
		loc_method, loc_checks, doc_status, level, interests, onboarded, consent_version, consent_at, marketing_consent, credits, is_test, deleted_at, pro_interest_at,
		(select json_build_object('status', s.status, 'ends_at', s.ends_at) from subscriptions s where s.resident_id=r.id and s.product='pro' and s.status in ('trial','active') and (s.ends_at is null or s.ends_at > now()) order by s.id desc limit 1) as pro,
		(select count(*) from votes v where v.resident_id=r.id) as votes,
		(select json_build_object('mime', d.mime, 'bytes', d.size_bytes, 'at', d.created_at) from resident_docs d where d.resident_id=r.id) as doc
		from residents r where (coalesce(name,'') ilike $1 or coalesce(last_name,'') ilike $1 or coalesce(hood,'') ilike $1 or coalesce(phone_last4,'') ilike $1)
		order by created_at desc limit 500`, q)
}

// admPlan turns B2ME Pro on for 30 days (or cancels it). Payments are not connected yet, so the team does it by hand.
func (a *App) admPlan(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Plus bool }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	id := r.PathValue("id")
	var err error
	if in.Plus {
		_, err = a.DB.ExecContext(r.Context(), `with up as (
			update subscriptions set status='active', ends_at = greatest(coalesce(ends_at, now()), now()) + interval '30 days'
			where resident_id::text=$1 and product='pro' returning id)
			insert into subscriptions (resident_id, product, price, status, ends_at)
			select $1::uuid, 'pro', $2, 'active', now() + interval '30 days' where not exists (select 1 from up)`, id, a.proPrice(r.Context()))
	} else {
		_, err = a.DB.ExecContext(r.Context(), "update subscriptions set status='canceled' where resident_id::text=$1 and product='pro' and status<>'canceled'", id)
	}
	if err != nil {
		return nil, err
	}
	u, _ := a.currentAdmin(r)
	a.privacy(r.Context(), id, "admin", map[bool]string{true: "pro-on", false: "pro-off"}[in.Plus], map[string]any{"admin": u.Email})
	if in.Plus {
		a.notifyOne(r.Context(), id, notice{Kind: "updates", Title: "✨ ברוך הבא ל-B2ME Pro", Body: "ביטי זמינה לך עכשיו בלי הגבלה של 7 שאלות ביום. תודה שאתה חלק מהכוח.", URL: "/app"})
	}
	return map[string]any{"ok": true}, nil
}

func (a *App) admRevealPhone(w http.ResponseWriter, r *http.Request) (any, error) {
	u, _ := a.currentAdmin(r)
	var enc []byte
	if err := a.DB.QueryRowContext(r.Context(), "select phone_enc from residents where id::text=$1", r.PathValue("id")).Scan(&enc); err != nil {
		return nil, err
	}
	if enc == nil {
		return map[string]string{"phone": ""}, nil
	}
	p, err := a.openPhone(enc)
	if err != nil {
		return nil, err
	}
	a.privacy(r.Context(), r.PathValue("id"), "admin", "admin-view-phone", map[string]any{"admin": u.Email})
	return map[string]string{"phone": "0" + strings.TrimPrefix(p, "+972")}, nil
}

func (a *App) admDoc(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Approve bool }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	st := "rejected"
	if in.Approve {
		st = "approved"
	}
	id := r.PathValue("id")
	if _, err := a.DB.ExecContext(r.Context(), "update residents set doc_status=$2 where id::text=$1", id, st); err != nil {
		return nil, err
	}
	// Data minimisation: once decided, the document itself is no longer needed.
	dr, err := a.DB.ExecContext(r.Context(), "delete from resident_docs where resident_id::text=$1", id)
	if err != nil {
		return nil, err
	}
	n, _ := dr.RowsAffected()
	u, _ := a.currentAdmin(r)
	a.privacy(r.Context(), id, "admin", "doc-"+st, map[string]any{"admin": u.Email, "file_deleted": n > 0})
	lvl, err := a.recomputeLevel(r.Context(), id)
	if err == nil {
		if in.Approve {
			a.notifyOne(r.Context(), id, notice{Kind: "updates", Title: "✅ הכתובת שלך אומתה", Body: "המסמך אושר והקול שלך נספר עכשיו ברמה הגבוהה ביותר. המסמך עצמו נמחק מהשרתים שלנו.", URL: "/app"})
		} else {
			a.notifyOne(r.Context(), id, notice{Kind: "updates", Title: "לא הצלחנו לאמת את המסמך", Body: "אפשר להעלות מסמך אחר שמופיעים בו השם והכתובת שלך (חשבון ארנונה, חשמל או מים). המסמך הקודם נמחק.", URL: "/app"})
		}
	}
	return map[string]any{"doc_status": st, "level": lvl}, err
}

// admDocFile decrypts and shows a resident's address document to a signed-in admin. Every view is logged.
func (a *App) admDocFile(w http.ResponseWriter, r *http.Request) (any, error) {
	id := r.PathValue("id")
	var mime string
	var enc []byte
	if err := a.DB.QueryRowContext(r.Context(), "select mime, data_enc from resident_docs where resident_id::text=$1", id).Scan(&mime, &enc); err != nil {
		return nil, err
	}
	b, err := openBytes(a.Cfg.DocKey, enc)
	if err != nil {
		return nil, err
	}
	u, _ := a.currentAdmin(r)
	a.privacy(r.Context(), id, "admin", "admin-view-doc", map[string]any{"admin": u.Email})
	ext := map[string]string{"image/jpeg": "jpg", "image/png": "png", "image/webp": "webp", "image/heic": "heic", "application/pdf": "pdf"}[mime]
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Content-Disposition", `inline; filename="b2me-doc.`+ext+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; style-src 'unsafe-inline'; object-src 'self'; frame-ancestors 'self'")
	_, _ = w.Write(b)
	return nil, errWritten
}

func (a *App) admDeleteResident(w http.ResponseWriter, r *http.Request) (any, error) {
	return nil, a.eraseResident(r.Context(), r.PathValue("id"), "admin")
}

// ---------- issues & commitments ----------

func (a *App) admIssues(w http.ResponseWriter, r *http.Request) (any, error) {
	return a.queryJSON(r.Context(), `select i.*,
		count(v.*) filter (where v.value='yes' and v.counted) as yes, count(v.*) filter (where v.value='no' and v.counted) as no,
		count(v.*) filter (where not v.counted) as signals,
		(select coalesce(sum(amount),0) from donations d where d.issue_id=i.id) as pledged,
		(select count(*) from letters l where l.issue_id=i.id) as letters
		from issues i left join votes v on v.issue_id=i.id group by i.id order by i.created_at desc`)
}

func (a *App) admNewIssue(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		Title, Description, Category, Scope, Hood, City string
		Political                                       bool
		FundGoal                                        *float64 `json:"fund_goal"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	var id int64
	err := a.DB.QueryRowContext(r.Context(), "insert into issues (title, description, category, scope, hood, political, fund_goal, city) values ($1,$2,$3,coalesce(nullif($4,''),'שכונה'),$5,$6,$7,coalesce(nullif($8,''),'ירושלים')) returning id",
		strings.TrimSpace(in.Title), in.Description, in.Category, in.Scope, in.Hood, in.Political, in.FundGoal, strings.TrimSpace(in.City)).Scan(&id)
	return map[string]int64{"id": id}, err
}

func (a *App) admPatchIssue(w http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var in struct {
		Stage            *int     `json:"stage"`
		OfficialResponse *string  `json:"official_response"`
		FundGoal         *float64 `json:"fund_goal"`
		ClearFund        bool     `json:"clear_fund"`
		Political        *bool    `json:"political"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	ctx := r.Context()
	if in.Stage != nil {
		if *in.Stage < 0 || *in.Stage > 4 {
			return nil, errf(400, "שלב לא תקין")
		}
		res, err := a.DB.ExecContext(ctx, "update issues set stage=$2 where id=$1 and stage<>$2", id, *in.Stage)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n > 0 && *in.Stage > 0 {
			a.onIssueUpdate(ctx, id, "📈 התקדמות בהצעה שתמכת בה", "השלב עכשיו: "+issueStages[*in.Stage])
		}
	}
	if in.OfficialResponse != nil {
		resp := strings.TrimSpace(*in.OfficialResponse)
		var prev sql.NullString
		_ = a.DB.QueryRowContext(ctx, "select official_response from issues where id=$1", id).Scan(&prev)
		if _, err := a.DB.ExecContext(ctx, "update issues set official_response=nullif($2,''), official_at=case when $2='' then null else now() end, stage=greatest(stage, case when $2='' then stage else 2 end) where id=$1", id, resp); err != nil {
			return nil, err
		}
		if resp != "" && resp != prev.String {
			a.onIssueUpdate(ctx, id, "📬 התקבלה תגובה רשמית מהרשות", resp)
		}
	}
	if in.FundGoal != nil || in.ClearFund {
		if _, err := a.DB.ExecContext(ctx, "update issues set fund_goal=$2 where id=$1", id, in.FundGoal); err != nil {
			return nil, err
		}
	}
	if in.Political != nil {
		if _, err := a.DB.ExecContext(ctx, "update issues set political=$2 where id=$1", id, *in.Political); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func (a *App) admDeleteIssue(w http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	_, err = a.DB.ExecContext(r.Context(), "delete from issues where id=$1", id)
	return nil, err
}

func (a *App) admCommitments(w http.ResponseWriter, r *http.Request) (any, error) {
	return a.queryJSON(r.Context(), "select c.*, i.title as issue_title from commitments c left join issues i on i.id=c.issue_id order by c.created_at desc")
}

func (a *App) admNewCommitment(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		IssueID    int64  `json:"issue_id"`
		OrgName    string `json:"org_name"`
		OrgType    string `json:"org_type"`
		Body       string `json:"body"`
		Status     string `json:"status"`
		IsCampaign bool   `json:"is_campaign"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if in.Status == "" {
		in.Status = "wip"
	}
	_, err := a.DB.ExecContext(r.Context(), "insert into commitments (issue_id, org_name, org_type, body, status, is_campaign) values (nullif($1,0),$2,$3,$4,$5,$6)",
		in.IssueID, in.OrgName, in.OrgType, in.Body, in.Status, in.IsCampaign)
	return nil, err
}

func (a *App) admPatchCommitment(w http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var in struct{ Status string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	_, err = a.DB.ExecContext(r.Context(), "update commitments set status=$2 where id=$1", id, in.Status)
	return nil, err
}

func (a *App) admDeleteCommitment(w http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	_, err = a.DB.ExecContext(r.Context(), "delete from commitments where id=$1", id)
	return nil, err
}

// ---------- activity ----------

func (a *App) admActivity(w http.ResponseWriter, r *http.Request) (any, error) {
	ctx := r.Context()
	out := map[string]json.RawMessage{}
	for k, q := range map[string]string{
		"votes":     "select v.created_at, v.value, v.counted, i.title, coalesce(r.name,'(נמחק)') as name, r.hood from votes v join issues i on i.id=v.issue_id join residents r on r.id=v.resident_id order by v.created_at desc limit 200",
		"letters":   "select l.id, l.created_at, l.mode, l.status, l.body, i.title, coalesce(r.name,'') as name from letters l join issues i on i.id=l.issue_id join residents r on r.id=l.resident_id order by l.created_at desc limit 100",
		"donations": "select d.created_at, d.amount, d.fee, d.status, i.title, coalesce(r.name,'') as name from donations d join issues i on i.id=d.issue_id join residents r on r.id=d.resident_id order by d.created_at desc limit 200",
		"aid":       "select p.id, p.created_at, p.kind, p.skill, p.body, p.author_name, p.hood, p.hidden, (select count(*) from aid_replies x where x.post_id=p.id) as replies from aid_posts p order by p.created_at desc limit 200",
	} {
		v, err := a.queryJSON(ctx, q)
		if err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, nil
}

func (a *App) admHideAid(w http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	_, err = a.DB.ExecContext(r.Context(), "update aid_posts set hidden = not hidden where id=$1", id)
	return nil, err
}

// ---------- leads & subscriptions ----------

func (a *App) admLeads(w http.ResponseWriter, r *http.Request) (any, error) {
	return a.queryJSON(r.Context(), "select * from leads order by created_at desc limit 500")
}

func (a *App) admPatchLead(w http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var in struct {
		Status     string   `json:"status"`
		PriceQuote *float64 `json:"price_quote"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if in.Status != "" {
		if _, err := a.DB.ExecContext(r.Context(), "update leads set status=$2 where id=$1", id, in.Status); err != nil {
			return nil, err
		}
	}
	if in.PriceQuote != nil {
		if _, err := a.DB.ExecContext(r.Context(), "update leads set price_quote=$2 where id=$1", id, *in.PriceQuote); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// admConvertLead turns a won lead into an active monthly subscription (B2G, business, campaign, data, white-label).
func (a *App) admConvertLead(w http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var in struct {
		Price  float64 `json:"price"`
		Status string  `json:"status"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if in.Status != "trial" {
		in.Status = "active"
	}
	ctx := r.Context()
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var product, org string
	if err := tx.QueryRowContext(ctx, "update leads set status='won' where id=$1 returning product, coalesce(org_name,'')", id).Scan(&product, &org); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "insert into subscriptions (lead_id, org_name, product, price, status) values ($1,$2,$3,$4,$5)", id, org, product, in.Price, in.Status); err != nil {
		return nil, err
	}
	if product == "business" {
		if _, err := tx.ExecContext(ctx, "insert into businesses (name, status) values ($1, 'approved')", org); err != nil {
			return nil, err
		}
	}
	return nil, tx.Commit()
}

func (a *App) admSubs(w http.ResponseWriter, r *http.Request) (any, error) {
	return a.queryJSON(r.Context(), `select s.*, coalesce(s.org_name, r.name) as who from subscriptions s left join residents r on r.id=s.resident_id order by s.created_at desc limit 500`)
}

func (a *App) admPatchSub(w http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var in struct {
		Status string   `json:"status"`
		Price  *float64 `json:"price"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	_, err = a.DB.ExecContext(r.Context(), "update subscriptions set status=coalesce(nullif($2,''),status), price=coalesce($3,price) where id=$1", id, in.Status, in.Price)
	return nil, err
}

// ---------- businesses ----------

func (a *App) admBusinesses(w http.ResponseWriter, r *http.Request) (any, error) {
	return a.queryJSON(r.Context(), "select * from businesses order by created_at desc")
}

func (a *App) admNewBusiness(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Name, Category, Hood, Offer string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	_, err := a.DB.ExecContext(r.Context(), "insert into businesses (name, category, hood, offer, status) values ($1,$2,$3,$4,'approved')", in.Name, in.Category, in.Hood, in.Offer)
	return nil, err
}

func (a *App) admPatchBusiness(w http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var in struct{ Status, Offer, Hood, Category string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	_, err = a.DB.ExecContext(r.Context(), "update businesses set status=coalesce(nullif($2,''),status), offer=coalesce(nullif($3,''),offer), hood=coalesce(nullif($4,''),hood), category=coalesce(nullif($5,''),category) where id=$1",
		id, in.Status, in.Offer, in.Hood, in.Category)
	return nil, err
}

// ---------- surveys ----------

func (a *App) admSurveys(w http.ResponseWriter, r *http.Request) (any, error) {
	return a.queryJSON(r.Context(), `select s.*, (select count(*) from survey_answers x where x.survey_id=s.id) as responses,
		(select count(*) from survey_answers x where x.survey_id=s.id) * s.price_per_response as revenue
		from surveys s order by s.created_at desc`)
}

func (a *App) admNewSurvey(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		Client, Question, Hood string
		Options                []string
		Price                  float64 `json:"price_per_response"`
		Political              bool
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	var opts []string
	for _, o := range in.Options {
		if o = strings.TrimSpace(o); o != "" {
			opts = append(opts, o)
		}
	}
	if len(opts) < 2 || strings.TrimSpace(in.Question) == "" || strings.TrimSpace(in.Client) == "" {
		return nil, errf(400, "צריך לקוח, שאלה ולפחות 2 תשובות")
	}
	if in.Price <= 0 {
		in.Price = 25
	}
	_, err := a.DB.ExecContext(r.Context(), "insert into surveys (client, question, options, hood, price_per_response, political) values ($1,$2,$3,nullif($4,''),$5,$6)",
		in.Client, in.Question, pq.Array(opts), in.Hood, in.Price, in.Political)
	return nil, err
}

func (a *App) admPatchSurvey(w http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var in struct{ Active bool }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	_, err = a.DB.ExecContext(r.Context(), "update surveys set active=$2 where id=$1", id, in.Active)
	return nil, err
}

// admSurveyReport is what a paying client receives: results only when at least k residents answered.
func (a *App) admSurveyReport(w http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	k := a.kThreshold(r.Context())
	var total int
	if err := a.DB.QueryRowContext(r.Context(), "select count(*) from survey_answers where survey_id=$1", id).Scan(&total); err != nil {
		return nil, err
	}
	if total < k {
		return map[string]any{"total": total, "k": k, "hidden": true}, nil
	}
	rows, err := a.queryJSON(r.Context(), "select answer, count(*) as n from survey_answers where survey_id=$1 group by answer order by n desc", id)
	return map[string]any{"total": total, "k": k, "hidden": false, "rows": rows}, err
}

// ---------- Verify ----------

func (a *App) admVerify(w http.ResponseWriter, r *http.Request) (any, error) {
	ctx := r.Context()
	clients, err := a.queryJSON(ctx, `select c.id, c.created_at, c.name, c.plan, c.key_prefix, c.price_per_check, c.monthly_fee, c.setup_fee, c.brand_color, c.active,
		(select count(*) from verify_requests q where q.client_id=c.id and q.status='approved') as checks,
		(select coalesce(sum(charged),0) from verify_requests q where q.client_id=c.id) as charged
		from verify_clients c order by c.created_at desc`)
	if err != nil {
		return nil, err
	}
	reqs, err := a.queryJSON(ctx, `select q.id, q.created_at, q.status, q.verified, q.area, q.level, q.charged, c.name as client
		from verify_requests q join verify_clients c on c.id=q.client_id order by q.created_at desc limit 200`)
	return map[string]json.RawMessage{"clients": clients, "requests": reqs}, err
}

func (a *App) admNewClient(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		Name       string  `json:"name"`
		Plan       string  `json:"plan"`
		Price      float64 `json:"price_per_check"`
		Monthly    float64 `json:"monthly_fee"`
		Setup      float64 `json:"setup_fee"`
		BrandColor string  `json:"brand_color"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if in.Plan != "api" && in.Plan != "white-label" {
		return nil, errf(400, "תוכנית לא תקינה")
	}
	tok, _ := a.newToken()
	key := "b2me_test_" + tok[:32]
	if in.Price <= 0 {
		in.Price = 1.5
	}
	_, err := a.DB.ExecContext(r.Context(), "insert into verify_clients (name, plan, key_hash, key_prefix, price_per_check, monthly_fee, setup_fee, brand_color) values ($1,$2,$3,$4,$5,$6,$7,nullif($8,''))",
		in.Name, in.Plan, a.hash("key:"+key), key[:14]+"…", in.Price, in.Monthly, in.Setup, in.BrandColor)
	// The full key is shown once; only its hash is stored.
	return map[string]string{"api_key": key}, err
}

func (a *App) admPatchClient(w http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var in struct{ Active bool }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	_, err = a.DB.ExecContext(r.Context(), "update verify_clients set active=$2 where id=$1", id, in.Active)
	return nil, err
}

// admSandbox plays the part of an outside client: it opens a request and returns the link a resident would get.
func (a *App) admSandbox(w http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		ClientID int64 `json:"client_id"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	var id string
	if err := a.DB.QueryRowContext(r.Context(), "insert into verify_requests (client_id) select id from verify_clients where id=$1 and active returning id", in.ClientID).Scan(&id); err != nil {
		return nil, err
	}
	return map[string]string{"id": id, "url": "/v/" + id}, nil
}

// ---------- trend reports (k-anonymity) ----------

func (a *App) admHoodReport(w http.ResponseWriter, r *http.Request) (any, error) {
	k := a.kThreshold(r.Context())
	rows, err := a.queryJSON(r.Context(), `with base as (
		  select r.city || ' · ' || r.hood as hood, i.category, count(*) as voters, round(100.0 * count(*) filter (where v.value='yes') / count(*)) as yes_pct
		    from votes v join residents r on r.id=v.resident_id join issues i on i.id=v.issue_id
		   where v.counted and r.hood is not null group by r.city, r.hood, i.category)
		select hood, category, case when voters >= $1 then voters end as voters, case when voters >= $1 then yes_pct end as yes_pct, voters < $1 as hidden
		  from base order by hood, category`, k)
	return map[string]any{"k": k, "rows": rows}, err
}

// ---------- settings ----------

func (a *App) admSettings(w http.ResponseWriter, r *http.Request) (any, error) {
	return a.queryJSON(r.Context(), "select key, value, updated_at from settings order by key")
}

func (a *App) admPutSetting(w http.ResponseWriter, r *http.Request) (any, error) {
	key := r.PathValue("key")
	var raw json.RawMessage
	if err := readJSON(r, &raw); err != nil {
		return nil, err
	}
	allowed := map[string]bool{"modules": true, "election_mode": true, "k_threshold": true, "ai": true, "quotas": true, "consent_version": true, "prices": true, "biti": true, "radar": true, "news": true, "ai_budget": true}
	if !allowed[key] {
		return nil, errf(400, "הגדרה לא מוכרת")
	}
	if key == "k_threshold" {
		var k int
		if json.Unmarshal(raw, &k) != nil || k < 1 {
			return nil, errf(400, "סף k חייב להיות מספר חיובי")
		}
	}
	if _, err := a.DB.ExecContext(r.Context(), "update settings set value=$2, updated_at=now() where key=$1", key, []byte(raw)); err != nil {
		return nil, err
	}
	a.dropSettingsCache()
	u, _ := a.currentAdmin(r)
	a.privacy(r.Context(), nil, "admin", "setting-"+key, map[string]any{"admin": u.Email})
	return nil, nil
}

func (a *App) admPrivacy(w http.ResponseWriter, r *http.Request) (any, error) {
	return a.queryJSON(r.Context(), `select p.created_at, p.actor, p.action, p.meta, p.resident_id, r.name from privacy_log p left join residents r on r.id=p.resident_id order by p.created_at desc limit 500`)
}

// ---------- CSV export ----------

func (a *App) adminCSV(w http.ResponseWriter, r *http.Request) {
	u, err := a.currentAdmin(r)
	if err != nil || u == nil {
		fail(w, 401, "צריך להתחבר")
		return
	}
	var q string
	switch r.PathValue("what") {
	case "residents":
		q = `select created_at as "נרשם", coalesce(name,'') as "שם פרטי", coalesce(last_name,'') as "שם משפחה", city as "עיר", coalesce(household,'') as "משק בית", coalesce(phone_last4,'') as "טלפון 4 ספרות", coalesce(hood,'') as "שכונה", coalesce(loc_method,'') as "שיטת מיקום", level as "רמת אימות", doc_status as "מסמך", array_to_string(interests, ' / ') as "תחומים", coalesce(consent_version,'') as "גרסת הסכמה", marketing_consent as "הסכמה לדיוור", deleted_at is not null as "נמחק" from residents order by created_at`
	case "leads":
		q = `select created_at as "תאריך", product as "מוצר", coalesce(org_name,'') as "ארגון", coalesce(contact_name,'') as "איש קשר", coalesce(email,'') as "מייל", coalesce(phone,'') as "טלפון", coalesce(price_quote,0) as "הצעת מחיר", status as "סטטוס", details::text as "פרטים" from leads order by created_at`
	default:
		fail(w, 404, "לא נמצא")
		return
	}
	rows, err := a.DB.QueryContext(r.Context(), q)
	if err != nil {
		fail(w, 500, "שגיאה")
		return
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="b2me-%s-%s.csv"`, r.PathValue("what"), time.Now().Format("2006-01-02")))
	_, _ = w.Write([]byte("\xEF\xBB\xBF")) // BOM so Excel shows Hebrew correctly
	cw := csv.NewWriter(w)
	_ = cw.Write(cols)
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if rows.Scan(ptrs...) != nil {
			break
		}
		rec := make([]string, len(cols))
		for i, v := range vals {
			switch t := v.(type) {
			case nil:
			case []byte:
				rec[i] = string(t)
			case time.Time:
				rec[i] = t.In(israel()).Format("2006-01-02 15:04")
			default:
				rec[i] = fmt.Sprint(t)
			}
			// Stop spreadsheet formula injection from user-typed text.
			if rec[i] != "" && strings.ContainsRune("=+-@", rune(rec[i][0])) {
				rec[i] = "'" + rec[i]
			}
		}
		_ = cw.Write(rec)
	}
	cw.Flush()
	a.privacy(r.Context(), nil, "admin", "export-"+r.PathValue("what"), map[string]any{"admin": u.Email})
}
