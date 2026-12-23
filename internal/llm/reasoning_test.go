package llm

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestChatStreamSplitsReasoningFromContent(t *testing.T) {
	// Gufo/vLLM/llama.cpp send reasoning_content; OpenRouter and Ollama send reasoning.
	for _, field := range []string{"reasoning_content", "reasoning"} {
		t.Run(field, func(t *testing.T) {
			in := sse(
				`{"choices":[{"delta":{"role":"assistant"}}]}`,
				`{"choices":[{"delta":{"`+field+`":"Let me "}}]}`,
				`{"choices":[{"delta":{"`+field+`":"think."}}]}`,
				`{"choices":[{"delta":{"content":"391"},"finish_reason":"stop"}]}`,
			) + "data: [DONE]\n\n"
			var thinking, text []string
			comp, err := readChatCompletionsStreamFull(strings.NewReader(in), Handler{
				OnThinking: func(d string) { thinking = append(thinking, d) },
				OnText:     func(d string) { text = append(text, d) },
			})
			if err != nil {
				t.Fatal(err)
			}
			if comp.Thinking != "Let me think." || comp.Content != "391" {
				t.Fatalf("thinking=%q content=%q", comp.Thinking, comp.Content)
			}
			if strings.Join(thinking, "|") != "Let me |think." || strings.Join(text, "|") != "391" {
				t.Fatalf("callbacks: thinking=%v text=%v", thinking, text)
			}
		})
	}
}

func TestChatStreamReasoningNotDuplicatedWhenBothFieldsSent(t *testing.T) {
	in := sse(`{"choices":[{"delta":{"reasoning_content":"hmm","reasoning":"hmm"}}]}`)
	comp, err := readChatCompletionsStreamFull(strings.NewReader(in), Handler{})
	if err != nil {
		t.Fatal(err)
	}
	if comp.Thinking != "hmm" {
		t.Fatalf("thinking = %q, want it once", comp.Thinking)
	}
}

func TestChatStreamKeepsReasoningFromBrokenStream(t *testing.T) {
	body := &failingReader{
		data: []byte(`data: {"choices":[{"delta":{"reasoning_content":"partial thought"}}]}` + "\n\n"),
		err:  errTest("connection reset"),
	}
	comp, err := readChatCompletionsStreamFull(body, Handler{})
	if err == nil {
		t.Fatal("mid-stream failure reported as success")
	}
	if comp.Thinking != "partial thought" || comp.Content != "" {
		t.Fatalf("thinking=%q content=%q", comp.Thinking, comp.Content)
	}
}

type errTest string

func (e errTest) Error() string { return string(e) }

