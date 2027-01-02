package state

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/ijkzen/artemis/protocol"
)

// ActiveInstructionPaths returns the instruction file paths recorded in the
// metadata of synthetic user messages still replayed as structured messages
// after the newest completed checkpoint's covered boundary. Serialized
// recent-context entries are part of the checkpoint user message rather than
// standalone structured messages, so only message creation events after the
// checkpoint's through_seq (or legacy start_seq) count.
func (s *Store) ActiveInstructionPaths(ctx context.Context, sessionID string) (map[string]bool, error) {
	if s.SchemaVersion < compactionSchemaVersion {
		return s.activeInstructionPathsLegacy(ctx, sessionID)
	}
	rows, err := s.Read.QueryContext(ctx, `
		WITH boundary AS (
			SELECT CASE WHEN mode = 'checkpoint' AND through_seq > 0 THEN through_seq ELSE start_seq END AS start_seq
			FROM compactions
			WHERE session_id = ? AND status = 'completed'
			ORDER BY start_seq DESC, created_ms DESC, id DESC
			LIMIT 1
		)
		SELECT e.data_json
		FROM messages m
		JOIN events e ON e.session_id = m.session_id AND e.type = ? AND e.version = ?
		WHERE m.session_id = ?
		  AND m.role = 'user'
		  AND m.status = 'complete'
		  AND json_extract(e.data_json, '$.messageID') = m.id
		  AND json_extract(e.data_json, '$.notice') = ?
		  AND (
		      NOT EXISTS (SELECT 1 FROM boundary)
		      OR e.seq > (SELECT start_seq FROM boundary)
		  )`,
		sessionID,
		protocol.EventMessageCreated, protocol.EventVersion1,
		sessionID, protocol.MessageNoticeSynthetic,
	)
	if err != nil {
		return nil, fmt.Errorf("state: query active instruction messages: %w", err)
	}
	defer func() { _ = rows.Close() }()

	paths := make(map[string]bool)
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("state: scan active instruction message: %w", err)
		}
		var created protocol.MessageCreatedData
		if err := json.Unmarshal([]byte(raw), &created); err != nil {
			continue
		}
		var metadata struct {
			Instruction struct {
				Paths []string `json:"paths"`
			} `json:"instruction"`
		}
		if len(created.Metadata) == 0 || json.Unmarshal(created.Metadata, &metadata) != nil {
			continue
		}
		for _, path := range metadata.Instruction.Paths {
			if path != "" {
				paths[path] = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: iterate active instruction messages: %w", err)
	}
	return paths, nil
}

func (s *Store) activeInstructionPathsLegacy(ctx context.Context, sessionID string) (map[string]bool, error) {
	rows, err := s.Read.QueryContext(ctx, `
		WITH boundary AS (
			SELECT b.created_ms AS created_ms, b.id AS id
			FROM compactions c
			JOIN messages b ON b.session_id = c.session_id AND b.id = c.first_kept_message_id
			WHERE c.session_id = ?
			ORDER BY c.created_ms DESC, c.id DESC
			LIMIT 1
		)
		SELECT e.data_json
		FROM messages m
		JOIN events e ON e.session_id = m.session_id AND e.type = ? AND e.version = ?
		WHERE m.session_id = ?
		  AND m.role = 'user' AND m.status = 'complete'
		  AND json_extract(e.data_json, '$.messageID') = m.id
		  AND json_extract(e.data_json, '$.notice') = ?
		  AND (NOT EXISTS (SELECT 1 FROM boundary)
		       OR m.created_ms > (SELECT created_ms FROM boundary)
		       OR (m.created_ms = (SELECT created_ms FROM boundary) AND m.id >= (SELECT id FROM boundary)))`,
		sessionID, protocol.EventMessageCreated, protocol.EventVersion1,
		sessionID, protocol.MessageNoticeSynthetic)
	if err != nil {
		return nil, fmt.Errorf("state: query legacy active instruction messages: %w", err)
	}
	defer func() { _ = rows.Close() }()
	paths := make(map[string]bool)
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var created protocol.MessageCreatedData
		if json.Unmarshal([]byte(raw), &created) != nil || len(created.Metadata) == 0 {
			continue
		}
		var metadata struct {
			Instruction struct {
				Paths []string `json:"paths"`
			} `json:"instruction"`
		}
		if json.Unmarshal(created.Metadata, &metadata) != nil {
			continue
		}
		for _, path := range metadata.Instruction.Paths {
			if path != "" {
				paths[path] = true
			}
		}
	}
	return paths, rows.Err()
}

