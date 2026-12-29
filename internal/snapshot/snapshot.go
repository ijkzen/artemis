// Package snapshot captures step-boundary file snapshots of a session
// directory in a separate Git object database.
//
// A snapshot never commits to, writes the index of, or creates a ref in the
// user's repository. The per-directory object database lives under the state
// directory, borrows the source repository's objects through alternates, and
// keeps one persistent index seeded once from the source index. Capture
// refreshes only the session directory's scope incrementally and runs
// `git write-tree` on that persistent index. Every plumbing command runs
// against that database, not the user's repository. Snapshot
// trees are never garbage-collected by Artemis (OpenCode V2 parity, ADR-0021).
// A non-Git directory disables snapshots with ErrDisabled; it never fails a session.
package snapshot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/ijkzen/artemis/internal/childenv"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

const (
	// MaxUntrackedBytes is the per-file cap on an untracked file entering a
	// snapshot. Tracked files have no cap: they are part of the repository.
	MaxUntrackedBytes = 2 << 20 // 2 MiB

	// maxDiffBytes bounds one rendered diff. The file plan still lists every
	// changed file; only the textual diff is clipped.
	maxDiffBytes = 1 << 20
)

// ErrDisabled reports a session directory that is not a Git work tree. It is
// not a failure: the session runs without snapshot capture or change diffs.
var ErrDisabled = errors.New("snapshot: snapshots are disabled for this directory")

// Options configures a snapshot manager.
type Options struct {
	// Dir is the state directory's snapshots root.
	Dir string
	// GitPath overrides the git executable. Empty uses "git" from PATH.
	GitPath string
	// Logger receives diagnostics. Nil means slog.Default.
	Logger *slog.Logger
}

// Manager captures and restores snapshots. Captured trees stay in the
// directory's shadow object database for the lifetime of the state directory;
// Artemis never prunes them.
type Manager struct {
	root string
	git  string
	log  *slog.Logger

	mu    sync.Mutex
	repos map[string]*repoCacheEntry
}

// repoCacheEntry is one refcounted lease entry in m.repos. refs is the number
// of in-flight operations holding repo (each also holds repo.mu only for the
// portions it already locked). retire marks an entry scheduled for removal as
// soon as refs reaches 0. Because map deletion happens ONLY at refs == 0 under
// m.mu and every user holds refs >= 1 for the entire time it touches repo, at
// most ONE *repository instance ever exists per shadow path concurrently —
// preserving Capture's invariant that all in-process index writers share repo.mu
// (and thus never delete each other's live git index.lock). P2-5 / ADR-0034.
type repoCacheEntry struct {
	repo        *repository
	workspaceID string
	refs        int
	retire      bool
}

// Artifact is one captured snapshot: its opaque ID and its Git tree.
type Artifact struct {
	ID     string
	TreeID string
}

// FileChange is one file the worktree changed relative to a snapshot.
type FileChange struct {
	Path   string
	Status string
}

// New returns a snapshot manager. It creates the snapshots root.
func New(opts Options) (*Manager, error) {
	if opts.Dir == "" {
		return nil, errors.New("snapshot: Options.Dir is required")
	}
	root, err := filepath.Abs(opts.Dir)
	if err != nil {
		return nil, fmt.Errorf("snapshot: resolve snapshots root: %w", err)
	}
	if err := os.MkdirAll(root, state.DirMode); err != nil {
		return nil, fmt.Errorf("snapshot: create snapshots root: %w", err)
	}
	if err := state.SecureDir(root); err != nil {
		return nil, err
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	git := opts.GitPath
	if git == "" {
		git = "git"
	}
	return &Manager{
		root:  root,
		git:   git,
		log:   logger,
		repos: map[string]*repoCacheEntry{},
	}, nil
}

// repository is one session directory's snapshot object database. shadow is a
// bare Git directory; worktree is the session directory every returned tree is
// rooted at; sourceRoot is the source worktree root that the persistent index
// paths are relative to; scope is worktree's slash path relative to sourceRoot.
type repository struct {
	shadow     string
	worktree   string
	sourceRoot string
	sourceIdx  string
	scope      string
	mu         sync.Mutex
}

// Available reports whether dir can be snapshotted. It returns ErrDisabled when
// dir is outside a Git work tree and a Git error for anything else.
func (m *Manager) Available(ctx context.Context, dir string) error {
	_, err := m.checkout(ctx, dir)
	return err
}

// Capture records the session directory as a tree in the directory's snapshot
// object database. Only the session scope is refreshed in the persistent shadow
// index; files outside the scope stay in the index but never enter the returned
// tree. Tracked files and non-ignored untracked files are included; an untracked
// file above MaxUntrackedBytes is skipped. The returned ID is opaque; the tree
// ID stays server-side.
func (m *Manager) Capture(ctx context.Context, workspaceID, dir string) (Artifact, error) {
	repo, release, err := m.repository(ctx, workspaceID, dir)
	if err != nil {
		return Artifact{}, err
	}
	defer release()
	repo.mu.Lock()
	defer repo.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Artifact{}, err
	}

	// A crashed git process can leave index.lock behind. In-process index
	// writers all hold repo.mu, and the state directory's single-instance lock
	// excludes another server from these shadow repositories, so a lock found
	// under repo.mu is stale and safe to remove. Git writes index itself through
	// index.lock + atomic rename, so an interrupted capture never truncates index.
	indexPath := filepath.Join(repo.shadow, "index")
	if err := os.Remove(filepath.Join(repo.shadow, "index.lock")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return Artifact{}, fmt.Errorf("snapshot: remove stale index lock: %w", err)
	}

	env, err := m.shadowEnv(repo, indexPath)
	if err != nil {
		return Artifact{}, err
	}
	staged, removed, err := m.refreshScope(ctx, repo, env)
	if err != nil {
		return Artifact{}, err
	}
	fullTree, err := m.run(ctx, repo.sourceRoot, env, nil, "write-tree")
	if err != nil {
		return Artifact{}, fmt.Errorf("snapshot: write tree: %w", err)
	}
	treeID, err := m.scopeTree(ctx, repo, env, strings.TrimSpace(string(fullTree)))
	if err != nil {
		return Artifact{}, err
	}
	artifact := Artifact{
		ID:     protocol.NewID(protocol.PrefixSnapshot),
		TreeID: treeID,
	}
	m.log.Debug("snapshot: captured", "directory", dir, "snapshot", artifact.ID,
		"staged", staged, "removed", removed)
	return artifact, nil
}

