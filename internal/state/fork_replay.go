package state

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/ijkzen/artemis/protocol"
)

// Historical read-only replay for session.forked origin events recorded by
// older builds or carried by import archives. Artemis no longer creates forks:
// nothing in the server, SDK, or clients emits this event. Keeping the
// projector lets existing event logs, projection rebuilds, and imports replay
// without unknown-event failures (mirroring session.revert.* compatibility).

// historicalForkReplayProjections registers session.forked, the first event of a forked
// session. Like session.created it creates its session row before the event
// row is written.
var historicalForkReplayProjections = map[eventKey]projection{
	{protocol.EventSessionForked, protocol.EventVersion1}: {origin: true, apply: projectSessionForked},
}

func init() {
	for key, p := range historicalForkReplayProjections {
		projections[key] = p
	}
}

// projectSessionForked replays a historical session.forked origin row only.
func projectSessionForked(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	forked := data.(*protocol.SessionForkedData)
	agentID := forked.AgentID
	if agentID == "" {
		agentID = protocol.DefaultAgentID
	}
	e.WorkspaceID = forked.WorkspaceID
	_, err = tx.ExecContext(ctx, `
		INSERT INTO sessions (id, workspace_id, directory, title, agent_id, depth,
		                      status, next_event_seq, created_ms, updated_ms)
		VALUES (?, ?, ?, ?, ?, 0, ?, ?, ?, ?)`,
		e.SessionID, forked.WorkspaceID, forked.Directory, forked.Title, agentID,
		StatusIdle, e.Seq+1, e.CreatedMs, e.CreatedMs)
	if err != nil {
		return fmt.Errorf("create forked session row: %w", err)
	}
	return nil
}
