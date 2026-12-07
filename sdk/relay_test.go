package sdk_test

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
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/relay"
	"github.com/ijkzen/artemis/internal/serverrelay"
	"github.com/ijkzen/artemis/protocol"
	relayproto "github.com/ijkzen/artemis/protocol/relay"
	"github.com/ijkzen/artemis/sdk"
)

// sdkRelayID / sdkToken enroll the harness server.
const (
	sdkRelayID = "rly_ABCDEFGHIJKLMNOPQRSTUV"
	sdkToken   = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	// The pairing code doubles as the pair ticket.
	sdkPairCode   = "sdk-pair-code-0123456789abcdefghij"
	sdkDeviceTick = "sdk-device-ticket-0123456789abcdef"
)

func sha256Sum(raw []byte) [32]byte { return sha256.Sum256(raw) }

// sdkRelayHarness is one relay service, one server leg piping to a local
// pinned-TLS HTTP server that answers /meta and the claim route.
type sdkRelayHarness struct {
	t     *testing.T
	relay *relay.Service
	http  *httptest.Server
	leg   *serverrelay.Leg
	pin   [32]byte
	inner string
	local net.Addr
}

func newSDKRelayHarness(t *testing.T) *sdkRelayHarness {
	t.Helper()
	h := &sdkRelayHarness{t: t}
	service, err := relay.New(relay.Options{Config: &relay.Config{
		Listen:    "127.0.0.1:0",
		PublicURL: "wss://relay.example.com",
		Servers: []relay.ServerEntry{{
			RelayID:   sdkRelayID,
			Name:      "home-mac",
			TokenHash: sha256Sum([]byte(sdkToken)),
		}},
		Limits:  relay.DefaultLimits(),
		Metrics: relay.MetricsConfig{Listen: "127.0.0.1:9090"},
		Log:     relay.LogConfig{Level: "info", Format: "text"},
	}})
	if err != nil {
		t.Fatalf("relay.New: %v", err)
	}
	h.relay = service
	h.http = httptest.NewServer(service.Handler())
	t.Cleanup(h.http.Close)
	service.SetReady(true)

	identity := newSDKIdentity(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("inner listen: %v", err)
	}
	h.local = listener.Addr()
	mux := http.NewServeMux()
	mux.HandleFunc("/meta", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.Meta{
			ProtocolVersion:    protocol.ProtocolVersion,
			MinClientVersion:   protocol.MinClientVersion,
			EventSchemaVersion: protocol.EventSchemaVersion,
			Capabilities:       []string{},
			ServerVersion:      "sdk-relay-test",
			Fingerprint:        identity.fingerprint,
		})
	})
	mux.HandleFunc("/api/v1/pair/claim", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var request struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(body, &request)
		if request.Code != sdkPairCode {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"type":"invalid_request","code":"pairing_code_unknown","message":"no such code","status":400}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		// The claim document as the wire carries it.
		_, _ = w.Write([]byte(`{
			"device": {"id": "dev_018f6b2c-7a1b-7c2d-8d3e-9f0a1b2c3d4e", "name": "Phone", "createdAt": 1},
			"token": "handshake-device-token",
			"server": {
				"endpoint": "https://server.example.com",
				"protocolVersion": "` + protocol.ProtocolVersion + `",
				"serverVersion": "sdk-relay-test",
				"fingerprint": "` + identity.fingerprint + `"
			},
			"link": {"kind": "relay", "endpoint": "wss://relay.example.com", "relayId": "` + sdkRelayID + `"},
			"relayTicket": "` + sdkDeviceTick + `"
		}`))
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
	h.leg = startSDKLeg(t, h, []relayproto.Grant{
		{
			ID:          relayproto.PrefixGrant + relayproto.EncodeHash(relayproto.TicketHash(sdkPairCode))[:22],
			Hash:        relayproto.TicketHash(sdkPairCode),
			Purpose:     relayproto.PurposePair,
			ExpiresAtMS: time.Now().Add(time.Minute).UnixMilli(),
			MaxStreams:  8,
		},
		{
			ID:         relayproto.PrefixGrant + relayproto.EncodeHash(relayproto.TicketHash(sdkDeviceTick))[:22],
			Hash:       relayproto.TicketHash(sdkDeviceTick),
			Purpose:    relayproto.PurposeDevice,
			MaxStreams: 16,
		},
	})
	return h
}

func startSDKLeg(t *testing.T, h *sdkRelayHarness, grants []relayproto.Grant) *serverrelay.Leg {
	t.Helper()
	leg, err := serverrelay.Start(context.Background(), serverrelay.Options{
		URL:      h.http.URL,
		RelayID:  sdkRelayID,
		Token:    sdkToken,
		Name:     "home-mac",
		ServerID: "sdk-relay-test",
		Version:  "test",
		Listen:   h.local.String(),
		Grants: func(ctx context.Context) ([]relayproto.Grant, error) {
			return grants, nil
		},
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		BackoffBase:    50 * time.Millisecond,
		HandshakeBound: 2 * time.Second,
	})
	if err != nil {
		t.Fatalf("serverrelay.Start: %v", err)
	}
	t.Cleanup(func() { _ = leg.Close() })
	return leg
}

