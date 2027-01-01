// Package worktree manages the Git worktrees Artemis creates for sessions.
//
// A worktree is Git-only, lives outside its workspace root, and starts in
// detached HEAD at the requested base commit — it never creates a branch.
// The database row records administrative metadata; Git and the filesystem
// remain the source of truth for the checkout. Every internal Git invocation
// runs in the hardened environment so repository hooks, filters, and
// fsmonitor programs never execute.
package worktree

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/state"
)

// Errors, matched with errors.Is.
var (
	// ErrNotGit reports a workspace that is not a Git work tree.
	ErrNotGit = errors.New("worktree: the workspace is not a Git repository")
	// ErrRootInsideWorkspace reports a worktrees root inside the workspace.
	ErrRootInsideWorkspace = errors.New("worktree: the worktrees root is inside the workspace")
	// ErrInvalidName reports a name that cannot become a safe path component.
	ErrInvalidName = errors.New("worktree: invalid worktree name")
	// ErrInvalidBase reports a base that is not a commit in the repository.
	ErrInvalidBase = errors.New("worktree: invalid base")
	// ErrUnbornHead reports HEAD pointing at an unborn branch with no commit.
	ErrUnbornHead = errors.New("worktree: repository HEAD has no commits")
	// ErrStartRefMissingSubdir reports a workspace subdirectory missing at base.
	ErrStartRefMissingSubdir = errors.New("worktree: start commit does not contain the project subdirectory")
	// ErrGitUnavailable reports git not found on PATH.
	// ErrDirty reports modified or untracked files without force.
	ErrDirty = errors.New("worktree: the worktree has uncommitted changes")
	// ErrInUse reports a worktree a session is still bound to.
	ErrInUse = errors.New("worktree: a session is using the worktree")
	// ErrUnsafeInclude reports an unsafe .worktreeinclude entry.
	ErrUnsafeInclude = errors.New("worktree: unsafe .worktreeinclude entry")
	// ErrCopyFailed reports an .worktreeinclude copy failure.
	ErrCopyFailed = errors.New("worktree: .worktreeinclude copy failed")
	// ErrNameExhausted reports that every collision suffix for a name is taken.
	ErrNameExhausted = errors.New("worktree: no free name suffix")
)

// UnbornHeadError carries the unborn branch name and ref for unborn-head UI.
type UnbornHeadError struct {
	Branch string
	Ref    string
}

func (e *UnbornHeadError) Error() string { return ErrUnbornHead.Error() + ": " + e.Ref }
func (e *UnbornHeadError) Is(target error) bool {
	return target == ErrUnbornHead
}

// Timeouts and naming bounds.
const (
	worktreeAddTimeout    = 10 * time.Minute
	worktreeRemoveTimeout = 5 * time.Minute
	worktreeListTimeout   = 2 * time.Minute
	maxNameLength         = 48
	maxAttempts           = 100
	bucketAttempts        = 64
)

// CreateOptions configures one detached worktree creation.
type CreateOptions struct {
	// Name is an optional path slug. Empty generates a random 4-hex slug.
	Name string
	// Base is a commit-ish ref; empty means HEAD.
	Base string
	// InitializeBranch is the full ref (refs/heads/...) explicitly approved
	// by the user for a CAS-protected empty initial commit on an unborn HEAD.
	InitializeBranch string
	// OnOutput receives human-readable stage lines and git stdout/stderr as
	// they arrive. Optional; called synchronously from Create's goroutine.
	OnOutput func(string)
}

// CreatedWorktree bundles the ready worktree row with orchestration facts.
type CreatedWorktree struct {
	*state.Worktree
	CommitSHA   string
	SessionCwd  string
	CopiedFiles int
	RefLabel    string
}

