package worktree

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ijkzen/artemis/internal/state"
)

// Errors, matched with errors.Is.
var (
	// ErrNotGit reports a workspace that is not a Git work tree. Worktrees are
	// Git-only: a non-Git workspace cannot create one.
	ErrNotGit = errors.New("worktree: the workspace is not a Git repository")
	// ErrRootInsideWorkspace reports a worktrees root configured inside the
	// workspace root. A checkout there would nest in the user's repository.
	ErrRootInsideWorkspace = errors.New("worktree: the worktrees root is inside the workspace")
	// ErrInvalidName reports a name that cannot become a safe path component
	// and branch suffix.
	ErrInvalidName = errors.New("worktree: invalid worktree name")
	// ErrInvalidBase reports a base that is not a commit in the repository.
	ErrInvalidBase = errors.New("worktree: invalid base")
	// ErrDirty reports a worktree with modified or untracked files when the
	// caller did not pass force.
	ErrDirty = errors.New("worktree: the worktree has uncommitted changes")
	// ErrInUse reports a worktree a session is still bound to.
	ErrInUse = errors.New("worktree: a session is using the worktree")
	// ErrUnsafeInclude reports a .worktreeinclude entry or symlink that is
	// outside the workspace or names Git metadata.
	ErrUnsafeInclude = errors.New("worktree: unsafe .worktreeinclude entry")
	// ErrNameExhausted reports that every collision suffix for a name is taken.
	ErrNameExhausted = errors.New("worktree: no free name suffix")
)

// Limits for a worktree name. A name is one path component and the branch
// suffix after artemis/; 48 bytes leaves room for a "-999" collision suffix.
const (
	maxNameLength = 48
	maxAttempts   = 100
)

// Name pattern: a letter or digit first, then letters, digits, dot, underscore,
// and dash. This cannot produce ".", "..", a leading dash, or a separator.
var namePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// windowsReserved are device names a path component cannot use on Windows.
var windowsReserved = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true, "CLOCK$": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// Options configures the worktree manager.
type Options struct {
	// Store is the state store that owns the worktree rows.
	Store *state.Store
	// Dir is the worktrees root, normally <state>/worktrees. It must be
	// outside every workspace root.
	Dir string
	// GitPath overrides the git executable. Empty resolves git from PATH once.
	GitPath string
	// Logger receives diagnostics. Nil means slog.Default.
	Logger *slog.Logger
}

// Manager creates, deletes, lists, and reconciles Artemis worktrees.
type Manager struct {
	store *state.Store
	root  string
	git   *gitRunner
	log   *slog.Logger
}

// New returns a worktree manager and creates its private root.
func New(opts Options) (*Manager, error) {
	if opts.Store == nil {
		return nil, errors.New("worktree: Options.Store is required")
	}
	if opts.Dir == "" {
		return nil, errors.New("worktree: Options.Dir is required")
	}
	raw, err := filepath.Abs(opts.Dir)
	if err != nil {
		return nil, fmt.Errorf("worktree: resolve worktrees root: %w", err)
	}
	// Resolve symlinks without creating anything: the root may turn out to be
	// inside a workspace, in which case Create refuses before touching it.
	root, err := canonicalPath(raw)
	if err != nil {
		return nil, fmt.Errorf("worktree: resolve worktrees root: %w", err)
	}
	noHooks := filepath.Join(root, ".no-hooks")
	git, err := newGitRunner(opts.GitPath, noHooks)
	if err != nil {
		return nil, err
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{store: opts.Store, root: root, git: git, log: logger}, nil
}

// canonicalPath resolves every symlink in path, including in the longest
// existing ancestor when the target itself does not exist. It never creates a
// directory.
func canonicalPath(path string) (string, error) {
	ancestor := path
	var remainder []string
	for {
		if _, err := os.Lstat(ancestor); err == nil {
			resolved, err := filepath.EvalSymlinks(ancestor)
			if err != nil {
				return "", err
			}
			for i := len(remainder) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, remainder[i])
			}
			return resolved, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return "", fmt.Errorf("worktree: cannot resolve %s", path)
		}
		remainder = append(remainder, filepath.Base(ancestor))
		ancestor = parent
	}
}

// ensureRoots creates the private worktrees root and the empty hooks directory
// the hardened environment points core.hooksPath at. Create calls it only
// after confirming the root is outside the workspace.
func (m *Manager) ensureRoots() error {
	if err := os.MkdirAll(m.root, state.DirMode); err != nil {
		return fmt.Errorf("worktree: create worktrees root: %w", err)
	}
	if err := state.SecureDir(m.root); err != nil {
		return err
	}
	noHooks := filepath.Join(m.root, ".no-hooks")
	if err := os.MkdirAll(noHooks, state.DirMode); err != nil {
		return fmt.Errorf("worktree: create hooks directory: %w", err)
	}
	return state.SecureDir(noHooks)
}

