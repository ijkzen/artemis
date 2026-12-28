// Package openairesponses adapts the OpenAI Responses wire protocol to the
// normalized provider stream.
package openairesponses

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/lower"
	"github.com/ijkzen/artemis/internal/provider/wire"
)

// Config configures one Responses adapter.
type Config struct {
	Wire wire.Config
}

// Adapter implements provider.Provider for the Responses protocol.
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
	client, err := wire.New(config.Wire)
	if err != nil {
		return nil, err
	}
	return &Adapter{config: config, client: client}, nil
}

// Protocol returns the wire protocol.
func (a *Adapter) Protocol() provider.Protocol { return provider.ProtocolOpenAIResponses }

// Stream opens one Responses stream. It is stateless: store is false and no
// previous response ID is sent.
func (a *Adapter) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	raw, err := wire.MarshalRequest(a.request(req), wire.MergeOverlays(a.config.Wire.Body, req.Options.Body))
	if err != nil {
		return nil, &provider.Error{Code: provider.CodeInvalidRequest, Message: "request could not be encoded"}
	}
	resp, err := a.client.PostWithBase(ctx, req.BaseURL, "/responses", raw, req.Options.Headers)
	if err != nil {
		return nil, mapTransport(err)
	}
	stream := &stream{
		adapter: a,
		ctx:     ctx,
		model:   req.Model,
		body:    resp.Body,
		calls:   map[string]*callState{},
		seen:    map[string]bool{},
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
	body := map[string]any{
		"model":  req.Model,
		"stream": true,
		"store":  false,
		"input":  a.input(req),
		// Encrypted reasoning is only present in a response when it is
		// requested; without it, reasoning is never replayed.
		"include": []string{"reasoning.encrypted_content"},
	}
	if req.System != "" {
		body["instructions"] = req.System
	}
	if req.MaxOutputTokens > 0 {
		body["max_output_tokens"] = req.MaxOutputTokens
	}
	if len(req.Tools) > 0 {
		tools := make([]any, 0, len(req.Tools))
		for _, definition := range req.Tools {
			schema := json.RawMessage("{}")
			if len(definition.InputSchema) > 0 {
				schema = definition.InputSchema
			}
			tools = append(tools, map[string]any{
				"type":        "function",
				"name":        definition.Name,
				"description": definition.Description,
				"parameters":  schema,
			})
		}
		body["tools"] = tools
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
	if req.Options.ReasoningEffort != "" || req.Options.Thinking != "" {
		reasoning := map[string]any{"summary": "auto"}
		if req.Options.ReasoningEffort != "" {
			reasoning["effort"] = req.Options.ReasoningEffort
		} else if req.Options.Thinking == "off" {
			reasoning["effort"] = "none"
		}
		body["reasoning"] = reasoning
	}
	return body
}

func (a *Adapter) input(req provider.Request) []any {
	out := make([]any, 0, len(req.Messages))
	for _, message := range req.Messages {
		switch message.Role {
		case provider.RoleUser:
			out = append(out, map[string]any{"role": "user", "content": userContent(message)})
		case provider.RoleAssistant:
			out = append(out, a.reasoning(message, req.Model)...)
			if message.Text != "" {
				out = append(out, map[string]any{
					"role":    "assistant",
					"content": []any{map[string]any{"type": "output_text", "text": message.Text}},
				})
			}
			for _, call := range message.ToolCalls {
				item := map[string]any{
					"type":      "function_call",
					"call_id":   call.ID,
					"name":      call.Name,
					"arguments": arguments(call.Input),
				}
				if call.Meta != nil && call.Meta.Matches(a.config.Wire.ProviderID, req.Model) && call.Meta.ItemID != "" {
					item["id"] = call.Meta.ItemID
				}
				out = append(out, item)
			}
		case provider.RoleTool:
			out = append(out, map[string]any{
				"type":    "function_call_output",
				"call_id": message.ToolCallID,
				"output":  toolOutput(message),
			})
		}
	}
	return out
}

func userContent(message provider.Message) []any {
	parts := make([]any, 0, len(message.Parts)+1)
	if message.Text != "" {
		parts = append(parts, map[string]any{"type": "input_text", "text": message.Text})
	}
	for _, part := range lower.Responses(message.Parts) {
		parts = append(parts, part)
	}
	return parts
}

func toolOutput(message provider.Message) any {
	if len(message.Parts) == 0 {
		return message.Text
	}
	parts := make([]any, 0, len(message.Parts)+1)
	if message.Text != "" {
		parts = append(parts, map[string]any{"type": "input_text", "text": message.Text})
	}
	for _, part := range lower.Responses(message.Parts) {
		parts = append(parts, part)
	}
	return parts
}

func arguments(input string) string {
	if input == "" {
		return "{}"
	}
	return input
}

// reasoning replays reasoning items with both their encrypted payload and item
// ID. Missing encrypted content is never fabricated.
func (a *Adapter) reasoning(message provider.Message, model string) []any {
	var out []any
	for _, part := range message.Reasoning {
		meta := part.Meta
		if !meta.Matches(a.config.Wire.ProviderID, model) || !meta.WithinCaps() ||
			meta.EncryptedContent == "" || meta.ItemID == "" {
			continue
		}
		item := map[string]any{
			"type":              "reasoning",
			"encrypted_content": meta.EncryptedContent,
		}
		if meta.ItemID != "" {
			item["id"] = meta.ItemID
		}
		if part.Text != "" {
			item["summary"] = []any{map[string]any{"type": "summary_text", "text": part.Text}}
		}
		out = append(out, item)
	}
	return out
}
