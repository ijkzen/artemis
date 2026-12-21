package daemon_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/protocol"
)

// pairClient posts JSON to one path of the full handler chain.
func pairClient(t *testing.T) *http.Client {
	t.Helper()
	client := &http.Client{}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func postPairJSON(t *testing.T, client *http.Client, base, path, token, body string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, base+path, bytes.NewReader([]byte(body)))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	decoded := map[string]any{}
	_ = json.Unmarshal(raw, &decoded)
	return resp.StatusCode, decoded
}

func getDevices(t *testing.T, client *http.Client, base, token string) (int, []any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, base+"/api/v1/devices", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET devices: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	var decoded struct {
		Items []any `json:"items"`
	}
	_ = json.Unmarshal(raw, &decoded)
	return resp.StatusCode, decoded.Items
}

func deleteDevice(t *testing.T, client *http.Client, base, token, id string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodDelete, base+"/api/v1/devices/"+id, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("DELETE device: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode
}

func errorCodeOf(t *testing.T, body map[string]any) string {
	t.Helper()
	envelope, ok := body["error"].(map[string]any)
	if !ok {
		t.Fatalf("no error envelope: %v", body)
	}
	code, _ := envelope["code"].(string)
	return code
}

// fullChainServer serves the complete handler chain (auth middleware, pair
// limiter included) over plain HTTP for the pairing tests. The daemon server
// is returned for its token, fingerprint, and endpoint.
func fullChainServer(t *testing.T, listen string) (*daemon.Server, *httptest.Server) {
	t.Helper()
	srv := startTestServer(t, daemon.Options{StateDir: t.TempDir(), Listen: listen})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts
}

func mintGrant(t *testing.T, ts *httptest.Server, client *http.Client, token, device string) map[string]any {
	t.Helper()
	status, grant := postPairJSON(t, client, ts.URL, "/api/v1/pair", token, "")
	if status != http.StatusCreated {
		t.Fatalf("%s mint status = %d (%v), want 201", device, status, grant)
	}
	return grant
}

func claimCode(t *testing.T, ts *httptest.Server, client *http.Client, code, name string) (int, map[string]any) {
	t.Helper()
	body := `{"code":"` + code + `","name":"` + name + `"}`
	return postPairJSON(t, client, ts.URL, "/api/v1/pair/claim", "", body)
}

func TestPairingLocalFirstThenSecondDevice(t *testing.T) {
	t.Parallel()

	srv, ts := fullChainServer(t, "127.0.0.1:0")
	client := pairClient(t)

	// The first device pairs locally: the local token mints the code, and the
	// payload carries the server identity, the fingerprint, the typed link,
	// and the QR and deep-link payload.
	grant := mintGrant(t, ts, client, srv.LocalToken(), "first")
	server, _ := grant["server"].(map[string]any)
	if server == nil || server["fingerprint"] != srv.Fingerprint() {
		t.Errorf("grant server = %v, want the server fingerprint", server)
	}
	link, _ := grant["link"].(map[string]any)
	if link == nil || link["kind"] != "direct" {
		t.Errorf("grant link = %v, want a direct link", link)
	}
	pairLink, _ := grant["pairLink"].(string)
	if pairLink == "" {
		t.Fatal("grant carries no pairLink")
	}
	payload, err := protocol.ParsePairLink(pairLink)
	if err != nil {
		t.Fatalf("ParsePairLink: %v", err)
	}
	if payload.Endpoint != srv.Endpoint() {
		t.Errorf("payload endpoint = %q, want %q", payload.Endpoint, srv.Endpoint())
	}
	if payload.Code != grant["code"] {
		t.Errorf("payload code = %q, want the minted code", payload.Code)
	}
	if payload.ProtocolMajor != 1 || payload.Version != protocol.PairLinkVersion {
		t.Errorf("payload = %+v", payload)
	}
	// The payload names this server: its host's hostname, the name the
	// claiming client's saved entry carries.
	if payload.ServerName == "" {
		t.Error("the minted payload carries no server name")
	}

	// The first device redeems its own code and receives a token.
	status, claim := claimCode(t, ts, client, grant["code"].(string), "Desktop")
	if status != http.StatusCreated {
		t.Fatalf("first claim status = %d (%v), want 201", status, claim)
	}
	firstToken, _ := claim["token"].(string)
	if firstToken == "" {
		t.Fatal("claim carries no token")
	}
	firstDevice, _ := claim["device"].(map[string]any)
	if firstDevice == nil || !strings.HasPrefix(firstDevice["id"].(string), "dev_") {
		t.Errorf("claim device = %v, want a dev_ ID", firstDevice)
	}
	if claim["server"].(map[string]any)["fingerprint"] != srv.Fingerprint() {
		t.Error("claim server identity does not carry the fingerprint")
	}

	// The token authenticates the enrolled device.
	status, devices := getDevices(t, client, ts.URL, firstToken)
	if status != http.StatusOK || len(devices) != 1 {
		t.Fatalf("devices with the first token = %d, %v; want 200 and one device", status, devices)
	}

	// A later device is enrolled by an existing device: the paired token
	// mints a code, and the new device redeems it exactly once.
	grant2 := mintGrant(t, ts, client, firstToken, "second")
	status, claim2 := claimCode(t, ts, client, grant2["code"].(string), "Phone")
	if status != http.StatusCreated {
		t.Fatalf("second claim status = %d (%v), want 201", status, claim2)
	}
	secondToken, _ := claim2["token"].(string)
	if secondToken == "" || secondToken == firstToken {
		t.Error("second claim token is missing or reused")
	}

	// The code is single use: the second redemption is rejected.
	status, reuse := claimCode(t, ts, client, grant2["code"].(string), "Phone")
	if status != http.StatusConflict || errorCodeOf(t, reuse) != "pairing_code_used" {
		t.Errorf("reuse status = %d (%v), want 409 pairing_code_used", status, reuse)
	}

	// Both devices are listed under the local token.
	status, devices = getDevices(t, client, ts.URL, srv.LocalToken())
	if status != http.StatusOK || len(devices) != 2 {
		t.Errorf("devices = %d, %v; want 200 and two devices", status, devices)
	}
}

func TestPairingMintRequiresAuth(t *testing.T) {
	t.Parallel()

	_, ts := fullChainServer(t, "127.0.0.1:0")
	client := pairClient(t)

	status, body := postPairJSON(t, client, ts.URL, "/api/v1/pair", "", "")
	if status != http.StatusUnauthorized || errorCodeOf(t, body) != "missing_token" {
		t.Errorf("unauthenticated mint = %d (%v), want 401 missing_token", status, body)
	}
	status, body = postPairJSON(t, client, ts.URL, "/api/v1/pair", "notatoken", "")
	if status != http.StatusUnauthorized || errorCodeOf(t, body) != "invalid_token" {
		t.Errorf("bad-token mint = %d (%v), want 401 invalid_token", status, body)
	}
	// The claim is public, so it never asks for a token.
	status, _ = postPairJSON(t, client, ts.URL, "/api/v1/pair/claim", "",
		`{"code":"0123456789abcdefghij0123456789abcdefghij012"}`)
	if status != http.StatusNotFound {
		t.Errorf("public claim with an unknown code = %d, want 404", status)
	}
}

func TestPairingRejectsBrowserOrigin(t *testing.T) {
	t.Parallel()

	_, ts := fullChainServer(t, "127.0.0.1:0")
	client := pairClient(t)

	for _, path := range []string{"/api/v1/pair", "/api/v1/pair/claim"} {
		req, err := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://evil.example")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s with Origin = %d, want 403", path, resp.StatusCode)
		}
	}
}

