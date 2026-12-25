package app

import "testing"

// photos have their own allowance: a page full of them must not use up the visitor's other requests,
// and the strict limit on sign-in codes stays.
func TestAssetsHaveTheirOwnLimit(t *testing.T) {
	l := newLimiter()
	for i := 0; i < 300; i++ {
		if !l.allow("1.1.1.1", "/assets/topics/ai-1-thumb.jpg") {
			t.Fatalf("photo %d refused", i)
		}
	}
	if !l.allow("1.1.1.1", "/api/civic") {
		t.Fatal("photos used up the general allowance")
	}
	n := 0
	for i := 0; i < 20; i++ {
		if l.allow("1.1.1.1", "/api/otp/send") {
			n++
		}
	}
	if n > 6 {
		t.Fatalf("%d code requests allowed", n)
	}
}