// refreshScope updates only repo.scope in the persistent shadow index. It uses
// hash-object --no-filters and update-index --index-info instead of `git add` so
// repository-configured clean filters never run; `git rm --cached` only removes
// index entries and touches neither worktree files nor clean filters.
func (m *Manager) refreshScope(ctx context.Context, repo *repository, env []string) (int, int, error) {
	scopePathspec := "."
	if repo.scope != "" && repo.scope != "." {
		scopePathspec = ":(top,literal)" + repo.scope
	}
	trackedOut, err := m.run(ctx, repo.sourceRoot, env, nil,
		"diff-files", "--name-only", "-z", "--no-ext-diff", "--", scopePathspec)
	if err != nil {
		return 0, 0, fmt.Errorf("snapshot: list changed tracked files: %w", err)
	}
	untrackedOut, err := m.run(ctx, repo.sourceRoot, env, nil,
		"ls-files", "--others", "--exclude-standard", "-z", "--", scopePathspec)
	if err != nil {
		return 0, 0, fmt.Errorf("snapshot: list untracked files: %w", err)
	}
	sourceEnv, err := m.sourceEnv()
	if err != nil {
		return 0, 0, err
	}

	untrackedSet := map[string]bool{}
	for _, path := range splitNUL(untrackedOut) {
		untrackedSet[path] = true
	}
	// Files already in the shadow index are not in shadow ls-files --others, so
	// also consult the source index to keep the 2 MiB cap on source-untracked
	// files that grew past it after an earlier capture.
	sourceUntrackedOut, err := m.run(ctx, repo.sourceRoot, sourceEnv, nil,
		"ls-files", "--others", "--exclude-standard", "-z", "--", scopePathspec)
	if err != nil {
		return 0, 0, fmt.Errorf("snapshot: list source untracked files: %w", err)
	}
	for _, path := range splitNUL(sourceUntrackedOut) {
		untrackedSet[path] = true
	}
	candidateSet := map[string]bool{}
	for _, path := range splitNUL(trackedOut) {
		candidateSet[path] = true
	}
	for _, path := range splitNUL(untrackedOut) {
		candidateSet[path] = true
	}
	if len(candidateSet) == 0 {
		return 0, 0, nil
	}
	candidates := make([]string, 0, len(candidateSet))
	for path := range candidateSet {
		candidates = append(candidates, path)
	}
	sort.Strings(candidates)

	ignoredSet := map[string]bool{}
	var ignoreInput bytes.Buffer
	for _, path := range candidates {
		ignoreInput.WriteString(path)
		ignoreInput.WriteByte(0)
	}
	ignoredOut, err := m.run(ctx, repo.sourceRoot, sourceEnv, ignoreInput.Bytes(),
		"check-ignore", "--no-index", "-z", "--stdin")
	if err != nil {
		var exitErr *exec.ExitError
		// check-ignore exits 1 when no path is ignored.
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
			return 0, 0, fmt.Errorf("snapshot: check ignored files: %w", err)
		}
	} else {
		for _, path := range splitNUL(ignoredOut) {
			ignoredSet[path] = true
		}
	}

	var files []fileEntry
	removeSet := map[string]bool{}
	for _, path := range candidates {
		if ignoredSet[path] {
			removeSet[path] = true
			continue
		}
		full := filepath.Join(repo.sourceRoot, filepath.FromSlash(path))
		info, err := os.Lstat(full)
		if errors.Is(err, os.ErrNotExist) {
			removeSet[path] = true
			continue
		}
		if err != nil {
			return 0, 0, fmt.Errorf("snapshot: stat %s: %w", path, err)
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			files = append(files, fileEntry{path: path, mode: "120000"})
		case info.Mode().IsRegular():
			if untrackedSet[path] && info.Size() > MaxUntrackedBytes {
				removeSet[path] = true
				continue
			}
			mode := "100644"
			if info.Mode()&0o111 != 0 {
				mode = "100755"
			}
			files = append(files, fileEntry{path: path, regular: true, mode: mode})
		default:
			removeSet[path] = true
		}
	}

	stageSet := make(map[string]bool, len(files))
	for _, file := range files {
		stageSet[file.path] = true
	}
	entries, err := m.hashFiles(ctx, repo, env, repo.sourceRoot, files)
	if err != nil {
		return 0, 0, err
	}
	hashedSet := make(map[string]bool, len(entries))
	if len(entries) > 0 {
		var input bytes.Buffer
		for _, entry := range entries {
			hashedSet[entry.path] = true
			_, _ = fmt.Fprintf(&input, "%s %s\t%s\x00", entry.mode, entry.hash, entry.path)
		}
		if _, err := m.run(ctx, repo.sourceRoot, env, input.Bytes(), "update-index", "--add", "-z", "--index-info"); err != nil {
			return 0, 0, fmt.Errorf("snapshot: update index: %w", err)
		}
	}
	// A file that vanished between Lstat and hashing was dropped by hashFiles;
	// drop its stale index entry too.
	for path := range stageSet {
		if !hashedSet[path] {
			removeSet[path] = true
		}
	}

	if len(removeSet) > 0 {
		remove := make([]string, 0, len(removeSet))
		for path := range removeSet {
			remove = append(remove, path)
		}
		sort.Strings(remove)
		var input bytes.Buffer
		for _, path := range remove {
			input.WriteString(":(literal)")
			input.WriteString(path)
			input.WriteByte(0)
		}
		if _, err := m.run(ctx, repo.sourceRoot, env, input.Bytes(),
			"rm", "--cached", "-q", "-f", "--ignore-unmatch", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return 0, 0, fmt.Errorf("snapshot: remove stale index entries: %w", err)
		}
	}
	return len(entries), len(removeSet), nil
}

