package tool_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/tool"
)

type recordingInstructionLoader struct {
	mu    sync.Mutex
	calls [][]string
	err   error
}

func (l *recordingInstructionLoader) LoadInstructions(_ context.Context, sessionID string, paths []string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, append([]string(nil), paths...))
	return l.err
}

func (l *recordingInstructionLoader) callCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.calls)
}

// read invokes the optional loader only after a successful non-external read;
// failures, permission refusals, and external reads never call it, and loader
// errors never turn a successful read into a failure.
func TestReadLazyInstructionTriggerBoundaries(t *testing.T) {
	t.Parallel()

	t.Run("file and directory success", func(t *testing.T) {
		t.Parallel()
		env, root := newEnv(t)
		loader := &recordingInstructionLoader{}
		env.InstructionLoader = loader
		writeFile(t, filepath.Join(root, "pkg"), "AGENTS.md", "PKG RULES")
		writeFile(t, filepath.Join(root, "pkg", "sub"), "AGENTS.md", "SUB RULES")
		writeFile(t, filepath.Join(root, "pkg", "sub"), "a.txt", "alpha")

		if _, failure := run(t, env, `{"path":"pkg/sub/a.txt"}`); failure != nil {
			t.Fatalf("file read failed: %+v", failure)
		}
		if _, failure := run(t, env, `{"path":"pkg/sub"}`); failure != nil {
			t.Fatalf("directory read failed: %+v", failure)
		}
		if loader.callCount() != 2 {
			t.Fatalf("loader calls = %d, want 2", loader.callCount())
		}
		want := []string{filepath.Join(root, "pkg", "sub", "AGENTS.md"), filepath.Join(root, "pkg", "AGENTS.md")}
		resolvedWant, err := filepath.EvalSymlinks(want[0])
		if err != nil {
			t.Fatalf("resolve sub AGENTS.md: %v", err)
		}
		resolvedParent, err := filepath.EvalSymlinks(want[1])
		if err != nil {
			t.Fatalf("resolve pkg AGENTS.md: %v", err)
		}
		want = []string{resolvedWant, resolvedParent}
		for i, call := range loader.calls {
			if len(call) != 2 || call[0] != want[0] || call[1] != want[1] {
				t.Errorf("call %d paths = %v, want %v", i, call, want)
			}
		}
	})

	t.Run("failures and gate refusal do not load", func(t *testing.T) {
		t.Parallel()
		env, root := newEnv(t)
		writeFile(t, root, "pkg/AGENTS.md", "PKG RULES")
		writeFile(t, root, "pkg/binary.bin", "ab\x00cd")
		writeFile(t, root, "pkg/a.txt", "one\n")
		loader := &recordingInstructionLoader{}
		env.InstructionLoader = loader

		for _, input := range []string{
			`{"path":"pkg/missing.txt"}`,
			`{"path":"pkg/binary.bin"}`,
			`{"path":"pkg/a.txt","offset":99}`,
		} {
			if _, failure := run(t, env, input); failure == nil {
				t.Fatalf("read %s succeeded, want failure", input)
			}
		}
		gate := &fakeGate{err: permission.ErrDeniedByRule}
		rt := tool.NewRuntime(tool.Options{Gate: gate})
		if _, failure := rt.Execute(context.Background(), env, tool.Call{
			ID: "call_denied", Name: "read", Input: []byte(`{"path":"pkg/a.txt"}`),
		}); failure == nil {
			t.Fatal("denied read succeeded")
		}
		if loader.callCount() != 0 {
			t.Errorf("loader called %d times for failed reads, want 0", loader.callCount())
		}
	})

	t.Run("external read does not load", func(t *testing.T) {
		t.Parallel()
		env, root := newEnv(t)
		external := t.TempDir()
		writeFile(t, external, "AGENTS.md", "EXTERNAL RULES")
		writeFile(t, external, "note.txt", "external note")
		loader := &recordingInstructionLoader{}
		env.InstructionLoader = loader

		if _, failure := run(t, env, fmt.Sprintf(`{"path":%q}`, filepath.Join(external, "note.txt"))); failure != nil {
			t.Fatalf("external read failed: %+v", failure)
		}
		if loader.callCount() != 0 {
			t.Errorf("loader called %d times for external read, want 0 (root=%s)", loader.callCount(), root)
		}
	})

	t.Run("loader error does not fail read", func(t *testing.T) {
		t.Parallel()
		env, root := newEnv(t)
		writeFile(t, root, "pkg/AGENTS.md", "PKG RULES")
		writeFile(t, root, "pkg/a.txt", "hello\n")
		env.InstructionLoader = &recordingInstructionLoader{err: errors.New("publish unavailable")}
		result, failure := run(t, env, `{"path":"pkg/a.txt"}`)
		if failure != nil || result == nil {
			t.Fatalf("read failed when loader errored: %+v", failure)
		}
	})
}
