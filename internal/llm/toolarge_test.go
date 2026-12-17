package llm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stevelittlefish/lemon-chat/internal/config"
)

// A server that refuses big bodies from Content-Length alone, like Gufo. The
// client may get the 413 or only a broken pipe/reset mid-upload, depending on
// timing; either way it is reported as RequestTooLargeError.
func TestProviderReportsOversizedRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Expect") != "" {
			t.Errorf("unexpected Expect header %q", r.Header.Get("Expect"))
		}
		if r.ContentLength > 2<<20 {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Connection", "close")
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			io.WriteString(w, `{"error":{"message":"request body is too large","code":"payload_too_large"}}`)
			return
		}
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	p := NewOpenAIProvider(server.Client(), server.URL, false, config.StaticToken(""), "")
	msgs := func(n int) any {
		return []map[string]any{{"role": "user", "content": strings.Repeat("x", n)}}
	}

	comp, err := p.Stream(context.Background(), Request{Model: "m", Messages: msgs(100)}, Handler{})
	if err != nil || comp.Content != "ok" {
		t.Fatalf("small request: %v %q", err, comp.Content)
	}
	for i := 0; i < 5; i++ {
		_, err = p.Stream(context.Background(), Request{Model: "m", Messages: msgs(16 << 20)}, Handler{})
		var tooLarge *RequestTooLargeError
		if !errors.As(err, &tooLarge) || tooLarge.Bytes < 16<<20 {
			t.Fatalf("oversized request #%d: err = %v", i+1, err)
		}
		var se *StatusError
		if errors.As(err, &se) && (se.Status != 413 || se.Message() != "request body is too large") {
			t.Fatalf("status error = %+v", se)
		}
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
