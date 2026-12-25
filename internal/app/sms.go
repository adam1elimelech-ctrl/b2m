package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

// SMSProvider sends and checks one-time codes.
type SMSProvider interface {
	Name() string
	Start(ctx context.Context, phone string) error
	Check(ctx context.Context, phone, code string) (bool, error)
}

// simulatedSMS is for local development and demos: the code is always 1234 and the UI says so.
type simulatedSMS struct{}

func (simulatedSMS) Name() string                        { return "simulated" }
func (simulatedSMS) Start(context.Context, string) error { return nil }
func (simulatedSMS) Check(_ context.Context, _, code string) (bool, error) {
	return code == "1234", nil
}

// twilioSMS uses Twilio Verify, which generates, sends and checks the code and blocks SMS fraud.
type twilioSMS struct{ sid, token, service string }

func (t *twilioSMS) Name() string { return "twilio" }

func (t *twilioSMS) post(ctx context.Context, path string, form url.Values) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://verify.twilio.com/v2/Services/"+t.service+path, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(t.sid, t.token)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	cl := &http.Client{Timeout: 10 * time.Second}
	res, err := cl.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	if res.StatusCode >= 300 {
		return out, fmt.Errorf("twilio %d: %v", res.StatusCode, out["message"])
	}
	return out, nil
}

func (t *twilioSMS) Start(ctx context.Context, phone string) error {
	_, err := t.post(ctx, "/Verifications", url.Values{"To": {phone}, "Channel": {"sms"}, "Locale": {"he"}})
	return err
}

func (t *twilioSMS) Check(ctx context.Context, phone, code string) (bool, error) {
	out, err := t.post(ctx, "/VerificationCheck", url.Values{"To": {phone}, "Code": {code}})
	if err != nil {
		// Twilio answers 404 when the code expired or was used up: treat as a wrong code.
		if strings.Contains(err.Error(), "twilio 404") {
			return false, nil
		}
		return false, err
	}
	return out["status"] == "approved", nil
}

// otpAllowed enforces per-phone and per-IP limits on code requests (SMS costs money).
// lastSMSError keeps the provider's last refusal, shown in the admin so a failure can be diagnosed.
var lastSMSError atomic.Value

type smsSettings struct {
	MonthlyCap int `json:"monthly_cap"`
	WarnAt     int `json:"warn_at"`
}

func (a *App) smsQuota(ctx context.Context) smsSettings {
	s := smsSettings{MonthlyCap: 50, WarnAt: 45}
	_ = a.setting(ctx, "sms", &s)
	if s.MonthlyCap <= 0 {
		s.MonthlyCap = 50
	}
	if s.WarnAt <= 0 || s.WarnAt > s.MonthlyCap {
		s.WarnAt = s.MonthlyCap * 9 / 10
	}
	return s
}

// smsThisMonth counts the real (paid) SMS codes sent since the first of the month, Israel time.
func (a *App) smsThisMonth(ctx context.Context) (int, error) {
	now := time.Now().In(israel())
	first := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, israel())
	var n int
	err := a.DB.QueryRowContext(ctx, "select count(*) from otp_requests where provider <> 'simulated' and created_at >= $1", first).Scan(&n)
	return n, err
}

// otpAllowed guards the SMS bill: one code a minute per number, 3 an hour and 5 a day per number,
// 5 an hour and 15 a day per network, and the monthly quota of real SMS.
func (a *App) otpAllowed(ctx context.Context, phoneHash []byte, ip string) error {
	var lastSec, phoneHour, phoneDay, ipHour, ipDay int
	if err := a.DB.QueryRowContext(ctx, `select
		coalesce(extract(epoch from now() - max(created_at) filter (where phone_hash = $1))::int, 99999),
		count(*) filter (where phone_hash = $1 and created_at > now() - interval '1 hour'),
		count(*) filter (where phone_hash = $1),
		count(*) filter (where ip = $2 and created_at > now() - interval '1 hour'),
		count(*) filter (where ip = $2)
		from otp_requests where created_at > now() - interval '1 day'`, phoneHash, ip).Scan(&lastSec, &phoneHour, &phoneDay, &ipHour, &ipDay); err != nil {
		return err
	}
	switch {
	case lastSec < 60:
		return errf(429, "כבר שלחנו קוד למספר הזה. אפשר לבקש קוד חדש בעוד %d שניות", 60-lastSec)
	case phoneHour >= 3:
		return errf(429, "נשלחו כבר 3 קודים למספר הזה בשעה האחרונה. נסה שוב מאוחר יותר")
	case phoneDay >= 5:
		return errf(429, "נשלחו כבר 5 קודים למספר הזה היום. נסה שוב מחר")
	case ipHour >= 5 || ipDay >= 15:
		return errf(429, "יותר מדי בקשות קוד מהרשת הזו. נסה שוב מאוחר יותר")
	}
	if a.SMS.Name() != "simulated" {
		q := a.smsQuota(ctx)
		n, err := a.smsThisMonth(ctx)
		if err != nil {
			return err
		}
		if n >= q.MonthlyCap {
			a.Log.Warn("sms quota reached", "event", "SMS_QUOTA_REACHED", "sent", n, "cap", q.MonthlyCap)
			return errf(503, "שליחת קודי SMS מושהית זמנית. נסה שוב מאוחר יותר")
		}
	}
	return nil
}

// smsSent records a sent code and warns (in the server log, which emails the admin) at the warning mark and at the cap.
func (a *App) smsSent(ctx context.Context, phoneHash []byte, ip string) {
	_, _ = a.DB.ExecContext(ctx, "insert into otp_requests (phone_hash, ip, provider) values ($1,$2,$3)", phoneHash, ip, a.SMS.Name())
	if a.SMS.Name() == "simulated" {
		return
	}
	q := a.smsQuota(ctx)
	n, err := a.smsThisMonth(ctx)
	if err != nil {
		return
	}
	switch {
	case n == q.WarnAt:
		a.Log.Warn("sms quota warning", "event", "SMS_QUOTA_WARNING", "sent", n, "cap", q.MonthlyCap)
	case n == q.MonthlyCap:
		a.Log.Warn("sms quota reached", "event", "SMS_QUOTA_REACHED", "sent", n, "cap", q.MonthlyCap)
	}
}