// scopeTree extracts the session scope's subtree from the full persistent-index
// tree, so ChangedFiles, Diff, and Restore keep seeing paths relative to the
// session directory even though the index also holds out-of-scope entries.
func (m *Manager) scopeTree(ctx context.Context, repo *repository, env []string, fullTree string) (string, error) {
	if repo.scope == "" || repo.scope == "." {
		return fullTree, nil
	}
	out, err := m.run(ctx, repo.sourceRoot, env, nil, "ls-tree", "-z", fullTree, "--", repo.scope)
	if err != nil {
		return "", fmt.Errorf("snapshot: locate scope subtree: %w", err)
	}
	record, _, _ := strings.Cut(string(out), "\x00")
	meta, _, _ := strings.Cut(record, "\t")
	fields := strings.Fields(meta)
	if len(fields) == 3 && fields[0] == "040000" && fields[1] == "tree" {
		return fields[2], nil
	}
	empty, err := m.run(ctx, repo.sourceRoot, env, []byte{}, "mktree")
	if err != nil {
		return "", fmt.Errorf("snapshot: write empty scope tree: %w", err)
	}
	return strings.TrimSpace(string(empty)), nil
}

func splitNUL(raw []byte) []string {
	var out []string
	for _, part := range bytes.Split(raw, []byte{0}) {
		if len(part) > 0 {
			out = append(out, string(part))
		}
	}
	return out
}

// ChangedFiles lists the files that differ between two trees in from→to order.
// Status is added, modified, or deleted.
func (m *Manager) ChangedFiles(ctx context.Context, workspaceID, dir, fromTree, toTree string) ([]FileChange, error) {
	repo, release, err := m.repository(ctx, workspaceID, dir)
	if err != nil {
		return nil, err
	}
	defer release()
	changes, err := m.diffEntries(ctx, repo, fromTree, toTree)
	if err != nil {
		return nil, err
	}
	out := make([]FileChange, 0, len(changes))
	for _, entry := range changes {
		out = append(out, FileChange{Path: entry.path, Status: entry.status})
	}
	return out, nil
}

