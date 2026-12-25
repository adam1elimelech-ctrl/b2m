package app

import "testing"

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