// Create makes one ready worktree for the workspace and returns its row. The
// name is a slug: an invalid name is refused, and a name or branch that already
// exists gets a numeric suffix. The checkout is created with --no-checkout and
// populated through checkout-index, so no smudge or clean filter runs; the
// worktree is locked once it is complete, and .worktreeinclude matches are
// copied from the workspace.
func (m *Manager) Create(ctx context.Context, workspaceID, name, base string) (*state.Worktree, error) {
	workspace, err := m.store.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	if err := m.requireGit(ctx, workspace.Root); err != nil {
		return nil, err
	}
	if !validName(name) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidName, name)
	}
	if within(workspace.Root, m.root) {
		return nil, fmt.Errorf("%w: %s is inside %s", ErrRootInsideWorkspace, m.root, workspace.Root)
	}
	if err := m.ensureRoots(); err != nil {
		return nil, err
	}
	commit, err := m.resolveBase(ctx, workspace.Root, base)
	if err != nil {
		return nil, err
	}
	component, err := workspaceComponent(workspace.ID)
	if err != nil {
		return nil, err
	}
	parent := filepath.Join(m.root, component)
	if err := os.MkdirAll(parent, state.DirMode); err != nil {
		return nil, fmt.Errorf("worktree: create workspace root: %w", err)
	}
	if err := state.SecureDir(parent); err != nil {
		return nil, err
	}
	existing, err := m.store.ListWorktrees(ctx, workspace.ID)
	if err != nil {
		return nil, err
	}
	takenBranches := make(map[string]bool, len(existing))
	takenPaths := make(map[string]bool, len(existing))
	for _, row := range existing {
		takenBranches[row.Branch] = true
		takenPaths[filepath.Clean(row.Path)] = true
	}

	for attempt := 0; attempt < maxAttempts; attempt++ {
		slug := candidateName(name, attempt)
		branch := "artemis/" + slug
		if takenBranches[branch] {
			continue
		}
		if err := m.checkBranchFormat(ctx, workspace.Root, branch); err != nil {
			if attempt == 0 {
				return nil, fmt.Errorf("%w: %q", ErrInvalidName, name)
			}
			continue
		}
		path := filepath.Join(parent, slug)
		if within(workspace.Root, path) {
			return nil, fmt.Errorf("%w: %s is inside %s", ErrRootInsideWorkspace, path, workspace.Root)
		}
		if takenPaths[filepath.Clean(path)] {
			continue
		}
		if _, err := os.Lstat(path); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("worktree: inspect target path: %w", err)
		}
		if exists, err := m.branchExists(ctx, workspace.Root, branch); err != nil {
			return nil, err
		} else if exists {
			continue
		}

		row, err := m.store.InsertWorktree(ctx, state.Worktree{
			WorkspaceID: workspace.ID,
			Name:        slug,
			Path:        path,
			Branch:      branch,
			BaseRef:     commit,
			State:       state.WorktreeStateCreating,
		})
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE constraint failed") {
				continue
			}
			return nil, err
		}
		if err := m.add(ctx, workspace.Root, path, branch, commit); err != nil {
			_ = m.store.DeleteWorktreeRow(context.WithoutCancel(ctx), row.ID)
			_ = m.removeWorktree(context.WithoutCancel(ctx), workspace.Root, path, true)
			return nil, err
		}
		if err := m.lock(ctx, workspace.Root, path, "artemis:"+row.ID); err != nil {
			_ = m.removeWorktree(context.WithoutCancel(ctx), workspace.Root, path, true)
			_ = m.store.DeleteWorktreeRow(context.WithoutCancel(ctx), row.ID)
			return nil, err
		}
		if err := m.copyIncludes(ctx, workspace.Root, path); err != nil {
			_ = m.removeWorktree(context.WithoutCancel(ctx), workspace.Root, path, true)
			_ = m.store.DeleteWorktreeRow(context.WithoutCancel(ctx), row.ID)
			return nil, err
		}
		if err := m.store.UpdateWorktreeState(ctx, row.ID, state.WorktreeStateReady); err != nil {
			_ = m.removeWorktree(context.WithoutCancel(ctx), workspace.Root, path, true)
			_ = m.store.DeleteWorktreeRow(context.WithoutCancel(ctx), row.ID)
			return nil, err
		}
		m.log.Info("worktree: created", "workspace", workspace.ID, "worktree", row.ID,
			"branch", branch, "path", path)
		return m.store.GetWorktree(ctx, row.ID)
	}
	return nil, fmt.Errorf("%w: %q", ErrNameExhausted, name)
}

