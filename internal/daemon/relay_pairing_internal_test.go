package daemon

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/pairing"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// spyGrants records the grant lifecycle one relay pairing drove.
type spyGrants struct {
	mu        sync.Mutex
	published []relayproto.Grant
	revoked   []string
}

func (s *spyGrants) Publish(grant relayproto.Grant) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.published = append(s.published, grant)
	return true
}

func (s *spyGrants) Revoke(grantID string, closeStreams bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revoked = append(s.revoked, grantID)
	return true
}

func (s *spyGrants) publishedIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]string, len(s.published))
	for i, grant := range s.published {
		ids[i] = grant.ID
	}
	return ids
}

// newRelayPairingServer builds the pairing harness over a relay link: the
// handler offers the relay link and the service drives the spy sink.
func newRelayPairingServer(t *testing.T, relay bool) (*httptest.Server, *spyGrants) {
	t.Helper()
	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	sink := &spyGrants{}
	var grantSink pairing.GrantSink
	if relay {
		grantSink = sink
	}
	service := pairing.New(pairing.Options{Store: store, Grants: grantSink})
	options := []HandlerOption{WithPairing(service), WithEndpoint("https://127.0.0.1:8443")}
	if relay {
		link := &protocol.ServerLink{
			Kind:     protocol.ServerLinkKindRelay,
			Endpoint: parseURL("wss://relay.example.com"),
		}
		link.RelayId = protocol.NewOptString("rly_ABCDEFGHIJKLMNOPQRSTUV")
		options = append(options, WithRelayLink(link))
	}
	handler := NewHandler(store, protocol.Meta{
		ProtocolVersion:    protocol.ProtocolVersion,
		MinClientVersion:   protocol.MinClientVersion,
		EventSchemaVersion: protocol.EventSchemaVersion,
		Capabilities:       []string{},
		ServerVersion:      "test",
		Fingerprint:        internalTestFingerprint,
	}, nil, agent.New(store, agent.Options{}), nil, false, options...)
	generated, err := protocol.NewServer(handler)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(generated)
	t.Cleanup(ts.Close)
	return ts, sink
}

// TestRelayPairingOffersTheRelayLink is the wire shape of a relay pairing:
// the mint's typed link names the relay and carries no QR payload (its five
// fields cannot hold a relay address), the pair grant is registered at mint,
// and the claim returns the long-lived device ticket after spending the pair
// grant and registering the device grant.
func TestRelayPairingOffersTheRelayLink(t *testing.T) {
	ts, sink := newRelayPairingServer(t, true)

	status, grant := callPairing(t, ts, "POST", "/api/v1/pair", "")
	if status != http.StatusCreated {
		t.Fatalf("mint status = %d (%v), want 201", status, grant)
	}
	link, _ := grant["link"].(map[string]any)
	if link["kind"] != "relay" {
		t.Errorf("link.kind = %v, want relay", link["kind"])
	}
	if got := link["relayId"]; got != "rly_ABCDEFGHIJKLMNOPQRSTUV" {
		t.Errorf("link.relayId = %v, want the relay ID", got)
	}
	endpoint, _ := link["endpoint"].(string)
	if !strings.Contains(endpoint, "relay.example.com") {
		t.Errorf("link.endpoint = %q, want the relay URL", endpoint)
	}
	// The version 2 payload carries the relay's connection path, so the
	// joining device dials the relay with the code as its ticket.
	payload, _ := grant["pairLink"].(string)
	if !strings.Contains(payload, "relay=1") || !strings.Contains(payload, "relayID=rly_ABCDEFGHIJKLMNOPQRSTUV") ||
		!strings.Contains(payload, "relayURL=wss%3A%2F%2Frelay.example.com") {
		t.Errorf("pairLink = %q, want the relay fields", payload)
	}
	published := sink.publishedIDs()
	if len(published) != 1 || !strings.HasPrefix(published[0], "grt_") {
		t.Fatalf("published grants = %v, want the pair grant behind the code", published)
	}

	code, _ := grant["code"].(string)
	status, claim := callPairing(t, ts, "POST", "/api/v1/pair/claim",
		`{"code":"`+code+`","name":"Phone"}`)
	if status != http.StatusCreated {
		t.Fatalf("claim status = %d (%v), want 201", status, claim)
	}
	ticket, _ := claim["relayTicket"].(string)
	if len(ticket) != 43 || strings.ContainsAny(ticket, "+/=") {
		t.Errorf("relayTicket = %q, want 32 base64url bytes", ticket)
	}
	claimLink, _ := claim["link"].(map[string]any)
	if claimLink["kind"] != "relay" {
		t.Errorf("claim link.kind = %v, want relay", claimLink["kind"])
	}
	if len(sink.revoked) != 1 || sink.revoked[0] != published[0] {
		t.Errorf("revocations = %v, want the pair grant spent", sink.revoked)
	}
	if len(sink.published) != 2 {
		t.Errorf("published grants = %v, want the device grant added", sink.published)
	}
	deviceGrant := sink.published[1]
	if deviceGrant.Purpose != relayproto.PurposeDevice || deviceGrant.MaxStreams != pairing.DeviceGrantStreams {
		t.Errorf("device grant = %+v, want the 16-stream device purpose", deviceGrant)
	}
}

