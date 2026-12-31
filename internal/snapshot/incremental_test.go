package snapshot_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/snapshot"
)

// TestMain lets the test binary double as a Git wrapper when re-executed via a
// hardlinked .exe path carrying a sidecar .cfg (Windows cannot exec .sh scripts).
func TestMain(m *testing.M) {
	if data, err := os.ReadFile(os.Args[0] + ".cfg"); err == nil {
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(lines) == 3 {
			os.Exit(runGitWrapper(lines[0], lines[1], lines[2], os.Args[1:]))
		}
		os.Exit(2)
	}
	os.Exit(m.Run())
}

func runGitWrapper(mode, dir, realGit string, args []string) int {
	var stdin io.Reader = os.Stdin
	switch mode {
	case "log":
		if len(args) > 0 && args[0] == "hash-object" {
			base := filepath.Join(dir, fmt.Sprintf("call-%d.args", os.Getpid()))
			_ = os.WriteFile(base, []byte(strings.Join(args, "\n")+"\n"), 0o644)
			for _, a := range args {
				if a == "--stdin-paths" {
					data, _ := io.ReadAll(os.Stdin)
					_ = os.WriteFile(base+".stdin", data, 0o644)
					stdin = bytes.NewReader(data)
					break
				}
			}
		}
	case "barrier":
		if len(args) > 0 && args[0] == "diff-files" {
			sum := sha256.Sum256([]byte(os.Getenv("GIT_DIR")))
			marker := filepath.Join(dir, "marker-"+hex.EncodeToString(sum[:4]))
			_ = os.WriteFile(marker, []byte("1"), 0o644)
			deadline := time.Now().Add(90 * time.Second)
			for {
				entries, _ := os.ReadDir(dir)
				count := 0
				for _, e := range entries {
					if strings.HasPrefix(e.Name(), "marker-") {
						count++
					}
				}
				if count >= 2 {
					break
				}
				if time.Now().After(deadline) {
					fmt.Fprintf(os.Stderr, "cross-repo capture was serialized (markers=%d)\n", count)
					return 1
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
	}
	cmd := exec.Command(realGit, args...)
	cmd.Stdin = stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = os.Environ()
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode()
		}
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// nativeGitWrapper builds a Windows-executable wrapper around the test binary
// (a hardlink named .exe plus its .cfg) from the same lines a POSIX sh script uses.
func nativeGitWrapper(t *testing.T, mode, workDir string) string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("LookPath git: %v", err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	link := filepath.Join(dir, "git-wrapper.exe")
	if err := os.Link(exe, link); err != nil {
		data, rerr := os.ReadFile(exe)
		if rerr != nil {
			t.Fatal(rerr)
		}
		if werr := os.WriteFile(link, data, 0o755); werr != nil {
			t.Fatal(werr)
		}
	}
	cfg := mode + "\n" + workDir + "\n" + realGit + "\n"
	if err := os.WriteFile(link+".cfg", []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	return link
}

// shadowDirFor returns the shadow repository directory for a session directory,
// matching snapshot's sha256(canonical-dir)[:8] layout.
func shadowDirFor(t *testing.T, root, workspaceID, sessionDir string) string {
	t.Helper()
	canonical, err := filepath.EvalSymlinks(sessionDir)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	digest := sha256.Sum256([]byte(canonical))
	return filepath.Join(root, workspaceID, hex.EncodeToString(digest[:8]))
}

func shadowTreePaths(t *testing.T, shadow, treeID string) map[string]bool {
	t.Helper()
	cmd := exec.Command("git", "--git-dir", shadow, "ls-tree", "-r", "-z", "--name-only", treeID)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ls-tree %s: %v\n%s", treeID, err, out)
	}
	paths := map[string]bool{}
	for _, part := range strings.Split(string(out), "\x00") {
		if part != "" {
			paths[part] = true
		}
	}
	return paths
}

func shadowIndexEntries(t *testing.T, shadow string) map[string]bool {
	t.Helper()
	cmd := exec.Command("git", "--git-dir", shadow, "ls-files", "--full-name", "-z")
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ls-files: %v\n%s", err, out)
	}
	entries := map[string]bool{}
	for _, part := range strings.Split(string(out), "\x00") {
		if part != "" {
			entries[part] = true
		}
	}
	return entries
}

// newLoggingGit writes a wrapper around the real git binary. Each hash-object
// invocation leaves one call-<pid>.args file with its argv plus a .stdin file
// for hash-object --stdin-paths. One file per PID avoids shared counters.
func newLoggingGit(t *testing.T, logDir string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		return nativeGitWrapper(t, "log", logDir)
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("LookPath git: %v", err)
	}
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
LOGDIR=%q
case "$1" in
  hash-object)
    f="$LOGDIR/call-$$.args"
    printf '%%s\n' "$@" > "$f"
    case " $* " in
      *" --stdin-paths "*)
        tee "$f.stdin" | %q "$@"
        exit $?
        ;;
    esac
    ;;
