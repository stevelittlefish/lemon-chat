package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/stevelittlefish/lemon-chat/internal/debug"
	"github.com/stevelittlefish/lemon-chat/internal/llm"
	"github.com/stevelittlefish/lemon-chat/internal/store"
)

type chatMsg struct {
	Role       string `json:"role"`
	Content    string `json:"content,omitempty"`
	ToolCalls  []any  `json:"tool_calls,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
	// ContentParts, when non-nil, replaces Content with a chat-completions
	// multimodal content array (text + image_url parts). Used for user messages
	// that carry image attachments (vision input).
	ContentParts []any `json:"-"`
	// Reasoning is the stored thinking of an assistant turn. It is
	// marshalled (as reasoning_content) only when SendReasoning is set; see
	// reasoningReplay for when. Otherwise it never reaches the model and the
	// context preview reports it separately.
	Reasoning     string `json:"-"`
	SendReasoning bool   `json:"-"`
	// Model is the configured model that wrote an assistant turn ("" when
	// not recorded). Reasoning only goes back to that model.
	Model string `json:"-"`
	// ResponseItems is an assistant turn's raw Responses output, written by
	// ItemsProviderModel. When SendResponseItems is set it is marshalled as
	// response_items, which BuildResponsesBody replays in place of the
	// rebuilt turn.
	ResponseItems      json.RawMessage `json:"-"`
	ItemsProviderModel string          `json:"-"`
	SendResponseItems  bool            `json:"-"`
}

// MarshalJSON emits content as a multimodal array when ContentParts is set,
// otherwise as the plain string (omitted when empty). This keeps text-only
// messages byte-for-byte identical to the old struct-tag encoding.
func (m chatMsg) MarshalJSON() ([]byte, error) {
	out := map[string]any{"role": m.Role}
	switch {
	case m.ContentParts != nil:
		out["content"] = m.ContentParts
	case m.Content != "":
		out["content"] = m.Content
	}
	if len(m.ToolCalls) > 0 {
		out["tool_calls"] = m.ToolCalls
	}
	if m.ToolCallID != "" {
		out["tool_call_id"] = m.ToolCallID
	}
	if m.SendReasoning && m.Reasoning != "" {
		out["reasoning_content"] = m.Reasoning
	}
	if m.SendResponseItems && len(m.ResponseItems) > 0 {
		out["response_items"] = m.ResponseItems
	}
	return json.Marshal(out)
}

// imagePart returns a chat-completions image_url content part for a data URL.
func imagePart(dataURL string) any {
	return map[string]any{"type": "image_url", "image_url": map[string]any{"url": dataURL}}
}

// userContentParts assembles a multimodal content array: a leading text part
// (when text is non-empty) followed by one image_url part per image.
func userContentParts(text string, images []any) []any {
	var parts []any
	if text != "" {
		parts = append(parts, map[string]any{"type": "text", "text": text})
	}
	return append(parts, images...)
}

// reasoningReplay decides which stored reasoning goes back to the model a
// request is for. Only turns that model wrote qualify (turns from before the
// model was recorded are assumed to be its own). On chat-completions servers
// the reasoning text goes back as reasoning_content; on Responses servers the
// turn's raw output items (with encrypted reasoning) are replayed instead,
// and only if the same provider model produced them.
type reasoningReplay struct {
	enabled    bool   // preserve_reasoning (on by default)
	model      string // configured model name
	providerID string
	responses  bool
}

func (s *Server) reasoningReplayFor(modelName string) reasoningReplay {
	r := reasoningReplay{
		enabled:    s.cfg.ModelPreservesReasoning(modelName),
		model:      modelName,
		providerID: s.cfg.ProviderModelID(modelName),
	}
	if srv, err := s.cfg.ServerForModel(modelName); err == nil {
		r.responses = srv.UsesResponses()
	}
	return r
}

func (r reasoningReplay) apply(m *chatMsg) {
	if !r.enabled || m.Role != "assistant" || (m.Model != "" && m.Model != r.model) {
		return
	}
	if r.responses {
		m.SendResponseItems = len(m.ResponseItems) > 0 && m.ItemsProviderModel == r.providerID
		return
	}
	m.SendReasoning = true
}

func (r reasoningReplay) applyAll(msgs []chatMsg) {
	for i := range msgs {
		r.apply(&msgs[i])
	}
}

// storedResponseItems is the message.response_items JSON.
type storedResponseItems struct {
	ProviderModel string          `json:"provider_model"`
	Items         json.RawMessage `json:"items"`
}

// encodeResponseItems builds message.response_items for a Responses call's
// output ("" when there is none).
func encodeResponseItems(providerID string, items []json.RawMessage) string {
	if len(items) == 0 {
		return ""
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return ""
	}
	b, _ := json.Marshal(storedResponseItems{ProviderModel: providerID, Items: raw})
	return string(b)
}

// buildChatMsgs assembles the LLM message payload from an optional prefix
// (e.g. character system prompt + hidden messages) and the stored message history.
// It is the single source of truth used by both the send handler and the context
// preview endpoint, so the two are guaranteed to produce identical output.
// imagesFor, when non-nil, returns the image_url content parts for a message id
// (empty for messages without image attachments). viewedImage, when non-nil,
// loads images the model asked to see with view_image; those are re-attached
// after each round of tool results exactly as the live tool loop sends them.
func buildChatMsgs(prefix []chatMsg, history []store.Message, imagesFor func(msgID int64) []any, viewedImage func(attID int64) any) []chatMsg {
	msgs := append([]chatMsg(nil), prefix...)
	callNames := map[string]string{}
	var viewed []int64
	flushViewed := func() {
		if len(viewed) > 0 && viewedImage != nil {
			msgs = append(msgs, viewedImagesMsg(viewed, viewedImage))
		}
		viewed = nil
	}
	for _, m := range history {
		if m.Role != "tool" {
			flushViewed()
		}
		msg := chatMsg{Role: m.Role, Content: m.Content, Reasoning: m.Reasoning}
		if m.Model != nil {
			msg.Model = *m.Model
		}
		if m.ResponseItems != "" {
			var stored storedResponseItems
			if json.Unmarshal([]byte(m.ResponseItems), &stored) == nil {
				msg.ResponseItems, msg.ItemsProviderModel = stored.Items, stored.ProviderModel
			}
		}
		if m.ToolCalls != nil {
			var tc []any
			if json.Unmarshal([]byte(*m.ToolCalls), &tc) == nil {
				msg.ToolCalls = tc
				for _, call := range tc {
					c, _ := call.(map[string]any)
					id, _ := c["id"].(string)
					fn, _ := c["function"].(map[string]any)
					name, _ := fn["name"].(string)
					callNames[id] = name
				}
			}
		}
		if m.ToolCallID != "" {
			msg.ToolCallID = m.ToolCallID
			if callNames[m.ToolCallID] == "view_image" {
				if id := viewedImageID(m.Content); id > 0 {
					viewed = append(viewed, id)
				}
			}
		}
		if imagesFor != nil && m.Role == "user" {
			if imgs := imagesFor(m.ID); len(imgs) > 0 {
				msg.ContentParts = userContentParts(m.Content, imgs)
				msg.Content = ""
			}
		}
		msgs = append(msgs, msg)
	}
	flushViewed()
	return msgs
}

// viewedImagesMsg is the user message that carries images requested with
// view_image. Tool results are text-only on chat-completions, so the images
// follow the round's tool results as a separate user turn. load returns an
// image part, or nil when the image can no longer be read.
func viewedImagesMsg(ids []int64, load func(attID int64) any) chatMsg {
	parts := []any{map[string]any{"type": "text", "text": "[Images you requested with view_image]"}}
	for _, id := range ids {
		if img := load(id); img != nil {
			parts = append(parts, map[string]any{"type": "text", "text": fmt.Sprintf("image_id=%d:", id)}, img)
		} else {
			parts = append(parts, map[string]any{"type": "text", "text": fmt.Sprintf("image_id=%d is no longer available.", id)})
		}
	}
	return chatMsg{Role: "user", ContentParts: parts}
}

func resolveUserName(user *store.User) string {
	if user.DisplayName != nil && *user.DisplayName != "" {
		return *user.DisplayName
	}
	return user.Username
}

// substituteVars expands the character template placeholders. {{model}} is
// the provider model ID (e.g. "gpt-6.1-sol"), not the lemon-chat name.
func (s *Server) substituteVars(text string, char *store.Character, userName string) string {
	text = strings.ReplaceAll(text, "{{char}}", char.Name)
	text = strings.ReplaceAll(text, "{{user}}", userName)
	text = strings.ReplaceAll(text, "{{model}}", s.cfg.ProviderModelID(char.Model))
	return text
}

// resolveCharacter fetches a character, checks visibility for the given user,
// and prepends its system prompt and hidden messages to msgs.
// Returns nil, nil after writing the HTTP error if anything fails.
func (s *Server) resolveCharacter(w http.ResponseWriter, user *store.User, charID int64, msgs []chatMsg) (*store.Character, []chatMsg) {
	char, err := s.store.GetCharacter(charID)
	if notFoundOr500(w, err) {
		return nil, nil
	}
	if char.Visibility == "private" && char.CreatedBy != user.ID && !user.IsAdmin {
		writeError(w, http.StatusForbidden, "forbidden")
		return nil, nil
	}
	userName := resolveUserName(user)
	if char.SystemPrompt != nil {
		msgs = append(msgs, chatMsg{Role: "system", Content: s.substituteVars(*char.SystemPrompt, char, userName)})
	}
	hiddenMsgs, err := s.store.ListCharacterHiddenMessages(char.ID)
	if err != nil {
		internalError(w, err)
		return nil, nil
	}
	for _, hm := range hiddenMsgs {
		msgs = append(msgs, chatMsg{Role: hm.Role, Content: s.substituteVars(hm.Content, char, userName)})
	}
	return char, msgs
}

func (s *Server) handleListMessages(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if _, err := s.store.GetConversation(id, user.ID); err != nil {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	all, err := s.store.ListMessages(id)
	if err != nil {
		internalError(w, err)
		return
	}

	type attachmentMeta struct {
		ID       int64  `json:"id"`
		Title    string `json:"title"`
		Filename string `json:"filename"`
		MimeType string `json:"mime_type"`
		Status   string `json:"status,omitempty"`
		Error    string `json:"error,omitempty"`
	}
	type toolInteraction struct {
		ID         string          `json:"id,omitempty"`
		Name       string          `json:"name"`
		Args       any             `json:"args,omitempty"`
		Result     string          `json:"result,omitempty"`
		Attachment *attachmentMeta `json:"attachment,omitempty"`
	}
	type msgView struct {
		store.Message
		ToolInteractions []toolInteraction `json:"tool_interactions,omitempty"`
		Attachments      []attachmentMeta  `json:"attachments,omitempty"`
	}

	// Load attachments for this conversation. Tool-produced attachments are
	// indexed by tool_call_id (rendered as cards on the assistant turn); user
	// uploads are indexed by message_id (rendered as thumbnails on the user turn).
	attachments, attErr := s.store.ListAttachmentsByConversation(id)
	attByCallID := map[string]*attachmentMeta{}
	uploadsByMsg := map[int64][]attachmentMeta{}
	if attErr == nil {
		for i := range attachments {
			a := &attachments[i]
			meta := attachmentMeta{
				ID:       a.ID,
				Title:    a.Title,
				Filename: a.Filename,
				MimeType: a.MimeType,
				Status:   a.Status,
				Error:    a.Error,
			}
			if a.Source == "upload" {
				if a.MessageID != nil {
					uploadsByMsg[*a.MessageID] = append(uploadsByMsg[*a.MessageID], meta)
				}
				continue
			}
			attByCallID[a.ToolCallID] = &meta
		}
	}

	// Walk messages: tool-result messages (role="tool") are hidden but their content
	// is attached to the preceding assistant tool-call message. All other messages
	// are shown as-is.
	type pendingResult struct{ viewIdx, tiIdx int }
	pendingByCallID := map[string]pendingResult{}
	views := make([]msgView, 0, len(all))

	for i := range all {
		m := all[i]
		if m.Role == "tool" {
			if p, ok := pendingByCallID[m.ToolCallID]; ok {
				views[p.viewIdx].ToolInteractions[p.tiIdx].Result = m.Content
			}
			continue
		}
		mv := msgView{Message: m}
		if imgs := uploadsByMsg[m.ID]; len(imgs) > 0 {
			mv.Attachments = imgs
		}
		if m.ToolCalls != nil {
			var tc []struct {
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			}
			if jsonErr := json.Unmarshal([]byte(*m.ToolCalls), &tc); jsonErr == nil {
				viewIdx := len(views)
				for tiIdx, c := range tc {
					var argsVal any
					json.Unmarshal([]byte(c.Function.Arguments), &argsVal) //nolint:errcheck
					mv.ToolInteractions = append(mv.ToolInteractions, toolInteraction{
						ID:         c.ID,
						Name:       c.Function.Name,
						Args:       argsVal,
						Attachment: attByCallID[c.ID],
					})
					pendingByCallID[c.ID] = pendingResult{viewIdx, tiIdx}
				}
			}
		}
		views = append(views, mv)
	}

	writeJSON(w, http.StatusOK, views)
}

type messageToolLoop struct {
	server   *Server
	ctx      context.Context
	writer   http.ResponseWriter
	flusher  http.Flusher
	provider llm.Provider
	request  llm.Request
	messages []chatMsg
	// Concrete *os.File, not io.Writer: token logging is off most of the time,
	// and a nil *os.File stored in an io.Writer is a non-nil interface whose
	// writes fail with os.ErrInvalid. The provider tees the response body into
	// this sink, so those failures surface as stream read errors.
	wireLog         *os.File
	onStart         func()
	committed       func() bool
	persistError    func() error
	conversationID  int64
	assistantName   string
	characterID     *int64
	toolContext     ToolContext
	maxLoops        int
	responseStarted *time.Time
	// viewedImage loads images requested with view_image; nil when the model
	// has no vision support.
	viewedImage func(attID int64) any
	// replay decides what reasoning goes back to the model; it also names
	// the model stored on each new assistant turn.
	replay reasoningReplay
	// finalResponseItems is the final turn's raw Responses output (nil on
	// chat-completions servers and for cut-off replies).
	finalResponseItems []json.RawMessage
}

// run streams model turns and executes requested tools until the model returns
// a final response. After maxLoops rounds of tool calls the model gets one
// more turn with tools withheld, so it has to answer using the results it
// already has. It returns the final answer and its reasoning. The bool is
// false only when the caller must stop because an HTTP error has been written.
func (loop *messageToolLoop) run() (string, string, *store.MessageStats, bool) {
	var finalContent, finalReasoning string
	var finalStats *store.MessageStats

	for iteration := 0; iteration <= loop.maxLoops; iteration++ {
		lastIteration := iteration == loop.maxLoops
		if lastIteration && loop.request.Tools != nil {
			log.Printf("messages: tool call loop limit reached for conv %d, requesting final answer without tools", loop.conversationID)
			loop.request.Tools = nil
		}

		h := llm.Handler{
			ErrorLog: loop.server.modelErrors,
			OnStart:  loop.onStart,
			OnText: func(delta string) {
				if !loop.committed() {
					return
				}
				b, _ := json.Marshal(map[string]string{"delta": delta})
				fmt.Fprintf(loop.writer, "data: %s\n\n", b)
				loop.flusher.Flush()
			},
			OnThinking: func(delta string) {
				if !loop.committed() {
					return
				}
				b, _ := json.Marshal(map[string]string{"thinking": delta})
				fmt.Fprintf(loop.writer, "data: %s\n\n", b)
				loop.flusher.Flush()
			},
		}
		if loop.wireLog != nil {
			h.WireLog = loop.wireLog
		}

		loop.request.Messages = loop.messages
		comp, err := loop.provider.Stream(loop.ctx, loop.request, h)
		if persistErr := loop.persistError(); persistErr != nil {
			internalError(loop.writer, persistErr)
			return "", "", nil, false
		}
		if !loop.committed() {
			if err != nil {
				log.Printf("messages: model request failed for conv %d model=%q: %v", loop.conversationID, loop.request.Model, err)
			}
			writeError(loop.writer, http.StatusBadGateway, modelFailureText(err))
			return "", "", nil, false
		}

		var usageStats *store.MessageStats
		if comp.Usage != nil {
			usageStats = &store.MessageStats{
				PromptTokens:     int64(comp.Usage.PromptTokens),
				CompletionTokens: int64(comp.Usage.CompletionTokens),
				CachedTokens:     int64(comp.Usage.CachedTokens()),
				TotalTimeMS:      time.Since(*loop.responseStarted).Milliseconds(),
			}
		}

		if err != nil {
			// The user pressed stop (the client went away): keep what was
			// generated, silently, as a normal stopped message.
			if errors.Is(loop.ctx.Err(), context.Canceled) {
				finalContent = comp.Content
				finalReasoning = comp.Thinking
				finalStats = usageStats
				break
			}
			log.Printf("messages: stream error for conv %d model=%q: %v", loop.conversationID, loop.request.Model, err)
			if comp.Content == "" {
				writeSSEError(loop.writer, "model error")
				loop.flusher.Flush()
				break
			}
			// The model failed partway through an answer. Save the partial text
			// (it is often useful) but tell the user it was cut off. Any tool
			// calls in a broken stream may have truncated arguments, so they are
			// not run.
			warning := "model stopped responding partway through, so this reply is incomplete"
			if errors.Is(loop.ctx.Err(), context.DeadlineExceeded) {
				warning = "response timed out, so this reply is incomplete"
			}
			warnJSON, _ := json.Marshal(map[string]string{"warning": warning})
			fmt.Fprintf(loop.writer, "data: %s\n\n", warnJSON)
			loop.flusher.Flush()
			finalContent = comp.Content
			finalReasoning = comp.Thinking
			finalStats = usageStats
			break
		}

		if !lastIteration && comp.FinishReason == "tool_calls" && len(comp.ToolCalls) > 0 {
			loop.persistToolCall(comp.Content, comp.Thinking, comp.ToolCalls, comp.ResponseItems)
			var viewed []int64
			for _, tc := range comp.ToolCalls {
				result := loop.executeTool(tc)
				if tc.Name == "view_image" {
					if id := viewedImageID(result); id > 0 {
						viewed = append(viewed, id)
					}
				}
			}
			if len(viewed) > 0 && loop.viewedImage != nil {
				loop.messages = append(loop.messages, viewedImagesMsg(viewed, loop.viewedImage))
			}

			newTurnEvt, _ := json.Marshal(map[string]any{"new_turn": map[string]any{"name": loop.assistantName}})
			fmt.Fprintf(loop.writer, "data: %s\n\n", newTurnEvt)
			loop.flusher.Flush()
			continue
		}

		finalContent = comp.Content
		finalReasoning = comp.Thinking
		finalStats = usageStats
		loop.finalResponseItems = comp.ResponseItems
		break
	}

	return finalContent, finalReasoning, finalStats, true
}

// persistToolCall stores an assistant turn that requested tools, with its
// reasoning, model and raw response items, and adds it to the outgoing
// history, where loop.replay decides whether the reasoning goes back.
func (loop *messageToolLoop) persistToolCall(content, reasoning string, toolCalls []llm.ToolCall, responseItems []json.RawMessage) {
	type toolCallRecord struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	}

	records := make([]toolCallRecord, len(toolCalls))
	for i, tc := range toolCalls {
		records[i].ID = tc.ID
		records[i].Type = "function"
		records[i].Function.Name = tc.Name
		records[i].Function.Arguments = tc.Arguments
	}
	toolCallsJSON, _ := json.Marshal(records)
	toolCallsStr := string(toolCallsJSON)
	items := encodeResponseItems(loop.replay.providerID, responseItems)
	meta := store.AssistantMeta{Reasoning: reasoning, Model: loop.replay.model, ResponseItems: items, ReasoningEffort: loop.request.ReasoningEffort}
	if _, err := loop.server.store.CreateAssistantMessage(loop.conversationID, content, loop.characterID, &loop.assistantName, nil, &toolCallsStr, meta); err != nil {
		log.Printf("messages: failed to persist tool-call message for conv %d: %v", loop.conversationID, err)
	}
	var calls []any
	json.Unmarshal(toolCallsJSON, &calls) //nolint:errcheck
	msg := chatMsg{Role: "assistant", Content: content, ToolCalls: calls, Reasoning: reasoning, Model: loop.replay.model}
	if len(responseItems) > 0 {
		msg.ResponseItems, _ = json.Marshal(responseItems)
		msg.ItemsProviderModel = loop.replay.providerID
	}
	loop.replay.apply(&msg)
	loop.messages = append(loop.messages, msg)
}

func (loop *messageToolLoop) executeTool(tc llm.ToolCall) string {
	logArgs := tc.Arguments
	if len(logArgs) > 200 {
		logArgs = logArgs[:200] + "…"
	}
	log.Printf("Calling tool name=%q args=%s conversation_id=%d", tc.Name, logArgs, loop.conversationID)

	var argsValue any
	json.Unmarshal([]byte(tc.Arguments), &argsValue) //nolint:errcheck
	callEvent, _ := json.Marshal(map[string]any{"tool_call": map[string]any{
		"id": tc.ID, "name": tc.Name, "args": argsValue,
	}})
	fmt.Fprintf(loop.writer, "data: %s\n\n", callEvent)
	loop.flusher.Flush()

	toolContext := loop.toolContext
	toolContext.ToolCallID = tc.ID
	result, err := ExecuteTool(tc.Name, tc.Arguments, toolContext)
	if err != nil {
		result = "error: " + err.Error()
	}
	logResult := result
	if len(logResult) > 200 {
		logResult = logResult[:200] + "…"
	}
	log.Printf("Tool result name=%q conversation_id=%d result=%q", tc.Name, loop.conversationID, logResult)

	resultEvent, _ := json.Marshal(map[string]any{"tool_result": map[string]any{
		"id": tc.ID, "result": result,
	}})
	fmt.Fprintf(loop.writer, "data: %s\n\n", resultEvent)
	loop.flusher.Flush()

	var attachment AttachmentResult
	if jsonErr := json.Unmarshal([]byte(result), &attachment); jsonErr == nil && attachment.AttachmentID != 0 {
		attachmentEvent, _ := json.Marshal(map[string]any{"attachment": map[string]any{
			"id":           attachment.AttachmentID,
			"tool_call_id": tc.ID,
			"title":        attachment.Title,
			"filename":     attachment.Filename,
			"mime_type":    attachment.MimeType,
			"background":   attachment.Background,
			"status":       attachment.Status,
			"width":        attachment.Width,
			"height":       attachment.Height,
		}})
		fmt.Fprintf(loop.writer, "data: %s\n\n", attachmentEvent)
		loop.flusher.Flush()
	}

	if _, err := loop.server.store.CreateMessage(loop.conversationID, "tool", result, nil, nil, nil, nil, tc.ID); err != nil {
		log.Printf("messages: failed to persist tool result for conv %d: %v", loop.conversationID, err)
	}
	loop.messages = append(loop.messages, chatMsg{Role: "tool", Content: result, ToolCallID: tc.ID})
	return result
}

// persistMemoryAutoload stores the opening memory_list call and its result.
func (s *Server) persistMemoryAutoload(convID int64, characterID *int64, assistantName, toolCalls, result string) error {
	if _, err := s.store.CreateMessage(convID, "assistant", "", characterID, &assistantName, nil, &toolCalls, ""); err != nil {
		return err
	}
	_, err := s.store.CreateMessage(convID, "tool", result, nil, nil, nil, nil, memoryAutoloadCallID(convID))
	return err
}

const (
	titleTriggerNone          = ""
	titleTriggerCharacterAuto = "character-auto-title"
	titleTriggerThirdResponse = "third-assistant-response"
)

func conversationTitleTrigger(conv *store.Conversation, character *store.Character, history []store.Message) (reason string, userMessages, assistantMessages int) {
	userMessages = 1 // Include the user message persisted after history was loaded.
	for _, message := range history {
		switch message.Role {
		case "user":
			userMessages++
		case "assistant":
			assistantMessages++
		}
	}
	if conv.Title != nil {
		return titleTriggerNone, userMessages, assistantMessages
	}
	if character != nil && character.AutoTitle && userMessages == 1 {
		return titleTriggerCharacterAuto, userMessages, assistantMessages
	}
	if assistantMessages >= 2 {
		return titleTriggerThirdResponse, userMessages, assistantMessages
	}
	return titleTriggerNone, userMessages, assistantMessages
}

func (s *Server) triggerConversationTitle(conv *store.Conversation, character *store.Character, history []store.Message) {
	reason, userMessages, assistantMessages := conversationTitleTrigger(conv, character, history)
	if character != nil && character.AutoTitle && conv.Title == nil {
		debug.Log("title trigger (character auto-title): conv=%d userMsgCount=%d autoTitle=%v titleIsNil=%v", conv.ID, userMessages, character.AutoTitle, conv.Title == nil)
	}
	if reason != titleTriggerCharacterAuto && conv.Title == nil {
		debug.Log("title trigger (3rd assistant): conv=%d assistantMsgCount=%d (need >=2 to fire)", conv.ID, assistantMessages)
	}
	if reason != titleTriggerNone {
		s.titler.GenerateForConversation(conv.ID, s.hub.BroadcastTitleUpdate)
	}
}

func (s *Server) handleSendMessage(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	convID, ok := pathID(w, r)
	if !ok {
		return
	}
	conv, err := s.store.GetConversation(convID, user.ID)
	if err != nil {
		writeError(w, http.StatusNotFound, "not found")
		return
	}

	var req struct {
		Content       string  `json:"content"`
		Model         *string `json:"model"`
		CharacterID   *int64  `json:"character_id"`
		AttachmentIDs []int64 `json:"attachment_ids"`
		// ReasoningEffort, when present, becomes the conversation's choice
		// ("" to follow the character's or model's default); absent keeps it.
		ReasoningEffort *string `json:"reasoning_effort"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	if req.Content == "" && len(req.AttachmentIDs) == 0 {
		writeError(w, http.StatusBadRequest, "content required")
		return
	}
	if req.Model != nil && req.CharacterID != nil {
		writeError(w, http.StatusBadRequest, "at most one of model or character_id may be specified")
		return
	}

	log.Printf("Sending message conversation_id=%d user_id=%d", convID, user.ID)

	var chatMsgs []chatMsg

	// Resolve which model/character to use: request override takes precedence over conversation.
	var modelName, assistantName string
	var usedModel *string
	var usedCharacterID *int64
	var usedCharacter *store.Character

	if req.CharacterID != nil {
		var char *store.Character
		char, chatMsgs = s.resolveCharacter(w, user, *req.CharacterID, chatMsgs)
		if char == nil {
			return
		}
		// Switching a conversation to a disabled character is refused; one that
		// already uses it carries on (the conv.CharacterID branch below).
		if char.IsDisabled && (conv.CharacterID == nil || *conv.CharacterID != char.ID) {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("%s is disabled", char.Name))
			return
		}
		usedCharacterID = req.CharacterID
		usedCharacter = char
		modelName = char.Model
		assistantName = char.Name
	} else if req.Model != nil {
		usedModel = req.Model
		modelName = *req.Model
		assistantName = modelName
	} else if conv.CharacterID != nil {
		var char *store.Character
		char, chatMsgs = s.resolveCharacter(w, user, *conv.CharacterID, chatMsgs)
		if char == nil {
			return
		}
		usedCharacterID = conv.CharacterID
		usedCharacter = char
		modelName = char.Model
		assistantName = char.Name
	} else {
		usedModel = conv.Model
		modelName = *conv.Model
		assistantName = modelName
	}

	modelServer, err := s.cfg.ServerForModel(modelName)
	if err != nil {
		writeError(w, http.StatusBadRequest, "unknown model")
		return
	}
	if s.denyRestrictedModel(w, user, modelName) {
		return
	}

	// The conversation's reasoning choice (this request's, else the stored
	// one), then the character's default, then the model's. A choice the
	// model doesn't list is skipped, so switching models never sends an
	// invalid level; the choice itself is kept for models that do.
	convReasoning := conv.ReasoningEffort
	if req.ReasoningEffort != nil {
		if !s.refuseUnlistedReasoning(w, modelName, *req.ReasoningEffort) {
			return
		}
		convReasoning = *req.ReasoningEffort
	}
	charReasoning := ""
	if usedCharacter != nil {
		charReasoning = usedCharacter.ReasoningEffort
	}
	reasoningEffort := s.cfg.ResolveReasoning(modelName, convReasoning, charReasoning)

	// Validate any image attachments and gate them on model vision support.
	// Attachments were uploaded (unlinked) via POST .../attachments; they are
	// bound to the user message once it is persisted (see commit below).
	var newImageParts []any
	if len(req.AttachmentIDs) > 0 {
		if !s.modelHasVision(modelName) {
			writeError(w, http.StatusBadRequest, "selected model does not support image input")
			return
		}
		for _, aid := range req.AttachmentIDs {
			att, err := s.store.GetAttachmentForUser(aid, user.ID)
			if err != nil {
				writeError(w, http.StatusBadRequest, "unknown attachment")
				return
			}
			if att.ConversationID != convID || att.Source != "upload" || att.MessageID != nil || !strings.HasPrefix(att.MimeType, "image/") {
				writeError(w, http.StatusBadRequest, "attachment is not an unsent image in this conversation")
				return
			}
			url, err := s.imageDataURL(att)
			if err != nil {
				internalError(w, err)
				return
			}
			newImageParts = append(newImageParts, imagePart(url))
		}
	}

	// Build message history for model (user message not yet persisted).
	history, err := s.store.ListMessages(convID)
	if err != nil {
		internalError(w, err)
		return
	}

	imagesByMsg, err := s.uploadImagePartsByMessage(convID)
	if err != nil {
		internalError(w, err)
		return
	}
	modelVision := s.modelHasVision(modelName)
	var viewedImage func(int64) any
	if modelVision {
		viewedImage = s.viewedImagePart(convID)
	}
	chatMsgs = buildChatMsgs(chatMsgs, history, func(id int64) []any { return imagesByMsg[id] }, viewedImage)
	replay := s.reasoningReplayFor(modelName)
	replay.applyAll(chatMsgs)
	userMsg := chatMsg{Role: "user", Content: req.Content}
	if len(newImageParts) > 0 {
		userMsg.ContentParts = userContentParts(req.Content, newImageParts)
		userMsg.Content = ""
	}
	chatMsgs = append(chatMsgs, userMsg)

	// "Load memories at start": after the first user message the conversation
	// gets a stored memory_list call and its result, as if the model had made
	// it. Stored, so later turns replay the same prefix and caching holds.
	memoriesLoaded := false
	var memoryCalls, memoryResult string
	if loadsMemories(usedCharacter) {
		firstUserMessage := true
		for _, m := range history {
			if m.Role == "user" {
				firstUserMessage = false
			}
			if m.ToolCallID == memoryAutoloadCallID(convID) {
				memoriesLoaded = true
			}
		}
		if firstUserMessage {
			memoryResult, err = formatMemories(s.store, user.ID)
			if err != nil {
				internalError(w, err)
				return
			}
			memoryCalls = fmt.Sprintf(`[{"id":%q,"type":"function","function":{"name":"memory_list","arguments":"{}"}}]`, memoryAutoloadCallID(convID))
			var callsAny []any
			json.Unmarshal([]byte(memoryCalls), &callsAny) //nolint:errcheck
			chatMsgs = append(chatMsgs,
				chatMsg{Role: "assistant", ToolCalls: callsAny},
				chatMsg{Role: "tool", Content: memoryResult, ToolCallID: memoryAutoloadCallID(convID)})
			memoriesLoaded = true
			log.Printf("Loading memories at start conversation_id=%d user_id=%d", convID, user.ID)
		}
	}

	// Determine tool definitions for this character.
	var activeToolDefs []toolDef
	if usedCharacter != nil && len(usedCharacter.Tools) > 0 {
		activeToolDefs = ToolDefsForCharacter(usedCharacter.Tools)
		if !modelVision {
			activeToolDefs = withoutTool(activeToolDefs, "view_image")
		}
		if !user.IsAdmin {
			activeToolDefs = withoutAdminTools(activeToolDefs)
		}
	}

	responseTimeout := time.Duration(s.cfg.Server.ResponseTimeoutSeconds) * time.Second

	// Provider hides the wire protocol (chat-completions vs Responses) behind one
	// streaming call, so the tool loop below is protocol-blind.
	provider := s.providerFor(modelServer)
	var toolsArg any
	if len(activeToolDefs) > 0 {
		toolsArg = activeToolDefs
	}

	// Single timeout context spanning all iterations.
	ctx, cancelResp := context.WithTimeout(r.Context(), responseTimeout)
	defer cancelResp()

	var tokenLog *os.File
	if s.cfg.Server.TokenLog {
		logPath := filepath.Join(s.cfg.Server.DataDir, "model_tokens.log")
		if f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644); err == nil {
			tokenLog = f
			defer tokenLog.Close()
			fmt.Fprintf(tokenLog, "\n=== conv=%d model=%s time=%s ===\n", convID, modelName, time.Now().Format(time.RFC3339))
		} else {
			log.Printf("token log: could not open %s: %v", logPath, err)
		}
	}

	flusher := w.(http.Flusher)

	// SSE is committed lazily on the first successful model response (the
	// provider's OnStart). This preserves the old behaviour: an unreachable model
	// yields a clean error and no orphaned user message, rather than a half-open
	// stream. persistErr captures a rare failure to persist the user message.
	var startTime time.Time
	committed := false
	var persistErr error
	commit := func() {
		if committed || persistErr != nil {
			return
		}
		userRow, err := s.store.CreateMessage(convID, "user", req.Content, nil, user.DisplayName, nil, nil, "")
		if err != nil {
			persistErr = err
			return
		}
		if len(req.AttachmentIDs) > 0 {
			if err := s.store.LinkAttachmentsToMessage(userRow.ID, convID, req.AttachmentIDs); err != nil {
				persistErr = err
				return
			}
		}
		if memoryCalls != "" {
			if err := s.persistMemoryAutoload(convID, usedCharacterID, assistantName, memoryCalls, memoryResult); err != nil {
				persistErr = err
				return
			}
		}
		committed = true
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
		startTime = time.Now()
		nameJSON, _ := json.Marshal(map[string]string{"name": assistantName})
		fmt.Fprintf(w, "data: %s\n\n", nameJSON)
		if memoryCalls != "" {
			// Show the loaded memories like any other tool round.
			callEvent, _ := json.Marshal(map[string]any{"tool_call": map[string]any{
				"id": memoryAutoloadCallID(convID), "name": "memory_list", "args": map[string]any{},
			}})
			resultEvent, _ := json.Marshal(map[string]any{"tool_result": map[string]any{
				"id": memoryAutoloadCallID(convID), "result": memoryResult,
			}})
			newTurnEvt, _ := json.Marshal(map[string]any{"new_turn": map[string]any{"name": assistantName}})
			fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: %s\n\n", callEvent, resultEvent, newTurnEvt)
		}
		flusher.Flush()
	}

	toolLoop := messageToolLoop{
		server:          s,
		ctx:             ctx,
		writer:          w,
		flusher:         flusher,
		provider:        provider,
		request:         llm.Request{Model: s.cfg.ProviderModelID(modelName), Tools: toolsArg, CacheKey: fmt.Sprintf("lemon-conv-%d", convID), ReasoningEffort: reasoningEffort},
		messages:        chatMsgs,
		wireLog:         tokenLog,
		onStart:         commit,
		committed:       func() bool { return committed },
		persistError:    func() error { return persistErr },
		conversationID:  convID,
		assistantName:   assistantName,
		characterID:     usedCharacterID,
		maxLoops:        s.cfg.Server.MaxToolLoops,
		responseStarted: &startTime,
		viewedImage:     viewedImage,
		replay:          replay,
		toolContext: ToolContext{
			ModelVision:    modelVision,
			ModelServer:    modelServer,
			FetchClient:    s.fetchClient,
			SearXNGURL:     s.cfg.SearXNG.URL,
			Timezone:       s.cfg.Server.Timezone,
			UserID:         user.ID,
			ConversationID: convID,
			MemoriesLoaded: memoriesLoaded,
			Store:          s.store,
			DataDir:        s.cfg.Server.DataDir,
			Hub:            s.hub,
		},
	}
	finalContent, finalReasoning, finalStats, ok := toolLoop.run()
	if !ok {
		return
	}

	if finalStats != nil {
		statsJSON, _ := json.Marshal(map[string]any{
			"stats": map[string]int64{
				"prompt_tokens":     finalStats.PromptTokens,
				"completion_tokens": finalStats.CompletionTokens,
				"cached_tokens":     finalStats.CachedTokens,
				"total_time_ms":     finalStats.TotalTimeMS,
			},
		})
		fmt.Fprintf(w, "data: %s\n\n", statsJSON)
		flusher.Flush()
	}

	// Persist completed assistant message and update conversation model/character.
	if finalContent != "" {
		prevUpdatedAt, parseErr := time.Parse(time.RFC3339, conv.UpdatedAt)
		if parseErr != nil {
			log.Printf("messages: conv %d: failed to parse updated_at %q: %v", convID, conv.UpdatedAt, parseErr)
		}
		meta := store.AssistantMeta{Reasoning: finalReasoning, Model: modelName, ResponseItems: encodeResponseItems(replay.providerID, toolLoop.finalResponseItems), ReasoningEffort: reasoningEffort}
		msg, err := s.store.CreateAssistantMessage(convID, finalContent, usedCharacterID, &assistantName, finalStats, nil, meta)
		if err2 := s.store.UpdateConversationAfterMessage(convID, usedModel, usedCharacterID); err2 != nil {
			log.Printf("messages: failed to update conversation %d after message: %v", convID, err2)
		}
		if convReasoning != conv.ReasoningEffort {
			if err2 := s.store.SetConversationReasoningEffort(convID, convReasoning); err2 != nil {
				log.Printf("messages: failed to set reasoning effort on conversation %d: %v", convID, err2)
			}
		}
		if time.Since(prevUpdatedAt) > 2*time.Minute {
			s.hub.BroadcastConversationListChanged(conv.UserID)
		}
		if err == nil {
			idJSON, _ := json.Marshal(map[string]int64{"message_id": msg.ID})
			fmt.Fprintf(w, "data: %s\n\n", idJSON)
			flusher.Flush()
		}

		s.triggerConversationTitle(conv, usedCharacter, history)
	}

	fmt.Fprintf(w, "data: [DONE]\n\n")
	flusher.Flush()
}

