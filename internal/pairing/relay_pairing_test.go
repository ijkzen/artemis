package pairing_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/pairing"
	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// grantSink records the grant lifecycle a relay pairing produces.
type grantSink struct {
	mu        sync.Mutex
	published []relayproto.Grant
	revoked   []revokeCall
}

type revokeCall struct {
	grantID      string
	closeStreams bool
}

func (s *grantSink) Publish(grant relayproto.Grant) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.published = append(s.published, grant)
	return true
}

func (s *grantSink) Revoke(grantID string, closeStreams bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revoked = append(s.revoked, revokeCall{grantID, closeStreams})
	return true
}

// ticketHashHex is the SHA-256 hex of a ticket's string form, the form the
// relay compares and the store keeps.
func ticketHashHex(ticket string) string {
	sum := sha256.Sum256([]byte(ticket))
	return hex.EncodeToString(sum[:])
}

// grantIDFor is the grant ID the server derives for one ticket.
func grantIDFor(ticket string) string {
	return relayproto.PrefixGrant + relayproto.EncodeHash(relayproto.TicketHash(ticket))[:22]
}

// newRelayService builds the service wired to a grant sink.
func newRelayService(t *testing.T) (*pairing.Service, *grantSink, *clock) {
	t.Helper()
	clk := &clock{t: time.Now().Truncate(time.Millisecond)}
	sink := &grantSink{}
	service := pairing.New(pairing.Options{
		Store:  openPairingStore(t),
		Logger: slog.New(slog.NewTextHandler(&discard{}, nil)),
		Now:    clk.Now,
		Grants: sink,
	})
	return service, sink, clk
}

// TestRelayPairingIssuePublishesPairGrant checks that minting a code with the
// relay wired publishes the pair grant behind it: the pairing code is the
// pair ticket, hashed, five minutes, eight streams.
func TestRelayPairingIssuePublishesPairGrant(t *testing.T) {
	t.Parallel()

	service, sink, clk := newRelayService(t)
	ctx := context.Background()

	issued, err := service.Issue(ctx, "")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if got := len(sink.published); got != 1 {
		t.Fatalf("published grants = %d, want the one pair grant", got)
	}
	grant := sink.published[0]
	if grant.ID != grantIDFor(issued.Code) {
		t.Errorf("pair grant id = %q, want the one derived from the code", grant.ID)
	}
	if grant.Hash != relayHashOf(issued.Code) {
		t.Errorf("pair grant hash = %v, want the code's hash", grant.Hash)
	}
	if grant.Purpose != relayproto.PurposePair {
		t.Errorf("pair grant purpose = %q", grant.Purpose)
	}
	if grant.MaxStreams != 8 {
		t.Errorf("pair grant streams = %d, want 8", grant.MaxStreams)
	}
	if got, want := grant.ExpiresAtMS, clk.t.UnixMilli()+int64(5*time.Minute/time.Millisecond); got != want {
		t.Errorf("pair grant expiry = %d, want the code's expiry %d", got, want)
	}
}

// TestRelayPairingClaimReturnsDeviceTicket checks that claiming over the
// relay returns the long-lived device ticket, stores only its hash, revokes
// the consumed pair grant without closing its streams, and registers the
// device grant.
func TestRelayPairingClaimReturnsDeviceTicket(t *testing.T) {
	t.Parallel()

	service, sink, _ := newRelayService(t)
	ctx := context.Background()

	issued, err := service.Issue(ctx, "")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	claimed, err := service.Claim(ctx, issued.Code, "Phone")
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if claimed.RelayTicket == "" || len(claimed.RelayTicket) != 43 {
		t.Fatalf("device relay ticket = %q, want 32 base64url bytes", claimed.RelayTicket)
	}
	if claimed.Device.RelayTicketHash != ticketHashHex(claimed.RelayTicket) {
		t.Errorf("device stores %q, want the ticket's hash", claimed.Device.RelayTicketHash)
	}
	if claimed.RelayGrant.Purpose != relayproto.PurposeDevice ||
		claimed.RelayGrant.MaxStreams != 16 ||
		claimed.RelayGrant.ExpiresAtMS != 0 {
		t.Errorf("device grant = %+v, want long-lived 16-stream device purpose", claimed.RelayGrant)
	}
	if claimed.RelayGrant.ID != grantIDFor(claimed.RelayTicket) {
		t.Errorf("device grant id = %q, want the one derived from the ticket", claimed.RelayGrant.ID)
	}

	// The pair grant is spent: revoked without closing streams (the claim
	// itself rode one), and the device grant is live.
	if len(sink.revoked) != 1 || sink.revoked[0].grantID != grantIDFor(issued.Code) || sink.revoked[0].closeStreams {
		t.Errorf("revocations = %+v, want the pair grant revoked, streams kept", sink.revoked)
	}
	found := false
	for _, grant := range sink.published {
		if grant.ID == claimed.RelayGrant.ID {
			found = true
		}
	}
	if !found {
		t.Error("the device grant was never published")
	}

	// Verification of the device token still works; the ticket only
	// authorizes transport.
	deviceID, err := service.VerifyToken(ctx, claimed.Token)
	if err != nil || deviceID != claimed.Device.ID {
		t.Errorf("VerifyToken = %q, %v; want %q", deviceID, err, claimed.Device.ID)
	}
}

// TestRelayPairingRevokeRevokesDeviceGrant checks that deleting a
// relay-paired device revokes its grant with its streams.
func TestRelayPairingRevokeRevokesDeviceGrant(t *testing.T) {
	t.Parallel()

	service, sink, _ := newRelayService(t)
	ctx := context.Background()

	issued, err := service.Issue(ctx, "")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	claimed, err := service.Claim(ctx, issued.Code, "Phone")
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	found, err := service.Revoke(ctx, claimed.Device.ID)
	if err != nil || !found {
		t.Fatalf("Revoke = %v, %v", found, err)
	}
	last := sink.revoked[len(sink.revoked)-1]
	if last.grantID != claimed.RelayGrant.ID || !last.closeStreams {
		t.Errorf("last revocation = %+v, want the device grant with streams closed", last)
	}
}

// TestDirectPairingPublishesNothing keeps the direct shape: no sink, no pair
// grant, no device ticket.
func TestDirectPairingPublishesNothing(t *testing.T) {
	t.Parallel()

	service, _ := newTestService(t, nil)
	ctx := context.Background()

	issued, err := service.Issue(ctx, "")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if issued.Code == "" {
		t.Fatal("Issue returned no code")
	}
	claimed, err := service.Claim(ctx, issued.Code, "Phone")
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if claimed.RelayTicket != "" || claimed.RelayGrant.ID != "" {
		t.Errorf("direct claim carried relay credentials: %+v", claimed)
	}
	if claimed.Device.RelayTicketHash != "" {
		t.Errorf("device row carries %q, want an empty relay ticket hash", claimed.Device.RelayTicketHash)
	}
}

// relayHashOf is the wire hash of a ticket.
func relayHashOf(ticket string) relayproto.Hash {
	return relayproto.TicketHash(ticket)
}
