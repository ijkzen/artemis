package tool_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ijkzen/artemis/internal/tool"
)

// An executable shell script a test can point $SHELL or the configuration
// at.
func writeShell(t *testing.T, dir, name string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), mode); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

// The interactive terminal follows the reference's order: an explicitly
// configured shell wins, then the login shell ($SHELL), then the platform's
// usual shell — never a compiled-in bash path.
func TestResolveInteractiveShellFollowsTheUser(t *testing.T) {
	dir := t.TempDir()
	login := writeShell(t, dir, "login-shell", 0o755)
	configured := writeShell(t, dir, "configured-shell", 0o755)
	t.Setenv("SHELL", login)

	spec, err := tool.ResolveInteractiveShell("")
	if err != nil {
		t.Fatalf("ResolveInteractiveShell(\"\"): %v", err)
	}
	if spec.Path != login {
		t.Errorf("the interactive shell = %q, want the login shell %q", spec.Path, login)
	}
	// The user's shell starts bare, so its startup files load.
	if args := spec.InteractiveArgs(); len(args) != 0 {
		t.Errorf("interactive args = %v, want none", args)
	}

	spec, err = tool.ResolveInteractiveShell(configured)
	if err != nil {
		t.Fatalf("ResolveInteractiveShell(configured): %v", err)
	}
	if spec.Path != configured {
		t.Errorf("the configured shell = %q, want %q", spec.Path, configured)
	}
}

// A stale or unusable $SHELL never fails the terminal: the resolver keeps
// looking for one that works.
func TestResolveInteractiveShellSkipsAnUnusableLoginShell(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SHELL", filepath.Join(dir, "missing-shell"))
	spec, err := tool.ResolveInteractiveShell("")
	if err != nil {
		t.Fatalf("ResolveInteractiveShell with a missing login shell: %v", err)
	}
	if _, statErr := os.Stat(spec.Path); statErr != nil {
		t.Fatalf("the fallback shell %q does not exist: %v", spec.Path, statErr)
	}

	if runtime.GOOS == "windows" {
		return // the executable bit is a Unix rule
	}
	t.Setenv("SHELL", writeShell(t, dir, "not-executable", 0o644))
	spec, err = tool.ResolveInteractiveShell("")
	if err != nil {
		t.Fatalf("ResolveInteractiveShell with a non-executable login shell: %v", err)
	}
	if spec.Path == filepath.Join(dir, "not-executable") {
		t.Fatalf("the resolver chose the non-executable login shell")
	}
}

// The agent's shell tool keeps its deterministic, profile-free resolution:
// only the terminal is the user's own shell.
func TestResolveShellStaysProfileFree(t *testing.T) {
	spec, err := tool.ResolveShell("")
	if err != nil {
		t.Fatalf("ResolveShell: %v", err)
	}
	if len(spec.Args) == 0 || spec.Args[len(spec.Args)-1] != "-c" {
		t.Fatalf("the shell tool's args = %v, want a -c form", spec.Args)
	}
	for _, arg := range spec.Args {
		if arg == "-i" {
			t.Fatalf("the shell tool's args = %v, want no interactive flag", spec.Args)
		}
	}
}
