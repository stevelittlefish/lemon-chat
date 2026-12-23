package llm

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
)

// This file adds OpenAI Responses API support without a second parser. The
// strategy is translation at both ends:
//
//   - BuildResponsesBody lowers OpenAI chat-completions messages + tools into a
//     Responses request body (item-oriented input, system prompt in
//     `instructions`, tools flattened).
//   - ResponsesToChatSSE converts the Responses `response.*` SSE event grammar
//     back into the chat-completions `data: {choices:[{delta}]}` frames every
//     existing streaming consumer already understands.
//
// So chat (its inline SSE parser) and research (the ChatComplete* helpers) share
// one implementation: they keep speaking chat-completions and only swap the wire
// body and stream reader when a server uses the Responses API.

// responsesRequest is the Responses API request body.
type responsesRequest struct {
	Model             string          `json:"model"`
	Store             bool            `json:"store"`
	Stream            bool            `json:"stream"`
	Instructions      string          `json:"instructions,omitempty"`
	Input             []any           `json:"input"`
	Tools             []responsesTool `json:"tools,omitempty"`
	ToolChoice        string          `json:"tool_choice,omitempty"`
	ParallelToolCalls bool            `json:"parallel_tool_calls,omitempty"`
	PromptCacheKey    string          `json:"prompt_cache_key,omitempty"`
	Reasoning         *reasoningParam `json:"reasoning,omitempty"`
	Include           []string        `json:"include,omitempty"`
}

// reasoningParam asks a reasoning model for a readable summary of its thinking,
// streamed as response.reasoning_summary_text.delta events. The summary is for
// display only; what goes back to the model is the encrypted reasoning
// (include: reasoning.encrypted_content) inside the stored response items.
// reasoning.context is left to the model's default; Effort is omitted unless
// the caller chose one (extra["reasoning_effort"]).
type reasoningParam struct {
	Effort  string `json:"effort,omitempty"`
	Summary string `json:"summary"`
}

