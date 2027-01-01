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
	// ErrWorkspaceExists is a legacy error kept for callers matching old store
	// behavior; multi-root projects no longer reject a shared directory.
	ErrWorkspaceExists = errors.New("state: a workspace is already registered for this root")
	// ErrRootInvalid reports a root that is not an existing directory.
	ErrRootInvalid = errors.New("state: workspace root must be an existing directory")
	// ErrInvalidPrimaryRoot reports a primaryRoot that is not among roots.
	ErrInvalidPrimaryRoot = errors.New("state: primary root must be one of the project roots")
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

// DefaultProjectName is the server-side fallback name for a 0-root project
// when neither name nor defaultName is supplied.
const DefaultProjectName = "New project"

// WorkspaceRoot is one project directory in stored order.
type WorkspaceRoot struct {
	Root      string
	IsPrimary bool
}

// Workspace is one project container with a stable ID and 0..n roots. Root is
// the primary root (or "" for a 0-root project) and always equals the entry
// marked IsPrimary in Roots.
type Workspace struct {
	ID         string
	Root       string
	Roots      []WorkspaceRoot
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

// WorkspaceCreate describes a new project with 0..n roots. Roots takes
// precedence when non-nil; otherwise a non-empty Root is the single root.
type WorkspaceCreate struct {
	Root        string
	Roots       []string
	PrimaryRoot string
	Name        string
	DefaultName string
}

// WorkspaceUpdate is one optimistic display-name, roots, or primary-root
// update. Root (legacy relocation) rebases session directories beneath the
// old primary root; Roots/PrimaryRoot never touch existing session directories.
type WorkspaceUpdate struct {
	BaseRevision int64
	Name         *string
	Root         *string
	Roots        *[]string
	PrimaryRoot  *string
}

// RegisterWorkspace registers one directory root as a single-root workspace.
// Multiple workspaces may share the same canonical root.
func (s *Store) RegisterWorkspace(ctx context.Context, root string) (*Workspace, error) {
	return s.CreateWorkspace(ctx, WorkspaceCreate{Roots: []string{root}})
}

// CreateWorkspace creates a project with 0..n canonical roots (deduplicated
// in order, nested roots allowed) and one primary root. It always creates a
// new workspace row and never reuses an existing one.
func (s *Store) CreateWorkspace(ctx context.Context, input WorkspaceCreate) (*Workspace, error) {
	rawRoots := input.Roots
	if rawRoots == nil && input.Root != "" {
		rawRoots = []string{input.Root}
	}
	roots, err := canonicalRootsDedup(rawRoots)
	if err != nil {
		return nil, err
	}
	primary, err := resolveCreatePrimary(roots, input.PrimaryRoot)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(input.Name)
	custom := name != ""
	if !custom {
		name = autoProjectName(roots, input.DefaultName)
	}
	workspace := &Workspace{
		ID:         protocol.NewID(protocol.PrefixWorkspace),
		Root:       primary,
		Name:       name,
		CustomName: custom,
		Revision:   1,
		CreatedMs:  nowMs(),
	}
	err = s.write(ctx, func(ctx context.Context, w *writeTx) error {
		workspace.Name = uniqueWorkspaceName(ctx, w.tx, workspace.Name, workspace.ID)
		if s.SchemaVersion >= 24 {
			_, err = w.tx.ExecContext(ctx, `
				INSERT INTO workspaces (id, root, name, created_ms, name_custom) VALUES (?, ?, ?, ?, ?)`,
				workspace.ID, workspace.Root, workspace.Name, workspace.CreatedMs, workspace.CustomName,
			)
		} else {
			_, err = w.tx.ExecContext(ctx,
				`INSERT INTO workspaces (id, root, name, created_ms) VALUES (?, ?, ?, ?)`,
				workspace.ID, workspace.Root, workspace.Name, workspace.CreatedMs,
			)
		}
		if err != nil {
			return fmt.Errorf("state: create workspace: %w", err)
		}
		if s.SchemaVersion >= workspaceRootsSchemaVersion {
			if err := writeWorkspaceRootRows(ctx, w.tx, workspace.ID, roots, primary); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetWorkspace(ctx, workspace.ID)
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
			if existing.Root != canonical || existing.Name != looseWorkspaceName {
				if _, err := w.tx.ExecContext(ctx,
					`UPDATE workspaces SET root = ?, name = ?, name_custom = 0, revision = revision + 1 WHERE id = ?`,
					canonical, looseWorkspaceName, protocol.LooseWorkspaceID,
				); err != nil {
					return fmt.Errorf("state: update loose workspace: %w", err)
				}
			}
		} else {
			if _, err := w.tx.ExecContext(ctx,
				`INSERT INTO workspaces (id, root, name, created_ms) VALUES (?, ?, ?, ?)`,
				protocol.LooseWorkspaceID, canonical, looseWorkspaceName, nowMs(),
			); err != nil {
				return fmt.Errorf("state: create loose workspace: %w", err)
			}
		}
		if s.SchemaVersion >= workspaceRootsSchemaVersion {
			return writeWorkspaceRootRows(ctx, w.tx, protocol.LooseWorkspaceID, []string{canonical}, canonical)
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

func (s *Store) readWorkspace(ctx context.Context, q queryContextRower, id string) (*Workspace, error) {
	var w Workspace
	var err error
	switch {
	case s.SchemaVersion >= 37:
		err = q.QueryRowContext(ctx,
			`SELECT id, root, name, name_custom, revision, created_ms, model FROM workspaces WHERE id = ?`, id,
		).Scan(&w.ID, &w.Root, &w.Name, &w.CustomName, &w.Revision, &w.CreatedMs, &w.Model)
	case s.SchemaVersion >= 24:
		err = q.QueryRowContext(ctx,
			`SELECT id, root, name, name_custom, revision, created_ms FROM workspaces WHERE id = ?`, id,
		).Scan(&w.ID, &w.Root, &w.Name, &w.CustomName, &w.Revision, &w.CreatedMs)
	default:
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
	if err := attachWorkspaceRoots(ctx, q, s.SchemaVersion, []*Workspace{&w}); err != nil {
		return nil, err
	}
	return &w, nil
}

// UpdateWorkspace applies an optimistic name, roots, primary-root, or legacy
// root-relocation update. Editing Roots or PrimaryRoot never rebases session
// directories; legacy Root relocation appends session.moved for directories
// beneath the old primary root.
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
		next.Roots = append([]WorkspaceRoot(nil), before.Roots...)

		if update.Roots != nil || update.PrimaryRoot != nil || update.Root != nil {
			var rawRoots []string
			switch {
			case update.Roots != nil:
				rawRoots = *update.Roots
			default:
				rawRoots = WorkspaceRootPaths(&next)
			}
			var explicitPrimary string
			if update.PrimaryRoot != nil {
				explicitPrimary = strings.TrimSpace(*update.PrimaryRoot)
			}
			legacyRelocatePrimary := ""
			if update.Root != nil {
				// Legacy single-root relocation replaces the primary root in
				// its stored slot while keeping the remaining roots.
				canonical, cerr := canonicalRoot(*update.Root)
				if cerr != nil {
					return cerr
				}
				legacyRelocatePrimary = canonical
				replaced := false
				replacedRoots := make([]string, 0, len(rawRoots)+1)
				for _, r := range rawRoots {
					if r == before.Root && !replaced {
						replacedRoots = append(replacedRoots, canonical)
						replaced = true
					} else {
						replacedRoots = append(replacedRoots, r)
					}
				}
				if !replaced {
					replacedRoots = append([]string{canonical}, replacedRoots...)
				}
				rawRoots = replacedRoots
			}
			roots, rerr := canonicalRootsDedup(rawRoots)
			if rerr != nil {
				return rerr
			}
			newPrimary := legacyRelocatePrimary
			if update.Root == nil {
				primary, perr := resolveUpdatePrimary(roots, explicitPrimary, before.Root)
				if perr != nil {
					return perr
				}
				newPrimary = primary
			}
			if newPrimary != "" && !containsString(roots, newPrimary) {
				return fmt.Errorf("%w: %s", ErrInvalidPrimaryRoot, newPrimary)
			}
			next.Root = newPrimary
			next.Roots = make([]WorkspaceRoot, 0, len(roots))
			for _, r := range roots {
				next.Roots = append(next.Roots, WorkspaceRoot{Root: r, IsPrimary: r == newPrimary})
			}
		}

		if update.Name != nil {
			trimmed := strings.TrimSpace(*update.Name)
			next.CustomName = trimmed != ""
			if trimmed != "" {
				next.Name = trimmed
			}
		}
		if !next.CustomName {
			if len(next.Roots) > 0 {
				next.Name = filepath.Base(next.Roots[0].Root)
			} else if next.Name == "" {
				next.Name = DefaultProjectName
			}
		}
		if next.Name == "" {
			next.Name = DefaultProjectName
		}
		next.Name = uniqueWorkspaceName(ctx, w.tx, next.Name, id)

		rootsChanged := next.Root != before.Root || !sameWorkspaceRoots(before.Roots, next.Roots)
		nameChanged := next.Name != before.Name || next.CustomName != before.CustomName
		if !rootsChanged && !nameChanged {
			previous, current = before, before
			return nil
		}
		next.Revision++
		if _, err = w.tx.ExecContext(ctx, `
			UPDATE workspaces SET root = ?, name = ?, name_custom = ?, revision = ? WHERE id = ?`,
			next.Root, next.Name, next.CustomName, next.Revision, id,
		); err != nil {
			return fmt.Errorf("state: update workspace: %w", err)
		}
		if rootsChanged && s.SchemaVersion >= workspaceRootsSchemaVersion {
			if err := writeWorkspaceRootRows(ctx, w.tx, id, nextRootPaths(next.Roots), next.Root); err != nil {
				return err
			}
		}
		if update.Root != nil && next.Root != before.Root && before.Root != "" {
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
		reloaded, rerr := s.readWorkspace(ctx, w.tx, id)
		if rerr != nil {
			return rerr
		}
		previous, current = before, reloaded
		return nil
	})
	return previous, current, err
}

// EnsureProjectPrimaryRoot ensures a 0-root project has its server-managed
// default root at `<stateDir>/workspaces/<id>` and returns the up-to-date
// workspace. created reports whether this call initialized the root. A
// configured primary root is only read, never recreated on disk.
func (s *Store) EnsureProjectPrimaryRoot(ctx context.Context, workspaceID string) (ws *Workspace, created bool, err error) {
	if s.SchemaVersion < workspaceRootsSchemaVersion {
		ws, err = s.GetWorkspace(ctx, workspaceID)
		return ws, false, err
	}
	err = s.write(ctx, func(ctx context.Context, w *writeTx) error {
		before, err := s.readWorkspace(ctx, w.tx, workspaceID)
		if err != nil {
			return err
		}
		if before.Root != "" && len(before.Roots) > 0 {
			ws, created = before, false
			return nil
		}
		dir := filepath.Join(s.Dir, "workspaces", workspaceID)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("state: create default project root: %w", err)
		}
		canonical, err := canonicalRoot(dir)
		if err != nil {
			return err
		}
		if len(before.Roots) == 0 {
			if _, err := w.tx.ExecContext(ctx, `
				INSERT INTO workspace_roots (workspace_id, root_path, position, is_primary) VALUES (?, ?, 0, 1)`,
				workspaceID, canonical,
			); err != nil {
				return fmt.Errorf("state: insert initialized project root: %w", err)
			}
		} else {
			// Defensive: keep only the existing primary marking if rows exist.
			canonical = before.Root
		}
		if _, err := w.tx.ExecContext(ctx, `
			UPDATE workspaces SET root = ?, revision = revision + 1 WHERE id = ?`,
			canonical, workspaceID,
		); err != nil {
			return fmt.Errorf("state: update workspace primary root: %w", err)
		}
		reloaded, err := s.readWorkspace(ctx, w.tx, workspaceID)
		if err != nil {
			return err
		}
		ws, created = reloaded, true
		return nil
	})
	return ws, created, err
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
