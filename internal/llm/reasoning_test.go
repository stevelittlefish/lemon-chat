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

func TestBuildResponsesBodyRequestsSummaryNotEncryptedReasoning(t *testing.T) {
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
	if _, ok := req["include"]; ok {
		t.Errorf("include = %v, want it omitted (reasoning is never replayed)", req["include"])
	}
}
