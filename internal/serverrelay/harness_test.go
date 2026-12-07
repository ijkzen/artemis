package serverrelay_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/ijkzen/artemis/internal/relay"
	"github.com/ijkzen/artemis/internal/serverrelay"
	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// testRelayID / testToken are the enrolled server identity the harness
// configures; the leg under test presents them.
const (
	testRelayID = "rly_ABCDEFGHIJKLMNOPQRSTUV"
	testToken   = "server-token-0123456789abcdef"
)

// harness is one relay service, the leg under test, and the inner pinned-TLS
// HTTP server the tunnel streams pipe to — the production shape in miniature.
type harness struct {
	t        *testing.T
	relay    *relay.Service
	http     *httptest.Server
	leg      *serverrelay.Leg
	innerURL string // https://inner.test, the host clients request inside TLS
	pin      string
	local    net.Addr
	// logSink, when set, receives the legs' lifecycle logs.
	logSink *syncLogBuffer

	grantsMu  sync.Mutex
	grantsNow []relayproto.Grant
}

// syncLogBuffer is a log sink the leg's goroutines and the test can use
// concurrently.
type syncLogBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// innerIdentity is the inner server's test certificate and its pin.
type innerIdentity struct {
	certificate tls.Certificate
	pin         string
}

func newInnerIdentity(t *testing.T) innerIdentity {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "inner-test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return innerIdentity{
		certificate: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf},
		pin:         "sha256:" + hexSum(der),
	}
}

// deviceGrant is the grant behind a ticket value, with the derived ID.
func deviceGrant(ticket string) relayproto.Grant {
	hash := relayproto.TicketHash(ticket)
	return relayproto.Grant{
		ID:         relayproto.PrefixGrant + relayproto.EncodeHash(hash)[:22],
		Hash:       hash,
		Purpose:    relayproto.PurposeDevice,
		MaxStreams: 16,
	}
}

// pairGrant is the pair-purpose grant behind a ticket value.
func pairGrant(ticket string, expiresAt int64) relayproto.Grant {
	hash := relayproto.TicketHash(ticket)
	return relayproto.Grant{
		ID:          relayproto.PrefixGrant + relayproto.EncodeHash(hash)[:22],
		Hash:        hash,
		Purpose:     relayproto.PurposePair,
		ExpiresAtMS: expiresAt,
		MaxStreams:  8,
	}
}

