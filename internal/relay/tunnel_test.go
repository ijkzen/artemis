package relay

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/xtaci/smux"

	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// serverLeg is the test's stand-in for the Artemis server's relay client:
// one control connection plus one data tunnel accepting streams.
type serverLeg struct {
	hello *relayproto.HelloOK
	ws    *wsConn
	sess  *smux.Session
	// controlWS is the control connection; grant updates go through it.
	controlWS *wsConn
}

// dialServerLeg performs the control handshake and opens the data tunnel
// with exactly the smux settings hello_ok dictated, returning once the relay
// has registered the tunnel.
func dialServerLeg(t *testing.T, service *Service, serverURL string, token string, grants []relayproto.Grant) *serverLeg {
	return dialServerLegFor(t, service, serverURL, testRelayID, token, grants)
}

// dialServerLegFor is dialServerLeg for one named server.
func dialServerLegFor(t *testing.T, service *Service, serverURL, relayID, token string, grants []relayproto.Grant) *serverLeg {
	t.Helper()
	ws, resp, err := dialWebSocket(t, serverURL, relayproto.PathServer, controlHeadersFor(relayID, token), true)
	if err != nil {
		t.Fatalf("dial control: %v (resp %v)", err, resp)
	}
	t.Cleanup(ws.close)
	sendText(t, ws, helloMessageFor(relayID, grants))
	body := readText(t, ws, 2*time.Second)
	message, err := relayproto.Decode([]byte(body))
	if err != nil || message.HelloOK == nil {
		t.Fatalf("hello_ok: %v %s", err, body)
	}

	tunnelWS, resp, err := dialWebSocket(t, serverURL, relayproto.PathTunnel, controlHeadersFor(relayID, token), true)
	if err != nil {
		t.Fatalf("dial tunnel: %v (resp %v)", err, resp)
	}
	nc := websocket.NetConn(context.Background(), tunnelWS.conn, websocket.MessageBinary)
	settings := message.HelloOK.Smux
	sess, err := smux.Server(nc, &smux.Config{
		Version:           settings.Version,
		KeepAliveInterval: time.Duration(settings.KeepAliveIntervalMS) * time.Millisecond,
		KeepAliveTimeout:  time.Duration(settings.KeepAliveTimeoutMS) * time.Millisecond,
		MaxFrameSize:      settings.MaxFrameSize,
		MaxReceiveBuffer:  settings.MaxReceiveBuffer,
		MaxStreamBuffer:   settings.MaxStreamBuffer,
	})
	if err != nil {
		t.Fatalf("smux server: %v", err)
	}
	// The relay registers the tunnel after the WebSocket handshake replies
	// 101. Wait for that registration before returning so a caller's connect
	// cannot race the handler to a 503 tunnel-down refusal.
	deadline := time.Now().Add(5 * time.Second)
	for {
		service.mu.Lock()
		state := service.registered[relayID]
		registered := state != nil && state.tunnel != nil
		service.mu.Unlock()
		if registered {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the data tunnel never registered")
		}
		time.Sleep(2 * time.Millisecond)
	}
	return &serverLeg{hello: message.HelloOK, ws: tunnelWS, sess: sess, controlWS: ws}
}

// acceptStream waits for one relay-opened stream.
func (l *serverLeg) acceptStream(timeout time.Duration) (*smux.Stream, error) {
	type result struct {
		stream *smux.Stream
		err    error
	}
	done := make(chan result, 1)
	go func() {
		stream, err := l.sess.AcceptStream()
		done <- result{stream, err}
	}()
	select {
	case r := <-done:
		return r.stream, r.err
	case <-time.After(timeout):
		return nil, errStatic("test: no stream arrived")
	}
}

