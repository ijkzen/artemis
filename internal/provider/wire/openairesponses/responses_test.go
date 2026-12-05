package openairesponses_test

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
	"github.com/ijkzen/artemis/internal/provider/wire/openairesponses"
	"github.com/ijkzen/artemis/internal/secret"
)

const responsesCanary = "responses-canary-0123456789"

func newAdapter(t *testing.T, url string) *openairesponses.Adapter {
	t.Helper()
	adapter, err := openairesponses.New(openairesponses.Config{
		Wire: wire.Config{
			ProviderID: "openai",
			BaseURL:    url,
			Auth:       secret.New(responsesCanary),
		},
	})
	if err != nil {
		t.Fatalf("openairesponses.New: %v", err)
	}
	return adapter
}

func TestResponsesLowersTheRequestAndNormalizesTheStream(t *testing.T) {
	t.Parallel()

	var captured map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			t.Errorf("path = %q, want /v1/responses", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+responsesCanary {
			t.Errorf("authorization = %q", got)
		}
		decodeBody(t, r, &captured)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		write := func(event string) {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
			if flusher != nil {
				flusher.Flush()
			}
		}
		write(`{"type":"response.output_text.delta","delta":"Hel"}`)
		write(`{"type":"response.output_text.delta","delta":"lo"}`)
		write(`{"type":"response.reasoning_summary_text.delta","delta":"think"}`)
		write(`{"type":"response.function_call_arguments.delta","item_id":"fc_1","delta":"{\"pa"}`)
		write(`{"type":"response.function_call_arguments.delta","item_id":"fc_1","delta":"th\":\"a\"}"}`)
		write(`{"type":"response.output_item.done","item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read","arguments":"{\"path\":\"a\"}"}}`)
		write(`{"type":"response.output_item.done","item":{"type":"reasoning","id":"rs_1","encrypted_content":"enc-payload","summary":[{"type":"summary_text","text":"think"}]}}`)
		write(`{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"reasoning","id":"rs_1","encrypted_content":"enc-payload","summary":[{"type":"summary_text","text":"think"}]},{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read","arguments":"{\"path\":\"a\"}"}],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15,"input_tokens_details":{"cached_tokens":2},"output_tokens_details":{"reasoning_tokens":3},"cost":0.002}}}`)
	}))
	t.Cleanup(server.Close)

	adapter := newAdapter(t, server.URL+"/v1")
	stream, err := adapter.Stream(context.Background(), provider.Request{
		Model:           "gpt-test",
		System:          "system prompt",
		MaxOutputTokens: 300,
		Messages: []provider.Message{
			{
				Role: provider.RoleUser, Text: "look",
				Parts: []provider.ContentPart{{Kind: provider.ContentImage, MIME: "image/png", Data: []byte{1, 2, 3}}},
			},
			{
				Role: provider.RoleAssistant, Text: "calling",
				ToolCalls: []provider.ToolCall{{ID: "call_1", Name: "read", Input: `{"path":"a"}`}},
			},
			{Role: provider.RoleTool, ToolCallID: "call_1", Text: "result"},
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

	if captured["model"] != "gpt-test" || captured["instructions"] != "system prompt" ||
		captured["stream"] != true || captured["store"] != false {
		t.Errorf("request = %v", captured)
	}
	if got := int(captured["max_output_tokens"].(float64)); got != 300 {
		t.Errorf("max_output_tokens = %d, want 300", got)
	}
	include, _ := captured["include"].([]any)
	if len(include) != 1 || include[0] != "reasoning.encrypted_content" {
		t.Errorf("include = %v", captured["include"])
	}
	input, _ := captured["input"].([]any)
	if len(input) != 4 {
		t.Fatalf("input = %d, want user, assistant message, function call, function output", len(input))
	}
	user, _ := input[0].(map[string]any)
	if user["role"] != "user" {
		t.Errorf("user item = %v", user)
	}
	userParts, _ := user["content"].([]any)
	if len(userParts) != 2 {
		t.Errorf("user content = %v, want text + image", user["content"])
	}
	assistant, _ := input[1].(map[string]any)
	if assistant["role"] != "assistant" {
		t.Errorf("assistant item = %v", assistant)
	}
	assistantParts, _ := assistant["content"].([]any)
	if part, _ := assistantParts[0].(map[string]any); part["type"] != "output_text" || part["text"] != "calling" {
		t.Errorf("assistant content = %v", assistant["content"])
	}
	call, _ := input[2].(map[string]any)
	if call["type"] != "function_call" || call["call_id"] != "call_1" || call["name"] != "read" {
		t.Errorf("function call item = %v", call)
	}
	output, _ := input[3].(map[string]any)
	if output["type"] != "function_call_output" || output["call_id"] != "call_1" || output["output"] != "result" {
		t.Errorf("function output item = %v", output)
	}
	tools, _ := captured["tools"].([]any)
	toolDef, _ := tools[0].(map[string]any)
	if toolDef["type"] != "function" || toolDef["name"] != "read" {
		t.Errorf("tool = %v", toolDef)
	}

	if len(events) != 7 {
		t.Fatalf("events = %v, want text x2, reasoning, reasoning meta, tool calls, usage, finish", types(events))
	}
	if delta, ok := events[0].(*provider.TextDelta); !ok || delta.Text != "Hel" {
		t.Errorf("event 0 = %#v", events[0])
	}
	if delta, ok := events[2].(*provider.ReasoningDelta); !ok || delta.Text != "think" || delta.Meta != nil {
		t.Errorf("event 2 = %#v, want streamed reasoning text", events[2])
	}
	meta, ok := events[3].(*provider.ReasoningDelta)
	if !ok || meta.Meta == nil || meta.Meta.EncryptedContent != "enc-payload" || meta.Meta.ItemID != "rs_1" {
		t.Errorf("event 3 = %#v, want the encrypted reasoning metadata", events[3])
	}
	calls, ok := events[4].(*provider.ToolCalls)
	if !ok || len(calls.Calls) != 1 || calls.Calls[0].ID != "call_1" || calls.Calls[0].Input != `{"path":"a"}` {
		t.Errorf("event 4 = %#v, want the tool call", events[4])
	}
	if calls.Calls[0].Meta == nil || calls.Calls[0].Meta.ItemID != "fc_1" {
		t.Errorf("tool meta = %+v, want the item ID", calls.Calls[0].Meta)
	}
	usage, ok := events[5].(*provider.Usage)
	if !ok || usage.InputTokens != 10 || usage.OutputTokens != 5 || usage.ReasoningTokens != 3 ||
		usage.CacheReadTokens != 2 || usage.TotalTokens != 15 || usage.NonCachedInputTokens != 8 {
		t.Errorf("usage = %#v", events[5])
	}
	if usage.CostUSD == nil || *usage.CostUSD != 0.002 {
		t.Errorf("cost = %v", usage.CostUSD)
	}
	if finish, ok := events[6].(*provider.Finish); !ok || finish.Reason != "tool_calls" {
		t.Errorf("finish = %#v", events[6])
	}
}

func TestResponsesReplaysEncryptedReasoningOnlyForTheSameProviderAndModel(t *testing.T) {
	t.Parallel()

	captured := make(chan map[string]any, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		decodeBody(t, r, &body)
		captured <- body
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[]}}\n\n")
	}))
	t.Cleanup(server.Close)

	reasoning := []provider.ReasoningPart{{
		Text: "summary",
		Meta: &provider.ProviderMeta{
			ProviderID: "openai", ModelID: "gpt-test", Protocol: provider.ProtocolOpenAIResponses,
			ItemID: "rs_1", EncryptedContent: "enc",
		},
	}}
	adapter := newAdapter(t, server.URL)
	for _, model := range []string{"gpt-test", "switched"} {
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
	if got := reasoningItem(matching); got == nil {
		t.Fatal("matching reasoning was not replayed")
	} else if got["id"] != "rs_1" || got["encrypted_content"] != "enc" {
		t.Errorf("replayed reasoning = %v", got)
	}
	if got := reasoningItem(other); got != nil {
		t.Errorf("switched-model reasoning = %v, want omitted", got)
	}
}

