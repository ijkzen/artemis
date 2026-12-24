package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// executionClaimSchemaVersion is the migration that created
// session_execution_claims.
const executionClaimSchemaVersion = 33

// SuspendedClaim is a durable execution claim on a session. A non-empty
// ParentID marks a child session whose claim is retained and resumed only
// when backed by a recoverable running background subagent job.
type SuspendedClaim struct {
	SessionID      string
	WorkspaceID    string
	ParentID       string
	ClaimedMs      int64
	ResumeAttempts int64
}

// HasExclusiveLock reports whether this store still holds the state
// directory's single-instance lock. Recovery sweeps require it so a second
// process sharing the database never resumes another server's claims.
func (s *Store) HasExclusiveLock() bool {
	return s.lock != nil && s.lock.Held()
}

func claimExecutionTx(ctx context.Context, tx *sql.Tx, sessionID string) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO session_execution_claims (session_id, claimed_ms, resume_attempts)
		VALUES (?, ?, 0)
		ON CONFLICT(session_id) DO NOTHING`,
		sessionID, nowMs())
	if err != nil {
		return fmt.Errorf("state: claim execution: %w", err)
	}
	return nil
}

func releaseExecutionClaimTx(ctx context.Context, tx *sql.Tx, sessionID string) error {
	_, err := tx.ExecContext(ctx,
		`DELETE FROM session_execution_claims WHERE session_id = ?`, sessionID)
	if err != nil {
		return fmt.Errorf("state: release execution claim: %w", err)
	}
	return nil
}

// ExecutionClaim returns the session's current execution claim, or ErrNotFound
// when the session holds none.
func (s *Store) ExecutionClaim(ctx context.Context, sessionID string) (*SuspendedClaim, error) {
	if s.SchemaVersion < executionClaimSchemaVersion {
		return nil, fmt.Errorf("%w: execution claim for %s", ErrNotFound, sessionID)
	}
	claim, err := scanClaim(s.Read.QueryRowContext(ctx, claimSelect+` WHERE c.session_id = ?`, sessionID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: execution claim for %s", ErrNotFound, sessionID)
	}
	if err != nil {
		return nil, err
	}
	return &claim, nil
}

const claimSelect = `
	SELECT c.session_id, s.workspace_id, COALESCE(s.parent_id, ''), c.claimed_ms, c.resume_attempts
	FROM session_execution_claims c JOIN sessions s ON s.id = c.session_id`

func scanClaim(row *sql.Row) (SuspendedClaim, error) {
	var claim SuspendedClaim
	err := row.Scan(&claim.SessionID, &claim.WorkspaceID, &claim.ParentID, &claim.ClaimedMs, &claim.ResumeAttempts)
	return claim, err
}

// SuspendedRootClaims returns every root session holding an execution claim,
// ordered by first claim time and session ID. Child sessions are excluded:
// their claims resume only through recoverable background subagent jobs, not
// as standalone root turns.
func (s *Store) SuspendedRootClaims(ctx context.Context) ([]SuspendedClaim, error) {
	if s.SchemaVersion < executionClaimSchemaVersion {
		return nil, nil
	}
	rows, err := s.Read.QueryContext(ctx, claimSelect+`
		WHERE s.parent_id IS NULL ORDER BY c.claimed_ms, c.session_id`)
	if err != nil {
		return nil, fmt.Errorf("state: list suspended claims: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var claims []SuspendedClaim
	for rows.Next() {
		var claim SuspendedClaim
		if err := rows.Scan(&claim.SessionID, &claim.WorkspaceID, &claim.ParentID,
			&claim.ClaimedMs, &claim.ResumeAttempts); err != nil {
			return nil, fmt.Errorf("state: scan suspended claim: %w", err)
		}
		claims = append(claims, claim)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: list suspended claims: %w", err)
	}
	return claims, nil
}

// ReleaseChildExecutionClaims drops claims on child sessions (sessions with a
// parent), except those named in keepChildIDs — the child sessions backed by a
// recoverable running background subagent job. It returns how many claims
// were released.
func (s *Store) ReleaseChildExecutionClaims(ctx context.Context, keepChildIDs ...string) (int64, error) {
	if s.SchemaVersion < executionClaimSchemaVersion {
		return 0, nil
	}
	query := `
		DELETE FROM session_execution_claims
		WHERE session_id IN (SELECT id FROM sessions WHERE parent_id IS NOT NULL)`
	args := make([]any, 0, len(keepChildIDs))
	if len(keepChildIDs) > 0 {
		query += ` AND session_id NOT IN (` + strings.TrimSuffix(strings.Repeat("?, ", len(keepChildIDs)), ", ") + `)`
		for _, id := range keepChildIDs {
			args = append(args, id)
		}
	}
	var released int64
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		result, err := w.tx.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		released, err = result.RowsAffected()
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("state: release child execution claims: %w", err)
	}
	return released, nil
}

// ReleaseExecutionClaim releases a session's execution claim and resets its
// resume counter without appending an event. It is idempotent.
func (s *Store) ReleaseExecutionClaim(ctx context.Context, sessionID string) error {
	_, err := s.appendBatch(ctx, sessionID, false, true)
	return err
}

// CountExecutionResume durably increments and returns a claimed session's
// resume counter. The update only matches an existing claim row, so a session
// whose claim was released between listing and counting returns ErrNotFound
// instead of being resurrected.
func (s *Store) CountExecutionResume(ctx context.Context, sessionID string) (int64, error) {
	var attempts int64
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		return w.tx.QueryRowContext(ctx, `
			UPDATE session_execution_claims SET resume_attempts = resume_attempts + 1
			WHERE session_id = ? RETURNING resume_attempts`, sessionID,
		).Scan(&attempts)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("%w: execution claim for %s", ErrNotFound, sessionID)
	}
	if err != nil {
		return 0, fmt.Errorf("state: count execution resume: %w", err)
	}
	return attempts, nil
}
