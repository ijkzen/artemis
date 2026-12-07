package relay

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// relayID and token of the single enrolled test server.
const (
	testRelayID = "rly_ABCDEFGHIJKLMNOPQRSTUV"
	testToken   = "server-token-0123456789abcdef"
	testToken2  = "server-token-fedcba9876543210"
)

// pairTicket / deviceTicket are the ticket values behind the two grants the
// tests mint.
const (
	deviceTicket = "device-ticket-0123456789abcdef"
	pairTicket   = "pair-ticket-0123456789abcdef"
)

func hashOf(ticket string) [32]byte {
	return sha256.Sum256([]byte(ticket))
}

// newTestService builds a service over a plain httptest server. The config
// carries the two grants the tests use so the ticket lookups are live from
// the first hello.
func newTestService(t *testing.T, mutate func(*Config)) (*Service, *httptest.Server) {
	t.Helper()
	cfg := &Config{
		Listen:    "127.0.0.1:0",
		PublicURL: "wss://relay.example.com",
		Servers: []ServerEntry{{
			RelayID:   testRelayID,
			Name:      "home-mac",
			TokenHash: hashOf(testToken),
		}},
		Limits:  DefaultLimits(),
		Metrics: MetricsConfig{Listen: "127.0.0.1:9090"},
		Log:     LogConfig{Level: "info", Format: "json"},
	}
	if mutate != nil {
		mutate(cfg)
	}
	service, err := New(Options{Config: cfg})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// The command sets readiness after the listeners serve.
	service.SetReady(true)
	server := httptest.NewServer(service.Handler())
	t.Cleanup(func() {
		server.Close()
		service.Shutdown(context.Background())
	})
	return service, server
}

// dialWebSocket dials one relay path with the standard headers.
func dialWebSocket(t *testing.T, serverURL, path string, header http.Header, subprotocol bool) (*wsConn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	opts := &dialOptions{HTTPHeader: header}
	if subprotocol {
		opts.Subprotocols = []string{relayproto.Subprotocol}
	}
	return dial(ctx, serverURL+path, opts)
}

// controlHeaders builds the bearer and relay headers for a server leg.
func controlHeaders(token string) http.Header {
	header := http.Header{}
	header.Set("Authorization", "Bearer "+token)
	header.Set(relayproto.HeaderRelayID, testRelayID)
	header.Set(relayproto.HeaderVersion, "1")
	return header
}

func connectHeaders(ticket, relayID string) http.Header {
	header := http.Header{}
	header.Set("Authorization", "Bearer "+ticket)
	if relayID != "" {
		header.Set(relayproto.HeaderRelayID, relayID)
	}
	header.Set(relayproto.HeaderVersion, "1")
	return header
}

// sendText writes one text frame.
func sendText(t *testing.T, conn *wsConn, body string) {
	t.Helper()
	if err := conn.writeText(context.Background(), body); err != nil {
		t.Fatalf("write text: %v", err)
	}
}

// readText reads one text frame or fails the test.
func readText(t *testing.T, conn *wsConn, deadline time.Duration) string {
	t.Helper()
	body, err := conn.readText(deadline)
	if err != nil {
		t.Fatalf("read text: %v", err)
	}
	return body
}

// helloMessage builds a hello with the given grants; a nil list is encoded
// as an empty array so tests can string-replace it.
func helloMessage(grants []relayproto.Grant) string {
	if grants == nil {
		grants = []relayproto.Grant{}
	}
	hello, err := relayproto.Encode(&relayproto.Hello{
		RelayID: testRelayID, ServerID: "srv_018f6b2c-7a1b-7c2d-8d3e-9f0a1b2c3d4e",
		Name: "home-mac", Version: "1.0.0", RelayVersion: relayproto.RelayVersion, Grants: grants,
	})
	if err != nil {
		panic(err)
	}
	return string(hello)
}

// grantWith builds a grant for a ticket; the grant ID derives from the
// ticket hash, as the real server's per-ticket IDs would.
func grantWith(ticket string, purpose relayproto.Purpose, expiresAt int64, maxStreams int) relayproto.Grant {
	hash := hashOf(ticket)
	return relayproto.Grant{
		ID: relayproto.PrefixGrant + relayproto.EncodeHash(hash)[:22], Hash: hash,
		Purpose: purpose, ExpiresAtMS: expiresAt, MaxStreams: maxStreams,
	}
}

