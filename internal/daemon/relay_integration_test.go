package daemon_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/relay"
	"github.com/ijkzen/artemis/protocol"
	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// integrationRelayID / integrationToken enroll the integration daemon at the
// test relay.
const (
	integrationRelayID = "rly_ABCDEFGHIJKLMNOPQRSTUV"
	integrationToken   = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
)

// relayHarness is a live relay service over one listener.
type relayHarness struct {
	service *relay.Service
	http    *httptest.Server
}

func newRelayHarness(t *testing.T) *relayHarness {
	t.Helper()
	service, err := relay.New(relay.Options{Config: &relay.Config{
		Listen:    "127.0.0.1:0",
		PublicURL: "wss://relay.example.com",
		Servers: []relay.ServerEntry{{
			RelayID:   integrationRelayID,
			Name:      "home-mac",
			TokenHash: integrationTokenHash(),
		}},
		Limits:  relay.DefaultLimits(),
		Metrics: relay.MetricsConfig{Listen: "127.0.0.1:9090"},
		Log:     relay.LogConfig{Level: "info", Format: "text"},
	}})
	if err != nil {
		t.Fatalf("relay.New: %v", err)
	}
	h := &relayHarness{service: service}
	h.http = httptest.NewServer(service.Handler())
	t.Cleanup(h.http.Close)
	service.SetReady(true)
	return h
}

func integrationTokenHash() [32]byte {
	return sha256.Sum256([]byte(integrationToken))
}

