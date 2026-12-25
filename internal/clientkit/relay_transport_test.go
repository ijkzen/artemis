package clientkit_test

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
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/relay"
	"github.com/ijkzen/artemis/internal/serverrelay"
	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// transportRelayID / transportToken enroll the harness server.
const (
	transportRelayID = "rly_ABCDEFGHIJKLMNOPQRSTUV"
	transportToken   = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	// transportTicket / transportTicketB back the two device grants.
	transportTicket  = "transport-device-ticket-0123456789"
	transportTicketB = "transport-device-ticket-fedcba98765"
)

func sha256Sum(raw []byte) [32]byte { return sha256.Sum256(raw) }

// transportGrant is the device grant behind one ticket value.
func transportGrant(ticket string) relayproto.Grant {
	hash := relayproto.TicketHash(ticket)
	return relayproto.Grant{
		ID:         relayproto.PrefixGrant + relayproto.EncodeHash(hash)[:22],
		Hash:       hash,
		Purpose:    relayproto.PurposeDevice,
		MaxStreams: 16,
	}
}

// transportHarness is one relay service, one server leg piping to a local
// pinned-TLS HTTP server, and the pinned certificate the transport must
// verify.
type transportHarness struct {
	t            *testing.T
	relay        *relay.Service
	http         *httptest.Server
	leg          *serverrelay.Leg
	pin          [32]byte
	inner        string // https://inner.test, the host the transport requests
	local        net.Addr
	grantsMu     sync.Mutex
	grantsNow    []relayproto.Grant
	connectDials atomic.Int64
}

