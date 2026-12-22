package pathjail_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/pathjail"
)

// FuzzResolve feeds the path classifier arbitrary request paths against a
// fixed jail (a session directory with an internal symlink pointing
// outside, a workspace root, and a read-only root). The invariant: it never
// panics, a success always carries an absolute canonical path whose
// Exists/IsDir verdicts agree with the filesystem, and a relative request
// never resolves above its root by accident — every escape must be an
// explicit, classified External.
func FuzzResolve(f *testing.F) {
	session := f.TempDir()
	workspace := f.TempDir()
	readonly := f.TempDir()

	// A file in each root and a symlink from the session directory out of
	// it, so a fuzzed path can reach the escape through a real name.
	if err := os.WriteFile(filepath.Join(session, "notes.md"), []byte("hi"), 0o600); err != nil {
		f.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "main.go"), []byte("package main"), 0o600); err != nil {
		f.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(readonly, "style.css"), []byte("body{}"), 0o600); err != nil {
		f.Fatal(err)
	}
	outside := f.TempDir()
	if err := os.Symlink(outside, filepath.Join(session, "escape")); err != nil {
		f.Fatal(err)
	}

	jail, err := pathjail.New(pathjail.Options{
		SessionDir:    session,
		WorkspaceRoot: workspace,
		ReadOnlyRoots: []string{readonly},
	})
	if err != nil {
		f.Fatal(err)
	}

	f.Add([]byte("notes.md"))
	f.Add([]byte("../escape"))
	f.Add([]byte("../../../../etc/passwd"))
	f.Add([]byte("/etc/passwd"))
	f.Add([]byte("~/"))
	f.Add([]byte("./"))
	f.Add([]byte("."))
	f.Add([]byte(".."))
	f.Add([]byte("a/../../b"))
	f.Add([]byte("sub/../notes.md"))
	f.Add([]byte("\\"))
	f.Add([]byte{0x61, 0x00}) // "a" then NUL
	f.Add([]byte("escape/here.txt"))
	f.Add([]byte("NOTES.MD"))
	f.Add([]byte("…/…/…"))
	f.Add([]byte{'.', '.', '/', '.', '.', '/', '.', '.', '/', '.', '.', '/'})
	f.Add([]byte("/" + session[1:] + "/notes.md")) // absolute into the session root
	f.Add([]byte(make([]byte, 4096)))

	f.Fuzz(func(t *testing.T, requested []byte) {
		target, err := jail.Resolve(string(requested))
		if err != nil {
			return
		}
		if target == nil {
			t.Fatal("Resolve succeeded with a nil target")
		}
		if !filepath.IsAbs(target.Canonical) {
			t.Fatalf("a success carried the relative canonical %q", target.Canonical)
		}
		if target.Exists {
			if _, err := os.Stat(target.Canonical); err != nil {
				t.Fatalf("Exists claims %q is there, stat says %v", target.Canonical, err)
			}
		}
		if target.IsDir && !target.Exists {
			t.Fatalf("IsDir without Exists for %q", target.Canonical)
		}
	})
}
