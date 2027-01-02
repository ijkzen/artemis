package state

import (
	"context"
	"fmt"

	"github.com/ijkzen/artemis/protocol"
)

// PromptPredictionMessage is one bounded recent message row for next-prompt
// prediction: plain text capped by SQL length and its creation notice. It
// never carries attachments, reasoning, or usage.
type PromptPredictionMessage struct {
	ID     string
	Role   protocol.MessageRole
	Text   string
	Notice string
}

// ListPromptPredictionMessages returns up to limit most recent complete,
// non-empty user and assistant messages (excluding automation-sourced rows)
// in oldest-first order, each paired with its message.created notice in one
// bounded read. Unlike ListMessages it never materializes the whole session
// (ADR-0020).
func (s *Store) ListPromptPredictionMessages(ctx context.Context, sessionID string, limit int) ([]PromptPredictionMessage, error) {
	if limit <= 0 {
		limit = 160
	}
	// 8000 runes per user/assistant message bound keeps one huge paste from
	// unbounding memory while the context builder's total budget is far smaller.
	const maxRowChars = 8000
	rows, err := s.Read.QueryContext(ctx, `
		SELECT m.id, m.role, substr(m.text, 1, ?), COALESCE((
			SELECT json_extract(e.data_json, '$.notice')
			FROM events e
			WHERE e.session_id = m.session_id AND e.type = ?
			  AND json_extract(e.data_json, '$.messageID') = m.id
			LIMIT 1
		), '')
		FROM messages m
		WHERE m.session_id = ? AND m.role IN (?, ?) AND m.status = ?
		  AND COALESCE(m.source, '') NOT LIKE 'automation:%'
		  AND trim(m.text) != ''
		ORDER BY m.created_ms DESC, m.id DESC
		LIMIT ?`,
		maxRowChars, protocol.EventMessageCreated, sessionID,
		protocol.MessageRoleUser, protocol.MessageRoleAssistant, protocol.MessageStatusComplete, limit)
	if err != nil {
		return nil, fmt.Errorf("state: list prompt prediction messages: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []PromptPredictionMessage
	for rows.Next() {
		var m PromptPredictionMessage
		if err := rows.Scan(&m.ID, &m.Role, &m.Text, &m.Notice); err != nil {
			return nil, fmt.Errorf("state: scan prompt prediction message: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: read prompt prediction messages: %w", err)
	}
	// Reverse DESC selection into chronological order.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}
