package openaichat_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ijkzen/artemis/internal/provider"
)

// Invariant: providers whose tool protocol has no outputSchema field never
// receive one disguised on the wire; OutputSchema is an internal contract.
func TestChatDoesNotEmitOutputSchemaOnWire(t *testing.T) {
	t.Parallel()

	var captured map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		decodeJSONBody(t, r, &captured)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)

	adapter := newAdapter(t, server.URL, nil)
	stream, err := adapter.Stream(context.Background(), provider.Request{
		Model: "gpt-test",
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
	fn := tools[0].(map[string]any)["function"].(map[string]any)
	if _, ok := fn["output_schema"]; ok {
		t.Errorf("function carries output_schema: %v", fn)
	}
	if _, ok := fn["outputSchema"]; ok {
		t.Errorf("function carries outputSchema: %v", fn)
	}
	props, _ := fn["parameters"].(map[string]any)["properties"].(map[string]any)
	if _, ok := props["sum"]; ok {
		t.Errorf("output schema leaked into parameters: %v", fn["parameters"])
	}
}