// Diff renders a unified diff from fromTree to toTree. Binary files appear as
// a Git binary marker; the output is clipped at maxDiffBytes.
func (m *Manager) Diff(ctx context.Context, workspaceID, dir, fromTree, toTree string) (string, error) {
	repo, release, err := m.repository(ctx, workspaceID, dir)
	if err != nil {
		return "", err
	}
	defer release()
	env, err := m.shadowEnv(repo, "")
	if err != nil {
		return "", err
	}
	out, err := m.run(ctx, dir, env, nil,
		"diff-tree", "-r", "-p", "--no-commit-id", "--no-renames", "--no-color",
		"--no-ext-diff", "--no-textconv", fromTree, toTree)
	if err != nil {
		return "", fmt.Errorf("snapshot: diff trees: %w", err)
	}
	if len(out) > maxDiffBytes {
		out = append(out[:maxDiffBytes], []byte("\n[... diff truncated ...]\n")...)
	}
	return string(out), nil
}

// Restore makes the worktree match toTree, applying the from→to plan. It never
// touches the user's index or HEAD. It is a low-level manager primitive kept
// for future snapshot tooling; the current Runtime never calls it to roll back
// a session.
func (m *Manager) Restore(ctx context.Context, workspaceID, dir, fromTree, toTree string) error {
	repo, release, err := m.repository(ctx, workspaceID, dir)
	if err != nil {
		return err
	}
	defer release()
	if fromTree == toTree {
		return nil
	}
	changes, err := m.diffEntries(ctx, repo, fromTree, toTree)
	if err != nil {
		return err
	}
	env, err := m.shadowEnv(repo, "")
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(repo.worktree)
	if err != nil {
		return fmt.Errorf("snapshot: open session directory: %w", err)
	}
	defer func() { _ = root.Close() }()

	for _, entry := range changes {
		relative, err := localPath(entry.path)
		if err != nil {
			return err
		}
		switch entry.status {
		case "deleted":
			if err := root.RemoveAll(relative); err != nil {
				return fmt.Errorf("snapshot: remove %s: %w", entry.path, err)
			}
		default:
			if err := m.restoreFile(ctx, root, repo, env, relative, entry); err != nil {
				return err
			}
		}
	}
	return nil
}

// restoreFile writes one changed file. Symlinks are recreated, regular files
// are streamed from the blob into a fresh file, and an existing entry at the
// path is removed first so a symlink is never followed.
func (m *Manager) restoreFile(ctx context.Context, root *os.Root, repo *repository, env []string, relative string, entry diffEntry) error {
	if parent := filepath.Dir(relative); parent != "." && parent != "" {
		if err := root.MkdirAll(parent, 0o755); err != nil {
			return fmt.Errorf("snapshot: create %s: %w", parent, err)
		}
	}
	info, err := root.Lstat(relative)
	if err == nil && info.IsDir() {
		if err := root.RemoveAll(relative); err != nil {
			return fmt.Errorf("snapshot: replace directory %s: %w", relative, err)
		}
	}

	if entry.mode == "120000" {
		target, err := m.run(ctx, repo.worktree, env, nil, "cat-file", "blob", entry.hash)
		if err != nil {
			return fmt.Errorf("snapshot: read link %s: %w", entry.path, err)
		}
		if err := root.Remove(relative); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("snapshot: replace %s: %w", entry.path, err)
		}
		if err := root.Symlink(string(target), relative); err != nil {
			return fmt.Errorf("snapshot: write link %s: %w", entry.path, err)
		}
		return nil
	}

	perm := os.FileMode(0o644)
	if entry.mode == "100755" {
		perm = 0o755
	}
	if err := root.Remove(relative); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("snapshot: replace %s: %w", entry.path, err)
	}
	file, err := root.OpenFile(relative, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return fmt.Errorf("snapshot: create %s: %w", entry.path, err)
	}
	cmd := exec.CommandContext(ctx, m.git, "cat-file", "blob", entry.hash)
	cmd.Dir = repo.worktree
	cmd.Env = env
	cmd.Stdout = file
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	closeErr := file.Close()
	if runErr != nil {
		_ = root.Remove(relative)
		return fmt.Errorf("snapshot: restore %s: %w: %s", entry.path, runErr, strings.TrimSpace(stderr.String()))
	}
	if closeErr != nil {
		return fmt.Errorf("snapshot: close %s: %w", entry.path, closeErr)
	}
	if err := root.Chmod(relative, perm); err != nil {
		return fmt.Errorf("snapshot: set mode %s: %w", entry.path, err)
	}
	return nil
}

// sourceCheckout locates the source repository's worktree root, object store,
// and index.
type sourceCheckout struct {
	objects string
	root    string
	index   string
}

