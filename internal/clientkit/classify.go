package clientkit

import (
	"errors"
	"net/http"
	"time"

	"github.com/ijkzen/artemis/protocol"
)

// classifyFailure maps a failure to the state the connection reports, whether
// the retry loop may stop in it, and how long the server asked to be left
// alone. Only authorization, protocol-version, certificate-pin, and relay
// credential failures are terminal: nothing the connection can do makes them
// go away, so it parks instead of retrying. Everything else is transient and
// retries on the schedule.
//
// The failure states the machine reports while it waits out a retry —
// unreachable, relay unreachable, and server offline — are not terminal: the
// retry loop keeps running underneath them, and foreground, resume, and
// network-online transitions cut their wait.
func classifyFailure(err error, link protocol.ServerLinkKind, classify func(error) (State, bool)) (State, bool, time.Duration) {
	if classify != nil {
		if state, ok := classify(err); ok {
			return state, state.Terminal(), 0
		}
	}

	var pin *PinMismatchError
	if errors.As(err, &pin) {
		return StateTLSMismatch, true, 0
	}
	var relayErr *RelayError
	if errors.As(err, &relayErr) {
		switch relayErr.Status {
		case http.StatusUnauthorized, http.StatusForbidden:
			// A spent or revoked relay credential never recovers by retrying:
			// pair again or re-enroll. This is the relay_denied park.
			return StateRelayDenied, true, 0
		case http.StatusUpgradeRequired:
			// The relay speaks a different major protocol version.
			return StateIncompatible, true, 0
		default:
			// Unknown server (404), rate limit (429), capacity and offline
			// (503): the relay's own trouble or a mistake to correct at the
			// relay, retried on the schedule with the asked delay.
			return StateRelayUnreachable, false, relayErr.RetryAfter
		}
	}
	var incompatible *IncompatibleError
	if errors.As(err, &incompatible) {
		return StateIncompatible, true, 0
	}
	var missing *MissingCapabilityError
	if errors.As(err, &missing) {
		return StateIncompatible, true, 0
	}
	var api *APIError
	if errors.As(err, &api) {
		switch api.Status {
		case http.StatusUnauthorized, http.StatusForbidden:
			return StateUnauthorized, true, 0
		case http.StatusUpgradeRequired:
			return StateIncompatible, true, 0
		default:
			// 429 and the 5xx family are the server's own trouble; other
			// statuses are a server this client does not understand. Both
			// keep retrying on the schedule.
			return StateServerOffline, false, api.RetryAfter
		}
	}
	if link == protocol.ServerLinkKindRelay {
		return StateRelayUnreachable, false, 0
	}
	return StateUnreachable, false, 0
}
