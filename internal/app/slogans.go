package app

import (
	"bytes"
	"fmt"
	"html"
	"math/rand/v2"
	"net/http"
	"strconv"
)

// Every share of the home page shows another slogan. Messengers remember a preview per address, so each
// slogan has an address of its own (/?s=1 … /?s=6) and a card of its own (assets/share-slogan-N.jpg).
// The page moves its own address to the next one on every visit; a plain "/" gets a random slogan.

type slogan struct{ Title, Desc string }

var slogans = []slogan{
	{"כולם בשביל אחד, ואחד בשביל כולם", "בעיה של שכן אחד היא עניין של כל הרחוב. מצביעים יחד על מה שקורה בשכונה, בעיר ובמדינה. בואו להיות חלק."},
	{"אנחנו הכוח", "כל אחד מאיתנו הוא הכוח של כולנו. מצביעים יחד בשכונה, בעיר ובמדינה. בואו להיות חלק."},
	{"אנחנו הריבון", "המדינה שייכת לאנשים שחיים בה. כאן רואים מה העם באמת רוצה. בואו להשמיע את הקול שלכם."},
	{"כוחנו באחדותנו", "קול אחד קל לפספס. אלפי קולות יחד שומעים היטב. בואו נתאחד."},
	{"הכוח בידיים שלנו", "הוא נמצא בטלפון שכבר אצלכם ביד. נכנסים, מצביעים ומשפיעים."},
	{"אנחנו הולכים לעשות שינוי לטובה", "נושא אחרי נושא, עד שכל אחד מהם מטופל. מתחילים עכשיו, ביחד."},
}

// homeSlogan fills the share tags of the home page.
func homeSlogan(b []byte, r *http.Request) []byte {
	n, err := strconv.Atoi(r.URL.Query().Get("s"))
	if err != nil || n < 1 || n > len(slogans) {
		n = rand.IntN(len(slogans)) + 1
	}
	s := slogans[n-1]
	for k, v := range map[string]string{
		"{{SLOGAN}}":      s.Title,
		"{{SLOGAN_DESC}}": s.Desc,
		"{{SLOGAN_N}}":    fmt.Sprint(n),
	} {
		b = bytes.ReplaceAll(b, []byte(k), []byte(html.EscapeString(v)))
	}
	return b
}