func (s *Server) handleGetMessageContext(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	convID, ok := pathID(w, r)
	if !ok {
		return
	}
	msgID, err := strconv.ParseInt(r.PathValue("msgId"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid message id")
		return
	}

	conv, err := s.store.GetConversation(convID, user.ID)
	if err != nil {
		writeError(w, http.StatusNotFound, "not found")
		return
	}

	allMsgs, err := s.store.ListMessages(convID)
	if err != nil {
		internalError(w, err)
		return
	}

	// Collect messages up to and including the target message.
	var history []store.Message
	for _, m := range allMsgs {
		history = append(history, m)
		if m.ID == msgID {
			break
		}
	}
	if len(history) == 0 || history[len(history)-1].ID != msgID {
		writeError(w, http.StatusNotFound, "message not found")
		return
	}

	var prefix []chatMsg
	modelName := ""
	if conv.Model != nil {
		modelName = *conv.Model
	}

	if conv.CharacterID != nil {
		var char *store.Character
		char, prefix = s.resolveCharacter(w, user, *conv.CharacterID, prefix)
		if char == nil {
			return
		}
		modelName = char.Model
	}

	imagesByMsg, err := s.uploadImagePartsByMessage(convID)
	if err != nil {
		internalError(w, err)
		return
	}
	var viewedImage func(int64) any
	if s.modelHasVision(modelName) {
		viewedImage = s.viewedImagePart(convID)
	}
	chatMsgs := buildChatMsgs(prefix, history, func(id int64) []any { return imagesByMsg[id] }, viewedImage)
	if chatMsgs == nil {
		chatMsgs = []chatMsg{}
	}
	s.reasoningReplayFor(modelName).applyAll(chatMsgs)

	// reasoning[i] is the stored thinking for messages[i] ("" when none).
	// Where it was sent, messages[i] also carries it as reasoning_content;
	// otherwise it is not part of the model input and the viewer can merge
	// it in for export.
	reasoning := make([]string, len(chatMsgs))
	for i, m := range chatMsgs {
		reasoning[i] = m.Reasoning
	}

	writeJSON(w, http.StatusOK, map[string]any{"messages": chatMsgs, "reasoning": reasoning, "reasoning_effort": history[len(history)-1].ReasoningEffort})
}

// modelFailureText is the user-facing reason a model request failed before any
// response streamed: the server's own message when it gave one, a plain
// explanation for an oversized request, else "model unreachable".
func modelFailureText(err error) string {
	var tooLarge *llm.RequestTooLargeError
	if errors.As(err, &tooLarge) {
		return fmt.Sprintf("the model server refused the request as too large (%s); images in the conversation are the usual cause, so try a new chat or fewer images", llm.FormatBytes(tooLarge.Bytes))
	}
	var se *llm.StatusError
	if errors.As(err, &se) {
		msg := se.Message()
		if r := []rune(msg); len(r) > 200 {
			msg = string(r[:200]) + "…"
		}
		if msg == "" {
			return fmt.Sprintf("model server returned HTTP %d", se.Status)
		}
		return fmt.Sprintf("model server returned HTTP %d: %s", se.Status, msg)
	}
	return "model unreachable"
}

func writeSSEError(w io.Writer, msg string) {
	errJSON, _ := json.Marshal(map[string]string{"error": msg})
	fmt.Fprintf(w, "data: %s\n\n", errJSON)
}

func (s *Server) handleFirstMessage(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	convID, ok := pathID(w, r)
	if !ok {
		return
	}
	conv, err := s.store.GetConversation(convID, user.ID)
	if err != nil {
		writeError(w, http.StatusNotFound, "not found")
		return
	}

	var req struct {
		CharacterID *int64 `json:"character_id"`
	}
	json.NewDecoder(r.Body).Decode(&req) // body is optional

	msgs, err := s.store.ListMessages(convID)
	if err != nil {
		internalError(w, err)
		return
	}
	if len(msgs) > 0 {
		writeError(w, http.StatusConflict, "conversation already has messages")
		return
	}

	charID := conv.CharacterID
	if req.CharacterID != nil {
		charID = req.CharacterID
	}
	if charID == nil {
		writeError(w, http.StatusBadRequest, "no character")
		return
	}

	char, err := s.store.GetCharacter(*charID)
	if err != nil {
		writeError(w, http.StatusNotFound, "character not found")
		return
	}
	if char.Visibility == "private" && char.CreatedBy != user.ID && !user.IsAdmin {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	if char.FirstMessage == nil {
		writeError(w, http.StatusUnprocessableEntity, "character has no first message")
		return
	}

	// If a character override was provided, update the conversation to use it.
	if req.CharacterID != nil {
		if err := s.store.UpdateConversationAfterMessage(convID, nil, charID); err != nil {
			internalError(w, err)
			return
		}
	}

	log.Printf("Sending first message conversation_id=%d user_id=%d", convID, user.ID)
	content := s.substituteVars(*char.FirstMessage, char, resolveUserName(user))
	msg, err := s.store.CreateMessage(convID, "assistant", content, charID, &char.Name, nil, nil, "")
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, msg)
}