func TestResponsesMapsStreamFailures(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		status    int
		body      string
		code      string
		retryable bool
	}{
		{"http rate limit", http.StatusTooManyRequests, `{"error":{"message":"slow","type":"rate_limit_error"}}`, provider.CodeRateLimited, true},
		{"http auth", http.StatusUnauthorized, `{"error":{"message":"bad key ` + responsesCanary + `"}}`, provider.CodeAuth, false},
		{"sse failed", http.StatusOK, "data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"server_error\",\"message\":\"boom\"}}}\n\n", provider.CodeServerError, true},
		{"sse context", http.StatusOK, "data: {\"type\":\"error\",\"code\":\"context_length_exceeded\",\"message\":\"too many tokens\"}\n\n", provider.CodeContextOverflow, false},
	}
	for _, tc := range cases {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if tc.status == http.StatusOK {
				w.Header().Set("Content-Type", "text/event-stream")
			} else {
				w.WriteHeader(tc.status)
			}
			_, _ = fmt.Fprint(w, tc.body)
		}))
		adapter := newAdapter(t, server.URL)
		_, err := adapter.Stream(context.Background(), provider.Request{Model: "gpt-test"})
		if err == nil {
			stream, streamErr := adapter.Stream(context.Background(), provider.Request{Model: "gpt-test"})
			if streamErr != nil {
				server.Close()
				t.Fatalf("%s: second Stream: %v", tc.name, streamErr)
			}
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
		if strings.Contains(providerErr.Message, responsesCanary) {
			t.Errorf("%s: message leaks the credential", tc.name)
		}
	}
}

