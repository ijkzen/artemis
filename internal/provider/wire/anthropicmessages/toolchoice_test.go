package anthropicmessages_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/wire"
	"github.com/ijkzen/artemis/internal/provider/wire/anthropicmessages"
	"github.com/ijkzen/artemis/internal/secret"
)

// Invariant: ToolChoice "none" reaches the wire tool_choice field WITHOUT
// removing the tools array from the request body (maxSteps cache-prefix rule).
func TestRequestToolChoiceNoneKeepsToolsOnWire(t *testing.T) {
	t.Parallel()

	captured := make(chan map[string]any, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		captured <- body
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	defer srv.Close()

	adapter, err := anthropicmessages.New(anthropicmessages.Config{
		Wire: wire.Config{ProviderID: "p", BaseURL: srv.URL, Auth: secret.New("k")},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	stream, err := adapter.Stream(context.Background(), provider.Request{
		Model:    "m",
		Messages: []provider.Message{{Role: provider.RoleUser, Text: "hi"}},
		Tools: []provider.ToolDefinition{
			{Name: "read", Description: "read a file", InputSchema: json.RawMessage(`{"type":"object"}`)},
		},
		MaxOutputTokens: 64,
		Options:         provider.RequestOptions{ToolChoice: "none"},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	defer func() { _ = stream.Close() }()

	body := <-captured
	if tools, ok := body["tools"].([]any); !ok || len(tools) != 1 {
		t.Fatalf("tools missing from body despite ToolChoice=none: %v", body["tools"])
	}
	want := map[string]any{"type": "none"}
	if !reflect.DeepEqual(body["tool_choice"], want) {
		t.Errorf("tool_choice = %#v, want %#v", body["tool_choice"], want)
	}
}
