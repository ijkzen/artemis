package relay

import (
	"encoding/json"
	"fmt"
)

// Relay error codes. They ride in the code field of the Error envelope and
// are stable: clients branch on them.
const (
	// CodeTicketInvalid reports missing or unrecognized ticket credentials.
	// A mismatched relay ID also lands here: a ticket valid for one server
	// is simply not a credential for another.
	CodeTicketInvalid = "relay_ticket_invalid"
	// CodeTicketExpired reports a ticket whose grant carried an expiry that
	// has passed.
	CodeTicketExpired = "relay_ticket_expired"
	// CodeTicketUsed reports a pair ticket whose grant was consumed by its
	// successful claim and then revoked.
	CodeTicketUsed = "relay_ticket_used"
	// CodeGrantRevoked reports a device ticket whose grant was revoked.
	CodeGrantRevoked = "relay_grant_revoked"
	// CodeOriginRefused reports a request carrying a browser Origin header.
	// The relay serves native clients only, and no retry turns a browser
	// into one: like a revoked grant, the refusal is terminal. It has its
	// own code because the refused request carries no ticket at all, so the
	// grant semantics must not be implied.
	CodeOriginRefused = "relay_origin_refused"
	// CodeUnknownServer reports a relay ID that is not enrolled on this
	// relay or whose server is not registered.
	CodeUnknownServer = "relay_unknown_server"
	// CodeServerOffline reports a registered server whose control
	// connection is down, so no stream can be served.
	CodeServerOffline = "relay_server_offline"
	// CodeTunnelDown reports a registered server whose data tunnel is down.
	CodeTunnelDown = "relay_tunnel_down"
	// CodeNotReady reports a relay that is still starting up.
	CodeNotReady = "relay_not_ready"
	// CodeCapacity reports a stream, pending-connect, or grant limit.
	CodeCapacity = "relay_capacity"
	// CodeRateLimited reports the per-IP connect rate limit.
	CodeRateLimited = "relay_rate_limited"
	// CodeVersionUnsupported reports a missing or different major relay
	// protocol version.
	CodeVersionUnsupported = "relay_version_unsupported"
	// CodeEnrollDisabled reports an enrollment request on a relay with no
	// enrollment key configured.
	CodeEnrollDisabled = "relay_enrollment_disabled"
	// CodeEnrollUnauthorized reports a missing or wrong enrollment key.
	CodeEnrollUnauthorized = "relay_enrollment_unauthorized"
	// CodeEnrollInvalid reports a malformed enrollment request object.
	CodeEnrollInvalid = "relay_enroll_invalid"
	// CodeEnrollConflict reports a relay ID already enrolled with a
	// different token hash.
	CodeEnrollConflict = "relay_already_enrolled"
)

// Envelope type families, shared with the server's Error shape.
const (
	TypeInvalidRequest         = "invalid_request"
	TypeAuthenticationRequired = "authentication_required"
	TypeForbidden              = "forbidden"
	TypeNotFound               = "not_found"
	TypeConflict               = "conflict"
	TypeUpgradeRequired        = "upgrade_required"
	TypeTooManyRequests        = "too_many_requests"
	TypeUnavailable            = "unavailable"
	TypeInternal               = "internal"
)

// Error is the relay's failure envelope. It is the same shape the server API
// documents for failed requests, so one client parser covers both.
type Error struct {
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Status  int    `json:"status,omitempty"`
}

// DecodeError parses a refused request's Error envelope.
func DecodeError(data []byte) (*Error, error) {
	var decoded Error
	if err := json.Unmarshal(data, &decoded); err != nil {
		return nil, err
	}
	if decoded.Code == "" {
		return nil, fmt.Errorf("relay: error envelope carries no code")
	}
	return &decoded, nil
}

// NewError builds the envelope for a status and code. The message is
// human-readable and redacted: it never contains a ticket, a token, or a
// payload.
func NewError(status int, code, message string) *Error {
	return &Error{
		Type:    familyForStatus(status),
		Code:    code,
		Message: message,
		Status:  status,
	}
}

// StatusForCode returns the HTTP status a code crosses the wire with.
// Unknown codes report 503: a client treats it as retryable.
func StatusForCode(code string) int {
	switch code {
	case CodeTicketInvalid, CodeTicketExpired, CodeTicketUsed, CodeEnrollUnauthorized:
		return 401
	case CodeGrantRevoked, CodeOriginRefused, CodeEnrollDisabled:
		return 403
	case CodeUnknownServer:
		return 404
	case CodeEnrollConflict:
		return 409
	case CodeEnrollInvalid:
		return 400
	case CodeRateLimited:
		return 429
	case CodeVersionUnsupported:
		return 426
	case CodeServerOffline, CodeTunnelDown, CodeNotReady, CodeCapacity:
		return 503
	default:
		return 503
	}
}

func familyForStatus(status int) string {
	switch status {
	case 400:
		return TypeInvalidRequest
	case 401:
		return TypeAuthenticationRequired
	case 403:
		return TypeForbidden
	case 404:
		return TypeNotFound
	case 409:
		return TypeConflict
	case 426:
		return TypeUpgradeRequired
	case 429:
		return TypeTooManyRequests
	case 503:
		return TypeUnavailable
	default:
		return TypeInternal
	}
}
