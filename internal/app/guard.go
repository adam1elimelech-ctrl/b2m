package app

import (
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// guard blocks a visitor who fires actions faster than a person can: more than guardMax actions within
// guardWindow closes the site to them for guardBlock. Per instance, per address and browser, so one
// flooder does not close the site to everyone who shares the same Wi-Fi or mobile network.
const (
	guardMax    = 20
	guardWindow = 10 * time.Second
	guardBlock  = 10 * time.Minute
)

type guard struct {
	mu  sync.Mutex
	m   map[string]*guardState
	now func() time.Time
}

type guardState struct {
	hits  []time.Time
	until time.Time
}

func newGuard() *guard { return &guard{m: map[string]*guardState{}, now: time.Now} }

// outsideGuard: files, link previews, the health check, and routes that have their own key or password.
func outsideGuard(p string) bool {
	if p == "/health" || p == "/sw.js" || p == "/admin" {
		return true
	}
	for _, pre := range []string{"/assets/", "/t/", "/admin/", "/internal/", "/api/v1/"} {
		if strings.HasPrefix(p, pre) {
			return true
		}
	}
	return false
}

// pageCall: calls our own pages make by themselves. One opened page makes about ten of them,
// so the page counts as one action and these are left to the general limiter.
func pageCall(r *http.Request) bool {
	p := r.URL.Path
	if p == "/api/events" || strings.HasPrefix(p, "/api/address/") {
		return true
	}
	if r.Method != http.MethodGet {
		return false
	}
	switch p {
	case "/api/config", "/api/me", "/api/issues", "/api/hoods", "/api/commitments", "/api/businesses", "/api/aid",
		"/api/surveys", "/api/weekly", "/api/civic/summary", "/api/civic/gaps", "/api/comments", "/api/notifications",
		"/api/notify/prefs", "/api/biti/voice":
		return true
	case "/api/civic":
		q := r.URL.Query()
		return q.Get("kind") == "city" || (q.Get("color") == "orange" && q.Get("limit") == "3")
	}
	return strings.HasPrefix(p, "/api/biti/voice/")
}

// refuse counts the request and reports whether the visitor is blocked.
func (g *guard) refuse(r *http.Request, ip string) bool {
	if outsideGuard(r.URL.Path) {
		return false
	}
	key, now := ip+"|"+r.UserAgent(), g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.m[key]
	if st != nil && now.Before(st.until) {
		return true
	}
	if pageCall(r) {
		return false
	}
	if st == nil {
		if len(g.m) > 20000 {
			for k, v := range g.m {
				if now.After(v.until) && (len(v.hits) == 0 || now.Sub(v.hits[len(v.hits)-1]) > guardWindow) {
					delete(g.m, k)
				}
			}
			if len(g.m) > 20000 {
				g.m = map[string]*guardState{}
			}
		}
		st = &guardState{}
		g.m[key] = st
	}
	keep := st.hits[:0]
	for _, t := range st.hits {
		if now.Sub(t) < guardWindow {
			keep = append(keep, t)
		}
	}
	st.hits = append(keep, now)
	if len(st.hits) > guardMax {
		st.until, st.hits = now.Add(guardBlock), nil
		return true
	}
	return false
}

const blockedMsg = "זיהינו יותר מדי פעולות ברצף, ולכן הגישה נחסמה ל-10 דקות"

func writeBlocked(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Retry-After", strconv.Itoa(int(guardBlock.Seconds())))
	if strings.HasPrefix(r.URL.Path, "/api/") {
		fail(w, http.StatusTooManyRequests, blockedMsg)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = w.Write([]byte(`<!DOCTYPE html><html lang="he" dir="rtl"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>הגישה נחסמה זמנית · B2ME</title><body style="margin:0;min-height:100vh;display:grid;place-content:center;text-align:center;padding:24px;background:#0e4f4a;color:#fff;font-family:system-ui,sans-serif"><h1>הגישה נחסמה זמנית</h1><p>` + blockedMsg + `.</p><p dir="ltr">Too many actions in a row. Please try again in 10 minutes.</p></body></html>`))
}
