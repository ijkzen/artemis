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
	"github.com/ijkzen/artemis/protocol"
)

// Invariant: through real daemon.Start assembly (config decode -> registry ->
// adapter -> provider -> wire HTTP), an openai-chat provider replays prior
// assistant reasoning into subsequent tool-loop requests on compatible
// endpoints by default, supports a custom replay field name, and can be
// explicitly disabled with reasoningField: "".
func TestDaemonOpenAIChatReasoningReplayAssembly(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name          string
		extraProvider string
		wantKey       string
		wantReplay    bool
	}{
		{name: "default compatible endpoint replays reasoning_content", extraProvider: "", wantKey: "reasoning_content", wantReplay: true},
		{name: "explicit empty reasoningField disables replay", extraProvider: `"reasoningField": "",`, wantKey: "reasoning_content", wantReplay: false},
		{name: "custom reasoningField name used on wire", extraProvider: `"reasoningField": "reasoning",`, wantKey: "reasoning", wantReplay: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			const thought = "UNIQUE-REPLAYED-THOUGHT-42"
			var mu sync.Mutex
			var bodies []map[string]any
			modelCalls := 0

			modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/chat/completions" {
					http.NotFound(w, r)
					return
				}
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				mu.Lock()
				bodies = append(bodies, body)
				modelCalls++
				call := modelCalls
				mu.Unlock()

				w.Header().Set("Content-Type", "text/event-stream")
				flusher, _ := w.(http.Flusher)
				writeChunk := func(v any) {
					raw, _ := json.Marshal(v)
					_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
					if flusher != nil {
						flusher.Flush()
					}
				}
				if call == 1 {
					writeChunk(map[string]any{
						"id": "c1", "object": "chat.completion.chunk", "created": 1, "model": "wire-model",
						"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"reasoning_content": thought}, "finish_reason": nil}},
					})
					writeChunk(map[string]any{
						"id": "c1", "object": "chat.completion.chunk", "created": 1, "model": "wire-model",
						"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{
							map[string]any{"index": 0, "id": "call_w1", "type": "function", "function": map[string]any{
								"name": "write", "arguments": `{"path":"replayed.txt","content":"ok"}`,
							}},
						}}, "finish_reason": nil}},
					})
					writeChunk(map[string]any{
						"id": "c1", "object": "chat.completion.chunk", "created": 1, "model": "wire-model",
						"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}},
						"usage":   map[string]any{"prompt_tokens": 30, "completion_tokens": 20, "total_tokens": 50},
					})
				} else {
					writeChunk(map[string]any{
						"id": "c2", "object": "chat.completion.chunk", "created": 1, "model": "wire-model",
						"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": "all done"}, "finish_reason": nil}},
					})
					writeChunk(map[string]any{
						"id": "c2", "object": "chat.completion.chunk", "created": 1, "model": "wire-model",
						"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
						"usage":   map[string]any{"prompt_tokens": 60, "completion_tokens": 4, "total_tokens": 64},
					})
				}
				_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			}))
			defer modelSrv.Close()

			base := t.TempDir()
			configHome := filepath.Join(base, "config")
			home := filepath.Join(base, "home")
			workdir := filepath.Join(base, "work")
			for _, d := range []string{configHome, home, workdir} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			cfg := fmt.Sprintf(`{
  "model": "localchat/wire-model",
  "providers": {
    "localchat": {
      %s
      "protocol": "openai-chat",
      "baseURL": %q,
      "auth": {"type": "none"},
      "models": {
        "wire-model": {"modelID": "wire-model", "tools": true, "limit": {"context": 100000, "output": 4096}}
      }
    }
  }
}`, tc.extraProvider, modelSrv.URL+"/v1")
			cfgPath := filepath.Join(base, "bench-config.jsonc")
			if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
				t.Fatal(err)
			}

			srv := startTestServer(t, daemon.Options{
				StateDir:   filepath.Join(base, "state"),
				ConfigPath: cfgPath,
				ConfigHome: configHome,
				Home:       home,
			})
			httpServer := httptest.NewServer(srv.Handler())
			t.Cleanup(httpServer.Close)
			httpClient := &http.Client{Transport: &bearerTransport{token: srv.LocalToken(), base: http.DefaultTransport}}
			api, err := protocol.NewClient(httpServer.URL, protocol.WithClient(httpClient))
			if err != nil {
				t.Fatal(err)
			}

			ctx := context.Background()
			ws, err := api.CreateWorkspace(ctx, &protocol.CreateWorkspaceRequest{Root: protocol.NewOptString(workdir)})
			if err != nil {
				t.Fatalf("CreateWorkspace: %v", err)
			}
			sess, err := api.CreateSession(ctx, &protocol.CreateSessionRequest{WorkspaceID: ws.ID})
			if err != nil {
				t.Fatalf("CreateSession: %v", err)
			}
			if _, err := api.CreatePrompt(ctx, &protocol.PromptRequest{
				Text:     protocol.NewOptString("Create replayed.txt with ok"),
				Delivery: protocol.OptInboxDelivery{Value: protocol.InboxDeliveryQueue, Set: true},
			}, protocol.CreatePromptParams{ID: sess.ID}); err != nil {
				t.Fatalf("CreatePrompt: %v", err)
			}

			deadline := time.Now().Add(30 * time.Second)
			for time.Now().Before(deadline) {
				syncView, err := api.GetSessionSync(ctx, protocol.GetSessionSyncParams{ID: sess.ID})
				if err != nil {
					t.Fatalf("GetSessionSync: %v", err)
				}
				if syncView.Execution.Set {
					st := syncView.Execution.Value.Status
					if st == protocol.ExecutionStatusFailed || st == protocol.ExecutionStatusInterrupted {
						t.Fatalf("execution ended %s, want succeeded", st)
					}
					if st == protocol.ExecutionStatusSucceeded {
						break
					}
				}
				time.Sleep(15 * time.Millisecond)
			}
			if data, err := os.ReadFile(filepath.Join(workdir, "replayed.txt")); err != nil || string(data) != "ok" {
				t.Fatalf("tool output file = %q err=%v, want ok", string(data), err)
			}

			mu.Lock()
			gotBodies := append([]map[string]any(nil), bodies...)
			mu.Unlock()
			var mainBodies []map[string]any
			for _, b := range gotBodies {
				if tools, ok := b["tools"].([]any); ok && len(tools) > 0 {
					mainBodies = append(mainBodies, b)
				}
			}
			if len(mainBodies) < 2 {
				t.Fatalf("main tool-loop requests = %d, want >= 2 (total http=%d)", len(mainBodies), len(gotBodies))
			}
			req2 := mainBodies[1]
			msgs, _ := req2["messages"].([]any)
			foundAssistant := false
			for _, m := range msgs {
				mm, ok := m.(map[string]any)
				if !ok || mm["role"] != "assistant" {
					continue
				}
				if _, hasCalls := mm["tool_calls"]; !hasCalls {
					continue
				}
				foundAssistant = true
				rawVal, has := mm[tc.wantKey]
				if !tc.wantReplay {
					if has {
						t.Errorf("assistant replay message unexpectedly contains %s = %v when replay disabled", tc.wantKey, rawVal)
					}
					if _, other := mm["reasoning_content"]; other && tc.wantKey != "reasoning_content" {
						t.Errorf("custom field requested but reasoning_content also present")
					}
					continue
				}
				if !has || !strings.Contains(fmt.Sprint(rawVal), thought) {
					t.Errorf("second step assistant message missing %s containing thought %q; entry=%v", tc.wantKey, thought, mm)
				}
			}
			if !foundAssistant {
				t.Fatalf("second request messages contain no assistant tool-call message: %v", msgs)
			}
		})
	}
}
