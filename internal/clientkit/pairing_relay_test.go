package clientkit_test

import (
	"testing"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/tlsutil"
	"github.com/ijkzen/artemis/protocol"
)

// The relay payload's ride: the probe and claim travel through the relay
// transport — the pairing code is its ticket — to the relay's https base,
// while a direct payload keeps the pinned client to the payload's endpoint.
func TestPairRideRoutesThePayload(t *testing.T) {
	t.Parallel()

	identity, err := tlsutil.LoadOrCreate(t.TempDir(), []string{"127.0.0.1"})
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	pin := protocol.FingerprintCert(identity.Certificate.Certificate[0])

	direct := clientkit.PairingPayload{
		Version:       clientkit.PairLinkVersion,
		Endpoint:      "https://127.0.0.1:8443",
		Code:          claimTestCode,
		Fingerprint:   identity.Fingerprint(),
		ProtocolMajor: 1,
	}
	transport, base, err := clientkit.PairRide(direct, pin)
	if err != nil {
		t.Fatalf("PairRide: %v", err)
	}
	if transport != nil {
		t.Errorf("a direct payload built a transport: %T", transport)
	}
	if base != "https://127.0.0.1:8443" {
		t.Errorf("direct base = %q", base)
	}

	relay := clientkit.PairingPayload{
		Version:       clientkit.PairLinkVersion,
		Endpoint:      "https://192.168.1.10:8443",
		Code:          claimTestCode,
		Fingerprint:   identity.Fingerprint(),
		ProtocolMajor: 1,
		RelayURL:      "wss://relay.example.com",
		RelayID:       "rly_ABCDEFGHIJKLMNOPQRSTUV",
	}
	transport, base, err = clientkit.PairRide(relay, pin)
	if err != nil {
		t.Fatalf("PairRide: %v", err)
	}
	if transport == nil {
		t.Fatalf("a relay payload rode no relay transport")
	}
	if base != "https://relay.example.com" {
		t.Errorf("relay base = %q, want the relay's https base", base)
	}
}
