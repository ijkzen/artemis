package pairing_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/pairing"
	"github.com/ijkzen/artemis/internal/state"
	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// confirmingPairingSink wraps grantSink with an implementation of the
// optional confirmedGrantSink interface whose result the test controls.
type confirmingPairingSink struct {
	*grantSink
	mu        sync.Mutex
	confirmOK bool
	confirmed []relayproto.Grant
}

func (s *confirmingPairingSink) PublishConfirmed(_ context.Context, grant relayproto.Grant) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.confirmed = append(s.confirmed, grant)
	return s.confirmOK
}

// TestPairingUsesConfirmedPublishWhenAvailable protects the mint/claim
// contract with a real relay sink: Issue and Claim only return tickets once
// the relay acknowledged the grant. A failed confirmed publish returns
// ErrRelayUnavailable, never touches the legacy unconfirmed Publish, never
// persists or consumes a pairing code, and leaves the code redeemable when a
// later attempt succeeds.
func TestPairingUsesConfirmedPublishWhenAvailable(t *testing.T) {
	t.Parallel()
	base := &grantSink{}
	sink := &confirmingPairingSink{grantSink: base}
	store := openPairingStore(t)
	service := pairing.New(pairing.Options{
		Store:  store,
		Grants: sink,
	})
	ctx := context.Background()

	// Issue must fail cleanly when relay ack confirmation fails.
	sink.confirmOK = false
	_, err := service.Issue(ctx, "admin")
	if !errors.Is(err, pairing.ErrRelayUnavailable) {
		t.Fatalf("Issue with failed confirmation error = %v, want ErrRelayUnavailable", err)
	}
	base.mu.Lock()
	legacyPublishes := len(base.published)
	base.mu.Unlock()
	if legacyPublishes != 0 {
		t.Errorf("confirmed-capable sink fell back to legacy Publish %d times", legacyPublishes)
	}

	// With confirmation working, mint succeeds and goes through PublishConfirmed.
	sink.confirmOK = true
	issued, err := service.Issue(ctx, "admin")
	if err != nil {
		t.Fatalf("Issue after confirmation enabled: %v", err)
	}
	sink.mu.Lock()
	confirmedCount := len(sink.confirmed)
	sink.mu.Unlock()
	if confirmedCount != 2 {
		t.Errorf("PublishConfirmed calls = %d, want 2 (one failed issue, one good issue)", confirmedCount)
	}

	// Claim must also confirm its device grant before consuming the code:
	// failure leaves the code redeemable; success returns the confirmed grant.
	sink.confirmOK = false
	if _, err := service.Claim(ctx, issued.Code, "Phone", state.DeviceMetadata{}); !errors.Is(err, pairing.ErrRelayUnavailable) {
		t.Fatalf("Claim with failed device confirmation error = %v, want ErrRelayUnavailable", err)
	}
	sink.confirmOK = true
	claimed, err := service.Claim(ctx, issued.Code, "Phone", state.DeviceMetadata{})
	if err != nil {
		t.Fatalf("code was consumed by failed device confirmation (not redeemable on retry): %v", err)
	}
	if claimed.RelayTicket == "" {
		t.Fatal("claimed device ticket empty")
	}
	sink.mu.Lock()
	last := sink.confirmed[len(sink.confirmed)-1]
	sink.mu.Unlock()
	if last.Purpose != relayproto.PurposeDevice {
		t.Errorf("last confirmed grant purpose = %s, want device", last.Purpose)
	}
}
