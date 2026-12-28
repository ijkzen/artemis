// Package anthropicmessages adapts the Anthropic Messages wire protocol to the
// normalized provider stream.
package anthropicmessages

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/lower"
	"github.com/ijkzen/artemis/internal/provider/wire"
)

// DefaultMaxTokens is the output budget when the request does not carry one.
// Anthropic requires max_tokens on every request.
const DefaultMaxTokens int64 = 8192

// AnthropicVersion is the pinned Messages API version.
const AnthropicVersion = "2023-06-01"

// Config configures one Anthropic Messages adapter.
type Config struct {
	Wire      wire.Config
	MaxTokens int64
}

// Adapter implements provider.Provider for the Messages protocol.
type Adapter struct {
	config Config
	client *wire.Client
}

// New builds the adapter.
func New(config Config) (*Adapter, error) {
	headers := map[string]string{}
	for name, value := range config.Wire.Headers {
		headers[name] = value
	}
	if !hasHeader(headers, "anthropic-version") {
		headers["anthropic-version"] = AnthropicVersion
	}
	config.Wire.Headers = headers
	config.Wire.AuthHeader = "x-api-key"
	config.Wire.AuthPrefix = ""
	if config.MaxTokens == 0 {
		config.MaxTokens = DefaultMaxTokens
	}
	client, err := wire.New(config.Wire)
	if err != nil {
		return nil, err
	}
	return &Adapter{config: config, client: client}, nil
}

// Protocol returns the wire protocol.
func (a *Adapter) Protocol() provider.Protocol { return provider.ProtocolAnthropicMessages }

// Stream opens one Messages stream.
func (a *Adapter) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	raw, err := wire.MarshalRequest(a.request(req), wire.MergeOverlays(a.config.Wire.Body, req.Options.Body))
	if err != nil {
		return nil, &provider.Error{Code: provider.CodeInvalidRequest, Message: "request could not be encoded"}
	}
	resp, err := a.client.PostWithBase(ctx, req.BaseURL, "/messages", raw, req.Options.Headers)
	if err != nil {
		return nil, mapTransport(err)
	}
	stream := &stream{
		adapter: a,
		ctx:     ctx,
		model:   req.Model,
		body:    resp.Body,
		calls:   map[int]*callState{},
	}
	if wire.IsSSE(resp) {
		stream.sse = wire.NewSSE(resp.Body)
		return stream, nil
	}
	if err := stream.synthesize(resp.Body); err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	return stream, nil
}

func mapTransport(err error) error {
	switch {
	case errors.Is(err, wire.ErrCrossOriginRedirect):
		return &provider.Error{Code: provider.CodeInvalidRequest, Message: "cross-origin redirect rejected"}
	case errors.Is(err, wire.ErrTooManyRedirects):
		return &provider.Error{Code: provider.CodeInvalidRequest, Message: "too many redirects"}
	default:
		return err
	}
}

func (a *Adapter) request(req provider.Request) map[string]any {
	maxTokens := req.MaxOutputTokens
	if maxTokens == 0 {
		maxTokens = a.config.MaxTokens
	}
	body := map[string]any{
		"model":      req.Model,
		"max_tokens": maxTokens,
		"stream":     true,
		"messages":   a.messages(req),
	}
	if req.System != "" {
		body["system"] = []any{map[string]any{"type": "text", "text": req.System}}
	}
	if len(req.Tools) > 0 {
		tools := make([]any, 0, len(req.Tools))
		for _, definition := range req.Tools {
			schema := json.RawMessage("{}")
			if len(definition.InputSchema) > 0 {
				schema = definition.InputSchema
			}
			tools = append(tools, map[string]any{
				"name":         definition.Name,
				"description":  definition.Description,
				"input_schema": schema,
			})
		}
		body["tools"] = tools
	}
	if req.Options.Thinking == "off" {
		body["thinking"] = map[string]any{"type": "disabled"}
	} else if req.Options.ThinkingBudgetTokens > 0 {
		if maxTokens <= req.Options.ThinkingBudgetTokens {
			maxTokens = req.Options.ThinkingBudgetTokens + 1_024
			body["max_tokens"] = maxTokens
		}
		body["thinking"] = map[string]any{"type": "enabled", "budget_tokens": req.Options.ThinkingBudgetTokens}
	} else if req.Options.Thinking == "adaptive" {
		body["thinking"] = map[string]any{"type": "adaptive", "display": "summarized"}
	}
	if req.Options.ToolChoice != "" {
		body["tool_choice"] = map[string]any{"type": req.Options.ToolChoice}
	}
	if req.Options.ReasoningEffort != "" {
		body["output_config"] = map[string]any{"effort": req.Options.ReasoningEffort}
	}
	if req.Options.Thinking == "" && req.Options.ThinkingBudgetTokens == 0 {
		if req.Options.Temperature != nil {
			body["temperature"] = *req.Options.Temperature
		}
		if req.Options.TopP != nil {
			body["top_p"] = *req.Options.TopP
		}
	}
	return body
}