type responsesTool struct {
	Type        string          `json:"type"` // "function"
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// BuildResponsesBody lowers chat-completions messages and tools into a Responses
// request body. messages and tools are any value that marshals to the OpenAI
// chat-completions JSON shape (e.g. a []chatMsg or []map[string]any), so callers
// need not change how they assemble them. Both "temperature" and "max_tokens"
// are intentionally dropped — the Codex Responses endpoint rejects them (the
// latter with 400 "Unsupported parameter: max_output_tokens").
func BuildResponsesBody(model string, messages any, tools any, extra map[string]any, stream bool) ([]byte, error) {
	msgs, err := toMaps(messages)
	if err != nil {
		return nil, fmt.Errorf("responses: lowering messages: %w", err)
	}
	instructions, input := lowerMessages(msgs)

	req := responsesRequest{
		Model:        model,
		Store:        false,
		Stream:       stream,
		Instructions: instructions,
		Input:        input,
		Reasoning:    &reasoningParam{Summary: "auto"},
		// Requests are stateless (store: false), so the encrypted reasoning
		// has to come back in the response to be replayed later.
		Include: []string{"reasoning.encrypted_content"},
	}
	if k, ok := extra["prompt_cache_key"].(string); ok {
		req.PromptCacheKey = k
	}
	if e, ok := extra["reasoning_effort"].(string); ok {
		req.Reasoning.Effort = e
	}

	toolMaps, _ := toMaps(tools)
	for _, t := range toolMaps {
		fn, _ := t["function"].(map[string]any)
		if fn == nil {
			continue
		}
		rt := responsesTool{Type: "function"}
		rt.Name, _ = fn["name"].(string)
		rt.Description, _ = fn["description"].(string)
		if params, ok := fn["parameters"]; ok {
			if raw, err := json.Marshal(params); err == nil {
				rt.Parameters = raw
			}
		}
		req.Tools = append(req.Tools, rt)
	}
	if len(req.Tools) > 0 {
		req.ToolChoice = "auto"
		req.ParallelToolCalls = true
	}
	return json.Marshal(req)
}

// lowerMessages converts chat-completions messages into Responses instructions
// (concatenated system messages) plus item-oriented input.
func lowerMessages(msgs []map[string]any) (instructions string, input []any) {
	var sys []string
	for _, m := range msgs {
		role, _ := m["role"].(string)
		content, _ := m["content"].(string)
		switch role {
		case "system":
			if content != "" {
				sys = append(sys, content)
			}
		case "user":
			input = append(input, map[string]any{
				"role":    "user",
				"content": lowerUserContent(m["content"]),
			})
		case "assistant":
			// A turn stored with its raw Responses output is replayed as is,
			// so the model gets its encrypted reasoning back.
			if items := replayItems(m["response_items"]); items != nil {
				input = append(input, items...)
				continue
			}
			if content != "" {
				input = append(input, map[string]any{
					"role":    "assistant",
					"type":    "message",
					"status":  "completed",
					"content": []any{map[string]any{"type": "output_text", "text": content, "annotations": []any{}}},
				})
			}
			for _, tc := range toMapSlice(m["tool_calls"]) {
				fn, _ := tc["function"].(map[string]any)
				callID, _ := tc["id"].(string)
				name, _ := fn["name"].(string)
				args, _ := fn["arguments"].(string)
				input = append(input, map[string]any{
					"type":      "function_call",
					"call_id":   callID,
					"name":      name,
					"arguments": args,
				})
			}
		case "tool":
			callID, _ := m["tool_call_id"].(string)
			input = append(input, map[string]any{
				"type":    "function_call_output",
				"call_id": callID,
				"output":  content,
			})
		}
	}
	return strings.Join(sys, "\n\n"), input
}

// replayItems prepares stored Responses output items for a stateless request:
// ids are dropped (with store: false nothing is stored under them), and a
// reasoning item without encrypted content is dropped, as it can't be
// resumed. Returns nil when v holds no items.
func replayItems(v any) []any {
	items, ok := v.([]any)
	if !ok || len(items) == 0 {
		return nil
	}
	out := make([]any, 0, len(items))
	for _, it := range items {
		item, ok := it.(map[string]any)
		if !ok {
			continue
		}
		if item["type"] == "reasoning" {
			if enc, _ := item["encrypted_content"].(string); enc == "" {
				continue
			}
		}
		clean := make(map[string]any, len(item))
		for k, v := range item {
			if k != "id" {
				clean[k] = v
			}
		}
		out = append(out, clean)
	}
	return out
}

// lowerUserContent converts chat-completions user content — a plain string or a
// multimodal parts array (text + image_url) — into Responses input parts
// (input_text / input_image). An image_url part's URL (a data: URL in practice)
// is passed through as the Responses input_image image_url string.
func lowerUserContent(v any) []any {
	switch c := v.(type) {
	case string:
		return []any{map[string]any{"type": "input_text", "text": c}}
	case []any:
		var parts []any
		for _, p := range c {
			pm, ok := p.(map[string]any)
			if !ok {
				continue
			}
			switch pm["type"] {
			case "text":
				parts = append(parts, map[string]any{"type": "input_text", "text": pm["text"]})
			case "image_url":
				url := ""
				if iu, ok := pm["image_url"].(map[string]any); ok {
					url, _ = iu["url"].(string)
				}
				parts = append(parts, map[string]any{"type": "input_image", "image_url": url})
			}
		}
		return parts
	}
	return []any{map[string]any{"type": "input_text", "text": ""}}
}

// ResponsesToChatSSE returns a reader that converts a Responses SSE stream into
// chat-completions SSE frames. It runs the conversion in a goroutine feeding an
// io.Pipe, so the result can be handed to any consumer that already reads
// chat-completions "data:" lines (ScanSSE and the chat handler's inline parser).
func ResponsesToChatSSE(r io.Reader) io.Reader {
	pr, pw := io.Pipe()
	go func() {
		conv := &responsesConverter{w: pw}
		err := ScanSSE(r, conv.onEvent)
		switch {
		case err != nil:
			// Reading/decoding the upstream Responses stream failed. Name it so a
			// bare transport error (e.g. "invalid argument") is traceable to the
			// Responses upstream rather than the chat-completions parser below it.
			err = fmt.Errorf("reading responses stream (saw %d event(s), %d byte(s)): %w",
				conv.events, conv.bytes, err)
		default:
			err = conv.finishIfNeeded()
		}
		pw.CloseWithError(err)
	}()
	return pr
}

// responsesConverter turns Responses events into chat-completions frames.
type responsesConverter struct {
	w         io.Writer
	toolIndex map[int]int // Responses output_index → chat tool_calls index
	// argsSent marks chat tool_calls indexes whose arguments have been
	// forwarded. Arguments normally stream as deltas, but a call can arrive
	// with them only in its .done events (seen with parallel calls), so those
	// fill in for any call that got no deltas.
	argsSent     map[int]bool
	nextTool     int
	sawToolCall  bool
	sawReasoning bool // a reasoning delta has been forwarded (separates summary parts)
	// items are the finished output items by output_index, sent with the
	// final frame of a completed response.
	items         map[int]json.RawMessage
	finishWritten bool
	events        int // upstream events observed (diagnostics)
	bytes         int // upstream data bytes observed (diagnostics)
}

type responsesEvent struct {
	Type        string          `json:"type"`
	OutputIndex int             `json:"output_index"`
	Delta       string          `json:"delta"`
	Arguments   string          `json:"arguments"`
	Item        json.RawMessage `json:"item"`
	Response    *struct {
		Status         string          `json:"status"`
		IncompleteInfo json.RawMessage `json:"incomplete_details"`
		Error          *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		Usage *struct {
			InputTokens        int64 `json:"input_tokens"`
			OutputTokens       int64 `json:"output_tokens"`
			TotalTokens        int64 `json:"total_tokens"`
			InputTokensDetails *struct {
				CachedTokens int64 `json:"cached_tokens"`
			} `json:"input_tokens_details"`
		} `json:"usage"`
	} `json:"response"`
	// Error is the top-level error object on a bare `error` frame, e.g.
	// {"type":"error","error":{"type":"server_error","message":"…"}}. This is
	// distinct from Response.Error, which carries the reason on `response.failed`.
	Error *struct {
		Type    string `json:"type"`
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// errorDetail extracts the best human-readable reason from a response.failed or
// error event. The Codex backend puts the reason in different places depending
// on the event: a nested top-level error object (or, on some servers, flat
// code/message) for an `error` frame, but under response.error (and sometimes
// response.incomplete_details) for `response.failed`. Falls back to the status
// so the message is never empty.
func (ev responsesEvent) errorDetail() string {
	if ev.Response != nil && ev.Response.Error != nil {
		if m := ev.Response.Error.Message; m != "" {
			return m
		}
		if c := ev.Response.Error.Code; c != "" {
			return c
		}
	}
	if ev.Error != nil {
		if m := ev.Error.Message; m != "" {
			return m
		}
		if c := ev.Error.Code; c != "" {
			return c
		}
		if t := ev.Error.Type; t != "" {
			return t
		}
	}
	if ev.Message != "" {
		return ev.Message
	}
	if ev.Code != "" {
		return ev.Code
	}
	if ev.Response != nil {
		if len(ev.Response.IncompleteInfo) > 0 && string(ev.Response.IncompleteInfo) != "null" {
			return "incomplete: " + string(ev.Response.IncompleteInfo)
		}
		if ev.Response.Status != "" {
			return "status=" + ev.Response.Status
		}
	}
	return "unknown (no message in " + ev.Type + " event)"
}

func (c *responsesConverter) onEvent(data string) error {
	c.events++
	c.bytes += len(data)
	if data == "[DONE]" {
		return nil
	}
	var ev responsesEvent
	if json.Unmarshal([]byte(data), &ev) != nil {
		return nil // tolerate keep-alives / partial noise
	}
	switch ev.Type {
	case "response.output_item.added":
		var item functionCallItem
		if json.Unmarshal(ev.Item, &item) == nil && item.Type == "function_call" {
			_, err := c.startToolCall(ev.OutputIndex, item)
			return err
		}
	case "response.output_item.done":
		if len(ev.Item) > 0 {
			if c.items == nil {
				c.items = map[int]json.RawMessage{}
			}
			c.items[ev.OutputIndex] = append(json.RawMessage(nil), ev.Item...)
		}
		var item functionCallItem
		if json.Unmarshal(ev.Item, &item) == nil && item.Type == "function_call" {
			k, ok := c.toolIndex[ev.OutputIndex]
			if !ok {
				// No .added event for this call: emit it whole.
				var err error
				if k, err = c.startToolCall(ev.OutputIndex, item); err != nil {
					return err
				}
			}
			return c.fillToolArgs(k, item.Arguments)
		}
	case "response.function_call_arguments.done":
		if k, ok := c.toolIndex[ev.OutputIndex]; ok {
			return c.fillToolArgs(k, ev.Arguments)
		}
	case "response.output_text.delta":
		if ev.Delta != "" {
			return c.writeChunk(map[string]any{
				"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": ev.Delta}}},
			})
		}
	case "response.reasoning_summary_part.added":
		// Each summary part is a separate paragraph; the deltas carry no
		// separator of their own.
		if c.sawReasoning {
			return c.writeReasoning("\n\n")
		}
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		// Summaries come from OpenAI reasoning models; raw reasoning_text
		// from open-weight models behind a Responses server.
		if ev.Delta != "" {
			c.sawReasoning = true
			return c.writeReasoning(ev.Delta)
		}
	case "response.function_call_arguments.delta":
		if k, ok := c.toolIndex[ev.OutputIndex]; ok && ev.Delta != "" {
			c.argsSent[k] = true
			return c.writeToolArgs(k, ev.Delta)
		}
	case "response.completed", "response.incomplete":
		return c.finish(ev)
	case "response.failed", "error":
		return fmt.Errorf("responses: stream error: %s", ev.errorDetail())
	}
	return nil
}

