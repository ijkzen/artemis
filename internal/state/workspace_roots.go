package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ijkzen/artemis/protocol"
)

// attachWorkspaceRoots loads workspace_roots for the given workspaces in one
// query (ordered by position) and attaches them to each workspace's Roots.
const workspaceRootsSchemaVersion = 40

func attachWorkspaceRoots(ctx context.Context, q queryContextRower, schemaVersion int64, workspaces []*Workspace) error {
	if len(workspaces) == 0 {
		return nil
	}
	if schemaVersion < workspaceRootsSchemaVersion {
		for _, w := range workspaces {
			w.Roots = []WorkspaceRoot{}
			if w.Root != "" {
				w.Roots = []WorkspaceRoot{{Root: w.Root, IsPrimary: true}}
			}
		}
		return nil
	}
	byID := make(map[string]bool, len(workspaces))
	placeholders := make([]string, 0, len(workspaces))
	args := make([]any, 0, len(workspaces))
	seen := make(map[string]bool, len(workspaces))
	for _, w := range workspaces {
		w.Roots = nil
		if !seen[w.ID] {
			seen[w.ID] = true
			byID[w.ID] = true
			placeholders = append(placeholders, "?")
			args = append(args, w.ID)
		}
	}
	query := `SELECT workspace_id, root_path, is_primary FROM workspace_roots WHERE workspace_id IN (` +
		strings.Join(placeholders, ", ") + `) ORDER BY workspace_id, position`
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("state: query workspace roots: %w", err)
	}
	defer func() { _ = rows.Close() }()
	grouped := make(map[string][]WorkspaceRoot, len(byID))
	for rows.Next() {
		var workspaceID, rootPath string
		var isPrimary bool
		if err := rows.Scan(&workspaceID, &rootPath, &isPrimary); err != nil {
			return fmt.Errorf("state: scan workspace root: %w", err)
		}
		grouped[workspaceID] = append(grouped[workspaceID], WorkspaceRoot{Root: rootPath, IsPrimary: isPrimary})
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("state: iterate workspace roots: %w", err)
	}
	// Assign to every passed pointer; never leave a nil slice for wire JSON.
	for _, w := range workspaces {
		roots := grouped[w.ID]
		if roots == nil {
			roots = []WorkspaceRoot{}
		}
		w.Roots = roots
	}
	return nil
}

// writeWorkspaceRootRows replaces a workspace's root rows in position order
// with primary marked. primary must be "" (only for 0 roots) or a member of roots.
func writeWorkspaceRootRows(ctx context.Context, tx *sql.Tx, workspaceID string, roots []string, primary string) error {
	if primary != "" && !containsString(roots, primary) {
		return fmt.Errorf("%w: %s", ErrInvalidPrimaryRoot, primary)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM workspace_roots WHERE workspace_id = ?`, workspaceID); err != nil {
		return fmt.Errorf("state: delete old workspace roots: %w", err)
	}
	for i, r := range roots {
		isPrimary := 0
		if r == primary {
			isPrimary = 1
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO workspace_roots (workspace_id, root_path, position, is_primary) VALUES (?, ?, ?, ?)`,
			workspaceID, r, i, isPrimary,
		); err != nil {
			return fmt.Errorf("state: insert workspace root: %w", err)
		}
	}
	return nil
}

// canonicalRootsDedup canonicalizes every path with canonicalRoot and removes
// duplicate canonical paths preserving first-seen order. Nested paths are
// allowed. Empty/nil input returns a non-nil empty slice.
func canonicalRootsDedup(raw []string) ([]string, error) {
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		if strings.TrimSpace(item) == "" {
			return nil, fmt.Errorf("%w: the path is empty", ErrRootInvalid)
		}
		canonical, err := canonicalRoot(item)
		if err != nil {
			return nil, err
		}
		if !seen[canonical] {
			seen[canonical] = true
			out = append(out, canonical)
		}
	}
	return out, nil
}

// resolveCreatePrimary picks the primary among already-canonical roots.
func resolveCreatePrimary(roots []string, explicit string) (string, error) {
	explicit = strings.TrimSpace(explicit)
	if explicit != "" {
		cp := explicit
		if canon, err := canonicalRoot(explicit); err == nil {
			cp = canon
		}
		if !containsString(roots, cp) {
			return "", fmt.Errorf("%w: %s", ErrInvalidPrimaryRoot, explicit)
		}
		return cp, nil
	}
	if len(roots) > 0 {
		return roots[0], nil
	}
	return "", nil
}

// resolveUpdatePrimary implements ZCode's primary fallback on already-canonical
// roots: explicit primary if valid, else old primary if still present, else
// roots[0], else "" for 0 roots.
func resolveUpdatePrimary(roots []string, explicit, oldPrimary string) (string, error) {
	if strings.TrimSpace(explicit) != "" {
		cp := explicit
		if canon, err := canonicalRoot(explicit); err == nil {
			cp = canon
		}
		if !containsString(roots, cp) {
			return "", fmt.Errorf("%w: %s", ErrInvalidPrimaryRoot, explicit)
		}
		return cp, nil
	}
	if oldPrimary != "" && containsString(roots, oldPrimary) {
		return oldPrimary, nil
	}
	if len(roots) > 0 {
		return roots[0], nil
	}
	return "", nil
}

