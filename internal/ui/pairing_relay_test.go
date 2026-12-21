package ui

import (
	"testing"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
)

// The pairing a claim stores follows the payload's link kind: a direct
// payload stores the server's endpoint, a relay payload the relay's
// connection path with the relay ID and the long-lived ticket beside the
// device token.
func TestPairedSpecFollowsThePayloadsLinkKind(t *testing.T) {
	t.Parallel()

	fingerprint := "sha256:0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"
	claim := clientkit.PairClaim{
		DeviceName:   "Studio",
		DeviceID:     "dev_0192f3a0-7b1c-7d2e-8f3a-123456789abc",
		Token:        "device-token",
		RelayTicket:  "relay-ticket-value",
		LinkEndpoint: "https://192.168.1.10:8443",
	}

	directPayload := clientkit.PairingPayload{
		Version:       clientkit.PairLinkVersion,
		Endpoint:      "https://192.168.1.10:8443",
		Code:          "0123456789abcdefghij0123456789abcdefghij012",
		Fingerprint:   fingerprint,
		ProtocolMajor: 1,
	}
	spec := pairedSpec(directPayload, claim)
	if spec.Link != clientcore.LinkDirect {
		t.Errorf("spec link = %v, want direct", spec.Link)
	}
	if spec.Endpoint != "https://192.168.1.10:8443" || spec.Pin != fingerprint ||
		spec.Token != "device-token" || spec.DeviceID != claim.DeviceID {
		t.Errorf("direct spec = %+v", spec)
	}
	if spec.RelayTicket != "" {
		t.Errorf("a direct pairing carries no relay ticket: %q", spec.RelayTicket)
	}

	relayPayload := clientkit.PairingPayload{
		Version:       clientkit.PairLinkVersion,
		Endpoint:      "https://192.168.1.10:8443",
		Code:          "0123456789abcdefghij0123456789abcdefghij012",
		Fingerprint:   fingerprint,
		ProtocolMajor: 1,
		RelayURL:      "wss://relay.example.com",
		RelayID:       "rly_ABCDEFGHIJKLMNOPQRSTUV",
	}
	spec = pairedSpec(relayPayload, claim)
	if spec.Link != clientcore.LinkRelay {
		t.Errorf("spec link = %v, want relay", spec.Link)
	}
	if spec.Endpoint != "wss://relay.example.com" || spec.RelayID != "rly_ABCDEFGHIJKLMNOPQRSTUV" ||
		spec.RelayTicket != "relay-ticket-value" {
		t.Errorf("relay spec = %+v", spec)
	}
}

// TestPairedSpecNamesTheServer proves the saved entry is named after the
// server the link names, falling back to the claiming device's name for a
// link that predates the server name.
func TestPairedSpecNamesTheServer(t *testing.T) {
	t.Parallel()

	fingerprint := "sha256:0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"
	claim := clientkit.PairClaim{DeviceName: "Phone", DeviceID: "dev_0192f3a0-7b1c-7d2e-8f3a-123456789abc"}
	payload := clientkit.PairingPayload{
		Version:       clientkit.PairLinkVersion,
		Endpoint:      "https://192.168.1.10:8443",
		Code:          "0123456789abcdefghij0123456789abcdefghij012",
		Fingerprint:   fingerprint,
		ProtocolMajor: 1,
		ServerName:    "build-box",
	}
	if spec := pairedSpec(payload, claim); spec.Name != "build-box" {
		t.Errorf("spec name = %q, want the server's own name", spec.Name)
	}
	payload.ServerName = ""
	if spec := pairedSpec(payload, claim); spec.Name != "Phone" {
		t.Errorf("spec name = %q, want the claiming device's name for an old link", spec.Name)
	}
}
