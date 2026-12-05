package anthropicmessages_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/wire"
	"github.com/ijkzen/artemis/internal/provider/wire/anthropicmessages"
	"github.com/ijkzen/artemis/internal/secret"
)

const anthropicCanary = "anthropic-canary-0123456789"

func newAdapter(t *testing.T, url string) *anthropicmessages.Adapter {
	t.Helper()
	adapter, err := anthropicmessages.New(anthropicmessages.Config{
		Wire: wire.Config{
			ProviderID: "anthropic",
			BaseURL:    url,
			Auth:       secret.New(anthropicCanary),
		},
	})
	if err != nil {
		t.Fatalf("anthropicmessages.New: %v", err)
	}
	return adapter
}

func TestAnthropicLowersTheRequestAndNormalizesTheStream(t *testing.T) {
	t.Parallel()

	var captured map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			t.Errorf("path = %q, want /v1/messages", r.URL.Path)
		}
		if got := r.Header.Get("X-Api-Key"); got != anthropicCanary {
			t.Errorf("x-api-key = %q", got)
		}
		if got := r.Header.Get("Anthropic-Version"); got != "2023-06-01" {
			t.Errorf("anthropic-version = %q", got)
		}
		decodeBody(t, r, &captured)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		write := func(event, data string) {
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
			if flusher != nil {
				flusher.Flush()
			}
		}
		write("message_start", `{"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":10,"cache_creation_input_tokens":2,"cache_read_input_tokens":3}}}`)
		write("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`)
		write("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"think"}}`)
		write("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-1"}}`)
		write("content_block_stop", `{"type":"content_block_stop","index":0}`)
		write("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`)
		write("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Hello"}}`)
		write("content_block_stop", `{"type":"content_block_stop","index":1}`)
		write("content_block_start", `{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_1","name":"read"}}`)
		write("content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"path\":"}}`)
		write("content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"\"a\"}"}}`)
		write("content_block_stop", `{"type":"content_block_stop","index":2}`)
		write("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":7,"cost":0.003}}`)
		write("message_stop", `{"type":"message_stop"}`)
	}))
	t.Cleanup(server.Close)

	adapter := newAdapter(t, server.URL+"/v1")
	stream, err := adapter.Stream(context.Background(), provider.Request{
		Model:           "claude-test",
		System:          "system prompt",
		MaxOutputTokens: 400,
		Messages: []provider.Message{
			{
				Role: provider.RoleUser, Text: "look",
				Parts: []provider.ContentPart{{Kind: provider.ContentImage, MIME: "image/png", Data: []byte{1, 2, 3}}},
			},
			{
				Role: provider.RoleAssistant, Text: "calling",
				ToolCalls: []provider.ToolCall{{ID: "toolu_1", Name: "read", Input: `{"path":"a"}`}},
			},
			{Role: provider.RoleTool, ToolCallID: "toolu_1", Text: "result"},
			{Role: provider.RoleTool, ToolCallID: "toolu_2", Text: "second"},
		},
		Tools: []provider.ToolDefinition{{Name: "read", Description: "Read a file", InputSchema: json.RawMessage(`{"type":"object"}`)}},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	events, err := collect(stream)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}

	if captured["model"] != "claude-test" || captured["stream"] != true {
		t.Errorf("request = %v", captured)
	}
	if got := int(captured["max_tokens"].(float64)); got != 400 {
		t.Errorf("max_tokens = %d, want 400", got)
	}
	system, _ := captured["system"].([]any)
	if len(system) != 1 {
		t.Fatalf("system = %v", captured["system"])
	}
	systemBlock, _ := system[0].(map[string]any)
	if systemBlock["type"] != "text" || systemBlock["text"] != "system prompt" {
		t.Errorf("system block = %v", systemBlock)
	}
	messages, _ := captured["messages"].([]any)
	if len(messages) != 3 {
		t.Fatalf("messages = %d, want user, assistant, merged tool results", len(messages))
	}
	user, _ := messages[0].(map[string]any)
	userContent, _ := user["content"].([]any)
	if len(userContent) != 2 {
		t.Errorf("user content = %v, want text + image", user["content"])
	}
	assistant, _ := messages[1].(map[string]any)
	assistantContent, _ := assistant["content"].([]any)
	if len(assistantContent) != 2 {
		t.Fatalf("assistant content = %v, want text + tool_use", assistant["content"])
	}
	textBlock, _ := assistantContent[0].(map[string]any)
	if textBlock["type"] != "text" || textBlock["text"] != "calling" {
		t.Errorf("assistant text = %v", textBlock)
	}
	toolUse, _ := assistantContent[1].(map[string]any)
	if toolUse["type"] != "tool_use" || toolUse["id"] != "toolu_1" || toolUse["name"] != "read" {
		t.Errorf("tool_use = %v", toolUse)
	}
	if input, _ := toolUse["input"].(map[string]any); input["path"] != "a" {
		t.Errorf("tool_use input = %v", toolUse["input"])
	}
	tools, _ := messages[2].(map[string]any)
	toolContent, _ := tools["content"].([]any)
	if len(toolContent) != 2 {
		t.Fatalf("tool results = %v, want two blocks", tools["content"])
	}
	first, _ := toolContent[0].(map[string]any)
	if first["type"] != "tool_result" || first["tool_use_id"] != "toolu_1" {
		t.Errorf("first tool result = %v", first)
	}
	definitions, _ := captured["tools"].([]any)
	definition, _ := definitions[0].(map[string]any)
	if definition["name"] != "read" || definition["description"] != "Read a file" {
		t.Errorf("tool definition = %v", definition)
	}

	if len(events) != 6 {
		t.Fatalf("events = %v, want reasoning, signature, text, calls, usage, finish", types(events))
	}
	if delta, ok := events[0].(*provider.ReasoningDelta); !ok || delta.Text != "think" {
		t.Errorf("event 0 = %#v", events[0])
	}
	signature, ok := events[1].(*provider.ReasoningDelta)
	if !ok || signature.Meta == nil || signature.Meta.Signature != "sig-1" {
		t.Errorf("event 1 = %#v, want the thinking signature", events[1])
	}
	if delta, ok := events[2].(*provider.TextDelta); !ok || delta.Text != "Hello" {
		t.Errorf("event 2 = %#v", events[2])
	}
	calls, ok := events[3].(*provider.ToolCalls)
	if !ok || len(calls.Calls) != 1 || calls.Calls[0].ID != "toolu_1" ||
		calls.Calls[0].Name != "read" || calls.Calls[0].Input != `{"path":"a"}` {
		t.Errorf("event 3 = %#v", events[3])
	}
	usage, ok := events[4].(*provider.Usage)
	if !ok || usage.InputTokens != 15 || usage.OutputTokens != 7 ||
		usage.CacheReadTokens != 3 || usage.CacheWriteTokens != 2 ||
		usage.TotalTokens != 22 || usage.NonCachedInputTokens != 10 {
		t.Errorf("usage = %#v", events[4])
	}
	if usage.CostUSD == nil || *usage.CostUSD != 0.003 {
		t.Errorf("cost = %v, want 0.003", usage.CostUSD)
	}
	if finish, ok := events[5].(*provider.Finish); !ok || finish.Reason != "tool_calls" {
		t.Errorf("event 5 = %#v", events[5])
	}
}

func TestAnthropicReplaysThinkingOnlyForTheSameProviderAndModel(t *testing.T) {
	t.Parallel()

	captured := make(chan map[string]any, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		decodeBody(t, r, &body)
		captured <- body
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	t.Cleanup(server.Close)

	reasoning := []provider.ReasoningPart{
		{
			Text: "private",
			Meta: &provider.ProviderMeta{
				ProviderID: "anthropic", ModelID: "claude-test", Protocol: provider.ProtocolAnthropicMessages,
				Signature: "sig",
			},
		},
		{
			Meta: &provider.ProviderMeta{
				ProviderID: "anthropic", ModelID: "claude-test", Protocol: provider.ProtocolAnthropicMessages,
				RedactedData: "redacted",
			},
		},
		{
			Text: "no signature",
			Meta: &provider.ProviderMeta{ProviderID: "anthropic", ModelID: "claude-test"},
		},
	}
	adapter := newAdapter(t, server.URL)
	for _, model := range []string{"claude-test", "switched"} {
		stream, err := adapter.Stream(context.Background(), provider.Request{
			Model:    model,
			Messages: []provider.Message{{Role: provider.RoleAssistant, Text: "answer", Reasoning: reasoning}},
		})
		if err != nil {
			t.Fatalf("Stream(%s): %v", model, err)
		}
		if _, err := collect(stream); err != nil {
			t.Fatalf("collect(%s): %v", model, err)
		}
	}
	matching := <-captured
	other := <-captured
	blocks := assistantBlocks(matching)
	if len(blocks) != 3 {
		t.Fatalf("matching blocks = %v, want thinking, redacted_thinking, text", blocks)
	}
	if blocks[0]["type"] != "thinking" || blocks[0]["signature"] != "sig" || blocks[0]["thinking"] != "private" {
		t.Errorf("thinking block = %v", blocks[0])
	}
	if blocks[1]["type"] != "redacted_thinking" || blocks[1]["data"] != "redacted" {
		t.Errorf("redacted block = %v", blocks[1])
	}
	if blocks[2]["type"] != "text" || blocks[2]["text"] != "answer" {
		t.Errorf("text block = %v", blocks[2])
	}
	if got := assistantBlocks(other); len(got) != 1 || got[0]["type"] != "text" {
		t.Errorf("switched-model blocks = %v, want only the text", got)
	}
}

func TestAnthropicMapsHTTPAndStreamFailures(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		status    int
		body      string
		code      string
		retryable bool
	}{
		{"overloaded http", http.StatusServiceUnavailable, `{"type":"error","error":{"type":"overloaded_error","message":"try later"}}`, provider.CodeServerError, true},
		{"auth", http.StatusUnauthorized, `{"type":"error","error":{"type":"authentication_error","message":"bad key ` + anthropicCanary + `"}}`, provider.CodeAuth, false},
		{"invalid", http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"bad"}}`, provider.CodeInvalidRequest, false},
		{"overloaded sse", http.StatusOK, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"try later\"}}\n\n", provider.CodeServerError, true},
		{"rate sse", http.StatusOK, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"message\":\"slow\"}}\n\n", provider.CodeRateLimited, true},
	}
	for _, tc := range cases {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if tc.status == http.StatusOK {
				w.Header().Set("Content-Type", "text/event-stream")
			} else {
				if tc.status == http.StatusServiceUnavailable {
					w.Header().Set("Retry-After", "3")
				}
				w.WriteHeader(tc.status)
			}
			_, _ = fmt.Fprint(w, tc.body)
		}))
		adapter := newAdapter(t, server.URL)
		stream, err := adapter.Stream(context.Background(), provider.Request{Model: "claude-test"})
		if err == nil {
			_, err = stream.Next(context.Background())
		}
		server.Close()
		var providerErr *provider.Error
		if !errors.As(err, &providerErr) {
			t.Fatalf("%s: error = %T %v", tc.name, err, err)
		}
		if providerErr.Code != tc.code || providerErr.Retryable != tc.retryable {
			t.Errorf("%s: error = %+v, want %s retryable %v", tc.name, providerErr, tc.code, tc.retryable)
		}
		if tc.name == "overloaded http" && providerErr.RetryAfter.Seconds() != 3 {
			t.Errorf("overloaded http retry after = %v, want 3s", providerErr.RetryAfter)
		}
		if strings.Contains(providerErr.Message, anthropicCanary) {
			t.Errorf("%s: message leaks the credential", tc.name)
		}
	}
}

