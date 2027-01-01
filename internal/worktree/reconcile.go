package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ijkzen/artemis/internal/state"
)

// Orphan kinds reported by Reconcile. The database row stays the source of
// truth: a report names the disagreement; it never invents state from Git or
// the filesystem.
const (
	// OrphanMissingDirectory is a ready row whose checkout no longer exists.
	OrphanMissingDirectory = "missing_directory"
	// OrphanMissingGitWorktree is a ready row Git no longer lists.
	OrphanMissingGitWorktree = "missing_git_worktree"
	// OrphanUnrecorded is a Git worktree under the Artemis root with no row.
	OrphanUnrecorded = "unrecorded_worktree"
	// OrphanInterruptedCreate is a row left creating by a crash.
	OrphanInterruptedCreate = "interrupted_create"
	// OrphanInterruptedDelete is a row left removing by a crash.
	OrphanInterruptedDelete = "interrupted_delete"
	// OrphanWorkspaceNotGit is a row whose workspace is no longer a Git work
	// tree.
	OrphanWorkspaceNotGit = "workspace_not_git"
	// OrphanWorkspaceUnavailable is a row whose workspace root is gone.
	OrphanWorkspaceUnavailable = "workspace_unavailable"
	// OrphanOutsideRoot is a row whose path is outside the Artemis root.
	OrphanOutsideRoot = "outside_root"
	// OrphanGitError is a workspace whose Git metadata could not be listed.
	OrphanGitError = "git_error"
)

// Orphan is one disagreement between a worktree row, Git, and the filesystem.
// It carries identifiers and paths only; startup logs it and serving
// continues.
type Orphan struct {
	Kind        string
	WorkspaceID string
	WorktreeID  string
	Path        string
	Detail      string
}

// Reconcile compares every worktree row with `git worktree list` and the
// filesystem. It reports orphans without deleting user data, unlocks stale
// Artemis locks, and prunes only entries Git has considered gone for a week.
// Every Git call uses the hardened environment, so a hostile repository's
// hooks, filters, fsmonitor, or diff programs never run.
func (m *Manager) Reconcile(ctx context.Context) ([]Orphan, error) {
	_, _ = m.CleanupStaleRows(ctx)
	rows, err := m.store.ListWorktrees(ctx, "")
	if err != nil {
		return nil, err
	}
	byWorkspace := map[string][]state.Worktree{}
	for _, row := range rows {
		byWorkspace[row.WorkspaceID] = append(byWorkspace[row.WorkspaceID], row)
	}
	// Every registered workspace is scanned, not only those with rows: an
	// unrecorded checkout under the Artemis root is an orphan even when the
	// database has no row for its workspace at all.
	var workspaces []string
	seen := map[string]bool{}
	cursor := ""
	for {
		page, next, err := m.store.ListWorkspaces(ctx, cursor, 200)
		if err != nil {
			return nil, err
		}
		for _, workspace := range page {
			if !seen[workspace.ID] {
				seen[workspace.ID] = true
				workspaces = append(workspaces, workspace.ID)
			}
		}
		if next == "" {
			break
		}
		cursor = next
	}
	for _, row := range rows {
		if !seen[row.WorkspaceID] {
			seen[row.WorkspaceID] = true
			workspaces = append(workspaces, row.WorkspaceID)
		}
	}
	sort.Strings(workspaces)

	var report []Orphan
	for _, workspaceID := range workspaces {
		workspace, err := m.store.GetWorkspace(ctx, workspaceID)
		if err != nil {
			if errors.Is(err, state.ErrNotFound) {
				continue
			}
			return nil, err
		}
		if info, err := os.Stat(workspace.Root); err != nil || !info.IsDir() {
			for _, row := range byWorkspace[workspaceID] {
				report = append(report, Orphan{
					Kind: OrphanWorkspaceUnavailable, WorkspaceID: workspaceID,
					WorktreeID: row.ID, Path: row.Path, Detail: "workspace root is unavailable",
				})
			}
			continue
		}
		gitWorktrees, err := m.listWorktrees(ctx, workspace.Root)
		if err != nil {
			if errors.Is(err, ErrNotGit) {
				for _, row := range byWorkspace[workspaceID] {
					report = append(report, Orphan{
						Kind: OrphanWorkspaceNotGit, WorkspaceID: workspaceID,
						WorktreeID: row.ID, Path: row.Path,
					})
				}
				continue
			}
			m.log.Warn("worktree: reconcile could not list Git worktrees",
				"workspace", workspaceID, "error", err)
			for _, row := range byWorkspace[workspaceID] {
				report = append(report, Orphan{
					Kind: OrphanGitError, WorkspaceID: workspaceID,
					WorktreeID: row.ID, Path: row.Path, Detail: err.Error(),
				})
			}
			continue
		}

		gitByPath := make(map[string]gitWorktree, len(gitWorktrees))
		for _, worktree := range gitWorktrees {
			gitByPath[filepath.Clean(worktree.Path)] = worktree
		}
		known := make(map[string]bool, len(byWorkspace[workspaceID]))
		for _, row := range byWorkspace[workspaceID] {
			known[filepath.Clean(row.Path)] = true
			if !within(m.root, filepath.Clean(row.Path)) {
				report = append(report, Orphan{
					Kind: OrphanOutsideRoot, WorkspaceID: workspaceID,
					WorktreeID: row.ID, Path: row.Path,
				})
				continue
			}
			switch row.State {
			case state.WorktreeStateCreating:
				report = append(report, Orphan{
					Kind: OrphanInterruptedCreate, WorkspaceID: workspaceID,
					WorktreeID: row.ID, Path: row.Path,
				})
				m.unlockStale(ctx, workspace.Root, row.Path)
				continue
			case state.WorktreeStateRemoving:
				report = append(report, Orphan{
					Kind: OrphanInterruptedDelete, WorkspaceID: workspaceID,
					WorktreeID: row.ID, Path: row.Path,
				})
				m.unlockStale(ctx, workspace.Root, row.Path)
				continue
			}
			if _, err := os.Stat(row.Path); errors.Is(err, os.ErrNotExist) {
				report = append(report, Orphan{
					Kind: OrphanMissingDirectory, WorkspaceID: workspaceID,
					WorktreeID: row.ID, Path: row.Path,
				})
				continue
			} else if err != nil {
				report = append(report, Orphan{
					Kind: OrphanGitError, WorkspaceID: workspaceID,
					WorktreeID: row.ID, Path: row.Path, Detail: err.Error(),
				})
				continue
			}
			if _, ok := gitByPath[filepath.Clean(row.Path)]; !ok {
				report = append(report, Orphan{
					Kind: OrphanMissingGitWorktree, WorkspaceID: workspaceID,
					WorktreeID: row.ID, Path: row.Path,
				})
			}
		}
		for _, worktree := range gitWorktrees {
			if !within(m.root, filepath.Clean(worktree.Path)) {
				continue
			}
			if known[filepath.Clean(worktree.Path)] {
				continue
			}
			report = append(report, Orphan{
				Kind: OrphanUnrecorded, WorkspaceID: workspaceID,
				Path: worktree.Path,
			})
			if worktree.Locked && strings.HasPrefix(worktree.LockReason, "artemis:") {
				m.unlockStale(ctx, workspace.Root, worktree.Path)
			}
		}
		// Prune only metadata Git itself has considered gone for a week. A
		// just-vanished directory stays listed for the next sweep.
		_ = m.prune(ctx, workspace.Root)
	}

	sort.Slice(report, func(i, j int) bool {
		if report[i].Kind != report[j].Kind {
			return report[i].Kind < report[j].Kind
		}
		return report[i].Path < report[j].Path
	})
	for _, orphan := range report {
		m.log.Warn("worktree: reconcile found an orphan",
			"kind", orphan.Kind, "workspace", orphan.WorkspaceID,
			"worktree", orphan.WorktreeID, "path", orphan.Path, "detail", orphan.Detail)
	}
	return report, nil
}

