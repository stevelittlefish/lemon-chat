package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stevelittlefish/lemon-chat/internal/netguard"
)

func TestFetchURLReadsPagesInPieces(t *testing.T) {
	var hits atomic.Int32
	filler := strings.Repeat("Filler words about the topic. ", 60)
	mux := http.NewServeMux()
	mux.HandleFunc("/article", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if ua := r.Header.Get("User-Agent"); ua != netguard.UserAgent {
			t.Errorf("User-Agent = %q", ua)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<html><head><title>Article</title></head><body><main>
<h1>Article</h1><p>The opening paragraph of the article, long enough to count as prose for the outline's opening text.</p>
<h2>History</h2><p>%s</p><p>%s</p>
<h2>Details</h2><p>%s</p><p>The secret number is 4217. See <a href="/other">the other page</a>.</p>
<h2>More</h2><p>%s</p><p>%s</p>
</main></body></html>`, filler, filler, filler, filler, filler)
	})
	mux.HandleFunc("/other", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<html><body><p>Other page text.</p></body></html>`)
	})
	mux.HandleFunc("/challenge", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cf-Mitigated", "challenge")
		w.WriteHeader(http.StatusForbidden)
	})
	mux.HandleFunc("/file.zip", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		w.Write([]byte("PK"))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	tctx := ToolContext{ConversationID: 99_001}
	call := func(args string) string {
		t.Helper()
		out, err := executeFetchURL(args, tctx)
		if err != nil {
			t.Fatalf("fetch_url %s: %v", args, err)
		}
		return out
	}
	u := ts.URL + "/article"

	outline := call(`{"url":"` + u + `"}`)
	if !strings.Contains(outline, "1 History (") || !strings.Contains(outline, "2 Details (") || strings.Contains(outline, "4217") {
		t.Errorf("outline:\n%s", outline)
	}

	section := call(`{"url":"` + u + `","section":2}`)
	if !strings.Contains(section, "Section 2: Details") || !strings.Contains(section, "4217") || !strings.Contains(section, "[the other page](/other)") {
		t.Errorf("section:\n%s", section)
	}

	found := call(`{"url":"` + u + `","find":"secret number"}`)
	if !strings.Contains(found, "[section 2 Details]") || !strings.Contains(found, "4217") {
		t.Errorf("find:\n%s", found)
	}

	if n := hits.Load(); n != 1 {
		t.Errorf("page downloaded %d times, want 1", n)
	}

	// A link written from the site root resolves against the last page read.
	if other := call(`{"url":"/other"}`); !strings.Contains(other, "Other page text.") {
		t.Errorf("relative link:\n%s", other)
	}

	source := call(`{"url":"` + u + `","source":true}`)
	if !strings.Contains(source, "Source part 1 of 1") || !strings.Contains(source, "<h2>Details</h2>") {
		t.Errorf("source:\n%.300s", source)
	}

	if _, err := executeFetchURL(`{"url":"`+u+`","section":"Nope"}`, tctx); err == nil {
		t.Error("unknown section didn't fail")
	}
	if _, err := executeFetchURL(`{"url":"`+ts.URL+`/challenge"}`, tctx); err == nil || !strings.Contains(err.Error(), "bot check") {
		t.Errorf("Cloudflare challenge: %v", err)
	}
	if _, err := executeFetchURL(`{"url":"`+ts.URL+`/file.zip"}`, tctx); err == nil || !strings.Contains(err.Error(), "application/zip") {
		t.Errorf("zip file: %v", err)
	}
}