// expectHelloOK asserts the reply is the documented hello_ok.
func expectHelloOK(t *testing.T, body string) {
	t.Helper()
	message, err := relayproto.Decode([]byte(body))
	if err != nil {
		t.Fatalf("decode hello_ok: %v", err)
	}
	if message.HelloOK == nil {
		t.Fatalf("reply is not a hello_ok: %s", body)
	}
	if message.HelloOK.HeartbeatMS != relayproto.ControlHeartbeatMS {
		t.Fatalf("heartbeatMs %d, want %d", message.HelloOK.HeartbeatMS, relayproto.ControlHeartbeatMS)
	}
	want := relayproto.DefaultSmuxSettings()
	if message.HelloOK.Smux != want {
		t.Fatalf("smux settings %+v, want %+v", message.HelloOK.Smux, want)
	}
}

// grantSet builds n distinct device grants, the shape of a full
// authoritative sync.
func grantSet(n int) []relayproto.Grant {
	grants := make([]relayproto.Grant, 0, n)
	for i := range n {
		ticket := fmt.Sprintf("grant-set-ticket-%04d", i)
		grants = append(grants, grantWith(ticket, relayproto.PurposeDevice, 0, 16))
	}
	return grants
}

func TestControlFullGrantSetHelloAccepted(t *testing.T) {
	_, server := newTestService(t, nil)
	conn, _, err := dialWebSocket(t, server.URL, relayproto.PathServer, controlHeaders(testToken), true)
	if err != nil {
		t.Fatalf("dial control: %v", err)
	}
	defer conn.close()
	// The documented max_grants_per_server grants make a hello well over
	// coder's 32 KiB frame default but under the 64 KiB control limit: it
	// must be read, not refused with 1009.
	grants := grantSet(256)
	sendText(t, conn, helloMessage(grants))
	expectHelloOK(t, readText(t, conn, 2*time.Second))

	// A grant from the set is live after the sync.
	last := grants[255]
	ticket := fmt.Sprintf("grant-set-ticket-%04d", 255)
	ws, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(ticket, testRelayID), true)
	if err == nil {
		ws.close()
		return // the tunnel check would follow; the grant was honored
	}
	assertConnectRefused(t, resp, err, 503, relayproto.CodeTunnelDown)
	_ = last
}

func TestControlMessageBoundary(t *testing.T) {
	_, server := newTestService(t, nil)
	conn, _, err := dialWebSocket(t, server.URL, relayproto.PathServer, controlHeaders(testToken), true)
	if err != nil {
		t.Fatalf("dial control: %v", err)
	}
	defer conn.close()
	sendText(t, conn, helloMessage(nil))
	expectHelloOK(t, readText(t, conn, 2*time.Second))

	// Exactly the documented limit is a legal control message.
	const limit = 64 << 10
	prefix := `{"type":"grant.madeup","pad":"`
	exact := prefix + strings.Repeat("a", limit-len(prefix)-2) + `"}`
	if len(exact) != limit {
		t.Fatalf("built a %d-byte message, want exactly %d", len(exact), limit)
	}
	sendText(t, conn, exact)
	add, _ := relayproto.Encode(&relayproto.GrantAdd{Grants: []relayproto.Grant{grantWith(pairTicket, relayproto.PurposePair, 0, 8)}})
	sendText(t, conn, string(add))
	ack := readText(t, conn, 2*time.Second)
	if message, err := relayproto.Decode([]byte(ack)); err != nil || message.GrantAck == nil {
		t.Fatalf("the connection must survive a 64 KiB message: %v %s", err, ack)
	}

	// One byte over the documented limit is closed with 1009.
	oversized := strings.Repeat("a", limit+1)
	if err := conn.writeText(context.Background(), oversized); err != nil {
		t.Fatalf("write oversized: %v", err)
	}
	code, _, err := conn.awaitClose(2 * time.Second)
	if err != nil {
		t.Fatalf("await close: %v", err)
	}
	if code != 1009 {
		t.Fatalf("an over-limit control message closed with %d, want 1009", code)
	}
}

func TestControlHandshake(t *testing.T) {
	_, server := newTestService(t, nil)
	conn, resp, err := dialWebSocket(t, server.URL, relayproto.PathServer, controlHeaders(testToken), true)
	if err != nil {
		t.Fatalf("dial control: %v (resp %v)", err, resp)
	}
	defer conn.close()
	sendText(t, conn, helloMessage(nil))
	expectHelloOK(t, readText(t, conn, 2*time.Second))
}

