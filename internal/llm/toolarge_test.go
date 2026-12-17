package llm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stevelittlefish/lemon-chat/internal/config"
)

// A server that refuses big bodies from Content-Length alone, like Gufo.
// With Expect: 100-continue the client gets the 413 itself, not a broken pipe.
func TestProviderReportsOversizedRequest(t *testing.T) {
	var sawExpect []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawExpect = append(sawExpect, r.Header.Get("Expect"))
		if r.ContentLength > 2<<20 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			io.WriteString(w, `{"error":{"message":"request body is too large","code":"payload_too_large"}}`)
			return
		}
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	client := &http.Client{Transport: &http.Transport{ExpectContinueTimeout: 2 * time.Second}}
	p := NewOpenAIProvider(client, server.URL, false, config.StaticToken(""), "")

	msgs := func(n int) any {
		return []map[string]any{{"role": "user", "content": strings.Repeat("x", n)}}
	}

	// Small request: no Expect header, normal answer.
	comp, err := p.Stream(context.Background(), Request{Model: "m", Messages: msgs(100)}, Handler{})
	if err != nil || comp.Content != "ok" {
		t.Fatalf("small request: %v %q", err, comp.Content)
	}
	// Medium (over the 1 MiB threshold, under the server's limit): Expect is
	// sent and the request still succeeds.
	comp, err = p.Stream(context.Background(), Request{Model: "m", Messages: msgs(3 << 19)}, Handler{})
	if err != nil || comp.Content != "ok" {
		t.Fatalf("medium request: %v %q", err, comp.Content)
	}
	// Oversized: a RequestTooLargeError wrapping the 413 and its message.
	_, err = p.Stream(context.Background(), Request{Model: "m", Messages: msgs(4 << 20)}, Handler{})
	var tooLarge *RequestTooLargeError
	var se *StatusError
	if !errors.As(err, &tooLarge) || !errors.As(err, &se) || se.Status != 413 {
		t.Fatalf("oversized request: err = %v", err)
	}
	if se.Message() != "request body is too large" || tooLarge.Bytes < 4<<20 {
		t.Fatalf("message=%q bytes=%d", se.Message(), tooLarge.Bytes)
	}
	if want := []string{"", "100-continue", "100-continue"}; strings.Join(sawExpect, ",") != strings.Join(want, ",") {
		t.Fatalf("Expect headers = %q, want %q", sawExpect, want)
	}
}

func TestStatusErrorMessage(t *testing.T) {
	for body, want := range map[string]string{
		`{"error":{"message":"bad model","type":"x"}}`: "bad model",
		`{"error":"rate limited"}`:                     "rate limited",
		`{"message":"nope"}`:                           "nope",
		"  plain text body \n":                         "plain text body",
	} {
		if got := (&StatusError{Status: 400, Body: body}).Message(); got != want {
			t.Errorf("Message(%q) = %q, want %q", body, got, want)
		}
	}
}
