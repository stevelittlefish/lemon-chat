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
	// the chat but must never be sent back to the model (buildChatMsgs ignores it).
	Reasoning string `json:"reasoning,omitempty"`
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
		        prompt_tokens, completion_tokens, cached_tokens, total_time_ms, tool_calls, tool_call_id, reasoning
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
			&m.PromptTokens, &m.CompletionTokens, &m.CachedTokens, &m.TotalTimeMS, &m.ToolCalls, &toolCallID, &m.Reasoning); err != nil {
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
	return s.CreateMessageWithReasoning(conversationID, role, content, characterID, assistantName, stats, toolCalls, toolCallID, "")
}

// CreateMessageWithReasoning is CreateMessage for an assistant turn that also
// carries the model's reasoning text (stored for display, never replayed).
func (s *Store) CreateMessageWithReasoning(conversationID int64, role, content string, characterID *int64, assistantName *string, stats *MessageStats, toolCalls *string, toolCallID, reasoning string) (*Message, error) {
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
	res, err := s.db.Exec(
		`INSERT INTO message (conversation_id, role, content, character_id, name, created_at,
		                      prompt_tokens, completion_tokens, cached_tokens, total_time_ms, tool_calls, tool_call_id, reasoning)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		conversationID, role, content, characterID, assistantName, t,
		promptTokens, completionTokens, cachedTokens, totalTimeMS, toolCalls, tcID, reasoning,
	)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &Message{
		ID: id, ConversationID: conversationID, Role: role, Content: content,
		CharacterID: characterID, Name: assistantName, CreatedAt: t,
		PromptTokens: promptTokens, CompletionTokens: completionTokens, CachedTokens: cachedTokens, TotalTimeMS: totalTimeMS,
		ToolCalls: toolCalls, ToolCallID: toolCallID, Reasoning: reasoning,
	}, nil
}
