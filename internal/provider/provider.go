// Package provider defines the internal model-provider contract.
//
// The agent runtime consumes a Provider and never sees a wire format. The
// hand-written adapters for OpenAI-compatible Chat, OpenAI Responses, and
// Anthropic Messages implement this interface in a later ticket; tests use a
// programmable fake behind the same seam.
package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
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
// carries ToolCallID; an assistant message may carry the calls of its step.
// Parts are the message's attachments in order; Text is the message's own
// text and is sent before them.
type Message struct {
	Role       Role
	Text       string
	Parts      []ContentPart
	ToolCalls  []ToolCall
	ToolCallID string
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

// ToolDefinition is one tool advertised to the model. Definitions are static
// per server version and sorted by name.
type ToolDefinition struct {
	Name        string
	Description string
	InputSchema json.RawMessage
}

// Request is one model request.
type Request struct {
	// Model is the resolved model reference.
	Model string
	// System is the static system prefix pinned for the turn. It carries the
	// agent prompt, instructions, MCP guidance, skill catalog, and environment;
	// skill bodies and command expansions never enter it.
	System string
	// Messages is the conversation, oldest first.
	Messages []Message
	// Tools are the tool definitions the model may call, sorted by name.
	Tools []ToolDefinition
}

// Event is one streamed provider event.
type Event interface {
	providerEvent()
}

// TextDelta is a chunk of assistant text.
type TextDelta struct {
	Text string
}

// Usage is the normalized token counts reported for one request.
type Usage struct {
	InputTokens      int64
	OutputTokens     int64
	ReasoningTokens  int64
	CacheReadTokens  int64
	CacheWriteTokens int64
}

// ToolCall is one tool invocation the model emitted.
type ToolCall struct {
	ID    string
	Name  string
	Input string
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

func (*TextDelta) providerEvent() {}
func (*Usage) providerEvent()     {}
func (*ToolCalls) providerEvent() {}
func (*Finish) providerEvent()    {}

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
	CodePolicy           = "policy_denied"
	CodeQuota            = "quota_exceeded"
	CodeUnsupported      = "unsupported"
	CodeIncompleteStream = "incomplete_stream"
)

// Error is a typed provider failure. Retryable reports whether the same
// request can succeed later; RetryAfter carries a server ask, when present.
type Error struct {
	Code       string
	Message    string
	Retryable  bool
	RetryAfter time.Duration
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
