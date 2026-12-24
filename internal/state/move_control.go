package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ijkzen/artemis/protocol"
)

const moveControlSchemaVersion = 35

var (
	// ErrMoveControlConflict reports a move control requested while another
	// durable move control is still pending for the same session.
	ErrMoveControlConflict = errors.New("state: a session move control is already pending")
	// ErrDestinationNotFound reports a directory move target that does not exist.
	ErrDestinationNotFound = errors.New("state: move destination does not exist")
	// ErrDestinationNotDirectory reports a directory move target that is not a directory.
	ErrDestinationNotDirectory = errors.New("state: move destination is not a directory")
)

// SessionMoveControl is one durable move request waiting for a safe Step
// boundary (or an idle recovery pass). Directory is canonical; WorktreeID is
// non-empty when the move also binds that worktree.
type SessionMoveControl struct {
	SessionID  string
	Directory  string
	WorktreeID string
	CreatedMs  int64
}

// PutSessionMoveControl durably registers a pending move for sessionID. At
// most one pending control may exist per session; a second request returns
// ErrMoveControlConflict, and a staged revert returns ErrRevertStaged.
func (s *Store) PutSessionMoveControl(ctx context.Context, sessionID, directory, worktreeID string) (*SessionMoveControl, error) {
	if s.SchemaVersion < moveControlSchemaVersion {
		return nil, fmt.Errorf("state: session move controls require schema %d", moveControlSchemaVersion)
	}
	if directory == "" || !filepath.IsAbs(directory) {
		return nil, fmt.Errorf("state: put move control: directory must be absolute")
	}
	directory = filepath.Clean(directory)
	var control SessionMoveControl
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		if _, err := s.readSession(ctx, w.tx, sessionID); err != nil {
			return err
		}
		switch _, err := readStagedRevert(ctx, w.tx, sessionID); {
		case err == nil:
			return fmt.Errorf("%w: session %s", ErrRevertStaged, sessionID)
		case !errors.Is(err, ErrNotFound):
			return err
		}
		var exists int
		err := w.tx.QueryRowContext(ctx,
			`SELECT 1 FROM session_move_controls WHERE session_id = ?`, sessionID).Scan(&exists)
		if err == nil {
			return fmt.Errorf("%w: session %s", ErrMoveControlConflict, sessionID)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		control = SessionMoveControl{
			SessionID: sessionID, Directory: directory, WorktreeID: worktreeID, CreatedMs: nowMs(),
		}
		_, err = w.tx.ExecContext(ctx, `
			INSERT INTO session_move_controls (session_id, directory, worktree_id, created_ms)
			VALUES (?, ?, ?, ?)`,
			control.SessionID, control.Directory, control.WorktreeID, control.CreatedMs)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &control, nil
}

const moveControlSelect = `
	SELECT session_id, directory, worktree_id, created_ms
	FROM session_move_controls`

func scanMoveControl(row interface{ Scan(...any) error }) (SessionMoveControl, error) {
	var control SessionMoveControl
	err := row.Scan(&control.SessionID, &control.Directory, &control.WorktreeID, &control.CreatedMs)
	return control, err
}

// SessionMoveControl returns the session's pending move control, or ErrNotFound.
func (s *Store) SessionMoveControl(ctx context.Context, sessionID string) (*SessionMoveControl, error) {
	if s.SchemaVersion < moveControlSchemaVersion {
		return nil, fmt.Errorf("%w: session move control %s", ErrNotFound, sessionID)
	}
	control, err := scanMoveControl(s.Read.QueryRowContext(ctx,
		moveControlSelect+` WHERE session_id = ?`, sessionID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: session move control %s", ErrNotFound, sessionID)
	}
	if err != nil {
		return nil, fmt.Errorf("state: read move control: %w", err)
	}
	return &control, nil
}

// ListSessionMoveControls returns every pending move control, oldest first.
func (s *Store) ListSessionMoveControls(ctx context.Context) ([]SessionMoveControl, error) {
	if s.SchemaVersion < moveControlSchemaVersion {
		return nil, nil
	}
	rows, err := s.Read.QueryContext(ctx, moveControlSelect+` ORDER BY created_ms, session_id`)
	if err != nil {
		return nil, fmt.Errorf("state: list move controls: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]SessionMoveControl, 0)
	for rows.Next() {
		control, scanErr := scanMoveControl(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("state: scan move control: %w", scanErr)
		}
		out = append(out, control)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: list move controls: %w", err)
	}
	return out, nil
}

// HasSessionMoveControl reports whether sessionID has a pending durable move control.
func (s *Store) HasSessionMoveControl(ctx context.Context, sessionID string) bool {
	if s.SchemaVersion < moveControlSchemaVersion {
		return false
	}
	var one int
	err := s.Read.QueryRowContext(ctx,
		`SELECT 1 FROM session_move_controls WHERE session_id = ?`, sessionID).Scan(&one)
	return err == nil
}

// ApplySessionMoveControl atomically performs the session's pending move (if
// one is still present) and clears its control row. The session.moved event,
// worktree binding update, optional location notice message, and control-row
// deletion commit in one transaction: a crash before commit leaves the control
// to retry, and a crash after commit can never apply it twice. It returns
// applied=true when a pending control was consumed, even if the target already
// equalled the session's current directory.
func (s *Store) ApplySessionMoveControl(ctx context.Context, sessionID, notice string) (moved *Session, applied bool, err error) {
	if s.SchemaVersion < moveControlSchemaVersion {
		return nil, false, nil
	}
	err = s.write(ctx, func(ctx context.Context, w *writeTx) error {
		control, readErr := readMoveControl(ctx, w.tx, sessionID)
		if errors.Is(readErr, ErrNotFound) {
			return nil
		}
		if readErr != nil {
			return readErr
		}
		session, sessionErr := s.readSession(ctx, w.tx, sessionID)
		if sessionErr != nil {
			return sessionErr
		}
		target := control.Directory
		var worktree *Worktree
		if control.WorktreeID != "" {
			wt, wtErr := readWorktree(ctx, w.tx, control.WorktreeID)
			if wtErr != nil {
				return wtErr
			}
			if wtErr := validateWorktreeTarget(wt, session); wtErr != nil {
				return wtErr
			}
			worktree = wt
			target = wt.Path
			if info, statErr := os.Stat(target); statErr != nil || !info.IsDir() {
				return fmt.Errorf("%w: %s", ErrWorktreeUnavailable, target)
			}
		} else {
			if err := checkMoveDirectory(target); err != nil {
				return err
			}
		}

		oldDir := session.Directory
		updated, moveErr := s.moveSessionTargetInTx(ctx, w, session, target, worktree)
		if moveErr != nil {
			return moveErr
		}
		if notice != "" && !sameDirectory(oldDir, target) {
			raw, marshalErr := json.Marshal(protocol.MessageCreatedData{
				MessageID: protocol.NewID(protocol.PrefixMessage),
				Role:      protocol.MessageRoleUser,
				Text:      notice,
				Notice:    protocol.MessageNoticeLocation,
			})
			if marshalErr != nil {
				return fmt.Errorf("state: encode move notice: %w", marshalErr)
			}
			if _, appendErr := w.append(ctx, sessionID, protocol.EventMessageCreated, protocol.EventVersion1, raw,
				projections[eventKey{protocol.EventMessageCreated, protocol.EventVersion1}]); appendErr != nil {
				return appendErr
			}
		}
		if _, delErr := w.tx.ExecContext(ctx,
			`DELETE FROM session_move_controls WHERE session_id = ?`, sessionID); delErr != nil {
			return fmt.Errorf("state: clear move control: %w", delErr)
		}
		moved = updated
		applied = true
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return moved, applied, nil
}

// DeleteSessionMoveControl drops a pending move control without moving the
// session. It is idempotent and used to abandon a control whose destination
// permanently failed validation at the Step boundary.
func (s *Store) DeleteSessionMoveControl(ctx context.Context, sessionID string) error {
	if s.SchemaVersion < moveControlSchemaVersion {
		return nil
	}
	return s.write(ctx, func(ctx context.Context, w *writeTx) error {
		_, err := w.tx.ExecContext(ctx,
			`DELETE FROM session_move_controls WHERE session_id = ?`, sessionID)
		return err
	})
}

func readMoveControl(ctx context.Context, q queryRower, sessionID string) (*SessionMoveControl, error) {
	control, err := scanMoveControl(q.QueryRowContext(ctx,
		moveControlSelect+` WHERE session_id = ?`, sessionID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: session move control %s", ErrNotFound, sessionID)
	}
	if err != nil {
		return nil, err
	}
	return &control, nil
}

func checkMoveDirectory(target string) error {
	if target == "" || !filepath.IsAbs(target) {
		return fmt.Errorf("%w: %s", ErrDestinationNotFound, target)
	}
	info, err := os.Stat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: %s", ErrDestinationNotFound, target)
		}
		return fmt.Errorf("state: stat move destination: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: %s", ErrDestinationNotDirectory, target)
	}
	return nil
}

func validateWorktreeTarget(worktree *Worktree, session *Session) error {
	if worktree.WorkspaceID != session.WorkspaceID {
		return fmt.Errorf("%w: worktree %s", ErrWorkspaceMismatch, worktree.ID)
	}
	if worktree.State != WorktreeStateReady {
		return fmt.Errorf("%w: worktree %s is %s", ErrWorktreeNotReady, worktree.ID, worktree.State)
	}
	if worktree.SessionID != "" && worktree.SessionID != session.ID {
		return fmt.Errorf("%w: %s", ErrWorktreeInUse, worktree.ID)
	}
	return nil
}
