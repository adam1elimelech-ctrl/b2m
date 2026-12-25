package app

import (
	"strings"
	"testing"
	"time"
)

func TestModerateBlocks(t *testing.T) {
	for _, s := range []string{
		"איזה בן זונה", "יא זוווונה", "ז ו נ ה", "כוס אמק", "ערבושים כולם", "כושים", "הערבים מסריחים", "החרדים טפילים", "השמאלנים זבל",
		"מוות לערבים", "צריך לרצוח אותם", "אני ארצח אותך", "תתקשרו אליי 054-1234567", "המייל שלי a@b.co", "מת״ז 123456789", "fuck you",
		"ושרמוטה", "להרוג את כולם",
	} {
		if r := moderate(s); !r.Block {
			t.Errorf("should block %q: %+v", s, r)
		}
	}
}

func TestModerateAllowsInnocent(t *testing.T) {
	for _, s := range []string{
		"צריך לשפר את המזונות לילדים", "יש בעיה עם המזון בבית הספר", "החרדים והחילונים צריכים לשבת יחד", "אני ערבי ואני תומך בהצעה",
		"הכביש מסריח מהזבל של הפח", "בית הכנסת והמסגד צריכים חניה", "יהודה ושומרון", "קפיצה וזינוק במחירים", "הגשמים יצאו מהגדות",
		"נגד החוק הזה, הוא לא הוגן לשוכרים", "תיקון חשוב למען הצרכנים", "מחפשים מתנדבים לחלוקת מזון",
	} {
		if r := moderate(s); r.Block || r.Flag {
			t.Errorf("should allow %q: %+v", s, r)
		}
	}
}

func TestModerateFlags(t *testing.T) {
	for _, s := range []string{"איזה מטומטם", "ההצעה הזאת דבילית", "חבורת אידיוטים"} {
		if r := moderate(s); r.Block || !r.Flag {
			t.Errorf("should flag (not block) %q: %+v", s, r)
		}
	}
}

func TestParseRadarJSONTruncated(t *testing.T) {
	full := `שלום [{"kind":"news","title":"נושא אחד ארוך","sources":[{"title":"a","url":"https://a"}]},{"kind":"news","title":"נושא שני ארוך","sources":[{"title":"b","url":"https://b"}]}]`
	if it, err := parseRadarJSON(full); err != nil || len(it) != 2 {
		t.Fatalf("full: %v %d", err, len(it))
	}
	cut := full[:strings.Index(full, `{"kind":"news","title":"נושא שני`)+30]
	it, err := parseRadarJSON(cut)
	if err != nil || len(it) != 1 || it[0].Title != "נושא אחד ארוך" {
		t.Fatalf("cut: %v %+v", err, it)
	}
}

func TestTOTP(t *testing.T) {
	sec := []byte("12345678901234567890")
	if got := totpAt(sec, 59/30); got != "287082" {
		t.Fatalf("rfc6238 vector: %s", got)
	}
	now := time.Unix(1111111109, 0)
	code := totpAt(sec, now.Unix()/30)
	st := totpCheck(sec, code[:3]+" "+code[3:], now, 0)
	if st == 0 || totpCheck(sec, code, now, st) != 0 || totpCheck(sec, "000000", now, 0) != 0 && totpAt(sec, now.Unix()/30) != "000000" {
		t.Fatal("totp check / replay")
	}
}

func TestBackupSeal(t *testing.T) {
	key := make([]byte, 32)
	enc, err := sealBackup(key, []byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := OpenBackup(key, enc)
	if err != nil || string(out) != "hello" {
		t.Fatalf("%v %q", err, out)
	}
	enc[len(enc)-1] ^= 1
	if _, err := OpenBackup(key, enc); err == nil {
		t.Fatal("tampered file opened")
	}
}
