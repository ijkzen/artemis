// Package openaichat adapts the OpenAI-compatible Chat Completions wire
// protocol to the normalized provider stream.
package openaichat

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/lower"
	"github.com/ijkzen/artemis/internal/provider/wire"
)

// DefaultMaxTokensField is the chat field used for the output budget. OpenAI's
// newer endpoints prefer max_completion_tokens; compatible servers use
// max_tokens.
const DefaultMaxTokensField = "max_tokens"

// Config configures one Chat adapter.
type Config struct {
	// Wire is the endpoint, auth, headers, overlay, TLS, and proxy.
	Wire wire.Config
	// MaxTokensField is "max_tokens" or "max_completion_tokens".
	MaxTokensField string
	// StreamUsage controls stream_options.include_usage. Nil sends it.
	StreamUsage *bool
	// ReasoningField is the compatibility field a reasoning-compatible server
	// uses for replay. Empty disables Chat reasoning replay, as for official
	// OpenAI.
	ReasoningField string
	// ReasoningCaptureField is the field a compatible server streams
	// reasoning in, read for display and replay data. Empty reads none;
	// "auto" reads whichever of the common fields the server sends. Replay
	// stays governed by ReasoningField, so a server that rejects its own
	// reasoning echo can still stream the thought.
	ReasoningCaptureField string
}

// Adapter implements provider.Provider for the Chat protocol.
type Adapter struct {
	config Config
	client *wire.Client
}

// New builds the adapter.
func New(config Config) (*Adapter, error) {
	if config.Wire.AuthHeader == "" {
		config.Wire.AuthHeader = "Authorization"
	}
	if config.Wire.AuthPrefix == "" {
		config.Wire.AuthPrefix = "Bearer "
	}
	if config.ReasoningCaptureField == "" {
		// Most compatible servers stream the thought in one of the three
		// common fields; capture all of them unless a caller asks for none.
		config.ReasoningCaptureField = "auto"
	}
	client, err := wire.New(config.Wire)
	if err != nil {
		return nil, err
	}
	return &Adapter{config: config, client: client}, nil
}

// Protocol returns the wire protocol.
func (a *Adapter) Protocol() provider.Protocol { return provider.ProtocolOpenAIChat }

// Stream opens one chat completion stream.
func (a *Adapter) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	raw, err := wire.MarshalRequest(a.request(req), wire.MergeOverlays(a.config.Wire.Body, req.Options.Body))
	if err != nil {
		return nil, &provider.Error{Code: provider.CodeInvalidRequest, Message: "request could not be encoded"}
	}
	resp, err := a.client.PostWithBase(ctx, req.BaseURL, "/chat/completions", raw, req.Options.Headers)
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

// request lowers one normalized request to the Chat body. The provider body
// overlay is applied by the caller so reserved fields cannot be overridden.
func (a *Adapter) request(req provider.Request) map[string]any {
	body := map[string]any{
		"model":  req.Model,
		"stream": true,
	}
	if req.System != "" {
		body["messages"] = append([]any{map[string]any{"role": "system", "content": req.System}}, a.messages(req)...)
	} else {
		body["messages"] = a.messages(req)
	}
	if len(req.Tools) > 0 {
		tools := make([]any, 0, len(req.Tools))
		for _, definition := range req.Tools {
			parameters := json.RawMessage("{}")
			if len(definition.InputSchema) > 0 {
				parameters = definition.InputSchema
			}
			tools = append(tools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        definition.Name,
					"description": definition.Description,
					"parameters":  parameters,
				},
			})
		}
		body["tools"] = tools
	}
	if req.MaxOutputTokens > 0 {
		field := a.config.MaxTokensField
		if field == "" {
			field = DefaultMaxTokensField
		}
		body[field] = req.MaxOutputTokens
	}
	if a.config.StreamUsage == nil || *a.config.StreamUsage {
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	if req.Options.Temperature != nil {
		body["temperature"] = *req.Options.Temperature
	}
	if req.Options.TopP != nil {
		body["top_p"] = *req.Options.TopP
	}
	if req.Options.ToolChoice != "" {
		body["tool_choice"] = req.Options.ToolChoice
	}
	if req.Options.ReasoningEffort != "" {
		body["reasoning_effort"] = req.Options.ReasoningEffort
	} else if req.Options.Thinking == "off" {
		body["reasoning_effort"] = "none"
	}
	return body
}