func TestResponsesIncompleteMapsToLength(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.incomplete\",\"response\":{\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"max_output_tokens\"},\"output\":[]}}\n\n")
	}))
	t.Cleanup(server.Close)

	adapter := newAdapter(t, server.URL)
	stream, err := adapter.Stream(context.Background(), provider.Request{Model: "gpt-test"})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	event, err := stream.Next(context.Background())
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	if finish, ok := event.(*provider.Finish); !ok || finish.Reason != "length" {
		t.Errorf("event = %#v, want finish length", event)
	}
}

func TestResponsesSynthesizesANonStreamingResponse(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id":"resp_1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"plain"}]},{"type":"reasoning","id":"rs_1","encrypted_content":"enc","summary":[{"type":"summary_text","text":"why"}]},{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read","arguments":"{}"}],"usage":{"input_tokens":3,"output_tokens":2}}`)
	}))
	t.Cleanup(server.Close)

	adapter := newAdapter(t, server.URL)
	stream, err := adapter.Stream(context.Background(), provider.Request{Model: "gpt-test"})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	events, err := collect(stream)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if len(events) < 5 {
		t.Fatalf("events = %v, want text, reasoning, tool call, usage, finish", types(events))
	}
	if delta, ok := events[0].(*provider.TextDelta); !ok || delta.Text != "plain" {
		t.Errorf("text = %#v", events[0])
	}
	if delta, ok := events[1].(*provider.ReasoningDelta); !ok || delta.Text != "why" || delta.Meta == nil || delta.Meta.EncryptedContent != "enc" {
		t.Errorf("reasoning = %#v", events[1])
	}
	if calls, ok := events[2].(*provider.ToolCalls); !ok || calls.Calls[0].ID != "call_1" {
		t.Errorf("calls = %#v", events[2])
	}
}

func TestResponsesTruncatedStreamIsIncomplete(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n")
	}))
	t.Cleanup(server.Close)

	adapter := newAdapter(t, server.URL)
	stream, err := adapter.Stream(context.Background(), provider.Request{Model: "gpt-test"})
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

func reasoningItem(body map[string]any) map[string]any {
	input, _ := body["input"].([]any)
	for _, entry := range input {
		item, _ := entry.(map[string]any)
		if item["type"] == "reasoning" {
			return item
		}
	}
	return nil
}

// TestResponsesLowersVariantReasoningAndSampling proves the variant overlay
// reaches the Responses request body.
func TestResponsesLowersVariantReasoningAndSampling(t *testing.T) {
	t.Parallel()

	var captured map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		decodeBody(t, r, &captured)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"output\":[]}}\n\n")
	}))
	defer server.Close()

	adapter := newAdapter(t, server.URL+"/v1")
	temperature, topP := 0.5, 0.8
	stream, err := adapter.Stream(context.Background(), provider.Request{
		Model:           "gpt-test",
		MaxOutputTokens: 1_000,
		Options: provider.RequestOptions{
			ReasoningEffort: "xhigh",
			Temperature:     &temperature,
			TopP:            &topP,
			Headers:         map[string]string{"X-Variant": "fast"},
			Body:            map[string]any{"service_tier": "priority"},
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
	reasoning, ok := captured["reasoning"].(map[string]any)
	if !ok || reasoning["effort"] != "xhigh" || reasoning["summary"] != "auto" {
		t.Errorf("reasoning = %v, want the variant effort", captured["reasoning"])
	}
	if captured["temperature"] != 0.5 || captured["top_p"] != 0.8 {
		t.Errorf("sampling = %v/%v", captured["temperature"], captured["top_p"])
	}
	if captured["service_tier"] != "priority" {
		t.Errorf("body overlay = %v", captured["service_tier"])
	}
}