// gitWorktree is one entry of `git worktree list --porcelain -z`.
type gitWorktree struct {
	Path       string
	Branch     string
	Locked     bool
	LockReason string
	Detached   bool
}

// listWorktrees parses the repository's worktree metadata with the hardened
// environment. It never checks out, filters, or runs a hook.
func (m *Manager) listWorktrees(ctx context.Context, repo string) ([]gitWorktree, error) {
	if err := m.requireGit(ctx, repo); err != nil {
		return nil, err
	}
	out, err := m.git.run(ctx, repo, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, fmt.Errorf("worktree: list checkouts: %w", err)
	}
	var worktrees []gitWorktree
	var current gitWorktree
	flush := func() {
		if current.Path != "" {
			worktrees = append(worktrees, current)
		}
		current = gitWorktree{}
	}
	for _, raw := range bytes.Split(out, []byte{0}) {
		text := string(raw)
		switch {
		case text == "":
			flush()
		case strings.HasPrefix(text, "worktree "):
			current.Path = strings.TrimPrefix(text, "worktree ")
		case strings.HasPrefix(text, "branch "):
			current.Branch = strings.TrimPrefix(strings.TrimPrefix(text, "branch "), "refs/heads/")
		case text == "detached":
			current.Detached = true
		case text == "locked":
			current.Locked = true
		case strings.HasPrefix(text, "locked "):
			current.Locked = true
			current.LockReason = strings.TrimPrefix(text, "locked ")
		}
	}
	flush()
	return worktrees, nil
}

// unlockStale removes an Artemis lock from a checkout the reconciler is about
// to prune. A failure is diagnostic only; the checkout stays locked.
func (m *Manager) unlockStale(ctx context.Context, repo, path string) {
	if _, err := m.git.run(ctx, repo, "worktree", "unlock", "--", path); err != nil {
		m.log.Debug("worktree: unlock stale checkout", "path", path, "error", err)
	}
}
