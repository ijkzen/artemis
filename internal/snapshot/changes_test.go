package snapshot_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/snapshot"
)

// changesByPath indexes one Changes result by file path.
func changesByPath(t *testing.T, details []snapshot.FileChangeDetail) map[string]snapshot.FileChangeDetail {
	t.Helper()
	out := map[string]snapshot.FileChangeDetail{}
	for _, detail := range details {
		if _, dup := out[detail.Path]; dup {
			t.Fatalf("Changes lists %q twice", detail.Path)
		}
		out[detail.Path] = detail
	}
	return out
}

// commitAll stages every file under dir and commits it.
func commitAll(t *testing.T, dir, message string) {
	t.Helper()
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "--quiet", "-m", message)
}

func TestChangesReportsCountsAndPerFileDiffs(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := initGitRepo(t)
	manager, err := snapshot.New(snapshot.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("snapshot.New: %v", err)
	}
	writeFile(t, dir, "extra.txt", "extra\n")
	commitAll(t, dir, "add extra")
	from, err := manager.Capture(ctx, testWorkspace, dir)
	if err != nil {
		t.Fatalf("Capture from: %v", err)
	}

	writeFile(t, dir, "tracked.txt", "original\nchanged line\nanother\n")
	writeFile(t, dir, "new.txt", "new\nnew2\n")
	if err := os.Remove(filepath.Join(dir, "extra.txt")); err != nil {
		t.Fatalf("remove extra.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "binary.bin"), []byte{0x00, 0x01, 0xff, 0x00}, 0o644); err != nil {
		t.Fatalf("write binary.bin: %v", err)
	}
	to, err := manager.Capture(ctx, testWorkspace, dir)
	if err != nil {
		t.Fatalf("Capture to: %v", err)
	}

	details, err := manager.Changes(ctx, testWorkspace, dir, from.TreeID, to.TreeID)
	if err != nil {
		t.Fatalf("Changes: %v", err)
	}
	byPath := changesByPath(t, details)
	if len(byPath) != 4 {
		t.Fatalf("Changes lists %d files, want 4: %v", len(byPath), details)
	}

	tracked := byPath["tracked.txt"]
	if tracked.Status != "modified" || tracked.Added != 2 || tracked.Removed != 0 {
		t.Errorf("tracked.txt = %+v, want modified +2/-0", tracked)
	}
	if !strings.Contains(tracked.Diff, "+changed line") || !strings.Contains(tracked.Diff, "+++ b/tracked.txt") {
		t.Errorf("tracked.txt diff misses its hunks:\n%s", tracked.Diff)
	}
	if added := byPath["new.txt"]; added.Status != "added" || added.Added != 2 || !strings.Contains(added.Diff, "+++ b/new.txt") {
		t.Errorf("new.txt = %+v, want an added file with its own diff", added)
	}
	if removed := byPath["extra.txt"]; removed.Status != "deleted" || removed.Removed != 1 || !strings.Contains(removed.Diff, "--- a/extra.txt") {
		t.Errorf("extra.txt = %+v, want a deleted file with its own diff", removed)
	}
	binary := byPath["binary.bin"]
	if !binary.Binary || binary.Diff == "" || !strings.Contains(binary.Diff, "Binary files") {
		t.Errorf("binary.bin = %+v, want the binary mark over its diff section", binary)
	}
}

func TestChangesClipsAnOversizedFileDiff(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := initGitRepo(t)
	manager, err := snapshot.New(snapshot.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("snapshot.New: %v", err)
	}
	from, err := manager.Capture(ctx, testWorkspace, dir)
	if err != nil {
		t.Fatalf("Capture from: %v", err)
	}
	var big strings.Builder
	for i := 0; i < 7000; i++ {
		big.WriteString("0123456789\n")
	}
	writeFile(t, dir, "big.txt", big.String())
	to, err := manager.Capture(ctx, testWorkspace, dir)
	if err != nil {
		t.Fatalf("Capture to: %v", err)
	}

	details, err := manager.Changes(ctx, testWorkspace, dir, from.TreeID, to.TreeID)
	if err != nil {
		t.Fatalf("Changes: %v", err)
	}
	if len(details) != 1 {
		t.Fatalf("Changes lists %d files, want 1", len(details))
	}
	detail := details[0]
	if detail.Added != 7000 {
		t.Errorf("added = %d, want the full 7000", detail.Added)
	}
	if len(detail.Diff) <= snapshot.MaxFileDiffBytes && !strings.HasSuffix(detail.Diff, "[... diff truncated ...]\n") {
		t.Errorf("diff = %d bytes, want a clipped tail", len(detail.Diff))
	}
}

func TestChangesOfIdenticalTreesIsEmptyAndOutsideGitIsDisabled(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := initGitRepo(t)
	manager, err := snapshot.New(snapshot.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("snapshot.New: %v", err)
	}
	from, err := manager.Capture(ctx, testWorkspace, dir)
	if err != nil {
		t.Fatalf("Capture from: %v", err)
	}
	to, err := manager.Capture(ctx, testWorkspace, dir)
	if err != nil {
		t.Fatalf("Capture to: %v", err)
	}
	details, err := manager.Changes(ctx, testWorkspace, dir, from.TreeID, to.TreeID)
	if err != nil {
		t.Fatalf("Changes: %v", err)
	}
	if len(details) != 0 {
		t.Errorf("identical trees list %d files, want none", len(details))
	}

	plain := t.TempDir()
	if _, err := manager.Changes(ctx, testWorkspace, plain, "tree", "tree"); !errors.Is(err, snapshot.ErrDisabled) {
		t.Errorf("Changes outside Git = %v, want ErrDisabled", err)
	}
}