// TestDirectPairingKeepsDirectLink: without a relay link the mint offers the
// server's own endpoint, keeps the QR payload, and the claim returns no
// ticket.
func TestDirectPairingKeepsDirectLink(t *testing.T) {
	ts, sink := newRelayPairingServer(t, false)

	status, grant := callPairing(t, ts, "POST", "/api/v1/pair", "")
	if status != http.StatusCreated {
		t.Fatalf("mint status = %d (%v), want 201", status, grant)
	}
	link, _ := grant["link"].(map[string]any)
	if link["kind"] != "direct" {
		t.Errorf("link.kind = %v, want direct", link["kind"])
	}
	endpoint, _ := link["endpoint"].(string)
	if !strings.Contains(endpoint, "127.0.0.1:8443") {
		t.Errorf("link.endpoint = %q, want the server endpoint", endpoint)
	}
	if _, has := grant["pairLink"]; !has {
		t.Error("pairLink absent for a direct pairing")
	}
	code, _ := grant["code"].(string)
	status, claim := callPairing(t, ts, "POST", "/api/v1/pair/claim",
		`{"code":"`+code+`","name":"Phone"}`)
	if status != http.StatusCreated {
		t.Fatalf("claim status = %d (%v), want 201", status, claim)
	}
	if _, has := claim["relayTicket"]; has {
		t.Errorf("relayTicket = %v, want absent for a direct pairing", claim["relayTicket"])
	}
	if len(sink.published) != 0 || len(sink.revoked) != 0 {
		t.Errorf("a direct pairing drove grants: %+v", sink)
	}
}

// TestRelayPairingFlavorIsTheMintBody proves the mint's flavor choice: the
// explicit direct flavor forces the direct link with its payload even on a
// relay-configured server, the explicit relay flavor keeps the relay link
// without a payload, and the default keeps the configured relay pairing.
func TestRelayPairingFlavorIsTheMintBody(t *testing.T) {
	t.Parallel()

	ts, sink := newRelayPairingServer(t, true)

	// The default keeps the relay link, and its version 2 payload carries
	// the relay's connection path.
	status, grant := callPairing(t, ts, "POST", "/api/v1/pair", "")
	if status != http.StatusCreated {
		t.Fatalf("default mint status = %d (%v), want 201", status, grant)
	}
	link, _ := grant["link"].(map[string]any)
	if link["kind"] != "relay" {
		t.Errorf("default link = %v, want relay", link)
	}
	payload, _ := grant["pairLink"].(string)
	if !strings.Contains(payload, "relay=1") || !strings.Contains(payload, "relayID=rly_ABCDEFGHIJKLMNOPQRSTUV") ||
		!strings.Contains(payload, "relayURL=wss%3A%2F%2Frelay.example.com") {
		t.Errorf("relay payload = %q, want the relay fields", payload)
	}

	// The direct flavor forces the direct link and payload.
	status, grant = callPairing(t, ts, "POST", "/api/v1/pair", `{"link":"direct"}`)
	if status != http.StatusCreated {
		t.Fatalf("direct mint status = %d (%v), want 201", status, grant)
	}
	directLink, _ := grant["link"].(map[string]any)
	if directLink["kind"] != "direct" {
		t.Errorf("direct flavor link = %v, want direct", directLink)
	}
	if payload, _ := grant["pairLink"].(string); strings.Contains(payload, "relay=1") {
		t.Errorf("the direct flavor's payload = %q, want the direct fields", payload)
	}

	// The relay flavor keeps the relay shape and its payload.
	status, grant = callPairing(t, ts, "POST", "/api/v1/pair", `{"link":"relay"}`)
	if status != http.StatusCreated {
		t.Fatalf("relay mint status = %d (%v), want 201", status, grant)
	}
	if link, _ := grant["link"].(map[string]any); link["kind"] != "relay" {
		t.Errorf("relay flavor link = %v, want relay", link)
	}
	if payload, _ := grant["pairLink"].(string); !strings.Contains(payload, "relay=1") {
		t.Errorf("relay flavor payload = %q, want the relay fields", payload)
	}
	if len(sink.published) == 0 {
		t.Error("the relay flavors drove no pair grants")
	}
}
