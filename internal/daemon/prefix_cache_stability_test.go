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

// Invariant: when a workspace contains AGENTS.md (wrapped as untrusted),
// consecutive steps of the same session send a byte-identical system prompt
// over HTTP so provider prompt caching is not invalidated per step.
func TestDaemonSystemPrefixStableAcrossStepsWithAgentsMD(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var systemTexts []string
	calls := 0
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if tools, ok := body["tools"].([]any); ok && len(tools) > 0 {
			mu.Lock()
			calls++
			call := calls
			if msgs, ok := body["messages"].([]any); ok && len(msgs) > 0 {
				if sys, ok := msgs[0].(map[string]any); ok && sys["role"] == "system" {
					systemTexts = append(systemTexts, fmt.Sprint(sys["content"]))
				}
			}
			mu.Unlock()

			w.Header().Set("Content-Type", "text/event-stream")
			writeChunk := func(v any) {
				raw, _ := json.Marshal(v)
				_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
			}
			if call == 1 {
				writeChunk(map[string]any{
					"id": "c1", "object": "chat.completion.chunk", "created": 1, "model": "m",
					"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{
						map[string]any{"index": 0, "id": "cw", "type": "function", "function": map[string]any{
							"name": "write", "arguments": `{"path":"ok.txt","content":"ok"}`,
						}},
					}}, "finish_reason": nil}},
				})
				writeChunk(map[string]any{
					"id": "c1", "object": "chat.completion.chunk", "created": 1, "model": "m",
					"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}},
				})
			} else {
				writeChunk(map[string]any{
					"id": "c2", "object": "chat.completion.chunk", "created": 1, "model": "m",
					"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": "done"}, "finish_reason": nil}},
				})
				writeChunk(map[string]any{
					"id": "c2", "object": "chat.completion.chunk", "created": 1, "model": "m",
					"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
				})
			}
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		// Non-main side request (title): minimal stop response
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"id\":\"t\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Title\"},\"finish_reason\":null}]}\n\ndata: {\"id\":\"t\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer modelSrv.Close()

	base := t.TempDir()
	workdir := filepath.Join(base, "work")
	if err := os.MkdirAll(workdir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workdir, "AGENTS.md"), []byte("Project rule: keep changes small."), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(base, "cfg.jsonc")
	cfg := fmt.Sprintf(`{
  "model": "prefixp/m",
  "providers": {"prefixp": {"protocol": "openai-chat", "baseURL": %q, "auth": {"type": "none"},
    "models": {"m": {"modelID": "m", "tools": true}}}}
}`, modelSrv.URL+"/v1")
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
		Text: protocol.NewOptString("go"), Delivery: protocol.OptInboxDelivery{Value: protocol.InboxDeliveryQueue, Set: true},
	}, protocol.CreatePromptParams{ID: sess.ID}); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		syncView, err := api.GetSessionSync(ctx, protocol.GetSessionSyncParams{ID: sess.ID})
		if err != nil {
			t.Fatal(err)
		}
		if syncView.Execution.Set && syncView.Execution.Value.Status == protocol.ExecutionStatusSucceeded {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(systemTexts) < 2 {
		t.Fatalf("captured main system prompts = %d, want >= 2", len(systemTexts))
	}
	if !strings.Contains(systemTexts[0], "<untrusted-") {
		t.Fatalf("expected AGENTS.md wrapped as untrusted tag; system=%s", systemTexts[0])
	}
	for i := 1; i < len(systemTexts); i++ {
		if systemTexts[i] != systemTexts[0] {
			t.Errorf("system prompt changed between step 1 and step %d (nonce/cache drift)", i+1)
		}
	}
}