// newHarness boots a relay service, a local pinned-TLS HTTP server, and a leg
// that connects to the relay and pipes its tunnel streams into it.
// harnessLogger sends leg logs to stderr when the probe knob is set, and to
// the harness's sink when one is attached.
func harnessLogger(sink *syncLogBuffer) *slog.Logger {
	if sink != nil {
		return slog.New(slog.NewTextHandler(sink, nil))
	}
	if os.Getenv("SERVERRELAY_DEBUG") != "" {
		return slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func newHarness(t *testing.T, mutate func(cfg *relay.Config)) *harness {
	t.Helper()
	h := &harness{t: t}

	cfg := &relay.Config{
		Listen:    "127.0.0.1:0",
		PublicURL: "wss://relay.example.com",
		Servers: []relay.ServerEntry{{
			RelayID:   testRelayID,
			Name:      "home-mac",
			TokenHash: relayTokenHash(testToken),
		}},
		Limits:  relay.DefaultLimits(),
		Metrics: relay.MetricsConfig{Listen: "127.0.0.1:9090"},
		Log:     relay.LogConfig{Level: "info", Format: "text"},
	}
	if mutate != nil {
		mutate(cfg)
	}
	service, err := relay.New(relay.Options{Config: cfg})
	if err != nil {
		t.Fatalf("relay.New: %v", err)
	}
	h.relay = service
	h.http = httptest.NewServer(service.Handler())
	t.Cleanup(h.http.Close)
	service.SetReady(true)

	// The inner server is the server's own TLS endpoint in miniature: the
	// leg pipes tunnel streams to it and the client's pinned TLS terminates
	// there, exactly as it would against artemisd's listener.
	identity := newInnerIdentity(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("inner listen: %v", err)
	}
	h.local = listener.Addr()
	mux := http.NewServeMux()
	mux.HandleFunc("/inner", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"seen":"` + string(body) + `"}`))
	})
	inner := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		_ = inner.Serve(tls.NewListener(listener, &tls.Config{
			Certificates: []tls.Certificate{identity.certificate},
			MinVersion:   tls.VersionTLS13,
			NextProtos:   []string{"http/1.1"},
		}))
	}()
	t.Cleanup(func() { _ = inner.Close() })

	h.pin = identity.pin
	h.innerURL = "https://inner.test"
	return h
}

// startLeg (re)starts the leg with the current grant source.
func (h *harness) startLeg() {
	h.t.Helper()
	// A previous leg must be fully stopped before the new one dials: Close
	// is asynchronous, and a supervisor still in flight would re-register
	// over the new leg and park it.
	if h.leg != nil {
		_ = h.leg.Close()
		deadline := time.Now().Add(5 * time.Second)
		for h.leg.State() != serverrelay.StateClosed {
			if time.Now().After(deadline) {
				h.t.Fatal("the previous leg never stopped")
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	leg, err := serverrelay.Start(context.Background(), serverrelay.Options{
		URL:      h.http.URL,
		RelayID:  testRelayID,
		Token:    testToken,
		Name:     "home-mac",
		ServerID: "fingerprint-of-the-inner-certificate",
		Version:  "test",
		Listen:   h.local.String(),
		Grants: func(ctx context.Context) ([]relayproto.Grant, error) {
			h.grantsMu.Lock()
			defer h.grantsMu.Unlock()
			return append([]relayproto.Grant(nil), h.grantsNow...), nil
		},
		Logger:         harnessLogger(h.logSink),
		BackoffBase:    50 * time.Millisecond,
		HandshakeBound: 2 * time.Second,
	})
	if err != nil {
		h.t.Fatalf("serverrelay.Start: %v", err)
	}
	h.leg = leg
	h.t.Cleanup(func() { _ = leg.Close() })
}

// addSourceGrant adds a grant to the authoritative source; hello picks it up
// on the next connect.
func (h *harness) addSourceGrant(grant relayproto.Grant) {
	h.grantsMu.Lock()
	defer h.grantsMu.Unlock()
	h.grantsNow = append(h.grantsNow, grant)
}

// innerClient returns an HTTP client whose connections are inner TLS 1.3
// pinned to the harness's certificate, carried through one relay connect
// WebSocket per connection with the given ticket.
func (h *harness) innerClient(t *testing.T, ticket string) *http.Client {
	t.Helper()
	nc, closeWS := h.connectThrough(t, ticket)
	tlsConn := tls.Client(nc, &tls.Config{
		MinVersion:         tls.VersionTLS13,
		NextProtos:         []string{"http/1.1"},
		InsecureSkipVerify: true, // the pin check below is the verification
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 {
				return errors.New("inner: the relay stream carried no certificate")
			}
			got := "sha256:" + hexSum(state.PeerCertificates[0].Raw)
			if got != h.pin {
				return errors.New("inner: pin mismatch " + got)
			}
			return nil
		},
	})
	t.Cleanup(closeWS)
	return &http.Client{
		Transport: &http.Transport{
			DialTLSContext:    func(context.Context, string, string) (net.Conn, error) { return tlsConn, nil },
			ForceAttemptHTTP2: false,
		},
	}
}

// connectThrough opens one /v1/connect WebSocket with the given ticket and
// returns it as a net.Conn plus a close function. A refusal fails the test
// with the refusal's status and code.
func (h *harness) connectThrough(t *testing.T, ticket string) (net.Conn, func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	header := http.Header{}
	header.Set("Authorization", "Bearer "+ticket)
	header.Set(relayproto.HeaderRelayID, testRelayID)
	header.Set(relayproto.HeaderVersion, "1")
	ws, resp, err := websocket.Dial(ctx, h.http.URL+relayproto.PathConnect,
		&websocket.DialOptions{HTTPHeader: header, Subprotocols: []string{relayproto.Subprotocol}})
	if err != nil {
		cancel()
		body := ""
		if resp != nil && resp.Body != nil {
			raw, _ := io.ReadAll(resp.Body)
			body = string(raw)
		}
		t.Fatalf("dial connect with ticket %s: %v (resp %v, body %s)",
			ticketPrefix(ticket), err, resp, body)
	}
	return websocket.NetConn(ctx, ws, websocket.MessageBinary), func() {
		cancel()
		_ = ws.Close(websocket.StatusNormalClosure, "")
	}
}

// refusalOf reports one connect attempt's outcome: the refusal's status and
// relay code, or upgraded when the dial succeeded.
func (h *harness) refusalOf(ticket string) (int, string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	header := http.Header{}
	header.Set("Authorization", "Bearer "+ticket)
	header.Set(relayproto.HeaderRelayID, testRelayID)
	header.Set(relayproto.HeaderVersion, "1")
	ws, resp, err := websocket.Dial(ctx, h.http.URL+relayproto.PathConnect,
		&websocket.DialOptions{HTTPHeader: header, Subprotocols: []string{relayproto.Subprotocol}})
	if err == nil {
		_ = ws.Close(websocket.StatusNormalClosure, "")
		return 0, "", true
	}
	if resp == nil {
		return 0, "", false
	}
	body, _ := io.ReadAll(resp.Body)
	code := ""
	if decoded, decodeErr := relayproto.DecodeError(body); decodeErr == nil {
		code = decoded.Code
	}
	return resp.StatusCode, code, false
}

// dialConnectRefused reports a refused connect's status and relay code.
func (h *harness) dialConnectRefused(t *testing.T, ticket string) (int, string) {
	t.Helper()
	status, code, upgraded := h.refusalOf(ticket)
	if upgraded {
		t.Fatal("expected a refusal, got an upgrade")
	}
	if status == 0 && code == "" {
		t.Fatal("refusal carries no response")
	}
	return status, code
}

// acceptConnectUntil retries until a connect with the ticket is accepted,
// or fails the test. A live grant.add races the next connect the same way a
// revoke does: the leg's write returns before the relay's read loop
// processes the message.
func (h *harness) acceptConnectUntil(t *testing.T, ticket string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if accepted, _, _ := h.tryConnect(ticket); accepted {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the connect with ticket %s was never accepted", ticketPrefix(ticket))
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// dialConnectRefusedUntil retries until the refusal answers with the wanted
// status and code, or fails the test. A revoke's effect races the next
// connect at the relay: the leg's write returns before the relay's read loop
// processes the message, so a single attempt can observe the upgrade.
func (h *harness) dialConnectRefusedUntil(t *testing.T, ticket string, status int, code string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		gotStatus, gotCode, upgraded := h.refusalOf(ticket)
		if !upgraded && gotStatus == status && gotCode == code {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("connect never refused %d %s: last outcome %d %q (upgraded %v)",
				status, code, gotStatus, gotCode, upgraded)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// postInner performs one inner TLS request and returns the response body.
func postInner(t *testing.T, client *http.Client, path, body string) string {
	t.Helper()
	resp, err := client.Post("https://inner.test"+path, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("inner request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read inner response: %v", err)
	}
	return string(raw)
}

// hexSum renders the lowercase hex SHA-256 of raw bytes.
func hexSum(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func relayTokenHash(token string) [32]byte {
	return sha256.Sum256([]byte(token))
}

func ticketPrefix(ticket string) string {
	if len(ticket) > 8 {
		return ticket[:8]
	}
	return ticket
}

// waitServing polls until the relay reports one registered server with one
// live tunnel and a connect with the given ticket is accepted. The gauge
// alone cannot tell a replaced registration from a fresh one, so the probe
// makes readiness behavioral.
func (h *harness) waitServing(ticket string) {
	h.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		servers, tunnels, _, _ := h.relay.Gauge()
		if servers == 1 && tunnels == 1 {
			if accepted, _, _ := h.tryConnect(ticket); accepted {
				return
			}
		}
		if time.Now().After(deadline) {
			h.t.Fatal("the leg never became ready to serve at the relay")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// tryConnect opens one /v1/connect WebSocket with the ticket and reports
// whether it upgraded, plus a refusal's status and code.
func (h *harness) tryConnect(ticket string) (bool, int, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	header := http.Header{}
	header.Set("Authorization", "Bearer "+ticket)
	header.Set(relayproto.HeaderRelayID, testRelayID)
	header.Set(relayproto.HeaderVersion, "1")
	ws, resp, err := websocket.Dial(ctx, h.http.URL+relayproto.PathConnect,
		&websocket.DialOptions{HTTPHeader: header, Subprotocols: []string{relayproto.Subprotocol}})
	if err == nil {
		_ = ws.Close(websocket.StatusNormalClosure, "")
		return true, 0, ""
	}
	if resp == nil {
		return false, 0, ""
	}
	body, _ := io.ReadAll(resp.Body)
	code := ""
	if decoded, decodeErr := relayproto.DecodeError(body); decodeErr == nil {
		code = decoded.Code
	}
	return false, resp.StatusCode, code
}
