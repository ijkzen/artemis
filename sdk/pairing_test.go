package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/tlsutil"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

// testPairCode is the single code the fixture mints, in wire shape.
const testPairCode = "0123456789abcdefghij0123456789abcdefghij012"

// pairServer is a hand-rolled pairing endpoint: /meta is public, minting
// requires the local token, the claim is public, and the device list requires
// the token the claim returned. It records whether the probe sent a token.
type pairServer struct {
	mu       sync.Mutex
	identity *tlsutil.Identity
	url      string
	sawAuth  bool
	redeemed bool
	// claimFingerprint, when set, replaces the server fingerprint in the
	// claim response to test the pre-storage refusal.
	claimFingerprint string
}

func newPairServer(t *testing.T) (*pairServer, *httptest.Server) {
	t.Helper()
	identity, err := tlsutil.LoadOrCreate(t.TempDir(), []string{"127.0.0.1"})
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	fixture := &pairServer{identity: identity}
	mux := http.NewServeMux()
	mux.HandleFunc("/meta", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			fixture.mu.Lock()
			fixture.sawAuth = true
			fixture.mu.Unlock()
		}
		writeJSON(w, http.StatusOK, protocol.Meta{
			ProtocolVersion:    protocol.ProtocolVersion,
			MinClientVersion:   protocol.MinClientVersion,
			EventSchemaVersion: protocol.EventSchemaVersion,
			Capabilities:       []string{},
			ServerVersion:      "test",
			Fingerprint:        identity.Fingerprint(),
		})
	})
	mux.HandleFunc("/api/v1/pair", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer local-token" {
			writeError(w, http.StatusUnauthorized, "missing_token")
			return
		}
		payload, err := protocol.FormatPairLink(protocol.PairingPayload{
			Version:       protocol.PairLinkVersion,
			Endpoint:      fixture.url,
			Code:          testPairCode,
			Fingerprint:   identity.Fingerprint(),
			ProtocolMajor: 1,
		})
		if err != nil {
			t.Errorf("FormatPairLink: %v", err)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{
			"code":      testPairCode,
			"expiresAt": int64(0),
			"server":    fixture.serverIdentity(),
			"link":      fixture.link(),
			"pairLink":  payload,
		})
	})
	mux.HandleFunc("/api/v1/pair/claim", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var req protocol.ClaimPairingRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_body")
			return
		}
		if req.Code != testPairCode {
			writeError(w, http.StatusNotFound, "pairing_code_unknown")
			return
		}
		fixture.mu.Lock()
		mismatch := fixture.claimFingerprint
		redeemed := fixture.redeemed
		fixture.redeemed = true
		fixture.mu.Unlock()
		server := fixture.serverIdentity()
		if mismatch != "" {
			server["fingerprint"] = mismatch
		} else if redeemed {
			writeError(w, http.StatusConflict, "pairing_code_used")
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{
			"device": fixture.device(),
			"token":  "device-token-1",
			"server": server,
			"link":   fixture.link(),
		})
	})
	mux.HandleFunc("/api/v1/devices", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer device-token-1" {
			writeError(w, http.StatusUnauthorized, "invalid_token")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{fixture.device()}})
	})

	ts := httptest.NewUnstartedServer(mux)
	ts.TLS = identity.ServerConfig()
	ts.StartTLS()
	t.Cleanup(ts.Close)
	fixture.url = ts.URL
	return fixture, ts
}

func (f *pairServer) serverIdentity() map[string]any {
	return map[string]any{
		"endpoint":        f.url,
		"protocolVersion": protocol.ProtocolVersion,
		"serverVersion":   "test",
		"fingerprint":     f.identity.Fingerprint(),
	}
}

func (f *pairServer) device() map[string]any {
	return map[string]any{
		"id":        "dev_01900000-0000-7000-8000-000000000001",
		"name":      "Phone",
		"createdAt": int64(0),
	}
}

func (f *pairServer) link() map[string]any {
	return map[string]any{"kind": "direct", "endpoint": f.url}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"type": "invalid_request", "code": code,
			"message": code, "status": status,
		},
	})
}