// checkout validates that dir is a Git work tree and returns its source paths.
func (m *Manager) checkout(ctx context.Context, dir string) (sourceCheckout, error) {
	env, err := m.sourceEnv()
	if err != nil {
		return sourceCheckout{}, err
	}
	out, err := m.run(ctx, dir, env, nil, "rev-parse", "--is-inside-work-tree")
	if err != nil {
		return sourceCheckout{}, fmt.Errorf("%w: %s is not inside a Git work tree: %w", ErrDisabled, dir, err)
	}
	if strings.TrimSpace(string(out)) != "true" {
		return sourceCheckout{}, fmt.Errorf("%w: %s is not inside a Git work tree", ErrDisabled, dir)
	}
	paths, err := m.run(ctx, dir, env, nil,
		"rev-parse", "--show-toplevel", "--path-format=absolute", "--git-path", "objects", "--git-path", "index")
	if err != nil {
		return sourceCheckout{}, fmt.Errorf("%w: cannot locate the repository paths", ErrDisabled)
	}
	lines := strings.Split(strings.TrimSpace(string(paths)), "\n")
	if len(lines) != 3 || strings.TrimSpace(lines[0]) == "" || strings.TrimSpace(lines[1]) == "" {
		return sourceCheckout{}, fmt.Errorf("%w: unexpected repository paths", ErrDisabled)
	}
	return sourceCheckout{
		root:    strings.TrimSpace(lines[0]),
		objects: strings.TrimSpace(lines[1]),
		index:   strings.TrimSpace(lines[2]),
	}, nil
}

// repository acquires a leased reference to the initialized shadow repository
// for dir. Caller must call release() once when finished (defer release()).
// Holding refs >= 1 for the whole use of repo guarantees the map entry is not
// removed while any operation still references this *repository instance.
func (m *Manager) repository(ctx context.Context, workspaceID, dir string) (*repository, func(), error) {
	source, err := m.checkout(ctx, dir)
	if err != nil {
		return nil, nil, err
	}
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("snapshot: resolve session directory: %w", err)
	}
	sourceRoot := source.root
	if resolved, err := filepath.EvalSymlinks(sourceRoot); err == nil {
		sourceRoot = resolved
	}
	rel, err := filepath.Rel(sourceRoot, canonical)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, nil, fmt.Errorf("snapshot: session directory %s is outside source work tree %s", canonical, sourceRoot)
	}
	scope := filepath.ToSlash(rel)
	if scope == "" {
		scope = "."
	}
	shadow := m.shadowDirFor(workspaceID, canonical)
	key := shadow

	m.mu.Lock()
	defer m.mu.Unlock()
	entry := m.repos[key]
	if entry == nil {
		repo := &repository{
			shadow:     shadow,
			worktree:   canonical,
			sourceRoot: sourceRoot,
			sourceIdx:  source.index,
			scope:      scope,
		}
		if err := m.initRepository(ctx, repo, source.objects); err != nil {
			return nil, nil, err
		}
		entry = &repoCacheEntry{repo: repo, workspaceID: workspaceID}
		m.repos[key] = entry
	}
	entry.refs++
	// Even if entry.retire is true (ForgetScope ran while busy), we still lease
	// this SAME instance rather than creating a second *repository for the same
	// shadow dir. Entry is deleted only when refs drops back to 0.
	released := false
	release := func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if released {
			return
		}
		released = true
		entry.refs--
		if entry.refs == 0 && entry.retire {
			if m.repos[key] == entry {
				delete(m.repos, key)
			}
		}
	}
	return entry.repo, release, nil
}

func (m *Manager) shadowDirFor(workspaceID, canonical string) string {
	digest := sha256.Sum256([]byte(canonical))
	return filepath.Join(m.root, safeComponent(workspaceID), hex.EncodeToString(digest[:8]))
}

// ForgetScope retires the cached repository handle for one session directory.
// If no operation is using it (refs == 0) it is removed from the cache map
// immediately; otherwise it is marked retire and removed the moment its last
// user releases. Disk shadow git objects are never touched (ADR-0021), and a
// future Capture for a still-existing session can idempotently recreate the
// entry from the existing on-disk repo and persistent index.
func (m *Manager) ForgetScope(workspaceID, dir string) {
	if m == nil || dir == "" {
		return
	}
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		abs, aerr := filepath.Abs(dir)
		if aerr != nil {
			return
		}
		canonical = abs
	}
	key := m.shadowDirFor(workspaceID, canonical)
	m.mu.Lock()
	defer m.mu.Unlock()
	if entry := m.repos[key]; entry != nil {
		entry.retire = true
		if entry.refs == 0 {
			delete(m.repos, key)
		}
	}
}

// ForgetWorkspace retires all cached repository handles belonging to a deleted
// workspace in one pass under m.mu (active operations hold refs and finish on
// their already-leased repo pointers before entries disappear).
func (m *Manager) ForgetWorkspace(workspaceID string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, entry := range m.repos {
		if entry.workspaceID == workspaceID {
			entry.retire = true
			if entry.refs == 0 {
				delete(m.repos, key)
			}
		}
	}
}

// CachedRepositories returns the current number of cached repository entries
// in the manager (observability and lifecycle tests; O(1) under m.mu).
func (m *Manager) CachedRepositories() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.repos)
}

// safeComponent turns a workspace ID into one path element. IDs are normally
// server-minted; anything else is hashed rather than trusted.
var safeComponentPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func safeComponent(value string) string {
	if safeComponentPattern.MatchString(value) {
		return value
	}
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:8])
}