// Options configures the worktree manager.
type Options struct {
	// Store is the state store that owns the worktree rows.
	Store *state.Store
	// Dir is the worktrees root, normally <state>/worktrees.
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

// New returns a worktree manager and initializes its private paths.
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

func (m *Manager) ensureRoots() error {
	if err := os.MkdirAll(m.root, state.DirMode); err != nil {
		return fmt.Errorf("worktree: create worktrees root: %w", err)
	}
	if err := state.SecureDir(m.root); err != nil {
		return err
	}
	if runtime.GOOS == "darwin" {
		// Keep macOS Spotlight from indexing every worktree checkout (the
		// reference shell writes the same marker file in its worktrees root).
		marker := filepath.Join(m.root, ".metadata_never_index")
		if f, err := os.OpenFile(marker, os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_ = f.Close()
		}
	}
	noHooks := filepath.Join(m.root, ".no-hooks")
	if err := os.MkdirAll(noHooks, state.DirMode); err != nil {
		return fmt.Errorf("worktree: create hooks directory: %w", err)
	}
	return state.SecureDir(noHooks)
}

// Create makes one detached worktree for the workspace and returns it with
// its resolved commit and session working directory. Any failure after the
// checkout directory is allocated rolls back only that new directory and row.
func (m *Manager) Create(ctx context.Context, workspaceID string, opts CreateOptions) (*CreatedWorktree, error) {
	workspace, err := m.store.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	if err := m.requireGit(ctx, workspace.Root); err != nil {
		return nil, err
	}
	if opts.Name != "" && !validName(opts.Name) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidName, opts.Name)
	}
	if within(workspace.Root, m.root) {
		return nil, fmt.Errorf("%w: %s is inside %s", ErrRootInsideWorkspace, m.root, workspace.Root)
	}
	if err := m.ensureRoots(); err != nil {
		return nil, err
	}
	emit := func(text string) {
		if opts.OnOutput != nil {
			opts.OnOutput(text)
		}
	}
	emit("[info] Starting worktree creation (detached)\n")

	sourceRoot, relCwd, err := m.relativeCwd(ctx, workspace.Root)
	if err != nil {
		return nil, err
	}
	baseLabel := strings.TrimSpace(opts.Base)
	if baseLabel == "" {
		baseLabel = "HEAD"
	}
	commit, unbornBranch, err := m.resolveBase(ctx, workspace.Root, opts.Base, relCwd == "")
	if err != nil {
		return nil, err
	}
	if unbornBranch != nil {
		if opts.InitializeBranch == "" || (opts.InitializeBranch != unbornBranch.Ref && opts.InitializeBranch != unbornBranch.Branch) {
			return nil, unbornBranch
		}
		commit, err = m.createEmptyInitialCommit(ctx, workspace.Root, unbornBranch.Ref)
		if err != nil {
			return nil, err
		}
		emit("[info] Created empty initial commit\n")
	}

	if relCwd != "" {
		exists, err := m.isTreeAtCommit(ctx, workspace.Root, commit, relCwd)
		if err != nil {
			return nil, err
		}
		if !exists {
			return nil, fmt.Errorf("%w: %s", ErrStartRefMissingSubdir, relCwd)
		}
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
	takenPaths := make(map[string]bool, len(existing))
	for _, row := range existing {
		takenPaths[filepath.Clean(row.Path)] = true
	}

	slug, path, err := m.allocatePath(parent, opts.Name, takenPaths)
	if err != nil {
		return nil, err
	}
	if within(workspace.Root, path) {
		return nil, fmt.Errorf("%w: %s is inside %s", ErrRootInsideWorkspace, path, workspace.Root)
	}

	row, err := m.store.InsertWorktree(ctx, state.Worktree{
		WorkspaceID: workspace.ID,
		Name:        slug,
		Path:        path,
		Branch:      "",
		BaseRef:     commit,
		RelCwd:      relCwd,
		SourceRoot:  sourceRoot,
		State:       state.WorktreeStateCreating,
	})
	if err != nil {
		return nil, err
	}
	rollback := func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), worktreeRemoveTimeout)
		defer cancel()
		_ = m.removeWorktree(rctx, workspace.Root, path, true)
		_ = m.prune(rctx, workspace.Root)
		_ = m.store.DeleteWorktreeRow(rctx, row.ID)
	}

	if err := m.addDetached(ctx, workspace.Root, path, commit, emit); err != nil {
		rollback()
		return nil, err
	}
	emit("Worktree created at " + path + "\n")
	copied, err := m.copyIncludes(ctx, workspace.Root, path)
	if err != nil {
		rollback()
		return nil, err
	}
	if copied > 0 {
		emit(fmt.Sprintf("Copied %d file(s) from .worktreeinclude\n", copied))
	}
	if err := m.store.UpdateWorktreeState(ctx, row.ID, state.WorktreeStateReady); err != nil {
		rollback()
		return nil, err
	}
	ready, err := m.store.GetWorktree(ctx, row.ID)
	if err != nil {
		return nil, err
	}
	sessionCwd := path
	if relCwd != "" {
		sessionCwd = filepath.Join(path, filepath.FromSlash(relCwd))
	}
	m.log.Info("worktree: created detached checkout", "workspace", workspace.ID,
		"worktree", row.ID, "commit", commit, "path", path)
	return &CreatedWorktree{
		Worktree:    ready,
		CommitSHA:   commit,
		SessionCwd:  sessionCwd,
		CopiedFiles: copied,
		RefLabel:    baseLabel,
	}, nil
}

