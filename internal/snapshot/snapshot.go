// Package snapshot captures step-boundary file snapshots of a session
// directory in a separate Git object database.
//
// A snapshot never commits to, writes the index of, or creates a ref in the
// user's repository. The per-directory object database lives under the state
// directory, borrows the source repository's objects through alternates, and
// is written through a temporary index with `git write-tree`. Every plumbing
// command runs against that database, not the user's repository. A non-Git
// directory disables snapshots with ErrDisabled; it never fails a session.
package snapshot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ijkzen/artemis/internal/childenv"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

const (
	// MaxUntrackedBytes is the per-file cap on an untracked file entering a
	// snapshot. Tracked files have no cap: they are part of the repository.
	MaxUntrackedBytes = 2 << 20 // 2 MiB

	// DefaultRetentionSteps keeps the snapshots of the newest steps per
	// session. Two snapshots belong to one step.
	DefaultRetentionSteps = 50
	// DefaultRetentionAge keeps snapshots younger than this.
	DefaultRetentionAge = 7 * 24 * time.Hour

	// maxDiffBytes bounds one rendered diff. The file plan still lists every
	// changed file; only the textual diff is clipped.
	maxDiffBytes = 1 << 20
)

// ErrDisabled reports a session directory that is not a Git work tree. It is
// not a failure: the session runs without snapshots and revert is unavailable.
var ErrDisabled = errors.New("snapshot: snapshots are disabled for this directory")

// Options configures a snapshot manager.
type Options struct {
	// Dir is the state directory's snapshots root.
	Dir string
	// GitPath overrides the git executable. Empty uses "git" from PATH.
	GitPath string
	// Logger receives diagnostics. Nil means slog.Default.
	Logger *slog.Logger
	// RetentionSteps keeps the newest N steps per session. Zero uses
	// DefaultRetentionSteps; a negative value disables step-based retention.
	RetentionSteps int
	// RetentionAge keeps snapshots younger than this. Zero uses
	// DefaultRetentionAge; a negative value disables age-based retention.
	RetentionAge time.Duration
	// Now supplies the clock; nil uses time.Now.
	Now func() time.Time
}

