package state

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// writeTx is one write transaction together with the events appended in it.
type writeTx struct {
	tx      *sql.Tx
	pending []Event
}

// write runs fn in one BEGIN IMMEDIATE transaction on the writer pool,
// commits when fn returns nil, and then publishes the appended events. An
// error rolls everything back and publishes nothing. Writes are serialized
// per store: a second writer waits until the first has committed and
// published, so subscribers observe events in sequence order.
func (s *Store) write(ctx context.Context, fn func(ctx context.Context, w *writeTx) error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("state: begin write: %w", err)
	}
	w := &writeTx{tx: tx}
	if err := fn(ctx, w); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("state: commit: %w", err)
	}
	s.broker.publish(w.pending)
	return nil
}

// queryRower is satisfied by both *sql.DB and *sql.Tx.
type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// queryContextRower is satisfied by both *sql.DB and *sql.Tx for multi-row reads.
type queryContextRower interface {
	queryRower
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func nowMs() int64 {
	return time.Now().UnixMilli()
}
