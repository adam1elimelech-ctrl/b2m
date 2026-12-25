package app

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"
)

// Two-step login for admins: a 6-digit code from an authenticator app (Google Authenticator,
// Microsoft Authenticator, Authy…), RFC 6238 TOTP, 30-second steps. The secret is stored encrypted,
// a code works once, and wrong passwords or codes lock the account for 15 minutes after 5 tries.

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

func totpAt(secret []byte, step int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	m := hmac.New(sha1.New, secret)
	m.Write(msg[:])
	h := m.Sum(nil)
	off := h[len(h)-1] & 0x0f
	v := (binary.BigEndian.Uint32(h[off:off+4]) & 0x7fffffff) % 1000000
	return fmt.Sprintf("%06d", v)
}

// totpCheck returns the step the code matched (one step of clock drift either way), or 0.
func totpCheck(secret []byte, code string, now time.Time, lastStep int64) int64 {
	code = strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, code)
	if len(code) != 6 {
		return 0
	}
	cur := now.Unix() / 30
	for _, s := range []int64{cur, cur - 1, cur + 1} {
		if s > lastStep && subtle.ConstantTimeCompare([]byte(totpAt(secret, s)), []byte(code)) == 1 {
			return s
		}
	}
	return 0
}

func (a *App) totpRoutes(m *http.ServeMux) {
	g := func(pattern string, fn handlerFunc) { m.HandleFunc(pattern, a.h(a.adminOnly(fn))) }
	g("GET /admin/api/2fa", a.adm2FA)
	g("POST /admin/api/2fa/start", a.adm2FAStart)
	g("POST /admin/api/2fa/enable", a.adm2FAEnable)
	g("POST /admin/api/2fa/disable", a.adm2FADisable)
}

func (a *App) adm2FA(w http.ResponseWriter, r *http.Request) (any, error) {
	u, err := a.currentAdmin(r)
	if err != nil || u == nil {
		return nil, errf(401, "צריך להתחבר")
	}
	var on bool
	if err := a.DB.QueryRowContext(r.Context(), "select totp_on from admin_users where id=$1", u.ID).Scan(&on); err != nil {
		return nil, err
	}
	return map[string]any{"on": on, "email": u.Email}, nil
}

func (a *App) adm2FAStart(w http.ResponseWriter, r *http.Request) (any, error) {
	u, err := a.currentAdmin(r)
	if err != nil || u == nil {
		return nil, errf(401, "צריך להתחבר")
	}
	secret := make([]byte, 20)
	_, _ = rand.Read(secret)
	enc, err := a.sealPhone(b32.EncodeToString(secret))
	if err != nil {
		return nil, err
	}
	if _, err := a.DB.ExecContext(r.Context(), "update admin_users set totp_pending=$2 where id=$1", u.ID, enc); err != nil {
		return nil, err
	}
	key := b32.EncodeToString(secret)
	uri := "otpauth://totp/" + url.PathEscape("B2ME:"+u.Email) + "?secret=" + key + "&issuer=B2ME&digits=6&period=30"
	png, err := qrcode.Encode(uri, qrcode.Medium, 280)
	if err != nil {
		return nil, err
	}
	// grouped in fours so it is easy to type into the app by hand
	var groups []string
	for i := 0; i < len(key); i += 4 {
		groups = append(groups, key[i:min(i+4, len(key))])
	}
	return map[string]any{"qr": "data:image/png;base64," + base64.StdEncoding.EncodeToString(png), "key": strings.Join(groups, " ")}, nil
}

func (a *App) adminSecret(ctx context.Context, col string, id int64) ([]byte, int64, error) {
	var enc []byte
	var last int64
	if err := a.DB.QueryRowContext(ctx, "select "+col+", totp_last_step from admin_users where id=$1", id).Scan(&enc, &last); err != nil {
		return nil, 0, err
	}
	if len(enc) == 0 {
		return nil, last, nil
	}
	s, err := a.openPhone(enc)
	if err != nil {
		return nil, 0, err
	}
	sec, err := b32.DecodeString(s)
	return sec, last, err
}

func (a *App) adm2FAEnable(w http.ResponseWriter, r *http.Request) (any, error) {
	u, err := a.currentAdmin(r)
	if err != nil || u == nil {
		return nil, errf(401, "צריך להתחבר")
	}
	var in struct{ Code string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	sec, last, err := a.adminSecret(r.Context(), "totp_pending", u.ID)
	if err != nil {
		return nil, err
	}
	if sec == nil {
		return nil, errf(400, "צריך להתחיל מחדש את ההגדרה")
	}
	step := totpCheck(sec, in.Code, time.Now(), last)
	if step == 0 {
		return nil, errf(400, "הקוד לא נכון. בודקים שהשעה בטלפון מכוונת אוטומטית ומנסים את הקוד הבא")
	}
	if _, err := a.DB.ExecContext(r.Context(), `update admin_users set totp_secret=totp_pending, totp_pending=null, totp_on=true, totp_last_step=$2 where id=$1`, u.ID, step); err != nil {
		return nil, err
	}
	// every other session of this admin ends; this one stays
	c, _ := r.Cookie(adminCookie)
	if c != nil {
		_, _ = a.DB.ExecContext(r.Context(), "delete from admin_sessions where admin_id=$1 and token_hash<>$2", u.ID, a.hash("adm:"+c.Value))
	}
	return map[string]any{"on": true}, nil
}

func (a *App) adm2FADisable(w http.ResponseWriter, r *http.Request) (any, error) {
	u, err := a.currentAdmin(r)
	if err != nil || u == nil {
		return nil, errf(401, "צריך להתחבר")
	}
	var in struct{ Password, Code string }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	var ph string
	if err := a.DB.QueryRowContext(r.Context(), "select pass_hash from admin_users where id=$1", u.ID).Scan(&ph); err != nil {
		return nil, err
	}
	sec, last, err := a.adminSecret(r.Context(), "totp_secret", u.ID)
	if err != nil {
		return nil, err
	}
	if !checkPassword(ph, in.Password) || sec == nil || totpCheck(sec, in.Code, time.Now(), last) == 0 {
		time.Sleep(400 * time.Millisecond)
		return nil, errf(400, "הסיסמה או הקוד לא נכונים")
	}
	_, err = a.DB.ExecContext(r.Context(), "update admin_users set totp_on=false, totp_secret=null, totp_pending=null where id=$1", u.ID)
	return map[string]any{"on": false}, err
}

// ---------- login protection ----------

// loginLocked says whether this email or address had 5 failed logins in the last 15 minutes.
func (a *App) loginLocked(ctx context.Context, email, ip string) bool {
	var n int
	_ = a.DB.QueryRowContext(ctx, `select count(*) from admin_login_fails where at > now() - interval '15 minutes' and (email=lower($1) or ip=$2)`, email, ip).Scan(&n)
	return n >= 5
}

func (a *App) loginFailed(ctx context.Context, email, ip string) {
	_, _ = a.DB.ExecContext(context.WithoutCancel(ctx), "insert into admin_login_fails (email, ip) values (lower($1), $2)", email, ip)
	_, _ = a.DB.ExecContext(context.WithoutCancel(ctx), "delete from admin_login_fails where at < now() - interval '1 day'")
}