func TestProbeReportsIdentityWithoutAuth(t *testing.T) {
	t.Parallel()

	fixture, ts := newPairServer(t)
	pin := mustPin(t, fixture)

	probe, err := sdk.Probe(context.Background(), ts.URL, pin)
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if probe.Fingerprint != fixture.identity.Fingerprint() {
		t.Errorf("probe fingerprint = %q", probe.Fingerprint)
	}
	if probe.ProtocolVersion != protocol.ProtocolVersion || probe.ServerVersion != "test" {
		t.Errorf("probe = %+v", probe)
	}
	if probe.Endpoint != ts.URL {
		t.Errorf("probe endpoint = %q, want %q", probe.Endpoint, ts.URL)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.sawAuth {
		t.Error("the probe sent an Authorization header; probing is unauthenticated")
	}
}

func TestPairRedeemsCodeAndReturnsCredentials(t *testing.T) {
	t.Parallel()

	fixture, ts := newPairServer(t)
	pin := mustPin(t, fixture)

	probe, err := sdk.Probe(context.Background(), ts.URL, pin)
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}

	pair, err := sdk.Pair(context.Background(), ts.URL, pin, testPairCode,
		sdk.PairOptions{Name: "Phone"})
	if err != nil {
		t.Fatalf("Pair: %v", err)
	}
	if pair.Token == "" || pair.Token == testPairCode {
		t.Errorf("pair token = %q", pair.Token)
	}
	if !strings.HasPrefix(string(pair.Device.ID), "dev_") || pair.Device.Name != "Phone" {
		t.Errorf("pair device = %+v", pair.Device)
	}
	if pair.Server.Fingerprint != probe.Fingerprint {
		t.Errorf("pair server = %+v, want the probed fingerprint", pair.Server)
	}
	if pair.Link.Kind != protocol.ServerLinkKindDirect {
		t.Errorf("pair link kind = %q, want direct", pair.Link.Kind)
	}

	// The credentials work: the caller stores the token and builds a client.
	client, err := sdk.NewClient(sdk.Config{
		Endpoint: ts.URL,
		Pin:      pin,
		Token:    sdk.StaticToken(pair.Token),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	devices, err := client.API().ListDevices(context.Background())
	if err != nil {
		t.Fatalf("ListDevices: %v", err)
	}
	if len(devices.Items) != 1 || devices.Items[0].Name != "Phone" {
		t.Errorf("devices = %+v", devices.Items)
	}
}

func TestPairRejectsUsedCode(t *testing.T) {
	t.Parallel()

	fixture, ts := newPairServer(t)
	pin := mustPin(t, fixture)

	if _, err := sdk.Pair(context.Background(), ts.URL, pin, testPairCode, sdk.PairOptions{}); err != nil {
		t.Fatalf("first Pair: %v", err)
	}
	_, err := sdk.Pair(context.Background(), ts.URL, pin, testPairCode, sdk.PairOptions{})
	apiErr := new(*sdk.APIError)
	_ = apiErr
	var typed *sdk.APIError
	if !errors.As(err, &typed) {
		t.Fatalf("second Pair error = %v, want *sdk.APIError", err)
	}
	if typed.Code != "pairing_code_used" {
		t.Errorf("code = %q, want pairing_code_used", typed.Code)
	}
}

func TestPairReportsUnknownCode(t *testing.T) {
	t.Parallel()

	fixture, ts := newPairServer(t)
	pin := mustPin(t, fixture)

	_, err := sdk.Pair(context.Background(), ts.URL, pin, strings.Repeat("x", 43), sdk.PairOptions{})
	var typed *sdk.APIError
	if !errors.As(err, &typed) {
		t.Fatalf("Pair error = %v, want *sdk.APIError", err)
	}
	if typed.Code != "pairing_code_unknown" {
		t.Errorf("code = %q, want pairing_code_unknown", typed.Code)
	}
}

func TestProbeRejectsWrongPin(t *testing.T) {
	t.Parallel()

	fixture, ts := newPairServer(t)
	pin := mustPin(t, fixture)
	pin[0] ^= 0xff

	_, err := sdk.Probe(context.Background(), ts.URL, pin)
	var mismatch *sdk.PinMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("Probe error = %v, want *sdk.PinMismatchError", err)
	}
	if mismatch.Actual != fixture.identity.Fingerprint() {
		t.Errorf("Actual = %q, want %q", mismatch.Actual, fixture.identity.Fingerprint())
	}
}

func TestPairRefusesFingerprintMismatchBeforeStoring(t *testing.T) {
	t.Parallel()

	fixture, ts := newPairServer(t)
	pin := mustPin(t, fixture)

	// The claim response names a different fingerprint: a MITM between the
	// QR and the claim. The SDK must refuse before returning the token.
	fixture.mu.Lock()
	fixture.claimFingerprint = "sha256:" + strings.Repeat("cd", 32)
	fixture.mu.Unlock()

	result, err := sdk.Pair(context.Background(), ts.URL, pin, testPairCode, sdk.PairOptions{})
	if !errors.As(err, new(*sdk.PinMismatchError)) {
		t.Fatalf("Pair error = %v (%v), want *sdk.PinMismatchError", err, result)
	}
	if result != nil && result.Token != "" {
		t.Error("Pair returned credentials alongside a pin mismatch")
	}
}

func TestPairRequiresPin(t *testing.T) {
	t.Parallel()

	_, ts := newPairServer(t)
	if _, err := sdk.Probe(context.Background(), ts.URL, [32]byte{}); err == nil {
		t.Error("Probe accepted an empty pin")
	}
	if _, err := sdk.Pair(context.Background(), ts.URL, [32]byte{}, testPairCode, sdk.PairOptions{}); err == nil {
		t.Error("Pair accepted an empty pin")
	}
}

func mustPin(t *testing.T, fixture *pairServer) [32]byte {
	t.Helper()
	pin, err := protocol.ParseFingerprint(fixture.identity.Fingerprint())
	if err != nil {
		t.Fatalf("ParseFingerprint: %v", err)
	}
	return pin
}
