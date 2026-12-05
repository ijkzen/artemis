package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ijkzen/artemis/protocol"
)

// Workspace errors, matched with errors.Is.
var (
	// ErrWorkspaceExists reports that a workspace is already registered for
	// the canonical root.
	ErrWorkspaceExists = errors.New("state: a workspace is already registered for this root")
	// ErrRootInvalid reports a root that is not an existing directory.
	ErrRootInvalid = errors.New("state: workspace root must be an existing directory")
	// ErrNotFound reports that no row has the requested ID.
	ErrNotFound = errors.New("state: not found")
)

// Workspace is one registered root directory. Root is the canonical absolute
// path and the workspace's identity: one workspace per canonical root.
type Workspace struct {
	ID        string
	Root      string
	Name      string
	CreatedMs int64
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

// GetWorkspace returns the workspace with the given ID, or an error wrapping
// ErrNotFound.
func (s *Store) GetWorkspace(ctx context.Context, id string) (*Workspace, error) {
	return s.readWorkspace(ctx, s.Read, id)
}

func (s *Store) readWorkspace(ctx context.Context, q queryRower, id string) (*Workspace, error) {
	var w Workspace
	err := q.QueryRowContext(ctx,
		`SELECT id, root, name, created_ms FROM workspaces WHERE id = ?`, id,
	).Scan(&w.ID, &w.Root, &w.Name, &w.CreatedMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: workspace %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("state: read workspace: %w", err)
	}
	return &w, nil
}

// DeleteWorkspace removes a workspace with everything Artemis manages for it:
// every session, its event log, and its projections, in one transaction. It
// never touches the registered root directory or the user's files in it. Each
// session's deletion is published as its final durable event.
func (s *Store) DeleteWorkspace(ctx context.Context, workspaceID string) error {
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
