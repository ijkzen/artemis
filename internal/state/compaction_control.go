package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ijkzen/artemis/protocol"
)

// SessionCompactionControl is a durable manual compaction request. Its ID is
// also the ID of the compaction row opened when execution begins. Rows move
// pending -> running -> completed/failed, so a crash can never execute a
// running compaction a second time.
type SessionCompactionControl struct {
	ID           string
	SessionID    string
	State        string
	CreatedMs    int64
	FinishedMs   int64
	ErrorCode    string
	ErrorMessage string
}

// EnqueueSessionCompactionControl durably admits a manual compaction. At most
// one pending or running control exists per session: a concurrent request
// coalesces onto the existing control and returns it.
func (s *Store) EnqueueSessionCompactionControl(ctx context.Context, sessionID, id string) (*SessionCompactionControl, error) {
	if s.SchemaVersion < compactionSchemaVersion {
		return nil, fmt.Errorf("state: compaction controls require schema %d", compactionSchemaVersion)
	}
	if id == "" {
		id = protocol.NewID(protocol.PrefixCompaction)
	}
	var control SessionCompactionControl
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		if _, err := s.readSession(ctx, w.tx, sessionID); err != nil {
			return err
		}
		existing, err := scanCompactionControl(w.tx.QueryRowContext(ctx, compactionControlSelect+`
			WHERE session_id = ? AND state IN ('pending', 'running') LIMIT 1`, sessionID))
		if err == nil {
			control = *existing
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		control = SessionCompactionControl{
			ID: id, SessionID: sessionID, State: "pending", CreatedMs: nowMs(),
		}
		_, err = w.tx.ExecContext(ctx, `
			INSERT INTO session_compaction_controls (id, session_id, state, created_ms)
			VALUES (?, ?, 'pending', ?)`, control.ID, control.SessionID, control.CreatedMs)
		if err != nil {
			return fmt.Errorf("state: insert compaction control: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &control, nil
}

const compactionControlSelect = `
	SELECT id, session_id, state, created_ms, finished_ms, error_code, error_message
	FROM session_compaction_controls`

func scanCompactionControl(row scanner) (*SessionCompactionControl, error) {
	var control SessionCompactionControl
	err := row.Scan(&control.ID, &control.SessionID, &control.State, &control.CreatedMs,
		&control.FinishedMs, &control.ErrorCode, &control.ErrorMessage)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: compaction control", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("state: scan compaction control: %w", err)
	}
	return &control, nil
}

// CompactionControlSnapshot returns the compaction row and manual control row
// for id from ONE read-only transaction (one SQLite snapshot), so a reader
// never pairs a post-commit control state with a pre-commit compaction row
// read in a separate query. Either returned pointer is nil when its row does
// not exist in that snapshot.
func (s *Store) CompactionControlSnapshot(ctx context.Context, id string) (*Compaction, *SessionCompactionControl, error) {
	if s.SchemaVersion < compactionSchemaVersion {
		return nil, nil, fmt.Errorf("state: compaction controls require schema %d", compactionSchemaVersion)
	}
	tx, err := s.Read.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("state: begin compaction snapshot read: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	record, readErr := readCompaction(ctx, tx, id)
	if readErr != nil && !errors.Is(readErr, ErrNotFound) {
		return nil, nil, readErr
	}
	if errors.Is(readErr, ErrNotFound) {
		record = nil
	}
	ctrl, ctrlErr := scanCompactionControl(tx.QueryRowContext(ctx, compactionControlSelect+` WHERE id = ?`, id))
	if ctrlErr != nil {
		if !errors.Is(ctrlErr, ErrNotFound) {
			return nil, nil, ctrlErr
		}
		ctrl = nil
	}
	return record, ctrl, nil
}

func (s *Store) SessionCompactionControl(ctx context.Context, id string) (*SessionCompactionControl, error) {
	if s.SchemaVersion < compactionSchemaVersion {
		return nil, fmt.Errorf("%w: compaction control", ErrNotFound)
	}
	return scanCompactionControl(s.Read.QueryRowContext(ctx, compactionControlSelect+` WHERE id = ?`, id))
}

func (s *Store) NextPendingSessionCompactionControl(ctx context.Context, sessionID string) (*SessionCompactionControl, error) {
	if s.SchemaVersion < compactionSchemaVersion {
		return nil, fmt.Errorf("%w: compaction control", ErrNotFound)
	}
	return scanCompactionControl(s.Read.QueryRowContext(ctx, compactionControlSelect+`
		WHERE session_id = ? AND state = 'pending' ORDER BY created_ms, id LIMIT 1`, sessionID))
}

func (s *Store) HasPendingSessionCompactionControl(ctx context.Context, sessionID string) bool {
	if s.SchemaVersion < compactionSchemaVersion {
		return false
	}
	var one int
	return s.Read.QueryRowContext(ctx,
		`SELECT 1 FROM session_compaction_controls WHERE session_id = ? AND state = 'pending' LIMIT 1`,
		sessionID).Scan(&one) == nil
}

func (s *Store) ListPendingSessionCompactionControls(ctx context.Context) ([]SessionCompactionControl, error) {
	if s.SchemaVersion < compactionSchemaVersion {
		return nil, nil
	}
	rows, err := s.Read.QueryContext(ctx, compactionControlSelect+`
		WHERE state = 'pending' ORDER BY created_ms, id`)
	if err != nil {
		return nil, fmt.Errorf("state: list pending compaction controls: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []SessionCompactionControl
	for rows.Next() {
		control, scanErr := scanCompactionControl(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, *control)
	}
	return out, rows.Err()
}

// RunningCompactions returns every stale-capable running compaction across
// sessions, newest start sequence first so orphans behind a later completed
// checkpoint are still settled.
func (s *Store) RunningCompactions(ctx context.Context) ([]Compaction, error) {
	if s.SchemaVersion < compactionSchemaVersion {
		return nil, nil
	}
	rows, err := s.Read.QueryContext(ctx, compactionSelect+`
		WHERE status = 'running' ORDER BY start_seq DESC, id`)
	if err != nil {
		return nil, fmt.Errorf("state: list running compactions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Compaction
	for rows.Next() {
		record, scanErr := scanCompaction(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, *record)
	}
	return out, rows.Err()
}

// FailRunningCompactions settles all running compactions as interrupted in one
// write transaction, marking any matching manual controls failed so neither
// the compaction nor the control re-executes after restart.
func (s *Store) FailRunningCompactions(ctx context.Context, code, message string) (int, error) {
	if s.SchemaVersion < compactionSchemaVersion {
		return 0, nil
	}
	if code == "" {
		code = "compaction.interrupted"
	}
	count := 0
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		rows, err := w.tx.QueryContext(ctx, compactionSelect+` WHERE status = 'running' ORDER BY start_seq DESC, id`)
		if err != nil {
			return err
		}
		var running []Compaction
		for rows.Next() {
			record, scanErr := scanCompaction(rows)
			if scanErr != nil {
				_ = rows.Close()
				return scanErr
			}
			running = append(running, *record)
		}
		_ = rows.Close()
		for _, record := range running {
			usage := record.Usage
			data, marshalErr := json.Marshal(protocol.SessionCompactionFailedData{
				CompactionID: record.ID, Agent: record.Agent, Trigger: record.Trigger,
				InputID: record.InputID, Model: record.Model,
				ErrorCode: code, ErrorMessage: message, Usage: usage,
				FirstKeptMessageID:         record.FirstKeptMessageID,
				SummarizedThroughMessageID: record.SummarizedThroughMessageID,
				BeforeTokens:               record.BeforeTokens,
			})
			if marshalErr != nil {
				return marshalErr
			}
			if _, appendErr := w.append(ctx, record.SessionID, protocol.EventSessionCompactionFailed,
				protocol.EventVersion1, data,
				projections[eventKey{protocol.EventSessionCompactionFailed, protocol.EventVersion1}]); appendErr != nil {
				return appendErr
			}
			if _, execErr := w.tx.ExecContext(ctx, `
				UPDATE session_compaction_controls
				SET state = 'failed', finished_ms = ?, error_code = ?, error_message = ?
				WHERE state IN ('pending', 'running') AND (id = ? OR id = ?)`,
				nowMs(), code, message, record.ID, record.InputID); execErr != nil {
				return execErr
			}
			count++
		}
		return nil
	})
	return count, err
}
