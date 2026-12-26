// Package app is the B2ME server: resident API, organisations, Verify API and admin back office.
package app

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// Config is read from environment variables in cmd/server.
type Config struct {
	DatabaseURL     string
	BaseURL         string // e.g. https://b2me-xxxx.me-west1.run.app
	PhoneKey        []byte // 32 bytes, AES-256 for phone numbers
	HMACKey         []byte // 32 bytes, for phone lookup hashes and tokens
	BackupKey       []byte // 32 bytes, AES-256 for database backups
	DocKey          []byte // 32 bytes, AES-256 for uploaded address documents
	AdminSetupToken string // one-time secret to create the first admin
	SMSProvider     string // twilio | simulated
	TwilioSID       string
	TwilioToken     string
	TwilioVerifySID string
	AnthropicKey    string // optional; letters stay on templates without it
	AnthropicModel  string
	GoogleMapsKey   string // optional; address autocomplete falls back to OpenStreetMap without it
	ResendKey       string // optional; email notifications (resend.com)
	EmailFrom       string // e.g. "B2ME <updates@b2me.co.il>", a domain verified at the email provider
	WAToken         string // optional; WhatsApp Cloud API notifications
	WAPhoneID       string
	WATemplate      string // approved template name with two body parameters (title, text)
	IPInfoToken     string // optional; enables VPN / hosting IP check
	Secure          bool   // Secure cookies (true in production)
}

// App holds shared dependencies.
type App struct {
	DB    *sql.DB
	Cfg   Config
	SMS   SMSProvider
	Web   fs.FS
	Log   *slog.Logger
	lim   *limiter
	guard *guard
	setM  sync.Mutex
	setC  map[string]json.RawMessage
	setT  time.Time
}

// New builds the app.
func New(db *sql.DB, cfg Config, web fs.FS, log *slog.Logger) *App {
	a := &App{DB: db, Cfg: cfg, Web: web, Log: log, lim: newLimiter(), guard: newGuard()}
	if cfg.SMSProvider == "twilio" {
		a.SMS = &twilioSMS{sid: cfg.TwilioSID, token: cfg.TwilioToken, service: cfg.TwilioVerifySID}
	} else {
		a.SMS = simulatedSMS{}
	}
	return a
}

// Handler returns the full HTTP handler with middleware.
func (a *App) Handler() http.Handler {
	mux := http.NewServeMux()
	a.residentRoutes(mux)
	a.verifyRoutes(mux)
	a.adminRoutes(mux)
	a.civicRoutes(mux)
	a.bitiRoutes(mux)
	a.voiceRoutes(mux)
	a.totpRoutes(mux)
	a.addressRoutes(mux)
	a.shareRoutes(mux)
	a.notifyRoutes(mux)
	a.topicImageRoutes(mux)
	a.mediaRoutes(mux)
	a.pageRoutes(mux)
	return canonical(a.middleware(mux))
}

// ---------- middleware ----------

func (a *App) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Permissions-Policy", "geolocation=(self), camera=(), microphone=()")
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; font-src https://fonts.gstatic.com; img-src 'self' data: blob: https:; media-src 'self' blob: https:; frame-src https://www.youtube-nocookie.com https://player.vimeo.com https://www.facebook.com https://www.instagram.com https://www.tiktok.com; connect-src 'self'; frame-ancestors 'none'")
		if a.Cfg.Secure {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		// CSRF: every state-changing call from our pages carries this header; other sites cannot add it.
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !strings.HasPrefix(r.URL.Path, "/api/v1/") && !strings.HasPrefix(r.URL.Path, "/internal/cron/") {
			if r.Header.Get("X-B2ME") != "1" {
				fail(w, http.StatusForbidden, "בקשה חסרה כותרת אבטחה")
				return
			}
		}
		if a.guard.refuse(r, clientIP(r)) {
			writeBlocked(w, r)
			return
		}
		if !a.lim.allow(clientIP(r), r.URL.Path) {
			fail(w, http.StatusTooManyRequests, "יותר מדי בקשות, נסה שוב בעוד דקה")
			return
		}
		defer func() {
			if rec := recover(); rec != nil {
				a.Log.Error("panic", "err", rec, "path", r.URL.Path)
				fail(w, http.StatusInternalServerError, "שגיאה פנימית")
			}
		}()
		next.ServeHTTP(w, r)
		if strings.HasPrefix(r.URL.Path, "/api") || strings.HasPrefix(r.URL.Path, "/admin/api") {
			a.Log.Info("req", "m", r.Method, "p", r.URL.Path, "ms", time.Since(start).Milliseconds())
		}
	})
}

