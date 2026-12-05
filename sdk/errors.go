package sdk

import (
	"errors"
	"fmt"
	"net/http"
	"time"
)

// APIError is a typed non-success response from the server. Error values never
// contain a token or a credential.
type APIError struct {
	Status     int
	Type       string
	Code       string
	Message    string
	RetryAfter time.Duration
	// Details is the optional structured error context, for example the
	// winning decision of an already-replied permission request.
	Details map[string]any
}

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("sdk: server returned %d (%s): %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("sdk: server returned %d: %s", e.Status, e.Message)
}

// Retryable reports whether the same request can succeed later: the server
// asked for a pause or hit a transient failure.
func (e *APIError) Retryable() bool {
	return e.Status == http.StatusTooManyRequests || e.Status >= http.StatusInternalServerError
}

// PinMismatchError reports that the server certificate did not match the
// configured pin, or that the certificate the server advertised in /meta does
// not match the one it presented. It is terminal: re-pair to trust a different
// server.
type PinMismatchError struct {
	Expected string
	Actual   string
}

func (e *PinMismatchError) Error() string {
	if e.Actual == "" {
		return fmt.Sprintf("sdk: server presented no certificate; expected pin %s", e.Expected)
	}
	return fmt.Sprintf("sdk: certificate pin mismatch: expected %s, got %s; re-pair to trust this server", e.Expected, e.Actual)
}

// IncompatibleError reports that the server speaks a different protocol major
// or requires a newer client.
type IncompatibleError struct {
	ServerProtocol   string
	ClientProtocol   string
	MinClientVersion string
	Reason           string
}

func (e *IncompatibleError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("sdk: incompatible server: %s", e.Reason)
	}
	return fmt.Sprintf("sdk: incompatible server protocol %s (client speaks %s)", e.ServerProtocol, e.ClientProtocol)
}

// MissingCapabilityError reports capabilities the caller requires that the
// server does not advertise in /meta.
type MissingCapabilityError struct {
	Missing    []string
	Advertised []string
}

func (e *MissingCapabilityError) Error() string {
	return fmt.Sprintf("sdk: server is missing required capabilities %v", e.Missing)
}

// ErrClosed reports use of a client after Close.
var ErrClosed = errors.New("sdk: client is closed")

// ErrPromptConsumed reports Run called with a prompt ID whose item was already
// handled. Its terminal event belongs to an earlier moment, so Run has nothing
// to follow; use a fresh ID.
var ErrPromptConsumed = errors.New("sdk: the prompt was already handled")

// ErrSessionDeleted reports that the session was deleted while Run followed
// it.
var ErrSessionDeleted = errors.New("sdk: the session was deleted")

// ErrStreamStalled reports an event stream that sent nothing for longer than
// the heartbeat timeout. The server keeps healthy streams alive with a
// comment every 15 seconds, so silence means the connection is dead.
var ErrStreamStalled = errors.New("sdk: event stream stalled")

// ErrMalformedEvent reports an event whose data is not a valid envelope, or a
// stream response that is not an event stream.
var ErrMalformedEvent = errors.New("sdk: malformed event")

// UnknownEventVersionError reports that the server sent a known event type at
// a version this SDK does not understand. The session cannot be followed
// safely from here; treat its state as stale until the SDK is updated.
type UnknownEventVersionError struct {
	EventType string
	Version   int64
}

func (e *UnknownEventVersionError) Error() string {
	return fmt.Sprintf("sdk: session is stale: %s version %d is not understood", e.EventType, e.Version)
}