// TestDaemonRelayPairingEndToEnd is the full acceptance path: a daemon with
// a relay stanza registers at the relay, a device mints a code, claims it
// over the relay presenting the code as its ticket, receives the device
// token plus a relay ticket, and then reaches the API through end-to-end
// TLS. Deleting the device revokes the ticket's grant.
func TestDaemonRelayPairingEndToEnd(t *testing.T) {
	rh := newRelayHarness(t)

	configHome := t.TempDir()
	// The relay harness serves plain HTTP, so the stanza carries its ws://
	// form — the same vocabulary artemis-relay.jsonc's public_url allows.
	stanzaURL := strings.Replace(rh.http.URL, "http://", "ws://", 1)
	stanza := `{
		"relay": {
			"url": "` + stanzaURL + `",
			"relay_id": "` + integrationRelayID + `",
			"token": "` + integrationToken + `",
			"name": "home-mac"
		}
	}`
	if err := os.WriteFile(configHome+"/artemis.json", []byte(stanza), 0o600); err != nil {
		t.Fatalf("write stanza: %v", err)
	}

	srv := startTestServer(t, daemon.Options{
		StateDir:   t.TempDir(),
		ConfigHome: configHome,
		Listen:     "127.0.0.1:0",
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	// The leg registers control plus tunnel at the relay.
	waitRelayTunnels(t, rh, 1)

	// The mint happens locally: the link names the relay.
	local := testClient(t)
	resp, body := doJSON(t, local, http.MethodPost, srv.Endpoint()+"/api/v1/pair", srv.LocalToken())
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("mint status = %d (%s)", resp.StatusCode, body)
	}
	var grant struct {
		Code string `json:"code"`
		Link struct {
			Kind    string `json:"kind"`
			RelayID string `json:"relayId"`
		} `json:"link"`
		PairLink string `json:"pairLink"`
	}
	if err := json.Unmarshal(body, &grant); err != nil {
		t.Fatalf("decode grant: %v (%s)", err, body)
	}
	if grant.Link.Kind != "relay" || grant.Link.RelayID != integrationRelayID {
		t.Fatalf("mint link = %+v, want the relay link", grant.Link)
	}
	// The version 2 payload carries the relay's connection path, so the
	// joining device dials the relay with the code as its ticket.
	for _, field := range []string{"relay=1", "relayID=" + integrationRelayID} {
		if !strings.Contains(grant.PairLink, field) {
			t.Errorf("pairLink = %q, misses %q", grant.PairLink, field)
		}
	}

	// The claiming device presents the code as its relay ticket: one inner
	// pinned-TLS connection through the relay carries the claim.
	pin, err := protocol.ParseFingerprint(srv.Fingerprint())
	if err != nil {
		t.Fatalf("pin: %v", err)
	}
	claim := claimThroughRelay(t, rh, pin, grant.Code)
	if claim.Token == "" || claim.RelayTicket == "" {
		t.Fatalf("claim = %+v, want a device token and a relay ticket", claim)
	}
	if claim.Link.Kind != "relay" || claim.Link.RelayID != integrationRelayID {
		t.Errorf("claim link = %+v, want the relay link", claim.Link)
	}

	// The device ticket carries authenticated API traffic through the relay.
	client := relayDeviceClient(t, rh, pin, claim.RelayTicket)
	resp, body = doJSON(t, client, http.MethodGet, srv.Endpoint()+"/api/v1/workspaces", claim.Token)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("device call over relay = %d (%s)", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"items"`) {
		t.Errorf("workspaces body = %s", body)
	}

	// Deleting the device revokes its grant: a new relay connect with the
	// ticket is refused 403 relay_grant_revoked, and the device token is
	// dead at the API.
	delResp, delBody := doJSON(t, local, http.MethodDelete,
		srv.Endpoint()+"/api/v1/devices/"+claim.DeviceID, srv.LocalToken())
	if delResp.StatusCode != http.StatusNoContent && delResp.StatusCode != http.StatusOK {
		t.Fatalf("device delete = %d (%s)", delResp.StatusCode, delBody)
	}
	// The revoke rides the control socket and the relay applies it
	// asynchronously, so one dial right after the delete can still be
	// admitted. Poll fresh dials until the refusal, the way clientkit's
	// transport test settles the same push.
	deadline := time.Now().Add(5 * time.Second)
	for {
		status, code := refusedConnect(t, rh, claim.RelayTicket)
		if status == http.StatusForbidden && code == relayproto.CodeGrantRevoked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("revoked ticket connect = %d %s, want 403 relay_grant_revoked", status, code)
		}
		time.Sleep(10 * time.Millisecond)
	}
	resp, body = doJSON(t, local, http.MethodGet, srv.Endpoint()+"/api/v1/workspaces", claim.Token)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked device API call = %d (%s), want 401", resp.StatusCode, body)
	}
}

// claimResult is what one relay pairing returned.
type claimResult struct {
	Token       string
	RelayTicket string
	DeviceID    string
	Link        struct {
		Kind    string `json:"kind"`
		RelayID string `json:"relayId"`
	}
}

// claimThroughRelay opens one relay connect with the pairing code as its
// ticket, layers pinned TLS over it, and redeems the code.
func claimThroughRelay(t *testing.T, rh *relayHarness, pin [32]byte, code string) claimResult {
	t.Helper()
	ws := dialRelayConnect(t, rh, code, "the pairing code's relay connect")
	t.Cleanup(func() { _ = ws.Close(websocket.StatusNormalClosure, "") })
	client := pinnedThroughWS(t, ws, pin)

	payload, _ := json.Marshal(map[string]any{"code": code, "name": "Phone"})
	req, err := http.NewRequest(http.MethodPost, "https://inner.test/api/v1/pair/claim", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("build claim: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	claimResp, err := client.Do(req)
	if err != nil {
		t.Fatalf("claim through relay: %v", err)
	}
	defer func() { _ = claimResp.Body.Close() }()
	raw, err := io.ReadAll(claimResp.Body)
	if err != nil {
		t.Fatalf("read claim: %v", err)
	}
	if claimResp.StatusCode != http.StatusCreated {
		t.Fatalf("claim status = %d (%s)", claimResp.StatusCode, raw)
	}
	var decoded struct {
		Token       string `json:"token"`
		RelayTicket string `json:"relayTicket"`
		Link        struct {
			Kind    string `json:"kind"`
			RelayID string `json:"relayId"`
		} `json:"link"`
		Device struct {
			ID string `json:"id"`
		} `json:"device"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode claim: %v (%s)", err, raw)
	}
	return claimResult{
		Token: decoded.Token, RelayTicket: decoded.RelayTicket,
		DeviceID: decoded.Device.ID, Link: decoded.Link,
	}
}

// relayDeviceClient returns a client whose calls ride the relay with the
// device ticket and pin their TLS to the daemon's certificate.
func relayDeviceClient(t *testing.T, rh *relayHarness, pin [32]byte, ticket string) *http.Client {
	t.Helper()
	ws := dialRelayConnect(t, rh, ticket, "the device ticket's relay connect")
	t.Cleanup(func() { _ = ws.Close(websocket.StatusNormalClosure, "") })
	return pinnedThroughWS(t, ws, pin)
}

// dialRelayConnect opens one /v1/connect WebSocket with the ticket and fails
// the test on a refusal.
func dialRelayConnect(t *testing.T, rh *relayHarness, ticket, what string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	ws, resp, err := websocket.Dial(ctx, rh.http.URL+relayproto.PathConnect,
		&websocket.DialOptions{HTTPHeader: newRelayHeader(ticket), Subprotocols: []string{relayproto.Subprotocol}})
	if err != nil {
		body := ""
		if resp != nil && resp.Body != nil {
			raw, _ := io.ReadAll(resp.Body)
			body = string(raw)
		}
		t.Fatalf("%s: %v (body %s)", what, err, body)
	}
	return ws
}

// pinnedThroughWS wraps one relay WebSocket in pinned TLS 1.3: the inner
// connection verifies the daemon's certificate against the pin and no other
// name.
func pinnedThroughWS(t *testing.T, ws *websocket.Conn, pin [32]byte) *http.Client {
	t.Helper()
	nc := websocket.NetConn(context.Background(), ws, websocket.MessageBinary)
	tlsConn := tls.Client(nc, &tls.Config{
		MinVersion:         tls.VersionTLS13,
		NextProtos:         []string{"http/1.1"},
		InsecureSkipVerify: true,
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 {
				return errors.New("the relay stream carried no certificate")
			}
			if got := sha256.Sum256(state.PeerCertificates[0].Raw); got != pin {
				return errors.New("certificate pin mismatch")
			}
			return nil
		},
	})
	return &http.Client{
		Transport: &http.Transport{
			DialTLSContext:    func(context.Context, string, string) (net.Conn, error) { return tlsConn, nil },
			ForceAttemptHTTP2: false,
		},
	}
}

