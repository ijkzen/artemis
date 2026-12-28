//go:build unix

package telemetry_test

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/telemetry"
)

// FIFOs must be refused via Lstat before OpenFile so opening a write-only pipe
// without a reader never blocks the caller (S10).
func TestOpenJSONLExporterRejectsFIFOWithoutBlocking(t *testing.T) {
	t.Parallel()

	fifo := filepath.Join(t.TempDir(), "spans.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	start := time.Now()
	if _, err := telemetry.OpenJSONLExporter(fifo); err == nil {
		t.Fatal("OpenJSONLExporter accepted FIFO, want error")
	}
	if elapsed := time.Since(start); elapsed > 1*time.Second {
		t.Fatalf("FIFO rejection took %v, want non-blocking Lstat rejection", elapsed)
	}
}