func TestPairingMintOutstandingLimit(t *testing.T) {
	t.Parallel()

	srv, ts := fullChainServer(t, "127.0.0.1:0")
	client := pairClient(t)
	local := srv.LocalToken()

	// The default outstanding cap is eight: the ninth mint is refused.
	for i := 0; i < 8; i++ {
		mintGrant(t, ts, client, local, fmt.Sprintf("mint-%d", i))
	}
	status, body := postPairJSON(t, client, ts.URL, "/api/v1/pair", local, "")
	if status != http.StatusTooManyRequests || errorCodeOf(t, body) != "pairing_code_limit" {
		t.Errorf("ninth mint = %d (%v), want 429 pairing_code_limit", status, body)
	}
}

func TestPairingClaimPerIPLimit(t *testing.T) {
	t.Parallel()

	_, ts := fullChainServer(t, "127.0.0.1:0")
	client := pairClient(t)

	// The per-IP bucket has a burst of ten: the eleventh claim from one
	// address is refused before any code lookup.
	for i := 0; i < 10; i++ {
		code := fmt.Sprintf("0123456789abcdefghij0123456789abcdefghij0%02d", i)
		status, body := claimCode(t, ts, client, code, "Phone")
		if status != http.StatusNotFound {
			t.Fatalf("claim %d status = %d (%v), want 404 unknown", i, status, body)
		}
	}
	status, body := claimCode(t, ts, client, "0123456789abcdefghij0123456789abcdefghij099", "Phone")
	if status != http.StatusTooManyRequests || errorCodeOf(t, body) != "too_many_requests" {
		t.Errorf("limited claim = %d (%v), want 429 too_many_requests", status, body)
	}
}

