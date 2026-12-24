package tool_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/tool"
)

// TestBlindMutationsStillEnforcePermissionDenial proves removing the read
// tracker never bypasses permission denies on write, edit, or patch.
func TestBlindMutationsStillEnforcePermissionDenial(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	writeFile(t, root, "deny.txt", "original\n")
	gate := &searchGate{denyAction: permission.ActionEdit}
	runtime := tool.NewRuntime(tool.Options{Gate: gate})

	for _, tc := range []struct{ name, input string }{
		{"write", `{"path":"deny.txt","content":"changed\n"}`},
		{"edit", `{"path":"deny.txt","oldString":"original","newString":"changed"}`},
		{"patch", patchInputJSON("*** Begin Patch\n*** Update File: deny.txt\n-original\n+changed\n*** End Patch\n")},
	} {
		_, failure := executeTool(t, runtime, env, tc.name, tc.input)
		if failure == nil || failure.Type != "permission_denied" {
			t.Errorf("%s permission failure = %+v, want permission_denied", tc.name, failure)
		}
	}
	if got := readFile(t, filepath.Join(root, "deny.txt")); got != "original\n" {
		t.Errorf("denied mutations wrote to file: %q", got)
	}
}

// TestBlindMutationsStillEnforceReadOnlyRoots proves edit (like write and
// patch) refuses Artemis-owned read-only roots without a read.
func TestBlindMutationsStillEnforceReadOnlyRoots(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	roDir := filepath.Join(root, "tool-output")
	if err := os.Mkdir(roDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, roDir, "protected.txt", "keep me\n")
	jail, err := pathjail.New(pathjail.Options{
		SessionDir: root, WorkspaceRoot: root, ReadOnlyRoots: []string{roDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	env.Jail = jail
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})

	for _, tc := range []struct{ name, input string }{
		{"write", `{"path":"tool-output/protected.txt","content":"x"}`},
		{"edit", `{"path":"tool-output/protected.txt","oldString":"keep me","newString":"changed"}`},
		{"patch", patchInputJSON("*** Begin Patch\n*** Update File: tool-output/protected.txt\n-keep me\n+changed\n*** End Patch\n")},
	} {
		_, failure := executeTool(t, runtime, env, tc.name, tc.input)
		if failure == nil || failure.Type != "read_only_root" {
			t.Errorf("%s read-only failure = %+v, want read_only_root", tc.name, failure)
		}
	}
	if got := readFile(t, filepath.Join(roDir, "protected.txt")); got != "keep me\n" {
		t.Errorf("read-only file changed: %q", got)
	}
}

// TestConcurrentSamePathEditsSerialize proves PathLocks serialize concurrent
// read-modify-write edit cycles on the same canonical path without lost updates.
func TestConcurrentSamePathEditsSerialize(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	var lines []string
	for i := 0; i < 16; i++ {
		lines = append(lines, string(rune('a'+i)))
	}
	writeFile(t, root, "shared.txt", strings.Join(lines, "\n")+"\n")
	runtime := tool.NewRuntime(tool.Options{Gate: &searchGate{}})

	var wg sync.WaitGroup
	failures := make(chan *tool.Failure, len(lines))
	for i := 0; i < len(lines); i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			oldString := string(rune('a' + i))
			newString := strings.ToUpper(oldString)
			input := `{"path":"shared.txt","oldString":"` + oldString + `","newString":"` + newString + `"}`
			_, failure := executeTool(t, runtime, env, "edit", input)
			failures <- failure
		}(i)
	}
	wg.Wait()
	close(failures)
	for failure := range failures {
		if failure != nil {
			t.Fatalf("concurrent edit failed: %+v", failure)
		}
	}

	final := strings.Split(strings.TrimSuffix(readFile(t, filepath.Join(root, "shared.txt")), "\n"), "\n")
	if len(final) != len(lines) {
		t.Fatalf("final lines = %d, want %d: %q", len(final), len(lines), final)
	}
	for i, line := range final {
		want := strings.ToUpper(lines[i])
		if line != want {
			t.Errorf("line %d = %q, want %q (lost concurrent edit)", i, line, want)
		}
	}
}

// TestConcurrentWritesToSamePathWriteWholeFiles proves concurrent writes to
// one path never leave interleaved or partially merged content.
func TestConcurrentWritesToSamePathWriteWholeFiles(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	path := writeFile(t, root, "w.txt", "initial\n")
	runtime := tool.NewRuntime(tool.Options{Gate: &searchGate{}})

	contents := []string{
		strings.Repeat("alpha\n", 500),
		strings.Repeat("beta\n", 700),
		strings.Repeat("gamma\n", 600),
	}
	var wg sync.WaitGroup
	for _, content := range contents {
		wg.Add(1)
		go func(content string) {
			defer wg.Done()
			payload, err := json.Marshal(map[string]string{"path": "w.txt", "content": content})
			if err != nil {
				t.Errorf("marshal input: %v", err)
				return
			}
			if _, failure := executeTool(t, runtime, env, "write", string(payload)); failure != nil {
				t.Errorf("concurrent write failed: %+v", failure)
			}
		}(content)
	}
	wg.Wait()

	got := readFile(t, path)
	matched := false
	for _, content := range contents {
		if got == content {
			matched = true
			break
		}
	}
	if !matched {
		t.Errorf("final content is not one of the whole writes (len %d)", len(got))
	}
}
