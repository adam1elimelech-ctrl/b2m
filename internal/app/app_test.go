package app

import (
	"strings"
	"testing"
)

func TestNormalizeILPhone(t *testing.T) {
	for in, want := range map[string]string{"050-123-4567": "+972501234567", "+972 52 765 4321": "+972527654321", "0547777777": "+972547777777"} {
		got, err := normalizeILPhone(in)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"02-6543210", "123", "+1 202 555 0100"} {
		if _, err := normalizeILPhone(bad); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
}

func TestPassword(t *testing.T) {
	h, err := hashPassword("correct-horse-9")
	if err != nil {
		t.Fatal(err)
	}
	if !checkPassword(h, "correct-horse-9") || checkPassword(h, "wrong") {
		t.Fatal("password check failed")
	}
}

func TestPhoneCrypto(t *testing.T) {
	a := &App{Cfg: Config{PhoneKey: make([]byte, 32), HMACKey: make([]byte, 32)}}
	enc, err := a.sealPhone("+972501234567")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(enc), "501234567") {
		t.Fatal("phone stored in clear")
	}
	if p, err := a.openPhone(enc); err != nil || p != "+972501234567" {
		t.Fatalf("got %q %v", p, err)
	}
}

func TestNearestHood(t *testing.T) {
	if h, in := nearestHood(31.7345, 35.1875); h != "גילה" || !in {
		t.Fatalf("Gilo: got %s %v", h, in)
	}
	if _, in := nearestHood(32.0853, 34.7818); in { // Tel Aviv
		t.Fatal("Tel Aviv must be outside the pilot area")
	}
}

func TestTemplateLetter(t *testing.T) {
	l := templateLetter(letterInput{IssueTitle: "ספסלים", IssueDesc: "אין איפה לשבת", Hood: "גילה", Name: "דנה", Yes: 30, No: 10, Pct: 75})
	for _, want := range []string{"ספסלים", "גילה", "40 תושבים", "75%", "דנה, בשם 30"} {
		if !strings.Contains(l, want) {
			t.Errorf("letter missing %q", want)
		}
	}
}