// Delete removes one ready worktree. A dirty worktree — modified or untracked
// files — is refused unless force is set. A session still bound to the
// worktree is always refused; the caller moves it out first. The user's
// repository files, index, and refs are never touched.
func (m *Manager) Delete(ctx context.Context, worktreeID string, force bool) error {
	worktree, err := m.store.GetWorktree(ctx, worktreeID)
	if err != nil {
		return err
	}
	if !within(m.root, filepath.Clean(worktree.Path)) {
		return fmt.Errorf("worktree: refusing to remove %q outside the worktrees root", worktree.Path)
	}
	workspace, err := m.store.GetWorkspace(ctx, worktree.WorkspaceID)
	if err != nil {
		return err
	}
	if err := m.requireGit(ctx, workspace.Root); err != nil {
		return err
	}
	// BeginWorktreeRemoval is the authoritative in-use check. It examines the
	// session directory as well as the administrative binding, in the same
	// transaction that records the removing state, so a session that a fork
	// inherited the directory for (or that just moved) cannot lose its working
	// tree underneath it.
	if worktree, err = m.store.BeginWorktreeRemoval(ctx, worktree.ID); err != nil {
		if errors.Is(err, state.ErrWorktreeInUse) {
			return fmt.Errorf("%w: %v", ErrInUse, err)
		}
		return err
	}
	if _, err := os.Lstat(worktree.Path); errors.Is(err, os.ErrNotExist) {
		m.unlockStale(ctx, workspace.Root, worktree.Path)
		_ = m.prune(ctx, workspace.Root)
		return m.store.DeleteWorktreeRow(ctx, worktree.ID)
	} else if err != nil {
		_ = m.store.UpdateWorktreeState(context.WithoutCancel(ctx), worktree.ID, state.WorktreeStateReady)
		return fmt.Errorf("worktree: inspect worktree: %w", err)
	}
	dirty, err := m.isDirty(ctx, worktree.Path)
	if err != nil {
		_ = m.store.UpdateWorktreeState(context.WithoutCancel(ctx), worktree.ID, state.WorktreeStateReady)
		return err
	}
	if dirty && !force {
		_ = m.store.UpdateWorktreeState(context.WithoutCancel(ctx), worktree.ID, state.WorktreeStateReady)
		return fmt.Errorf("%w: %s", ErrDirty, worktree.Path)
	}
	if err := m.removeWorktree(ctx, workspace.Root, worktree.Path, force); err != nil {
		_ = m.store.UpdateWorktreeState(context.WithoutCancel(ctx), worktree.ID, state.WorktreeStateReady)
		return err
	}
	_ = m.prune(ctx, workspace.Root)
	if err := m.store.DeleteWorktreeRow(ctx, worktree.ID); err != nil {
		return err
	}
	m.log.Info("worktree: deleted", "workspace", worktree.WorkspaceID, "worktree", worktree.ID)
	return nil
}

// List returns the workspace's worktrees, oldest first.
func (m *Manager) List(ctx context.Context, workspaceID string) ([]state.Worktree, error) {
	return m.store.ListWorktrees(ctx, workspaceID)
}

// requireGit reports ErrNotGit for a directory Git does not treat as a work
// tree.
func (m *Manager) requireGit(ctx context.Context, dir string) error {
	out, err := m.git.run(ctx, dir, "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(string(out)) != "true" {
		return fmt.Errorf("%w: %s", ErrNotGit, dir)
	}
	return nil
}

// resolveBase verifies base and returns the commit ID the new worktree starts
// from. An empty base means HEAD.
func (m *Manager) resolveBase(ctx context.Context, dir, base string) (string, error) {
	if base == "" {
		base = "HEAD"
	}
	if strings.HasPrefix(base, "-") || strings.ContainsAny(base, "\x00\n\r") {
		return "", fmt.Errorf("%w: %q", ErrInvalidBase, base)
	}
	out, err := m.git.run(ctx, dir, "rev-parse", "--verify", base+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("%w: %q", ErrInvalidBase, base)
	}
	return strings.TrimSpace(string(out)), nil
}

// checkBranchFormat asks Git whether the final branch name is valid.
func (m *Manager) checkBranchFormat(ctx context.Context, dir, branch string) error {
	if _, err := m.git.run(ctx, dir, "check-ref-format", "--branch", branch); err != nil {
		return err
	}
	return nil
}

