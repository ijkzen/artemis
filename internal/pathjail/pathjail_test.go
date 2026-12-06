package pathjail_test

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ijkzen/artemis/internal/pathjail"
)

// newJail returns a jail for a workspace with one subdirectory used as the
// session directory.
func newJail(t *testing.T) (*pathjail.Jail, string, string) {
	t.Helper()
	root := t.TempDir()
	sessionDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatalf("mkdir session: %v", err)
	}
	readOnly := filepath.Join(t.TempDir(), "tool-output")
	if err := os.MkdirAll(readOnly, 0o700); err != nil {
		t.Fatalf("mkdir read-only: %v", err)
	}
	jail, err := pathjail.New(pathjail.Options{
		SessionDir:    sessionDir,
		WorkspaceRoot: root,
		ReadOnlyRoots: []string{readOnly},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return jail, root, readOnly
}

// canonicalPath resolves the platform's temporary-directory aliases so
// expected paths compare against the jail's canonical output.
func canonicalPath(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", path, err)
	}
	return resolved
}

func TestResolveRelativePathInsideSession(t *testing.T) {
	t.Parallel()

	jail, _, _ := newJail(t)
	target, err := jail.Resolve("src/main.go")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if target.External {
		t.Error("relative path classified as external")
	}
	if target.RootPath != jail.SessionDir() {
		t.Errorf("RootPath = %q, want session dir %q", target.RootPath, jail.SessionDir())
	}
	if target.Relative != "src/main.go" {
		t.Errorf("Relative = %q, want src/main.go", target.Relative)
	}
	if target.Exists {
		t.Error("a path that was never created reports Exists")
	}
	want := filepath.Join(jail.SessionDir(), "src", "main.go")
	if target.Canonical != want {
		t.Errorf("Canonical = %q, want %q", target.Canonical, want)
	}
}

func TestResolveDotDotEscapeIsExternal(t *testing.T) {
	t.Parallel()

	jail, root, _ := newJail(t)
	target, err := jail.Resolve("../../outside.txt")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !target.External {
		t.Error("a path above the workspace is not external")
	}
	want := filepath.Join(filepath.Dir(canonicalPath(t, root)), "outside.txt")
	if target.Canonical != want {
		t.Errorf("Canonical = %q, want %q", target.Canonical, want)
	}
	if target.RootPath != filepath.Dir(canonicalPath(t, root)) {
		t.Errorf("RootPath = %q, want parent of %q", target.RootPath, root)
	}
}

func TestResolveAbsolutePathInsideWorkspace(t *testing.T) {
	t.Parallel()

	jail, root, _ := newJail(t)
	target, err := jail.Resolve(filepath.Join(root, "README.md"))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if target.External {
		t.Error("workspace-relative absolute path classified as external")
	}
	if target.RootPath != canonicalPath(t, root) {
		t.Errorf("RootPath = %q, want workspace root %q", target.RootPath, canonicalPath(t, root))
	}
}

