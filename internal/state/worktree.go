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

// Worktree states. A row starts creating, becomes ready after Git and the
// include copy succeed, and moves to removing before the Git worktree is
// removed. A crash leaves the row in its in-flight state for startup
// reconciliation to report.
const (
	WorktreeStateCreating = "creating"
	WorktreeStateReady    = "ready"
	WorktreeStateRemoving = "removing"
)

// Worktree errors, matched with errors.Is.
var (
	// ErrWorktreeInUse reports a worktree another session is bound to.
	ErrWorktreeInUse = errors.New("state: the worktree belongs to another session")
	// ErrWorktreeNotReady reports a worktree that is still creating or already
	// being removed.
	ErrWorktreeNotReady = errors.New("state: the worktree is not ready")
	// ErrWorkspaceMismatch reports a worktree outside the session's workspace.
	// Cross-workspace transitions use export/import instead.
	ErrWorkspaceMismatch = errors.New("state: the worktree belongs to another workspace")
	// ErrWorktreeUnavailable reports a ready row whose directory no longer
	// exists on disk.
	ErrWorktreeUnavailable = errors.New("state: the worktree directory is missing")
)

// Worktree is one Artemis-created Git checkout outside its workspace root. The
// row is administrative state: the session moves into the directory through
// the durable session.moved event, and the row records which session is bound
// and how the Git worktree was made.
type Worktree struct {
	ID          string
	WorkspaceID string
	SessionID   string
	Name        string
	Path        string
	Branch      string
	BaseRef     string
	RelCwd      string
	SourceRoot  string
	State       string
	CreatedMs   int64
	RemovedMs   int64
}

// worktreeProjections registers session.moved, the durable fact that changes a
// session's directory.
var worktreeProjections = map[eventKey]projection{
	{protocol.EventSessionMoved, protocol.EventVersion1}: {apply: projectSessionMoved},
}

func init() {
	for key, p := range worktreeProjections {
		projections[key] = p
	}
}

func projectSessionMoved(ctx context.Context, tx *sql.Tx, e *Event) error {
	data, err := protocol.DecodeEventData(e.Type, e.Version, e.Data)
	if err != nil {
		return err
	}
	moved := data.(*protocol.SessionMovedData)
	if moved.Directory == "" || !filepath.IsAbs(moved.Directory) {
		return fmt.Errorf("state: %s has no absolute directory", e.Type)
	}
	result, err := tx.ExecContext(ctx,
		`UPDATE sessions SET directory = ?, worktree_root = NULL, updated_ms = ? WHERE id = ?`,
		moved.Directory, e.CreatedMs, e.SessionID)
	if err != nil {
		return err
	}
	return requireRow(result, e.SessionID)
}