func TestConnectCarriesStream(t *testing.T) {
	service, server := newTestService(t, nil)
	leg := dialServerLeg(t, service, server.URL, testToken, []relayproto.Grant{
		grantWith(deviceTicket, relayproto.PurposeDevice, 0, 16),
	})

	ws, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
	if err != nil {
		t.Fatalf("dial connect: %v (resp %v)", err, resp)
	}
	defer ws.close()

	stream, err := leg.acceptStream(2 * time.Second)
	if err != nil {
		t.Fatalf("the relay did not open a stream: %v", err)
	}
	// The relay already sent nothing; write from the client and read it on
	// the stream, then answer back.
	payload := "inner-tls-hello"
	if err := ws.writeBinary(context.Background(), []byte(payload)); err != nil {
		t.Fatalf("client write: %v", err)
	}
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(stream, got); err != nil {
		t.Fatalf("stream read: %v", err)
	}
	if string(got) != payload {
		t.Fatalf("stream got %q, want %q", got, payload)
	}
	if _, err := stream.Write([]byte(payload + "-back")); err != nil {
		t.Fatalf("stream write: %v", err)
	}
	back := payload + "-back"
	readCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	kind, data, err := ws.conn.Read(readCtx)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if kind != websocket.MessageBinary || string(data) != back {
		t.Fatalf("client got %q (%v), want %q", data, kind, back)
	}
}

func TestConnectTunnelDown(t *testing.T) {
	_, server := newTestService(t, nil)
	// Control up, tunnel absent.
	ws, _, err := dialWebSocket(t, server.URL, relayproto.PathServer, controlHeaders(testToken), true)
	if err != nil {
		t.Fatalf("dial control: %v", err)
	}
	defer ws.close()
	sendText(t, ws, helloMessage([]relayproto.Grant{grantWith(deviceTicket, relayproto.PurposeDevice, 0, 16)}))
	readText(t, ws, 2*time.Second)

	wsConn, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
	if err == nil {
		wsConn.close()
		t.Fatal("connect without a tunnel must be refused")
	}
	assertConnectRefused(t, resp, err, 503, relayproto.CodeTunnelDown)
}

func TestConnectUnknownServer(t *testing.T) {
	_, server := newTestService(t, nil)
	wsConn, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, "rly_ZYXWVUTSRQPONMLKJIHGFEDCBA"), true)
	if err == nil {
		wsConn.close()
		t.Fatal("an unenrolled relay id must be 404")
	}
	assertConnectRefused(t, resp, err, 404, relayproto.CodeUnknownServer)
}

func TestConnectServerOffline(t *testing.T) {
	_, server := newTestService(t, nil)
	// Enrolled in the config but never registered.
	wsConn, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
	if err == nil {
		wsConn.close()
		t.Fatal("an offline server must be 503")
	}
	assertConnectRefused(t, resp, err, 503, relayproto.CodeServerOffline)
}

func TestConnectExpiredTicket(t *testing.T) {
	service, server := newTestService(t, nil)
	leg := dialServerLeg(t, service, server.URL, testToken, []relayproto.Grant{
		grantWith(deviceTicket, relayproto.PurposeDevice, 1, 16), // expired long ago
	})
	_ = leg
	wsConn, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
	if err == nil {
		wsConn.close()
		t.Fatal("an expired ticket must be 401")
	}
	assertConnectRefused(t, resp, err, 401, relayproto.CodeTicketExpired)
}

func TestConnectRevokedPairTicket(t *testing.T) {
	service, server := newTestService(t, nil)
	grant := grantWith(pairTicket, relayproto.PurposePair, 0, 8)
	leg := dialServerLeg(t, service, server.URL, testToken, []relayproto.Grant{grant})
	_ = leg

	// The server revokes the pair grant with closeStreams false, as the
	// successful claim does; new connects answer 401 relay_ticket_used.
	revoke, _ := relayproto.Encode(&relayproto.GrantRevoke{GrantID: grant.ID})
	sendText(t, leg.controlWS, string(revoke))
	readText(t, leg.controlWS, 2*time.Second) // grant.ack

	wsConn, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(pairTicket, testRelayID), true)
	if err == nil {
		wsConn.close()
		t.Fatal("a used pair ticket must be 401")
	}
	assertConnectRefused(t, resp, err, 401, relayproto.CodeTicketUsed)
}

func TestConnectGrantCapacity(t *testing.T) {
	service, server := newTestService(t, nil)
	leg := dialServerLeg(t, service, server.URL, testToken, []relayproto.Grant{
		grantWith(deviceTicket, relayproto.PurposeDevice, 0, 1),
	})
	_ = leg

	first, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
	if err != nil {
		t.Fatalf("first connect: %v (resp %v)", err, resp)
	}
	defer first.close()
	if _, err := leg.acceptStream(2 * time.Second); err != nil {
		t.Fatalf("first stream: %v", err)
	}

	second, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
	if err == nil {
		second.close()
		t.Fatal("a second stream over the grant's limit must be 503")
	}
	assertConnectRefused(t, resp, err, 503, relayproto.CodeCapacity)
}

