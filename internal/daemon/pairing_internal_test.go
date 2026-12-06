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
	"github.com/ijkzen/artemis/internal/pairing"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// internalTestFingerprint is a canonical stand-in fingerprint for the meta
// these tests serve.
const internalTestFingerprint = "sha256:abababababababababababababababababababababababababababababababab"

// frozenClock is a mutable clock the service reads.
type frozenClock struct{ now time.Time }

func (c *frozenClock) Now() time.Time  { return c.now }
func (c *frozenClock) Set(t time.Time) { c.now = t }

// newPairingTestServer builds the generated server over a handler with a
// real pairing service on one store, without the auth middleware: the
// pairing endpoints under test here are reachable through the generated
// router alone.
func newPairingTestServer(t *testing.T, clk *frozenClock) *httptest.Server {
	t.Helper()
	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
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
	ts := httptest.NewServer(generated)
	t.Cleanup(ts.Close)
	return ts
}

func callPairing(t *testing.T, ts *httptest.Server, method, path, body string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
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

func TestPairingClaimRejectsExpiredCode(t *testing.T) {
	t.Parallel()

	clk := &frozenClock{now: time.Now().Truncate(time.Millisecond)}
	ts := newPairingTestServer(t, clk)

	status, grant := callPairing(t, ts, http.MethodPost, "/api/v1/pair", "")
	if status != http.StatusCreated {
		t.Fatalf("mint status = %d (%v), want 201", status, grant)
	}
	code, _ := grant["code"].(string)
	if code == "" {
		t.Fatalf("grant carries no code: %v", grant)
	}

	// Past the five minutes the code is expired, not unknown: the client
	// learns it arrived in time but held it too long.
	clk.Set(clk.now.Add(5*time.Minute + time.Millisecond))
	status, body := callPairing(t, ts, http.MethodPost, "/api/v1/pair/claim",
		`{"code":"`+code+`","name":"Phone"}`)
	if status != http.StatusBadRequest {
		t.Fatalf("expired claim status = %d (%v), want 400", status, body)
	}
	if got := body["error"].(map[string]any)["code"]; got != "pairing_code_expired" {
		t.Errorf("expired claim code = %v, want pairing_code_expired", got)
	}
}

func TestPairingClaimRejectsReuse(t *testing.T) {
	t.Parallel()

	clk := &frozenClock{now: time.Now().Truncate(time.Millisecond)}
	ts := newPairingTestServer(t, clk)

	status, grant := callPairing(t, ts, http.MethodPost, "/api/v1/pair", "")
	if status != http.StatusCreated {
		t.Fatalf("mint status = %d (%v), want 201", status, grant)
	}
	code, _ := grant["code"].(string)

	status, claim := callPairing(t, ts, http.MethodPost, "/api/v1/pair/claim",
		`{"code":"`+code+`","name":"Phone"}`)
	if status != http.StatusCreated {
		t.Fatalf("first claim status = %d (%v), want 201", status, claim)
	}
	token, _ := claim["token"].(string)
	if token == "" {
		t.Fatalf("claim carries no token: %v", claim)
	}

	// The second claim of the same code is rejected with a conflict, and the
	// device list does not grow.
	status, body := callPairing(t, ts, http.MethodPost, "/api/v1/pair/claim",
		`{"code":"`+code+`","name":"Again"}`)
	if status != http.StatusConflict {
		t.Fatalf("reuse claim status = %d (%v), want 409", status, body)
	}
	if got := body["error"].(map[string]any)["code"]; got != "pairing_code_used" {
		t.Errorf("reuse claim code = %v, want pairing_code_used", got)
	}
	status, devices := callPairing(t, ts, http.MethodGet, "/api/v1/devices", "")
	if status != http.StatusOK {
		t.Fatalf("list status = %d (%v), want 200", status, devices)
	}
	items, _ := devices["items"].([]any)
	if len(items) != 1 {
		t.Errorf("devices after reuse = %v, want exactly the first claim", items)
	}
}
