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
	loop.replay = reasoningReplay{enabled: true, model: "m", providerID: "m"}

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
	reasoningReplay{enabled: true, model: "m"}.applyAll(msgs)
	raw, _ := json.Marshal(msgs)
	if got := strings.Count(string(raw), "reasoning_content"); got != 1 {
		t.Fatalf("reasoning_content appears %d times, want 1: %s", got, raw)
	}
	if !strings.Contains(string(raw), `{"content":"hello","reasoning_content":"KEPT-THOUGHT","role":"assistant"}`) {
		t.Fatalf("assistant reasoning not marshalled: %s", raw)
	}
}

// Reasoning goes back only to the model that wrote it; turns with no recorded
// model are assumed to be the current model's.
func TestReasoningReplayOnlyToSameModel(t *testing.T) {
	qwen, gemma := "qwen", "gemma"
	history := []store.Message{
		{ID: 1, Role: "user", Content: "hi"},
		{ID: 2, Role: "assistant", Content: "a", Reasoning: "OLD-ROW", Model: nil},
		{ID: 3, Role: "assistant", Content: "b", Reasoning: "QWEN-THOUGHT", Model: &qwen},
		{ID: 4, Role: "assistant", Content: "c", Reasoning: "GEMMA-THOUGHT", Model: &gemma},
	}
	msgs := buildChatMsgs(nil, history, func(int64) []any { return nil }, nil)
	reasoningReplay{enabled: true, model: "qwen", providerID: "qwen"}.applyAll(msgs)
	raw, _ := json.Marshal(msgs)
	for _, want := range []string{"OLD-ROW", "QWEN-THOUGHT"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("%s not sent: %s", want, raw)
		}
	}
	if strings.Contains(string(raw), "GEMMA-THOUGHT") {
		t.Errorf("another model's reasoning was sent: %s", raw)
	}

	msgs = buildChatMsgs(nil, history, func(int64) []any { return nil }, nil)
	reasoningReplay{enabled: false, model: "qwen"}.applyAll(msgs)
	if raw, _ := json.Marshal(msgs); strings.Contains(string(raw), "reasoning_content") {
		t.Errorf("reasoning sent with preserve_reasoning off: %s", raw)
	}
}

// On Responses servers the stored output items go back instead of the text,
// and only to the provider model that produced them.
func TestReasoningReplayResponsesItems(t *testing.T) {
	gpt := "gpt"
	items := encodeResponseItems("gpt-a", []json.RawMessage{json.RawMessage(`{"type":"reasoning","encrypted_content":"ENC"}`)})
	history := []store.Message{
		{ID: 1, Role: "user", Content: "hi"},
		{ID: 2, Role: "assistant", Content: "hello", Reasoning: "summary", Model: &gpt, ResponseItems: items},
	}
	build := func(r reasoningReplay) string {
		msgs := buildChatMsgs(nil, history, func(int64) []any { return nil }, nil)
		r.applyAll(msgs)
		raw, _ := json.Marshal(msgs)
		return string(raw)
	}
	raw := build(reasoningReplay{enabled: true, model: "gpt", providerID: "gpt-a", responses: true})
	if !strings.Contains(raw, `"response_items":[{"type":"reasoning","encrypted_content":"ENC"}]`) {
		t.Errorf("response items not replayed: %s", raw)
	}
	if strings.Contains(raw, "reasoning_content") {
		t.Errorf("summary sent as reasoning_content on a Responses server: %s", raw)
	}
	if raw := build(reasoningReplay{enabled: true, model: "gpt", providerID: "gpt-b", responses: true}); strings.Contains(raw, "response_items") {
		t.Errorf("items replayed to a different provider model: %s", raw)
	}
}

// The tool loop stores each turn's model and response items, and replays a
// tool round's items on the next round.
func TestToolLoopStoresAndReplaysResponseItems(t *testing.T) {
	tool := toolTurn("a")
	tool.comp.ResponseItems = []json.RawMessage{json.RawMessage(`{"type":"reasoning","encrypted_content":"ENC-1"}`)}
	final := fakeTurn{comp: llm.Completion{Content: "answer", FinishReason: "stop",
		ResponseItems: []json.RawMessage{json.RawMessage(`{"type":"message","content":[]}`)}}}
	p := &fakeProvider{turns: []fakeTurn{tool, final}}
	loop, _ := newTestToolLoop(t, context.Background(), p, 5)
	loop.replay = reasoningReplay{enabled: true, model: "m", providerID: "m-provider", responses: true}

	if _, _, _, ok := loop.run(); !ok {
		t.Fatal("run failed")
	}
	sent, _ := json.Marshal(p.sent[1])
	if !strings.Contains(string(sent), `"response_items":[{"type":"reasoning","encrypted_content":"ENC-1"}]`) {
		t.Fatalf("tool round's items not replayed: %s", sent)
	}
	if len(loop.finalResponseItems) != 1 {
		t.Fatalf("final response items = %v", loop.finalResponseItems)
	}
	rows, err := loop.server.store.ListMessages(loop.conversationID)
	if err != nil {
		t.Fatal(err)
	}
	var row *store.Message
	for i := range rows {
		if rows[i].Role == "assistant" && rows[i].ToolCalls != nil {
			row = &rows[i]
		}
	}
	if row == nil || row.Model == nil || *row.Model != "m" || !strings.Contains(row.ResponseItems, `"provider_model":"m-provider"`) {
		t.Fatalf("tool-call row model/items not stored: %+v", row)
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
