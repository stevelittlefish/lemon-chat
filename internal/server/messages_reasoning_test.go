package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stevelittlefish/lemon-chat/internal/llm"
	"github.com/stevelittlefish/lemon-chat/internal/store"
)

// Reasoning is streamed to the client and stored on each assistant row, but
// never sent back to the model on a later turn when preserve_reasoning is off.
func TestToolLoopStreamsAndStoresReasoningWithoutReplayingIt(t *testing.T) {
	tool := toolTurn("a")
	tool.comp.Thinking = "FIRST-THOUGHT"
	p := &fakeProvider{turns: []fakeTurn{
		tool,
		{comp: llm.Completion{Thinking: "SECOND-THOUGHT", Content: "answer", FinishReason: "stop"}},
	}}
	loop, w := newTestToolLoop(t, context.Background(), p, 5)

	content, reasoning, _, ok := loop.run()
	if !ok || content != "answer" || reasoning != "SECOND-THOUGHT" {
		t.Fatalf("content=%q reasoning=%q ok=%v", content, reasoning, ok)
	}

	body := w.Body.String()
	for _, want := range []string{`{"thinking":"FIRST-THOUGHT"}`, `{"thinking":"SECOND-THOUGHT"}`} {
		if !strings.Contains(body, want) {
			t.Errorf("SSE body missing %s:\n%s", want, body)
		}
	}

	rows, err := loop.server.store.ListMessages(loop.conversationID)
	if err != nil {
		t.Fatal(err)
	}
	var toolRow *store.Message
	for i := range rows {
		if rows[i].Role == "assistant" && rows[i].ToolCalls != nil {
			toolRow = &rows[i]
		}
	}
	if toolRow == nil || toolRow.Reasoning != "FIRST-THOUGHT" {
		t.Fatalf("tool-call row reasoning not stored: %+v", toolRow)
	}

	if len(p.sent) != 2 {
		t.Fatalf("turns sent = %d, want 2", len(p.sent))
	}
	sent, _ := json.Marshal(p.sent[1])
	if strings.Contains(string(sent), "THOUGHT") {
		t.Fatalf("reasoning was replayed to the model: %s", sent)
	}
}

func TestBuildChatMsgsOmitsStoredReasoning(t *testing.T) {
	history := []store.Message{
		{ID: 1, Role: "user", Content: "hi"},
		{ID: 2, Role: "assistant", Content: "hello", Reasoning: "PRIVATE-THOUGHT"},
	}
	msgs := buildChatMsgs(nil, history, func(int64) []any { return nil }, nil)
	raw, _ := json.Marshal(msgs)
	if strings.Contains(string(raw), "PRIVATE-THOUGHT") || strings.Contains(string(raw), "reasoning") {
		t.Fatalf("reasoning leaked into model input: %s", raw)
	}
}

// With preserve_reasoning, a tool round's reasoning goes back to the model as
// reasoning_content on the next round.
func TestToolLoopReplaysReasoningWhenPreserved(t *testing.T) {
	tool := toolTurn("a")
	tool.comp.Thinking = "FIRST-THOUGHT"
	p := &fakeProvider{turns: []fakeTurn{
		tool,
		{comp: llm.Completion{Content: "answer", FinishReason: "stop"}},
	}}
	loop, _ := newTestToolLoop(t, context.Background(), p, 5)
	loop.preserveReasoning = true

	if _, _, _, ok := loop.run(); !ok {
		t.Fatal("run failed")
	}
	if len(p.sent) != 2 {
		t.Fatalf("turns sent = %d, want 2", len(p.sent))
	}
	sent, _ := json.Marshal(p.sent[1])
	if !strings.Contains(string(sent), `"reasoning_content":"FIRST-THOUGHT"`) {
		t.Fatalf("reasoning not replayed to the model: %s", sent)
	}
}

func TestSendReasoningMarshalsAssistantReasoning(t *testing.T) {
	history := []store.Message{
		{ID: 1, Role: "user", Content: "hi"},
		{ID: 2, Role: "assistant", Content: "hello", Reasoning: "KEPT-THOUGHT"},
		{ID: 3, Role: "assistant", Content: "no thinking here"},
	}
	msgs := buildChatMsgs(nil, history, func(int64) []any { return nil }, nil)
	sendReasoning(msgs)
	raw, _ := json.Marshal(msgs)
	if got := strings.Count(string(raw), "reasoning_content"); got != 1 {
		t.Fatalf("reasoning_content appears %d times, want 1: %s", got, raw)
	}
	if !strings.Contains(string(raw), `{"content":"hello","reasoning_content":"KEPT-THOUGHT","role":"assistant"}`) {
		t.Fatalf("assistant reasoning not marshalled: %s", raw)
	}
}

func TestModelFailureText(t *testing.T) {
	tooLarge := &llm.RequestTooLargeError{Bytes: 9_400_000, Cause: &llm.StatusError{Status: 413, Body: `{"error":{"message":"request body is too large"}}`}}
	if got := modelFailureText(fmt.Errorf("wrapped: %w", tooLarge)); !strings.Contains(got, "too large (9.4 MB)") {
		t.Errorf("too large: %q", got)
	}
	if got := modelFailureText(&llm.StatusError{Status: 404, Body: `{"error":{"message":"model not found"}}`}); got != "model server returned HTTP 404: model not found" {
		t.Errorf("status: %q", got)
	}
	if got := modelFailureText(fmt.Errorf("dial tcp: connection refused")); got != "model unreachable" {
		t.Errorf("transport: %q", got)
	}
}

// The context preview keeps reasoning out of the messages themselves but
// reports it alongside, index-aligned, for the viewer's export toggle.
func TestBuildChatMsgsCarriesReasoningUnmarshalled(t *testing.T) {
	history := []store.Message{
		{ID: 1, Role: "user", Content: "hi"},
		{ID: 2, Role: "assistant", Content: "hello", Reasoning: "THOUGHT"},
	}
	msgs := buildChatMsgs([]chatMsg{{Role: "system", Content: "sys"}}, history, nil, nil)
	if len(msgs) != 3 || msgs[2].Reasoning != "THOUGHT" || msgs[1].Reasoning != "" {
		t.Fatalf("reasoning not carried: %+v", msgs)
	}
}
