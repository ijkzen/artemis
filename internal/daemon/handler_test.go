package daemon_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

const testFingerprint = "sha256:abababababababababababababababababababababababababababababababab"

func newTestServer(t *testing.T, meta protocol.Meta) *httptest.Server {
	t.Helper()

	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	srv, err := protocol.NewServer(daemon.NewHandler(store, meta, nil, agent.New(store, agent.Options{}), nil, false))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return ts
}

func getJSON(t *testing.T, url string) (int, http.Header, any) {
	t.Helper()

	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()

	var body any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode %s: %v", url, err)
	}
	return resp.StatusCode, resp.Header, body
}

func TestHealthEndpoint(t *testing.T) {
	t.Parallel()

	ts := newTestServer(t, testMeta())
	status, header, body := getJSON(t, ts.URL+"/health")

	if status != http.StatusOK {
		t.Errorf("status = %d, want %d", status, http.StatusOK)
	}
	if got := header.Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	want := map[string]any{"status": "ok"}
	if !reflect.DeepEqual(body, want) {
		t.Errorf("body = %#v, want %#v", body, want)
	}
}

func TestMetaEndpoint(t *testing.T) {
	t.Parallel()

	meta := protocol.Meta{
		ProtocolVersion:    "1.4",
		MinClientVersion:   "0.9.0",
		EventSchemaVersion: 7,
		Capabilities:       []string{"pty.v1", "relay.v1"},
		ServerVersion:      "1.2.3",
		Fingerprint:        testFingerprint,
	}
	ts := newTestServer(t, meta)
	status, header, body := getJSON(t, ts.URL+"/meta")

	if status != http.StatusOK {
		t.Errorf("status = %d, want %d", status, http.StatusOK)
	}
	if got := header.Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	want := map[string]any{
		"protocolVersion":    "1.4",
		"minClientVersion":   "0.9.0",
		"eventSchemaVersion": float64(7),
		"capabilities":       []any{"pty.v1", "relay.v1"},
		"serverVersion":      "1.2.3",
		"fingerprint":        testFingerprint,
	}
	if !reflect.DeepEqual(body, want) {
		t.Errorf("body = %#v, want %#v", body, want)
	}
}

func TestDefaultMetaMatchesProtocolConventions(t *testing.T) {
	t.Parallel()

	meta := testMeta()
	if got, want := meta.ProtocolVersion, protocol.ProtocolVersion; got != want {
		t.Errorf("ProtocolVersion = %q, want %q", got, want)
	}
	if got, want := meta.MinClientVersion, protocol.MinClientVersion; got != want {
		t.Errorf("MinClientVersion = %q, want %q", got, want)
	}
	if got, want := meta.EventSchemaVersion, protocol.EventSchemaVersion; got != want {
		t.Errorf("EventSchemaVersion = %d, want %d", got, want)
	}
	if meta.Capabilities == nil {
		t.Error("Capabilities is nil; it must encode as [] rather than null")
	}
	if !protocol.ValidFingerprint(meta.Fingerprint) {
		t.Errorf("Fingerprint = %q, want a sha256 fingerprint", meta.Fingerprint)
	}
}

func testMeta() protocol.Meta {
	return protocol.Meta{
		ProtocolVersion:    protocol.ProtocolVersion,
		MinClientVersion:   protocol.MinClientVersion,
		EventSchemaVersion: protocol.EventSchemaVersion,
		Capabilities:       []string{},
		ServerVersion:      "test",
		Fingerprint:        testFingerprint,
	}
}
