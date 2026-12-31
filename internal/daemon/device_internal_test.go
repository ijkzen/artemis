package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/auth"
	"github.com/ijkzen/artemis/internal/pairing"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// The device routes behind the real auth middleware: two paired devices
// hold their own tokens, and the local token acts as the operator. The
// tests here prove who may rename whom and who may report whose facts.

type deviceCredential struct {
	id    string
	token string
	name  string
}

// newDeviceTestServer builds the generated server behind the local token's
// middleware and enrolls two devices the test can authenticate as.
func newDeviceTestServer(t *testing.T) (*httptest.Server, *pairing.Service, deviceCredential, deviceCredential, string) {
	t.Helper()
	ctx := context.Background()
	clk := &frozenClock{now: time.Now().Truncate(time.Millisecond)}
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	localToken, err := auth.LoadOrCreateLocalToken(t.TempDir())
	if err != nil {
		t.Fatalf("LoadOrCreateLocalToken: %v", err)
	}
	service := pairing.New(pairing.Options{Store: store, Now: clk.Now})
	handler := NewHandler(store, protocol.Meta{
		ProtocolVersion:    protocol.ProtocolVersion,
		MinClientVersion:   protocol.MinClientVersion,
		EventSchemaVersion: protocol.EventSchemaVersion,
		Capabilities:       []string{},
		ServerVersion:      "test",
		Fingerprint:        internalTestFingerprint,
	}, nil, agent.New(store, agent.Options{}), nil, false,
		WithPairing(service), WithEndpoint("https://127.0.0.1:8443"))
	generated, err := protocol.NewServer(handler)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(localToken.Middleware(generated, service))
	t.Cleanup(ts.Close)

	first, second := enrollTestDevice(t, ctx, service, "Phone A"), enrollTestDevice(t, ctx, service, "Phone B")
	return ts, service, first, second, localToken.Value()
}

// enrollTestDevice mints and claims one device the test authenticates with.
func enrollTestDevice(t *testing.T, ctx context.Context, service *pairing.Service, name string) deviceCredential {
	t.Helper()
	issued, err := service.Issue(ctx, "")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	claimed, err := service.Claim(ctx, issued.Code, name, state.DeviceMetadata{})
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	return deviceCredential{id: claimed.Device.ID, token: claimed.Token, name: claimed.Device.Name}
}