func TestConnectRateLimited(t *testing.T) {
	_, server := newTestService(t, func(cfg *Config) {
		cfg.Limits.ConnectBurst = 1
	})
	// The rate limit sits before the credentials: two attempts from one IP
	// exceed a burst of one, and the second answers 429 with Retry-After.
	first, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
	if err == nil {
		first.close()
	} else if resp.StatusCode != 404 && resp.StatusCode != 503 && resp.StatusCode != 429 {
		t.Fatalf("first attempt: %d %s", resp.StatusCode, errorText(resp, err))
	}
	_, resp, err = dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
	if err == nil {
		t.Fatal("the second attempt must be rate limited")
	}
	assertConnectRefused(t, resp, err, 429, relayproto.CodeRateLimited)
	if got := resp.Header.Get("Retry-After"); got == "" {
		t.Fatal("a 429 must carry Retry-After")
	}
}

func TestConnectOriginAndVersionRefused(t *testing.T) {
	_, server := newTestService(t, nil)
	header := connectHeaders(deviceTicket, testRelayID)
	header.Set("Origin", "https://evil.example")
	wsConn, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, header, true)
	if err == nil {
		wsConn.close()
		t.Fatal("a browser origin must be refused on connect")
	}
	// The refusal carries its own code: the refused request has no ticket,
	// so the grant-revoked semantics must not be implied.
	assertConnectRefused(t, resp, err, 403, relayproto.CodeOriginRefused)

	header = connectHeaders(deviceTicket, testRelayID)
	header.Set(relayproto.HeaderVersion, "9")
	wsConn, resp, err = dialWebSocket(t, server.URL, relayproto.PathConnect, header, true)
	if err == nil {
		wsConn.close()
		t.Fatal("a future major must be refused")
	}
	assertConnectRefused(t, resp, err, 426, relayproto.CodeVersionUnsupported)
}

func TestTunnelDuplicateReplacesOld(t *testing.T) {
	service, server := newTestService(t, nil)
	leg := dialServerLeg(t, service, server.URL, testToken, []relayproto.Grant{
		grantWith(deviceTicket, relayproto.PurposeDevice, 0, 16),
	})

	// A second tunnel replaces the first; the first session dies.
	secondWS, resp, err := dialWebSocket(t, server.URL, relayproto.PathTunnel, controlHeaders(testToken), true)
	if err != nil {
		t.Fatalf("dial tunnel again: %v (resp %v)", err, resp)
	}
	defer secondWS.close()
	nc := websocket.NetConn(context.Background(), secondWS.conn, websocket.MessageBinary)
	if _, err := smux.Server(nc, &smux.Config{
		Version:           leg.hello.Smux.Version,
		KeepAliveInterval: time.Duration(leg.hello.Smux.KeepAliveIntervalMS) * time.Millisecond,
		KeepAliveTimeout:  time.Duration(leg.hello.Smux.KeepAliveTimeoutMS) * time.Millisecond,
		MaxFrameSize:      leg.hello.Smux.MaxFrameSize,
		MaxReceiveBuffer:  leg.hello.Smux.MaxReceiveBuffer,
		MaxStreamBuffer:   leg.hello.Smux.MaxStreamBuffer,
	}); err != nil {
		t.Fatalf("second smux server: %v", err)
	}

	// The replaced session's accept loop ends.
	deadline := time.After(3 * time.Second)
	for {
		_, err := leg.sess.AcceptStream()
		if err != nil {
			return // replaced: the old session died
		}
		select {
		case <-deadline:
			t.Fatal("the replaced tunnel survived its replacement")
		default:
		}
	}
}

