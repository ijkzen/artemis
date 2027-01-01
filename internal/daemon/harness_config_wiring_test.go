package daemon_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/protocol"
)

// Invariant: daemon wires global harness config into runtime edit matching
// and verification gate. Defaults (harness omitted) auto-strip read line
// prefixes and nudge once before stopping unverified; config opt-outs disable
// each independently (P1-2 + P1-4 config contract, not field-presence).
func TestDaemonWiresHarnessSettingsIntoEditAndVerifyGuard(t *testing.T) {
	t.Parallel()

	runScenario := func(t *testing.T, harnessJSON string, optOut bool, wantMainCalls int, wantPrefixRejected, wantVerifyNudge bool) {
		t.Helper()
		base := t.TempDir()
		workdir := filepath.Join(base, "work")
		if err := os.MkdirAll(workdir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(workdir, "a.txt"), []byte("hello\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		var mu sync.Mutex
		mainCalls := 0
		prefixRejected := false
		sawVerifyNudge := false

		modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			tools, _ := body["tools"].([]any)
			writeChunk := func(v any) {
				raw, _ := json.Marshal(v)
				_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
			}
			chunkBase := func() map[string]any {
				return map[string]any{"id": "c", "object": "chat.completion.chunk", "created": 1, "model": "m"}
			}
			withChoice := func(delta map[string]any, finish any) {
				ch := chunkBase()
				ch["choices"] = []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}
				writeChunk(ch)
			}
			writeTextStop := func(text string) {
				withChoice(map[string]any{"content": text}, nil)
				withChoice(map[string]any{}, "stop")
				_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			}
			writeToolCall := func(id, name string, args map[string]any) {
				rawArgs, _ := json.Marshal(args)
				call := map[string]any{
					"index": 0, "id": id, "type": "function",
					"function": map[string]any{"name": name, "arguments": string(rawArgs)},
				}
				withChoice(map[string]any{"tool_calls": []any{call}}, nil)
				withChoice(map[string]any{}, "tool_calls")
				_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			}

			if len(tools) == 0 {
				writeTextStop("Title")
				return
			}

			mu.Lock()
			defer mu.Unlock()
			mainCalls++
			rawBytes, _ := json.Marshal(body["messages"])
			rawText := string(rawBytes)
			if strings.Contains(rawText, "Could not find oldString") {
				prefixRejected = true
			}
			if strings.Contains(rawText, "You edited files but have not run any command/check since your last edit.") {
				sawVerifyNudge = true
			}

			switch mainCalls {
			case 1:
				writeToolCall("e1", "edit", map[string]any{"path": "a.txt", "oldString": "1: hello", "newString": "world"})
			case 2:
				if optOut && prefixRejected {
					writeToolCall("e2", "edit", map[string]any{"path": "a.txt", "oldString": "hello", "newString": "world"})
					return
				}
				writeTextStop("Done without running commands")
			default:
				writeTextStop("Done after verification or exact edit")
			}
		}))
		defer modelSrv.Close()

		cfg := fmt.Sprintf(`{
  "model": "hcfg/m",
  %s
  "providers": {"hcfg": {"protocol": "openai-chat", "baseURL": %q, "auth": {"type": "none"}, "models": {"m": {"modelID": "m", "tools": true}}}}
}`, harnessJSON, modelSrv.URL+"/v1")
		cfgPath := filepath.Join(base, "cfg.jsonc")
		if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}

		srv := startTestServer(t, daemon.Options{
			StateDir: filepath.Join(base, "state"), ConfigPath: cfgPath,
			ConfigHome: filepath.Join(base, "config"), Home: filepath.Join(base, "home"),
			Permissions: permission.Config{
				Global: []permission.Rule{{Action: permission.ActionAll, Resource: "*", Effect: permission.Allow, Layer: permission.LayerGlobal}},
			},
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
			Text: protocol.NewOptString("edit file"), Delivery: protocol.OptInboxDelivery{Value: protocol.InboxDeliveryQueue, Set: true},
		}, protocol.CreatePromptParams{ID: sess.ID}); err != nil {
			t.Fatal(err)
		}

		finalStatus := ""
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			view, err := api.GetSessionSync(ctx, protocol.GetSessionSyncParams{ID: sess.ID})
			if err != nil {
				t.Fatal(err)
			}
			if view.Execution.Set {
				st := view.Execution.Value.Status
				if st == protocol.ExecutionStatusSucceeded || st == protocol.ExecutionStatusFailed || st == protocol.ExecutionStatusInterrupted {
					finalStatus = string(st)
					break
				}
			}
			time.Sleep(25 * time.Millisecond)
		}

		mu.Lock()
		defer mu.Unlock()
		if finalStatus != string(protocol.ExecutionStatusSucceeded) {
			t.Fatalf("execution final status = %q, want succeeded (mainCalls=%d prefixRejected=%v)", finalStatus, mainCalls, prefixRejected)
		}
		if mainCalls != wantMainCalls {
			t.Errorf("main model calls = %d, want %d", mainCalls, wantMainCalls)
		}
		if prefixRejected != wantPrefixRejected {
			t.Errorf("prefixRejected = %v, want %v", prefixRejected, wantPrefixRejected)
		}
		if sawVerifyNudge != wantVerifyNudge {
			t.Errorf("sawVerifyNudge = %v, want %v", sawVerifyNudge, wantVerifyNudge)
		}
		data, err := os.ReadFile(filepath.Join(workdir, "a.txt"))
		if err != nil || string(data) != "world\n" {
			t.Errorf("final file content = %q (%v), want world", string(data), err)
		}
	}

	t.Run("defaults enable prefix strip and verify nudge", func(t *testing.T) {
		t.Parallel()
		runScenario(t, "", false, 3, false, true)
	})

	t.Run("config opt-outs disable prefix strip and verify nudge", func(t *testing.T) {
		t.Parallel()
		runScenario(t, `"harness": {"editPrefixStrip": false, "verifyEditGuard": false},`, true, 3, true, false)
	})
}
