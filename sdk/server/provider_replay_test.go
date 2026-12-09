package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/sdk"
)

// TestProjectProviderReasoningReplayAndCompaction exercises the production
// provider path: a project-scoped loopback provider, durable reasoning from an
// Anthropic stream, replay on the next turn, and a manual compaction that
// resolves the configured model.
func TestProjectProviderReasoningReplayAndCompaction(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	var mu sync.Mutex
	var requests []map[string]any
	providerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		requests = append(requests, body)
		count := len(requests)
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		switch count {
		case 1:
			writeAnthropicEvent(w, "message_start", `{"type":"message_start","message":{"usage":{"input_tokens":4}}}`)
			writeAnthropicEvent(w, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`)
			writeAnthropicEvent(w, "content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"secret plan"}}`)
			writeAnthropicEvent(w, "content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-xyz"}}`)
			writeAnthropicEvent(w, "content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`)
			writeAnthropicEvent(w, "content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"first answer"}}`)
			writeAnthropicEvent(w, "message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`)
			writeAnthropicEvent(w, "message_stop", `{"type":"message_stop"}`)
		case 2:
			writeAnthropicText(w, "second answer")
		default:
			writeAnthropicText(w, validSummary("Compacted after replay."))
		}
	}))
	t.Cleanup(providerServer.Close)

	base := t.TempDir()
	home := filepath.Join(base, "home")
	configHome := filepath.Join(base, "config")
	workspaceRoot := filepath.Join(base, "workspace")
	for _, dir := range []string{home, configHome, workspaceRoot} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	writeTestFile(t, filepath.Join(configHome, "artemis.json"), `{"model":"p/claude-test"}`)
	writeTestFile(t, filepath.Join(workspaceRoot, "artemis.json"), fmt.Sprintf(`{
		"providers": {
			"p": {"protocol": "anthropic-messages", "baseURL": %q, "auth": {"type": "none"}}
		}
	}`, providerServer.URL))

	server, err := daemon.Start(ctx, daemon.Options{
		StateDir:   filepath.Join(base, "state"),
		Home:       home,
		ConfigHome: configHome,
		Logger:     quietLogger(),
	})
	if err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	t.Cleanup(func() { _ = server.Shutdown(context.Background()) })

	transport := clientkit.NewHandlerTransport(server.Handler())
	client, err := sdk.NewClient(sdk.Config{
		Transport: transport,
		Token:     sdk.StaticToken(server.LocalToken()),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() {
		_ = client.Close()
		_ = transport.Close()
	})

	workspace, err := client.CreateWorkspace(ctx, workspaceRoot)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	session, err := client.CreateSession(ctx, sdk.CreateSessionRequest{WorkspaceID: workspace.ID, Title: "Provider replay"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	firstPrompt := strings.Repeat("context ", 9000)
	for _, prompt := range []string{firstPrompt, "second"} {
		result, err := client.Run(ctx, session.ID, prompt, sdk.RunOptions{})
		if err != nil {
			t.Fatalf("Run(%s): %v", prompt, err)
		}
		if result.Outcome != sdk.RunSucceeded {
			t.Fatalf("Run(%s) = %+v, want success", prompt, result)
		}
	}
	if _, err := client.Compact(ctx, session.ID); err != nil {
		t.Fatalf("Compact: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(requests) < 3 {
		t.Fatalf("provider requests = %d, want two turns and a compaction", len(requests))
	}
	second := requests[1]
	if second["model"] != "claude-test" {
		t.Errorf("second request model = %v, want the provider-relative ID", second["model"])
	}
	assistant := findAssistantMessage(second)
	if assistant == nil {
		t.Fatalf("second request has no assistant message: %v", second["messages"])
	}
	thinking := findContentBlock(assistant, "thinking")
	if thinking == nil {
		t.Fatalf("second assistant content = %v, want a replayed thinking block", assistant["content"])
	}
	if thinking["signature"] != "sig-xyz" || thinking["thinking"] != "secret plan" {
		t.Errorf("thinking block = %v, want the durable signature and text", thinking)
	}
	if text := findContentBlock(assistant, "text"); text == nil || text["text"] != "first answer" {
		t.Errorf("assistant text = %v, want the first answer", assistant["content"])
	}
	if model := requests[2]["model"]; model != "claude-test" {
		t.Errorf("compaction request model = %v, want the configured model", model)
	}
}

func writeAnthropicText(w http.ResponseWriter, text string) {
	writeAnthropicEvent(w, "message_start", `{"type":"message_start","message":{"usage":{"input_tokens":1}}}`)
	writeAnthropicEvent(w, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
	encoded, _ := json.Marshal(map[string]any{
		"type": "content_block_delta", "index": 0,
		"delta": map[string]any{"type": "text_delta", "text": text},
	})
	writeAnthropicEvent(w, "content_block_delta", string(encoded))
	writeAnthropicEvent(w, "message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`)
	writeAnthropicEvent(w, "message_stop", `{"type":"message_stop"}`)
}

func writeAnthropicEvent(w http.ResponseWriter, event, data string) {
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
}

func findAssistantMessage(body map[string]any) map[string]any {
	messages, _ := body["messages"].([]any)
	for _, entry := range messages {
		message, _ := entry.(map[string]any)
		if message["role"] == "assistant" {
			return message
		}
	}
	return nil
}

func findContentBlock(message map[string]any, kind string) map[string]any {
	blocks, _ := message["content"].([]any)
	for _, entry := range blocks {
		block, _ := entry.(map[string]any)
		if block["type"] == kind {
			return block
		}
	}
	return nil
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