func TestResponsesReasoningSummaryBecomesThinking(t *testing.T) {
	in := sse(
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning"}}`,
		`{"type":"response.reasoning_summary_part.added","output_index":0,"summary_index":0}`,
		`{"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":0,"delta":"**Planning**"}`,
		`{"type":"response.reasoning_summary_part.added","output_index":0,"summary_index":1}`,
		`{"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":1,"delta":"Then answer."}`,
		`{"type":"response.output_text.delta","output_index":1,"delta":"Done"}`,
		`{"type":"response.completed","response":{"status":"completed"}}`,
	)
	var thinking strings.Builder
	comp, err := readChatCompletionsStreamFull(ResponsesToChatSSE(strings.NewReader(in)), Handler{
		OnThinking: func(d string) { thinking.WriteString(d) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if comp.Thinking != "**Planning**\n\nThen answer." || thinking.String() != comp.Thinking {
		t.Fatalf("thinking=%q streamed=%q", comp.Thinking, thinking.String())
	}
	if comp.Content != "Done" {
		t.Fatalf("content = %q (reasoning must not leak into content)", comp.Content)
	}
}

func TestBuildResponsesBodyRequestsSummaryAndEncryptedReasoning(t *testing.T) {
	raw, err := BuildResponsesBody("gpt-x", []map[string]any{{"role": "user", "content": "Hi"}}, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	var req map[string]any
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatal(err)
	}
	reasoning, _ := req["reasoning"].(map[string]any)
	if reasoning["summary"] != "auto" {
		t.Errorf("reasoning = %v, want summary auto", req["reasoning"])
	}
	if _, ok := reasoning["context"]; ok {
		t.Errorf("reasoning.context = %v, want it left to the model default", reasoning["context"])
	}
	if _, ok := reasoning["effort"]; ok {
		t.Errorf("reasoning.effort = %v, want it omitted when none was chosen", reasoning["effort"])
	}
	inc, _ := req["include"].([]any)
	if len(inc) != 1 || inc[0] != "reasoning.encrypted_content" {
		t.Errorf("include = %v, want [reasoning.encrypted_content]", req["include"])
	}
}

func TestBuildResponsesBodySendsReasoningEffort(t *testing.T) {
	raw, err := BuildResponsesBody("gpt-x", []map[string]any{{"role": "user", "content": "Hi"}}, nil, map[string]any{"reasoning_effort": "high"}, true)
	if err != nil {
		t.Fatal(err)
	}
	var req struct {
		Reasoning map[string]any `json:"reasoning"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatal(err)
	}
	if req.Reasoning["effort"] != "high" || req.Reasoning["summary"] != "auto" {
		t.Errorf("reasoning = %v, want effort high with summary auto", req.Reasoning)
	}
}

// A completed response carries its whole output, in output_index order, so
// it can be replayed; a cut-off one carries none.
func TestResponsesOutputItemsKeptOnlyWhenCompleted(t *testing.T) {
	events := []string{
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","id":"rs_1"}}`,
		`{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"get_time","arguments":""}}`,
		`{"type":"response.function_call_arguments.delta","output_index":1,"delta":"{}"}`,
		`{"type":"response.output_item.done","output_index":1,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"get_time","arguments":"{}"}}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"ENC"}}`,
	}
	completed := sse(append(events, `{"type":"response.completed","response":{"status":"completed"}}`)...)
	comp, err := readChatCompletionsStreamFull(ResponsesToChatSSE(strings.NewReader(completed)), Handler{})
	if err != nil {
		t.Fatal(err)
	}
	if len(comp.ResponseItems) != 2 {
		t.Fatalf("response items = %d, want 2", len(comp.ResponseItems))
	}
	if !strings.Contains(string(comp.ResponseItems[0]), `"encrypted_content":"ENC"`) || !strings.Contains(string(comp.ResponseItems[1]), `"call_id":"call_1"`) {
		t.Fatalf("items out of order or incomplete: %s / %s", comp.ResponseItems[0], comp.ResponseItems[1])
	}

	incomplete := sse(append(events, `{"type":"response.incomplete","response":{"status":"incomplete"}}`)...)
	comp, err = readChatCompletionsStreamFull(ResponsesToChatSSE(strings.NewReader(incomplete)), Handler{})
	if err != nil {
		t.Fatal(err)
	}
	if comp.ResponseItems != nil {
		t.Fatalf("incomplete response kept items: %s", comp.ResponseItems)
	}
}

// Stored items replace the rebuilt assistant turn, without ids and without
// reasoning that has no encrypted content.
func TestBuildResponsesBodyReplaysResponseItems(t *testing.T) {
	msgs := []map[string]any{
		{"role": "user", "content": "What time is it?"},
		{"role": "assistant", "tool_calls": []any{map[string]any{"id": "call_1", "type": "function", "function": map[string]any{"name": "get_time", "arguments": "{}"}}},
			"response_items": []any{
				map[string]any{"type": "reasoning", "id": "rs_1", "summary": []any{}, "encrypted_content": "ENC"},
				map[string]any{"type": "reasoning", "id": "rs_2", "summary": []any{}},
				map[string]any{"type": "function_call", "id": "fc_1", "call_id": "call_1", "name": "get_time", "arguments": "{}"},
			}},
		{"role": "tool", "tool_call_id": "call_1", "content": "noon"},
		{"role": "assistant", "content": "It is noon."},
	}
	raw, err := BuildResponsesBody("gpt-x", msgs, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	var req struct {
		Input []map[string]any `json:"input"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, it := range req.Input {
		if _, ok := it["id"]; ok {
			t.Errorf("replayed item kept its id: %v", it)
		}
		ty, _ := it["type"].(string)
		if ty == "" {
			ty, _ = it["role"].(string)
		}
		types = append(types, ty)
	}
	want := []string{"user", "reasoning", "function_call", "function_call_output", "message"}
	if strings.Join(types, ",") != strings.Join(want, ",") {
		t.Fatalf("input types = %v, want %v", types, want)
	}
	if req.Input[1]["encrypted_content"] != "ENC" {
		t.Fatalf("encrypted reasoning not replayed: %v", req.Input[1])
	}
}
