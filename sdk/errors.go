package sdk

import (
	"errors"
	"fmt"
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
}

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("sdk: server returned %d (%s): %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("sdk: server returned %d: %s", e.Status, e.Message)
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