func TestControlHandshakeRegistersGrants(t *testing.T) {
	_, server := newTestService(t, nil)
	conn, _, err := dialWebSocket(t, server.URL, relayproto.PathServer, controlHeaders(testToken), true)
	if err != nil {
		t.Fatalf("dial control: %v", err)
	}
	defer conn.close()
	sendText(t, conn, helloMessage([]relayproto.Grant{grantWith(deviceTicket, relayproto.PurposeDevice, 0, 16)}))
	expectHelloOK(t, readText(t, conn, 2*time.Second))

	// The grant is live: a connect with its ticket passes the auth and
	// capacity checks and reaches the tunnel check, which answers 503
	// relay_tunnel_down while no tunnel is open.
	ws, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
	if err == nil {
		ws.close()
		t.Fatal("connect without a tunnel must be refused")
	}
	assertConnectRefused(t, resp, err, 503, relayproto.CodeTunnelDown)
}

func TestControlGrantAddAck(t *testing.T) {
	_, server := newTestService(t, nil)
	conn, _, err := dialWebSocket(t, server.URL, relayproto.PathServer, controlHeaders(testToken), true)
	if err != nil {
		t.Fatalf("dial control: %v", err)
	}
	defer conn.close()
	sendText(t, conn, helloMessage(nil))
	expectHelloOK(t, readText(t, conn, 2*time.Second))

	add, _ := relayproto.Encode(&relayproto.GrantAdd{Grants: []relayproto.Grant{
		grantWith(pairTicket, relayproto.PurposePair, 0, 8),
	}})
	sendText(t, conn, string(add))
	ack := readText(t, conn, 2*time.Second)
	message, err := relayproto.Decode([]byte(ack))
	if err != nil || message.GrantAck == nil || message.GrantAck.GrantID != grantWith(pairTicket, relayproto.PurposePair, 0, 8).ID {
		t.Fatalf("grant.add ack: %v %s", err, ack)
	}
}

func TestControlGrantRevokeAck(t *testing.T) {
	_, server := newTestService(t, nil)
	conn, _, err := dialWebSocket(t, server.URL, relayproto.PathServer, controlHeaders(testToken), true)
	if err != nil {
		t.Fatalf("dial control: %v", err)
	}
	defer conn.close()
	grant := grantWith(deviceTicket, relayproto.PurposeDevice, 0, 16)
	sendText(t, conn, helloMessage([]relayproto.Grant{grant}))
	expectHelloOK(t, readText(t, conn, 2*time.Second))

	revoke, _ := relayproto.Encode(&relayproto.GrantRevoke{GrantID: grant.ID, CloseStreams: true})
	sendText(t, conn, string(revoke))
	ack := readText(t, conn, 2*time.Second)
	message, err := relayproto.Decode([]byte(ack))
	if err != nil || message.GrantAck == nil || message.GrantAck.GrantID != grant.ID {
		t.Fatalf("grant.revoke ack: %v %s", err, ack)
	}

	// A revoked device grant is refused with 403 relay_grant_revoked: the
	// client must not retry.
	ws, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
	if err == nil {
		ws.close()
		t.Fatal("a revoked grant must be refused")
	}
	assertConnectRefused(t, resp, err, 403, relayproto.CodeGrantRevoked)
}

func TestControlHelloIsAuthoritative(t *testing.T) {
	_, server := newTestService(t, nil)
	conn, _, err := dialWebSocket(t, server.URL, relayproto.PathServer, controlHeaders(testToken), true)
	if err != nil {
		t.Fatalf("dial control: %v", err)
	}
	defer conn.close()
	first := grantWith(deviceTicket, relayproto.PurposeDevice, 0, 16)
	sendText(t, conn, helloMessage([]relayproto.Grant{first}))
	expectHelloOK(t, readText(t, conn, 2*time.Second))

	second := grantWith(pairTicket, relayproto.PurposePair, 0, 8)
	sendText(t, conn, helloMessage([]relayproto.Grant{second}))
	// The replacement is immediate: no grant.ack for a hello's grant list.
	secondTicket, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(pairTicket, testRelayID), true)
	if err == nil {
		secondTicket.close()
	} else if resp == nil || resp.StatusCode != 503 {
		t.Fatalf("the replacement grant must pass auth: %v %s", err, errorText(resp, err))
	}
	_, resp, err = dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(deviceTicket, testRelayID), true)
	if err == nil {
		t.Fatal("the replaced grant must be unknown")
	}
	assertConnectRefused(t, resp, err, 401, relayproto.CodeTicketInvalid)
}