esac
exec %q "$@"
`, logDir, realGit, realGit)
	path := filepath.Join(t.TempDir(), "git-wrapper.sh")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func listLoggedHashInputs(t *testing.T, logDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(logDir)
	if err != nil {
		t.Fatal(err)
	}
	var hashed []string
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".args") || entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(logDir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(lines) == 0 || lines[0] != "hash-object" {
			continue
		}
		stdinData, err := os.ReadFile(filepath.Join(logDir, entry.Name()+".stdin"))
		if err == nil {
			for _, p := range strings.Split(strings.TrimSpace(string(stdinData)), "\n") {
				if p != "" {
					hashed = append(hashed, p)
				}
			}
			continue
		}
		hashed = append(hashed, lines[len(lines)-1])
	}
	return hashed
}

func clearCallLogs(t *testing.T, logDir string) {
	t.Helper()
	entries, err := os.ReadDir(logDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if err := os.Remove(filepath.Join(logDir, entry.Name())); err != nil {
			t.Fatal(err)
		}
	}
}

func assertNoTempIndexes(t *testing.T, root string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && (strings.HasPrefix(d.Name(), "index-") || strings.HasPrefix(d.Name(), ".artemis-tmp-index")) {
			t.Errorf("unexpected temporary index file left behind: %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Invariant: the persistent index is seeded from the source index only once,
// survives a Manager restart without reseeding, and a capture with no changes
// hashes zero files; changing one file hashes only that file.
func TestPersistentIndexSeededOnceAndHashesOnlyChangedFiles(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := initGitRepo(t)
	writeFile(t, repo, "sub/inner.txt", "inner v1\n")
	writeFile(t, repo, "outside.txt", "outside v1\n")
	commitAll(t, repo, "add sub and outside")
	// Stage an uncommitted file in the source index inside sub: seeding from the
	// source index (not HEAD) must include it on the very first capture.
	writeFile(t, repo, "sub/staged.txt", "staged in source index\n")
	git(t, repo, "add", "sub/staged.txt")

	root := t.TempDir()
	logDir := t.TempDir()
	wrapper := newLoggingGit(t, logDir)
	manager, err := snapshot.New(snapshot.Options{Dir: root, GitPath: wrapper})
	if err != nil {
		t.Fatalf("snapshot.New: %v", err)
	}
	sub := filepath.Join(repo, "sub")
	first, err := manager.Capture(ctx, testWorkspace, sub)
	if err != nil {
		t.Fatalf("Capture first: %v", err)
	}
	shadow := shadowDirFor(t, root, testWorkspace, sub)
	if _, err := os.Stat(filepath.Join(shadow, "index")); err != nil {
		t.Fatalf("persistent index missing: %v", err)
	}
	firstTreePaths := shadowTreePaths(t, shadow, first.TreeID)
	if !firstTreePaths["staged.txt"] || !firstTreePaths["inner.txt"] || firstTreePaths["outside.txt"] {
		t.Fatalf("first subdir tree = %v, want inner.txt and staged.txt only", firstTreePaths)
	}

	// Change the source index outside the session scope after initialization.
	// Re-copying the source index would introduce this path into the shadow index.
	writeFile(t, repo, "outside-staged.txt", "new in source index\n")
	git(t, repo, "add", "outside-staged.txt")
	if shadowIndexEntries(t, shadow)["outside-staged.txt"] {
		t.Fatal("precondition failed: outside-staged.txt already in shadow index")
	}

	// A fresh Manager instance (like a server restart) must reuse the on-disk
	// persistent index without reseeding.
	manager2, err := snapshot.New(snapshot.Options{Dir: root, GitPath: wrapper})
	if err != nil {
		t.Fatalf("snapshot.New second: %v", err)
	}
	clearCallLogs(t, logDir)
	unchanged, err := manager2.Capture(ctx, testWorkspace, sub)
	if err != nil {
		t.Fatalf("Capture unchanged: %v", err)
	}
	if unchanged.TreeID != first.TreeID {
		t.Errorf("unchanged capture tree = %s, want %s", unchanged.TreeID, first.TreeID)
	}
	if got := listLoggedHashInputs(t, logDir); len(got) != 0 {
		t.Errorf("unchanged second capture hashed files: %v", got)
	}
	if shadowIndexEntries(t, shadow)["outside-staged.txt"] {
		t.Error("source index was re-copied after initial seed")
	}

	writeFile(t, repo, "sub/inner.txt", "inner v2\n")
	changed, err := manager2.Capture(ctx, testWorkspace, sub)
	if err != nil {
		t.Fatalf("Capture changed: %v", err)
	}
	hashed := listLoggedHashInputs(t, logDir)
	if len(hashed) != 1 || hashed[0] != "sub/inner.txt" {
		t.Errorf("hashed files after one edit = %v, want only sub/inner.txt", hashed)
	}
	changes, err := manager2.ChangedFiles(ctx, testWorkspace, sub, first.TreeID, changed.TreeID)
	if err != nil {
		t.Fatalf("ChangedFiles: %v", err)
	}
	if len(changes) != 1 || changes[0].Path != "inner.txt" || changes[0].Status != "modified" {
		t.Errorf("changes = %+v, want inner.txt modified only", changes)
	}
	assertNoTempIndexes(t, root)
}

// Invariant: deleted files (tracked and previously captured untracked), newly
// ignored files, and untracked files above 2 MiB (including ones that grew after
// capture) are removed from the snapshot tree, while oversized tracked files
// stay tracked and restore roundtrips exactly.
func TestIncrementalRefreshDeletedIgnoredAndOversized(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := initGitRepo(t)
	writeFile(t, repo, "del-tracked.txt", "delete me tracked\n")
	writeFile(t, repo, "keep.txt", "keep v1\n")
	git(t, repo, "add", "del-tracked.txt", "keep.txt")
	git(t, repo, "commit", "--quiet", "-m", "more tracked")

	writeFile(t, repo, "gone-untracked.txt", "untracked to delete\n")
	writeFile(t, repo, "later-ignore.log", "ignored later\n")
	writeFile(t, repo, "grow.bin", "small\n")
	writeFile(t, repo, "always-big.bin", strings.Repeat("a", snapshot.MaxUntrackedBytes+1))
	writeFile(t, repo, "big-tracked.txt", strings.Repeat("t", snapshot.MaxUntrackedBytes+1))
	git(t, repo, "add", "big-tracked.txt")
	git(t, repo, "commit", "--quiet", "-m", "large tracked file")

	snapRoot := t.TempDir()
	manager, err := snapshot.New(snapshot.Options{Dir: snapRoot})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	first, err := manager.Capture(ctx, testWorkspace, repo)
	if err != nil {
		t.Fatalf("Capture first: %v", err)
	}

	for _, name := range []string{"del-tracked.txt", "gone-untracked.txt"} {
		if err := os.Remove(filepath.Join(repo, name)); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, repo, ".gitignore", "ignored.txt\nlater-ignore.log\n")
	writeFile(t, repo, "later-ignore.log", "ignored and modified\n")
	writeFile(t, repo, "grow.bin", strings.Repeat("b", snapshot.MaxUntrackedBytes+1))
	writeFile(t, repo, "big-tracked.txt", strings.Repeat("u", snapshot.MaxUntrackedBytes+1))

	second, err := manager.Capture(ctx, testWorkspace, repo)
	if err != nil {
		t.Fatalf("Capture second: %v", err)
	}
	secondPaths := shadowTreePaths(t, shadowDirFor(t, snapRoot, testWorkspace, repo), second.TreeID)
	for _, absent := range []string{"del-tracked.txt", "gone-untracked.txt", "later-ignore.log", "grow.bin", "always-big.bin"} {
		if secondPaths[absent] {
			t.Errorf("%s present in second tree, want removed/excluded: %v", absent, secondPaths)
		}
	}
	if !secondPaths["big-tracked.txt"] {
		t.Errorf("oversized tracked file missing from second tree: %v", secondPaths)
	}

	changes, err := manager.ChangedFiles(ctx, testWorkspace, repo, first.TreeID, second.TreeID)
	if err != nil {
		t.Fatalf("ChangedFiles: %v", err)
	}
	got := map[string]string{}
	for _, c := range changes {
		got[c.Path] = c.Status
	}
	want := map[string]string{
		".gitignore":         "modified",
		"del-tracked.txt":    "deleted",
		"gone-untracked.txt": "deleted",
		"later-ignore.log":   "deleted",
		"grow.bin":           "deleted",
		"big-tracked.txt":    "modified",
	}
	if len(got) != len(want) {
		t.Errorf("changes = %+v, want %+v", got, want)
	}
	for p, st := range want {
		if got[p] != st {
			t.Errorf("change[%s] = %q, want %q (all %v)", p, got[p], st, got)
		}
	}

	if err := manager.Restore(ctx, testWorkspace, repo, second.TreeID, first.TreeID); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if got := readFile(t, repo, "del-tracked.txt"); got != "delete me tracked\n" {
		t.Errorf("del-tracked.txt restored = %q", got)
	}
	if got := readFile(t, repo, "gone-untracked.txt"); got != "untracked to delete\n" {
		t.Errorf("gone-untracked.txt restored = %q", got)
	}
	if got := readFile(t, repo, "grow.bin"); got != "small\n" {
		t.Errorf("grow.bin restored = %q, want captured small content", got)
	}
	if info, err := os.Stat(filepath.Join(repo, "always-big.bin")); err != nil || info.Size() != snapshot.MaxUntrackedBytes+1 {
		t.Errorf("always-big.bin was modified: %v %v", info, err)
	}
}

// Invariant: Capture/refresh never runs repository-configured clean filters,
// fsmonitor hooks, git hooks, or external diff drivers, and captures raw content.
func TestCaptureNeverRunsRepositoryConfiguredPrograms(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := initGitRepo(t)
	markerDir := t.TempDir()
	cleanScript := filepath.Join(markerDir, "clean.sh")
	if err := os.WriteFile(cleanScript, []byte(fmt.Sprintf("#!/bin/sh\nprintf 'ran\\n' >> %q\ncat\n", filepath.Join(markerDir, "clean-ran"))), 0o755); err != nil {
		t.Fatal(err)
	}
	fsmonitorScript := filepath.Join(markerDir, "fsmonitor.sh")
	if err := os.WriteFile(fsmonitorScript, []byte(fmt.Sprintf("#!/bin/sh\nprintf 'ran\\n' >> %q\nexit 0\n", filepath.Join(markerDir, "fsmonitor-ran"))), 0o755); err != nil {
		t.Fatal(err)
	}
	extDiffScript := filepath.Join(markerDir, "external-diff.sh")
	if err := os.WriteFile(extDiffScript, []byte(fmt.Sprintf("#!/bin/sh\nprintf 'ran\\n' >> %q\n", filepath.Join(markerDir, "diff-ran"))), 0o755); err != nil {
		t.Fatal(err)
	}
	hooksDir := filepath.Join(markerDir, "hooks")
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, hook := range []string{"pre-commit", "post-commit", "pre-rebase", "post-checkout", "pre-auto-gc"} {
		body := fmt.Sprintf("#!/bin/sh\nprintf 'ran\\n' >> %q\n", filepath.Join(markerDir, "hook-ran"))
		if err := os.WriteFile(filepath.Join(hooksDir, hook), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	writeFile(t, repo, ".gitattributes", "*.txt filter=evil\n")
	git(t, repo, "config", "filter.evil.clean", cleanScript)
	git(t, repo, "config", "filter.evil.smudge", cleanScript)
	git(t, repo, "config", "core.fsmonitor", fsmonitorScript)
	git(t, repo, "config", "core.hooksPath", hooksDir)
	git(t, repo, "config", "diff.external", extDiffScript)

	manager, err := snapshot.New(snapshot.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	writeFile(t, repo, "tracked.txt", "raw-filter-content\n")
	first, err := manager.Capture(ctx, testWorkspace, repo)
	if err != nil {
		t.Fatalf("Capture first: %v", err)
	}
	writeFile(t, repo, "added.txt", "raw-added\n")
	second, err := manager.Capture(ctx, testWorkspace, repo)
	if err != nil {
		t.Fatalf("Capture second: %v", err)
	}
	if _, err := manager.Diff(ctx, testWorkspace, repo, first.TreeID, second.TreeID); err != nil {
		t.Fatalf("Diff: %v", err)
	}
	if err := manager.Restore(ctx, testWorkspace, repo, second.TreeID, first.TreeID); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if got := readFile(t, repo, "tracked.txt"); got != "raw-filter-content\n" {
		t.Errorf("restored tracked.txt = %q, want raw content (clean filter did not run)", got)
	}

	for _, name := range []string{"clean-ran", "fsmonitor-ran", "diff-ran", "hook-ran"} {
		if _, err := os.Stat(filepath.Join(markerDir, name)); err == nil {
			t.Errorf("repository-configured program ran during snapshot: %s", name)
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
}

// Invariant: concurrent captures on the same shadow repository serialize so the
// persistent index never corrupts and stale index.lock is cleared; captures on
// different shadow repositories overlap (proven by both entering diff-files at
// a barrier that releases only once two shadow repos are inside).
func TestConcurrentCaptureSerializationAndCrossRepoConcurrency(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := initGitRepo(t)
	subA := filepath.Join(repo, "a")
	subB := filepath.Join(repo, "b")
	writeFile(t, repo, "a/file.txt", "a0\n")
	writeFile(t, repo, "b/file.txt", "b0\n")
	commitAll(t, repo, "subdirs")

	rootDir := t.TempDir()
	manager, err := snapshot.New(snapshot.Options{Dir: rootDir})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	first, err := manager.Capture(ctx, testWorkspace, subA)
	if err != nil {
		t.Fatalf("initial Capture: %v", err)
	}
	shadowA := shadowDirFor(t, rootDir, testWorkspace, subA)
	if err := os.WriteFile(filepath.Join(shadowA, "index.lock"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 4; i++ {
				art, err := manager.Capture(ctx, testWorkspace, subA)
				if err != nil {
					errs <- err
					return
				}
				if _, err := manager.ChangedFiles(ctx, testWorkspace, subA, first.TreeID, art.TreeID); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent Capture error: %v", err)
	}
	if !shadowIndexEntries(t, shadowA)["a/file.txt"] {
		t.Errorf("concurrent captures produced an index missing a/file.txt: %v", shadowIndexEntries(t, shadowA))
	}
	if _, err := os.Stat(filepath.Join(shadowA, "index.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("index.lock left behind: %v", err)
	}
	assertNoTempIndexes(t, rootDir)

	barrierDir := t.TempDir()
	var wrapper string
	if runtime.GOOS == "windows" {
		wrapper = nativeGitWrapper(t, "barrier", barrierDir)
	} else {
		realGit, err := exec.LookPath("git")
		if err != nil {
			t.Fatal(err)
		}
		script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "diff-files" ]; then
  key=$(printf '%%s' "$GIT_DIR" | cksum | awk '{print $1}')
  touch %q/marker-$key
  n=0
  while [ $(ls %q/marker-* 2>/dev/null | wc -l) -lt 2 ]; do
    n=$((n+1))
    if [ $n -gt 500 ]; then
      echo "cross-repo capture was serialized" >&2
      exit 1
    fi
    sleep 0.01
  done
fi
exec %q "$@"
`, barrierDir, barrierDir, realGit)
		// Atomic temp+rename onto a fresh inode: on Linux a concurrent fork from a
		// sibling t.Parallel() test can briefly inherit an open write fd across
		// execve, giving execve(wrapper) ETXTBSY ("text file busy"). A renamed
		// fresh inode is never held open by any pre-existing forked child.
		stageDir := t.TempDir()
		staged := filepath.Join(stageDir, "barrier-git.sh")
		if err := os.WriteFile(staged, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		wrapper = filepath.Join(stageDir, "active-barrier-git.sh")
		if err := os.Rename(staged, wrapper); err != nil {
			t.Fatal(err)
		}
	}
	bm, err := snapshot.New(snapshot.Options{Dir: t.TempDir(), GitPath: wrapper})
	if err != nil {
		t.Fatalf("New barrier manager: %v", err)
	}
	errCh := make(chan error, 2)
	go func() {
		_, err := bm.Capture(ctx, testWorkspace, subA)
		errCh <- err
	}()
	go func() {
		_, err := bm.Capture(ctx, testWorkspace, subB)
		errCh <- err
	}()
	for i := 0; i < 2; i++ {
		if err := <-errCh; err != nil {
			t.Fatalf("cross-repo concurrent capture failed (serialization or overlap): %v", err)
		}
	}
	markers, err := filepath.Glob(filepath.Join(barrierDir, "marker-*"))
	if err != nil || len(markers) != 2 {
		t.Errorf("barrier markers = %v (%v), want 2 distinct shadow repos entering concurrently", markers, err)
	}
}