func (a *Adapter) messages(req provider.Request) []any {
	out := make([]any, 0, len(req.Messages))
	var pendingImages []provider.ContentPart
	// Chat tool messages carry text only, so tool image parts follow the whole
	// tool batch in one user message. Flushing only once a non-tool message
	// arrives keeps every tool result adjacent to its tool_calls message.
	flushImages := func() {
		if len(pendingImages) == 0 {
			return
		}
		out = append(out, map[string]any{
			"role":    "user",
			"content": userContent(provider.Message{Parts: pendingImages}),
		})
		pendingImages = nil
	}
	for _, message := range req.Messages {
		if message.Role != provider.RoleTool {
			flushImages()
		}
		switch message.Role {
		case provider.RoleUser:
			out = append(out, map[string]any{"role": "user", "content": userContent(message)})
		case provider.RoleAssistant:
			entry := map[string]any{"role": "assistant"}
			if message.Text != "" {
				entry["content"] = message.Text
			}
			if reasoning := a.reasoning(message, req.Model); reasoning != "" {
				entry[a.config.ReasoningField] = reasoning
			}
			if len(message.ToolCalls) > 0 {
				entry["tool_calls"] = toolCalls(message.ToolCalls)
			}
			if message.Text != "" || len(message.ToolCalls) > 0 || len(entry) > 1 {
				out = append(out, entry)
			}
		case provider.RoleTool:
			content, images := toolContent(message)
			out = append(out, map[string]any{
				"role":         "tool",
				"tool_call_id": message.ToolCallID,
				"content":      content,
			})
			pendingImages = append(pendingImages, images...)
		}
	}
	flushImages()
	return out
}

func userContent(message provider.Message) any {
	if len(message.Parts) == 0 {
		return message.Text
	}
	parts := make([]any, 0, len(message.Parts)+1)
	if message.Text != "" {
		parts = append(parts, map[string]any{"type": "text", "text": message.Text})
	}
	for _, part := range lower.Chat(message.Parts) {
		parts = append(parts, part)
	}
	return parts
}

func toolContent(message provider.Message) (string, []provider.ContentPart) {
	if len(message.Parts) == 0 {
		return message.Text, nil
	}
	var builder strings.Builder
	var images []provider.ContentPart
	if message.Text != "" {
		builder.WriteString(message.Text)
	}
	for _, part := range message.Parts {
		if part.Kind == provider.ContentImage {
			images = append(images, part)
			continue
		}
		if builder.Len() > 0 {
			builder.WriteString("\n")
		}
		switch part.Kind {
		case provider.ContentText, provider.ContentDirectory:
			for _, lowered := range lower.Chat([]provider.ContentPart{part}) {
				if lowered.Type == "text" {
					builder.WriteString(lowered.Text)
				}
			}
		default:
			builder.WriteString(lower.Placeholder(part))
		}
	}
	return builder.String(), images
}

func toolCalls(calls []provider.ToolCall) []any {
	out := make([]any, 0, len(calls))
	for _, call := range calls {
		arguments := call.Input
		if strings.TrimSpace(arguments) == "" {
			arguments = "{}"
		}
		out = append(out, map[string]any{
			"id":   call.ID,
			"type": "function",
			"function": map[string]any{
				"name":      call.Name,
				"arguments": arguments,
			},
		})
	}
	return out
}

// reasoningMeta marks a reasoning artifact with the provider and model that
// produced it, so replay is gated on an exact match.
func (a *Adapter) reasoningMeta(model string) *provider.ProviderMeta {
	return &provider.ProviderMeta{
		ProviderID: a.config.Wire.ProviderID,
		ModelID:    model,
		Protocol:   provider.ProtocolOpenAIChat,
	}
}

// reasoning joins the reasoning parts that belong to exactly this provider and
// model. A switch drops foreign reasoning instead of fabricating it.
func (a *Adapter) reasoning(message provider.Message, model string) string {
	if a.config.ReasoningField == "" {
		return ""
	}
	var builder strings.Builder
	for _, part := range message.Reasoning {
		meta := part.Meta
		if !meta.Matches(a.config.Wire.ProviderID, model) || !meta.WithinCaps() {
			continue
		}
		builder.WriteString(part.Text)
	}
	return builder.String()
}