func TestResolveSymlinkEscapeIsExternal(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	sessionDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(sessionDir, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	jail, err := pathjail.New(pathjail.Options{SessionDir: sessionDir, WorkspaceRoot: root})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	target, err := jail.Resolve("link/secret.txt")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !target.External {
		t.Error("a symlink that leaves the workspace is not external")
	}
	if target.Canonical != filepath.Join(canonicalPath(t, outside), "secret.txt") {
		t.Errorf("Canonical = %q, want the symlink target", target.Canonical)
	}
}

func TestResolveSymlinkInsideStaysInternal(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "a"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "a", "real.txt"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.Symlink("a", filepath.Join(root, "alias")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	jail, err := pathjail.New(pathjail.Options{SessionDir: root, WorkspaceRoot: root})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	target, err := jail.Resolve("alias/real.txt")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if target.External {
		t.Error("an in-workspace symlink classified as external")
	}
	if target.Canonical != filepath.Join(canonicalPath(t, root), "a", "real.txt") {
		t.Errorf("Canonical = %q, want resolved target", target.Canonical)
	}
}

func TestResolveRejectsNUL(t *testing.T) {
	t.Parallel()

	jail, _, _ := newJail(t)
	_, err := jail.Resolve("a\x00b")
	if !errors.Is(err, pathjail.ErrNUL) {
		t.Fatalf("Resolve error = %v, want ErrNUL", err)
	}
	_, err = jail.Resolve("")
	if !errors.Is(err, pathjail.ErrEmptyPath) {
		t.Fatalf("Resolve empty error = %v, want ErrEmptyPath", err)
	}
}

func TestResolveReadOnlyRoot(t *testing.T) {
	t.Parallel()

	jail, _, readOnly := newJail(t)
	target, err := jail.Resolve(filepath.Join(readOnly, "call_1"))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if target.External {
		t.Error("read-only root classified as external")
	}
	if !target.ReadOnly {
		t.Error("read-only root not marked read-only")
	}
}

func TestStatAndReadDir(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.Mkdir(filepath.Join(root, "dir"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Symlink("file.txt", filepath.Join(root, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	jail, err := pathjail.New(pathjail.Options{SessionDir: root, WorkspaceRoot: root})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	file, err := jail.Resolve("file.txt")
	if err != nil {
		t.Fatalf("Resolve file: %v", err)
	}
	info, err := file.Stat()
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Size() != 5 {
		t.Errorf("size = %d, want 5", info.Size())
	}

	dir, err := jail.Resolve(".")
	if err != nil {
		t.Fatalf("Resolve dir: %v", err)
	}
	entries, err := dir.ReadDir()
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	byName := map[string]pathjail.DirEntry{}
	for _, entry := range entries {
		byName[entry.Name] = entry
	}
	if !byName["dir"].IsDir {
		t.Error("dir is not marked as a directory")
	}
	if !byName["link"].IsLink {
		t.Error("link is not marked as a symlink")
	}
	if byName["link"].IsDir {
		t.Error("a symlink to a file is marked as a directory")
	}
}

func TestMissingTargetReportsNotExist(t *testing.T) {
	t.Parallel()

	jail, _, _ := newJail(t)
	target, err := jail.Resolve("missing.txt")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if _, err := target.Stat(); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Stat error = %v, want fs.ErrNotExist", err)
	}
}

func TestParentAndSibling(t *testing.T) {
	t.Parallel()

	jail, root, _ := newJail(t)
	target, err := jail.Resolve("missing.txt")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	parent, err := target.Parent()
	if err != nil {
		t.Fatalf("Parent: %v", err)
	}
	if parent.Canonical != jail.SessionDir() {
		t.Errorf("parent = %q, want %q", parent.Canonical, jail.SessionDir())
	}
	sibling, err := target.Sibling("other.txt")
	if err != nil {
		t.Fatalf("Sibling: %v", err)
	}
	if sibling.Canonical != filepath.Join(canonicalPath(t, root), "repo", "other.txt") {
		t.Errorf("sibling = %q", sibling.Canonical)
	}
	if _, err := target.Sibling("../x"); err == nil {
		t.Error("Sibling accepted a traversal name")
	}
}

func TestFoldCaseFollowsVolume(t *testing.T) {
	t.Parallel()

	jail, _, _ := newJail(t)
	want := runtime.GOOS == "windows" || runtime.GOOS == "darwin"
	if got := jail.FoldCase(); got != want {
		// A case-sensitive volume on macOS (APFS case-sensitive) is possible;
		// only assert the positive direction.
		if got {
			t.Fatalf("FoldCase = true on %s, want false", runtime.GOOS)
		}
	}
}

func TestResolveExternalDirectoryOpensItself(t *testing.T) {
	t.Parallel()

	jail, _, _ := newJail(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	canonical := canonicalPath(t, outside)
	target, err := jail.Resolve(outside)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !target.External || !target.IsDir {
		t.Fatalf("target = %+v, want an external directory", target)
	}
	if target.RootPath != canonical || target.Relative != "." {
		t.Errorf("root = %q rel = %q, want the approved directory itself", target.RootPath, target.Relative)
	}
	entries, err := target.ReadDir()
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name != "notes.txt" {
		t.Errorf("entries = %+v", entries)
	}
}

func TestResolveCaseMismatchedInternalPath(t *testing.T) {
	t.Parallel()

	base := filepath.Join(t.TempDir(), "RepoCase")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(base, "file.txt"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	jail, err := pathjail.New(pathjail.Options{SessionDir: base, WorkspaceRoot: base})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if !jail.FoldCase() {
		t.Skip("volume compares names with case")
	}
	swapped := filepath.Join(filepath.Dir(base), swapCase(filepath.Base(base)), "file.txt")
	target, err := jail.Resolve(swapped)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if target.External {
		t.Errorf("case-mismatched internal path classified as external: %+v", target)
	}
}

// swapCase flips the case of every ASCII letter in s.
func swapCase(s string) string {
	var out []byte
	for i := 0; i < len(s); i++ {
		switch b := s[i]; {
		case b >= 'a' && b <= 'z':
			out = append(out, b-'a'+'A')
		case b >= 'A' && b <= 'Z':
			out = append(out, b-'A'+'a')
		default:
			out = append(out, b)
		}
	}
	return string(out)
}

func TestDocumentResolvesSymlinksAndOpensThroughTheBoundary(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", path, err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	write(filepath.Join(root, "notes.md"), "NOTES")
	linked := filepath.Join(root, "linked.md")
	if err := os.Symlink(filepath.Join(root, "notes.md"), linked); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	target, err := pathjail.Document(linked)
	if err != nil {
		t.Fatalf("Document: %v", err)
	}
	if !target.Exists {
		t.Error("target is missing, want the resolved file")
	}
	if got, want := target.Canonical, canonicalPath(t, filepath.Join(root, "notes.md")); got != want {
		t.Errorf("canonical = %q, want %q", got, want)
	}
	file, _, err := target.Open()
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(file)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(data) != "NOTES" {
		t.Errorf("content = %q, want NOTES", data)
	}
}

func TestDocumentRefusesNonLocalNames(t *testing.T) {
	t.Parallel()

	if _, err := pathjail.Document("bad\x00path"); err == nil {
		t.Error("Document accepted a NUL byte, want an error")
	}
}