func (m *Manager) allocatePath(parent, requested string, takenPaths map[string]bool) (string, string, error) {
	if requested != "" {
		for attempt := 0; attempt < maxAttempts; attempt++ {
			slug := candidateName(requested, attempt)
			path := filepath.Join(parent, slug)
			if takenPaths[filepath.Clean(path)] {
				continue
			}
			if _, err := os.Lstat(path); err == nil {
				continue
			} else if !errors.Is(err, os.ErrNotExist) {
				return "", "", err
			}
			return slug, path, nil
		}
		return "", "", fmt.Errorf("%w: %q", ErrNameExhausted, requested)
	}
	for attempt := 0; attempt < bucketAttempts; attempt++ {
		var raw [2]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return "", "", fmt.Errorf("worktree: random slug: %w", err)
		}
		slug := hex.EncodeToString(raw[:])
		path := filepath.Join(parent, slug)
		if takenPaths[filepath.Clean(path)] {
			continue
		}
		if _, err := os.Lstat(path); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", "", err
		}
		return slug, path, nil
	}
	return "", "", ErrNameExhausted
}

// relativeCwd returns the source Git repository toplevel and workspaceRoot's
// slash-separated path inside it, empty when workspaceRoot is the toplevel.
func (m *Manager) relativeCwd(ctx context.Context, workspaceRoot string) (string, string, error) {
	out, err := m.git.run(ctx, workspaceRoot, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", "", fmt.Errorf("%w: resolve repository toplevel: %v", ErrNotGit, err)
	}
	top := strings.TrimSpace(string(out))
	if resolved, rerr := filepath.EvalSymlinks(top); rerr == nil {
		top = resolved
	}
	rel, err := filepath.Rel(top, workspaceRoot)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("worktree: workspace %s is outside repository %s", workspaceRoot, top)
	}
	if rel == "." {
		return top, "", nil
	}
	return top, filepath.ToSlash(rel), nil
}

func (m *Manager) isTreeAtCommit(ctx context.Context, repo, commit, relCwd string) (bool, error) {
	spec := commit + ":" + filepath.ToSlash(relCwd)
	out, err := m.git.run(ctx, repo, "cat-file", "-t", spec)
	if err != nil {
		return false, nil
	}
	return strings.TrimSpace(string(out)) == "tree", nil
}

