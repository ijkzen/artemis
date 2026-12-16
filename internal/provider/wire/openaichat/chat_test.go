package openaichat_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/wire"
	"github.com/ijkzen/artemis/internal/provider/wire/openaichat"
	"github.com/ijkzen/artemis/internal/secret"
)

const authCanary = "chat-auth-canary-0123456789"

func newAdapter(t *testing.T, url string, tweak func(*openaichat.Config)) *openaichat.Adapter {
	t.Helper()
	cfg := openaichat.Config{
		Wire: wire.Config{
			ProviderID: "openai",
			BaseURL:    url,
			Auth:       secret.New(authCanary),
			Headers:    map[string]string{"X-Team": "platform"},
			Body:       map[string]any{"metadata": map[string]any{"app": "artemis"}},
		},
		ReasoningField: "reasoning_content",
	}
	if tweak != nil {
		tweak(&cfg)
	}
	adapter, err := openaichat.New(cfg)
	if err != nil {
		t.Fatalf("openaichat.New: %v", err)
	}
	return adapter
}

func TestChatLowersTheRequestAndNormalizesTheStream(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var captured map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %q, want /v1/chat/completions", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+authCanary {
			t.Errorf("authorization = %q, want the bearer credential", got)
		}
		if got := r.Header.Get("X-Team"); got != "platform" {
			t.Errorf("X-Team = %q, want platform", got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("content type = %q", got)
		}
		decodeJSONBody(t, r, &captured)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		write := func(data string) {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
			if flusher != nil {
				flusher.Flush()
			}
		}
		write(`{"choices":[{"delta":{"reasoning_content":"think "}}]}`)
		write(`{"choices":[{"delta":{"content":"Hel"}}]}`)
		write(`{"choices":[{"delta":{"content":"lo"}}]}`)
		write(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"read","arguments":"{\"pa"}}]}}]}`)
		write(`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"th\":\"a\"}"}}]}}]}`)
		write(`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		write(`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"prompt_tokens_details":{"cached_tokens":2,"cache_write_tokens":1},"completion_tokens_details":{"reasoning_tokens":3},"cost":0.0012}}`)
		write(`[DONE]`)
	}))
	t.Cleanup(server.Close)

	adapter := newAdapter(t, server.URL+"/v1", nil)
	stream, err := adapter.Stream(context.Background(), provider.Request{
		Model:           "gpt-test",
		System:          "system prompt",
		MaxOutputTokens: 256,
		Messages: []provider.Message{
			{
				Role: provider.RoleUser,
				Text: "look",
				Parts: []provider.ContentPart{{
					Kind: provider.ContentImage, Filename: "shot.png",
					MIME: "image/png", Data: []byte{1, 2, 3},
				}},
			},
			{
				Role: provider.RoleAssistant, Text: "calling",
				ToolCalls: []provider.ToolCall{{ID: "call_1", Name: "read", Input: `{"path":"a"}`}},
			},
			{Role: provider.RoleTool, ToolCallID: "call_1", Text: "result"},
		},
		Tools: []provider.ToolDefinition{
			{Name: "read", Description: "Read a file", InputSchema: json.RawMessage(`{"type":"object"}`)},
		},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	events, err := collect(stream)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}

	mu.Lock()
	body := captured
	mu.Unlock()
	if body == nil {
		t.Fatal("the provider received no request")
	}
	if body["model"] != "gpt-test" || body["stream"] != true {
		t.Errorf("request = %v, want model and stream", body)
	}
	if got := int(body["max_tokens"].(float64)); got != 256 {
		t.Errorf("max_tokens = %d, want 256", got)
	}
	metadata, _ := body["metadata"].(map[string]any)
	if metadata["app"] != "artemis" {
		t.Errorf("body overlay = %v, want the metadata app", body["metadata"])
	}
	messages, _ := body["messages"].([]any)
	if len(messages) != 4 {
		t.Fatalf("messages = %d, want system + user + assistant + tool", len(messages))
	}
	system, _ := messages[0].(map[string]any)
	if system["role"] != "system" || system["content"] != "system prompt" {
		t.Errorf("system message = %v", system)
	}
	user, _ := messages[1].(map[string]any)
	parts, _ := user["content"].([]any)
	if len(parts) != 2 {
		t.Fatalf("user parts = %v, want text and image", user["content"])
	}
	textPart, _ := parts[0].(map[string]any)
	if textPart["type"] != "text" || textPart["text"] != "look" {
		t.Errorf("text part = %v", textPart)
	}
	imagePart, _ := parts[1].(map[string]any)
	if imagePart["type"] != "image_url" {
		t.Errorf("image part = %v", imagePart)
	}
	assistant, _ := messages[2].(map[string]any)
	if assistant["content"] != "calling" {
		t.Errorf("assistant content = %v", assistant["content"])
	}
	calls, _ := assistant["tool_calls"].([]any)
	if len(calls) != 1 {
		t.Fatalf("tool_calls = %v", assistant["tool_calls"])
	}
	tool, _ := messages[3].(map[string]any)
	if tool["role"] != "tool" || tool["tool_call_id"] != "call_1" || tool["content"] != "result" {
		t.Errorf("tool message = %v", tool)
	}
	tools, _ := body["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools = %v", body["tools"])
	}
	toolDef, _ := tools[0].(map[string]any)
	fn, _ := toolDef["function"].(map[string]any)
	if toolDef["type"] != "function" || fn["name"] != "read" || fn["description"] != "Read a file" {
		t.Errorf("tool definition = %v", toolDef)
	}
	streamOptions, _ := body["stream_options"].(map[string]any)
	if streamOptions["include_usage"] != true {
		t.Errorf("stream_options = %v, want include_usage", body["stream_options"])
	}

	if len(events) != 6 {
		t.Fatalf("events = %d (%v), want 6", len(events), eventTypes(events))
	}
	if delta, ok := events[0].(*provider.ReasoningDelta); !ok || delta.Text != "think " {
		t.Errorf("event 0 = %#v, want the reasoning delta", events[0])
	} else if delta.Meta == nil || delta.Meta.ProviderID != "openai" || delta.Meta.ModelID != "gpt-test" {
		t.Errorf("reasoning meta = %+v, want the producing provider and model", delta.Meta)
	}
	if delta, ok := events[1].(*provider.TextDelta); !ok || delta.Text != "Hel" {
		t.Errorf("event 1 = %#v", events[1])
	}
	if delta, ok := events[2].(*provider.TextDelta); !ok || delta.Text != "lo" {
		t.Errorf("event 2 = %#v", events[2])
	}
	callsEvent, ok := events[3].(*provider.ToolCalls)
	if !ok || len(callsEvent.Calls) != 1 || callsEvent.Calls[0].ID != "call_1" ||
		callsEvent.Calls[0].Name != "read" || callsEvent.Calls[0].Input != `{"path":"a"}` {
		t.Errorf("event 3 = %#v, want the completed tool call", events[3])
	}
	usage, ok := events[4].(*provider.Usage)
	if !ok {
		t.Fatalf("event 4 = %#v, want usage", events[4])
	}
	if usage.InputTokens != 10 || usage.OutputTokens != 5 || usage.ReasoningTokens != 3 ||
		usage.CacheReadTokens != 2 || usage.CacheWriteTokens != 1 ||
		usage.TotalTokens != 15 || usage.NonCachedInputTokens != 7 {
		t.Errorf("usage = %+v", usage)
	}
	if usage.CostUSD == nil || *usage.CostUSD != 0.0012 {
		t.Errorf("cost = %v, want 0.0012", usage.CostUSD)
	}
	finish, ok := events[5].(*provider.Finish)
	if !ok || finish.Reason != "tool_calls" {
		t.Errorf("event 5 = %#v, want finish tool_calls", events[5])
	}
}

