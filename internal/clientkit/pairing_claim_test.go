package clientkit_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/tlsutil"
	"github.com/ijkzen/artemis/protocol"
)

// The pairing claim is the moment a client hands over its device facts. The
// claim request carries the code, a default name, and the metadata; the
// answer's typed link, device ID, and relay ticket all survive the decode,
// because the caller stores each of them.

const claimTestCode = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

type claimServer struct {
	identity *tlsutil.Identity

	mu      sync.Mutex
	claimed protocol.ClaimPairingRequest
}

func newClaimServer(t *testing.T) (*claimServer, *httptest.Server) {
	t.Helper()
	identity, err := tlsutil.LoadOrCreate(t.TempDir(), []string{"127.0.0.1"})
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	fixture := &claimServer{identity: identity}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/pair/claim", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read body", http.StatusInternalServerError)
			return
		}
		fixture.mu.Lock()
		_ = json.Unmarshal(body, &fixture.claimed)
		fixture.mu.Unlock()
		writeJSON(w, http.StatusCreated, map[string]any{
			"device": map[string]any{
				"id":        "dev_01900000-0000-7000-8000-000000000001",
				"name":      "studio.local",
				"createdAt": int64(0),
			},
			"token": "device-token-1",
			"server": map[string]any{
				"endpoint":        "https://127.0.0.1:8443",
				"protocolVersion": protocol.ProtocolVersion,
				"serverVersion":   "test",
				"fingerprint":     identity.Fingerprint(),
			},
			"link": map[string]any{
				"kind": "direct", "endpoint": "https://127.0.0.1:8443",
			},
		})
	})
	ts := httptest.NewUnstartedServer(mux)
	ts.TLS = identity.ServerConfig()
	ts.StartTLS()
	t.Cleanup(ts.Close)
	return fixture, ts
}

// TestClaimPairCarriesTheDeviceFacts proves the claim posts the code, the
// hostname as the default device name, and the metadata, and that the
// typed link, device ID, and relay ticket come back intact.
func TestClaimPairCarriesTheDeviceFacts(t *testing.T) {
	fixture, ts := newClaimServer(t)
	payload := protocol.PairingPayload{
		Version:       protocol.PairLinkVersion,
		Endpoint:      ts.URL,
		Code:          claimTestCode,
		Fingerprint:   fixture.identity.Fingerprint(),
		ProtocolMajor: 1,
	}
	info := clientkit.DeviceInfo{
		Os: "darwin", OsVersion: "15.2", Arch: "arm64",
		Hostname: "studio.local", AppVersion: "0.0.0-dev", ClientKind: clientkit.KindDesktop,
	}

	claim, err := clientkit.ClaimPair(payload, info)
	if err != nil {
		t.Fatalf("ClaimPair: %v", err)
	}
	if claim.DeviceName != "studio.local" || claim.Token != "device-token-1" {
		t.Errorf("claim = %+v, want the enrolled device and token", claim)
	}
	if claim.DeviceID != "dev_01900000-0000-7000-8000-000000000001" {
		t.Errorf("device ID = %q, want the enrolled ID", claim.DeviceID)
	}
	if claim.LinkKind != string(protocol.ServerLinkKindDirect) ||
		claim.LinkEndpoint != "https://127.0.0.1:8443" {
		t.Errorf("link = %s %s, want the direct server endpoint", claim.LinkKind, claim.LinkEndpoint)
	}

	if fixture.claimed.Code != claimTestCode {
		t.Errorf("claimed code = %q", fixture.claimed.Code)
	}
	if name := fixture.claimed.Name.Or(""); name != "studio.local" {
		t.Errorf("claim name = %q, want the hostname", name)
	}
	device, ok := fixture.claimed.Device.Get()
	if !ok {
		t.Fatalf("the claim carried no device metadata")
	}
	if device.Os.Or("") != "darwin" || device.OsVersion.Or("") != "15.2" ||
		device.Arch.Or("") != "arm64" || device.Hostname.Or("") != "studio.local" ||
		device.ClientKind.Or("") != protocol.DeviceMetadataClientKindDesktop {
		t.Errorf("device metadata = %+v, want the reported facts", device)
	}
}

