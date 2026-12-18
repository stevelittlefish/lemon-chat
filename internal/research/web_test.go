package research

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestFetchWebpageUsesPageParser(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<html><head><title>Lemons</title><meta property="og:image" content="https://img.example/l.jpg"></head>
<body><nav><a href="/">Menu junk</a></nav><main><h1>Lemons</h1>
<p>Lemons are <a href="/wiki/Citrus">citrus</a> fruit.</p>
<div class="navbox">Navbox junk</div><h2>Production</h2><p>India grows the most.</p></main></body></html>`)
	}))
	defer ts.Close()

	r := &Researcher{}
	page, err := r.fetchWebpage(context.Background(), ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	if page.Title != "Lemons" || page.OGImage != "https://img.example/l.jpg" {
		t.Errorf("title %q, image %q", page.Title, page.OGImage)
	}
	for _, want := range []string{"Lemons are citrus fruit.", "## 1 Production", "India grows the most."} {
		if !strings.Contains(page.Content, want) {
			t.Errorf("content lacks %q:\n%s", want, page.Content)
		}
	}
	if strings.Contains(page.Content, "junk") || strings.Contains(page.Content, "/wiki/") {
		t.Errorf("content has junk or link targets:\n%s", page.Content)
	}
}

func TestTruncateContentKeepsCharacters(t *testing.T) {
	got := truncateContent(strings.Repeat("é", 300), 100)
	if !utf8.ValidString(got) || utf8.RuneCountInString(got) != 100 {
		t.Errorf("got %d characters, valid=%v", utf8.RuneCountInString(got), utf8.ValidString(got))
	}
}