// initRepository creates the bare object database, points alternates at the
// source repository, and writes a local config that disables every
// repository-controlled execution hook.
func (m *Manager) initRepository(ctx context.Context, repo *repository, objects string) error {
	if err := os.MkdirAll(repo.shadow, state.DirMode); err != nil {
		return fmt.Errorf("snapshot: create object database: %w", err)
	}
	if err := state.SecureDir(repo.shadow); err != nil {
		return err
	}
	head := filepath.Join(repo.shadow, "HEAD")
	if _, err := os.Stat(head); errors.Is(err, os.ErrNotExist) {
		env, err := m.sourceEnv()
		if err != nil {
			return err
		}
		format := "sha1"
		if out, err := m.run(ctx, repo.worktree, env, nil, "rev-parse", "--show-object-format"); err == nil {
			if value := strings.TrimSpace(string(out)); value != "" {
				format = value
			}
		}
		if _, err := m.run(ctx, repo.worktree, env, nil, "init", "--bare", "--quiet",
			"--template=", "--object-format="+format, repo.shadow); err != nil {
			return fmt.Errorf("snapshot: initialize object database: %w", err)
		}
	}
	alternatesDir := filepath.Join(repo.shadow, "objects", "info")
	if err := os.MkdirAll(alternatesDir, state.DirMode); err != nil {
		return fmt.Errorf("snapshot: create alternates directory: %w", err)
	}
	if err := os.WriteFile(filepath.Join(alternatesDir, "alternates"), []byte(objects+"\n"), state.FileMode); err != nil {
		return fmt.Errorf("snapshot: write alternates: %w", err)
	}
	env, err := m.sourceEnv()
	if err != nil {
		return err
	}
	config := filepath.Join(repo.shadow, "config")
	for key, value := range map[string]string{
		"core.hooksPath":        filepath.Join(repo.shadow, "no-hooks"),
		"core.fsmonitor":        "false",
		"core.splitIndex":       "false",
		"gc.auto":               "0",
		"maintenance.auto":      "false",
		"core.logAllRefUpdates": "false",
		"commit.gpgSign":        "false",
		"tag.gpgSign":           "false",
		"credential.helper":     "",
	} {
		if _, err := m.run(ctx, repo.worktree, env, nil,
			"config", "--file", config, key, value); err != nil {
			return fmt.Errorf("snapshot: configure object database: %w", err)
		}
	}
	return m.seedIndex(ctx, repo)
}

