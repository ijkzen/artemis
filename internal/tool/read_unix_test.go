//go:build unix

package tool_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/tool"
)

// TestReadRejectsFIFOWithoutBlocking proves the type check happens before the
// open: opening a FIFO read-only blocks until a writer appears.
func TestReadRejectsFIFOWithoutBlocking(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	pipe := filepath.Join(root, "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	// The jail's type check uses Lstat, so the open must not happen at all.
	if _, err := os.Lstat(pipe); err != nil {
		t.Fatalf("lstat: %v", err)
	}

	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	failures := make(chan *tool.Failure, 1)
	go func() {
		_, failure := runtime.Execute(context.Background(), env, tool.Call{
			ID: "call_1", Name: "read", Input: json.RawMessage(`{"path":"pipe"}`),
		})
		failures <- failure
	}()

	select {
	case failure := <-failures:
		if failure == nil || failure.Type != "not_a_regular_file" {
			t.Fatalf("failure = %+v, want not_a_regular_file", failure)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("read blocked on a FIFO")
	}
}