// resolveBase resolves base (default HEAD) to a commit SHA. When base is HEAD
// and HEAD is unborn in a root repository (relIsRoot true), it returns an
// *UnbornHeadError rather than ErrInvalidBase.
func (m *Manager) resolveBase(ctx context.Context, dir, base string, relIsRoot bool) (string, *UnbornHeadError, error) {
	ref := strings.TrimSpace(base)
	if ref == "" {
		ref = "HEAD"
	}
	if strings.HasPrefix(ref, "-") || strings.ContainsAny(ref, "\x00\n\r") {
		return "", nil, fmt.Errorf("%w: %q", ErrInvalidBase, ref)
	}
	out, err := m.git.run(ctx, dir, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
	if err == nil {
		sha := strings.TrimSpace(string(out))
		if sha != "" {
			return sha, nil, nil
		}
	}
	if ref != "HEAD" || !relIsRoot {
		return "", nil, fmt.Errorf("%w: %q", ErrInvalidBase, ref)
	}
	branchOut, berr := m.git.run(ctx, dir, "symbolic-ref", "--quiet", "HEAD")
	if berr != nil {
		return "", nil, fmt.Errorf("%w: %q", ErrInvalidBase, ref)
	}
	fullRef := strings.TrimSpace(string(branchOut))
	if !strings.HasPrefix(fullRef, "refs/heads/") {
		return "", nil, fmt.Errorf("%w: %q", ErrInvalidBase, ref)
	}
	countOut, cerr := m.git.run(ctx, dir, "for-each-ref", "--count=1", "--format=%(refname)")
	if cerr == nil && strings.TrimSpace(string(countOut)) != "" {
		return "", nil, fmt.Errorf("%w: %q", ErrInvalidBase, ref)
	}
	return "", &UnbornHeadError{Branch: strings.TrimPrefix(fullRef, "refs/heads/"), Ref: fullRef}, nil
}

// createEmptyInitialCommit builds an empty root commit on branchRef using a
// compare-and-swap ref update (empty old value), so a concurrent real initial
// commit is never overwritten and staged files are never committed. Only the
// author/committer roles missing from Git configuration fall back to the
// Artemis identity, for this child process alone.
func (m *Manager) createEmptyInitialCommit(ctx context.Context, repo, branchRef string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, worktreeListTimeout)
	defer cancel()
	treeOut, err := m.git.run(ctx, repo, "mktree")
	if err != nil {
		return "", fmt.Errorf("worktree: mktree: %w", err)
	}
	env := map[string]string{}
	for _, role := range []string{"AUTHOR", "COMMITTER"} {
		name, email, ok := m.gitIdentity(ctx, repo, role)
		if !ok {
			name, email = "Artemis", "artemis@users.invalid"
		}
		env["GIT_"+role+"_NAME"] = name
		env["GIT_"+role+"_EMAIL"] = email
	}
	commitOut, err := m.git.runStream(ctx, repo, worktreeListTimeout, env, nil, "commit-tree", strings.TrimSpace(string(treeOut)), "-m", "Initial commit")
	if err != nil {
		return "", fmt.Errorf("worktree: commit-tree: %w", err)
	}
	commit := strings.TrimSpace(string(commitOut))
	if commit == "" {
		return "", errors.New("worktree: commit-tree returned no commit")
	}
	if _, err := m.git.run(ctx, repo, "update-ref", "-m", "Initial commit", branchRef, commit, ""); err != nil {
		return "", fmt.Errorf("worktree: update-ref initial commit: %w", err)
	}
	return commit, nil
}

// gitIdentity reads one role's identity with the user's normal global config
// (git var executes no hooks or filters), returning ok=false when missing.
func (m *Manager) gitIdentity(ctx context.Context, repo, role string) (string, string, bool) {
	cmdCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := m.git.runWithUserConfig(cmdCtx, repo, "var", "GIT_"+role+"_IDENT")
	if err != nil {
		return "", "", false
	}
	text := strings.TrimSpace(string(out))
	left := strings.IndexByte(text, '<')
	right := strings.IndexByte(text, '>')
	if left < 0 || right <= left+1 {
		return "", "", false
	}
	name := strings.TrimSpace(text[:left])
	email := strings.TrimSpace(text[left+1 : right])
	if name == "" || email == "" {
		return "", "", false
	}
	return name, email, true
}

