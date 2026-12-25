package app

import (
	"net/http/httptest"
	"testing"
	"time"
)

func TestGuard(t *testing.T) {
	now := time.Unix(1000, 0)
	g := newGuard()
	g.now = func() time.Time { return now }
	hit := func(path, ip, ua string) bool {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("User-Agent", ua)
		return g.refuse(r, ip)
	}
	for i := 0; i < 100; i++ {
		if hit("/api/config", "1", "a") || hit("/assets/x.jpg", "1", "a") || hit("/api/civic?kind=city", "1", "a") {
			t.Fatal("background calls were counted")
		}
	}
	for i := 1; i <= 20; i++ {
		if hit("/api/civic/5", "1", "a") {
			t.Fatalf("blocked at action %d", i)
		}
	}
	if !hit("/api/civic/5", "1", "a") {
		t.Fatal("action 21 passed")
	}
	if !hit("/api/config", "1", "a") || !hit("/app", "1", "a") {
		t.Fatal("a blocked visitor still gets in")
	}
	if hit("/app", "1", "b") || hit("/app", "2", "a") || hit("/admin", "1", "a") || hit("/admin/api/civic", "1", "a") {
		t.Fatal("someone else, or the admin, was blocked")
	}
	now = now.Add(guardBlock + time.Second)
	if hit("/app", "1", "a") {
		t.Fatal("still blocked after the time passed")
	}
	// a fast reader, one action a second, is never blocked
	for i := 0; i < 300; i++ {
		now = now.Add(time.Second)
		if hit("/api/civic/5", "3", "a") {
			t.Fatal("normal browsing blocked")
		}
	}
}

func TestClientIPIgnoresForgedAddress(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("X-Forwarded-For", "9.9.9.9, 8.8.8.8, 5.6.7.8")
	if ip := clientIP(r); ip != "5.6.7.8" {
		t.Fatal(ip)
	}
}
