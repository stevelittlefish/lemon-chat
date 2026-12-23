package store

type Message struct {
	ID               int64   `json:"id"`
	ConversationID   int64   `json:"conversation_id"`
	Role             string  `json:"role"`
	Content          string  `json:"content"`
	Name             *string `json:"name"`
	CharacterID      *int64  `json:"character_id,omitempty"`
	CreatedAt        string  `json:"created_at"`
	PromptTokens     *int64  `json:"prompt_tokens,omitempty"`
	CompletionTokens *int64  `json:"completion_tokens,omitempty"`
	CachedTokens     *int64  `json:"cached_tokens,omitempty"`
	TotalTimeMS      *int64  `json:"total_time_ms,omitempty"`
	// Tool call support: ToolCalls is set on assistant messages that triggered tool calls (raw JSON array).
	// ToolCallID is set on tool-result messages (role="tool").
	ToolCalls  *string `json:"tool_calls,omitempty"`
	ToolCallID string  `json:"tool_call_id,omitempty"`
	// Reasoning is the model's thinking for an assistant turn. It is shown in
	// the chat, and sent back to the model that wrote it when that model
	// preserves reasoning (chat-completions servers only).
	Reasoning string `json:"reasoning,omitempty"`
	// Model is the configured model name that wrote an assistant turn (nil for
	// rows from before it was recorded, user/tool rows and imports).
	Model *string `json:"model,omitempty"`
	// ResponseItems is the complete output of a Responses API call, as JSON
	// {"provider_model": "...", "items": [...]}, replayed verbatim (including
	// encrypted reasoning) to the same provider model. Empty otherwise.
	ResponseItems string `json:"-"`
	// ReasoningEffort is the reasoning level an assistant turn was generated
	// with; '' when none was sent.
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

// AssistantMeta is what an assistant turn stores besides its content.
type AssistantMeta struct {
	Reasoning     string
	Model         string // configured model name; "" stores NULL
	ResponseItems string
	// ReasoningEffort is the level sent with the request; "" when none was.
	ReasoningEffort string
}

type MessageStats struct {
	PromptTokens     int64
	CompletionTokens int64
	CachedTokens     int64
	TotalTimeMS      int64
}

func (s *Store) ListMessages(conversationID int64) ([]Message, error) {
	rows, err := s.db.Query(
		`SELECT id, conversation_id, role, content, name, character_id, created_at,
		        prompt_tokens, completion_tokens, cached_tokens, total_time_ms, tool_calls, tool_call_id, reasoning,
		        model, response_items, reasoning_effort
		 FROM message WHERE conversation_id = ? ORDER BY created_at ASC, id ASC`,
		conversationID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var msgs []Message
	for rows.Next() {
		var m Message
		var toolCallID *string
		if err := rows.Scan(&m.ID, &m.ConversationID, &m.Role, &m.Content, &m.Name, &m.CharacterID, &m.CreatedAt,
			&m.PromptTokens, &m.CompletionTokens, &m.CachedTokens, &m.TotalTimeMS, &m.ToolCalls, &toolCallID, &m.Reasoning,
			&m.Model, &m.ResponseItems, &m.ReasoningEffort); err != nil {
			return nil, err
		}
		if toolCallID != nil {
			m.ToolCallID = *toolCallID
		}
		msgs = append(msgs, m)
	}
	return msgs, rows.Err()
}

func (s *Store) CreateMessage(conversationID int64, role, content string, characterID *int64, assistantName *string, stats *MessageStats, toolCalls *string, toolCallID string) (*Message, error) {
	return s.createMessage(conversationID, role, content, characterID, assistantName, stats, toolCalls, toolCallID, AssistantMeta{})
}

// CreateAssistantMessage stores an assistant turn with its reasoning, the
// model that wrote it and (on Responses servers) its raw response items.
func (s *Store) CreateAssistantMessage(conversationID int64, content string, characterID *int64, assistantName *string, stats *MessageStats, toolCalls *string, meta AssistantMeta) (*Message, error) {
	return s.createMessage(conversationID, "assistant", content, characterID, assistantName, stats, toolCalls, "", meta)
}

func (s *Store) createMessage(conversationID int64, role, content string, characterID *int64, assistantName *string, stats *MessageStats, toolCalls *string, toolCallID string, meta AssistantMeta) (*Message, error) {
	t := now()
	var promptTokens, completionTokens, cachedTokens, totalTimeMS *int64
	if stats != nil {
		promptTokens = &stats.PromptTokens
		completionTokens = &stats.CompletionTokens
		cachedTokens = &stats.CachedTokens
		totalTimeMS = &stats.TotalTimeMS
	}
	var tcID *string
	if toolCallID != "" {
		tcID = &toolCallID
	}
	var model *string
	if meta.Model != "" {
		model = &meta.Model
	}
	res, err := s.db.Exec(
		`INSERT INTO message (conversation_id, role, content, character_id, name, created_at,
		                      prompt_tokens, completion_tokens, cached_tokens, total_time_ms, tool_calls, tool_call_id, reasoning,
		                      model, response_items, reasoning_effort)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		conversationID, role, content, characterID, assistantName, t,
		promptTokens, completionTokens, cachedTokens, totalTimeMS, toolCalls, tcID, meta.Reasoning,
		model, meta.ResponseItems, meta.ReasoningEffort,
	)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &Message{
		ID: id, ConversationID: conversationID, Role: role, Content: content,
		CharacterID: characterID, Name: assistantName, CreatedAt: t,
		PromptTokens: promptTokens, CompletionTokens: completionTokens, CachedTokens: cachedTokens, TotalTimeMS: totalTimeMS,
		ToolCalls: toolCalls, ToolCallID: toolCallID, Reasoning: meta.Reasoning,
		Model: model, ResponseItems: meta.ResponseItems,
	}, nil
}
