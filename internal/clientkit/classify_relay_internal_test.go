package clientkit

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// TestRelayErrorsClassifyPerTheDocumentedMachine: 401 and 403 park in
// relay_denied, 426 parks in incompatible, and 404, 429, and 503 stay in
// relay_unreachable on the schedule, honoring the relay's Retry-After.
func TestRelayErrorsClassifyPerTheDocumentedMachine(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		err       error
		want      State
		wantTerm  bool
		wantRetry time.Duration
	}{
		{"401 ticket invalid", &RelayError{Status: 401, Code: "relay_ticket_invalid"}, StateRelayDenied, true, 0},
		{"403 grant revoked", &RelayError{Status: 403, Code: "relay_grant_revoked"}, StateRelayDenied, true, 0},
		{"426 version", &RelayError{Status: 426, Code: "relay_version_unsupported"}, StateIncompatible, true, 0},
		{"404 unknown server", &RelayError{Status: 404, Code: "relay_unknown_server"}, StateRelayUnreachable, false, 0},
		{"429 with retry after", &RelayError{Status: 429, Code: "relay_rate_limited", RetryAfter: 3 * time.Second}, StateRelayUnreachable, false, 3 * time.Second},
		{"503 tunnel down", &RelayError{Status: 503, Code: "relay_tunnel_down"}, StateRelayUnreachable, false, 0},
		{"network failure", errors.New("dial tcp: refused"), StateRelayUnreachable, false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state, terminal, retryAfter := classifyFailure(tc.err, "relay", nil)
			if state != tc.want {
				t.Errorf("state = %q, want %q", state, tc.want)
			}
			if terminal != tc.wantTerm {
				t.Errorf("terminal = %v, want %v", terminal, tc.wantTerm)
			}
			if retryAfter != tc.wantRetry {
				t.Errorf("retryAfter = %v, want %v", retryAfter, tc.wantRetry)
			}
		})
	}
}

// TestRelayDeniedIsTerminalState confirms the park is the documented one.
func TestRelayDeniedIsTerminalState(t *testing.T) {
	t.Parallel()
	if !StateRelayDenied.Terminal() {
		t.Error("relay_denied must be terminal")
	}
	if StateRelayUnreachable.Terminal() {
		t.Error("relay_unreachable must not be terminal")
	}
}

// TestRelayErrorFromARetryAfterHeader parses the seconds form.
func TestRelayErrorFromARetryAfterHeader(t *testing.T) {
	t.Parallel()
	if got := retryAfter("5"); got != 5*time.Second {
		t.Errorf("retryAfter(5) = %v", got)
	}
	if got := retryAfter(""); got != 0 {
		t.Errorf("retryAfter(empty) = %v", got)
	}
	if got := retryAfter("soon"); got != 0 {
		t.Errorf("retryAfter(soon) = %v, want 0 for an unparsable hint", got)
	}
}

// TestRelayTransportRequiresTheIntegrityBoundary keeps the pin mandatory.
func TestRelayTransportRequiresTheIntegrityBoundary(t *testing.T) {
	t.Parallel()

	_, err := NewRelayTransport(RelayTransportConfig{
		URL: "wss://relay.example.com", RelayID: "rly_ABCDEFGHIJKLMNOPQRSTUV",
		Tickets: TokenSourceFunc(func(context.Context) (string, error) { return "t", nil }),
	})
	if err == nil || !strings.Contains(err.Error(), "Pin") {
		t.Fatalf("NewRelayTransport without a pin = %v, want a pin error", err)
	}
	_, err = NewRelayTransport(RelayTransportConfig{
		URL: "wss://relay.example.com", RelayID: "rly_ABCDEFGHIJKLMNOPQRSTUV",
		Tickets: TokenSourceFunc(func(context.Context) (string, error) { return "t", nil }), Pin: pin32ForTest(),
	})
	if err != nil {
		t.Fatalf("NewRelayTransport: %v", err)
	}
}

func pin32ForTest() [32]byte {
	var pin [32]byte
	pin[0] = 1
	return pin
}
