package snapshot_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/snapshot"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// testWorkspace is a workspace ID shaped like a server-minted one.
const testWorkspace = "ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc"

// git runs one git command in dir and returns its trimmed output.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// initGitRepo returns a repository with one committed tracked file and a
// .gitignore that hides ignored.txt.
func initGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "--quiet")
	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("original\n"), 0o644); err != nil {
		t.Fatalf("write tracked file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("ignored.txt\n"), 0o644); err != nil {
		t.Fatalf("write .gitignore: %v", err)
	}
	git(t, dir, "add", "tracked.txt", ".gitignore")
	git(t, dir, "commit", "--quiet", "-m", "initial")
	return dir
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", name, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func readFile(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(data)
}

func TestCaptureRestorePreservesScopeAndTheUserRepository(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := initGitRepo(t)
	writeFile(t, repo, "untracked.txt", "untracked one\n")
	writeFile(t, repo, "ignored.txt", "ignored\n")
	writeFile(t, repo, "big.bin", strings.Repeat("x", snapshot.MaxUntrackedBytes+1))
	if err := os.Symlink("tracked.txt", filepath.Join(repo, "link")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	userStatus := git(t, repo, "status", "--porcelain")
	userHead := git(t, repo, "rev-parse", "HEAD")

	manager, err := snapshot.New(snapshot.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	first, err := manager.Capture(ctx, testWorkspace, repo)
	if err != nil {
		t.Fatalf("Capture first: %v", err)
	}
	if !strings.HasPrefix(first.ID, protocol.PrefixSnapshot) || !protocol.ValidID(first.ID) {
		t.Errorf("snapshot ID = %q, want an snp_ prefixed UUIDv7", first.ID)
	}

	// Mutate the worktree: modify tracked, add a file, delete the first
	// untracked file, and leave the ignored and oversized files alone.
	writeFile(t, repo, "tracked.txt", "changed\n")
	writeFile(t, repo, "added.txt", "added\n")
	if err := os.Remove(filepath.Join(repo, "untracked.txt")); err != nil {
		t.Fatalf("remove untracked: %v", err)
	}
	second, err := manager.Capture(ctx, testWorkspace, repo)
	if err != nil {
		t.Fatalf("Capture second: %v", err)
	}

	changes, err := manager.ChangedFiles(ctx, testWorkspace, repo, first.TreeID, second.TreeID)
	if err != nil {
		t.Fatalf("ChangedFiles: %v", err)
	}
	want := map[string]string{
		"tracked.txt":   "modified",
		"added.txt":     "added",
		"untracked.txt": "deleted",
	}
	for _, change := range changes {
		if status, ok := want[change.Path]; ok {
			if change.Status != status {
				t.Errorf("%s status = %q, want %q", change.Path, change.Status, status)
			}
			delete(want, change.Path)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing changes: %v (all: %+v)", want, changes)
	}

	diff, err := manager.Diff(ctx, testWorkspace, repo, first.TreeID, second.TreeID)
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}
	if !strings.Contains(diff, "diff --git a/tracked.txt b/tracked.txt") {
		t.Errorf("diff does not name the changed file:\n%s", diff)
	}

	// Restore the first snapshot. The ignored and oversized files were never
	// captured, so restoring must leave them exactly where they are.
	if err := manager.Restore(ctx, testWorkspace, repo, second.TreeID, first.TreeID); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if got := readFile(t, repo, "tracked.txt"); got != "original\n" {
		t.Errorf("tracked.txt = %q, want the captured content", got)
	}
	if got := readFile(t, repo, "untracked.txt"); got != "untracked one\n" {
		t.Errorf("untracked.txt = %q, want it restored", got)
	}
	if _, err := os.Stat(filepath.Join(repo, "added.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("added.txt survived restore (%v)", err)
	}
	if got := readFile(t, repo, "ignored.txt"); got != "ignored\n" {
		t.Errorf("ignored.txt = %q, want it untouched", got)
	}
	if info, err := os.Stat(filepath.Join(repo, "big.bin")); err != nil || info.Size() != snapshot.MaxUntrackedBytes+1 {
		t.Errorf("oversized untracked file was touched (%v, %v)", info, err)
	}
	if target, err := os.Readlink(filepath.Join(repo, "link")); err != nil || target != "tracked.txt" {
		t.Errorf("symlink = %q, %v; want tracked.txt", target, err)
	}

	if got := git(t, repo, "status", "--porcelain"); got != userStatus {
		t.Errorf("user repository status changed:\ngot:\n%s\nwant:\n%s", got, userStatus)
	}
	if got := git(t, repo, "rev-parse", "HEAD"); got != userHead {
		t.Errorf("user HEAD = %q, want %q", got, userHead)
	}
	// The captured tree and blobs live only in the shadow object database.
	if err := exec.Command("git", "-C", repo, "cat-file", "-e", second.TreeID).Run(); err == nil {
		t.Errorf("snapshot tree %s landed in the user's object database", second.TreeID)
	}
	if refs := git(t, repo, "for-each-ref", "refs/snapshots"); refs != "" {
		t.Errorf("the user's repository gained snapshot refs: %q", refs)
	}
}

func TestCaptureDisabledOutsideGit(t *testing.T) {
	t.Parallel()

	manager, err := snapshot.New(snapshot.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := manager.Capture(context.Background(), testWorkspace, t.TempDir()); !errors.Is(err, snapshot.ErrDisabled) {
		t.Fatalf("Capture outside a work tree = %v, want ErrDisabled", err)
	}
}

func TestGCRetainsPinnedAndNewestSteps(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := initGitRepo(t)
	writeFile(t, repo, "tracked.txt", "first\n")

	manager, err := snapshot.New(snapshot.Options{
		Dir:            t.TempDir(),
		RetentionSteps: 1,
		RetentionAge:   0,
		Now:            func() time.Time { return time.UnixMilli(1_800_000_000_000) },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, repo)
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	capture := func(step int64, content string) (state.Snapshot, snapshot.Artifact) {
		t.Helper()
		writeFile(t, repo, "tracked.txt", content)
		artifact, err := manager.Capture(ctx, workspace.ID, repo)
		if err != nil {
			t.Fatalf("Capture step %d: %v", step, err)
		}
		record := state.Snapshot{
			ID:        artifact.ID,
			SessionID: session.ID,
			Step:      step,
			Kind:      state.SnapshotKindStepStart,
			TreeID:    artifact.TreeID,
		}
		if err := store.RecordSnapshot(ctx, record); err != nil {
			t.Fatalf("RecordSnapshot: %v", err)
		}
		return record, artifact
	}

	pinned, _ := capture(1, "pinned\n")
	pruned, _ := capture(2, "pruned\n")
	kept, _ := capture(3, "kept\n")

	// The pinned snapshot belongs to a staged revert, so GC must keep it even
	// though a newer step exists and it is outside the retention window.
	original := state.Snapshot{
		ID:        protocol.NewID(protocol.PrefixSnapshot),
		SessionID: session.ID,
		Step:      3,
		Kind:      state.SnapshotKindRevertOriginal,
		TreeID:    kept.TreeID,
	}
	staged := state.StagedRevert{
		SnapshotID:         pinned.ID,
		Step:               1,
		TargetTreeID:       pinned.TreeID,
		OriginalSnapshotID: original.ID,
		OriginalTreeID:     original.TreeID,
	}
	if err := store.StageRevert(ctx, session.ID, original, staged); err != nil {
		t.Fatalf("StageRevert: %v", err)
	}

	if err := manager.GC(ctx, store); err != nil {
		t.Fatalf("GC: %v", err)
	}
	for _, want := range []state.Snapshot{pinned, kept} {
		if _, err := store.GetSnapshot(ctx, want.ID); err != nil {
			t.Errorf("snapshot step %d was pruned: %v", want.Step, err)
		}
	}
	if _, err := store.GetSnapshot(ctx, pruned.ID); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("expired snapshot survived GC (%v)", err)
	}
	if err := manager.Restore(ctx, workspace.ID, repo, kept.TreeID, pinned.TreeID); err != nil {
		t.Errorf("pinned snapshot is no longer restorable: %v", err)
	}
	if refs := git(t, repo, "for-each-ref", "refs/snapshots"); refs != "" {
		t.Errorf("GC created refs in the user's repository: %q", refs)
	}
}

func TestGCDefaultRetentionKeepsTheNewestFiftySteps(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := initGitRepo(t)
	writeFile(t, repo, "tracked.txt", "first\n")

	manager, err := snapshot.New(snapshot.Options{
		Dir:          t.TempDir(),
		RetentionAge: -1, // isolate step-based retention
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, repo)
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	artifact, err := manager.Capture(ctx, workspace.ID, repo)
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	ids := make(map[int64]string, 55)
	for step := int64(1); step <= 55; step++ {
		id := protocol.NewID(protocol.PrefixSnapshot)
		ids[step] = id
		if err := store.RecordSnapshot(ctx, state.Snapshot{
			ID:        id,
			SessionID: session.ID,
			Step:      step,
			Kind:      state.SnapshotKindStepStart,
			TreeID:    artifact.TreeID,
		}); err != nil {
			t.Fatalf("RecordSnapshot step %d: %v", step, err)
		}
	}
	if err := manager.GC(ctx, store); err != nil {
		t.Fatalf("GC: %v", err)
	}
	for step := int64(1); step <= 55; step++ {
		_, err := store.GetSnapshot(ctx, ids[step])
		switch {
		case step <= 5 && !errors.Is(err, state.ErrNotFound):
			t.Errorf("step %d survived GC (%v)", step, err)
		case step > 5 && err != nil:
			t.Errorf("step %d was pruned: %v", step, err)
		}
	}
}

func TestGCRetentionCountsStepsAcrossExecutions(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := initGitRepo(t)
	writeFile(t, repo, "tracked.txt", "first\n")

	manager, err := snapshot.New(snapshot.Options{
		Dir:          t.TempDir(),
		RetentionAge: -1, // isolate step-based retention
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(ctx, repo)
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	artifact, err := manager.Capture(ctx, workspace.ID, repo)
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}

	// Sixty executions, each running two steps. Step numbers restart at 1 for
	// every execution, exactly as the runtime numbers them; only the session
	// wide step ordinal can order these snapshots.
	var ids []string
	for execution := 0; execution < 60; execution++ {
		for step := int64(1); step <= 2; step++ {
			for _, kind := range []string{state.SnapshotKindStepStart, state.SnapshotKindStepEnd} {
				id := protocol.NewID(protocol.PrefixSnapshot)
				if err := store.RecordSnapshot(ctx, state.Snapshot{
					ID:        id,
					SessionID: session.ID,
					Step:      step,
					Kind:      kind,
					TreeID:    artifact.TreeID,
				}); err != nil {
					t.Fatalf("RecordSnapshot: %v", err)
				}
				ids = append(ids, id)
			}
		}
	}
	if len(ids) != 240 {
		t.Fatalf("recorded %d snapshots, want 240", len(ids))
	}
	if err := manager.GC(ctx, store); err != nil {
		t.Fatalf("GC: %v", err)
	}
	// The newest 50 steps are the last 25 executions, two steps and two
	// snapshots each: rows 140..239.
	for index, id := range ids {
		_, err := store.GetSnapshot(ctx, id)
		switch {
		case index < 140 && !errors.Is(err, state.ErrNotFound):
			t.Errorf("old snapshot %d (execution %d) survived GC (%v)", index, index/4, err)
		case index >= 140 && err != nil:
			t.Errorf("newest snapshot %d (execution %d) was pruned: %v", index, index/4, err)
		}
	}
	retained, err := store.ListSnapshots(ctx, session.ID)
	if err != nil {
		t.Fatalf("ListSnapshots: %v", err)
	}
	if len(retained) != 100 {
		t.Errorf("retained %d snapshots, want 100 (50 steps with start and end)", len(retained))
	}
	groups := map[int64]int{}
	for _, snapshot := range retained {
		if snapshot.StepOrd <= 0 {
			t.Errorf("snapshot %s has no step ordinal", snapshot.ID)
		}
		groups[snapshot.StepOrd]++
	}
	if len(groups) != 50 {
		t.Errorf("retained %d step groups, want 50", len(groups))
	}
	for ord, count := range groups {
		if count != 2 {
			t.Errorf("step ordinal %d has %d snapshots, want start and end", ord, count)
		}
	}
}

func TestSubdirectorySnapshotsStayInsideTheSessionDirectory(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := initGitRepo(t)
	sub := filepath.Join(repo, "sub")
	writeFile(t, repo, "sub/inner.txt", "inner one\n")
	writeFile(t, repo, "outside.txt", "outside\n")
	userHead := git(t, repo, "rev-parse", "HEAD")

	manager, err := snapshot.New(snapshot.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	first, err := manager.Capture(ctx, testWorkspace, sub)
	if err != nil {
		t.Fatalf("Capture subdirectory: %v", err)
	}
	writeFile(t, repo, "sub/inner.txt", "inner two\n")
	writeFile(t, repo, "sub/added.txt", "added\n")
	writeFile(t, repo, "outside.txt", "outside changed\n")
	second, err := manager.Capture(ctx, testWorkspace, sub)
	if err != nil {
		t.Fatalf("Capture subdirectory again: %v", err)
	}

	changes, err := manager.ChangedFiles(ctx, testWorkspace, sub, first.TreeID, second.TreeID)
	if err != nil {
		t.Fatalf("ChangedFiles: %v", err)
	}
	want := map[string]string{"inner.txt": "modified", "added.txt": "added"}
	for _, change := range changes {
		if status, ok := want[change.Path]; ok {
			if change.Status != status {
				t.Errorf("%s status = %q, want %q", change.Path, change.Status, status)
			}
			delete(want, change.Path)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing changes: %v (all: %+v)", want, changes)
	}
	if len(changes) != 2 {
		t.Errorf("changes = %+v, want only the session directory's files", changes)
	}

	if err := manager.Restore(ctx, testWorkspace, sub, second.TreeID, first.TreeID); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if got := readFile(t, repo, "sub/inner.txt"); got != "inner one\n" {
		t.Errorf("sub/inner.txt = %q, want the captured content", got)
	}
	if _, err := os.Stat(filepath.Join(repo, "sub", "added.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("added.txt survived the restore (%v)", err)
	}
	// The session directory is the subtree: the parent's files are not part of
	// the snapshot and must never be touched. A root-level inner.txt would mean
	// the restore escaped the subtree.
	if got := readFile(t, repo, "outside.txt"); got != "outside changed\n" {
		t.Errorf("outside.txt = %q, want it untouched", got)
	}
	if _, err := os.Stat(filepath.Join(repo, "inner.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("restore wrote a root-level inner.txt (%v)", err)
	}
	if got := git(t, repo, "rev-parse", "HEAD"); got != userHead {
		t.Errorf("user HEAD = %q, want %q", got, userHead)
	}
	if refs := git(t, repo, "for-each-ref", "refs/snapshots"); refs != "" {
		t.Errorf("the user's repository gained snapshot refs: %q", refs)
	}
}
