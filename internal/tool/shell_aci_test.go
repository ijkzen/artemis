package tool_test

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/tool"
)

func runACIShell(t *testing.T, opts tool.Options, env *tool.Env, command string, timeoutMs int) (*tool.Result, *tool.Failure) {
	t.Helper()
	rt := tool.NewRuntime(opts)
	in := map[string]any{"command": command}
	if timeoutMs > 0 {
		in["timeout"] = timeoutMs
	}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	return rt.Execute(context.Background(), env, tool.Call{
		ID: "call_aci_" + strings.ReplaceAll(t.Name(), "/", "_"), Name: "shell", Input: raw,
	})
}

// Invariant: shell results put exit code and timeout on the first line, give
// explicit empty-output messages, and add a PATH hint on exit 127 (P1-3).
func TestShellExitTimeoutAndEmptyOutputAreExplicitUpFront(t *testing.T) {
	t.Parallel()

	newShellEnv := func(t *testing.T) *tool.Env {
		env, _ := newEnv(t)
		env.ShellPath = unixShellPath(t)
		return env
	}

	t.Run("nonzero exit code on first line", func(t *testing.T) {
		env := newShellEnv(t)
		res, failure := runACIShell(t, tool.Options{Gate: allowAllGate{}}, env, "printf 'hello-out'; exit 3", 0)
		if failure != nil {
			t.Fatalf("nonzero exit failed call: %+v", failure)
		}
		text := resultText(t, res)
		if !strings.HasPrefix(text, "Exit code: 3") {
			t.Errorf("first line = %q, want Exit code: 3 prefix; full=%q", strings.SplitN(text, "\n", 2)[0], text)
		}
		if !strings.Contains(text, "hello-out") {
			t.Errorf("output missing command stdout: %q", text)
		}
	})

	t.Run("empty exit 0 explicit", func(t *testing.T) {
		env := newShellEnv(t)
		res, failure := runACIShell(t, tool.Options{Gate: allowAllGate{}}, env, "exit 0", 0)
		if failure != nil {
			t.Fatalf("exit 0 failed: %+v", failure)
		}
		if got := resultText(t, res); got != "Command ran successfully with exit code 0 and produced no output." {
			t.Errorf("empty success text = %q", got)
		}
	})

	t.Run("empty nonzero exit mentions exit code and no output", func(t *testing.T) {
		env := newShellEnv(t)
		res, failure := runACIShell(t, tool.Options{Gate: allowAllGate{}}, env, "exit 9", 0)
		if failure != nil {
			t.Fatalf("exit 9 failed: %+v", failure)
		}
		text := resultText(t, res)
		if !strings.HasPrefix(text, "Exit code: 9") || !strings.Contains(strings.ToLower(text), "no output") {
			t.Errorf("empty exit 9 text = %q, want exit code first and no-output note", text)
		}
	})

	t.Run("command not found 127 names PATH", func(t *testing.T) {
		env := newShellEnv(t)
		res, failure := runACIShell(t, tool.Options{Gate: allowAllGate{}}, env, "definitely_missing_cmd_xyz_98765", 0)
		if failure != nil {
			t.Fatalf("127 should return result not tool failure: %+v", failure)
		}
		text := resultText(t, res)
		if !strings.HasPrefix(text, "Exit code: 127") || !strings.Contains(text, "PATH") {
			t.Errorf("127 text = %q, want Exit code: 127 first line and PATH guidance", text)
		}
	})

	t.Run("timeout first line names ms and group termination plus retry hint", func(t *testing.T) {
		env := newShellEnv(t)
		res, failure := runACIShell(t, tool.Options{Gate: allowAllGate{}}, env, "echo early; sleep 2", 100)
		if failure != nil {
			t.Fatalf("timeout failed call: %+v", failure)
		}
		text := resultText(t, res)
		if !strings.HasPrefix(text, "Timed out after 100 ms (process group terminated)") {
			t.Errorf("timeout first line = %q, want Timed out after 100 ms (process group terminated)", strings.SplitN(text, "\n", 2)[0])
		}
		if !strings.Contains(text, "early") || !strings.Contains(text, "Command exceeded timeout of 100 ms") {
			t.Errorf("timeout text dropped partial output or retry hint: %q", text)
		}
	})
}

// Invariant: oversized shell output retains both the beginning and the tail
// inline, keeps the exit status visible, stays inside maxBytes when budget
// permits, and spills full output to a readable file (P1-3 + ADR-0020).
func TestShellTruncationKeepsHeadAndTailAndSpillsFullText(t *testing.T) {
	t.Parallel()

	env, _ := newEnv(t)
	env.ShellPath = unixShellPath(t)
	env.ToolOutputDir = t.TempDir()

	res, failure := runACIShell(t, tool.Options{
		Gate: allowAllGate{}, ToolOutputMaxLines: 30, ToolOutputMaxBytes: 2048,
	}, env, "echo HEAD_SENTINEL_001; seq 1 200; echo TAIL_SENTINEL_200", 0)
	if failure != nil {
		t.Fatalf("shell failed: %+v", failure)
	}
	text := resultText(t, res)
	if !strings.Contains(text, "HEAD_SENTINEL_001") {
		t.Errorf("truncated inline text lost head sentinel: %q", text[:min(400, len(text))])
	}
	if !strings.Contains(text, "TAIL_SENTINEL_200") {
		t.Errorf("truncated inline text lost tail sentinel (only prefix kept?): tail=%q", text[max(0, len(text)-400):])
	}
	if !strings.Contains(text, "full output saved to ") {
		t.Errorf("missing spill marker with path: %q", text)
	}
	if len(text) > 2048 {
		t.Errorf("inline result bytes = %d, want <= maxBytes 2048", len(text))
	}
	if got := countTextLines(text); got > 30 {
		t.Errorf("inline result lines = %d, want <= maxLines 30", got)
	}

	var meta map[string]any
	if err := json.Unmarshal(res.Metadata, &meta); err != nil {
		t.Fatal(err)
	}
	if meta["truncated"] != true {
		t.Fatalf("metadata truncated = %v, want true", meta["truncated"])
	}
	path, _ := meta["outputPath"].(string)
	if path == "" {
		t.Fatal("metadata outputPath empty")
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("spill file unreadable: %v", err)
	}
	if !strings.Contains(string(saved), "HEAD_SENTINEL_001") || !strings.Contains(string(saved), "TAIL_SENTINEL_200") {
		t.Errorf("spill file incomplete (len=%d)", len(saved))
	}
}

func countTextLines(s string) int {
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n")
	if !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

// Invariant: shell description and background ack tell the model completion
// notifications arrive automatically and polling is wasteful (P1-3).
func TestShellDescriptionDiscouragesPolling(t *testing.T) {
	t.Parallel()
	desc := (&tool.Shell{}).Description()
	if !strings.Contains(strings.ToLower(desc), "poll") || !strings.Contains(strings.ToLower(desc), "notif") {
		t.Errorf("shell description lacks anti-polling/notification guidance: %q", desc)
	}
}
