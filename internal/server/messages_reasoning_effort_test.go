package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stevelittlefish/lemon-chat/internal/config"
)

// TestSendReasoningEffort checks the level sent to the model: the model's
// default, then the character's, then the conversation's choice, which is
// saved and skipped for a model that doesn't list it.
func TestSendReasoningEffort(t *testing.T) {
	var mu sync.Mutex
	var sent []any // reasoning_effort of each request (nil when absent)
	chat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		json.Unmarshal(body, &req) //nolint:errcheck
		mu.Lock()
		sent = append(sent, req["reasoning_effort"])
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer chat.Close()

	st := memoryTestStore(t)
	cfg := &config.Config{
		ModelServers: []config.ModelServer{{Name: "local", APIBase: chat.URL}},
		Models: []config.Model{
			{Name: "qwen", ModelServer: "local", Reasoning: []string{"none", "low", "high", "xhigh"}},
			{Name: "nemo", ModelServer: "local", Reasoning: []string{"low", "high", "max"}},
			{Name: "plain", ModelServer: "local"},
		},
	}
	cfg.Server.DataDir = t.TempDir()
	cfg.Server.ResponseTimeoutSeconds = 30
	cfg.Server.MaxToolLoops = 5
	s := New(cfg, st, NewHub(st))

	user, _ := st.CreateUser("alice", nil, false, nil)
	char, _ := st.CreateCharacter("Helper", "qwen", nil, nil, nil, user.ID, "private", false, nil)
	conv, _ := st.CreateConversation(user.ID, nil, nil, &char.ID)

	send := func(body string, wantCode int) {
		t.Helper()
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.SetPathValue("id", fmt.Sprint(conv.ID))
		w := httptest.NewRecorder()
		s.handleSendMessage(w, asUser(r, user))
		if w.Code != wantCode {
			t.Fatalf("send %s: %d %s", body, w.Code, w.Body)
		}
	}
	last := func() any {
		mu.Lock()
		defer mu.Unlock()
		return sent[len(sent)-1]
	}

	send(`{"content":"a"}`, http.StatusOK)
	if got := last(); got != "low" {
		t.Fatalf("model default: sent %v, want low", got)
	}

	if err := st.SetCharacterReasoningEffort(char.ID, "high"); err != nil {
		t.Fatal(err)
	}
	send(`{"content":"b"}`, http.StatusOK)
	if got := last(); got != "high" {
		t.Fatalf("character default: sent %v, want high", got)
	}

	send(`{"content":"c","reasoning_effort":"none"}`, http.StatusOK)
	if got := last(); got != "none" {
		t.Fatalf("conversation choice: sent %v, want none", got)
	}
	if c, _ := st.GetConversation(conv.ID, user.ID); c.ReasoningEffort != "none" {
		t.Fatalf("conversation choice not saved: %q", c.ReasoningEffort)
	}
	msgs, _ := st.ListMessages(conv.ID)
	if got := msgs[len(msgs)-1].ReasoningEffort; got != "none" {
		t.Fatalf("assistant turn recorded %q, want none", got)
	}

	// The saved choice carries on without being resent.
	send(`{"content":"d"}`, http.StatusOK)
	if got := last(); got != "none" {
		t.Fatalf("saved choice: sent %v, want none", got)
	}

	// nemo has no "none": its default is used, and the choice is kept.
	send(`{"content":"e","model":"nemo"}`, http.StatusOK)
	if got := last(); got != "low" {
		t.Fatalf("unlisted choice: sent %v, want low", got)
	}
	if c, _ := st.GetConversation(conv.ID, user.ID); c.ReasoningEffort != "none" {
		t.Fatalf("choice should be kept across a model switch: %q", c.ReasoningEffort)
	}

	// No control: nothing sent. A level it doesn't list is refused.
	send(`{"content":"f","model":"plain"}`, http.StatusOK)
	if got := last(); got != nil {
		t.Fatalf("model without levels: sent %v, want nothing", got)
	}
	send(`{"content":"g","model":"nemo","reasoning_effort":"xhigh"}`, http.StatusBadRequest)
}