// branchExists reports whether the repository already has the branch. A
// missing branch is an empty for-each-ref result, not an error.
func (m *Manager) branchExists(ctx context.Context, dir, branch string) (bool, error) {
	out, err := m.git.run(ctx, dir, "for-each-ref", "--format=%(refname)", "refs/heads/"+branch)
	if err != nil {
		return false, fmt.Errorf("worktree: inspect branch: %w", err)
	}
	return strings.TrimSpace(string(out)) != "", nil
}

// add creates the worktree without a checkout, fills its index from the commit,
// and writes the files with checkout-index. No hook or filter runs: checkout is
// skipped and the hardened environment neutralizes the filter drivers.
func (m *Manager) add(ctx context.Context, repo, path, branch, commit string) error {
	if _, err := m.git.run(ctx, repo, "worktree", "add", "--no-checkout", "--no-track",
		"-b", branch, "--", path, commit); err != nil {
		return fmt.Errorf("worktree: create checkout: %w", err)
	}
	if _, err := m.git.run(ctx, path, "read-tree", commit); err != nil {
		return fmt.Errorf("worktree: fill index: %w", err)
	}
	if _, err := m.git.run(ctx, path, "checkout-index", "-a"); err != nil {
		return fmt.Errorf("worktree: check out files: %w", err)
	}
	return nil
}

// lock locks the worktree with an Artemis reason so Git will not prune it.
func (m *Manager) lock(ctx context.Context, repo, path, reason string) error {
	if _, err := m.git.run(ctx, repo, "worktree", "lock", "--reason", reason, path); err != nil {
		return fmt.Errorf("worktree: lock checkout: %w", err)
	}
	return nil
}

// removeWorktree unlocks and removes one checkout. force removes modified and
// untracked files inside the worktree; it never touches the main repository.
func (m *Manager) removeWorktree(ctx context.Context, repo, path string, force bool) error {
	_, _ = m.git.run(ctx, repo, "worktree", "unlock", "--", path)
	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, "--", path)
	if _, err := m.git.run(ctx, repo, args...); err != nil {
		return fmt.Errorf("worktree: remove checkout: %w", err)
	}
	return nil
}

// prune drops administrative entries for worktrees that have been gone for at
// least a week. It never expires an entry immediately.
func (m *Manager) prune(ctx context.Context, repo string) error {
	if _, err := m.git.run(ctx, repo, "worktree", "prune", "--expire", "1.week.ago"); err != nil {
		return fmt.Errorf("worktree: prune metadata: %w", err)
	}
	return nil
}

// isDirty reports modified, staged, or untracked files in the worktree.
func (m *Manager) isDirty(ctx context.Context, path string) (bool, error) {
	out, err := m.git.run(ctx, path, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return false, fmt.Errorf("worktree: inspect changes: %w", err)
	}
	return len(strings.TrimSpace(string(out))) > 0, nil
}

// candidateName appends the collision suffix: the first attempt is the name
// itself, then -2, -3, and so on. A name at the length limit is trimmed so the
// suffix still fits.
func candidateName(name string, attempt int) string {
	if attempt == 0 {
		return name
	}
	suffix := fmt.Sprintf("-%d", attempt+1)
	base := name
	if maxBase := maxNameLength - len(suffix); len(base) > maxBase {
		if maxBase < 1 {
			return name + suffix
		}
		base = base[:maxBase]
	}
	return base + suffix
}

// validName enforces the path-and-branch name contract.
func validName(name string) bool {
	if name == "" || len(name) > maxNameLength || strings.HasSuffix(name, ".") {
		return false
	}
	if !namePattern.MatchString(name) {
		return false
	}
	base := name
	if index := strings.IndexByte(base, '.'); index >= 0 {
		base = base[:index]
	}
	return !windowsReserved[strings.ToUpper(base)]
}

// safeComponentPattern guards one path component derived from an ID.
var safeComponentPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// workspaceComponent turns a workspace ID into one bounded path component.
// The short form keeps Windows paths small; anything unexpected is hashed
// rather than trusted.
func workspaceComponent(workspaceID string) (string, error) {
	trimmed := strings.TrimPrefix(workspaceID, "ws_")
	if len(trimmed) >= 8 && safeComponentPattern.MatchString(trimmed) {
		return trimmed[:8], nil
	}
	if workspaceID == "" {
		return "", errors.New("worktree: workspace ID is empty")
	}
	digest := sha256.Sum256([]byte(workspaceID))
	return hex.EncodeToString(digest[:4]), nil
}

// within reports whether path is root itself or below it. Both are canonical
// absolute paths.
func within(root, path string) bool {
	if path == root {
		return true
	}
	prefix := root
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	return strings.HasPrefix(path, prefix)
}