func TestAnthropicSynthesizesANonStreamingResponse(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"thinking","thinking":"why","signature":"sig"},{"type":"text","text":"plain"},{"type":"tool_use","id":"toolu_1","name":"read","input":{"path":"a"}}],"stop_reason":"tool_use","usage":{"input_tokens":3,"output_tokens":2}}`)
	}))
	t.Cleanup(server.Close)

	adapter := newAdapter(t, server.URL)
	stream, err := adapter.Stream(context.Background(), provider.Request{Model: "claude-test"})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	events, err := collect(stream)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if len(events) != 5 {
		t.Fatalf("events = %v, want reasoning, text, calls, usage, finish", types(events))
	}
	reasoning, ok := events[0].(*provider.ReasoningDelta)
	if !ok || reasoning.Text != "why" || reasoning.Meta == nil || reasoning.Meta.Signature != "sig" {
		t.Errorf("reasoning = %#v", events[0])
	}
	if delta, ok := events[1].(*provider.TextDelta); !ok || delta.Text != "plain" {
		t.Errorf("text = %#v", events[1])
	}
	if calls, ok := events[2].(*provider.ToolCalls); !ok || calls.Calls[0].ID != "toolu_1" || calls.Calls[0].Input != `{"path":"a"}` {
		t.Errorf("calls = %#v", events[2])
	}
}

func TestAnthropicTruncatedStreamIsIncomplete(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"partial\"}}\n\n")
	}))
	t.Cleanup(server.Close)

	adapter := newAdapter(t, server.URL)
	stream, err := adapter.Stream(context.Background(), provider.Request{Model: "claude-test"})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	defer func() { _ = stream.Close() }()
	if _, err := stream.Next(context.Background()); err != nil {
		t.Fatalf("first Next: %v", err)
	}
	_, err = stream.Next(context.Background())
	var providerErr *provider.Error
	if !errors.As(err, &providerErr) || providerErr.Code != provider.CodeIncompleteStream || !providerErr.Retryable {
		t.Fatalf("end error = %#v, want a retryable incomplete_stream", err)
	}
}

func collect(stream provider.Stream) ([]provider.Event, error) {
	var events []provider.Event
	for {
		event, err := stream.Next(context.Background())
		if errors.Is(err, io.EOF) {
			return events, nil
		}
		if err != nil {
			return events, err
		}
		events = append(events, event)
	}
}

func types(events []provider.Event) []string {
	out := make([]string, len(events))
	for i, event := range events {
		out[i] = fmt.Sprintf("%T", event)
	}
	return out
}

func decodeBody(t *testing.T, r *http.Request, target any) {
	t.Helper()
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		t.Errorf("read body: %v", err)
		return
	}
	if err := json.Unmarshal(raw, target); err != nil {
		t.Errorf("decode body %s: %v", raw, err)
	}
}

func assistantBlocks(body map[string]any) []map[string]any {
	messages, _ := body["messages"].([]any)
	for _, entry := range messages {
		message, _ := entry.(map[string]any)
		if message["role"] != "assistant" {
			continue
		}
		content, _ := message["content"].([]any)
		out := make([]map[string]any, 0, len(content))
		for _, block := range content {
			if object, ok := block.(map[string]any); ok {
				out = append(out, object)
			}
		}
		return out
	}
	return nil
}

// TestAnthropicLowersVariantThinkingAndEffort proves a variant's thinking and
// effort settings become the Messages request shape, and temperature is left
// off while thinking is enabled.
func TestAnthropicLowersVariantThinkingAndEffort(t *testing.T) {
	t.Parallel()

	var captured map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		decodeBody(t, r, &captured)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"usage\":{\"input_tokens\":1}}}\n\n")
		_, _ = fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer server.Close()

	adapter := newAdapter(t, server.URL+"/v1")
	temperature := 0.2
	stream, err := adapter.Stream(context.Background(), provider.Request{
		Model:           "claude-test",
		MaxOutputTokens: 4_096,
		Options: provider.RequestOptions{
			ThinkingBudgetTokens: 2_048,
			ReasoningEffort:      "high",
			Temperature:          &temperature,
		},
		Messages: []provider.Message{{Role: provider.RoleUser, Text: "hi"}},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	for {
		if _, err := stream.Next(context.Background()); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("Next: %v", err)
		}
	}
	thinking, ok := captured["thinking"].(map[string]any)
	if !ok || thinking["type"] != "enabled" || thinking["budget_tokens"] != float64(2_048) {
		t.Errorf("thinking = %v, want enabled with the variant budget", captured["thinking"])
	}
	output, ok := captured["output_config"].(map[string]any)
	if !ok || output["effort"] != "high" {
		t.Errorf("output_config = %v, want the effort", captured["output_config"])
	}
	if _, ok := captured["temperature"]; ok {
		t.Errorf("temperature = %v, want it omitted with thinking", captured["temperature"])
	}
}