// callDevice posts one device-route request with a bearer token and decodes
// the error envelope when one arrives.
func callDevice(t *testing.T, ts *httptest.Server, method, path, body, token string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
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

func wireErrorCode(t *testing.T, body map[string]any) string {
	t.Helper()
	errEnvelope, _ := body["error"].(map[string]any)
	code, _ := errEnvelope["code"].(string)
	return code
}

// TestUpdateDeviceRenamesAnyDeviceButGuardsMetadata proves the rename
// follows the revoke trust model — any device renames any device, the local
// token renames any device — while the metadata stays self-reported: a
// device may refresh only its own facts.
func TestUpdateDeviceRenamesAnyDeviceButGuardsMetadata(t *testing.T) {
	t.Parallel()

	ts, service, first, second, localToken := newDeviceTestServer(t)
	path := "/api/v1/devices/" + second.id

	// A device renames another device, exactly like it may revoke it.
	status, body := callDevice(t, ts, http.MethodPatch, path, `{"name":"Renamed B"}`, first.token)
	if status != http.StatusOK {
		t.Fatalf("cross rename status = %d (%v), want 200", status, body)
	}
	device, err := service.Device(context.Background(), second.id)
	if err != nil {
		t.Fatalf("Device: %v", err)
	}
	if device.Name != "Renamed B" {
		t.Errorf("name = %q, want Renamed B", device.Name)
	}

	// The local operator renames any device.
	status, body = callDevice(t, ts, http.MethodPatch, path, `{"name":"Operator B"}`, localToken)
	if status != http.StatusOK {
		t.Fatalf("local rename status = %d (%v), want 200", status, body)
	}

	// Metadata is self-reported: another device's facts are not the
	// caller's to describe.
	status, body = callDevice(t, ts, http.MethodPatch, path,
		`{"device":{"os":"linux"}}`, first.token)
	if status != http.StatusForbidden {
		t.Fatalf("foreign metadata status = %d (%v), want 403", status, body)
	}
	if code := wireErrorCode(t, body); code != "device_metadata_forbidden" {
		t.Errorf("foreign metadata code = %q, want device_metadata_forbidden", code)
	}
	status, _ = callDevice(t, ts, http.MethodPatch, path, `{"device":{"os":"linux"}}`, localToken)
	if status != http.StatusForbidden {
		t.Fatalf("local metadata status = %d, want 403: the operator is no device", status)
	}

	// A device reports its own facts.
	status, body = callDevice(t, ts, http.MethodPatch, path,
		`{"device":{"os":"linux","osVersion":"6.8","arch":"amd64","hostname":"b.local","appVersion":"1.0","clientKind":"desktop"}}`,
		second.token)
	if status != http.StatusOK {
		t.Fatalf("own metadata status = %d (%v), want 200", status, body)
	}
	device, err = service.Device(context.Background(), second.id)
	if err != nil {
		t.Fatalf("Device: %v", err)
	}
	if device.Metadata.Os != "linux" || device.Metadata.Hostname != "b.local" ||
		device.Metadata.ClientKind != "desktop" {
		t.Errorf("metadata = %+v, want the self-reported facts", device.Metadata)
	}
	if got, ok := body["metadata"].(map[string]any); !ok || got["hostname"] != "b.local" {
		t.Errorf("response metadata = %v, want the stored set", body["metadata"])
	}
}

// TestUpdateDeviceRefusesEmptyBodiesAndUnknownDevices proves the guard
// rails: a body that changes nothing is invalid, and an unknown device is
// not found.
func TestUpdateDeviceRefusesEmptyBodiesAndUnknownDevices(t *testing.T) {
	t.Parallel()

	ts, _, first, _, _ := newDeviceTestServer(t)
	self := "/api/v1/devices/" + first.id

	status, body := callDevice(t, ts, http.MethodPatch, self, `{}`, first.token)
	if status != http.StatusBadRequest {
		t.Fatalf("empty body status = %d (%v), want 400", status, body)
	}
	status, body = callDevice(t, ts, http.MethodPatch,
		"/api/v1/devices/dev_01900000-0000-7000-8000-0000000000ff", `{"name":"X"}`, first.token)
	if status != http.StatusNotFound {
		t.Fatalf("unknown device status = %d (%v), want 404", status, body)
	}
	if code := wireErrorCode(t, body); code != "device_not_found" {
		t.Errorf("unknown device code = %q, want device_not_found", code)
	}
	status, body = callDevice(t, ts, http.MethodPatch, self, `{"name":"`+strings.Repeat("x", 65)+`"}`, first.token)
	if status != http.StatusBadRequest {
		t.Fatalf("overlong name status = %d (%v), want 400", status, body)
	}
	if code := wireErrorCode(t, body); code != "device_name_invalid" {
		t.Errorf("overlong name code = %q, want device_name_invalid", code)
	}
}

// TestClaimCarriesTheDeviceMetadata proves the claim's optional metadata
// lands on the device row the list reports, and an absent object stores
// none.
func TestClaimCarriesTheDeviceMetadata(t *testing.T) {
	t.Parallel()

	clk := &frozenClock{now: time.Now().Truncate(time.Millisecond)}
	ts := newPairingTestServer(t, clk)

	status, grant := callPairing(t, ts, http.MethodPost, "/api/v1/pair", "")
	if status != http.StatusCreated {
		t.Fatalf("mint status = %d (%v), want 201", status, grant)
	}
	code, _ := grant["code"].(string)
	status, claim := callPairing(t, ts, http.MethodPost, "/api/v1/pair/claim",
		`{"code":"`+code+`","device":{"os":"darwin","hostname":"studio.local","clientKind":"desktop"}}`)
	if status != http.StatusCreated {
		t.Fatalf("claim status = %d (%v), want 201", status, claim)
	}
	if device, ok := claim["device"].(map[string]any); !ok || device["metadata"].(map[string]any)["hostname"] != "studio.local" {
		t.Errorf("claim device = %v, want the reported metadata", claim["device"])
	}

	status, mint := callPairing(t, ts, http.MethodPost, "/api/v1/pair", "")
	if status != http.StatusCreated {
		t.Fatalf("second mint status = %d (%v), want 201", status, mint)
	}
	code, _ = mint["code"].(string)
	status, claim = callPairing(t, ts, http.MethodPost, "/api/v1/pair/claim", `{"code":"`+code+`"}`)
	if status != http.StatusCreated {
		t.Fatalf("bare claim status = %d (%v), want 201", status, claim)
	}
	if device, ok := claim["device"].(map[string]any); ok {
		if _, hasMetadata := device["metadata"]; hasMetadata {
			t.Errorf("bare claim device = %v, want no metadata", device)
		}
	}
}

// TestPairingMintFlavorsOnADirectServer proves the flavor body: a direct
// server mints the direct link with its payload for both the default and
// the explicit direct flavor, and refuses the relay flavor with
// relay_not_configured.
func TestPairingMintFlavorsOnADirectServer(t *testing.T) {
	t.Parallel()

	clk := &frozenClock{now: time.Now().Truncate(time.Millisecond)}
	ts := newPairingTestServer(t, clk)

	status, grant := callPairing(t, ts, http.MethodPost, "/api/v1/pair", "")
	if status != http.StatusCreated {
		t.Fatalf("default mint status = %d (%v), want 201", status, grant)
	}
	link, _ := grant["link"].(map[string]any)
	if link["kind"] != string(protocol.ServerLinkKindDirect) {
		t.Errorf("default link = %v, want direct", link)
	}
	if _, hasPayload := grant["pairLink"]; !hasPayload {
		t.Errorf("default mint carries no pairLink: %v", grant)
	}

	status, grant = callPairing(t, ts, http.MethodPost, "/api/v1/pair", `{"link":"direct"}`)
	if status != http.StatusCreated {
		t.Fatalf("direct mint status = %d (%v), want 201", status, grant)
	}
	if link, _ := grant["link"].(map[string]any); link["kind"] != string(protocol.ServerLinkKindDirect) {
		t.Errorf("direct link = %v, want direct", link)
	}

	status, body := callPairing(t, ts, http.MethodPost, "/api/v1/pair", `{"link":"relay"}`)
	if status != http.StatusConflict {
		t.Fatalf("relay mint status = %d (%v), want 409", status, body)
	}
	if code := wireErrorCode(t, body); code != "relay_not_configured" {
		t.Errorf("relay mint code = %q, want relay_not_configured", code)
	}
}

// TestDeviceWireModelAndCustomNameRoundTrip proves GET /devices and PATCH
// responses expose metadata.model and nameCustom, that manual rename flips
// nameCustom on, and that later self-metadata reports never clear it.
func TestDeviceWireModelAndCustomNameRoundTrip(t *testing.T) {
	t.Parallel()

	ts, service, first, _, localToken := newDeviceTestServer(t)
	ctx := context.Background()
	issued, err := service.Issue(ctx, first.id)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	claimed, err := service.Claim(ctx, issued.Code, "Xiaomi 17", state.DeviceMetadata{
		Os: "android", OsVersion: "17", Model: "Xiaomi 17", ClientKind: "mobile",
	})
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	id := claimed.Device.ID
	path := "/api/v1/devices/" + id

	readListItem := func() map[string]any {
		t.Helper()
		status, body := callDevice(t, ts, http.MethodGet, "/api/v1/devices", "", localToken)
		if status != http.StatusOK {
			t.Fatalf("GET /devices status = %d (%v)", status, body)
		}
		items, _ := body["items"].([]any)
		for _, raw := range items {
			item, _ := raw.(map[string]any)
			if item != nil && item["id"] == id {
				return item
			}
		}
		t.Fatalf("claimed device %s missing from GET /devices: %v", id, body)
		return nil
	}
	metadataOf := func(item map[string]any) map[string]any {
		t.Helper()
		meta, _ := item["metadata"].(map[string]any)
		if meta == nil {
			t.Fatalf("device item carries no metadata object: %v", item)
		}
		return meta
	}

	item := readListItem()
	if custom, ok := item["nameCustom"].(bool); !ok || custom {
		t.Errorf("initial nameCustom = %v (%v), want explicit false", item["nameCustom"], ok)
	}
	if meta := metadataOf(item); meta["model"] != "Xiaomi 17" || meta["osVersion"] != "17" {
		t.Errorf("initial wire metadata = %v, want model Xiaomi 17 and osVersion 17", meta)
	}

	// Self-reported model/version refresh keeps automatic naming state.
	status, body := callDevice(t, ts, http.MethodPatch, path,
		`{"device":{"os":"android","osVersion":"17.1","model":"Xiaomi 17 Ultra","clientKind":"mobile"}}`, claimed.Token)
	if status != http.StatusOK {
		t.Fatalf("metadata PATCH status = %d (%v)", status, body)
	}
	if body["nameCustom"] != false {
		t.Errorf("metadata PATCH nameCustom = %v, want false", body["nameCustom"])
	}
	if meta := metadataOf(body); meta["model"] != "Xiaomi 17 Ultra" || meta["osVersion"] != "17.1" {
		t.Errorf("metadata PATCH returned metadata = %v", meta)
	}

	// Manual rename marks nameCustom; a subsequent model refresh cannot erase it.
	status, body = callDevice(t, ts, http.MethodPatch, path, `{"name":"主力手机"}`, localToken)
	if status != http.StatusOK || body["nameCustom"] != true {
		t.Fatalf("rename status/body = %d %v, want nameCustom true", status, body)
	}
	status, body = callDevice(t, ts, http.MethodPatch, path,
		`{"device":{"os":"android","osVersion":"17.1","model":"Xiaomi 17 Pro","clientKind":"mobile"}}`, claimed.Token)
	if status != http.StatusOK || body["nameCustom"] != true {
		t.Fatalf("post-rename metadata PATCH = %d %v, want nameCustom still true", status, body)
	}
	item = readListItem()
	if item["name"] != "主力手机" || item["nameCustom"] != true || metadataOf(item)["model"] != "Xiaomi 17 Pro" {
		t.Errorf("final GET item = %v, want custom name preserved and model refreshed", item)
	}
}
