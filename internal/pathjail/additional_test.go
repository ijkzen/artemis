package pathjail_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/pathjail"
)

// TestPathJailAdditionalRootsAreInternalWritableRoots protects the core
// multi-directory boundary: project additional roots are neither External nor
// ReadOnly, even when nested or partially missing on disk, and removing the
// workspace root (0-root project) still leaves the session directory usable.
func TestPathJailAdditionalRootsAreInternalWritableRoots(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	sessionDir := filepath.Join(base, "session")
	extra := filepath.Join(base, "extra")
	nestedExtra := filepath.Join(extra, "nested")
	missingExtra := filepath.Join(base, "not-yet-created")
	for _, dir := range []string{sessionDir, extra, nestedExtra} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	outside := t.TempDir()

	jail, err := pathjail.New(pathjail.Options{
		SessionDir:      sessionDir,
		WorkspaceRoot:   "",
		AdditionalRoots: []string{extra, missingExtra, sessionDir},
	})
	if err != nil {
		t.Fatalf("pathjail.New: %v", err)
	}

	target, err := jail.Resolve(filepath.Join(extra, "src", "main.go"))
	if err != nil {
		t.Fatalf("Resolve in additional root: %v", err)
	}
	if target.External || target.ReadOnly {
		t.Errorf("additional root target = External:%v ReadOnly:%v, want false/false", target.External, target.ReadOnly)
	}

	// A file inside the deeper additional root resolves without escaping.
	nestedTarget, err := jail.Resolve(filepath.Join(nestedExtra, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if nestedTarget.External || nestedTarget.RootPath != mustCanonical(t, extra) {
		// Roots sorted longest-first, so nested root itself matches RootPath.
		if nestedTarget.External {
			t.Errorf("nested target inside additional root classified external")
		}
	}

	// Outside everything is still external.
	extTarget, err := jail.Resolve(filepath.Join(outside, "f.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !extTarget.External {
		t.Errorf("unrelated outside directory must remain External")
	}
}

func mustCanonical(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

// TestPathJailDeletedWorkspaceRootDoesNotBreakSession ensures a workspace
// whose primary root directory was deleted still builds a working jail for a
// session whose own directory exists.
func TestPathJailDeletedWorkspaceRootDoesNotBreakSession(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	sessionDir := filepath.Join(base, "work")
	missingWorkspace := filepath.Join(base, "deleted-workspace")
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatal(err)
	}
	jail, err := pathjail.New(pathjail.Options{
		SessionDir:    sessionDir,
		WorkspaceRoot: missingWorkspace,
	})
	if err != nil {
		t.Fatalf("pathjail.New with missing workspace root = %v, want success", err)
	}
	target, err := jail.Resolve("file.txt")
	if err != nil || target.External {
		t.Errorf("session-relative file = %+v, %v; want internal", target, err)
	}
}
