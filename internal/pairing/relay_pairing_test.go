package pairing_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/pairing"
	"github.com/ijkzen/artemis/internal/state"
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
	claimed, err := service.Claim(ctx, issued.Code, "Phone", state.DeviceMetadata{})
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
	claimed, err := service.Claim(ctx, issued.Code, "Phone", state.DeviceMetadata{})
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
	claimed, err := service.Claim(ctx, issued.Code, "Phone", state.DeviceMetadata{})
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

// fullSink refuses every publish after the first refuseAfter, recording what
// it was asked to publish and revoke.
type fullSink struct {
	mu          sync.Mutex
	refuseAfter int
	published   []relayproto.Grant
	revoked     []string
}

func (s *fullSink) Publish(grant relayproto.Grant) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.published) >= s.refuseAfter {
		return false
	}
	s.published = append(s.published, grant)
	return true
}

func (s *fullSink) Revoke(grantID string, closeStreams bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revoked = append(s.revoked, grantID)
	return true
}

// TestRelayPairingBudgetRefusesPairGrantsPastTheRelayCap keeps the relay's
// per-server grant cap unreachable by construction: once the live pair
// grants would crowd out the device grants the relay must also hold, minting
// fails with the documented code limit instead of quietly registering a
// credential that cannot work.
func TestRelayPairingBudgetRefusesPairGrantsPastTheRelayCap(t *testing.T) {
	t.Parallel()

	clk := &clock{t: time.Now().Truncate(time.Millisecond)}
	sink := &grantSink{}
	store := openPairingStore(t)
	service := pairing.New(pairing.Options{
		Store:  store,
		Logger: slog.New(slog.NewTextHandler(&discard{}, nil)),
		Now:    clk.Now,
		Grants: sink,
		Limits: pairing.Limits{MaxOutstanding: 1000, MaxDevices: 4},
	})
	ctx := context.Background()

	budget := pairing.RelayMaxGrants - 4
	var last *pairing.Issued
	for i := 0; i < budget; i++ {
		issued, err := service.Issue(ctx, "minter")
		if err != nil {
			t.Fatalf("Issue %d: %v", i, err)
		}
		last = issued
	}
	if last == nil || last.Code == "" {
		t.Fatal("no code minted inside the budget")
	}
	if _, err := service.Issue(ctx, "minter"); !errors.Is(err, pairing.ErrCodeLimit) {
		t.Fatalf("mint past the relay grant cap = %v, want ErrCodeLimit", err)
	}
	// The refused mint left no code behind.
	outstanding, err := store.CountOutstandingCodes(ctx, "minter", clk.Now().UnixMilli())
	if err != nil {
		t.Fatalf("CountOutstandingCodes: %v", err)
	}
	if outstanding != budget {
		t.Errorf("outstanding codes = %d, want the %d accepted ones", outstanding, budget)
	}
}

// TestRelayPairingClaimFailsCleanlyWhenTheRelayIsFull: a claim whose device
// grant cannot be published fails before the code is consumed, so the code
// survives and the client may retry once the relay has room.
func TestRelayPairingClaimFailsCleanlyWhenTheRelayIsFull(t *testing.T) {
	t.Parallel()

	clk := &clock{t: time.Now().Truncate(time.Millisecond)}
	sink := &fullSink{refuseAfter: 1} // the pair grant publishes, the device grant cannot
	service := pairing.New(pairing.Options{
		Store:  openPairingStore(t),
		Logger: slog.New(slog.NewTextHandler(&discard{}, nil)),
		Now:    clk.Now,
		Grants: sink,
	})
	ctx := context.Background()

	issued, err := service.Issue(ctx, "")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if _, err := service.Claim(ctx, issued.Code, "Phone", state.DeviceMetadata{}); !errors.Is(err, pairing.ErrRelayUnavailable) {
		t.Fatalf("claim with a full relay = %v, want ErrRelayUnavailable", err)
	}
	// The code was not consumed: a claim that gets through later still works.
	sink.refuseAfter = 1000
	claimed, err := service.Claim(ctx, issued.Code, "Phone", state.DeviceMetadata{})
	if err != nil {
		t.Fatalf("claim after room opened: %v", err)
	}
	if claimed.RelayTicket == "" {
		t.Error("the retried claim returned no relay ticket")
	}
}

// TestRelayPairingRevokesTheDeviceGrantWhenTheClaimFails: a device grant
// published ahead of the store commit is revoked when the commit fails, so a
// failed claim leaves no orphan grant behind.
func TestRelayPairingRevokesTheDeviceGrantWhenTheClaimFails(t *testing.T) {
	t.Parallel()

	clk := &clock{t: time.Now().Truncate(time.Millisecond)}
	sink := &grantSink{}
	service := pairing.New(pairing.Options{
		Store:  openPairingStore(t),
		Logger: slog.New(slog.NewTextHandler(&discard{}, nil)),
		Now:    clk.Now,
		Grants: sink,
	})
	ctx := context.Background()

	issued, err := service.Issue(ctx, "")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	// Past the code's expiry the store claim fails after the device grant
	// was published.
	clk.Set(clk.t.Add(5*time.Minute + time.Millisecond))
	if _, err := service.Claim(ctx, issued.Code, "Phone", state.DeviceMetadata{}); !errors.Is(err, pairing.ErrCodeExpired) {
		t.Fatalf("expired claim = %v, want ErrCodeExpired", err)
	}
	if len(sink.revoked) != 1 {
		t.Fatalf("revocations = %v, want the orphan device grant revoked", sink.revoked)
	}
	for _, grant := range sink.published {
		if grant.ID != sink.revoked[0].grantID {
			continue
		}
		if grant.Purpose != relayproto.PurposeDevice {
			t.Errorf("revoked grant = %+v, want the device grant", grant)
		}
	}
}