// Chat tool messages carry text only: an image returned by a tool must still
// reach the model, so it moves into a user message that follows the whole
// tool batch, and the tool message keeps its text without a placeholder.
func TestChatHoistsToolImagesIntoAFollowingUserMessage(t *testing.T) {
	t.Parallel()

	var captured map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		decodeJSONBody(t, r, &captured)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)

	adapter := newAdapter(t, server.URL, nil)
	stream, err := adapter.Stream(context.Background(), provider.Request{
		Model: "gpt-test",
		Messages: []provider.Message{
			{Role: provider.RoleUser, Text: "what is in these files?"},
			{
				Role: provider.RoleAssistant,
				ToolCalls: []provider.ToolCall{
					{ID: "call_1", Name: "read", Input: `{"path":"icon.png"}`},
					{ID: "call_2", Name: "read", Input: `{"path":"doc.pdf"}`},
				},
			},
			{
				Role:       provider.RoleTool,
				ToolCallID: "call_1",
				Text:       "Image read successfully: icon.png",
				Parts: []provider.ContentPart{{
					Kind: provider.ContentImage, Filename: "icon.png",
					MIME: "image/png", Data: []byte{1, 2, 3},
				}},
			},
			{
				Role:       provider.RoleTool,
				ToolCallID: "call_2",
				Text:       "PDF read successfully: doc.pdf",
				Parts: []provider.ContentPart{{
					Kind: provider.ContentPDF, Filename: "doc.pdf",
					MIME: "application/pdf", Data: []byte{4, 5},
				}},
			},
			{Role: provider.RoleAssistant, Text: "done"},
		},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if _, err := collect(stream); err != nil {
		t.Fatalf("collect: %v", err)
	}

	messages, _ := captured["messages"].([]any)
	if len(messages) != 6 {
		t.Fatalf("messages = %d (%v), want user + assistant + 2 tool + user images + assistant",
			len(messages), messages)
	}
	firstTool, _ := messages[2].(map[string]any)
	if firstTool["role"] != "tool" || firstTool["tool_call_id"] != "call_1" ||
		firstTool["content"] != "Image read successfully: icon.png" {
		t.Errorf("first tool message = %v, want its text and no placeholder", firstTool)
	}
	secondTool, _ := messages[3].(map[string]any)
	if secondTool["role"] != "tool" || secondTool["tool_call_id"] != "call_2" ||
		!strings.Contains(secondTool["content"].(string), "PDF read successfully: doc.pdf") ||
		!strings.Contains(secondTool["content"].(string), "content not available") {
		t.Errorf("second tool message = %v, want its text and the PDF placeholder", secondTool)
	}
	imageMessage, _ := messages[4].(map[string]any)
	if imageMessage["role"] != "user" {
		t.Fatalf("image carrier = %v, want a user message", imageMessage)
	}
	parts, _ := imageMessage["content"].([]any)
	if len(parts) != 1 {
		t.Fatalf("image carrier parts = %v, want one image", imageMessage["content"])
	}
	imagePart, _ := parts[0].(map[string]any)
	imageURL, _ := imagePart["image_url"].(map[string]any)
	if imagePart["type"] != "image_url" || imageURL["url"] != "data:image/png;base64,AQID" {
		t.Errorf("image part = %v, want the image data URL", imagePart)
	}
	last, _ := messages[5].(map[string]any)
	if last["role"] != "assistant" || last["content"] != "done" {
		t.Errorf("last message = %v, want the assistant reply after the image user message", last)
	}
}

func TestChatReplaysReasoningOnlyForTheSameProviderAndModel(t *testing.T) {
	t.Parallel()

	captured := make(chan map[string]any, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		decodeJSONBody(t, r, &body)
		captured <- body
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)

	reasoning := []provider.ReasoningPart{{
		Text: "private chain",
		Meta: &provider.ProviderMeta{ProviderID: "openai", ModelID: "gpt-test", Protocol: provider.ProtocolOpenAIChat},
	}}
	adapter := newAdapter(t, server.URL, nil)
	for _, model := range []string{"gpt-test", "other-model"} {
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
	if got := assistantField(t, matching, "reasoning_content"); got != "private chain" {
		t.Errorf("matching reasoning = %q, want the replay", got)
	}
	if got := assistantField(t, other, "reasoning_content"); got != "" {
		t.Errorf("switched-model reasoning = %q, want omitted", got)
	}
}

func TestChatMapsHTTPFailuresAndHonorsRetryAfter(t *testing.T) {
	t.Parallel()

	cases := []struct {
		status    int
		body      string
		code      string
		retryable bool
	}{
		{http.StatusTooManyRequests, `{"error":{"message":"slow down","type":"rate_limit_error"}}`, provider.CodeRateLimited, true},
		{http.StatusUnauthorized, `{"error":{"message":"bad key ` + authCanary + `"}}`, provider.CodeAuth, false},
		{http.StatusBadRequest, `{"error":{"message":"maximum context length exceeded","code":"context_length_exceeded"}}`, provider.CodeContextOverflow, false},
		{http.StatusServiceUnavailable, `upstream unavailable`, provider.CodeServerError, true},
	}
	for _, tc := range cases {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if tc.status == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", "4")
			}
			w.WriteHeader(tc.status)
			_, _ = fmt.Fprint(w, tc.body)
		}))
		adapter := newAdapter(t, server.URL, nil)
		_, err := adapter.Stream(context.Background(), provider.Request{Model: "gpt-test"})
		server.Close()
		var providerErr *provider.Error
		if !errors.As(err, &providerErr) {
			t.Fatalf("status %d: error = %T %v", tc.status, err, err)
		}
		if providerErr.Code != tc.code || providerErr.Retryable != tc.retryable {
			t.Errorf("status %d: error = %+v, want %s retryable %v", tc.status, providerErr, tc.code, tc.retryable)
		}
		if strings.Contains(providerErr.Message, authCanary) {
			t.Errorf("status %d: message leaks the credential", tc.status)
		}
		if tc.status == http.StatusTooManyRequests && providerErr.RetryAfter.Seconds() != 4 {
			t.Errorf("retry after = %v, want 4s", providerErr.RetryAfter)
		}
	}
}