// waitRelayTunnels polls until the relay reports the given tunnel count.
func waitRelayTunnels(t *testing.T, rh *relayHarness, want int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, tunnels, _, _ := rh.service.Gauge()
		if tunnels == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("relay tunnels = %d, want %d", tunnels, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// refusedConnect reports a refused relay connect's status and code.
func refusedConnect(t *testing.T, rh *relayHarness, ticket string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws, resp, err := websocket.Dial(ctx, rh.http.URL+relayproto.PathConnect,
		&websocket.DialOptions{HTTPHeader: newRelayHeader(ticket), Subprotocols: []string{relayproto.Subprotocol}})
	if err == nil {
		_ = ws.Close(websocket.StatusNormalClosure, "")
		return 0, ""
	}
	if resp == nil {
		return 0, ""
	}
	body, _ := io.ReadAll(resp.Body)
	if decoded, decodeErr := relayproto.DecodeError(body); decodeErr == nil {
		return resp.StatusCode, decoded.Code
	}
	return resp.StatusCode, ""
}

func newRelayHeader(ticket string) http.Header {
	header := http.Header{}
	header.Set("Authorization", "Bearer "+ticket)
	header.Set(relayproto.HeaderRelayID, integrationRelayID)
	header.Set(relayproto.HeaderVersion, "1")
	return header
}

// TestDaemonRelayPatchSwapsTheLeg is the patch's acceptance path: a server
// without a stanza pairs direct, the relay patch writes the stanza and the
// leg registers at once — /meta gains the capability, a mint offers the
// relay link with its version 2 payload, and a claim through the relay
// enrolls with its long-lived ticket.
func TestDaemonRelayPatchSwapsTheLeg(t *testing.T) {
	rh := newRelayHarness(t)
	srv := startTestServer(t, daemon.Options{
		StateDir:   t.TempDir(),
		ConfigHome: t.TempDir(),
		Listen:     "127.0.0.1:0",
		Logger:     slog.New(slog.NewTextHandler(os.Stderr, nil)),
	})

	// Direct meanwhile: /meta names no relay, and the patch endpoint is
	// the only writer.
	local := testClient(t)
	resp, body := doJSON(t, local, http.MethodGet, srv.Endpoint()+"/meta", srv.LocalToken())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("meta status = %d (%s)", resp.StatusCode, body)
	}
	if strings.Contains(string(body), `"relay"`) {
		t.Fatalf("a server without a stanza advertises the relay: %s", body)
	}

	stanzaURL := strings.Replace(rh.http.URL, "http://", "ws://", 1)
	patch := map[string]any{
		"url": stanzaURL, "relayId": integrationRelayID, "token": integrationToken,
	}
	resp, body = doJSONBody(t, local, http.MethodPatch, srv.Endpoint()+"/api/v1/relay", srv.LocalToken(), patch)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("relay patch = %d (%s)", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"url"`) || strings.Contains(string(body), integrationToken) {
		t.Errorf("relay patch answer = %s, want the stanza without its token", body)
	}

	// The leg registers control plus tunnel at the relay, and the meta's
	// capabilities follow.
	waitRelayTunnels(t, rh, 1)
	resp, body = doJSON(t, local, http.MethodGet, srv.Endpoint()+"/meta", srv.LocalToken())
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"relay"`) {
		t.Fatalf("meta after the patch = %d (%s), want the relay capability", resp.StatusCode, body)
	}

	resp, body = doJSON(t, local, http.MethodPost, srv.Endpoint()+"/api/v1/pair", srv.LocalToken())
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("mint status = %d (%s)", resp.StatusCode, body)
	}
	var grant struct {
		Code string `json:"code"`
		Link struct {
			Kind string `json:"kind"`
		} `json:"link"`
		PairLink string `json:"pairLink"`
	}
	if err := json.Unmarshal(body, &grant); err != nil {
		t.Fatalf("decode grant: %v (%s)", err, body)
	}
	if grant.Link.Kind != "relay" || !strings.Contains(grant.PairLink, "relay=1") {
		t.Fatalf("mint = %+v payload %q, want the relay link and payload", grant.Link, grant.PairLink)
	}

	pin, err := protocol.ParseFingerprint(srv.Fingerprint())
	if err != nil {
		t.Fatalf("pin: %v", err)
	}
	claim := claimThroughRelay(t, rh, pin, grant.Code)
	if claim.Token == "" || claim.RelayTicket == "" {
		t.Fatalf("claim = %+v, want a device token and a relay ticket", claim)
	}

	// The configuration survives: the stanza is in the global document the
	// server reads, and a restart would come up over the relay.
	if resp, body = doJSON(t, local, http.MethodGet, srv.Endpoint()+"/api/v1/config", srv.LocalToken()); resp.StatusCode != http.StatusOK {
		t.Fatalf("config after the patch = %d", resp.StatusCode)
	}
	if !strings.Contains(string(body), `"relay"`) {
		t.Errorf("the patched stanza never reached the configuration: %s", body)
	}
}

