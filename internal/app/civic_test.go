package app

import "testing"

func TestBillColor(t *testing.T) {
	cases := map[int][2]any{118: {"red", 4}, 114: {"orange", 3}, 179: {"orange", 3}, 177: {"gray", 0}, 113: {"green", 2}, 141: {"green", 1}, 104: {"green", 0}, 181: {"green", 0}}
	for st, want := range cases {
		c, s := billColor(st)
		if c != want[0] || s != want[1] {
			t.Errorf("status %d: got %s/%d want %v", st, c, s, want)
		}
	}
}

func TestCleanTitleAndCategory(t *testing.T) {
	got := cleanBillTitle(`הצעת חוק מס ערך מוסף (תיקון - עוסק פטור חדש), התשפ"ז-2026`)
	if got != "חוק מס ערך מוסף (תיקון - עוסק פטור חדש)" {
		t.Errorf("clean: %q", got)
	}
	if c := categorize(got); c != "כלכלה ומיסים" {
		t.Errorf("category: %q", c)
	}
	if c := categorize("חוק שירות ביטחון (תיקון)"); c != "ביטחון" {
		t.Errorf("category2: %q", c)
	}
}

func TestTargetRe(t *testing.T) {
	for _, ok := range []string{"item:1", "issue:42"} {
		if !targetRe.MatchString(ok) {
			t.Errorf("%s should match", ok)
		}
	}
	for _, bad := range []string{"item:", "user:1", "item:1;drop", "issue:-1"} {
		if targetRe.MatchString(bad) {
			t.Errorf("%s should not match", bad)
		}
	}
}

func TestOsmResolve(t *testing.T) {
	r, err := osmResolve("osm:הגפן 12|גילה|ירושלים")
	if err != nil || r.Hood != "גילה" || r.Street != "הגפן 12" || r.City != "ירושלים" || r.Formatted != "הגפן 12, גילה, ירושלים" {
		t.Fatalf("osm resolve: %+v %v", r, err)
	}
	if c, err := osmResolve("osm:||קריית שמונה"); err != nil || c.City != "קריית שמונה" || c.Formatted != "קריית שמונה" {
		t.Fatalf("city only: %+v %v", c, err)
	}
	if _, err := osmResolve("osm:bad"); err == nil {
		t.Fatal("bad id should fail")
	}
}
