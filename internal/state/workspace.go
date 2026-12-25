package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ijkzen/artemis/protocol"
)

// Workspace errors, matched with errors.Is.
var (
	// ErrWorkspaceExists reports that a workspace is already registered for
	// the canonical root.
	ErrWorkspaceExists = errors.New("state: a workspace is already registered for this root")
	// ErrRootInvalid reports a root that is not an existing directory.
	ErrRootInvalid = errors.New("state: workspace root must be an existing directory")
	// ErrWorkspaceConflict reports an update against a stale workspace revision.
	ErrWorkspaceConflict = errors.New("state: workspace revision conflict")
	// ErrNotFound reports that no row has the requested ID.
	ErrNotFound = errors.New("state: not found")
	// ErrWorkspaceManaged reports an update or delete aimed at the
	// server-managed loose-task workspace, which the client does not own.
	ErrWorkspaceManaged = errors.New("state: built-in workspace is managed by the server")
)

// looseWorkspaceName is the display name stored for the server-managed
// loose-task workspace. Clients localize the section title themselves.
const looseWorkspaceName = "Tasks"

// Workspace is one registered root directory with a stable ID.
type Workspace struct {
	ID         string
	Root       string
	Name       string
	CustomName bool
	Revision   int64
	CreatedMs  int64
	// Model is the project's last manually chosen model + thought-level pair
	// (`provider/model` or `provider/model#variant`). It seeds new sessions at
	// creation and never rewrites an existing session's model. Empty when no
	// manual model choice has been recorded in this project.
	Model string
}

// WorkspaceUpdate is one optimistic display-name or root update.
type WorkspaceUpdate struct {
	BaseRevision int64
	Name         *string
	Root         *string
}