// MessageCreationSeqs maps message IDs to the sequence of their opening
// durable event (message.created for users, message.started for assistants).
func (s *Store) MessageCreationSeqs(ctx context.Context, sessionID string) (map[string]int64, error) {
	return messageCreationSeqs(ctx, s.Read, sessionID, 0)
}

func messageCreationSeqs(ctx context.Context, q queryContexter, sessionID string, afterSeq int64) (map[string]int64, error) {
	query := `
		SELECT json_extract(data_json, '$.messageID') AS id, MIN(seq)
		FROM events
		WHERE session_id = ? AND type IN (?, ?)`
	args := []any{sessionID, protocol.EventMessageCreated, protocol.EventMessageStarted}
	if afterSeq > 0 {
		query += ` AND seq > ?`
		args = append(args, afterSeq)
	}
	query += ` GROUP BY json_extract(data_json, '$.messageID')`
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("state: read message creation sequences: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]int64)
	for rows.Next() {
		var id string
		var seq int64
		if err := rows.Scan(&id, &seq); err != nil {
			return nil, err
		}
		if id != "" {
			out[id] = seq
		}
	}
	return out, rows.Err()
}

// MessageNotices maps message IDs to their creation notice (synthetic, restart,
// or empty for ordinary user prompts).
func (s *Store) MessageNotices(ctx context.Context, sessionID string) (map[string]string, error) {
	return messageNotices(ctx, s.Read, sessionID, 0)
}

func messageNotices(ctx context.Context, q queryContexter, sessionID string, afterSeq int64) (map[string]string, error) {
	query := `
		SELECT json_extract(data_json, '$.messageID'), COALESCE(json_extract(data_json, '$.notice'), '')
		FROM events WHERE session_id = ? AND type = ?`
	args := []any{sessionID, protocol.EventMessageCreated}
	if afterSeq > 0 {
		query += ` AND seq > ?`
		args = append(args, afterSeq)
	}
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("state: read message notices: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]string)
	for rows.Next() {
		var id, notice string
		if err := rows.Scan(&id, &notice); err != nil {
			return nil, err
		}
		if id != "" {
			out[id] = notice
		}
	}
	return out, rows.Err()
}

// attachMessageNotices fills Notice, Description, and Metadata on the loaded
// sync window's messages from their durable creation events up to watermark.
func attachMessageNotices(ctx context.Context, q queryContexter, sessionID string, watermark int64, messages []Message) error {
	if len(messages) == 0 {
		return nil
	}
	rows, err := q.QueryContext(ctx, `
		SELECT json_extract(data_json, '$.messageID'),
		       COALESCE(json_extract(data_json, '$.notice'), ''),
		       COALESCE(json_extract(data_json, '$.description'), ''),
		       COALESCE(json_extract(data_json, '$.metadata'), '')
		FROM events
		WHERE session_id = ? AND type = ? AND seq <= ?
		  AND COALESCE(json_extract(data_json, '$.notice'), '') != ''`,
		sessionID, protocol.EventMessageCreated, watermark)
	if err != nil {
		return fmt.Errorf("state: read sync message notices: %w", err)
	}
	defer func() { _ = rows.Close() }()
	byID := make(map[string]*Message, len(messages))
	for i := range messages {
		byID[messages[i].ID] = &messages[i]
	}
	for rows.Next() {
		var id, notice, description, metadata string
		if err := rows.Scan(&id, &notice, &description, &metadata); err != nil {
			return err
		}
		if m, ok := byID[id]; ok {
			m.Notice = notice
			m.Description = description
			if metadata != "" {
				m.Metadata = json.RawMessage(metadata)
			}
		}
	}
	return rows.Err()
}