func TestPairingClaimPerCodeLimit(t *testing.T) {
	t.Parallel()

	_, ts := fullChainServer(t, "127.0.0.1:0")
	client := pairClient(t)

	// One code value gets its own bucket, so a stolen screenshot cannot be
	// replayed quickly. The IP bucket's burst is ten; the code bucket's is
	// three, so the fourth attempt on one code hits the code limit first.
	const code = "0123456789abcdefghij0123456789abcdefghij012"
	for i := 0; i < 3; i++ {
		status, _ := claimCode(t, ts, client, code, "Phone")
		if status != http.StatusNotFound {
			t.Fatalf("attempt %d status = %d, want 404 unknown", i, status)
		}
	}
	status, body := claimCode(t, ts, client, code, "Phone")
	if status != http.StatusTooManyRequests || errorCodeOf(t, body) != "too_many_requests" {
		t.Errorf("limited code attempt = %d (%v), want 429", status, body)
	}
}

func TestPairingDeviceRevocation(t *testing.T) {
	t.Parallel()

	srv, ts := fullChainServer(t, "127.0.0.1:0")
	client := pairClient(t)
	local := srv.LocalToken()

	grant := mintGrant(t, ts, client, local, "revocation")
	status, claim := claimCode(t, ts, client, grant["code"].(string), "Phone")
	if status != http.StatusCreated {
		t.Fatalf("claim status = %d (%v), want 201", status, claim)
	}
	device, _ := claim["device"].(map[string]any)
	token, _ := claim["token"].(string)
	deviceID, _ := device["id"].(string)

	// The device works until it is revoked.
	status, _ = getDevices(t, client, ts.URL, token)
	if status != http.StatusOK {
		t.Fatalf("device list with the new token = %d, want 200", status)
	}

	// Revocation requires no device authority: the local token revokes any
	// device, and a device may revoke itself.
	if status := deleteDevice(t, client, ts.URL, local, deviceID); status != http.StatusNoContent {
		t.Fatalf("revoke status = %d, want 204", status)
	}

	// The revoked token stops authenticating immediately.
	status, body := postPairJSON(t, client, ts.URL, "/api/v1/pair", token, "")
	if status != http.StatusUnauthorized || errorCodeOf(t, body) != "invalid_token" {
		t.Errorf("mint with revoked token = %d (%v), want 401 invalid_token", status, body)
	}

	// The row remains with its revocation timestamp, and the hash is gone:
	// the token can never come back.
	status, devices := getDevices(t, client, ts.URL, local)
	if status != http.StatusOK || len(devices) != 1 {
		t.Fatalf("devices after revocation = %d, %v; want 200 and one device", status, devices)
	}
	revoked := devices[0].(map[string]any)
	if revoked["revokedAt"] == nil {
		t.Errorf("revoked device = %v, want a revokedAt timestamp", revoked)
	}

	// A second delete removes the revoked row outright: the list loses it
	// for good.
	if status := deleteDevice(t, client, ts.URL, local, deviceID); status != http.StatusNoContent {
		t.Errorf("second delete status = %d, want 204", status)
	}
	status, devices = getDevices(t, client, ts.URL, local)
	if status != http.StatusOK || len(devices) != 0 {
		t.Fatalf("devices after the delete = %d, %v; want 200 and none", status, devices)
	}
	status = deleteDevice(t, client, ts.URL, local,
		"dev_00000000-0000-7000-8000-000000000000")
	if status != http.StatusNotFound {
		t.Errorf("delete unknown status = %d, want 404", status)
	}
}
