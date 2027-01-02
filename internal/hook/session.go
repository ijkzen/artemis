package hook

import "net/http"

// SessionToolDefinition is one tool entry of SessionContext.tools:
// Record<string, { description: string; input: JsonSchema }>.
type SessionToolDefinition struct {
	Description string     `json:"description"`
	Input       JsonSchema `json:"input"`
}

// SessionRequest is OpenCode's SessionRequest.
type SessionRequest struct {
	SessionID string                `json:"sessionID"`
	Model     ModelRef              `json:"model"`
	System    []SystemPart          `json:"system"`
	Messages  []Message             `json:"messages"`
	Options   SessionRequestOptions `json:"options"`
}

// SessionContext is the session.context hook event.
type SessionContext struct {
	SessionRequest
	Agent string                            `json:"agent"`
	Tools map[string]*SessionToolDefinition `json:"tools"`
}

// TokenUsageInfo is OpenCode's TokenUsage.Info.
type TokenUsageInfo struct {
	Input     float64         `json:"input"`
	Output    float64         `json:"output"`
	Reasoning float64         `json:"reasoning"`
	Cache     TokenUsageCache `json:"cache"`
}

// TokenUsageCache is the cache block of TokenUsage.Info.
type TokenUsageCache struct {
	Read  float64 `json:"read"`
	Write float64 `json:"write"`
}

// SessionCompactionResult is OpenCode's SessionCompactionResult. Setting it
// on a compaction event records the summary without a model request.
type SessionCompactionResult struct {
	Summary       string          `json:"summary"`
	ProviderState map[string]any  `json:"providerState,omitempty"`
	Metadata      map[string]any  `json:"metadata,omitempty"`
	Tokens        *TokenUsageInfo `json:"tokens,omitempty"`
}

// SessionCompaction is the session.compaction hook event.
type SessionCompaction struct {
	SessionContext
	Result *SessionCompactionResult `json:"result,omitempty"`
}

// SessionGenerate is the session.generate hook event. Setting Result supplies
// the generated text without a model request (an Artemis extension matching
// the compaction and title short-circuit).
type SessionGenerate struct {
	SessionContext
	Result *string `json:"result,omitempty"`
}

// SessionTitle is the session.title hook event. Setting Result supplies the
// title without a model request.
type SessionTitle struct {
	SessionRequest
	Result *string `json:"result,omitempty"`
}

// SessionRequestKind is why a Session request is being made.
type SessionRequestKind string

// Session request kinds.
const (
	RequestKindPrimary    SessionRequestKind = "primary"
	RequestKindCompaction SessionRequestKind = "compaction"
	RequestKindTitle      SessionRequestKind = "title"
	RequestKindGenerate   SessionRequestKind = "generate"
	// RequestKindMemoryExtraction marks background persistent-memory extraction requests.
	RequestKindMemoryExtraction SessionRequestKind = "memory_extraction"
	// RequestKindPromptPrediction marks next-prompt suggestion requests.
	RequestKindPromptPrediction SessionRequestKind = "prompt_prediction"
)

// SessionModelRequest is the session.model.request hook event.
type SessionModelRequest struct {
	SessionID string             `json:"sessionID"`
	Agent     string             `json:"agent"`
	Model     ModelRef           `json:"model"`
	Kind      SessionRequestKind `json:"kind"`
	BaseURL   *string            `json:"baseURL,omitempty"`
	Headers   map[string]string  `json:"headers"`
}

// SessionHTTPRequest is the session.http.request hook event, triggered on each
// provider HTTP model send before the transport sends it. Request is Go's
// net/http request, the host-language equivalent of the Web Request the
// OpenCode schema names; edits to its URL, Header, or Body are sent.
type SessionHTTPRequest struct {
	SessionID string             `json:"sessionID"`
	Agent     string             `json:"agent"`
	Model     ModelRef           `json:"model"`
	Kind      SessionRequestKind `json:"kind"`
	Request   *http.Request      `json:"request"`
}

// SessionHTTPResponse is the session.http.response hook event, triggered on
// each provider HTTP model response before the SSE/JSON parser (and before the
// non-2xx error classifier) consumes it. Edits to Response's StatusCode,
// Header, or Body — or replacing Response — reach the caller.
type SessionHTTPResponse struct {
	SessionID string             `json:"sessionID"`
	Agent     string             `json:"agent"`
	Model     ModelRef           `json:"model"`
	Kind      SessionRequestKind `json:"kind"`
	Request   *http.Request      `json:"request"`
	Response  *http.Response     `json:"response"`
}

// SessionWebSocketHandshake is the experimental.ws.handshake hook event.
// Schema-only parity with OpenCode: provider traffic is HTTP/SSE only (V2
// alignment #22) and nothing in the runtime triggers it.
type SessionWebSocketHandshake struct {
	SessionID string             `json:"sessionID"`
	Agent     string             `json:"agent"`
	Model     ModelRef           `json:"model"`
	Kind      SessionRequestKind `json:"kind"`
	URL       string             `json:"url"`
	Headers   map[string]string  `json:"headers"`
}

// SessionWebSocketSend is the experimental.ws.send hook event.
// Schema-only parity; never triggered by Artemis's HTTP-only provider traffic
// (V2 alignment #22).
type SessionWebSocketSend struct {
	SessionID string             `json:"sessionID"`
	Agent     string             `json:"agent"`
	Model     ModelRef           `json:"model"`
	Kind      SessionRequestKind `json:"kind"`
	Frame     string             `json:"frame"`
}

// SessionWebSocketReceive is the experimental.ws.receive hook event.
// Schema-only parity; never triggered by Artemis's HTTP-only provider traffic
// (V2 alignment #22).
type SessionWebSocketReceive struct {
	SessionID string             `json:"sessionID"`
	Agent     string             `json:"agent"`
	Model     ModelRef           `json:"model"`
	Kind      SessionRequestKind `json:"kind"`
	Frame     string             `json:"frame"`
}

// SessionRetryDecision is OpenCode's SessionRetryDecision union:
// { retry: false } | { retry: true; delay: number }. Delay is in
// milliseconds and is present only for a retry.
type SessionRetryDecision struct {
	Retry bool     `json:"retry"`
	Delay *float64 `json:"delay,omitempty"`
}

// SessionError is OpenCode's SessionError.Error.
type SessionError struct {
	Type     string                `json:"type"`
	Message  string                `json:"message"`
	Status   *int                  `json:"status,omitempty"`
	Response *SessionErrorResponse `json:"response,omitempty"`
}

// SessionErrorResponse is the response block of SessionError.Error.
type SessionErrorResponse struct {
	Body string `json:"body"`
}

// SessionRetry is the session.retry hook event.
type SessionRetry struct {
	SessionID string               `json:"sessionID"`
	Agent     string               `json:"agent"`
	Model     ModelRef             `json:"model"`
	Error     SessionError         `json:"error"`
	Attempt   int                  `json:"attempt"`
	Decision  SessionRetryDecision `json:"decision"`
}

// SessionStop is the session.stop hook event (Artemis extension for
// deterministic delivery gates, not an OpenCode V2 hook). It runs when a
// non-read-only turn is about to finish cleanly. A hook sets Continue to a
// non-empty feedback message to ask the model to continue working instead of
// finishing; the runtime bounds total stop-hook continuations.
type SessionStop struct {
	SessionID string   `json:"sessionID"`
	Agent     string   `json:"agent"`
	Model     ModelRef `json:"model"`
	Continue  *string  `json:"continue,omitempty"`
}