func TestChatRejectsCrossOriginRedirect(t *testing.T) {
	t.Parallel()

	var reached bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
	}))
	t.Cleanup(target.Close)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/stolen", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(server.Close)

	adapter := newAdapter(t, server.URL, nil)
	_, err := adapter.Stream(context.Background(), provider.Request{Model: "gpt-test"})
	var providerErr *provider.Error
	if !errors.As(err, &providerErr) || providerErr.Code != provider.CodeInvalidRequest || providerErr.Retryable {
		t.Fatalf("error = %#v, want a terminal invalid_request", err)
	}
	if reached {
		t.Error("the cross-origin target received the credential")
	}
}

func TestChatSynthesizesEventsFromANonStreamingResponse(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"choices":[{"message":{"content":"plain","tool_calls":[{"id":"call_9","type":"function","function":{"name":"read","arguments":"{}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`)
	}))
	t.Cleanup(server.Close)

	adapter := newAdapter(t, server.URL, nil)
	stream, err := adapter.Stream(context.Background(), provider.Request{Model: "gpt-test"})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	events, err := collect(stream)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if len(events) != 4 {
		t.Fatalf("events = %v, want text, tool calls, usage, finish", eventTypes(events))
	}
	if delta, ok := events[0].(*provider.TextDelta); !ok || delta.Text != "plain" {
		t.Errorf("text = %#v", events[0])
	}
	if calls, ok := events[1].(*provider.ToolCalls); !ok || len(calls.Calls) != 1 || calls.Calls[0].ID != "call_9" {
		t.Errorf("calls = %#v", events[1])
	}
	if _, ok := events[2].(*provider.Usage); !ok {
		t.Errorf("usage = %#v", events[2])
	}
	if finish, ok := events[3].(*provider.Finish); !ok || finish.Reason != "tool_calls" {
		t.Errorf("finish = %#v", events[3])
	}
}

func TestChatTruncatedStreamIsIncomplete(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
	}))
	t.Cleanup(server.Close)

	adapter := newAdapter(t, server.URL, nil)
	stream, err := adapter.Stream(context.Background(), provider.Request{Model: "gpt-test"})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	defer func() { _ = stream.Close() }()
	if delta, err := stream.Next(context.Background()); err != nil || delta.(*provider.TextDelta).Text != "partial" {
		t.Fatalf("first event = %#v %v", delta, err)
	}
	_, err = stream.Next(context.Background())
	var providerErr *provider.Error
	if !errors.As(err, &providerErr) || providerErr.Code != provider.CodeIncompleteStream || !providerErr.Retryable {
		t.Fatalf("end error = %#v, want a retryable incomplete_stream", err)
	}
}