func (a *Adapter) messages(req provider.Request) []any {
	out := make([]any, 0, len(req.Messages))
	for _, message := range req.Messages {
		switch message.Role {
		case provider.RoleUser:
			out = mergeRole(out, "user", userContent(message))
		case provider.RoleAssistant:
			out = mergeRole(out, "assistant", a.assistantContent(message, req.Model))
		case provider.RoleTool:
			out = mergeRole(out, "user", toolResult(message))
		}
	}
	return out
}

// mergeRole appends blocks to the previous message when the role repeats.
// Anthropic requires alternating roles and one user message may hold several
// tool results.
func mergeRole(messages []any, role string, blocks []any) []any {
	if len(blocks) == 0 {
		return messages
	}
	if len(messages) > 0 {
		if last, ok := messages[len(messages)-1].(map[string]any); ok && last["role"] == role {
			existing, _ := last["content"].([]any)
			last["content"] = append(existing, blocks...)
			return messages
		}
	}
	return append(messages, map[string]any{"role": role, "content": blocks})
}

func userContent(message provider.Message) []any {
	blocks := make([]any, 0, len(message.Parts)+1)
	if message.Text != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": message.Text})
	}
	for _, part := range lower.Anthropic(message.Parts) {
		blocks = append(blocks, part)
	}
	return blocks
}

func (a *Adapter) assistantContent(message provider.Message, model string) []any {
	blocks := make([]any, 0, len(message.Reasoning)+len(message.ToolCalls)+1)
	for _, part := range message.Reasoning {
		meta := part.Meta
		if !meta.Matches(a.config.Wire.ProviderID, model) || !meta.WithinCaps() {
			continue
		}
		switch {
		case meta.RedactedData != "":
			blocks = append(blocks, map[string]any{"type": "redacted_thinking", "data": meta.RedactedData})
		case meta.Signature != "" && part.Text != "":
			blocks = append(blocks, map[string]any{
				"type":      "thinking",
				"thinking":  part.Text,
				"signature": meta.Signature,
			})
		}
		// Without a signature or redacted payload a thinking block is never
		// fabricated.
	}
	if message.Text != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": message.Text})
	}
	for _, call := range message.ToolCalls {
		blocks = append(blocks, map[string]any{
			"type":  "tool_use",
			"id":    call.ID,
			"name":  call.Name,
			"input": object(call.Input),
		})
	}
	return blocks
}

func toolResult(message provider.Message) []any {
	content := any(message.Text)
	if len(message.Parts) > 0 {
		parts := make([]any, 0, len(message.Parts)+1)
		if message.Text != "" {
			parts = append(parts, map[string]any{"type": "text", "text": message.Text})
		}
		for _, part := range lower.Anthropic(message.Parts) {
			parts = append(parts, part)
		}
		content = parts
	}
	return []any{map[string]any{
		"type":        "tool_result",
		"tool_use_id": message.ToolCallID,
		"content":     content,
	}}
}

// object renders a tool call input as a JSON object; invalid or empty input
// becomes an empty object rather than invalid wire JSON.
func object(input string) json.RawMessage {
	raw := strings.TrimSpace(input)
	if raw == "" || !json.Valid([]byte(raw)) || !strings.HasPrefix(raw, "{") {
		return json.RawMessage("{}")
	}
	return json.RawMessage(raw)
}

func hasHeader(headers map[string]string, name string) bool {
	for key := range headers {
		if strings.EqualFold(key, name) {
			return true
		}
	}
	return false
}
