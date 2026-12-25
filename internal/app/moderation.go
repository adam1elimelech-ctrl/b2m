package app

import (
	"regexp"
	"strings"
	"unicode"
)

// A precise filter for comments, proposals and help posts. It blocks only what is clearly abusive –
// sexual profanity, ethnic and religious slurs, hate aimed at a whole group, threats and calls for violence –
// and personal details such as phone numbers. Rude-but-common words are let through and flagged for an admin.
// Matching is on whole words after normalisation, so innocent words that merely contain a bad one are safe.

type modResult struct {
	Block  bool
	Flag   bool
	Reason string // shown to admins
	Msg    string // shown to the writer
}

var finalLetters = strings.NewReplacer("ך", "כ", "ם", "מ", "ן", "נ", "ף", "פ", "ץ", "צ")

// letters that are often used to hide a word: 0→ו, 1→ו, 3→ע/ה ... only Hebrew-relevant look-alikes
var leetRe = regexp.MustCompile(`[^\p{Hebrew}\p{Latin}\d\s]`)

func normMod(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.Is(unicode.Mn, r) { // niqqud and cantillation
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	s = finalLetters.Replace(b.String())
	s = strings.ReplaceAll(s, "׳", "'")
	s = strings.ReplaceAll(s, "'", "")
	s = strings.ReplaceAll(s, "\"", "")
	s = strings.ReplaceAll(s, "״", "")
	s = leetRe.ReplaceAllString(s, " ")
	// collapse letters repeated three or more times: זוווונה → זונה
	rs := []rune(s)
	var c strings.Builder
	for i := 0; i < len(rs); {
		j := i
		for j < len(rs) && rs[j] == rs[i] {
			j++
		}
		if j-i >= 3 && unicode.IsLetter(rs[i]) {
			c.WriteRune(rs[i])
		} else {
			c.WriteString(string(rs[i:j]))
		}
		i = j
	}
	s = c.String()
	return strings.Join(strings.Fields(s), " ")
}

func normWords(list ...string) map[string]bool {
	m := map[string]bool{}
	for _, w := range list {
		m[normMod(w)] = true
	}
	return m
}

var (
	modSevere = normWords(
		// sexual profanity
		"זונה", "זונות", "שרמוטה", "שרמוטות", "שרמוטים", "מזדיין", "מזדיינת", "מזדיינים", "תזדיין", "תזדייני", "תזדיינו", "לזיין", "זיין", "מזיין",
		"קוקסינל", "קוקסינלים",
		// ethnic, religious and origin slurs
		"ערבוש", "ערבושים", "ערבושית", "כושי", "כושים", "כושית", "כושון", "פרענק", "פרענקים", "פרענקית", "אשכנאצי", "אשכנאצים", "צחצח", "צחצחים",
		"שיקסע", "שיקצה", "גוי מסריח", "יהוד", "קיקה", "קייק", "ניגר",
		// English
		"fuck", "fucking", "motherfucker", "bitch", "whore", "slut", "cunt", "nigger", "nigga", "faggot", "kike",
	)
	modSeverePhrases = []string{
		"בנ זונה", "יא בנ זונה", "כוס אמא", "כוס אמק", "כוסאמק", "כוסעמק", "כוס עמק", "כוס אמכ", "כוס אמאשכ", "כוסאמכ", "כוסעמכ", "כוס עמכ", "כוס אחותכ", "כוסאמא",
		"זבל אנושי", "בני זונות",
	}
	modFlag = normWords("מטומטמ", "מטומטמת", "מטומטמים", "אידיוט", "אידיוטים", "אידיוטית", "דביל", "דבילים", "דבילית", "מפגר", "מפגרת", "מפגרים",
		"טמבל", "טמבלים", "חלאה", "חלאות", "מניאק", "מניאקים", "מניאקית", "זין", "ערס", "ערסים", "נאצי", "נאצים", "שמוק", "שמוקים", "idiot", "stupid", "moron")
	// group + dehumanising word = hate speech, blocked whichever side it targets
	modGroups  = normWords("ערבי", "ערבים", "ערביה", "יהודי", "יהודים", "חרדי", "חרדים", "דוס", "דוסים", "דתיים", "חילונים", "חילוני", "רוסי", "רוסים", "רוסיה", "אתיופי", "אתיופים", "מזרחי", "מזרחים", "אשכנזי", "אשכנזים", "דרוזי", "דרוזים", "בדואי", "בדואים", "נוצרים", "מוסלמים", "מתנחל", "מתנחלים", "שמאלני", "שמאלנים", "ימני", "ימנים", "ביביסט", "ביביסטים", "הומו", "הומואים", "לסבית", "לסביות", "טרנס", "עולים", "פליטים", "מסתננים")
	modDehuman = normWords("מסריח", "מסריחים", "מסריחה", "זבל", "חלאה", "חלאות", "בהמה", "בהמות", "טפיל", "טפילים", "סרטנ", "חיות", "חיה", "נאצים", "נאצי", "תת אדם", "כלבים", "עכברושים", "מגעילים", "מגעיל")
	// threats and calls for violence
	modThreatRe = regexp.MustCompile(`(^| )(מוות ל\S*|שימותו|ימותו כולמ|למות כולמ|לרצוח|ארצח|נרצח אותכ|ירצחו|לשחוט|אשחט|לשרופ אות|לשרופ את|נשרופ|להרוג את|להרוג אות|אהרוג|נהרוג|לתלות את|לתלות אות|לפוצצ את|אפוצצ|לירות ב|אירה ב|ימח שמ|למחוק את הכפר|לטבוח)( |$)`)
	// innocent words that look like a bad word once a prefix is removed
	modAllow   = normWords("מזונות", "מזונ", "מזונה", "מזוננו", "הזונה", "בזונות", "זינוק", "זיינים", "מזיינ", "כליזינ", "זינה", "יהודה", "היהוד", "ייהוד", "התייהדות", "ערסל", "ערסלים", "חיותו", "סרטנים")
	modPhoneRe = regexp.MustCompile(`(?:\+?972[\s-]?|0)(?:5\d|[23489]|7\d)[\s-]?\d{3}[\s-]?\d{4}`)
	modIDRe    = regexp.MustCompile(`(^|\D)\d{9}(\D|$)`)
	modEmailRe = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
)

var hebPrefixes = []string{"ו", "ה", "ב", "ל", "מ", "ש", "כ", "וה", "וב", "ול", "ומ", "וש", "שה", "שב", "של", "לה", "מה", "כש", "וכש", "ושה", "שמ"}

// wordHits checks a token, and the token without common Hebrew prefixes, against a word set.
func wordHits(tok string, set map[string]bool) bool {
	if modAllow[tok] {
		return false
	}
	if set[tok] {
		return true
	}
	for _, p := range hebPrefixes {
		if strings.HasPrefix(tok, p) && len([]rune(tok))-len([]rune(p)) >= 3 {
			rest := strings.TrimPrefix(tok, p)
			if modAllow[rest] {
				return false
			}
			if set[rest] {
				return true
			}
		}
	}
	return false
}

const modBlockMsg = "התגובה לא פורסמה כי יש בה ביטוי פוגעני. אפשר לנסח אותה מחדש, בכבוד ולעניין."

func moderate(text string) modResult {
	raw := strings.TrimSpace(text)
	if modPhoneRe.MatchString(raw) || modEmailRe.MatchString(raw) || modIDRe.MatchString(raw) {
		return modResult{Block: true, Reason: "פרטים אישיים", Msg: "בלי מספרי טלפון, מיילים או מספרי זהות, כדי לשמור על הפרטיות של כולם."}
	}
	n := normMod(raw)
	padded := " " + n + " "
	for _, p := range modSeverePhrases {
		if strings.Contains(padded, " "+normMod(p)+" ") {
			return modResult{Block: true, Reason: "קללה: " + p, Msg: modBlockMsg}
		}
	}
	if m := modThreatRe.FindString(n); m != "" {
		return modResult{Block: true, Reason: "איום או קריאה לאלימות: " + strings.TrimSpace(m), Msg: "התגובה לא פורסמה כי יש בה איום או קריאה לאלימות. ב-B2ME מתווכחים בכבוד."}
	}
	toks := strings.Fields(n)
	// spaced-out letters: ז ו נ ה → זונה
	var single strings.Builder
	for _, t := range toks {
		if len([]rune(t)) == 1 {
			single.WriteString(t)
		} else if single.Len() > 0 {
			if s := single.String(); len([]rune(s)) >= 3 {
				toks = append(toks, s)
			}
			single.Reset()
		}
	}
	if s := single.String(); len([]rune(s)) >= 3 {
		toks = append(toks, s)
	}
	flag := ""
	for i, t := range toks {
		if wordHits(t, modSevere) {
			return modResult{Block: true, Reason: "מילה פוגענית: " + t, Msg: modBlockMsg}
		}
		if wordHits(t, modGroups) {
			for j := i + 1; j < len(toks) && j <= i+3; j++ {
				if wordHits(toks[j], modDehuman) {
					return modResult{Block: true, Reason: "הסתה נגד קבוצה: " + t + " " + toks[j], Msg: "התגובה לא פורסמה כי היא פוגעת בקבוצה שלמה של אנשים. ב-B2ME לא מבדילים בין דת, גזע, מין ודעה."}
				}
			}
		}
		if flag == "" && wordHits(t, modFlag) {
			flag = t
		}
	}
	if flag != "" {
		return modResult{Flag: true, Reason: "ניסוח בוטה: " + flag}
	}
	return modResult{}
}