// A provider whose replay field is unset still captures the thought for the
// transcript: display and replay are separate choices, so a server that
// rejects its own reasoning echo can still show it.
func TestChatCapturesReasoningWithoutReplay(t *testing.T) {
	t.Parallel()

	var captured map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		decodeJSONBody(t, r, &captured)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		write := func(data string) {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
			if flusher != nil {
				flusher.Flush()
			}
		}
		write(`{"choices":[{"delta":{"reasoning_content":"the thought"}}]}`)
		write(`{"choices":[{"delta":{"content":"answer"},"finish_reason":"stop"}]}`)
		write(`[DONE]`)
	}))
	t.Cleanup(server.Close)

	adapter := newAdapter(t, server.URL+"/v1", func(c *openaichat.Config) {
		c.ReasoningField = ""
	})
	stream, err := adapter.Stream(context.Background(), provider.Request{
		Model:    "gpt-test",
		Messages: []provider.Message{{Role: provider.RoleUser, Text: "look"}},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	events, err := collect(stream)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	found := false
	for _, event := range events {
		if delta, ok := event.(*provider.ReasoningDelta); ok && delta.Text == "the thought" {
			found = true
		}
	}
	if !found {
		t.Fatalf("events = %v, want the captured reasoning delta", eventTypes(events))
	}
	messages, _ := captured["messages"].([]any)
	for _, entry := range messages {
		if record, ok := entry.(map[string]any); ok {
			if _, replay := record["reasoning_content"]; replay {
				t.Errorf("the request replayed reasoning with replay disabled: %v", record)
			}
		}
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

func eventTypes(events []provider.Event) []string {
	out := make([]string, len(events))
	for i, event := range events {
		out[i] = fmt.Sprintf("%T", event)
	}
	return out
}

func decodeJSONBody(t *testing.T, r *http.Request, target any) {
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

func assistantField(t *testing.T, body map[string]any, field string) string {
	t.Helper()
	messages, _ := body["messages"].([]any)
	for _, entry := range messages {
		message, _ := entry.(map[string]any)
		if message["role"] == "assistant" {
			value, _ := message[field].(string)
			return value
		}
	}
	return ""
}
