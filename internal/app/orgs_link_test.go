package app

import (
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/adam1elimelech-ctrl/b2m/web"
)

// with the switch off no page links to /orgs, and the other links stay.
func TestOrgsLinksHidden(t *testing.T) {
	h := New(nil, Config{}, web.FS, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler()
	for _, p := range []string{"/", "/app", "/privacy"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		if b := w.Body.String(); strings.Contains(b, `href="/orgs"`) || !strings.Contains(b, `href="/accessibility"`) {
			t.Fatal(p)
		}
	}
}