func newTransportHarness(t *testing.T) *transportHarness {
	t.Helper()
	h := &transportHarness{t: t}
	service, err := relay.New(relay.Options{Config: &relay.Config{
		Listen:    "127.0.0.1:0",
		PublicURL: "wss://relay.example.com",
		Servers: []relay.ServerEntry{{
			RelayID:   transportRelayID,
			Name:      "home-mac",
			TokenHash: sha256Sum([]byte(transportToken)),
		}},
		Limits:  relay.DefaultLimits(),
		Metrics: relay.MetricsConfig{Listen: "127.0.0.1:9090"},
		Log:     relay.LogConfig{Level: "info", Format: "text"},
	}})
	if err != nil {
		t.Fatalf("relay.New: %v", err)
	}
	h.relay = service
	handler := service.Handler()
	h.http = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == relayproto.PathConnect {
			h.connectDials.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(h.http.Close)
	service.SetReady(true)

	identity := newTransportIdentity(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("inner listen: %v", err)
	}
	h.local = listener.Addr()
	mux := http.NewServeMux()
	mux.HandleFunc("/inner", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			w.Header().Set("X-Auth", "seen")
		}
		body, _ := io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"seen":"` + string(body) + `"}`))
	})
	mux.HandleFunc("/pool-burst", func(w http.ResponseWriter, _ *http.Request) {
		// Hold each response briefly so parallel client requests overlap on
		// distinct inner connections rather than serializing on one.
		time.Sleep(25 * time.Millisecond)
		_, _ = w.Write([]byte("ok"))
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

	h.pin = identity.pin32
	h.inner = "https://inner.test"
	h.addGrant(transportGrant(transportTicket))
	h.startLeg()
	return h
}

func (h *transportHarness) addGrant(grant relayproto.Grant) {
	h.grantsMu.Lock()
	defer h.grantsMu.Unlock()
	h.grantsNow = append(h.grantsNow, grant)
}

func (h *transportHarness) startLeg() {
	h.t.Helper()
	leg, err := serverrelay.Start(context.Background(), serverrelay.Options{
		URL:      h.http.URL,
		RelayID:  transportRelayID,
		Token:    transportToken,
		Name:     "home-mac",
		ServerID: "transport-test",
		Version:  "test",
		Listen:   h.local.String(),
		Grants: func(ctx context.Context) ([]relayproto.Grant, error) {
			h.grantsMu.Lock()
			defer h.grantsMu.Unlock()
			return append([]relayproto.Grant(nil), h.grantsNow...), nil
		},
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		BackoffBase:    50 * time.Millisecond,
		HandshakeBound: 2 * time.Second,
	})
	if err != nil {
		h.t.Fatalf("serverrelay.Start: %v", err)
	}
	if h.leg != nil {
		_ = h.leg.Close()
	}
	h.leg = leg
	h.t.Cleanup(func() { _ = leg.Close() })
}

// waitServing polls until the leg's tunnel is live at the relay.
func (h *transportHarness) waitServing() {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, tunnels, _, _ := h.relay.Gauge()
		if tunnels == 1 {
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatal("the leg never registered a tunnel at the relay")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func newTransportIdentity(t *testing.T) struct {
	certificate tls.Certificate
	pin32       [32]byte
} {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "transport-test"},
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
	return struct {
		certificate tls.Certificate
		pin32       [32]byte
	}{
		certificate: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf},
		pin32:       sha256Sum(der),
	}
}

// TestRelayTransportCarriesPinnedRequests is the client-side acceptance
// shape: requests through the relay arrive over inner TLS pinned to the
// server's certificate, and refusals surface as typed RelayErrors.
func TestRelayTransportCarriesPinnedRequests(t *testing.T) {
	h := newTransportHarness(t)
	h.waitServing()

	transport, err := clientkit.NewRelayTransport(clientkit.RelayTransportConfig{
		URL:     h.http.URL,
		RelayID: transportRelayID,
		Tickets: clientkit.TokenSourceFunc(func(context.Context) (string, error) {
			return transportTicket, nil
		}),
		Pin:              h.pin,
		HandshakeTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewRelayTransport: %v", err)
	}
	client := &http.Client{Transport: transport}

	resp, err := client.Post(h.inner+"/inner", "text/plain", strings.NewReader("through-relay"))
	if err != nil {
		t.Fatalf("request through relay: %v", err)
	}
	defer func() {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
	}()
	raw, _ := io.ReadAll(resp.Body)
	if string(raw) != `{"seen":"through-relay"}` {
		t.Fatalf("inner response = %q", raw)
	}
	if resp.TLS == nil || resp.TLS.Version != tls.VersionTLS13 {
		t.Errorf("inner connection is not TLS 1.3: %v", resp.TLS)
	}

	// A ticket the relay does not know is a typed 401.
	transport, err = clientkit.NewRelayTransport(clientkit.RelayTransportConfig{
		URL:     h.http.URL,
		RelayID: transportRelayID,
		Tickets: clientkit.TokenSourceFunc(func(context.Context) (string, error) {
			return "no-such-ticket", nil
		}),
		Pin:              h.pin,
		HandshakeTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewRelayTransport: %v", err)
	}
	resp, err = transport.RoundTrip(newInnerRequest(t, h.inner+"/inner"))
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected a refusal for an unknown ticket")
	}
	var relayErr *clientkit.RelayError
	if !errors.As(err, &relayErr) {
		t.Fatalf("refusal error = %v, want a *clientkit.RelayError", err)
	}
	if relayErr.Status != http.StatusUnauthorized || relayErr.Code != relayproto.CodeTicketInvalid {
		t.Errorf("refusal = %d %s, want 401 relay_ticket_invalid", relayErr.Status, relayErr.Code)
	}

	// An unenrolled relay ID is the documented 404.
	transport, err = clientkit.NewRelayTransport(clientkit.RelayTransportConfig{
		URL:     h.http.URL,
		RelayID: "rly_unknownunknownunknown0",
		Tickets: clientkit.TokenSourceFunc(func(context.Context) (string, error) {
			return transportTicket, nil
		}),
		Pin:              h.pin,
		HandshakeTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewRelayTransport: %v", err)
	}
	resp, err = transport.RoundTrip(newInnerRequest(t, h.inner+"/inner"))
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected a refusal for an unknown relay id")
	}
	if !errors.As(err, &relayErr) || relayErr.Status != http.StatusNotFound || relayErr.Code != relayproto.CodeUnknownServer {
		t.Fatalf("refusal = %v, want 404 relay_unknown_server", err)
	}
}

// TestRelayTransportReportsRevocationTerminal covers the 403 shape: after
// the leg revokes the grant, a connect with its ticket is refused
// relay_grant_revoked, which the state machine parks on.
func TestRelayTransportReportsRevocationTerminal(t *testing.T) {
	h := newTransportHarness(t)
	h.waitServing()
	h.addGrant(transportGrant(transportTicketB))
	// PublishConfirmed waits for the relay's GrantAck (sent after the relay
	// applied the grant) so the first RoundTrip below cannot race the
	// control loop's GrantAdd handling.
	pubCtx, pubCancel := context.WithTimeout(context.Background(), 5*time.Second)
	published := h.leg.PublishConfirmed(pubCtx, transportGrant(transportTicketB))
	pubCancel()
	if !published {
		t.Fatal("confirmed publish of grant B failed")
	}

	transport, err := clientkit.NewRelayTransport(clientkit.RelayTransportConfig{
		URL:     h.http.URL,
		RelayID: transportRelayID,
		Tickets: clientkit.TokenSourceFunc(func(context.Context) (string, error) {
			return transportTicketB, nil
		}),
		Pin:              h.pin,
		HandshakeTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewRelayTransport: %v", err)
	}
	resp, err := transport.RoundTrip(newInnerRequest(t, h.inner+"/inner"))
	if err != nil {
		t.Fatalf("published grant refused: %v", err)
	}
	_ = resp.Body.Close()

	if ok := h.leg.Revoke(transportGrant(transportTicketB).ID, true); !ok {
		t.Fatal("Revoke of a published grant reported not found")
	}
	// Revoke goes over the control socket and is applied asynchronously; poll
	// a fresh relay dial until the relay refuses, so neither the ack race nor
	// a reused pooled stream can mask the revocation.
	deadline := time.Now().Add(5 * time.Second)
	var lastErr error
	for {
		transport.CloseIdleConnections()
		resp, err := transport.RoundTrip(newInnerRequest(t, h.inner+"/inner"))
		if err == nil {
			_ = resp.Body.Close()
			lastErr = errors.New("request succeeded")
		} else {
			var relayErr *clientkit.RelayError
			if errors.As(err, &relayErr) && relayErr.Status == http.StatusForbidden &&
				relayErr.Code == relayproto.CodeGrantRevoked {
				return
			}
			lastErr = err
		}
		if time.Now().After(deadline) {
			t.Fatalf("refusal = %v, want 403 relay_grant_revoked", lastErr)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func newInnerRequest(t *testing.T, url string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	return req
}
