// Package provider defines the internal model-provider contract.
//
// The agent runtime consumes a Provider and never sees a wire format. The
// hand-written HTTP/SSE adapters for OpenAI-compatible Chat, OpenAI Responses,
// and Anthropic Messages implement this interface; tests use a programmable
// fake behind the same seam. Those three HTTP protocols are the user-confirmed
// local Provider boundary (OpenCode V2 alignment #22, 2026-12-25): no V2
// packages/ai Provider packages, no provider WebSocket transport, and no
// provider-executed/hosted tools.
package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// Protocol names one HTTP wire protocol. A provider has one configured protocol;
// provider types never cross this package's boundary. Only the three constants
// below are supported (OpenCode V2 alignment #22).
type Protocol string

// Wire protocols understood by the provider layer.
const (
	ProtocolOpenAIChat        Protocol = "openai-chat"
	ProtocolOpenAIResponses   Protocol = "openai-responses"
	ProtocolAnthropicMessages Protocol = "anthropic-messages"
)

// Role is the author of one conversation message.
type Role string

// Message roles understood by every wire protocol.
const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	// RoleTool is a tool result. Its ToolCallID names the call it answers.
	RoleTool Role = "tool"
)

// Message is one conversation message sent to the model. A tool result
// carries ToolCallID; an assistant message may carry the calls and reasoning
// artifacts of its step. Parts are the message's attachments in order; Text
// is the message's own text and is sent before them. Reasoning is assistant
// reasoning content retained for replay.
type Message struct {
	Role       Role
	Text       string
	Parts      []ContentPart
	ToolCalls  []ToolCall
	Reasoning  []ReasoningPart
	ToolCallID string
}

// ReasoningPart is one provider reasoning artifact. Meta is provider-owned
// replay data; it is preserved, never interpreted by non-provider layers, and
// replayed only for the exact provider and model that produced it.
type ReasoningPart struct {
	Text string
	Meta *ProviderMeta
}

// ProviderMeta is the opaque provider-owned data attached to a reasoning or
// tool-call content part so a later request can replay it. Non-provider layers
// treat it as opaque; adapters read only their own protocol's fields.
//
// Caps bound stored values: a single value and a whole message. A value over
// the cap is dropped whole, never truncated, so replay never sends a partial
// encrypted payload.
type ProviderMeta struct {
	ProviderID string   `json:"providerID,omitempty"`
	ModelID    string   `json:"modelID,omitempty"`
	Protocol   Protocol `json:"protocol,omitempty"`
	// Signature is the Anthropic thinking signature.
	Signature string `json:"signature,omitempty"`
	// RedactedData is an Anthropic redacted-thinking payload.
	RedactedData string `json:"redactedData,omitempty"`
	// ItemID is the OpenAI Responses output-item identifier.
	ItemID string `json:"itemID,omitempty"`
	// EncryptedContent is the OpenAI Responses encrypted reasoning payload.
	EncryptedContent string `json:"encryptedContent,omitempty"`
}

// Provider metadata caps. A value over MaxProviderMetaValueBytes is dropped;
// a message whose metadata exceeds MaxProviderMetaMessageBytes is not replayed.
const (
	MaxProviderMetaValueBytes   = 2 << 20
	MaxProviderMetaMessageBytes = 8 << 20
)

// Matches reports whether the metadata belongs to exactly this provider and
// model. Replay is gated on it: a switch never reuses foreign reasoning.
func (m *ProviderMeta) Matches(providerID, modelID string) bool {
	return m != nil && m.ProviderID == providerID && m.ModelID == modelID
}

// WithinCaps reports whether every stored value and the total stay under the
// provider-metadata caps.
func (m *ProviderMeta) WithinCaps() bool {
	if m == nil {
		return true
	}
	values := []string{
		m.ProviderID, m.ModelID, string(m.Protocol), m.Signature,
		m.RedactedData, m.ItemID, m.EncryptedContent,
	}
	total := 0
	for _, value := range values {
		if len(value) > MaxProviderMetaValueBytes {
			return false
		}
		total += len(value)
	}
	return total <= MaxProviderMetaMessageBytes
}

// ContentKind is the prepared form of one attachment part.
type ContentKind string

// Attachment kinds as the provider layer sees them.
const (
	ContentText      ContentKind = "text"
	ContentImage     ContentKind = "image"
	ContentPDF       ContentKind = "pdf"
	ContentDirectory ContentKind = "directory"
	ContentBinary    ContentKind = "binary"
)

// ContentPart is one attachment prepared for a provider request. Text and
// directory parts carry their content in Text; image and PDF parts carry
// bytes in Data with the delivered MIME. A binary part carries only its
// metadata and is replaced by a placeholder at lowering time.
type ContentPart struct {
	Kind     ContentKind
	Text     string
	Filename string
	MIME     string
	Size     int64
	Data     []byte
}

// ToolDefinition is one function tool advertised to the model for Artemis to
// execute locally (built-in or MCP). Definitions are static per server version
// and sorted by name. Provider-hosted/provider-executed tools are outside the
// local scope (OpenCode V2 alignment #22).
type ToolDefinition struct {
	Name        string
	Description string
	InputSchema json.RawMessage
	// OutputSchema is the optional JSON Schema for the tool's structured
	// result output. Artemis validates tool results against it internally;
	// wire adapters send it only when the provider's tool protocol supports
	// output schemas, never disguised as an input parameter field.
	OutputSchema json.RawMessage
}