// TestTunnelDuplicateSendsCloseCode observes the wire: a duplicate tunnel
// must close the old one with 1012 server_replaced (RLY-4). The first tunnel
// is dialed without the harness's smux session — smux.Client on the relay
// side needs no peer handshake — so the raw close frame stays readable.
func TestTunnelDuplicateSendsCloseCode(t *testing.T) {
	service, server := newTestService(t, nil)
	first, _, err := dialWebSocket(t, server.URL, relayproto.PathTunnel, controlHeaders(testToken), true)
	if err != nil {
		t.Fatalf("dial tunnel: %v", err)
	}
	defer first.close()

	// The replacement only closes what it sees: wait for the first tunnel
	// to be registered before dialing the second.
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, tunnels, _, _ := service.liveGauges()
		if tunnels == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the first tunnel never registered")
		}
		time.Sleep(2 * time.Millisecond)
	}

	second, _, err := dialWebSocket(t, server.URL, relayproto.PathTunnel, controlHeaders(testToken), true)
	if err != nil {
		t.Fatalf("dial tunnel again: %v", err)
	}
	defer second.close()

	code, reason, err := first.awaitClose(3 * time.Second)
	if err != nil {
		t.Fatalf("await close on the replaced tunnel: %v", err)
	}
	if code != 1012 || reason != "server_replaced" {
		t.Fatalf("replaced tunnel closed %d %q, want 1012 server_replaced", code, reason)
	}
}

func TestGrantRevokeClosesStreams(t *testing.T) {
	service, server := newTestService(t, nil)
	grant := grantWith(deviceTicket, relayproto.PurposeDevice, 0, 16)
	leg := dialServerLeg(t, service, server.URL, testToken, []relayproto.Grant{grant})

	ws, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
	if err != nil {
		t.Fatalf("dial connect: %v (resp %v)", err, resp)
	}
	stream, err := leg.acceptStream(2 * time.Second)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	_ = stream
	// The connect handler admits the stream after replying 101; wait until
	// the relay tracks it so the revoke below has a stream to close. The
	// stream counter counts the reservation, and the pending slot clears
	// only once the stream is registered for revocation, so both must hold.
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, _, streams, pending := service.liveGauges()
		if streams == 1 && pending == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the connect stream never registered")
		}
		time.Sleep(2 * time.Millisecond)
	}

	// Device deletion revokes with closeStreams: the stream dies.
	revoke, _ := relayproto.Encode(&relayproto.GrantRevoke{GrantID: grant.ID, CloseStreams: true})
	sendText(t, leg.controlWS, string(revoke))
	readText(t, leg.controlWS, 2*time.Second)

	// The stream must go away. Closing the smux stream also tears the
	// WebSocket down, but the two racing each other is legitimate: the relay
	// may deliver a close frame or the socket may already be gone, and the
	// same effect reaches the client either way. Both outcomes prove the
	// stream died; only a stream that stays open is a failure. The deadline
	// is CI-grade: a race build on a loaded runner can trail the close past
	// three seconds, and a slow close is not the failure this pins.
	code, reason, err := ws.awaitClose(10 * time.Second)
	if err != nil {
		if isTransportGone(err) {
			return
		}
		t.Fatalf("the revoked grant's stream must be closed: %v", err)
	}
	if code != 1011 && code != 1000 {
		t.Fatalf("revoked stream closed %d %q, want 1011 or 1000", code, reason)
	}
}

// isTransportGone reports whether a read failed because the connection was
// torn down rather than because it was still open and healthy.
func isTransportGone(err error) bool {
	return errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, net.ErrClosed) ||
		strings.Contains(err.Error(), "use of closed network connection") ||
		strings.Contains(err.Error(), "failed to read frame header")
}

