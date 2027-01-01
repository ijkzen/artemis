package worktree_test

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/worktree"
)

// TestDetachedCreateUsesChosenBranchWithoutTouchingCheckout proves a non-HEAD
// base branch is checked out in detached HEAD while the source checkout keeps
// its branch and dirty files, and empty names get random 4-hex slugs.
func TestDetachedCreateUsesChosenBranchWithoutTouchingCheckout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := initRepo(t)
	git(t, repo, "branch", "feature")
	git(t, repo, "checkout", "--quiet", "-b", "staging")
	writeFile(t, repo, "tracked.txt", "local dirty change\n")
	manager, _, workspace, _ := newManager(t, repo)
	featureSHA := git(t, repo, "rev-parse", "feature")

	created, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{Base: "feature"})
	if err != nil {
		t.Fatalf("Create detached from feature: %v", err)
	}
	if created.Branch != "" || created.BaseRef != featureSHA {
		t.Errorf("branch/baseRef = %q/%q, want detached at %s", created.Branch, created.BaseRef, featureSHA)
	}
	if len(created.Name) != 4 {
		t.Errorf("auto slug = %q, want 4 hex chars", created.Name)
	}
	if _, err := hex.DecodeString(created.Name); err != nil {
		t.Errorf("auto slug %q is not hex: %v", created.Name, err)
	}
	if got := git(t, created.Path, "branch", "--show-current"); got != "" {
		t.Errorf("worktree branch = %q, want detached empty", got)
	}
	if cmdOut := strings.TrimSpace(git(t, repo, "branch", "--show-current")); cmdOut != "staging" {
		t.Errorf("main checkout branch = %q, want staging unchanged", cmdOut)
	}
	if got := readWorktreeFile(t, repo, "tracked.txt"); got != "local dirty change\n" {
		t.Errorf("main checkout dirty file overwritten: %q", got)
	}
}

// TestDetachedCreateMonorepoPaths proves a workspace that is a
// repository subdirectory checks out the whole repo at worktree.Path and
// places the session cwd at Path/relCwd, failing cleanly when absent at base.
func TestDetachedCreateMonorepoPaths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := initRepo(t)
	writeFile(t, repo, "packages/app/main.go", "package main\n")
	git(t, repo, "add", "packages/app/main.go")
	git(t, repo, "commit", "--quiet", "-m", "add app")
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ws, err := store.RegisterWorkspace(ctx, filepath.Join(repo, "packages", "app"))
	if err != nil {
		t.Fatalf("RegisterWorkspace subdir: %v", err)
	}
	m, err := worktree.New(worktree.Options{Store: store, Dir: filepath.Join(t.TempDir(), "worktrees")})
	if err != nil {
		t.Fatalf("worktree.New: %v", err)
	}

	created, err := m.Create(ctx, ws.ID, worktree.CreateOptions{})
	if err != nil {
		t.Fatalf("Create monorepo: %v", err)
	}
	if created.RelCwd != "packages/app" {
		t.Errorf("RelCwd = %q, want packages/app", created.RelCwd)
	}
	wantCwd := filepath.Join(created.Path, "packages", "app")
	if created.SessionCwd != wantCwd {
		t.Errorf("SessionCwd = %q, want %q", created.SessionCwd, wantCwd)
	}
	if got := readWorktreeFile(t, created.SessionCwd, "main.go"); got != "package main\n" {
		t.Errorf("monorepo file = %q", got)
	}

	// A base commit without the project subdirectory is refused cleanly.
	emptySHA := strings.TrimSpace(git(t, repo, "commit-tree", git(t, repo, "mktree"), "-m", "empty"))
	_, err = m.Create(ctx, ws.ID, worktree.CreateOptions{Base: emptySHA})
	if !errors.Is(err, worktree.ErrStartRefMissingSubdir) {
		t.Fatalf("Create missing subdir = %v, want ErrStartRefMissingSubdir", err)
	}
}

