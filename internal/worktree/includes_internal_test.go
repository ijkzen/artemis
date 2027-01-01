package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestCopyOneIncludeRefusesSymlinkParentAndEscapes proves destination symlink
// parent traversal fails closed and leaves files outside destination intact.
func TestCopyOneIncludeRefusesSymlinkParentAndEscapes(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	srcDir := filepath.Join(base, "src")
	dstDir := filepath.Join(base, "dst")
	outsideDir := filepath.Join(base, "outside")
	for _, d := range []string{srcDir, dstDir, outsideDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(srcDir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "sub", "a.env"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(dstDir, "sub")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	src, err := os.OpenRoot(srcDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenRoot(dstDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dst.Close() }()

	if _, err := copyOneInclude(context.Background(), src, dst, srcDir, dstDir, "sub/a.env"); !errors.Is(err, ErrCopyFailed) {
		t.Fatalf("copy through symlink parent = %v, want ErrCopyFailed", err)
	}
	if _, err := os.Stat(filepath.Join(outsideDir, "a.env")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("file escaped through symlink parent: %v", err)
	}
	for _, bad := range []string{"../x", "/abs", "sub/.git/config", "C:/evil", `a\b`} {
		if _, ok := cleanIncludeRelative(bad); ok {
			t.Errorf("cleanIncludeRelative(%q) accepted unsafe path", bad)
		}
	}
}
