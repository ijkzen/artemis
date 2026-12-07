package serverrelay_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// deviceTicket / pairTicket are the ticket values behind the grants the tests
// mint.
const (
	deviceTicket = "device-ticket-0123456789abcdef"
	pairTicket   = "pair-ticket-0123456789abcdef"
)

// TestLegRegistersCarriesTrafficAndPipesInnerTLS is the core shape: with a
// source device grant the leg registers control plus tunnel at the relay, and
// an inner pinned-TLS request from a client with the device ticket lands on
// the server's own listener.
func TestLegRegistersCarriesTrafficAndPipesInnerTLS(t *testing.T) {
	h := newHarness(t, nil)
	// The grant is in the source before the leg dials: the first hello
	// already carries it.
	h.addSourceGrant(deviceGrant(deviceTicket))
	h.startLeg()
	h.waitServing(deviceTicket)

	client := h.innerClient(t, deviceTicket)
	body := postInner(t, client, "/inner", "leg-payload")
	if body != `{"seen":"leg-payload"}` {
		t.Fatalf("inner response = %q", body)
	}
}

// TestLegPublishesAndRevokesGrantsLive: grants published while connected
// authorize streams at once. A revoked pair grant answers 401
// relay_ticket_used (the pair ticket is spent), a revoked device grant 403
// relay_grant_revoked — the codes the client state machine branches on.
func TestLegPublishesAndRevokesGrantsLive(t *testing.T) {
	h := newHarness(t, nil)
	h.addSourceGrant(deviceGrant(deviceTicket))
	h.startLeg()
	h.waitServing(deviceTicket)

	pair := pairGrant(pairTicket, time.Now().Add(time.Minute).UnixMilli())
	h.leg.Publish(pair)
	if accepted, status, code := h.tryConnect(pairTicket); !accepted {
		t.Fatalf("published pair grant refused: %d %s", status, code)
	}

	if ok := h.leg.Revoke(pair.ID, true); !ok {
		t.Fatal("Revoke of a published pair grant reported not found")
	}
	status, code := h.dialConnectRefused(t, pairTicket)
	if status != http.StatusUnauthorized || code != relayproto.CodeTicketUsed {
		t.Fatalf("revoked pair grant connect = %d %s, want 401 relay_ticket_used", status, code)
	}

	device := deviceGrant("device-ticket-fedcba9876543210")
	h.leg.Publish(device)
	if accepted, status, code := h.tryConnect("device-ticket-fedcba9876543210"); !accepted {
		t.Fatalf("published device grant refused: %d %s", status, code)
	}
	if ok := h.leg.Revoke(device.ID, true); !ok {
		t.Fatal("Revoke of a published device grant reported not found")
	}
	status, code = h.dialConnectRefused(t, "device-ticket-fedcba9876543210")
	if status != http.StatusForbidden || code != relayproto.CodeGrantRevoked {
		t.Fatalf("revoked device grant connect = %d %s, want 403 relay_grant_revoked", status, code)
	}
}

// TestLegReconnectsAndResyncsGrantsAfterRelayRestart is the acceptance
// behavior: the relay goes away and comes back; the leg reconnects on its
// schedule and hello re-registers both the source device grant and the pair
// grant the leg published while it was connected.
func TestLegReconnectsAndResyncsGrantsAfterRelayRestart(t *testing.T) {
	h := newHarness(t, nil)
	h.addSourceGrant(deviceGrant(deviceTicket))
	h.startLeg()
	h.waitServing(deviceTicket)

	pair := pairGrant(pairTicket, time.Now().Add(time.Minute).UnixMilli())
	h.leg.Publish(pair)

	// The relay restart: shutdown closes the legs (goaway plus close), and
	// readiness returns when the new deployment is up. The drain window is
	// bounded short: the goaway already told the leg to reconnect.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	h.relay.Shutdown(ctx)
	h.relay.SetReady(true)

	// The leg reconnects; hello re-syncs the authoritative list, which the
	// leg extends with the pair grant it still holds. Both tickets work.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, tunnels, _, _ := h.relay.Gauge(); tunnels == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the leg never re-registered after the relay restart")
		}
		time.Sleep(5 * time.Millisecond)
	}

	body := postInner(t, h.innerClient(t, deviceTicket), "/inner", "after-restart")
	if body != `{"seen":"after-restart"}` {
		t.Fatalf("device grant did not survive the restart: %q", body)
	}
	body = postInner(t, h.innerClient(t, pairTicket), "/inner", "pair-after-restart")
	if body != `{"seen":"pair-after-restart"}` {
		t.Fatalf("published pair grant was not re-synced: %q", body)
	}
}

// TestLegReplacesStaleRegistration: a duplicate registration (a second leg
// for the same relay ID) replaces the first, and the first's streams are
// refused afterward — the newest leg owns the server identity.
func TestLegReplacesStaleRegistration(t *testing.T) {
	h := newHarness(t, nil)
	h.addSourceGrant(deviceGrant(deviceTicket))
	h.startLeg()
	h.waitServing(deviceTicket)

	// A second leg for the same identity registers over the first.
	h.startLeg()
	h.waitServing(deviceTicket)
	// Serving requires exactly one tunnel: a replaced registration keeps the
	// count at one.
	_, tunnels, _, _ := h.relay.Gauge()
	if tunnels != 1 {
		t.Fatalf("tunnels = %d, want exactly the newest one", tunnels)
	}

	body := postInner(t, h.innerClient(t, deviceTicket), "/inner", "newest-leg")
	if body != `{"seen":"newest-leg"}` {
		t.Fatalf("the newest leg does not serve traffic: %q", body)
	}
}