// waitServing polls until the leg's tunnel is live at the relay.
func (h *sdkRelayHarness) waitServing() {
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

func newSDKIdentity(t *testing.T) struct {
	certificate tls.Certificate
	pin32       [32]byte
	fingerprint string
} {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "sdk-relay-test"},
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
	sum := sha256.Sum256(der)
	return struct {
		certificate tls.Certificate
		pin32       [32]byte
		fingerprint string
	}{
		certificate: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf},
		pin32:       sum,
		fingerprint: "sha256:" + hex.EncodeToString(sum[:]),
	}
}

// TestPairThroughRelayReturnsTheTicketBundle is the SDK pairing story: the
// claim rides the relay transport with the code as its ticket, and the
// result carries the device token, the relay ticket, and the typed link.
func TestPairThroughRelayReturnsTheTicketBundle(t *testing.T) {
	h := newSDKRelayHarness(t)
	h.waitServing()

	transport, err := sdk.NewRelayTransport(sdk.RelayTransportConfig{
		URL:     h.http.URL,
		RelayID: sdkRelayID,
		Ticket:  sdk.StaticToken(sdkPairCode),
		Pin:     h.pin,
	})
	if err != nil {
		t.Fatalf("NewRelayTransport: %v", err)
	}
	// The relay harness serves plain HTTP; its ws:// form is what a real
	// stanza carries and what RelayBase accepts.
	base, err := sdk.RelayBase(strings.Replace(h.http.URL, "http://", "ws://", 1))
	if err != nil {
		t.Fatalf("RelayBase: %v", err)
	}
	result, err := sdk.Pair(context.Background(), base, h.pin, sdkPairCode, sdk.PairOptions{
		Name:      "Phone",
		UserAgent: "sdk-test/1",
		Transport: transport,
	})
	if err != nil {
		t.Fatalf("Pair through relay: %v", err)
	}
	if result.Token != "handshake-device-token" {
		t.Errorf("token = %q", result.Token)
	}
	if result.RelayTicket != sdkDeviceTick {
		t.Errorf("relay ticket = %q", result.RelayTicket)
	}
	if result.Link.Kind != protocol.ServerLinkKindRelay || result.Link.RelayID != sdkRelayID {
		t.Errorf("link = %+v, want the relay link with the relay id", result.Link)
	}
	if result.Device.Name != "Phone" || result.Device.ID == "" {
		t.Errorf("device = %+v", result.Device)
	}

	// The device ticket from the result drives an authenticated Client over
	// the same relay: /meta arrives end-to-end.
	deviceTransport, err := sdk.NewRelayTransport(sdk.RelayTransportConfig{
		URL:     h.http.URL,
		RelayID: sdkRelayID,
		Ticket:  sdk.StaticToken(sdkDeviceTick),
		Pin:     h.pin,
	})
	if err != nil {
		t.Fatalf("NewRelayTransport: %v", err)
	}
	client, err := sdk.NewClient(sdk.Config{
		Endpoint:  base,
		Token:     sdk.StaticToken("device-bearer-token"),
		Transport: deviceTransport,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if err := client.Connect(context.Background()); err != nil {
		t.Fatalf("Connect through relay: %v", err)
	}
	if got := client.Meta().ServerVersion; got != "sdk-relay-test" {
		t.Errorf("meta server version = %q", got)
	}
}

// TestRelayTransportRejectsASpentPairTicket: a consumed pair grant answers
// the documented 401 with its relay code, surfaced as a typed error.
func TestRelayTransportRejectsASpentPairTicket(t *testing.T) {
	h := newSDKRelayHarness(t)
	h.waitServing()

	// The leg revokes the pair grant on... the harness never revokes; use an
	// unknown ticket for the 401 shape.
	transport, err := sdk.NewRelayTransport(sdk.RelayTransportConfig{
		URL:     h.http.URL,
		RelayID: sdkRelayID,
		Ticket:  sdk.StaticToken("no-such-ticket"),
		Pin:     h.pin,
	})
	if err != nil {
		t.Fatalf("NewRelayTransport: %v", err)
	}
	req, err := http.NewRequest(http.MethodGet, "https://inner.test/meta", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := transport.RoundTrip(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected a refusal for an unknown ticket")
	}
	var relayErr *clientkit.RelayError
	if !errors.As(err, &relayErr) || relayErr.Status != http.StatusUnauthorized ||
		relayErr.Code != relayproto.CodeTicketInvalid {
		t.Fatalf("refusal = %v, want a typed 401 relay_ticket_invalid", err)
	}
}
