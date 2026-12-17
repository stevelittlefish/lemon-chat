package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stevelittlefish/lemon-chat/internal/llm"
	"github.com/stevelittlefish/lemon-chat/internal/store"
)

// Reasoning is streamed to the client and stored on each assistant row, but
// never sent back to the model on a later turn.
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
