package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Unread is organizational shell state, not a session fact. It lives in its
// own table, outside the event log, so a fork, historical revert replay, or import never
// replays it and a deleted session drops it by cascade. A row present is
// unread and its `unread_at` is the marker that made the session unread; no
// row is read. Every write moves the marker forward — a stale signal never
// pulls it backward — and every clear deletes the row, so the same session
// never resurrects a stale marker. A change reaches every client through the
// transient session.unread.changed broadcast; the publisher is the daemon
// handler, which knows the session's workspace and returns the updated
// session.

// unreadAtOf reads one session's unread marker through q, 0 when it is read.
func unreadAtOf(ctx context.Context, q queryRower, sessionID string) (int64, error) {
	var unread int64
	err := q.QueryRowContext(ctx,
		`SELECT unread_at FROM session_unread WHERE session_id = ?`, sessionID,
	).Scan(&unread)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("state: read unread marker: %w", err)
	}
	return unread, nil
}

// requireSession reports whether the session exists, wrapping ErrNotFound
// when it does not.
func (s *Store) requireSession(ctx context.Context, sessionID string) error {
	var one int64
	err := s.Read.QueryRowContext(ctx,
		`SELECT 1 FROM sessions WHERE id = ?`, sessionID).Scan(&one)
	if err != nil {
		return fmt.Errorf("%w: session %s", ErrNotFound, sessionID)
	}
	return nil
}

// MarkSessionUnread writes the session's unread marker and returns the
// marker stored. An at of zero uses the current time; the stored marker never
// moves backward.
func (s *Store) MarkSessionUnread(ctx context.Context, sessionID string, at int64) (int64, error) {
	if err := s.requireSession(ctx, sessionID); err != nil {
		return 0, err
	}
	if at <= 0 {
		at = time.Now().UnixMilli()
	}
	marker := int64(0)
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		current, err := unreadAtOf(ctx, w.tx, sessionID)
		if err != nil {
			return err
		}
		marker = max(at, current+1)
		_, err = w.tx.ExecContext(ctx, `
			INSERT INTO session_unread (session_id, unread_at)
			VALUES (?, ?)
			ON CONFLICT(session_id) DO UPDATE SET unread_at = excluded.unread_at`,
			sessionID, marker)
		if err != nil {
			return fmt.Errorf("state: write unread marker: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return marker, nil
}

// MarkSessionRead clears the session's unread marker by deleting its row and
// reports whether a marker was cleared. A positive expectedUnreadAt is a
// compare-and-clear: the clear lands only while the stored marker still
// equals it, so a clear that races a newer unread signal is a no-op.
func (s *Store) MarkSessionRead(ctx context.Context, sessionID string, expectedUnreadAt int64) (bool, error) {
	if err := s.requireSession(ctx, sessionID); err != nil {
		return false, err
	}
	cleared := false
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		query := `DELETE FROM session_unread WHERE session_id = ?`
		args := []any{sessionID}
		if expectedUnreadAt > 0 {
			query += ` AND unread_at = ?`
			args = append(args, expectedUnreadAt)
		}
		result, err := w.tx.ExecContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("state: clear unread marker: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("state: read clear result: %w", err)
		}
		cleared = affected > 0
		return nil
	})
	if err != nil {
		return false, err
	}
	return cleared, nil
}