// Delete removes one worktree directory and its database row. A dirty
// worktree — modified or untracked files — is refused unless force is set.
// A worktree any session still works in is refused. The private branch is
// never created by Artemis, and this never deletes any branch.
func (m *Manager) Delete(ctx context.Context, worktreeID string, force bool) error {
	worktree, err := m.store.GetWorktree(ctx, worktreeID)
	if err != nil {
		return err
	}
	return m.DeleteCheckout(ctx, worktree, force)
}

// DeleteCheckout removes one specific worktree row's checkout. Used by both
// Delete and the creation orchestrator to clean its own unstarted worktree.
func (m *Manager) DeleteCheckout(ctx context.Context, worktree *state.Worktree, force bool) error {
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
	if _, err = m.store.BeginWorktreeRemoval(ctx, worktree.ID); err != nil {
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

func (m *Manager) requireGit(ctx context.Context, dir string) error {
	out, err := m.git.run(ctx, dir, "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(string(out)) != "true" {
		return fmt.Errorf("%w: %s", ErrNotGit, dir)
	}
	return nil
}

func (m *Manager) addDetached(ctx context.Context, repo, path, commit string, emit func(string)) error {
	ctx, cancel := context.WithTimeout(ctx, worktreeAddTimeout)
	defer cancel()
	var onBytes func([]byte)
	if emit != nil {
		onBytes = func(b []byte) { emit(string(b)) }
	}
	if _, err := m.git.runStream(ctx, repo, worktreeAddTimeout, nil, onBytes,
		"worktree", "add", "--no-checkout", "--detach", "--", path, commit); err != nil {
		return fmt.Errorf("worktree add failed: %w", err)
	}
	if _, err := m.git.run(ctx, path, "read-tree", commit); err != nil {
		return fmt.Errorf("fill index: %w", err)
	}
	if _, err := m.git.run(ctx, path, "checkout-index", "-a"); err != nil {
		return fmt.Errorf("checkout files: %w", err)
	}
	return nil
}

func (m *Manager) removeWorktree(ctx context.Context, repo, path string, force bool) error {
	rctx, cancel := context.WithTimeout(ctx, worktreeRemoveTimeout)
	defer cancel()
	_, _ = m.git.run(rctx, repo, "worktree", "unlock", "--", path)
	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, "--", path)
	if _, err := m.git.run(rctx, repo, args...); err != nil {
		return fmt.Errorf("worktree: remove checkout: %w", err)
	}
	return nil
}

func (m *Manager) prune(ctx context.Context, repo string) error {
	if _, err := m.git.run(ctx, repo, "worktree", "prune", "--expire", "1.week.ago"); err != nil {
		return fmt.Errorf("worktree: prune metadata: %w", err)
	}
	return nil
}

func (m *Manager) isDirty(ctx context.Context, path string) (bool, error) {
	out, err := m.git.run(ctx, path, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return false, fmt.Errorf("worktree: inspect changes: %w", err)
	}
	return len(strings.TrimSpace(string(out))) > 0, nil
}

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

var namePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

var windowsReserved = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true, "CLOCK$": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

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

var safeComponentPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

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

// CleanupStaleRows removes only database metadata rows whose checkout
// directory no longer exists and that no session uses. It never deletes any
// directory or branch, and never touches a surviving directory.
func (m *Manager) CleanupStaleRows(ctx context.Context) (int, error) {
	rows, err := m.store.ListWorktrees(ctx, "")
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, row := range rows {
		if _, err := os.Lstat(row.Path); !errors.Is(err, os.ErrNotExist) {
			continue
		}
		used, err := m.store.WorktreePathInUse(ctx, row.Path)
		if err != nil {
			return removed, err
		}
		if used {
			continue
		}
		if err := m.store.DeleteWorktreeRow(ctx, row.ID); err != nil {
			continue
		}
		removed++
	}
	return removed, nil
}
