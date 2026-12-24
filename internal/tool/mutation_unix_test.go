//go:build unix

package tool_test

import (
	"path/filepath"
	"syscall"
	"testing"

	"github.com/ijkzen/artemis/internal/tool"
)

// TestMutationToolsRejectFIFOsWithoutBlocking protects non-regular target
// refusal on blind write, edit, and patch.
func TestMutationToolsRejectFIFOsWithoutBlocking(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	pipe := filepath.Join(root, "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})

	for _, tc := range []struct{ name, input string }{
		{"write", `{"path":"pipe","content":"data"}`},
		{"edit", `{"path":"pipe","oldString":"a","newString":"b"}`},
		{"patch", patchInputJSON("*** Begin Patch\n*** Update File: pipe\n-a\n+b\n*** End Patch\n")},
	} {
		_, failure := executeTool(t, runtime, env, tc.name, tc.input)
		if failure == nil || failure.Type != "not_a_regular_file" {
			t.Errorf("%s FIFO failure = %+v, want not_a_regular_file", tc.name, failure)
		}
	}
}