// RegisterWorkspace registers root as a workspace and returns it. root must
// name an existing directory; symlinks are resolved, and the canonical path
// becomes the workspace identity. Registering a second path that resolves to
// the same directory returns an error wrapping ErrWorkspaceExists.
func (s *Store) RegisterWorkspace(ctx context.Context, root string) (*Workspace, error) {
	canonical, err := canonicalRoot(root)
	if err != nil {
		return nil, err
	}
	workspace := &Workspace{
		ID:        protocol.NewID(protocol.PrefixWorkspace),
		Root:      canonical,
		Name:      filepath.Base(canonical),
		Revision:  1,
		CreatedMs: nowMs(),
	}
	err = s.write(ctx, func(ctx context.Context, w *writeTx) error {
		var exists int
		err := w.tx.QueryRowContext(ctx,
			`SELECT 1 FROM workspaces WHERE root = ?`, canonical,
		).Scan(&exists)
		switch {
		case err == nil:
			return fmt.Errorf("%w: %s", ErrWorkspaceExists, canonical)
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("state: look up workspace root: %w", err)
		}
		_, err = w.tx.ExecContext(ctx,
			`INSERT INTO workspaces (id, root, name, created_ms) VALUES (?, ?, ?, ?)`,
			workspace.ID, workspace.Root, workspace.Name, workspace.CreatedMs,
		)
		if err != nil {
			return fmt.Errorf("state: register workspace: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return workspace, nil
}

// EnsureLooseWorkspace creates or refreshes the server-managed workspace that
// holds loose tasks at root. Its ID is reserved (protocol.LooseWorkspaceID),
// so it is never listed among the user's projects, and its root follows the
// state directory when it moves. root must already exist.
func (s *Store) EnsureLooseWorkspace(ctx context.Context, root string) (*Workspace, error) {
	canonical, err := canonicalRoot(root)
	if err != nil {
		return nil, err
	}
	err = s.write(ctx, func(ctx context.Context, w *writeTx) error {
		existing, err := s.readWorkspace(ctx, w.tx, protocol.LooseWorkspaceID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if err == nil {
			if existing.Root == canonical && existing.Name == looseWorkspaceName {
				return nil
			}
			var exists int
			err := w.tx.QueryRowContext(ctx,
				`SELECT 1 FROM workspaces WHERE root = ? AND id <> ?`, canonical, protocol.LooseWorkspaceID,
			).Scan(&exists)
			switch {
			case err == nil:
				return fmt.Errorf("%w: %s", ErrWorkspaceExists, canonical)
			case !errors.Is(err, sql.ErrNoRows):
				return fmt.Errorf("state: look up workspace root: %w", err)
			}
			_, err = w.tx.ExecContext(ctx,
				`UPDATE workspaces SET root = ?, name = ?, name_custom = 0, revision = revision + 1 WHERE id = ?`,
				canonical, looseWorkspaceName, protocol.LooseWorkspaceID,
			)
			if err != nil {
				return fmt.Errorf("state: update loose workspace: %w", err)
			}
			return nil
		}
		var exists int
		err = w.tx.QueryRowContext(ctx,
			`SELECT 1 FROM workspaces WHERE root = ?`, canonical,
		).Scan(&exists)
		switch {
		case err == nil:
			return fmt.Errorf("%w: %s", ErrWorkspaceExists, canonical)
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("state: look up workspace root: %w", err)
		}
		_, err = w.tx.ExecContext(ctx,
			`INSERT INTO workspaces (id, root, name, created_ms) VALUES (?, ?, ?, ?)`,
			protocol.LooseWorkspaceID, canonical, looseWorkspaceName, nowMs(),
		)
		if err != nil {
			return fmt.Errorf("state: create loose workspace: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetWorkspace(ctx, protocol.LooseWorkspaceID)
}

// GetWorkspace returns the workspace with the given ID, or an error wrapping
// ErrNotFound.
func (s *Store) GetWorkspace(ctx context.Context, id string) (*Workspace, error) {
	return s.readWorkspace(ctx, s.Read, id)
}

// WorkspaceStats counts durable sessions and worktrees for an overview.
type WorkspaceStats struct {
	Sessions         int64
	ActiveExecutions int64
	Worktrees        int64
}

// WorkspaceStats returns the durable managed-work counts for one workspace.
func (s *Store) WorkspaceStats(ctx context.Context, id string) (WorkspaceStats, error) {
	var stats WorkspaceStats
	err := s.Read.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(CASE WHEN status = 'busy' THEN 1 ELSE 0 END), 0),
		       (SELECT COUNT(*) FROM worktrees WHERE workspace_id = ?)
		FROM sessions WHERE workspace_id = ?`, id, id).
		Scan(&stats.Sessions, &stats.ActiveExecutions, &stats.Worktrees)
	if err != nil {
		return WorkspaceStats{}, fmt.Errorf("state: workspace stats: %w", err)
	}
	return stats, nil
}

func (s *Store) readWorkspace(ctx context.Context, q queryRower, id string) (*Workspace, error) {
	var w Workspace
	err := q.QueryRowContext(ctx,
		`SELECT id, root, name, name_custom, revision, created_ms, model FROM workspaces WHERE id = ?`, id,
	).Scan(&w.ID, &w.Root, &w.Name, &w.CustomName, &w.Revision, &w.CreatedMs, &w.Model)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		err = q.QueryRowContext(ctx,
			`SELECT id, root, name, created_ms FROM workspaces WHERE id = ?`, id,
		).Scan(&w.ID, &w.Root, &w.Name, &w.CreatedMs)
		w.Revision = 1
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: workspace %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("state: read workspace: %w", err)
	}
	return &w, nil
}

// UpdateWorkspace applies an optimistic name or root update. Root relocation
// appends session.moved events for directories beneath the old root.
func (s *Store) UpdateWorkspace(ctx context.Context, id string, update WorkspaceUpdate) (previous, current *Workspace, err error) {
	if protocol.IsLooseWorkspace(id) {
		return nil, nil, fmt.Errorf("%w: workspace %s", ErrWorkspaceManaged, id)
	}
	err = s.write(ctx, func(ctx context.Context, w *writeTx) error {
		before, err := s.readWorkspace(ctx, w.tx, id)
		if err != nil {
			return err
		}
		if before.Revision != update.BaseRevision {
			return fmt.Errorf("%w: workspace %s", ErrWorkspaceConflict, id)
		}
		next := *before
		if update.Name != nil {
			name := strings.TrimSpace(*update.Name)
			next.CustomName = name != ""
			if name == "" {
				name = filepath.Base(next.Root)
			}
			next.Name = name
		}
		if update.Root != nil {
			canonical, err := canonicalRoot(*update.Root)
			if err != nil {
				return err
			}
			next.Root = canonical
			if !next.CustomName {
				next.Name = filepath.Base(canonical)
			}
		}
		if next.Root == before.Root && next.Name == before.Name && next.CustomName == before.CustomName {
			previous, current = before, &next
			return nil
		}
		if next.Root != before.Root {
			var exists int
			err := w.tx.QueryRowContext(ctx,
				`SELECT 1 FROM workspaces WHERE root = ? AND id <> ?`, next.Root, id,
			).Scan(&exists)
			switch {
			case err == nil:
				return fmt.Errorf("%w: %s", ErrWorkspaceExists, next.Root)
			case !errors.Is(err, sql.ErrNoRows):
				return fmt.Errorf("state: look up workspace root: %w", err)
			}
		}
		next.Revision++
		_, err = w.tx.ExecContext(ctx,
			`UPDATE workspaces SET root = ?, name = ?, name_custom = ?, revision = ? WHERE id = ?`,
			next.Root, next.Name, next.CustomName, next.Revision, id,
		)
		if err != nil {
			return fmt.Errorf("state: update workspace: %w", err)
		}
		if next.Root != before.Root {
			rows, err := w.tx.QueryContext(ctx, `SELECT id, directory FROM sessions WHERE workspace_id = ?`, id)
			if err != nil {
				return fmt.Errorf("state: list workspace session directories: %w", err)
			}
			type movedSession struct{ id, directory string }
			var moved []movedSession
			for rows.Next() {
				var sessionID, directory string
				if err := rows.Scan(&sessionID, &directory); err != nil {
					_ = rows.Close()
					return fmt.Errorf("state: read workspace session directory: %w", err)
				}
				if relocated, ok := relocateSessionDirectory(directory, before.Root, next.Root); ok {
					moved = append(moved, movedSession{id: sessionID, directory: relocated})
				}
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				return fmt.Errorf("state: list workspace session directories: %w", err)
			}
			_ = rows.Close()
			for _, session := range moved {
				data, err := json.Marshal(protocol.SessionMovedData{Directory: session.directory})
				if err != nil {
					return fmt.Errorf("state: encode session.moved: %w", err)
				}
				if _, err := w.append(ctx, session.id, protocol.EventSessionMoved, protocol.EventVersion1, data,
					projections[eventKey{protocol.EventSessionMoved, protocol.EventVersion1}]); err != nil {
					return err
				}
			}
		}
		previous, current = before, &next
		return nil
	})
	return previous, current, err
}

// SetWorkspaceModel records the project's last manually chosen model +
// thought-level pair without touching any existing session. Last write wins
// (no baseRevision CAS): the project's remembered pair is the most recent
// manual choice. An unchanged pair is a no-op and keeps the revision. It
// applies to the loose workspace too, whose sessions may still pick models.
func (s *Store) SetWorkspaceModel(ctx context.Context, id, model string) (*Workspace, error) {
	model = strings.TrimSpace(model)
	var current *Workspace
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		before, err := s.readWorkspace(ctx, w.tx, id)
		if err != nil {
			return err
		}
		if before.Model == model {
			current = before
			return nil
		}
		next := *before
		next.Model = model
		next.Revision++
		if _, err := w.tx.ExecContext(ctx,
			`UPDATE workspaces SET model = ?, revision = ? WHERE id = ?`,
			next.Model, next.Revision, id,
		); err != nil {
			return fmt.Errorf("state: update workspace model: %w", err)
		}
		current = &next
		return nil
	})
	if err != nil {
		return nil, err
	}
	return current, nil
}

func relocateSessionDirectory(directory, oldRoot, newRoot string) (string, bool) {
	rel, err := filepath.Rel(oldRoot, directory)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return directory, false
	}
	return filepath.Join(newRoot, rel), true
}

// DeleteWorkspace removes a workspace with everything Artemis manages for it:
// every session, its event log, and its projections, in one transaction. It
// never touches the registered root directory or the user's files in it. Each
// session's deletion is published as its final durable event.
func (s *Store) DeleteWorkspace(ctx context.Context, workspaceID string) error {
	if protocol.IsLooseWorkspace(workspaceID) {
		return fmt.Errorf("%w: workspace %s", ErrWorkspaceManaged, workspaceID)
	}
	err := s.write(ctx, func(ctx context.Context, w *writeTx) error {
		var exists int
		err := w.tx.QueryRowContext(ctx,
			`SELECT 1 FROM workspaces WHERE id = ?`, workspaceID,
		).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: workspace %s", ErrNotFound, workspaceID)
		}
		if err != nil {
			return fmt.Errorf("state: read workspace: %w", err)
		}

		// Read the session IDs before appending: each append deletes its
		// session row, and a deleted session can no longer be sequenced.
		// Children come first: deleting a parent cascades over its subtree, so
		// a later child append would find its row already gone.
		rows, err := w.tx.QueryContext(ctx,
			`SELECT id FROM sessions WHERE workspace_id = ? ORDER BY depth DESC, created_ms, id`, workspaceID)
		if err != nil {
			return fmt.Errorf("state: list workspace sessions: %w", err)
		}
		var sessions []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return fmt.Errorf("state: list workspace sessions: %w", err)
			}
			sessions = append(sessions, id)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("state: list workspace sessions: %w", err)
		}
		_ = rows.Close()

		deleted := projections[eventKey{protocol.EventSessionDeleted, protocol.EventVersion1}]
		for _, id := range sessions {
			if _, err := w.append(ctx, id, protocol.EventSessionDeleted, protocol.EventVersion1, []byte("{}"), deleted); err != nil {
				return err
			}
		}
		if _, err := w.tx.ExecContext(ctx, `DELETE FROM workspaces WHERE id = ?`, workspaceID); err != nil {
			return fmt.Errorf("state: delete workspace: %w", err)
		}
		return nil
	})
	return err
}

// canonicalRoot resolves root to an existing directory's canonical path.
func canonicalRoot(root string) (string, error) {
	if root == "" {
		return "", fmt.Errorf("%w: the path is empty", ErrRootInvalid)
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("%w: %s: %v", ErrRootInvalid, root, err)
	}
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("%w: %s is not an existing directory", ErrRootInvalid, abs)
	}
	canonical, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("%w: %s: %v", ErrRootInvalid, abs, err)
	}
	return canonical, nil
}