func TestControlDuplicateReplacesOld(t *testing.T) {
	_, server := newTestService(t, nil)
	first, _, err := dialWebSocket(t, server.URL, relayproto.PathServer, controlHeaders(testToken), true)
	if err != nil {
		t.Fatalf("dial control: %v", err)
	}
	defer first.close()
	sendText(t, first, helloMessage(nil))
	expectHelloOK(t, readText(t, first, 2*time.Second))

	second, _, err := dialWebSocket(t, server.URL, relayproto.PathServer, controlHeaders(testToken), true)
	if err != nil {
		t.Fatalf("dial control again: %v", err)
	}
	defer second.close()
	sendText(t, second, helloMessage(nil))
	expectHelloOK(t, readText(t, second, 2*time.Second))

	// The old connection is closed with 1012 server_replaced.
	code, reason, err := first.awaitClose(2 * time.Second)
	if err != nil {
		t.Fatalf("await close on the replaced control: %v", err)
	}
	if code != 1012 || reason != "server_replaced" {
		t.Fatalf("replaced control closed %d %q, want 1012 server_replaced", code, reason)
	}
}

func TestControlAuthRefused(t *testing.T) {
	_, server := newTestService(t, nil)
	cases := []struct {
		name   string
		header http.Header
		status int
		code   string
	}{
		{"wrong token", controlHeaders("not-the-token"), 401, relayproto.CodeTicketInvalid},
		{"no auth", func() http.Header {
			header := controlHeaders(testToken)
			header.Del("Authorization")
			return header
		}(), 401, relayproto.CodeTicketInvalid},
		{"no relay id", func() http.Header {
			header := controlHeaders(testToken)
			header.Del(relayproto.HeaderRelayID)
			return header
		}(), 401, relayproto.CodeTicketInvalid},
		{"wrong version", func() http.Header {
			header := controlHeaders(testToken)
			header.Set(relayproto.HeaderVersion, "2")
			return header
		}(), 426, relayproto.CodeVersionUnsupported},
		{"no version", func() http.Header {
			header := controlHeaders(testToken)
			header.Del(relayproto.HeaderVersion)
			return header
		}(), 426, relayproto.CodeVersionUnsupported},
	}
	for _, c := range cases {
		ws, resp, err := dialWebSocket(t, server.URL, relayproto.PathServer, c.header, true)
		if err == nil {
			ws.close()
			t.Errorf("%s: control accepted", c.name)
			continue
		}
		assertConnectRefused(t, resp, err, c.status, c.code)
	}
}

func TestControlOriginRefused(t *testing.T) {
	_, server := newTestService(t, nil)
	header := controlHeaders(testToken)
	header.Set("Origin", "https://evil.example")
	ws, resp, err := dialWebSocket(t, server.URL, relayproto.PathServer, header, true)
	if err == nil {
		ws.close()
		t.Fatal("an Origin header must be refused")
	}
	assertConnectRefused(t, resp, err, 403, "")
}

func TestControlSubprotocolRequired(t *testing.T) {
	_, server := newTestService(t, nil)
	ws, resp, err := dialWebSocket(t, server.URL, relayproto.PathServer, controlHeaders(testToken), false)
	if err == nil {
		ws.close()
		t.Fatal("a client without the subprotocol must be refused")
	}
	assertConnectRefused(t, resp, err, 400, "subprotocol_required")
}

func TestControlUnknownMessageTypeIgnored(t *testing.T) {
	_, server := newTestService(t, nil)
	conn, _, err := dialWebSocket(t, server.URL, relayproto.PathServer, controlHeaders(testToken), true)
	if err != nil {
		t.Fatalf("dial control: %v", err)
	}
	defer conn.close()
	sendText(t, conn, helloMessage(nil))
	expectHelloOK(t, readText(t, conn, 2*time.Second))
	sendText(t, conn, `{"type":"grant.madeup","x":1}`)
	sendText(t, conn, string(mustEncode(&relayproto.GrantAdd{Grants: []relayproto.Grant{grantWith(pairTicket, relayproto.PurposePair, 0, 8)}})))
	ack := readText(t, conn, 2*time.Second)
	message, err := relayproto.Decode([]byte(ack))
	if err != nil || message.GrantAck == nil {
		t.Fatalf("the connection must survive an unknown type: %v %s", err, ack)
	}
}

func TestControlOversizedMessageClosed(t *testing.T) {
	_, server := newTestService(t, nil)
	conn, _, err := dialWebSocket(t, server.URL, relayproto.PathServer, controlHeaders(testToken), true)
	if err != nil {
		t.Fatalf("dial control: %v", err)
	}
	defer conn.close()
	sendText(t, conn, helloMessage(nil))
	expectHelloOK(t, readText(t, conn, 2*time.Second))

	// One byte over the control limit.
	oversized := strings.Repeat("a", 64<<10) + `","x":1}`
	err = conn.writeText(context.Background(), `{"type":"grant.add","grants":[{"grantID":"grt_0123456789","ticketHash":"`+oversized)
	if err != nil {
		t.Fatalf("write oversized: %v", err)
	}
	code, _, err := conn.awaitClose(2 * time.Second)
	if err != nil {
		t.Fatalf("await close: %v", err)
	}
	if code != 1009 {
		t.Fatalf("oversized control closed with %d, want 1009", code)
	}
}