// Invariant: after a session moves to another directory, snapshots use the new
// session directory's scope and its own shadow repository, and restoring a tree
// captured at the new directory stays inside it.
func TestCaptureAfterDirectoryMoveUsesNewScopeAndShadowRepo(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := initGitRepo(t)
	writeFile(t, repo, "sub1/a.txt", "sub1 original\n")
	writeFile(t, repo, "sub2/b.txt", "sub2 original\n")
	commitAll(t, repo, "subdirs")

	snapRoot := t.TempDir()
	manager, err := snapshot.New(snapshot.Options{Dir: snapRoot})
	if err != nil {
		t.Fatal(err)
	}
	sub1 := filepath.Join(repo, "sub1")
	sub2 := filepath.Join(repo, "sub2")
	firstSub2, err := manager.Capture(ctx, testWorkspace, sub2)
	if err != nil {
		t.Fatalf("Capture sub2 before move: %v", err)
	}
	if _, err := manager.Capture(ctx, testWorkspace, sub1); err != nil {
		t.Fatalf("Capture sub1: %v", err)
	}

	// Simulate a session move into sub2: unrelated directories change around it.
	writeFile(t, repo, "sub1/a.txt", "sub1 dirty after move\n")
	writeFile(t, repo, "root-outside.txt", "root dirty\n")
	writeFile(t, repo, "sub2/b.txt", "sub2 modified\n")
	writeFile(t, repo, "sub2/new.txt", "sub2 added\n")

	afterMove, err := manager.Capture(ctx, testWorkspace, sub2)
	if err != nil {
		t.Fatalf("Capture moved sub2: %v", err)
	}
	changes, err := manager.ChangedFiles(ctx, testWorkspace, sub2, firstSub2.TreeID, afterMove.TreeID)
	if err != nil {
		t.Fatalf("ChangedFiles after move: %v", err)
	}
	got := map[string]string{}
	for _, c := range changes {
		got[c.Path] = c.Status
	}
	if len(got) != 2 || got["b.txt"] != "modified" || got["new.txt"] != "added" {
		t.Errorf("changes in moved session scope = %v, want b.txt modified and new.txt added", got)
	}
	if err := manager.Restore(ctx, testWorkspace, sub2, afterMove.TreeID, firstSub2.TreeID); err != nil {
		t.Fatalf("Restore moved: %v", err)
	}
	if got := readFile(t, repo, "sub2/b.txt"); got != "sub2 original\n" {
		t.Errorf("sub2/b.txt after restore = %q", got)
	}
	if _, err := os.Stat(filepath.Join(sub2, "new.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("sub2/new.txt survived restore (%v)", err)
	}
	if got := readFile(t, repo, "sub1/a.txt"); got != "sub1 dirty after move\n" {
		t.Errorf("restore on sub2 touched sub1: %q", got)
	}
	if got := readFile(t, repo, "root-outside.txt"); got != "root dirty\n" {
		t.Errorf("restore on sub2 touched root file: %q", got)
	}
	shadow1 := shadowDirFor(t, snapRoot, testWorkspace, sub1)
	shadow2 := shadowDirFor(t, snapRoot, testWorkspace, sub2)
	if shadow1 == shadow2 {
		t.Error("sub1 and sub2 share one shadow repository")
	}
}