// writeReasoning forwards a reasoning delta as the chat-completions
// delta.reasoning_content field, which the stream parser hands to OnThinking.
func (c *responsesConverter) writeReasoning(delta string) error {
	return c.writeChunk(map[string]any{
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"reasoning_content": delta}}},
	})
}

// functionCallItem is the item of a function_call output event.
type functionCallItem struct {
	Type      string `json:"type"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// startToolCall assigns the next chat tool_calls index to a Responses output
// item and emits its opening frame (id and name, empty arguments).
func (c *responsesConverter) startToolCall(outputIndex int, item functionCallItem) (int, error) {
	c.sawToolCall = true
	if c.toolIndex == nil {
		c.toolIndex = map[int]int{}
		c.argsSent = map[int]bool{}
	}
	k := c.nextTool
	c.nextTool++
	c.toolIndex[outputIndex] = k
	return k, c.writeChunk(map[string]any{
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{
			"tool_calls": []any{map[string]any{
				"index":    k,
				"id":       item.CallID,
				"type":     "function",
				"function": map[string]any{"name": item.Name, "arguments": ""},
			}},
		}}},
	})
}

// fillToolArgs emits a call's complete arguments from a .done event, unless
// they already arrived as deltas.
func (c *responsesConverter) fillToolArgs(k int, args string) error {
	if c.argsSent[k] || args == "" {
		return nil
	}
	c.argsSent[k] = true
	return c.writeToolArgs(k, args)
}

func (c *responsesConverter) writeToolArgs(k int, args string) error {
	return c.writeChunk(map[string]any{
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{
			"tool_calls": []any{map[string]any{
				"index":    k,
				"function": map[string]any{"arguments": args},
			}},
		}}},
	})
}

// finish emits the terminal chat-completions frame carrying finish_reason and
// usage. Reasoning is forwarded as reasoning_content, never as content.
func (c *responsesConverter) finish(ev responsesEvent) error {
	c.finishWritten = true
	reason := "stop"
	if c.sawToolCall {
		reason = "tool_calls"
	} else if ev.Type == "response.incomplete" {
		reason = "length"
	}
	frame := map[string]any{
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": reason}},
	}
	if ev.Response != nil && ev.Response.Usage != nil {
		u := ev.Response.Usage
		usage := map[string]any{
			"prompt_tokens":     u.InputTokens,
			"completion_tokens": u.OutputTokens,
			"total_tokens":      u.TotalTokens,
		}
		if u.InputTokensDetails != nil {
			usage["prompt_tokens_details"] = map[string]any{"cached_tokens": u.InputTokensDetails.CachedTokens}
		}
		frame["usage"] = usage
	}
	// The complete output goes with a completed response only: a cut-off
	// one may be missing items, and is rebuilt from text instead.
	if ev.Type == "response.completed" && len(c.items) > 0 {
		idx := make([]int, 0, len(c.items))
		for i := range c.items {
			idx = append(idx, i)
		}
		sort.Ints(idx)
		items := make([]json.RawMessage, len(idx))
		for n, i := range idx {
			items[n] = c.items[i]
		}
		frame["response_items"] = items
	}
	return c.writeChunk(frame)
}

// finishIfNeeded emits a stop frame if the stream ended without a terminal event,
// so consumers always see a finish_reason.
func (c *responsesConverter) finishIfNeeded() error {
	if c.finishWritten {
		return nil
	}
	reason := "stop"
	if c.sawToolCall {
		reason = "tool_calls"
	}
	return c.writeChunk(map[string]any{
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": reason}},
	})
}

func (c *responsesConverter) writeChunk(frame map[string]any) error {
	b, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(c.w, "data: %s\n\n", b)
	return err
}

// toMaps marshals v and unmarshals it into a slice of maps, giving a
// shape-agnostic view of any chat-completions message/tool slice.
func toMaps(v any) ([]map[string]any, error) {
	if v == nil {
		return nil, nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func toMapSlice(v any) []map[string]any {
	items, _ := v.([]any)
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		if m, ok := it.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}
