package anthropicmessages_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ijkzen/artemis/internal/provider"
)

// Invariant: Anthropic tool definitions carry input_schema only, never
// OutputSchema on the wire.
func TestAnthropicDoesNotEmitOutputSchemaOnWire(t *testing.T) {
	t.Parallel()

	var captured map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	t.Cleanup(server.Close)

	adapter := newAdapter(t, server.URL)
	stream, err := adapter.Stream(context.Background(), provider.Request{
		Model: "claude-test",
		Tools: []provider.ToolDefinition{{
			Name: "calc", Description: "calculator",
			InputSchema:  json.RawMessage(`{"type":"object"}`),
			OutputSchema: json.RawMessage(`{"type":"object","properties":{"sum":{"type":"integer"}}}`),
		}},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	defer func() { _ = stream.Close() }()

	tools := captured["tools"].([]any)
	def := tools[0].(map[string]any)
	for _, key := range []string{"outputSchema", "output_schema"} {
		if _, ok := def[key]; ok {
			t.Errorf("tool definition carries %s: %v", key, def)
		}
	}
}
