//go:build unix

package pathjail_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/pathjail"
)

func TestWriteAtomicCreatesParentsAndFile(t *testing.T) {
	t.Parallel()

	jail, _, _ := newJail(t)
	target, err := jail.Resolve("src/deep/main.go")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	info, err := target.WriteAtomic([]byte("package main\n"), 0o644, true)
	if err != nil {
		t.Fatalf("WriteAtomic: %v", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o644 {
		t.Errorf("mode = %v, want 0644", info.Mode())
	}
	data, err := os.ReadFile(filepath.Join(jail.SessionDir(), "src/deep/main.go"))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(data) != "package main\n" {
		t.Errorf("content = %q", data)
	}
	assertNoTempFiles(t, jail.SessionDir())
}

func TestWriteAtomicReplacesTheTarget(t *testing.T) {
	t.Parallel()

	jail, _, _ := newJail(t)
	path := filepath.Join(jail.SessionDir(), "a.txt")
	if err := os.WriteFile(path, []byte("old\n"), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	target, err := jail.Resolve("a.txt")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	info, err := target.WriteAtomic([]byte("new\n"), 0o600, false)
	if err != nil {
		t.Fatalf("WriteAtomic: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", info.Mode())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(data) != "new\n" {
		t.Errorf("content = %q", data)
	}
	assertNoTempFiles(t, jail.SessionDir())
}

func TestWriteAtomicRemovesTheTempWhenRenameFails(t *testing.T) {
	t.Parallel()

	jail, _, _ := newJail(t)
	if err := os.Mkdir(filepath.Join(jail.SessionDir(), "dir"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	target, err := jail.Resolve("dir")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if _, err := target.WriteAtomic([]byte("data"), 0o600, false); err == nil {
		t.Fatal("WriteAtomic over a directory succeeded")
	}
	assertNoTempFiles(t, jail.SessionDir())
	entries, err := os.ReadDir(jail.SessionDir())
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "dir" || !entries[0].IsDir() {
		t.Errorf("session directory = %+v, want only the directory", entries)
	}
}

func TestSweepTempFilesRemovesOnlyStaleTemps(t *testing.T) {
	t.Parallel()

	jail, _, _ := newJail(t)
	dir := jail.SessionDir()
	nested := filepath.Join(dir, "src")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	stale := []string{
		filepath.Join(dir, ".artemis-tmp-stale"),
		filepath.Join(nested, ".artemis-tmp-nested"),
	}
	fresh := filepath.Join(dir, ".artemis-tmp-fresh")
	keep := filepath.Join(dir, "keep.txt")
	for _, path := range append(stale, fresh, keep) {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	old := time.Now().Add(-2 * time.Hour)
	for _, path := range stale {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatalf("chtimes: %v", err)
		}
	}

	removed, err := pathjail.SweepTempFiles(dir, time.Hour)
	if err != nil {
		t.Fatalf("SweepTempFiles: %v", err)
	}
	if removed != 2 {
		t.Errorf("removed = %d, want 2", removed)
	}
	for _, path := range stale {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s still exists", path)
		}
	}
	for _, path := range []string{fresh, keep} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s was removed: %v", path, err)
		}
	}
}

func assertNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasPrefix(entry.Name(), ".artemis-tmp-") {
			t.Errorf("temporary file left behind: %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
}
