package app

import (
	"fmt"
	"io/fs"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestHomeSlogan(t *testing.T) {
	web := os.DirFS("../../web")
	page, err := fs.ReadFile(web, "home.html")
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range slogans {
		out := string(homeSlogan(page, httptest.NewRequest("GET", fmt.Sprintf("/?s=%d", i+1), nil)))
		card := fmt.Sprintf("assets/share-slogan-%d.jpg", i+1)
		if !strings.Contains(out, `og:title" content="`+s.Title) || !strings.Contains(out, card) {
			t.Errorf("slogan %d is missing from the share tags", i+1)
		}
		if _, err := fs.Stat(web, card); err != nil {
			t.Error(err)
		}
	}
	for _, q := range []string{"/", "/?s=0", "/?s=99", "/?s=x"} {
		if strings.Contains(string(homeSlogan(page, httptest.NewRequest("GET", q, nil))), "{{SLOGAN") {
			t.Errorf("%s: placeholder left", q)
		}
	}
}