// TestDaemonRelayPatchPreservesTokenAndClearsStanza protects the stanza
// lifecycle beyond first-time setup: an omitted token on a non-empty stanza
// keeps the stored write-only token, an empty object removes the stanza and
// stops the leg (tunnels drop, /meta drops relay, artemis.jsonc drops the
// stanza), and tokenless setup without a stored token still fails 400.
func TestDaemonRelayPatchPreservesTokenAndClearsStanza(t *testing.T) {
	t.Parallel()
	rh := newRelayHarness(t)
	configHome := t.TempDir()
	srv := startTestServer(t, daemon.Options{
		StateDir:   t.TempDir(),
		ConfigHome: configHome,
		Listen:     "127.0.0.1:0",
		Logger:     slog.New(slog.NewTextHandler(os.Stderr, nil)),
	})
	local := testClient(t)
	stanzaURL := strings.Replace(rh.http.URL, "http://", "ws://", 1)

	readRelayStanza := func() map[string]any {
		raw, err := os.ReadFile(filepath.Join(configHome, "artemis.jsonc"))
		if err != nil {
			t.Fatalf("read artemis.jsonc: %v", err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("decode artemis.jsonc: %v", err)
		}
		m, _ := doc["relay"].(map[string]any)
		return m
	}

	// Unconfigured server cannot apply a non-empty stanza with no token.
	resp, body := doJSONBody(t, local, http.MethodPatch, srv.Endpoint()+"/api/v1/relay", srv.LocalToken(),
		map[string]any{"url": stanzaURL, "relayId": integrationRelayID})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "config_invalid") {
		t.Fatalf("tokenless initial patch = %d (%s), want 400 config_invalid", resp.StatusCode, body)
	}

	// Configure once: leg comes up and token lands in artemis.jsonc.
	resp, body = doJSONBody(t, local, http.MethodPatch, srv.Endpoint()+"/api/v1/relay", srv.LocalToken(),
		map[string]any{"url": stanzaURL, "relayId": integrationRelayID, "token": integrationToken, "pairLink": "relay"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("initial relay patch = %d (%s)", resp.StatusCode, body)
	}
	waitRelayTunnels(t, rh, 1)
	if got := readRelayStanza()["token"]; got != integrationToken {
		t.Fatalf("stored token after initial patch mismatch")
	}

	// Tokenless non-empty patch preserves the stored token and keeps the leg up.
	resp, body = doJSONBody(t, local, http.MethodPatch, srv.Endpoint()+"/api/v1/relay", srv.LocalToken(),
		map[string]any{"url": stanzaURL, "relayId": integrationRelayID, "name": "renamed-home"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("token-preserving patch = %d (%s)", resp.StatusCode, body)
	}
	if strings.Contains(string(body), integrationToken) {
		t.Errorf("patch response leaked token: %s", body)
	}
	if got := readRelayStanza()["token"]; got != integrationToken {
		t.Fatalf("stored token was replaced or lost on blank token patch: got %v", got)
	}
	waitRelayTunnels(t, rh, 1)

	// Empty object clears the stanza: response not configured, tunnel drops,
	// /meta drops relay, artemis.jsonc drops the stanza.
	resp, body = doJSONBody(t, local, http.MethodPatch, srv.Endpoint()+"/api/v1/relay", srv.LocalToken(), map[string]any{})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"configured":false`) {
		t.Fatalf("clear patch = %d (%s), want 200 configured:false", resp.StatusCode, body)
	}
	waitRelayTunnels(t, rh, 0)
	resp, body = doJSON(t, local, http.MethodGet, srv.Endpoint()+"/meta", srv.LocalToken())
	if resp.StatusCode != http.StatusOK || strings.Contains(string(body), `"relay"`) {
		t.Errorf("cleared server meta = %d (%s), want no relay capability", resp.StatusCode, body)
	}
	if m := readRelayStanza(); len(m) != 0 {
		t.Errorf("cleared artemis.jsonc relay stanza = %v, want absent", m)
	}

	// Once cleared there is no stored token to reuse, so omitting token fails 400 again.
	resp, body = doJSONBody(t, local, http.MethodPatch, srv.Endpoint()+"/api/v1/relay", srv.LocalToken(),
		map[string]any{"url": stanzaURL, "relayId": integrationRelayID})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "config_invalid") {
		t.Errorf("tokenless patch after clear = %d (%s), want 400 config_invalid", resp.StatusCode, body)
	}
}
