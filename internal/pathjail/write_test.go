//go:build unix

package pathjail_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/pathjail"
)

func TestWriteDirectCreatesParentsAndFile(t *testing.T) {
	t.Parallel()

	jail, _, _ := newJail(t)
	target, err := jail.Resolve("src/deep/main.go")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	info, err := target.WriteDirect([]byte("package main\n"), 0o644, true)
	if err != nil {
		t.Fatalf("WriteDirect: %v", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o644 {
		t.Errorf("mode = %v, want 0644", info.Mode())
	}
	if info.Size() != int64(len("package main\n")) {
		t.Errorf("size = %d, want %d", info.Size(), len("package main\n"))
	}
	data, err := os.ReadFile(filepath.Join(jail.SessionDir(), "src/deep/main.go"))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(data) != "package main\n" {
		t.Errorf("content = %q", data)
	}
}

// TestWriteDirectTruncatesPreviousContent proves a shorter write removes all
// trailing bytes of the previous content instead of leaving garbage behind.
func TestWriteDirectTruncatesPreviousContent(t *testing.T) {
	t.Parallel()

	jail, _, _ := newJail(t)
	path := filepath.Join(jail.SessionDir(), "a.txt")
	if err := os.WriteFile(path, []byte("a long first write with trailing garbage\n"), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	target, err := jail.Resolve("a.txt")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if _, err := target.WriteDirect([]byte("short"), 0o600, false); err != nil {
		t.Fatalf("WriteDirect long to short: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Size() != int64(len("short")) {
		t.Errorf("size = %d, want %d", info.Size(), len("short"))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(data) != "short" {
		t.Errorf("content = %q, want %q", data, "short")
	}

	// Growing again replaces the whole content as well.
	if _, err := target.WriteDirect([]byte("a longer final value\n"), 0o600, false); err != nil {
		t.Fatalf("WriteDirect short to long: %v", err)
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(data) != "a longer final value\n" {
		t.Errorf("content = %q", data)
	}
}

// TestWriteDirectPreservesInodeAndHardlink proves the write is in place: an
// atomic temp+rename replacement would change the inode and leave a hard link
// pointing at the old content.
func TestWriteDirectPreservesInodeAndHardlink(t *testing.T) {
	t.Parallel()

	jail, _, _ := newJail(t)
	path := filepath.Join(jail.SessionDir(), "a.txt")
	if err := os.WriteFile(path, []byte("old\n"), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	link := filepath.Join(jail.SessionDir(), "a-hardlink.txt")
	if err := os.Link(path, link); err != nil {
		t.Fatalf("link: %v", err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat before: %v", err)
	}
	target, err := jail.Resolve("a.txt")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if _, err := target.WriteDirect([]byte("new content\n"), 0o600, false); err != nil {
		t.Fatalf("WriteDirect: %v", err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat after: %v", err)
	}
	if !os.SameFile(before, after) {
		t.Error("WriteDirect replaced the inode instead of writing in place")
	}
	linkInfo, err := os.Stat(link)
	if err != nil {
		t.Fatalf("stat link: %v", err)
	}
	if !os.SameFile(after, linkInfo) {
		t.Error("hardlink no longer names the target inode")
	}
	linked, err := os.ReadFile(link)
	if err != nil {
		t.Fatalf("read link: %v", err)
	}
	if string(linked) != "new content\n" {
		t.Errorf("hardlink content = %q, want the new content", linked)
	}
}

// TestWriteDirectAppliesModeToTheTarget proves the mode is set through the
// opened handle, so an existing target takes the requested permissions.
func TestWriteDirectAppliesModeToTheTarget(t *testing.T) {
	t.Parallel()

	jail, _, _ := newJail(t)
	path := filepath.Join(jail.SessionDir(), "a.txt")
	if err := os.WriteFile(path, []byte("old\n"), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("chmod fixture: %v", err)
	}
	target, err := jail.Resolve("a.txt")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	info, err := target.WriteDirect([]byte("new\n"), 0o600, false)
	if err != nil {
		t.Fatalf("WriteDirect: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("returned mode = %v, want 0600", info.Mode())
	}
	onDisk, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if onDisk.Mode().Perm() != 0o600 {
		t.Errorf("on-disk mode = %v, want 0600", onDisk.Mode())
	}
}

// TestWriteDirectRejectsDirectoryAndLeavesNoLitter proves a directory target
// is refused before truncation and leaves no temporary file in the parent.
func TestWriteDirectRejectsDirectoryAndLeavesNoLitter(t *testing.T) {
	t.Parallel()

	jail, _, _ := newJail(t)
	dir := filepath.Join(jail.SessionDir(), "dir")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	target, err := jail.Resolve("dir")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if _, err := target.WriteDirect([]byte("data"), 0o600, false); !errors.Is(err, pathjail.ErrIsDirectory) {
		t.Fatalf("WriteDirect over a directory error = %v, want ErrIsDirectory", err)
	}
	entries, err := os.ReadDir(jail.SessionDir())
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "dir" || !entries[0].IsDir() {
		t.Errorf("session directory = %+v, want only the directory", entries)
	}
}

// TestWriteDirectWithoutParentsFailsWithoutCreatingDirectories proves
// createParents=false leaves the missing parent chain untouched.
func TestWriteDirectWithoutParentsFailsWithoutCreatingDirectories(t *testing.T) {
	t.Parallel()

	jail, _, _ := newJail(t)
	target, err := jail.Resolve("missing/deep/file.txt")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if _, err := target.WriteDirect([]byte("data"), 0o600, false); err == nil {
		t.Fatal("WriteDirect with a missing parent succeeded")
	}
	if _, err := os.Stat(filepath.Join(jail.SessionDir(), "missing")); !os.IsNotExist(err) {
		t.Errorf("missing parent was created: stat error = %v", err)
	}
}

// TestWriteDirectRejectsSymlinkEscapingRoot proves os.Root containment still
// refuses a symlink that leaves the root and the outside target is untouched.
func TestWriteDirectRejectsSymlinkEscapingRoot(t *testing.T) {
	t.Parallel()

	jail, _, _ := newJail(t)
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("safe\n"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	link := filepath.Join(jail.SessionDir(), "escape.txt")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	target := &pathjail.Target{
		Canonical: link,
		RootPath:  jail.SessionDir(),
		Relative:  "escape.txt",
	}
	if _, err := target.WriteDirect([]byte("clobber\n"), 0o600, false); !errors.Is(err, pathjail.ErrEscapesRoot) {
		t.Fatalf("WriteDirect through escaping symlink error = %v, want ErrEscapesRoot", err)
	}
	data, err := os.ReadFile(outside)
	if err != nil {
		t.Fatalf("read outside: %v", err)
	}
	if string(data) != "safe\n" {
		t.Errorf("outside content = %q, want it untouched", data)
	}
}