func TestDetachedCreateUnbornHeadRequiresExplicitInitAndPreservesStaged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := t.TempDir()
	git(t, repo, "init", "--quiet")
	branchRef := "refs/heads/" + git(t, repo, "symbolic-ref", "--short", "HEAD")
	writeFile(t, repo, "staged.txt", "do not commit me\n")
	git(t, repo, "add", "staged.txt")

	manager, _, workspace, _ := newManager(t, repo)
	_, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{})
	if !errors.Is(err, worktree.ErrUnbornHead) {
		t.Fatalf("unborn create = %v, want ErrUnbornHead", err)
	}
	var ube *worktree.UnbornHeadError
	if !errors.As(err, &ube) || ube.Ref != branchRef {
		t.Fatalf("unborn error = %+v, want branch ref %s", ube, branchRef)
	}
	// Retry without explicit confirmation still refuses and creates no commit.
	_, err = manager.Create(ctx, workspace.ID, worktree.CreateOptions{})
	if !errors.Is(err, worktree.ErrUnbornHead) {
		t.Fatalf("unconfirmed retry = %v, want ErrUnbornHead", err)
	}

	created, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{InitializeBranch: branchRef})
	if err != nil {
		t.Fatalf("Create with InitializeBranch: %v", err)
	}
	if got := git(t, repo, "ls-tree", "--name-only", created.CommitSHA); got != "" {
		t.Errorf("initial commit tree entries = %q, want empty tree", got)
	}
	if got := git(t, repo, "diff", "--cached", "--name-only"); got != "staged.txt" {
		t.Errorf("staged files after initial empty commit = %q, want staged.txt still staged", got)
	}
	if got := git(t, repo, "branch", "--show-current"); got != strings.TrimPrefix(branchRef, "refs/heads/") {
		t.Errorf("source branch = %q, want initialized branch", got)
	}
}

func TestIncludesCopyOnlyIgnoredRegularFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := initRepo(t)
	writeFile(t, repo, ".env", "TOKEN=abc\n")
	writeFile(t, repo, "notes.txt", "not ignored\n")
	writeFile(t, repo, "tracked.txt", "original tracked\n")
	writeFile(t, repo, ".worktreeinclude", ".env\nnotes.txt\ntracked.txt\n")
	manager, _, workspace, _ := newManager(t, repo)

	created, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.CopiedFiles != 1 {
		t.Errorf("CopiedFiles = %d, want 1 (.env only)", created.CopiedFiles)
	}
	if got := readWorktreeFile(t, created.Path, ".env"); got != "TOKEN=abc\n" {
		t.Errorf(".env copied = %q", got)
	}
	// notes.txt is not ignored and was not listed for tracked checkout, so absent.
	if _, err := os.Stat(filepath.Join(created.Path, "notes.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("non-ignored notes.txt was copied: %v", err)
	}
	if got := readWorktreeFile(t, created.Path, "tracked.txt"); got != "tracked\n" {
		t.Errorf("worktree tracked.txt = %q, want committed content (uncommitted edits not carried)", got)
	}
	if got := readWorktreeFile(t, repo, "tracked.txt"); got != "original tracked\n" {
		t.Errorf("main checkout tracked.txt = %q, want local edit preserved", got)
	}
}

func TestConcurrentCreateAllocatesUniqueDirectories(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := initRepo(t)
	manager, _, workspace, _ := newManager(t, repo)

	const n = 8
	results := make(chan string, n)
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{})
			if err != nil {
				errs <- err
				return
			}
			results <- c.Path
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		t.Errorf("concurrent Create error: %v", err)
	}
	seen := map[string]bool{}
	for p := range results {
		if seen[p] {
			t.Errorf("duplicate worktree path %s", p)
		}
		seen[p] = true
	}
	if len(seen) != n {
		t.Errorf("created %d distinct paths, want %d", len(seen), n)
	}
}

func TestCleanupStaleRowsRemovesOnlyGoneMetadata(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := initRepo(t)
	manager, store, workspace, _ := newManager(t, repo)
	gone, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{})
	if err != nil {
		t.Fatalf("Create gone: %v", err)
	}
	alive, err := manager.Create(ctx, workspace.ID, worktree.CreateOptions{})
	if err != nil {
		t.Fatalf("Create alive: %v", err)
	}
	git(t, repo, "worktree", "remove", "--force", gone.Path)

	removed, err := manager.CleanupStaleRows(ctx)
	if err != nil || removed != 1 {
		t.Fatalf("CleanupStaleRows = %d, %v; want 1, nil", removed, err)
	}
	if _, err := store.GetWorktree(ctx, gone.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("gone worktree row still present: %v", err)
	}
	if _, err := store.GetWorktree(ctx, alive.ID); err != nil {
		t.Errorf("alive worktree row removed: %v", err)
	}
	if info, err := os.Stat(alive.Path); err != nil || !info.IsDir() {
		t.Errorf("alive checkout directory touched: %v", err)
	}
}
