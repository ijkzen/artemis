package logging_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/logging"
)

func TestRotatingWriterKeepsBoundedSegments(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "logs", "artemisd.log")
	writer, err := logging.Open(path, 100, 3)
	if err != nil {
		t.Fatalf("logging.Open: %v", err)
	}
	chunk := strings.Repeat("a", 60)
	for i := 0; i < 5; i++ {
		if _, err := writer.Write([]byte(chunk)); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("read log directory: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("log files = %d, want 3 (current + two archives)", len(entries))
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat current log: %v", err)
	}
	if info.Size() != 60 {
		t.Errorf("current log size = %d, want 60", info.Size())
	}
	archived, err := os.ReadFile(path + ".1")
	if err != nil {
		t.Fatalf("read archive: %v", err)
	}
	if len(archived) != 60 {
		t.Errorf("archive size = %d, want 60", len(archived))
	}
}

func TestRotatingWriterReopensAnExistingFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "artemisd.log")
	if err := os.WriteFile(path, []byte("first\n"), 0o600); err != nil {
		t.Fatalf("seed log: %v", err)
	}
	writer, err := logging.Open(path, 1024, 5)
	if err != nil {
		t.Fatalf("logging.Open: %v", err)
	}
	if _, err := writer.Write([]byte("second\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	if got, want := string(raw), "first\nsecond\n"; got != want {
		t.Errorf("log = %q, want %q", got, want)
	}
}

func TestOpenTightensLogPermissions(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "logs", "artemisd.log")
	writer, err := logging.Open(path, 1024, 5)
	if err != nil {
		t.Fatalf("logging.Open: %v", err)
	}
	if _, err := writer.Write([]byte("line\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat log: %v", err)
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm&0o077 != 0 {
		t.Errorf("log permissions = %o, want private", perm)
	}
}
