// Package apierr builds the wire Error envelope for failed API requests.
//
// Handlers return an *Error; the generated server and the auth middleware
// both render it, so every failure crosses the wire in one documented shape.
package apierr

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/go-faster/jx"

	"github.com/ijkzen/artemis/protocol"
)

// Error families: the stable `type` of the envelope.
const (
	TypeInvalidRequest         = "invalid_request"
	TypeAuthenticationRequired = "authentication_required"
	TypeForbidden              = "forbidden"
	TypeNotFound               = "not_found"
	TypeConflict               = "conflict"
	TypePayloadTooLarge        = "payload_too_large"
	TypeTooManyRequests        = "too_many_requests"
	TypeUnavailable            = "unavailable"
	TypeInternal               = "internal"
)

// internalMessage is all a client learns about an unexpected failure. The
// real error belongs in the server log, never in a response.
const internalMessage = "internal server error"

// Error is a typed API failure with the HTTP status it crosses the wire with.
// Message is human-readable and redacted: it never contains a secret or a
// server-internal path.
type Error struct {
	Status  int
	Type    string
	Code    string
	Message string
}

// New builds an Error. family is the envelope's `type`; code is its stable
// machine-readable `code`.
func New(status int, family, code, message string) *Error {
	return &Error{Status: status, Type: family, Code: code, Message: message}
}

// Internal is the generic failure for an unexpected error.
func Internal() *Error {
	return New(http.StatusInternalServerError, TypeInternal, "internal_error", internalMessage)
}

func (e *Error) Error() string {
	return fmt.Sprintf("apierror: %d %s %s: %s", e.Status, e.Type, e.Code, e.Message)
}

// StatusCode wraps the error as the generated handlers' default response.
func (e *Error) StatusCode() *protocol.ErrorStatusCode {
	return &protocol.ErrorStatusCode{
		StatusCode: e.Status,
		Response: protocol.Error{Error: protocol.ErrorBody{
			Type:    e.Type,
			Code:    e.Code,
			Message: e.Message,
			Status:  protocol.NewOptInt32(int32(e.Status)),
		}},
	}
}

// Write renders err as the Error envelope with its status. Any error that is
// not an *Error becomes a generic 500, so an unexpected failure never leaks
// internal detail.
func Write(w http.ResponseWriter, err error) {
	var api *Error
	if !errors.As(err, &api) {
		api = Internal()
	}
	status := api.StatusCode()

	e := new(jx.Encoder)
	status.Response.Encode(e)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status.StatusCode)
	_, _ = w.Write(e.Bytes())
}
