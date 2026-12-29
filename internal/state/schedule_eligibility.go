package state

import (
	"context"
	"fmt"
	"strings"
)

// ScheduleProbeSQLComment marks the combined single-session scheduler
// eligibility query. It is a stable literal prefix so SQL inspection and
// benchmark fault injection can target scheduler probes without matching actor
// inbox queries. Keep in sync with internal/agent scheduler tests/benchmarks.
const ScheduleProbeSQLComment = "/*schedule-elig*/"

// ScheduleEligibility is one session's admission-relevant state read in one SQL
// round trip (P2-1, ADR-0038). PendingItemIDs holds pending inbox item IDs in
// exact ListPendingItems order (ord, created_ms, id) without selecting or
// decoding item payloads. Item edit locks are deliberately not part of this
// snapshot: the caller checks InboxLocks.Held in memory when applying the
// result so locks acquired or released during the SQL read are never stale.
type ScheduleEligibility struct {
	MoveControl       bool
	CompactionControl bool
	InboxPaused       bool
	PendingItemIDs    []string
}

// buildScheduleEligibilityQuery returns the UNION ALL query and how many
// sessionID bind parameters it takes. SchemaVersion gates match
// HasSessionMoveControl (35) and HasPendingSessionCompactionControl (36) so
// stores below those schema versions never reference unavailable tables.
func buildScheduleEligibilityQuery(schemaVersion int64) (string, int) {
	const (
		moveBranch    = `SELECT 'move' AS kind, '' AS item_id, 0 AS flag, 0 AS ord, 0 AS ms FROM session_move_controls WHERE session_id = ?`
		compactBranch = `SELECT 'compact' AS kind, '' AS item_id, 0 AS flag, 0 AS ord, 0 AS ms FROM session_compaction_controls WHERE session_id = ? AND state = 'pending'`
		pausedBranch  = `SELECT 'paused' AS kind, '' AS item_id, inbox_paused AS flag, 0 AS ord, 0 AS ms FROM sessions WHERE id = ?`
		itemBranch    = `SELECT 'item' AS kind, id AS item_id, 0 AS flag, ord AS ord, created_ms AS ms FROM inbox_items WHERE session_id = ? AND state = 'pending'`
	)
	branches := make([]string, 0, 4)
	if schemaVersion >= moveControlSchemaVersion {
		branches = append(branches, moveBranch)
	}
	if schemaVersion >= compactionSchemaVersion {
		branches = append(branches, compactBranch)
	}
	branches = append(branches, pausedBranch, itemBranch)
	return ScheduleProbeSQLComment + " " + strings.Join(branches, " UNION ALL ") +
		" ORDER BY kind, ord, ms, item_id", len(branches)
}

// ReadScheduleEligibility reads one session's move-control presence,
// pending-compaction-control presence, inbox pause flag and pending inbox item
// IDs in ONE SQL statement on s.Read. It exists so the scheduler can run
// admission eligibility checks off its global loop without paying four to
// eight separate round trips per session per command.
//
// Zero-value and error conventions:
//   - A missing session returns MoveControl/CompactionControl/InboxPaused=false
//     and no PendingItemIDs, matching the legacy Has*/InboxPaused/ListPendingItems
//     methods on an unknown ID.
//   - SQL errors are returned wrapped to the caller (never silently treated as
//     a paused inbox or runnable queue inside state).
func (s *Store) ReadScheduleEligibility(ctx context.Context, sessionID string) (ScheduleEligibility, error) {
	var out ScheduleEligibility
	query, nArgs := buildScheduleEligibilityQuery(s.SchemaVersion)
	args := make([]any, nArgs)
	for i := range args {
		args[i] = sessionID
	}

	rows, err := s.Read.QueryContext(ctx, query, args...)
	if err != nil {
		return out, fmt.Errorf("state: read schedule eligibility: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var kind, itemID string
		var flag, ord, ms int64
		if err := rows.Scan(&kind, &itemID, &flag, &ord, &ms); err != nil {
			return ScheduleEligibility{}, fmt.Errorf("state: scan schedule eligibility: %w", err)
		}
		switch kind {
		case "move":
			out.MoveControl = true
		case "compact":
			out.CompactionControl = true
		case "paused":
			out.InboxPaused = flag != 0
		case "item":
			out.PendingItemIDs = append(out.PendingItemIDs, itemID)
		}
	}
	if err := rows.Err(); err != nil {
		return ScheduleEligibility{}, fmt.Errorf("state: iterate schedule eligibility: %w", err)
	}
	return out, nil
}
