package state

import (
	"context"
	"fmt"

	"github.com/ijkzen/artemis/protocol"
)

// DescendantSessionIDs returns every session below sessionID in the session
// tree, deepest first. It returns an empty slice for a leaf. A parent link is
// written once at creation and never changes, so the walk terminates; only a
// hand-corrupted cycle would reach SQLite's recursion limit and fail the
// query.
func (s *Store) DescendantSessionIDs(ctx context.Context, sessionID string) ([]string, error) {
	rows, err := s.Read.QueryContext(ctx, `
		WITH RECURSIVE tree(id, depth) AS (
			SELECT id, depth FROM sessions WHERE parent_id = ?
			UNION ALL
			SELECT child.id, child.depth FROM sessions child JOIN tree ON child.parent_id = tree.id
		)
		SELECT id FROM tree ORDER BY depth DESC, id`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("state: list descendants: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("state: read descendant: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: list descendants: %w", err)
	}
	return ids, nil
}

// ActiveChildCount returns how many child sessions of parentID are still
// active: running an execution or holding an unconsumed inbox item. A
// completed child no longer counts, so one parent may spawn four at a time and
// more over its lifetime.
func (s *Store) ActiveChildCount(ctx context.Context, parentID string) (int, error) {
	var count int
	err := s.Read.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sessions child
		WHERE child.parent_id = ?
		  AND (child.status = 'busy' OR EXISTS (
			SELECT 1 FROM inbox_items item
			WHERE item.session_id = child.id AND item.state != 'consumed'
		  ))`, parentID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("state: count active children: %w", err)
	}
	return count, nil
}

// SubagentActivity is one direct child session's activity row for its
// parent's durable activity capsule: the child's latest execution state and
// timing, filtered by the parent's last real user prompt so a dismissed
// batch never reappears after a restart.
type SubagentActivity struct {
	ChildSessionID string
	Title          string
	Status         string // running, completed, failed, stopped
	StartedMs      int64
	EndedMs        int64
}

// SubagentActivity returns one parent session's direct child sessions that
// belong in the current activity batch: every running child, and every
// child whose latest execution ended after the parent's newest real user
// prompt. The read is durable, so a restarted client or server restores the
// same rows the live projection showed.
func (s *Store) SubagentActivity(ctx context.Context, parentID string) ([]SubagentActivity, error) {
	rows, err := s.Read.QueryContext(ctx, `
		SELECT child.id, child.title, child.status, child.created_ms, child.updated_ms,
		       COALESCE(exec.status, ''), COALESCE(exec.started_ms, 0), COALESCE(exec.ended_ms, 0)
		FROM sessions child
		LEFT JOIN executions exec ON exec.id = (
			SELECT id FROM executions
			WHERE session_id = child.id
			ORDER BY started_ms DESC, id DESC LIMIT 1
		)
		WHERE child.parent_id = ?
		ORDER BY COALESCE(exec.started_ms, child.created_ms), child.id`, parentID)
	if err != nil {
		return nil, fmt.Errorf("state: list child activity: %w", err)
	}
	defer func() { _ = rows.Close() }()

	type childRow struct {
		id, title, sessionStatus string
		createdMs, updatedMs     int64
		execStatus               string
		startedMs, endedMs       int64
	}
	var children []childRow
	for rows.Next() {
		var row childRow
		if err := rows.Scan(&row.id, &row.title, &row.sessionStatus, &row.createdMs, &row.updatedMs,
			&row.execStatus, &row.startedMs, &row.endedMs); err != nil {
			return nil, fmt.Errorf("state: read child activity: %w", err)
		}
		children = append(children, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: list child activity: %w", err)
	}

	var lastPrompt int64
	if err := s.Read.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(created_ms), 0) FROM events
		WHERE session_id = ? AND type = 'inbox.enqueued'
		  AND COALESCE(json_extract(data_json, '$.sourceType'), '') NOT IN ('job', 'subagent')`,
		parentID).Scan(&lastPrompt); err != nil {
		return nil, fmt.Errorf("state: read last user prompt: %w", err)
	}

	out := make([]SubagentActivity, 0, len(children))
	for _, row := range children {
		item := SubagentActivity{ChildSessionID: row.id, Title: row.title}
		switch {
		case row.sessionStatus == StatusBusy || row.execStatus == string(protocol.ExecutionStatusRunning):
			item.Status = "running"
			if row.startedMs > 0 {
				item.StartedMs = row.startedMs
			} else if row.updatedMs > 0 {
				item.StartedMs = row.updatedMs
			} else {
				item.StartedMs = row.createdMs
			}
		case row.execStatus != "" && row.endedMs > lastPrompt:
			switch protocol.ExecutionStatus(row.execStatus) {
			case protocol.ExecutionStatusSucceeded:
				item.Status = "completed"
			case protocol.ExecutionStatusFailed:
				item.Status = "failed"
			default:
				item.Status = "stopped"
			}
			item.StartedMs = row.startedMs
			item.EndedMs = row.endedMs
		default:
			continue
		}
		out = append(out, item)
	}
	return out, nil
}
