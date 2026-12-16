package relay

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xtaci/smux"

	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// The ST-48 mapping for the abuse limits: the per-server and global stream
// caps, the pending-connect cap, the 10 s handshake timeout, and the
// no-progress close. The grant's own limit is covered by
// TestConnectGrantCapacity and TestConnectConfiguredGrantCap.

// secondServer enrolls a second server profile so a refusal can be shown to
// belong to one limit rather than to the relay being busy.
const (
	testRelayID2  = "rly_ZYXWVUTSRQPONMLKJIHGFE"
	deviceTicketB = "device-ticket-fedcba9876543210fedcba"
)

func enrollSecondServer(cfg *Config) {
	cfg.Servers = append(cfg.Servers, ServerEntry{
		RelayID: testRelayID2, Name: "home-linux", TokenHash: hashOf(testToken2),
	})
}

func TestConnectPerServerCap(t *testing.T) {
	service, server := newTestService(t, func(cfg *Config) {
		enrollSecondServer(cfg)
		cfg.Limits.MaxStreamsPerServer = 2
	})
	legA := dialServerLeg(t, service, server.URL, testToken, []relayproto.Grant{
		grantWith(deviceTicket, relayproto.PurposeDevice, 0, 16),
	})
	legB := dialServerLegFor(t, service, server.URL, testRelayID2, testToken2, []relayproto.Grant{
		grantWith(deviceTicketB, relayproto.PurposeDevice, 0, 16),
	})

	var open []*wsConn
	defer func() {
		for _, ws := range open {
			ws.close()
		}
	}()
	for i := range 2 {
		ws, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
		if err != nil {
			t.Fatalf("server A connect %d: %v (resp %v)", i+1, err, resp)
		}
		if _, err := legA.acceptStream(2 * time.Second); err != nil {
			t.Fatalf("server A stream %d: %v", i+1, err)
		}
		open = append(open, ws)
	}

	// The third connect on A hits A's per-server cap of two: the grant's own
	// declared limit is 16 and the global counter is 2 of 512.
	third, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
	if err == nil {
		third.close()
		t.Fatal("the third stream on one server must hit the per-server cap")
	}
	assertConnectRefused(t, resp, err, 503, relayproto.CodeCapacity)

	// The refusal was per-server, not global: server B still gets in.
	wsB, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicketB, testRelayID2), true)
	if err != nil {
		t.Fatalf("server B must still have room: %v (resp %v: %s)", err, resp, errorText(resp, err))
	}
	if _, err := legB.acceptStream(2 * time.Second); err != nil {
		t.Fatalf("server B stream: %v", err)
	}
	open = append(open, wsB)
}

func TestConnectGlobalCap(t *testing.T) {
	service, server := newTestService(t, func(cfg *Config) {
		enrollSecondServer(cfg)
		// The validation keeps every limit at least as wide as the next
		// tighter one, so the global cap carries both local caps with it.
		cfg.Limits.MaxStreams = 2
		cfg.Limits.MaxStreamsPerServer = 2
		cfg.Limits.MaxStreamsPerGrant = 2
	})
	legA := dialServerLeg(t, service, server.URL, testToken, []relayproto.Grant{
		grantWith(deviceTicket, relayproto.PurposeDevice, 0, 16),
	})
	_ = legA
	dialServerLegFor(t, service, server.URL, testRelayID2, testToken2, []relayproto.Grant{
		grantWith(deviceTicketB, relayproto.PurposeDevice, 0, 16),
	})

	var open []*wsConn
	defer func() {
		for _, ws := range open {
			ws.close()
		}
	}()
	for i := range 2 {
		ws, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
		if err != nil {
			t.Fatalf("server A connect %d: %v (resp %v)", i+1, err, resp)
		}
		if _, err := legA.acceptStream(2 * time.Second); err != nil {
			t.Fatalf("server A stream %d: %v", i+1, err)
		}
		open = append(open, ws)
	}

	// The global counter is full. Server B has zero streams, so its refusal
	// can only be the global cap.
	wsB, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicketB, testRelayID2), true)
	if err == nil {
		wsB.close()
		t.Fatal("the connect over the global cap must be refused")
	}
	assertConnectRefused(t, resp, err, 503, relayproto.CodeCapacity)
}