func TestMetrics(t *testing.T) {
	service, server := newTestService(t, nil)
	// The metrics endpoint lives on its own listener, exactly as the command
	// serves it.
	metrics := httptest.NewServer(service.MetricsHandler())
	t.Cleanup(metrics.Close)
	leg := dialServerLeg(t, service, server.URL, testToken, []relayproto.Grant{
		grantWith(deviceTicket, relayproto.PurposeDevice, 0, 16),
	})
	ws, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
	if err != nil {
		t.Fatalf("dial connect: %v (resp %v)", err, resp)
	}
	defer ws.close()
	stream, err := leg.acceptStream(2 * time.Second)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	payload := []byte("metrics-bytes")
	if err := ws.writeBinary(context.Background(), payload); err != nil {
		t.Fatalf("client write: %v", err)
	}
	got := make([]byte, len(payload))
	readCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = stream.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := stream.Read(got); err != nil {
		t.Fatalf("stream read: %v", err)
	}
	_ = readCtx

	// The byte counter lands just after the relay's forwarding write
	// returns, which can trail the server leg's read: poll the exposition
	// until the copied bytes are counted, then assert the full snapshot.
	copied := `relay_bytes_total{direction="client_to_server"} ` + strconv.Itoa(len(payload))
	deadline := time.Now().Add(5 * time.Second)
	var body string
	for {
		resp2, err := metrics.Client().Get(metrics.URL + relayproto.PathMetrics)
		if err != nil {
			t.Fatalf("metrics: %v", err)
		}
		body = errorText(resp2, err)
		if strings.Contains(body, copied) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("metrics never counted the %d copied bytes in:\n%s", len(payload), body)
		}
		time.Sleep(5 * time.Millisecond)
	}
	for _, want := range []string{
		"relay_connected_servers 1",
		"relay_data_tunnels_up 1",
		"relay_active_streams 1",
		"relay_streams_opened_total 1",
		"relay_bytes_total{direction=\"client_to_server\"} " + strconv.Itoa(len(payload)),
		"relay_connect_results_total{result=\"ok\"} 1",
		"relay_connect_duration_seconds_count 1",
		"# TYPE relay_connect_duration_seconds histogram",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics missing %q in:\n%s", want, body)
		}
	}
}

func TestConnectConfiguredGrantCap(t *testing.T) {
	// The configured per-grant limit binds even when the server declares a
	// bigger one: a forged or oversized maxStreams cannot widen authority.
	service, server := newTestService(t, func(cfg *Config) {
		cfg.Limits.MaxStreamsPerGrant = 2
	})
	leg := dialServerLeg(t, service, server.URL, testToken, []relayproto.Grant{
		grantWith(deviceTicket, relayproto.PurposeDevice, 0, 16),
	})

	var clients []*wsConn
	for i := range 2 {
		ws, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
		if err != nil {
			t.Fatalf("connect %d: %v (resp %v)", i+1, err, resp)
		}
		if _, err := leg.acceptStream(2 * time.Second); err != nil {
			t.Fatalf("connect %d stream: %v", i+1, err)
		}
		clients = append(clients, ws)
	}
	third, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
	if err == nil {
		third.close()
		t.Fatal("the third stream must hit the configured per-grant cap")
	}
	assertConnectRefused(t, resp, err, 503, relayproto.CodeCapacity)
	for _, ws := range clients {
		ws.close()
	}
}

func TestGrantCountCarriesAcrossHello(t *testing.T) {
	service, server := newTestService(t, nil)
	grant := grantWith(deviceTicket, relayproto.PurposeDevice, 0, 1)
	leg := dialServerLeg(t, service, server.URL, testToken, []relayproto.Grant{grant})

	first, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
	if err != nil {
		t.Fatalf("first connect: %v (resp %v)", err, resp)
	}
	stream, err := leg.acceptStream(2 * time.Second)
	if err != nil {
		t.Fatalf("first stream: %v", err)
	}

	// A reconnection replays the same grant ID in a fresh hello; the open
	// stream still counts against the new object.
	sendText(t, leg.controlWS, helloMessage([]relayproto.Grant{grant}))
	expectHelloOK(t, readText(t, leg.controlWS, 2*time.Second))
	second, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
	if err == nil {
		second.close()
		t.Fatal("the second stream must be refused while the first is open")
	}
	assertConnectRefused(t, resp, err, 503, relayproto.CodeCapacity)

	// The first leg ends and releases its slot against the new object. The
	// release happens in the copy loop's defer, asynchronously from this
	// test's close; the third dial must wait for that sync point or it can
	// race ahead of the release and be refused with 503 relay_capacity.
	first.close()
	if err := stream.Close(); err != nil {
		t.Fatalf("close the leg's stream: %v", err)
	}
	waitStreamsIdle(t, service, 0)
	third, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
	if err != nil {
		t.Fatalf("a fresh connect must succeed after release: %v (resp %v: %s)", err, resp, errorText(resp, err))
	}
	third.close()
}