// RequestOptions is the canonical overlay a model or variant applies to one
// request. Nil or zero fields keep the provider's own default.
type RequestOptions struct {
	Temperature     *float64
	TopP            *float64
	ReasoningEffort string
	// Thinking is "off" or "adaptive" when the selected variant requests a
	// thinking mode. Anthropic lowers it to thinking blocks; other protocols
	// reject it at selection time.
	Thinking             string
	ThinkingBudgetTokens int64
	// ToolChoice, when non-empty (e.g. "none"), overrides tool selection for
	// this request without removing Tools from the payload (maxSteps).
	ToolChoice string
	// Headers overlay the provider's configured headers. Auth still wins.
	Headers map[string]string
	// Body overlays the provider's configured request body on the ordinary
	// HTTP inference request. Objects merge recursively; arrays and scalars
	// replace. It never switches transport to WebSocket or enables native
	// compaction or provider-hosted tools (V2 alignment #20 and #22).
	Body map[string]any
}

// Request is one model request.
type Request struct {
	// Model is the resolved model reference. The provider resolver lowers it
	// to the adapter; adapters receive the wire model ID.
	Model string
	// WorkspaceID names the workspace whose configuration resolved the
	// provider. It lets a shared provider resolve project-scoped providers.
	WorkspaceID string
	// System is the system prefix pinned for this step. It carries the agent
	// prompt, instructions, MCP guidance, skill catalog, and environment and is
	// re-resolved at each new step boundary; skill bodies and command expansions
	// never enter it.
	System string
	// Messages is the conversation, oldest first.
	Messages []Message
	// Tools are the tool definitions the model may call, sorted by name.
	Tools []ToolDefinition
	// MaxOutputTokens is the fitted output budget. Zero lets the adapter use
	// its protocol default.
	MaxOutputTokens int64
	// BaseURL overrides the adapter's configured endpoint for this request.
	// Empty uses the configured base URL. A model.request hook may set it;
	// adapters validate it with the same public-endpoint HTTPS rule as
	// configuration.
	BaseURL string
	// Options is the selected model and variant overlay. It is applied after
	// the provider's configured body and headers.
	Options RequestOptions
}

// Event is one streamed provider event.
type Event interface {
	providerEvent()
}

// TextDelta is a chunk of assistant text.
type TextDelta struct {
	Text string
}

// ReasoningDelta is a chunk of assistant reasoning. Meta is set when the
// chunk carries provider replay data (a signature or encrypted reasoning) for
// the artifact being produced.
type ReasoningDelta struct {
	Text string
	Meta *ProviderMeta
}

// Usage is the normalized token counts reported for one request. Totals and
// cache subsets follow one shape across protocols: InputTokens includes
// cached tokens, and OutputTokens includes reasoning tokens. CostUSD is the
// provider-reported advisory cost when one is present.
type Usage struct {
	InputTokens          int64
	OutputTokens         int64
	ReasoningTokens      int64
	CacheReadTokens      int64
	CacheWriteTokens     int64
	TotalTokens          int64
	NonCachedInputTokens int64
	CostUSD              *float64
}

// ToolCall is one tool invocation the model emitted. Meta is provider-owned
// replay data for the call, when the protocol has any.
type ToolCall struct {
	ID    string
	Name  string
	Input string
	Meta  *ProviderMeta
}

// ToolCalls carries the tool calls a step produced. It arrives before Finish.
type ToolCalls struct {
	Calls []ToolCall
}

// Finish ends a well-formed stream.
type Finish struct {
	// Reason is the provider's finish reason, for example "stop".
	Reason string
}

func (*TextDelta) providerEvent()      {}
func (*ReasoningDelta) providerEvent() {}
func (*Usage) providerEvent()          {}
func (*ToolCalls) providerEvent()      {}
func (*Finish) providerEvent()         {}

// Stream is one open provider stream. Next returns events until Finish; a
// stream that ends without one (io.EOF) is incomplete and retryable. Next
// must return promptly when its context is done.
type Stream interface {
	Next(ctx context.Context) (Event, error)
	Close() error
}

// Provider opens model streams.
type Provider interface {
	Stream(ctx context.Context, req Request) (Stream, error)
}

// Error codes carried on execution.failed.
const (
	CodeUnavailable      = "provider_unavailable"
	CodeRateLimited      = "rate_limited"
	CodeServerError      = "provider_error"
	CodeAuth             = "provider_auth"
	CodeInvalidRequest   = "invalid_request"
	CodeContextOverflow  = "context_overflow"
	CodePayload          = "payload_too_large"
	CodePolicy           = "policy_denied"
	CodeQuota            = "quota_exceeded"
	CodeUnsupported      = "unsupported"
	CodeIncompleteStream = "incomplete_stream"
	CodeRepetitionLoop   = "model_repetition_loop"
)

// Error is a typed provider failure. Retryable reports whether the same
// request can succeed later; RetryAfter carries a server ask, when present.
// StatusCode and RequestID are provider response metadata; Message is always
// sanitized and never carries a credential.
type Error struct {
	Code       string
	Message    string
	Retryable  bool
	RetryAfter time.Duration
	StatusCode int
	RequestID  string
}

func (e *Error) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("provider: %s", e.Code)
	}
	return fmt.Sprintf("provider: %s: %s", e.Code, e.Message)
}

// Unavailable is the provider used when no model provider is configured. It
// fails every request with a typed error instead of inventing a response.
type Unavailable struct {
	// Reason is the redacted explanation reported to the caller.
	Reason string
}

// Stream implements Provider.
func (u Unavailable) Stream(context.Context, Request) (Stream, error) {
	message := u.Reason
	if message == "" {
		message = "no model provider is configured"
	}
	return nil, &Error{Code: CodeUnavailable, Message: message}
}