// Manager captures, restores, and garbage-collects snapshots.
type Manager struct {
	root  string
	git   string
	log   *slog.Logger
	steps int
	age   time.Duration
	now   func() time.Time

	mu    sync.Mutex
	repos map[string]*repository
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
	steps := opts.RetentionSteps
	if steps == 0 {
		steps = DefaultRetentionSteps
	}
	age := opts.RetentionAge
	if age == 0 {
		age = DefaultRetentionAge
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Manager{
		root:  root,
		git:   git,
		log:   logger,
		steps: steps,
		age:   age,
		now:   now,
		repos: map[string]*repository{},
	}, nil
}

// repository is one directory's snapshot object database. shadow is a bare
// Git directory; worktree is the session directory every tree is relative to.
type repository struct {
	shadow   string
	worktree string
}

// Available reports whether dir can be snapshotted. It returns ErrDisabled when
// dir is outside a Git work tree and a Git error for anything else.
func (m *Manager) Available(ctx context.Context, dir string) error {
	_, err := m.checkout(ctx, dir)
	return err
}

// Capture records the current worktree as a tree in the directory's snapshot
// object database. Tracked files and non-ignored untracked files are included;
// an untracked file above MaxUntrackedBytes is skipped. The returned ID is
// opaque; the tree ID stays server-side.
func (m *Manager) Capture(ctx context.Context, workspaceID, dir string) (Artifact, error) {
	repo, err := m.repository(ctx, workspaceID, dir)
	if err != nil {
		return Artifact{}, err
	}
	files, err := m.listFiles(ctx, dir)
	if err != nil {
		return Artifact{}, err
	}
	index, err := os.CreateTemp(repo.shadow, "index-*")
	if err != nil {
		return Artifact{}, fmt.Errorf("snapshot: create temporary index: %w", err)
	}
	indexPath := index.Name()
	_ = index.Close()
	defer func() { _ = os.Remove(indexPath) }()
	// git creates the index itself at this path.
	_ = os.Remove(indexPath)

	env, err := m.shadowEnv(repo, indexPath)
	if err != nil {
		return Artifact{}, err
	}
	entries, err := m.hashFiles(ctx, repo, env, dir, files)
	if err != nil {
		return Artifact{}, err
	}
	if len(entries) > 0 {
		var input bytes.Buffer
		for _, entry := range entries {
			_, _ = fmt.Fprintf(&input, "%s %s\t%s\x00", entry.mode, entry.hash, entry.path)
		}
		if _, err := m.run(ctx, dir, env, input.Bytes(), "update-index", "--add", "-z", "--index-info"); err != nil {
			return Artifact{}, fmt.Errorf("snapshot: build index: %w", err)
		}
	}
	tree, err := m.run(ctx, dir, env, nil, "write-tree")
	if err != nil {
		return Artifact{}, fmt.Errorf("snapshot: write tree: %w", err)
	}
	artifact := Artifact{
		ID:     protocol.NewID(protocol.PrefixSnapshot),
		TreeID: strings.TrimSpace(string(tree)),
	}
	m.log.Debug("snapshot: captured", "directory", dir, "snapshot", artifact.ID, "files", len(entries))
	return artifact, nil
}

// ChangedFiles lists the files that differ between two trees in from→to order.
// Status is added, modified, or deleted.
func (m *Manager) ChangedFiles(ctx context.Context, workspaceID, dir, fromTree, toTree string) ([]FileChange, error) {
	repo, err := m.repository(ctx, workspaceID, dir)
	if err != nil {
		return nil, err
	}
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
	repo, err := m.repository(ctx, workspaceID, dir)
	if err != nil {
		return "", err
	}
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
// touches the user's index or HEAD.
func (m *Manager) Restore(ctx context.Context, workspaceID, dir, fromTree, toTree string) error {
	repo, err := m.repository(ctx, workspaceID, dir)
	if err != nil {
		return err
	}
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

// GC enforces snapshot retention for every session sharing this manager: the
// newest RetentionSteps steps, snapshots younger than RetentionAge, and any
// snapshot pinned by a staged revert. It deletes expired rows before pruning
// their trees, then pins every surviving row before reclaiming unreachable
// objects. Deleting the row first is what lets a fork treat a visible snapshot
// row as a restorable tree: a fork that starts after the deletion can only copy
// a kept row, and a fork that copied a row just before it is covered by the
// re-read that pins every surviving row before pruning.
func (m *Manager) GC(ctx context.Context, store *state.Store) error {
	if m.steps < 0 && m.age < 0 {
		return nil
	}
	read, err := m.deleteExpiredSnapshots(ctx, store)
	if err != nil {
		return err
	}
	return m.pruneSnapshotObjects(ctx, store, read)
}

// deleteExpiredSnapshots computes retention, deletes the rows outside it, and
// returns the entries it read so object pruning still visits every directory,
// including one whose snapshots are all expired. It runs before
// pruneSnapshotObjects; a crash between the two leaves trees behind, never a
// row without a tree.
func (m *Manager) deleteExpiredSnapshots(ctx context.Context, store *state.Store) ([]state.SnapshotEntry, error) {
	entries, err := store.SnapshotsForGC(ctx)
	if err != nil {
		return nil, err
	}
	staged, err := store.StagedReverts(ctx)
	if err != nil {
		return nil, err
	}
	pinned := make(map[string]bool)
	for _, entry := range staged {
		pinned[entry.Staged.SnapshotID] = true
		pinned[entry.Staged.OriginalSnapshotID] = true
	}

	keep := retentionKeep(entries, m.now(), m.steps, m.age, pinned)
	var pruned []string
	for _, entry := range entries {
		if !keep[entry.ID] {
			pruned = append(pruned, entry.ID)
		}
	}
	if len(pruned) == 0 {
		return entries, nil
	}
	if err := store.DeleteSnapshots(ctx, pruned); err != nil {
		return nil, err
	}
	m.log.Info("snapshot: pruned", "count", len(pruned))
	return entries, nil
}

// pruneSnapshotObjects pins the tree of every row still present, then deletes
// stale snapshot refs and runs one `git gc --prune=now` per object database.
// The rows are re-read after expiry: a fork may have copied a retained row
// under a new ID in the meantime, and its tree must stay reachable even though
// the retention pass had already chosen its source row.
func (m *Manager) pruneSnapshotObjects(ctx context.Context, store *state.Store, read []state.SnapshotEntry) error {
	remaining, err := store.SnapshotsForGC(ctx)
	if err != nil {
		return err
	}
	type repositoryKey struct {
		workspaceID string
		directory   string
	}
	repositories := make(map[repositoryKey]struct{}, len(read)+len(remaining))
	groups := make(map[repositoryKey][]state.SnapshotEntry, len(read)+len(remaining))
	for _, entry := range read {
		repositories[repositoryKey{entry.WorkspaceID, entry.Directory}] = struct{}{}
	}
	for _, entry := range remaining {
		key := repositoryKey{entry.WorkspaceID, entry.Directory}
		repositories[key] = struct{}{}
		groups[key] = append(groups[key], entry)
	}
	for key := range repositories {
		if err := m.pruneRepository(ctx, key.workspaceID, key.directory, groups[key]); err != nil {
			// A directory that disappeared is not a reason to resurrect a row;
			// its objects become unreachable when the directory returns.
			m.log.Warn("snapshot: prune object database", "directory", key.directory, "error", err)
		}
	}
	return nil
}

// retentionKeep decides which snapshot rows survive. The newest steps stay by
// their session-wide StepOrd — Step itself restarts at 1 for every execution —
// anything younger than age stays, and a staged revert pins its target and
// original.
func retentionKeep(entries []state.SnapshotEntry, now time.Time, steps int, age time.Duration, pinned map[string]bool) map[string]bool {
	keep := make(map[string]bool, len(entries))
	cutoff := map[string]int64{}
	if steps > 0 {
		bySession := map[string]map[int64]bool{}
		for _, entry := range entries {
			if entry.StepOrd <= 0 {
				continue
			}
			if bySession[entry.SessionID] == nil {
				bySession[entry.SessionID] = map[int64]bool{}
			}
			bySession[entry.SessionID][entry.StepOrd] = true
		}
		for sessionID, ords := range bySession {
			all := make([]int64, 0, len(ords))
			for ord := range ords {
				all = append(all, ord)
			}
			sort.Slice(all, func(i, j int) bool { return all[i] > all[j] })
			// Keep the newest step groups; a session with fewer keeps all.
			// Both snapshots of a kept step share its ordinal and survive.
			cutoff[sessionID] = all[min(steps, len(all))-1]
		}
	}
	for _, entry := range entries {
		switch {
		case pinned[entry.ID]:
			keep[entry.ID] = true
		case age > 0 && now.Sub(time.UnixMilli(entry.CreatedMs)) < age:
			keep[entry.ID] = true
		case steps > 0 && entry.StepOrd > 0 && entry.StepOrd >= cutoff[entry.SessionID]:
			keep[entry.ID] = true
		}
	}
	return keep
}

// pruneRepository points one ref per retained snapshot at an internal commit,
// deletes stale snapshot refs, and prunes unreachable objects.
func (m *Manager) pruneRepository(ctx context.Context, workspaceID, dir string, retained []state.SnapshotEntry) error {
	repo, err := m.repository(ctx, workspaceID, dir)
	if err != nil {
		return err
	}
	env, err := m.shadowEnv(repo, "")
	if err != nil {
		return err
	}
	want := make(map[string]bool, len(retained))
	for _, entry := range retained {
		want["refs/snapshots/"+entry.ID] = true
		if _, err := m.ensureRef(ctx, repo, env, entry.ID, entry.TreeID); err != nil {
			return err
		}
	}
	out, err := m.run(ctx, dir, env, nil, "for-each-ref", "--format=%(refname)", "refs/snapshots")
	if err != nil {
		return fmt.Errorf("snapshot: list snapshot refs: %w", err)
	}
	for _, ref := range strings.Fields(string(out)) {
		if want[ref] {
			continue
		}
		if _, err := m.run(ctx, dir, env, nil, "update-ref", "-d", ref); err != nil {
			m.log.Warn("snapshot: delete stale ref", "ref", ref, "error", err)
		}
	}
	if _, err := m.run(ctx, dir, env, nil, "gc", "--prune=now", "--quiet"); err != nil {
		return fmt.Errorf("snapshot: gc objects: %w", err)
	}
	return nil
}

// ensureRef creates an internal commit for treeID and points refs/snapshots/
// snapshotID at it. A commit keeps the reachability explicit without creating
// anything in the user's repository.
func (m *Manager) ensureRef(ctx context.Context, repo *repository, env []string, snapshotID, treeID string) (string, error) {
	tree, err := m.run(ctx, repo.worktree, env, nil, "rev-parse", "--verify", treeID+"^{tree}")
	if err != nil {
		return "", fmt.Errorf("snapshot: snapshot tree %s is missing: %w", treeID, err)
	}
	commitOut, err := m.run(ctx, repo.worktree, env, nil, "commit-tree", "--no-gpg-sign",
		strings.TrimSpace(string(tree)), "-m", "artemis snapshot")
	if err != nil {
		return "", fmt.Errorf("snapshot: commit snapshot tree: %w", err)
	}
	commit := strings.TrimSpace(string(commitOut))
	if _, err := m.run(ctx, repo.worktree, env, nil,
		"update-ref", "refs/snapshots/"+snapshotID, commit); err != nil {
		return "", fmt.Errorf("snapshot: pin snapshot ref: %w", err)
	}
	return commit, nil
}

// checkout validates that dir is a Git work tree and returns its object
// directory.
func (m *Manager) checkout(ctx context.Context, dir string) (string, error) {
	env, err := m.sourceEnv()
	if err != nil {
		return "", err
	}
	out, err := m.run(ctx, dir, env, nil, "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(string(out)) != "true" {
		return "", fmt.Errorf("%w: %s is not inside a Git work tree", ErrDisabled, dir)
	}
	objects, err := m.run(ctx, dir, env, nil, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return "", fmt.Errorf("%w: cannot locate the repository objects", ErrDisabled)
	}
	return strings.TrimSpace(string(objects)), nil
}

// repository returns the initialized shadow object database for a directory.
func (m *Manager) repository(ctx context.Context, workspaceID, dir string) (*repository, error) {
	objects, err := m.checkout(ctx, dir)
	if err != nil {
		return nil, err
	}
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, fmt.Errorf("snapshot: resolve session directory: %w", err)
	}
	digest := sha256.Sum256([]byte(canonical))
	shadow := filepath.Join(m.root, safeComponent(workspaceID), hex.EncodeToString(digest[:8]))
	key := shadow

	m.mu.Lock()
	defer m.mu.Unlock()
	if repo := m.repos[key]; repo != nil {
		return repo, nil
	}
	repo := &repository{shadow: shadow, worktree: canonical}
	if err := m.initRepository(ctx, repo, objects); err != nil {
		return nil, err
	}
	m.repos[key] = repo
	return repo, nil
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
	return nil
}

// fileEntry is one file selected for capture.
type fileEntry struct {
	path    string
	regular bool
	mode    string
	hash    string
}

// listFiles returns the tracked and non-ignored untracked files of dir. An
// untracked file above MaxUntrackedBytes is skipped; a tracked file is always
// kept.
func (m *Manager) listFiles(ctx context.Context, dir string) ([]fileEntry, error) {
	env, err := m.sourceEnv()
	if err != nil {
		return nil, err
	}
	tracked, err := m.run(ctx, dir, env, nil, "ls-files", "--cached", "-z", "--", ".")
	if err != nil {
		return nil, fmt.Errorf("snapshot: list tracked files: %w", err)
	}
	untracked, err := m.run(ctx, dir, env, nil, "ls-files", "--others", "--exclude-standard", "-z", "--", ".")
	if err != nil {
		return nil, fmt.Errorf("snapshot: list untracked files: %w", err)
	}
	seen := map[string]bool{}
	var files []fileEntry
	add := func(paths []byte, isTracked bool) error {
		for _, raw := range bytes.Split(paths, []byte{0}) {
			if len(raw) == 0 {
				continue
			}
			path := string(raw)
			if seen[path] {
				continue
			}
			seen[path] = true
			info, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(path)))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return fmt.Errorf("snapshot: stat %s: %w", path, err)
			}
			switch {
			case info.Mode()&os.ModeSymlink != 0:
				files = append(files, fileEntry{path: path, mode: "120000"})
			case info.Mode().IsRegular():
				if !isTracked && info.Size() > MaxUntrackedBytes {
					continue
				}
				mode := "100644"
				if info.Mode()&0o111 != 0 {
					mode = "100755"
				}
				files = append(files, fileEntry{path: path, regular: true, mode: mode})
			}
		}
		return nil
	}
	if err := add(tracked, true); err != nil {
		return nil, err
	}
	if err := add(untracked, false); err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].path < files[j].path })
	return files, nil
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

// shadowEnv runs Git against the snapshot object database only. GIT_DIR and
// GIT_WORK_TREE are the shadow directory and the session directory, so the
// user's index, HEAD, refs, and object database are never read as write
// targets.
func (m *Manager) shadowEnv(repo *repository, index string) ([]string, error) {
	return m.gitEnv(repo, index)
}

// gitEnv builds the hardened environment for one git invocation. repo may be
// nil for a command that inspects the source repository; index selects the
// temporary index.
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
		values["GIT_WORK_TREE"] = repo.worktree
	}
	if index != "" {
		values["GIT_INDEX_FILE"] = index
	}
	env := childenv.Build(os.Environ(), childenv.Options{GitConfig: gitConfig})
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
