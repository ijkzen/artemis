package state

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/ijkzen/artemis/protocol"
)

// ActiveInstructionPaths returns the instruction file paths recorded in the
// metadata of synthetic user messages that are still inside the session's
// active model context. Messages summarized away by the newest compaction do
// not count, so a later read may inject them again. A compaction whose kept
// boundary message is missing from the projection falls back to the full
// projected conversation, matching model request rebuilding.
func (s *Store) ActiveInstructionPaths(ctx context.Context, sessionID string) (map[string]bool, error) {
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
		  AND m.role = 'user'
		  AND m.status = 'complete'
		  AND json_extract(e.data_json, '$.messageID') = m.id
		  AND json_extract(e.data_json, '$.notice') = ?
		  AND (
		      NOT EXISTS (SELECT 1 FROM boundary)
		      OR m.created_ms > (SELECT created_ms FROM boundary)
		      OR (m.created_ms = (SELECT created_ms FROM boundary) AND m.id >= (SELECT id FROM boundary))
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