// InsertWorktree records one worktree row and returns it. The caller supplies
// the workspace, name, path, branch, and in-flight state; the store mints the
// ID when it is empty.
func (s *Store) InsertWorktree(ctx context.Context, worktree Worktree) (*Worktree, error) {
	if worktree.WorkspaceID == "" {
		return nil, fmt.Errorf("state: insert worktree: workspace is required")
	}
	if worktree.Path == "" || !filepath.IsAbs(worktree.Path) {
		return nil, fmt.Errorf("state: insert worktree: path must be absolute")
	}
	if worktree.Name == "" {
		return nil, fmt.Errorf("state: insert worktree: name is required")
	}
	switch worktree.State {
	case WorktreeStateCreating, WorktreeStateReady, WorktreeStateRemoving:
	default:
		return nil, fmt.Errorf("state: insert worktree: unknown state %q", worktree.State)
	}
	if worktree.ID == "" {
		worktree.ID = protocol.NewID(protocol.PrefixWorktree)
	}
	if worktree.CreatedMs == 0 {
		worktree.CreatedMs = nowMs()
	}
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		if _, err := s.readWorkspace(ctx, w.tx, worktree.WorkspaceID); err != nil {
			return err
		}
		var removed any
		if worktree.RemovedMs != 0 {
			removed = worktree.RemovedMs
		}
		_, err := w.tx.ExecContext(ctx, `
			INSERT INTO worktrees (id, workspace_id, session_id, name, path, branch, base_ref, rel_cwd,
			                       source_root, state, created_ms, removed_ms)
			VALUES (?, ?, NULLIF(?, ''), ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			worktree.ID, worktree.WorkspaceID, worktree.SessionID, worktree.Name, worktree.Path,
			worktree.Branch, worktree.BaseRef, worktree.RelCwd, worktree.SourceRoot, worktree.State, worktree.CreatedMs, removed)
		if err != nil {
			return fmt.Errorf("state: insert worktree: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetWorktree(ctx, worktree.ID)
}

const worktreeSelect = `
	SELECT id, workspace_id, COALESCE(session_id, ''), name, path, branch, base_ref,
	       COALESCE(rel_cwd, ''), COALESCE(source_root, ''), state, created_ms, COALESCE(removed_ms, 0)
	FROM worktrees`

// GetWorktree returns one worktree row, or an error wrapping ErrNotFound.
func (s *Store) GetWorktree(ctx context.Context, id string) (*Worktree, error) {
	return scanWorktree(s.Read.QueryRowContext(ctx, worktreeSelect+` WHERE id = ?`, id))
}

// ListWorktrees returns the worktrees of one workspace, or of every workspace
// when workspaceID is empty, oldest first.
func (s *Store) ListWorktrees(ctx context.Context, workspaceID string) ([]Worktree, error) {
	query := worktreeSelect + ` ORDER BY created_ms, id`
	var rows *sql.Rows
	var err error
	if workspaceID == "" {
		rows, err = s.Read.QueryContext(ctx, query)
	} else {
		rows, err = s.Read.QueryContext(ctx, worktreeSelect+` WHERE workspace_id = ? ORDER BY created_ms, id`, workspaceID)
	}
	if err != nil {
		return nil, fmt.Errorf("state: list worktrees: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var worktrees []Worktree
	for rows.Next() {
		worktree, err := scanWorktree(rows)
		if err != nil {
			return nil, err
		}
		worktrees = append(worktrees, *worktree)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("state: list worktrees: %w", err)
	}
	return worktrees, nil
}

func scanWorktree(row scanner) (*Worktree, error) {
	var worktree Worktree
	err := row.Scan(&worktree.ID, &worktree.WorkspaceID, &worktree.SessionID, &worktree.Name,
		&worktree.Path, &worktree.Branch, &worktree.BaseRef, &worktree.RelCwd, &worktree.SourceRoot, &worktree.State,
		&worktree.CreatedMs, &worktree.RemovedMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: worktree", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("state: read worktree: %w", err)
	}
	return &worktree, nil
}

// UpdateWorktreeState moves a worktree row between the in-flight states. A row
// that starts removing records when the removal began.
func (s *Store) UpdateWorktreeState(ctx context.Context, id, status string) error {
	switch status {
	case WorktreeStateCreating, WorktreeStateReady, WorktreeStateRemoving:
	default:
		return fmt.Errorf("state: update worktree: unknown state %q", status)
	}
	return s.write(ctx, func(ctx context.Context, w *writeTx) error {
		var removed any
		if status == WorktreeStateRemoving {
			removed = nowMs()
		}
		_, err := w.tx.ExecContext(ctx,
			`UPDATE worktrees SET state = ?, removed_ms = ? WHERE id = ?`, status, removed, id)
		if err != nil {
			return fmt.Errorf("state: update worktree: %w", err)
		}
		var exists int
		if err := w.tx.QueryRowContext(ctx, `SELECT 1 FROM worktrees WHERE id = ?`, id).Scan(&exists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: worktree %s", ErrNotFound, id)
			}
			return fmt.Errorf("state: read worktree: %w", err)
		}
		return nil
	})
}

// BeginWorktreeRemoval atomically checks that no session works in the
// worktree and records the removing state. Any session whose cwd equals or
// lies under the checkout, carries its worktree_root, or has a pending move
// control into it blocks removal even when session_id is empty.
// The check and the state write share one transaction, so a concurrent move
// either commits first (and is refused) or sees the removing state.
func (s *Store) BeginWorktreeRemoval(ctx context.Context, id string) (*Worktree, error) {
	var removing Worktree
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		worktree, err := readWorktree(ctx, w.tx, id)
		if err != nil {
			return err
		}
		if worktree.SessionID != "" {
			return fmt.Errorf("%w: session %s", ErrWorktreeInUse, worktree.SessionID)
		}
		var user string
		prefix := worktree.Path + string(filepath.Separator)
		err = w.tx.QueryRowContext(ctx,
			`SELECT id FROM sessions WHERE directory = ? OR COALESCE(worktree_root, '') = ? OR substr(directory, 1, ?) = ?
			 ORDER BY id LIMIT 1`, worktree.Path, worktree.Path, len(prefix), prefix,
		).Scan(&user)
		switch {
		case err == nil:
			return fmt.Errorf("%w: session %s works in %s", ErrWorktreeInUse, user, worktree.Path)
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("state: find worktree user: %w", err)
		}
		var moveSession string
		err = w.tx.QueryRowContext(ctx,
			`SELECT session_id FROM session_move_controls WHERE worktree_id = ? LIMIT 1`, worktree.ID,
		).Scan(&moveSession)
		switch {
		case err == nil:
			return fmt.Errorf("%w: session %s has a pending move to %s", ErrWorktreeInUse, moveSession, worktree.Path)
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("state: find worktree move control: %w", err)
		}
		removedMs := nowMs()
		if _, err := w.tx.ExecContext(ctx,
			`UPDATE worktrees SET state = ?, removed_ms = ? WHERE id = ?`,
			WorktreeStateRemoving, removedMs, id); err != nil {
			return fmt.Errorf("state: begin worktree removal: %w", err)
		}
		worktree.State = WorktreeStateRemoving
		worktree.RemovedMs = removedMs
		removing = *worktree
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &removing, nil
}

// DeleteWorktreeRow removes one worktree row. The directory and Git metadata
// are the caller's responsibility; this is only the database fact.
func (s *Store) DeleteWorktreeRow(ctx context.Context, id string) error {
	return s.write(ctx, func(ctx context.Context, w *writeTx) error {
		result, err := w.tx.ExecContext(ctx, `DELETE FROM worktrees WHERE id = ?`, id)
		if err != nil {
			return fmt.Errorf("state: delete worktree: %w", err)
		}
		return requireRow(result, id)
	})
}

// MoveSession appends session.moved, changing where a settled session works. A
// non-empty worktreeID must name a ready worktree of the same workspace that no
// other session holds; an empty one moves the session back to the workspace
// root. A busy session is refused; it can change directory at a safe boundary
// through a move control instead. The worktree binding moves in the same
// transaction. Legacy sessions.revert_json never blocks a move.
func (s *Store) MoveSession(ctx context.Context, sessionID, worktreeID string) (*Session, error) {
	var moved Session
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		session, err := s.readSession(ctx, w.tx, sessionID)
		if err != nil {
			return err
		}
		if err := checkSettledForMove(session); err != nil {
			return err
		}

		target := ""
		var worktree *Worktree
		if worktreeID != "" {
			worktree, err = readWorktree(ctx, w.tx, worktreeID)
			if err != nil {
				return err
			}
			if err := validateWorktreeTarget(worktree, session); err != nil {
				return err
			}
			target = worktree.Path
		} else {
			workspace, err := s.readWorkspace(ctx, w.tx, session.WorkspaceID)
			if err != nil {
				return err
			}
			target = workspace.Root
		}
		updated, err := s.moveSessionTargetInTx(ctx, w, session, target, worktree)
		if err != nil {
			return err
		}
		moved = *updated
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &moved, nil
}

// MoveSessionDirectory moves a settled session to an existing canonical
// directory and clears its administrative worktree binding in the same
// transaction. Active sessions are refused with ErrSessionBusy; the runtime
// registers a move control for them instead.
func (s *Store) MoveSessionDirectory(ctx context.Context, sessionID, directory string) (*Session, error) {
	if err := checkMoveDirectory(directory); err != nil {
		return nil, err
	}
	target := filepath.Clean(directory)
	var moved Session
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		session, err := s.readSession(ctx, w.tx, sessionID)
		if err != nil {
			return err
		}
		if err := checkSettledForMove(session); err != nil {
			return err
		}
		updated, err := s.moveSessionTargetInTx(ctx, w, session, target, nil)
		if err != nil {
			return err
		}
		moved = *updated
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &moved, nil
}

func checkSettledForMove(session *Session) error {
	if !StatusSettled(session.Status) {
		return fmt.Errorf("%w: session %s", ErrSessionBusy, session.ID)
	}
	return nil
}

func (s *Store) moveSessionTargetInTx(ctx context.Context, w *writeTx, session *Session,
	target string, worktree *Worktree) (*Session, error) {
	if !sameDirectory(session.Directory, target) {
		if info, err := os.Stat(target); err != nil || !info.IsDir() {
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("state: stat session directory: %w", err)
			}
			return nil, fmt.Errorf("%w: %s", ErrWorktreeUnavailable, target)
		}
		raw, err := json.Marshal(protocol.SessionMovedData{Directory: target})
		if err != nil {
			return nil, fmt.Errorf("state: encode session.moved: %w", err)
		}
		if _, err := w.append(ctx, session.ID, protocol.EventSessionMoved, protocol.EventVersion1, raw,
			projections[eventKey{protocol.EventSessionMoved, protocol.EventVersion1}]); err != nil {
			return nil, err
		}
	}
	if _, err := w.tx.ExecContext(ctx,
		`UPDATE worktrees SET session_id = NULL WHERE session_id = ?`, session.ID); err != nil {
		return nil, fmt.Errorf("state: detach worktree: %w", err)
	}
	if worktree != nil {
		if _, err := w.tx.ExecContext(ctx,
			`UPDATE worktrees SET session_id = ? WHERE id = ?`, session.ID, worktree.ID); err != nil {
			return nil, fmt.Errorf("state: bind worktree: %w", err)
		}
		if _, err := w.tx.ExecContext(ctx,
			`UPDATE sessions SET worktree_root = ? WHERE id = ?`, worktree.Path, session.ID); err != nil {
			return nil, fmt.Errorf("state: record worktree root: %w", err)
		}
	} else if _, err := w.tx.ExecContext(ctx,
		`UPDATE sessions SET worktree_root = NULL WHERE id = ?`, session.ID); err != nil {
		return nil, fmt.Errorf("state: clear worktree root: %w", err)
	}
	return s.readSession(ctx, w.tx, session.ID)
}

// readWorktree reads one worktree row inside a write transaction.
func readWorktree(ctx context.Context, q queryRower, id string) (*Worktree, error) {
	return scanWorktree(q.QueryRowContext(ctx, worktreeSelect+` WHERE id = ?`, id))
}

// sameDirectory compares canonical absolute directories, tolerating the
// platform's case folding on Windows.
func sameDirectory(a, b string) bool {
	if a == b {
		return true
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// BindWorktreeSession records the owning session of an Artemis-created
// worktree once createSessionAt has emitted session.created. It keeps the
// legacy session_id pointer coherent while sessions.worktree_root remains
// the directory-level fact.
func (s *Store) BindWorktreeSession(ctx context.Context, worktreeID, sessionID string) error {
	return s.write(ctx, func(ctx context.Context, w *writeTx) error {
		result, err := w.tx.ExecContext(ctx,
			`UPDATE worktrees SET session_id = ? WHERE id = ?`, sessionID, worktreeID)
		if err != nil {
			return err
		}
		return requireRow(result, worktreeID)
	})
}

// WorktreePathInUse reports whether any session's directory or worktree_root
// equals or lies inside root. Used by metadata cleanup so stale worktree rows
// never disappear while a session record still points into them.
func (s *Store) WorktreePathInUse(ctx context.Context, root string) (bool, error) {
	prefix := root + string(filepath.Separator)
	var one int
	err := s.Read.QueryRowContext(ctx,
		`SELECT 1 FROM sessions WHERE directory = ? OR COALESCE(worktree_root, '') = ? OR substr(directory, 1, ?) = ? LIMIT 1`,
		root, root, len(prefix), prefix).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}