// seedIndex initializes the persistent shadow index once by copying the source
// index. The copy lands through a rename so a crash cannot leave a truncated
// index; later captures reuse the existing index untouched. Unmerged stages in
// a copied source index are cleared so `git write-tree` never fails on conflicts
// outside the session scope; the current scope is re-staged at stage 0 on every
// Capture.
func (m *Manager) seedIndex(ctx context.Context, repo *repository) error {
	indexPath := filepath.Join(repo.shadow, "index")
	if _, err := os.Stat(indexPath); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("snapshot: stat persistent index: %w", err)
	}
	src, err := os.Open(repo.sourceIdx)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("snapshot: open source index: %w", err)
	}
	defer func() { _ = src.Close() }()

	tmp, err := os.CreateTemp(repo.shadow, ".artemis-tmp-index-*")
	if err != nil {
		return fmt.Errorf("snapshot: create index seed temporary: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if _, err := io.Copy(tmp, src); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("snapshot: copy source index: %w", err)
	}
	if err := tmp.Chmod(state.FileMode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("snapshot: chmod index seed: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("snapshot: close index seed: %w", err)
	}
	if err := os.Rename(tmpPath, indexPath); err != nil {
		return fmt.Errorf("snapshot: install persistent index: %w", err)
	}

	env, err := m.shadowEnv(repo, indexPath)
	if err != nil {
		return err
	}
	unmerged, err := m.run(ctx, repo.sourceRoot, env, nil, "ls-files", "-u", "-z", "--", ".")
	if err != nil {
		return fmt.Errorf("snapshot: list unmerged index entries: %w", err)
	}
	seen := map[string]bool{}
	var input bytes.Buffer
	for _, record := range splitNUL(unmerged) {
		_, path, ok := strings.Cut(record, "\t")
		if !ok || seen[path] {
			continue
		}
		seen[path] = true
		input.WriteString(":(literal)")
		input.WriteString(path)
		input.WriteByte(0)
	}
	if input.Len() > 0 {
		if _, err := m.run(ctx, repo.sourceRoot, env, input.Bytes(),
			"rm", "--cached", "-q", "-f", "--ignore-unmatch", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return fmt.Errorf("snapshot: clear unmerged seed entries: %w", err)
		}
	}
	return nil
}

// fileEntry is one file selected for capture.
type fileEntry struct {
	path    string
	regular bool
	mode    string
	hash    string
}

// hashFiles writes each selected file's content into the object database and
// fills in its object ID.
func (m *Manager) hashFiles(ctx context.Context, repo *repository, env []string, dir string, files []fileEntry) ([]fileEntry, error) {
	var regular, links []int
	for i := range files {
		if files[i].regular {
			regular = append(regular, i)
		} else {
			links = append(links, i)
		}
	}
	// One hash-object call for the regular files; a path containing a newline
	// cannot ride --stdin-paths and falls back to one call per file.
	var batched []int
	var input bytes.Buffer
	for _, index := range regular {
		path := files[index].path
		if strings.ContainsAny(path, "\n\r") {
			continue
		}
		input.WriteString(path)
		input.WriteByte('\n')
		batched = append(batched, index)
	}
	if len(batched) > 0 {
		out, err := m.run(ctx, dir, env, input.Bytes(), "hash-object", "-w", "--no-filters", "--stdin-paths")
		if err != nil {
			// A file that vanished between listing and hashing fails the
			// batch. Retry one by one so the rest of the snapshot survives.
			for _, index := range batched {
				if err := m.hashRegular(ctx, dir, env, &files[index]); err != nil {
					return nil, err
				}
			}
		} else {
			hashes := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
			if len(hashes) != len(batched) {
				return nil, fmt.Errorf("snapshot: hashed %d files, wanted %d", len(hashes), len(batched))
			}
			for i, index := range batched {
				files[index].hash = hashes[i]
			}
		}
	}
	for _, index := range regular {
		if files[index].hash != "" || files[index].path == "" {
			continue
		}
		if err := m.hashRegular(ctx, dir, env, &files[index]); err != nil {
			return nil, err
		}
	}
	for _, index := range links {
		target, err := os.Readlink(filepath.Join(dir, filepath.FromSlash(files[index].path)))
		if errors.Is(err, os.ErrNotExist) {
			files[index].path = ""
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("snapshot: read link %s: %w", files[index].path, err)
		}
		hash, err := m.run(ctx, dir, env, []byte(target), "hash-object", "-w", "--no-filters", "--stdin")
		if err != nil {
			return nil, fmt.Errorf("snapshot: hash link %s: %w", files[index].path, err)
		}
		files[index].hash = strings.TrimSpace(string(hash))
	}

	out := files[:0]
	for _, file := range files {
		if file.path == "" {
			continue
		}
		out = append(out, file)
	}
	return out, nil
}

// hashRegular hashes one regular file. A file that disappeared since the
// listing is dropped from the snapshot instead of failing it.
func (m *Manager) hashRegular(ctx context.Context, dir string, env []string, file *fileEntry) error {
	hash, err := m.run(ctx, dir, env, nil, "hash-object", "-w", "--no-filters", "--", file.path)
	if err != nil {
		if _, statErr := os.Lstat(filepath.Join(dir, filepath.FromSlash(file.path))); errors.Is(statErr, os.ErrNotExist) {
			file.path = ""
			return nil
		}
		return fmt.Errorf("snapshot: hash %s: %w", file.path, err)
	}
	file.hash = strings.TrimSpace(string(hash))
	return nil
}

// diffEntry is one raw git diff entry.
type diffEntry struct {
	path   string
	status string
	mode   string
	hash   string
}

// diffEntries parses `git diff-tree --raw -z` from fromTree to toTree.
func (m *Manager) diffEntries(ctx context.Context, repo *repository, fromTree, toTree string) ([]diffEntry, error) {
	env, err := m.shadowEnv(repo, "")
	if err != nil {
		return nil, err
	}
	out, err := m.run(ctx, repo.worktree, env, nil,
		"diff-tree", "-r", "-z", "--no-renames", "--raw", fromTree, toTree)
	if err != nil {
		return nil, fmt.Errorf("snapshot: diff trees: %w", err)
	}
	var entries []diffEntry
	parts := bytes.Split(out, []byte{0})
	for i := 0; i < len(parts); i++ {
		meta := strings.TrimSpace(string(parts[i]))
		if !strings.HasPrefix(meta, ":") || i+1 >= len(parts) {
			continue
		}
		fields := strings.Fields(meta[1:])
		if len(fields) != 5 {
			return nil, fmt.Errorf("snapshot: malformed diff entry %q", meta)
		}
		path := string(parts[i+1])
		i++
		status := "modified"
		switch fields[4][0] {
		case 'A':
			status = "added"
		case 'D':
			status = "deleted"
		}
		entries = append(entries, diffEntry{
			path:   path,
			status: status,
			mode:   fields[1],
			hash:   fields[3],
		})
	}
	return entries, nil
}

// sourceEnv is the hardened environment for commands that inspect the user's
// repository: nothing may redirect Git at another repository or run a hook.
func (m *Manager) sourceEnv() ([]string, error) {
	return m.gitEnv(nil, "")
}

// shadowEnv runs Git against the snapshot object database only. GIT_DIR is the
// shadow directory and GIT_WORK_TREE is the source work tree root (which the
// persistent index paths are relative to); the user's index, HEAD, refs, and
// object database are never write targets.
func (m *Manager) shadowEnv(repo *repository, index string) ([]string, error) {
	return m.gitEnv(repo, index)
}

// gitEnv builds the hardened environment for one git invocation. repo may be
// nil for a command that inspects the source repository; index sets
// GIT_INDEX_FILE to the persistent shadow index.
func (m *Manager) gitEnv(repo *repository, index string) ([]string, error) {
	gitConfig := [][2]string{
		{"core.fsmonitor", "false"},
		{"gc.auto", "0"},
		{"maintenance.auto", "false"},
		{"credential.helper", ""},
		{"commit.gpgSign", "false"},
		{"tag.gpgSign", "false"},
		{"protocol.allow", "never"},
	}
	values := map[string]string{
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_GLOBAL":   os.DevNull,
		"GIT_OPTIONAL_LOCKS":  "0",
		"GIT_TERMINAL_PROMPT": "0",
		"GIT_ATTR_NOSYSTEM":   "1",
		"GIT_AUTHOR_NAME":     "Artemis",
		"GIT_AUTHOR_EMAIL":    "snapshots@artemis.invalid",
		"GIT_COMMITTER_NAME":  "Artemis",
		"GIT_COMMITTER_EMAIL": "snapshots@artemis.invalid",
	}
	if repo != nil {
		gitConfig = append(gitConfig, [2]string{"core.hooksPath", filepath.Join(repo.shadow, "no-hooks")})
		values["GIT_DIR"] = repo.shadow
		if repo.sourceRoot != "" {
			values["GIT_WORK_TREE"] = repo.sourceRoot
		} else {
			values["GIT_WORK_TREE"] = repo.worktree
		}
	}
	if index != "" {
		values["GIT_INDEX_FILE"] = index
	}
	// Set the GIT_CONFIG_* overrides through values so withEnv's stripping of
	// inherited GIT_CONFIG_COUNT / GIT_CONFIG_KEY_* / GIT_CONFIG_VALUE_* removes
	// only inherited entries and keeps these command-level overrides.
	for i, kv := range gitConfig {
		values[fmt.Sprintf("GIT_CONFIG_KEY_%d", i)] = kv[0]
		values[fmt.Sprintf("GIT_CONFIG_VALUE_%d", i)] = kv[1]
	}
	values["GIT_CONFIG_COUNT"] = strconv.Itoa(len(gitConfig))
	env := childenv.Build(os.Environ(), childenv.Options{})
	return withEnv(env, values), nil
}

// inheritedGitVars are stripped from every environment. A server launched with
// one of them set must not aim snapshot plumbing at a different repository.
var inheritedGitVars = map[string]bool{
	"GIT_DIR":                          true,
	"GIT_WORK_TREE":                    true,
	"GIT_INDEX_FILE":                   true,
	"GIT_OBJECT_DIRECTORY":             true,
	"GIT_ALTERNATE_OBJECT_DIRECTORIES": true,
	"GIT_COMMON_DIR":                   true,
	"GIT_NAMESPACE":                    true,
	"GIT_CEILING_DIRECTORIES":          true,
	"GIT_CONFIG":                       true,
	"GIT_CONFIG_COUNT":                 true,
	"GIT_CONFIG_PARAMETERS":            true,
}

// withEnv returns env with inherited Git overrides removed and values set.
func withEnv(env []string, values map[string]string) []string {
	out := make([]string, 0, len(env)+len(values))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if _, replace := values[key]; replace {
			continue
		}
		if inheritedGitVars[key] {
			continue
		}
		if strings.HasPrefix(key, "GIT_CONFIG_KEY_") || strings.HasPrefix(key, "GIT_CONFIG_VALUE_") {
			continue
		}
		out = append(out, entry)
	}
	for key, value := range values {
		out = append(out, key+"="+value)
	}
	sort.Strings(out)
	return out
}

// run executes one git command in dir. stdin, when non-nil, is the command's
// input. A failure includes the bounded stderr text.
func (m *Manager) run(ctx context.Context, dir string, env []string, stdin []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, m.git, args...)
	cmd.Dir = dir
	cmd.Env = env
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if len(detail) > 512 {
			detail = detail[:512] + "..."
		}
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, detail)
	}
	return stdout.Bytes(), nil
}

// localPath validates a Git tree path and returns it in the platform form.
func localPath(path string) (string, error) {
	if path == "" || filepath.IsAbs(path) {
		return "", fmt.Errorf("snapshot: unsafe path %q", path)
	}
	cleaned := filepath.Clean(filepath.FromSlash(path))
	if cleaned == "." || cleaned == ".." ||
		strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("snapshot: unsafe path %q", path)
	}
	return cleaned, nil
}