func TestControlBadGrantCloses(t *testing.T) {
	_, server := newTestService(t, nil)
	conn, _, err := dialWebSocket(t, server.URL, relayproto.PathServer, controlHeaders(testToken), true)
	if err != nil {
		t.Fatalf("dial control: %v", err)
	}
	defer conn.close()
	// A grant with an invalid purpose fails closed before registration.
	bad := helloMessage(nil)
	bad = strings.Replace(bad, `"grants":[]`, `"grants":[{"grantID":"grt_0123456789","ticketHash":"AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8","purpose":"admin","expiresAt":0,"maxStreams":16}]`, 1)
	sendText(t, conn, bad)
	code, reason, err := conn.awaitClose(2 * time.Second)
	if err != nil {
		t.Fatalf("await close: %v", err)
	}
	if code != 1008 || !strings.Contains(reason, "grant") {
		t.Fatalf("bad grant closed %d %q, want a 1008 grant policy close", code, reason)
	}
}

func TestControlEnrollment(t *testing.T) {
	service, server := newTestService(t, func(cfg *Config) {
		cfg.Servers = nil
		cfg.Enrollment = "enroll-me"
	})
	_ = service
	header := http.Header{}
	header.Set("Authorization", "Bearer "+testToken)
	header.Set(relayproto.HeaderRelayID, testRelayID)
	header.Set(relayproto.HeaderVersion, "1")
	header.Set(relayproto.HeaderEnrollment, "enroll-me")
	conn, resp, err := dialWebSocket(t, server.URL, relayproto.PathServer, header, true)
	if err != nil {
		t.Fatalf("dial control with enrollment: %v (resp %v)", err, resp)
	}
	defer conn.close()
	sendText(t, conn, helloMessage(nil))
	expectHelloOK(t, readText(t, conn, 2*time.Second))

	// The second connect needs only the pinned token.
	second, resp, err := dialWebSocket(t, server.URL, relayproto.PathServer, controlHeaders(testToken), true)
	if err != nil {
		t.Fatalf("dial control after enrollment: %v (resp %v)", err, resp)
	}
	defer second.close()

	// A wrong enrollment token on an unknown relay ID stays refused.
	third, resp, err := dialWebSocket(t, server.URL, relayproto.PathServer, func() http.Header {
		header := controlHeaders(testToken2)
		header.Set(relayproto.HeaderRelayID, "rly_ZYXWVUTSRQPONMLKJIHGFEDCBA")
		header.Set(relayproto.HeaderEnrollment, "wrong")
		return header
	}(), true)
	if err == nil {
		third.close()
		t.Fatal("a wrong enrollment token must be refused")
	}
	assertConnectRefused(t, resp, err, 401, relayproto.CodeTicketInvalid)
}

func TestHealthAndReady(t *testing.T) {
	// A service that has not been made ready serves but reports not ready.
	cfg := &Config{
		Listen:    "127.0.0.1:0",
		PublicURL: "wss://relay.example.com",
		Servers: []ServerEntry{{
			RelayID:   testRelayID,
			Name:      "home-mac",
			TokenHash: hashOf(testToken),
		}},
		Limits:  DefaultLimits(),
		Metrics: MetricsConfig{Listen: "127.0.0.1:9090"},
		Log:     LogConfig{Level: "info", Format: "json"},
	}
	service, err := New(Options{Config: cfg})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	server := httptest.NewServer(service.Handler())
	t.Cleanup(func() {
		server.Close()
		service.Shutdown(context.Background())
	})
	client := server.Client()
	resp, err := client.Get(server.URL + relayproto.PathHealthz)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("healthz: %v %v", err, resp)
	}
	resp, err = client.Get(server.URL + relayproto.PathReadyz)
	if err != nil {
		t.Fatalf("readyz: %v", err)
	}
	if resp.StatusCode != 503 {
		t.Fatalf("readyz before SetReady: %d, want 503", resp.StatusCode)
	}
	service.SetReady(true)
	resp, err = client.Get(server.URL + relayproto.PathReadyz)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("readyz after SetReady: %v %v", err, resp)
	}
	resp, err = client.Post(server.URL+relayproto.PathHealthz, "text/plain", strings.NewReader(""))
	if err != nil || resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST healthz: %v %v", err, resp)
	}
}
