package daemon_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/protocol"
)

// Invariant: shell.defaultTimeoutMs, shell.maxTimeoutMs, shell.path and
// toolOutput.maxLines/maxBytes configured in config JSONC actually change
// runtime shell tool behavior (not hardcoded defaults).
func TestDaemonWiresShellAndToolOutputSettingsIntoRuntime(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	workdir := filepath.Join(base, "work")
	if err := os.MkdirAll(workdir, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(base, "wrapper-ran.txt")

	// Custom shell wrapper that records invocation and delegates to the real
	// bash. Windows cannot exec an extensionless #! script (LookPath requires a
	// PATHEXT extension such as .exe), so on Windows compile a tiny bash.exe
	// wrapper (named bash.exe so newShellSpec passes bash's flags) instead.
	realBash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatalf("locate bash for shell wrapper: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(base, "custombin"), 0o700); err != nil {
		t.Fatal(err)
	}
	var wrapper string
	if runtime.GOOS == "windows" {
		wrapper = filepath.Join(base, "custombin", "bash.exe")
		src := filepath.Join(base, "wrapper.go")
		program := fmt.Sprintf(`package main

import (
	"fmt"
	"os"
	"os/exec"
)

func main() {
	f, err := os.OpenFile(%q, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err == nil {
		_, _ = f.WriteString("ran\n")
		_ = f.Close()
	}
	cmd := exec.Command(%q, os.Args[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			os.Exit(ee.ExitCode())
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
`, marker, realBash)
		if err := os.WriteFile(src, []byte(program), 0o600); err != nil {
			t.Fatal(err)
		}
		build := exec.Command("go", "build", "-o", wrapper, src)
		build.Dir = base
		build.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build Windows shell wrapper: %v\n%s", err, out)
		}
	} else {
		wrapper = filepath.Join(base, "custombin", "bash")
		script := fmt.Sprintf("#!/bin/sh\nprintf 'ran\\n' >> %q\nexec %q \"$@\"\n", marker, realBash)
		if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	calls := 0
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		tools, _ := body["tools"].([]any)
		writeChunk := func(v any) {
			raw, _ := json.Marshal(v)
			_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
		}
		if len(tools) == 0 {
			writeChunk(map[string]any{"id": "t", "object": "chat.completion.chunk", "created": 1, "model": "m", "choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": "T"}, "finish_reason": nil}}})
			writeChunk(map[string]any{"id": "t", "object": "chat.completion.chunk", "created": 1, "model": "m", "choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}}})
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		calls++
		switch calls {
		case 1:
			// Ask shell with timeout exceeding configured max (5000 > 4567): must be rejected.
			writeChunk(map[string]any{"id": "c", "object": "chat.completion.chunk", "created": 1, "model": "m", "choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": "t1", "type": "function", "function": map[string]any{"name": "bash", "arguments": `{"command":"touch should-not-run","timeout":5000}`}}}}, "finish_reason": nil}}})
			writeChunk(map[string]any{"id": "c", "object": "chat.completion.chunk", "created": 1, "model": "m", "choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}}})
		case 2:
			writeChunk(map[string]any{"id": "c", "object": "chat.completion.chunk", "created": 1, "model": "m", "choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": "call_seq_2", "type": "function", "function": map[string]any{"name": "bash", "arguments": `{"command":"seq 1 40"}`}}}}, "finish_reason": nil}}})
			writeChunk(map[string]any{"id": "c", "object": "chat.completion.chunk", "created": 1, "model": "m", "choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}}})
		case 3:
			// Default timeout check indirectly via normal command passing through wrapper shell.path.
			writeChunk(map[string]any{"id": "c", "object": "chat.completion.chunk", "created": 1, "model": "m", "choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": "t3", "type": "function", "function": map[string]any{"name": "bash", "arguments": `{"command":"echo wrapped-ok"}`}}}}, "finish_reason": nil}}})
			writeChunk(map[string]any{"id": "c", "object": "chat.completion.chunk", "created": 1, "model": "m", "choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}}})
		default:
			writeChunk(map[string]any{"id": "c", "object": "chat.completion.chunk", "created": 1, "model": "m", "choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": "finished all three"}, "finish_reason": nil}}})
			writeChunk(map[string]any{"id": "c", "object": "chat.completion.chunk", "created": 1, "model": "m", "choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}}})
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer modelSrv.Close()

	cfg := fmt.Sprintf(`{
  "model": "toolcfg/m",
  "shell": {"path": %q, "defaultTimeoutMs": 3456, "maxTimeoutMs": 4567},
  "toolOutput": {"maxLines": 5, "maxBytes": 4096},
  "providers": {"toolcfg": {"protocol": "openai-chat", "baseURL": %q, "auth": {"type": "none"}, "models": {"m": {"modelID": "m", "tools": true}}}}
}`, wrapper, modelSrv.URL+"/v1")
	cfgPath := filepath.Join(base, "cfg.jsonc")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	srv := startTestServer(t, daemon.Options{
		StateDir: filepath.Join(base, "state"), ConfigPath: cfgPath,
		ConfigHome: filepath.Join(base, "config"), Home: filepath.Join(base, "home"),
	})
	httpServer := httptest.NewServer(srv.Handler())
	t.Cleanup(httpServer.Close)
	api, err := protocol.NewClient(httpServer.URL, protocol.WithClient(&http.Client{
		Transport: &bearerTransport{token: srv.LocalToken(), base: http.DefaultTransport},
	}))
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	ws, err := api.CreateWorkspace(ctx, &protocol.CreateWorkspaceRequest{Root: protocol.NewOptString(workdir)})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := api.CreateSession(ctx, &protocol.CreateSessionRequest{WorkspaceID: ws.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.CreatePrompt(ctx, &protocol.PromptRequest{
		Text: protocol.NewOptString("run three shell steps"), Delivery: protocol.OptInboxDelivery{Value: protocol.InboxDeliveryQueue, Set: true},
	}, protocol.CreatePromptParams{ID: sess.ID}); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(40 * time.Second)
	var raw string
	finalStatus := ""
	for time.Now().Before(deadline) {
		syncView, err := api.GetSessionSync(ctx, protocol.GetSessionSyncParams{ID: sess.ID})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(syncView)
		raw = string(b)
		if syncView.Execution.Set {
			st := syncView.Execution.Value.Status
			if st == protocol.ExecutionStatusSucceeded || st == protocol.ExecutionStatusFailed || st == protocol.ExecutionStatusInterrupted {
				finalStatus = string(st)
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}

	if finalStatus != string(protocol.ExecutionStatusSucceeded) {
		t.Fatalf("turn did not reach succeeded (status=%q); snippet=%s", finalStatus, snippetAround(raw, "error", 400))
	}
	if !strings.Contains(raw, "4567") {
		t.Errorf("expected timeout validation message naming configured max 4567; raw snippet=%s", snippetAround(raw, "4567", 200))
	}
	if _, err := os.Stat(filepath.Join(workdir, "should-not-run")); !os.IsNotExist(err) {
		t.Errorf("command exceeding configured shell max timeout was executed (should-not-run exists)")
	}
	if !strings.Contains(raw, "full output saved to") {
		t.Errorf("expected shell output truncated to maxLines=5; raw=%s", raw[len(raw)/2:])
	}
	data, err := os.ReadFile(marker)
	if err != nil || !strings.Contains(string(data), "ran") {
		t.Errorf("custom configured shell.path wrapper was not invoked (marker=%q err=%v)", string(data), err)
	}
}

func snippetAround(s, needle string, n int) string {
	i := strings.Index(s, needle)
	if i < 0 {
		if len(s) > n {
			return s[:n]
		}
		return s
	}
	end := i + len(needle) + n
	if end > len(s) {
		end = len(s)
	}
	return s[i:end]
}