// edgeOK says the request came through our Cloudflare Worker (b2me.info): it carries the shared EDGE_KEY.
func edgeOK(r *http.Request) bool {
	k := os.Getenv("EDGE_KEY")
	return k != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("X-B2ME-Edge")), []byte(k)) == 1
}

// clientIP: through the Worker, Cloudflare's CF-Connecting-IP is the visitor. Otherwise the last address
// in X-Forwarded-For: Cloud Run adds it itself, while anything before it is whatever the caller chose to send.
func clientIP(r *http.Request) string {
	if edgeOK(r) {
		if ip := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); ip != "" {
			return ip
		}
	}
	if xff := strings.Join(r.Header.Values("X-Forwarded-For"), ","); xff != "" {
		return strings.TrimSpace(xff[strings.LastIndex(xff, ",")+1:])
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// publicBase is the site address people see: BASE_URL, else the host the Worker was asked for, else this host.
func (a *App) publicBase(r *http.Request) string {
	if a.Cfg.BaseURL != "" {
		return a.Cfg.BaseURL
	}
	if edgeOK(r) {
		if h := r.Header.Get("X-Forwarded-Host"); h != "" && !strings.ContainsAny(h, "/ ") {
			return "https://" + h
		}
	}
	return "https://" + r.Host
}

// canonical sends people who open the raw run.app address of a page to the real domain (CANONICAL_HOST).
// API, cron, health and service-worker paths stay reachable at both, so schedulers and checks keep working.
func canonical(next http.Handler) http.Handler {
	host := os.Getenv("CANONICAL_HOST")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if host != "" && !edgeOK(r) && r.Host != host && (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
			!strings.HasPrefix(p, "/api/") && !strings.HasPrefix(p, "/admin/api/") && !strings.HasPrefix(p, "/internal/") &&
			p != "/health" && p != "/sw.js" {
			http.Redirect(w, r, "https://"+host+r.URL.RequestURI(), http.StatusMovedPermanently)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ---------- rate limiting (per instance, per IP) ----------

type limiter struct {
	mu sync.Mutex
	m  map[string]*bucket
}
type bucket struct {
	tokens float64
	last   time.Time
}

func newLimiter() *limiter { return &limiter{m: map[string]*bucket{}} }

func (l *limiter) allow(ip, path string) bool {
	rate, burst := 2.0, 60.0 // per second, burst
	if strings.HasPrefix(path, "/api/otp") || strings.HasSuffix(path, "/login") || strings.HasSuffix(path, "/setup") {
		rate, burst = 0.05, 6
	} else if path == "/api/leads" {
		rate, burst = 0.02, 5
	} else if strings.HasPrefix(path, "/assets/") {
		rate, burst = 40, 400 // lists show a photo per card, and many phones share one address
	}
	key := ip + "|" + classOf(path)
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.m) > 50000 {
		l.m = map[string]*bucket{}
	}
	b, ok := l.m[key]
	now := time.Now()
	if !ok {
		b = &bucket{tokens: burst, last: now}
		l.m[key] = b
	}
	b.tokens = min(burst, b.tokens+now.Sub(b.last).Seconds()*rate)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func classOf(p string) string {
	switch {
	case strings.HasPrefix(p, "/api/otp"):
		return "otp"
	case strings.HasSuffix(p, "/login"), strings.HasSuffix(p, "/setup"):
		return "login"
	case p == "/api/leads":
		return "leads"
	case strings.HasPrefix(p, "/assets/"):
		return "assets"
	}
	return "gen"
}

// ---------- JSON helpers ----------

type httpErr struct {
	Code int
	Msg  string
}

func (e *httpErr) Error() string { return e.Msg }

// errWritten tells a.h that the handler already wrote its own (non-JSON) response.
var errWritten = errors.New("response written")

func errf(code int, format string, args ...any) error {
	return &httpErr{Code: code, Msg: fmt.Sprintf(format, args...)}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	if raw, ok := v.(json.RawMessage); ok {
		_, _ = w.Write(raw)
		return
	}
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func readJSON(r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 64<<10)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		return errf(http.StatusBadRequest, "גוף הבקשה לא תקין")
	}
	return nil
}

// handlerFunc returns (response, error); errors become JSON errors.
type handlerFunc func(w http.ResponseWriter, r *http.Request) (any, error)

func (a *App) h(fn handlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		r = r.WithContext(ctx)
		v, err := fn(w, r)
		if errors.Is(err, errWritten) {
			return
		}
		if err != nil {
			var he *httpErr
			if errors.As(err, &he) {
				fail(w, he.Code, he.Msg)
				return
			}
			if errors.Is(err, sql.ErrNoRows) {
				fail(w, http.StatusNotFound, "לא נמצא")
				return
			}
			a.Log.Error("handler", "path", r.URL.Path, "err", err)
			fail(w, http.StatusInternalServerError, "שגיאה פנימית")
			return
		}
		if v == nil {
			v = map[string]bool{"ok": true}
		}
		writeJSON(w, http.StatusOK, v)
	}
}

// queryJSON runs a query and returns its rows as a JSON array, built by PostgreSQL.
func (a *App) queryJSON(ctx context.Context, q string, args ...any) (json.RawMessage, error) {
	var raw []byte
	err := a.DB.QueryRowContext(ctx, "select coalesce(json_agg(t), '[]'::json) from ("+q+") t", args...).Scan(&raw)
	return json.RawMessage(raw), err
}

// rowJSON returns one row as a JSON object (sql.ErrNoRows when missing).
func (a *App) rowJSON(ctx context.Context, q string, args ...any) (json.RawMessage, error) {
	var raw []byte
	err := a.DB.QueryRowContext(ctx, "select row_to_json(t) from ("+q+") t", args...).Scan(&raw)
	return json.RawMessage(raw), err
}

// ---------- settings ----------

func (a *App) settings(ctx context.Context) (map[string]json.RawMessage, error) {
	a.setM.Lock()
	defer a.setM.Unlock()
	if a.setC != nil && time.Since(a.setT) < 10*time.Second {
		return a.setC, nil
	}
	rows, err := a.DB.QueryContext(ctx, "select key, value from settings")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]json.RawMessage{}
	for rows.Next() {
		var k string
		var v []byte
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		m[k] = v
	}
	a.setC, a.setT = m, time.Now()
	return m, rows.Err()
}

func (a *App) dropSettingsCache() {
	a.setM.Lock()
	a.setC = nil
	a.setM.Unlock()
}

// setting decodes one settings key into v.
func (a *App) setting(ctx context.Context, key string, v any) error {
	m, err := a.settings(ctx)
	if err != nil {
		return err
	}
	raw, ok := m[key]
	if !ok {
		return fmt.Errorf("missing setting %s", key)
	}
	return json.Unmarshal(raw, v)
}

type modules struct {
	Crowdfunding bool `json:"crowdfunding"`
	Aid          bool `json:"aid"`
	Surveys      bool `json:"surveys"`
	Campaign     bool `json:"campaign"`
	DataReports  bool `json:"data_reports"`
	Business     bool `json:"business"`
	Verify       bool `json:"verify"`
	Orgs         bool `json:"orgs"` // links to the page for organisations; off unless the admin turns them on
}

func (a *App) modules(ctx context.Context) modules {
	var m modules
	_ = a.setting(ctx, "modules", &m)
	return m
}

func (a *App) electionMode(ctx context.Context) bool {
	var b bool
	_ = a.setting(ctx, "election_mode", &b)
	return b
}

func (a *App) kThreshold(ctx context.Context) int {
	k := 50
	_ = a.setting(ctx, "k_threshold", &k)
	return max(k, 1)
}

// privacy writes an audit row.
func (a *App) privacy(ctx context.Context, residentID any, actor, action string, meta map[string]any) {
	b, _ := json.Marshal(meta)
	if meta == nil {
		b = []byte("{}")
	}
	if _, err := a.DB.ExecContext(ctx, "insert into privacy_log (resident_id, actor, action, meta) values ($1,$2,$3,$4)", residentID, actor, action, b); err != nil {
		a.Log.Error("privacy log", "err", err)
	}
}