// WorkspaceRootPaths returns the workspace's roots in position order.
func WorkspaceRootPaths(w *Workspace) []string {
	if w == nil {
		return nil
	}
	if len(w.Roots) > 0 {
		out := make([]string, 0, len(w.Roots))
		for _, r := range w.Roots {
			out = append(out, r.Root)
		}
		return out
	}
	if w.Root != "" {
		return []string{w.Root}
	}
	return nil
}

// MatchWorkspaceRoot resolves rootParam to one of the workspace's canonical
// roots, returning "" when it names none of them (path never built from input).
func MatchWorkspaceRoot(w *Workspace, rootParam string) string {
	if w == nil || strings.TrimSpace(rootParam) == "" {
		return ""
	}
	clean := filepath.Clean(strings.TrimSpace(rootParam))
	candidates := []string{clean}
	if abs, err := filepath.Abs(clean); err == nil {
		candidates = append(candidates, abs)
		if resolved, err := filepath.EvalSymlinks(abs); err == nil {
			candidates = append(candidates, resolved)
		}
	}
	for _, r := range WorkspaceRootPaths(w) {
		for _, c := range candidates {
			if r == c {
				return r
			}
		}
	}
	return ""
}

func autoProjectName(roots []string, defaultName string) string {
	if len(roots) > 0 {
		return filepath.Base(roots[0])
	}
	if name := strings.TrimSpace(defaultName); name != "" {
		return name
	}
	return DefaultProjectName
}

func uniqueWorkspaceName(ctx context.Context, tx *sql.Tx, base, selfID string) string {
	loopCtx := ctx
	for suffix := 1; ; suffix++ {
		candidate := base
		if suffix > 1 {
			candidate = fmt.Sprintf("%s (%d)", base, suffix)
		}
		var exists int
		err := tx.QueryRowContext(loopCtx, `
			SELECT 1 FROM workspaces WHERE name = ? AND id <> ? AND id <> ?`,
			candidate, selfID, protocol.LooseWorkspaceID,
		).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return candidate
		}
		if err != nil {
			// Fail closed on the caller's name if the probe cannot run; the
			// write itself surfaces any real transaction failure next.
			return candidate
		}
	}
}

func nextRootPaths(roots []WorkspaceRoot) []string {
	out := make([]string, 0, len(roots))
	for _, r := range roots {
		out = append(out, r.Root)
	}
	return out
}

func sameWorkspaceRoots(a, b []WorkspaceRoot) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

// AdditionalDirectories derives the session's additional working directories:
// project roots minus the session's own directory. For managed worktree
// sessions roots inside sourceRoot (the source Git repository toplevel) map
// into the worktree checkout (mapProjectRootsIntoWorktree) and only existing
// mapped directories are kept; the source main checkout is never an additional
// directory of a worktree session.
func AdditionalDirectories(roots []string, sessionDir, worktreeRoot, sourceRoot string) []string {
	sessionClean := filepath.Clean(sessionDir)
	out := make([]string, 0, len(roots))
	seen := make(map[string]bool, len(roots))
	add := func(p string) {
		clean := filepath.Clean(p)
		if clean == sessionClean || seen[clean] {
			return
		}
		seen[clean] = true
		out = append(out, clean)
	}
	if worktreeRoot == "" {
		for _, r := range roots {
			if strings.TrimSpace(r) != "" {
				add(r)
			}
		}
		return out
	}
	for _, r := range roots {
		if strings.TrimSpace(r) == "" {
			continue
		}
		mapped := r
		if sourceRoot != "" {
			if rel, ok := relativePathInside(sourceRoot, r); ok {
				mapped = filepath.Join(worktreeRoot, rel)
			}
		}
		info, err := os.Stat(mapped)
		if err != nil || !info.IsDir() {
			continue
		}
		add(mapped)
	}
	return out
}

// SessionAdditionalDirectories resolves a session's additional working
// directories using its workspace's current roots and worktree sourceRoot.
func (s *Store) SessionAdditionalDirectories(ctx context.Context, workspace *Workspace, session *Session) ([]string, error) {
	if workspace == nil || session == nil {
		return nil, nil
	}
	sourceRoot := ""
	if session.WorktreeRoot != "" {
		var sr string
		err := s.Read.QueryRowContext(ctx, `
			SELECT COALESCE(source_root, '') FROM worktrees
			WHERE workspace_id = ? AND path = ?
			ORDER BY created_ms DESC LIMIT 1`,
			workspace.ID, session.WorktreeRoot,
		).Scan(&sr)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("state: read worktree source root: %w", err)
		}
		if sr != "" {
			sourceRoot = sr
		} else {
			sourceRoot = workspace.Root
		}
	}
	return AdditionalDirectories(WorkspaceRootPaths(workspace), session.Directory, session.WorktreeRoot, sourceRoot), nil
}

// relativePathInside returns r's relative path from root when r is root or
// beneath root, false when r escapes root.
func relativePathInside(root, path string) (string, bool) {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	return rel, true
}