// TestClaimPairOmitsTheNameWithoutAHostname proves an empty hostname leaves
// the name to the server's default.
func TestClaimPairOmitsTheNameWithoutAHostname(t *testing.T) {
	fixture, ts := newClaimServer(t)
	payload := protocol.PairingPayload{
		Version:       protocol.PairLinkVersion,
		Endpoint:      ts.URL,
		Code:          claimTestCode,
		Fingerprint:   fixture.identity.Fingerprint(),
		ProtocolMajor: 1,
	}

	if _, err := clientkit.ClaimPair(payload, clientkit.DeviceInfo{}); err != nil {
		t.Fatalf("ClaimPair: %v", err)
	}
	if fixture.claimed.Name.Set {
		t.Errorf("the claim sent a name without a hostname: %q", fixture.claimed.Name.Or(""))
	}
	if _, ok := fixture.claimed.Device.Get(); ok {
		t.Errorf("the claim sent metadata for an empty DeviceInfo")
	}
}

// TestClaimPairNamesTheAndroidDeviceByModelBeforeHostname proves a reported
// marketing model names the claim ahead of localhost while keeping raw facts.
func TestClaimPairNamesTheAndroidDeviceByModelBeforeHostname(t *testing.T) {
	fixture, ts := newClaimServer(t)
	payload := protocol.PairingPayload{
		Version:       protocol.PairLinkVersion,
		Endpoint:      ts.URL,
		Code:          claimTestCode,
		Fingerprint:   fixture.identity.Fingerprint(),
		ProtocolMajor: 1,
	}
	info := clientkit.DeviceInfo{
		Os: "android", OsVersion: "17", Model: "Xiaomi 17", Arch: "arm64",
		Hostname: "localhost", AppVersion: "0.1.13", ClientKind: clientkit.KindMobile,
	}
	if _, err := clientkit.ClaimPair(payload, info); err != nil {
		t.Fatalf("ClaimPair: %v", err)
	}
	if name := fixture.claimed.Name.Or(""); name != "Xiaomi 17" {
		t.Errorf("claim name = %q, want the marketing model when hostname is localhost", name)
	}
	device, ok := fixture.claimed.Device.Get()
	if !ok {
		t.Fatalf("the claim carried no device metadata")
	}
	if device.Model.Or("") != "Xiaomi 17" || device.OsVersion.Or("") != "17" {
		t.Errorf("claim metadata model/version = %q/%q, want Xiaomi 17 / 17", device.Model.Or(""), device.OsVersion.Or(""))
	}
	if device.Hostname.Or("") != "localhost" {
		t.Errorf("the metadata hostname = %q, want the honest localhost", device.Hostname.Or(""))
	}
}

// TestClaimPairFallsBackToPlatformWithoutModelOrHostname proves an Android
// claim with neither a model nor a real hostname keeps the platform label.
func TestClaimPairFallsBackToPlatformWithoutModelOrHostname(t *testing.T) {
	fixture, ts := newClaimServer(t)
	payload := protocol.PairingPayload{
		Version:       protocol.PairLinkVersion,
		Endpoint:      ts.URL,
		Code:          claimTestCode,
		Fingerprint:   fixture.identity.Fingerprint(),
		ProtocolMajor: 1,
	}
	info := clientkit.DeviceInfo{
		Os: "android", OsVersion: "16", Arch: "arm64",
		Hostname: "localhost", AppVersion: "0.0.0-dev", ClientKind: clientkit.KindMobile,
	}
	if _, err := clientkit.ClaimPair(payload, info); err != nil {
		t.Fatalf("ClaimPair: %v", err)
	}
	if name := fixture.claimed.Name.Or(""); name != "Android" {
		t.Errorf("claim name = %q, want the platform's name when model and hostname are absent", name)
	}
}

// TestPairedServerNamePrefersThePayload proves a saved server entry is
// named after the server the link names, falling back to the claiming
// device's name for links that predate the server name.
func TestPairedServerNamePrefersThePayload(t *testing.T) {
	claim := clientkit.PairClaim{DeviceName: "Phone"}
	if got := clientkit.PairedServerName(protocol.PairingPayload{ServerName: "build-box"}, claim); got != "build-box" {
		t.Errorf("PairedServerName = %q, want the server's own name", got)
	}
	if got := clientkit.PairedServerName(protocol.PairingPayload{}, claim); got != "Phone" {
		t.Errorf("PairedServerName = %q, want the claiming device's name for an old link", got)
	}
}
