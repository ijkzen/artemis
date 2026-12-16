package relay

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/xtaci/smux"

	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// e2e markers the relay must never observe.
const (
	e2ePath         = "/e2e-internal-secret-path"
	e2eRequestBody  = "e2e-plaintext-request-body"
	e2eResponseBody = "e2e-plaintext-response-body"
)

// innerIdentity is the inner server's test certificate and its pin.
type innerIdentity struct {
	certificate tls.Certificate
	pin         string // canonical sha256:hex
}

func newInnerIdentity(t *testing.T) *innerIdentity {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "e2e-inner"},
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
	return &innerIdentity{
		certificate: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf},
		pin:         "sha256:" + hexEncode(sha256.Sum256(der)),
	}
}

// streamListener adapts the smux session to net.Listener so the inner
// HTTP/1.1 server can serve the accepted streams over TLS.
type streamListener struct {
	sess *smux.Session
	addr net.Addr
}

func (l *streamListener) Accept() (net.Conn, error) { return l.sess.AcceptStream() }
func (l *streamListener) Close() error              { return l.sess.Close() }
func (l *streamListener) Addr() net.Addr            { return l.addr }

// TestEndToEndPairTunnelTLSHTTP is the acceptance test: an in-process server
// registers, a pair grant is minted and claimed over an inner TLS request
// carried through the relay, the device grant takes over, and the relay logs
// hold no plaintext and no ticket values.
func TestEndToEndPairTunnelTLSHTTP(t *testing.T) {
	identity := newInnerIdentity(t)
	logs := &syncLogBuffer{}
	service, err := New(Options{
		Config: &Config{
			Listen:    "127.0.0.1:0",
			PublicURL: "wss://relay.example.com",
			Servers: []ServerEntry{{
				RelayID:   testRelayID,
				Name:      "home-mac",
				TokenHash: hashOf(testToken),
			}},
			Limits:  DefaultLimits(),
			Metrics: MetricsConfig{Listen: "127.0.0.1:9090"},
			Log:     LogConfig{Level: "info", Format: "text"},
		},
		Logger: slog.New(slog.NewTextHandler(logs, nil)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	server := httptest.NewServer(service.Handler())
	t.Cleanup(func() {
		server.Close()
		service.Shutdown(context.Background())
	})
	service.SetReady(true)

	// The server leg: control, hello with the pair grant, data tunnel, and
	// the inner TLS HTTP/1.1 server over the accepted streams.
	pair := grantWith(pairTicket, relayproto.PurposePair, 0, 8)
	leg := dialServerLeg(t, service, server.URL, testToken, []relayproto.Grant{pair})

	served := &http.ServeMux{}
	served.HandleFunc(e2ePath, func(w http.ResponseWriter, r *http.Request) {
		body := make([]byte, 512)
		n, _ := r.Body.Read(body)
		if string(body[:n]) != e2eRequestBody {
			t.Errorf("inner server got body %q", body[:n])
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"marker":"` + e2eResponseBody + `"}`))
	})
	inner := &http.Server{
		Handler:           served,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       5 * time.Minute,
	}
	tlsConfig := &tls.Config{
		Certificates: []tls.Certificate{identity.certificate},
		MinVersion:   tls.VersionTLS13,
		NextProtos:   []string{"http/1.1"},
	}
	innerDone := make(chan error, 1)
	go func() {
		innerDone <- inner.Serve(tls.NewListener(&streamListener{sess: leg.sess, addr: leg.sess.RemoteAddr()}, tlsConfig))
	}()
	t.Cleanup(func() {
		_ = inner.Close()
		err := <-innerDone
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("inner server: %v", err)
		}
		_ = leg.sess.Close()
	})

	// The client: one connect WSS with the pair ticket, inner TLS 1.3 pinned
	// to the fingerprint, no SNI, HTTP/1.1 request and response.
	client := func(ticket string) *http.Client {
		ws, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(ticket, testRelayID), true)
		if err != nil {
			t.Fatalf("dial connect with %s ticket: %v (resp %v)", ticketPrefix(ticket), err, resp)
		}
		nc := websocket.NetConn(context.Background(), ws.conn, websocket.MessageBinary)
		ws.conn.SetReadLimit(int64(1 << 20))
		tlsConn := tls.Client(nc, &tls.Config{
			MinVersion:         tls.VersionTLS13,
			NextProtos:         []string{"http/1.1"},
			InsecureSkipVerify: true, // the pin below is the verification
			VerifyConnection: func(cs tls.ConnectionState) error {
				if got := "sha256:" + hexEncode(sha256.Sum256(cs.PeerCertificates[0].Raw)); got != identity.pin {
					return fmt.Errorf("e2e: pin mismatch: %s", got)
				}
				return nil
			},
		})
		t.Cleanup(func() { ws.close() })
		return &http.Client{
			Transport: &http.Transport{
				DialTLSContext:    func(context.Context, string, string) (net.Conn, error) { return tlsConn, nil },
				ForceAttemptHTTP2: false,
			},
		}
	}

	// The pairing claim rides the pair ticket's streams.
	pairClient := client(pairTicket)
	resp, err := postE2E(pairClient, e2ePath, e2eRequestBody)
	if err != nil {
		t.Fatalf("inner TLS request over the pair ticket: %v", err)
	}
	if !strings.Contains(readAll(resp), e2eResponseBody) {
		t.Fatalf("inner response: %q", readAll(resp))
	}
	pairClient.CloseIdleConnections()

	// The claim succeeded: the server revokes the pair grant (keeping its
	// streams) and registers the long-lived device grant, then acks.
	revoke, _ := relayproto.Encode(&relayproto.GrantRevoke{GrantID: pair.ID})
	sendText(t, leg.controlWS, string(revoke))
	expectGrantAck(t, leg, pair.ID)
	device := grantWith(deviceTicket, relayproto.PurposeDevice, 0, 16)
	add, _ := relayproto.Encode(&relayproto.GrantAdd{Grants: []relayproto.Grant{device}})
	sendText(t, leg.controlWS, string(add))
	expectGrantAck(t, leg, device.ID)

	// The device ticket carries further traffic; the pair ticket is spent.
	deviceClient := client(deviceTicket)
	resp, err = postE2E(deviceClient, e2ePath, e2eRequestBody)
	if err != nil {
		t.Fatalf("inner TLS request over the device ticket: %v", err)
	}
	if !strings.Contains(readAll(resp), e2eResponseBody) {
		t.Fatalf("inner response: %q", readAll(resp))
	}
	deviceClient.CloseIdleConnections()

	wsPair, resp, err := dialWebSocket(t, server.URL, relayproto.PathConnect, connectHeaders(pairTicket, testRelayID), true)
	if err == nil {
		wsPair.close()
		t.Fatal("the spent pair ticket must be refused")
	}
	assertConnectRefused(t, resp, err, 401, relayproto.CodeTicketUsed)

	// The relay observed ciphertext only: no path, no bodies, no ticket
	// values in its log.
	captured := logs.String()
	for _, secret := range []string{e2ePath, e2eRequestBody, e2eResponseBody, pairTicket, deviceTicket, testToken} {
		if strings.Contains(captured, secret) {
			t.Fatalf("relay log leaks %q:\n%s", secret, captured)
		}
	}
}

func postE2E(client *http.Client, path, body string) (*http.Response, error) {
	request, err := http.NewRequest(http.MethodPost, "https://inner.local"+path, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	return client.Do(request)
}

func readAll(resp *http.Response) string {
	raw := make([]byte, 0, 512)
	buf := make([]byte, 512)
	for {
		n, err := resp.Body.Read(buf)
		raw = append(raw, buf[:n]...)
		if err != nil {
			break
		}
	}
	return string(raw)
}

func expectGrantAck(t *testing.T, leg *serverLeg, grantID string) {
	t.Helper()
	body := readText(t, leg.controlWS, 2*time.Second)
	message, err := relayproto.Decode([]byte(body))
	if err != nil || message.GrantAck == nil || message.GrantAck.GrantID != grantID {
		t.Fatalf("grant ack for %s: %v %s", grantID, err, body)
	}
}

// ticketPrefix renders a ticket for a test failure message only.
func ticketPrefix(ticket string) string {
	if len(ticket) > 6 {
		return ticket[:6]
	}
	return ticket
}

// syncLogBuffer is a log sink the relay's goroutines and the test can use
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
