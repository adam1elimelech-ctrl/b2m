package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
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
func (a *App) otpAllowed(ctx context.Context, phoneHash []byte, ip string) error {
	var byPhone, byIP int
	if err := a.DB.QueryRowContext(ctx, `select
		count(*) filter (where phone_hash = $1 and created_at > now() - interval '1 hour'),
		count(*) filter (where ip = $2 and created_at > now() - interval '1 hour')
		from otp_requests where created_at > now() - interval '1 hour'`, phoneHash, ip).Scan(&byPhone, &byIP); err != nil {
		return err
	}
	if byPhone >= 3 {
		return errf(429, "נשלחו כבר 3 קודים למספר הזה בשעה האחרונה. נסה שוב מאוחר יותר")
	}
	if byIP >= 10 {
		return errf(429, "יותר מדי בקשות קוד מהרשת הזו. נסה שוב מאוחר יותר")
	}
	return nil
}