// TestConnectPendingCap drives the pending-connect cap over the wire. The
// server's data tunnel is attached but its session write blocks on a
// never-drained pipe, so every in-flight connect holds its pending slot
// while the third connect must be refused with the pending capacity.
func TestConnectPendingCap(t *testing.T) {
	service, server := newTestService(t, func(cfg *Config) {
		cfg.Limits.MaxPendingConnects = 2
	})
	relayEnd, peerEnd := net.Pipe()
	sess, err := smux.Client(relayEnd, service.smuxConfig())
	if err != nil {
		t.Fatalf("smux client over the blocked pipe: %v", err)
	}
	tunnel := &tunnelConn{service: service, relayID: testRelayID, sess: sess}
	t.Cleanup(func() {
		// Close the un-drained pipe end first: it unblocks the session's
		// write loop so the shutdown finishes.
		_ = peerEnd.Close()
		_ = relayEnd.Close()
		_ = sess.Close()
	})

	// A registered server with one grant and the blocked tunnel, exactly as
	// a control connection would have left the state. The control stub only
	// has to be non-nil: reserve checks it and this test never drives it.
	wg := grantWith(deviceTicket, relayproto.PurposeDevice, 0, 16)
	g := &grant{
		id: wg.ID, hash: wg.Hash, purpose: wg.Purpose,
		expiresAt: wg.ExpiresAtMS, maxStreams: wg.MaxStreams,
	}
	service.mu.Lock()
	service.registered[testRelayID] = &serverState{
		relayID: testRelayID, helloDone: true, tunnel: tunnel,
		control: &controlConn{service: service, relayID: testRelayID},
		grants:  map[string]*grant{g.id: g},
	}
	service.byHash[wg.Hash] = &grantRef{relayID: testRelayID, grantID: g.id}
	service.mu.Unlock()
	t.Cleanup(func() {
		service.mu.Lock()
		delete(service.registered, testRelayID)
		delete(service.byHash, wg.Hash)
		service.mu.Unlock()
	})

	type dialResult struct {
		resp *http.Response
		err  error
	}
	held := make(chan dialResult, 2)
	for range 2 {
		go func() {
			ws, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
			if err == nil {
				ws.close()
			}
			held <- dialResult{resp: resp, err: err}
		}()
	}
	waitPending(t, service, 2)

	// The pending counter is at its cap of two: a third connect is refused,
	// and the refusal names the pending cap, not the stream cap.
	proberWS, proberResp, proberErr := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
	if proberErr == nil {
		proberWS.close()
		t.Fatal("the connect over the pending cap must be refused")
	}
	if proberResp == nil || proberResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("the pending-cap refusal must be 503: %v (%v)", proberErr, proberResp)
	}
	body := errorText(proberResp, proberErr)
	envelope, decodeErr := relayproto.DecodeError([]byte(body))
	if decodeErr != nil || envelope.Code != relayproto.CodeCapacity {
		t.Fatalf("the pending-cap refusal must carry %s: %q (%v)", relayproto.CodeCapacity, body, decodeErr)
	}
	if !strings.Contains(envelope.Message, "pending connect capacity") {
		t.Fatalf("the refusal must name the pending cap: %q", envelope.Message)
	}

	// Closing the pipe ends every held connect by the failed stream open,
	// which answers the documented 503 relay_tunnel_down.
	_ = peerEnd.Close()
	for range 2 {
		result := <-held
		if result.err == nil || result.resp == nil || result.resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("a held connect must end by the refused stream open: %v (%v)", result.err, result.resp)
		}
		if heldBody := errorText(result.resp, result.err); !strings.Contains(heldBody, relayproto.CodeTunnelDown) {
			t.Fatalf("a held connect must answer %s: %q", relayproto.CodeTunnelDown, heldBody)
		}
	}
}

// TestOpenStreamHandshakeTimeout bounds one stream open by the configured
// handshake window: the session's SYN write blocks on a never-drained pipe,
// so only the window can end the open.
func TestOpenStreamHandshakeTimeout(t *testing.T) {
	service, _ := newTestService(t, nil)
	relayEnd, peerEnd := net.Pipe()
	sess, err := smux.Client(relayEnd, service.smuxConfig())
	if err != nil {
		t.Fatalf("smux client over the blocked pipe: %v", err)
	}
	t.Cleanup(func() {
		_ = peerEnd.Close()
		_ = relayEnd.Close()
		_ = sess.Close()
	})
	tunnel := &tunnelConn{service: service, relayID: testRelayID, sess: sess}

	const handshake = 300 * time.Millisecond
	start := time.Now()
	stream, err := tunnel.openStream(handshake)
	elapsed := time.Since(start)
	if err != errOpenTimeout {
		t.Fatalf("the open must end by the handshake timeout, got: %v (stream %v)", err, stream)
	}
	if elapsed < handshake-50*time.Millisecond {
		t.Fatalf("the open returned after %s, before its %s window", elapsed, handshake)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("the open took %s: the window was not honored", elapsed)
	}
}

// TestNoProgressClose tears a leg down when its one direction stalls: the
// client floods one oversized message and the server leg never reads its
// stream, so the relay's write into the smux stream stalls past the
// no-progress window. The teardown is counted with the timeout reason.
func TestNoProgressClose(t *testing.T) {
	service, server := newTestService(t, func(cfg *Config) {
		cfg.Limits.NoProgressTimeout = 200 * time.Millisecond
	})
	leg := dialServerLeg(t, service, server.URL, testToken, []relayproto.Grant{
		grantWith(deviceTicket, relayproto.PurposeDevice, 0, 16),
	})

	ws, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
	if err != nil {
		t.Fatalf("dial connect: %v (resp %v)", err, resp)
	}
	stream, err := leg.acceptStream(2 * time.Second)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	// Hold the accepted stream referenced to the end: smux closes a stream
	// whose wrapper is collected, which would end the stall from the peer's
	// side instead of the relay's window.
	defer func() { _ = stream.Close() }()

	// One oversized binary message is one byte chunk; the server leg never
	// drains its stream, so the relay's write stalls on the stream's window.
	payload := []byte(strings.Repeat("x", 400<<10))
	if err := ws.writeBinary(context.Background(), payload); err != nil {
		t.Fatalf("client write: %v", err)
	}
	if _, _, err := ws.awaitClose(3 * time.Second); errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("the stalled leg was never torn down")
	}

	waitStreamsIdle(t, service, 0)
	metrics := httptest.NewServer(service.MetricsHandler())
	t.Cleanup(metrics.Close)
	scrape, err := metrics.Client().Get(metrics.URL + relayproto.PathMetrics)
	if err != nil {
		t.Fatalf("metrics: %v", err)
	}
	if body := errorText(scrape, err); !strings.Contains(body, `relay_streams_closed_total{reason="timeout"} 1`) {
		t.Fatalf("the no-progress close must be counted with the timeout reason:\n%s", body)
	}
}
