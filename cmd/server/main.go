// Command server runs B2ME.
package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // Asia/Jerusalem inside a minimal container

	_ "github.com/lib/pq"

	"github.com/adam1elimelech-ctrl/b2m/internal/app"
	"github.com/adam1elimelech-ctrl/b2m/migrations"
	"github.com/adam1elimelech-ctrl/b2m/web"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

// key32 returns a 32-byte key: a 64-character hex value of the variable itself, or one derived from
// MASTER_KEY (a long passphrase kept in Secret Manager). Without either, production refuses to start.
func key32(name, purpose string, prod bool) ([]byte, error) {
	v := strings.TrimSpace(os.Getenv(name))
	if b, err := hex.DecodeString(v); err == nil && len(b) == 32 {
		return b, nil
	}
	if v == "" {
		if m := strings.TrimSpace(os.Getenv("MASTER_KEY")); m != "" {
			if len(m) < 24 {
				return nil, errors.New("MASTER_KEY must be at least 24 characters")
			}
			v = purpose + ":" + m
		} else if prod {
			return nil, errors.New(name + " or MASTER_KEY is required")
		} else {
			v = "dev-only-" + name
		}
	}
	s := sha256.Sum256([]byte(v))
	return s[:], nil
}

func run(log *slog.Logger) error {
	prod := os.Getenv("INSECURE_COOKIES") != "1"
	backupKey, err := key32("BACKUP_KEY", "backup", prod)
	if err != nil {
		return err
	}
	phoneKey, err := key32("PHONE_KEY", "phone", prod)
	if err != nil {
		return err
	}
	hmacKey, err := key32("HMAC_KEY", "hmac", prod)
	if err != nil {
		return err
	}
	docKey, err := key32("DOC_KEY", "doc", prod)
	if err != nil {
		return err
	}
	cfg := app.Config{
		DatabaseURL:     os.Getenv("DATABASE_URL"),
		BaseURL:         strings.TrimRight(os.Getenv("BASE_URL"), "/"),
		PhoneKey:        phoneKey,
		HMACKey:         hmacKey,
		BackupKey:       backupKey,
		DocKey:          docKey,
		AdminSetupToken: strings.TrimSpace(os.Getenv("ADMIN_SETUP_TOKEN")),
		SMSProvider:     os.Getenv("SMS_PROVIDER"),
		TwilioSID:       os.Getenv("TWILIO_ACCOUNT_SID"),
		TwilioToken:     os.Getenv("TWILIO_AUTH_TOKEN"),
		TwilioVerifySID: os.Getenv("TWILIO_VERIFY_SID"),
		AnthropicKey:    os.Getenv("ANTHROPIC_API_KEY"),
		AnthropicModel:  os.Getenv("ANTHROPIC_MODEL"),
		GoogleMapsKey:   strings.TrimSpace(os.Getenv("GOOGLE_MAPS_API_KEY")),
		ResendKey:       strings.TrimSpace(os.Getenv("RESEND_API_KEY")),
		EmailFrom:       strings.TrimSpace(os.Getenv("EMAIL_FROM")),
		WAToken:         strings.TrimSpace(os.Getenv("WHATSAPP_TOKEN")),
		WAPhoneID:       strings.TrimSpace(os.Getenv("WHATSAPP_PHONE_ID")),
		WATemplate:      strings.TrimSpace(os.Getenv("WHATSAPP_TEMPLATE")),
		IPInfoToken:     os.Getenv("IPINFO_TOKEN"),
		Secure:          prod,
	}
	if cfg.DatabaseURL == "" {
		return errors.New("DATABASE_URL is required")
	}
	// The password can live in its own secret (DB_PASSWORD); it is encoded into the URL here.
	if pw := strings.TrimSpace(os.Getenv("DB_PASSWORD")); pw != "" {
		u, err := url.Parse(cfg.DatabaseURL)
		if err != nil {
			return errors.New("DATABASE_URL is not a valid URL")
		}
		u.User = url.UserPassword(u.User.Username(), pw)
		cfg.DatabaseURL = u.String()
	}
	if cfg.SMSProvider == "twilio" && (cfg.TwilioSID == "" || cfg.TwilioToken == "" || cfg.TwilioVerifySID == "") {
		return errors.New("SMS_PROVIDER=twilio needs TWILIO_ACCOUNT_SID, TWILIO_AUTH_TOKEN and TWILIO_VERIFY_SID")
	}
	db, err := sql.Open("postgres", cfg.DatabaseURL)
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(30 * time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		return err
	}
	if err := app.Migrate(ctx, db, migrations.FS); err != nil {
		return err
	}
	a := app.New(db, cfg, web.FS, log)
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	srv := &http.Server{Addr: ":" + port, Handler: a.Handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second}
	go func() {
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
		<-stop
		sctx, c := context.WithTimeout(context.Background(), 10*time.Second)
		defer c()
		_ = srv.Shutdown(sctx)
	}()
	log.Info("B2ME listening", "port", port, "sms", a.SMS.Name())
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
