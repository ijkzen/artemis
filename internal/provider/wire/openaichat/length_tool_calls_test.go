package openaichat_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ijkzen/artemis/internal/provider"
)

// Invariant: on finish_reason="length", half-truncated tool call JSON is never
// emitted to the runtime as an executable ToolCalls payload (it could be cut
// mid-string or into a misleading prefix); length is surfaced as Finish so the
// agent loop can continue cleanly. Complete-JSON sibling calls are still emitted.
func TestChatLengthTruncationDropsInvalidToolJSON(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		write := func(data string) {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
		}
		// Two parallel tool calls: index 0 complete JSON, index 1 truncated mid-string.
		write(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"ok_call","type":"function","function":{"name":"read","arguments":"{\"path\":\"a.txt\"}"}}]}}]}`)
		write(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m1","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"bad_call","type":"function","function":{"name":"write","arguments":"{\"path\":\"b.txt\",\"content\":\"half"}}]}}]}`)
		write(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m1","choices":[{"index":0,"delta":{},"finish_reason":"length"}]}`)
		write(`[DONE]`)
	}))
	defer server.Close()

	adapter := newAdapter(t, server.URL+"/v1", nil)
	stream, err := adapter.Stream(context.Background(), provider.Request{Model: "m1", Messages: []provider.Message{{Role: provider.RoleUser, Text: "go"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Close() }()

	sawFinishLength := false
	var emittedToolCalls []provider.ToolCall
	for {
		ev, err := stream.Next(context.Background())
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("stream.Next: %v", err)
		}
		switch typed := ev.(type) {
		case *provider.ToolCalls:
			emittedToolCalls = append(emittedToolCalls, typed.Calls...)
		case *provider.Finish:
			if typed.Reason == "length" {
				sawFinishLength = true
			}
		}
	}

	if !sawFinishLength {
		t.Fatalf("Finish{length} not emitted")
	}
	for _, tc := range emittedToolCalls {
		if tc.ID == "bad_call" {
			t.Errorf("truncated invalid-JSON tool call %q was emitted to runtime: input=%q", tc.ID, tc.Input)
		}
	}
	if len(emittedToolCalls) != 1 || emittedToolCalls[0].ID != "ok_call" {
		t.Errorf("emitted tool calls = %+v, want only complete ok_call", emittedToolCalls)
	}
}
