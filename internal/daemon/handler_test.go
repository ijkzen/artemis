package daemon_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/protocol"
)

const testFingerprint = "sha256:abababababababababababababababababababababababababababababababab"

func newTestServer(t *testing.T, info daemon.Info) *httptest.Server {
	t.Helper()

	srv, err := protocol.NewServer(daemon.NewHandler(info))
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

	ts := newTestServer(t, daemon.DefaultInfo())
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

	info := daemon.Info{
		ProtocolVersion:      "1.4",
		MinimumClientVersion: "0.9.0",
		EventSchemaVersion:   7,
		Capabilities:         []string{"pty.v1", "relay.v1"},
		ServerVersion:        "1.2.3",
		Fingerprint:          testFingerprint,
	}
	ts := newTestServer(t, info)
	status, header, body := getJSON(t, ts.URL+"/meta")

	if status != http.StatusOK {
		t.Errorf("status = %d, want %d", status, http.StatusOK)
	}
	if got := header.Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	want := map[string]any{
		"protocolVersion":      "1.4",
		"minimumClientVersion": "0.9.0",
		"eventSchemaVersion":   float64(7),
		"capabilities":         []any{"pty.v1", "relay.v1"},
		"serverVersion":        "1.2.3",
		"fingerprint":          testFingerprint,
	}
	if !reflect.DeepEqual(body, want) {
		t.Errorf("body = %#v, want %#v", body, want)
	}
}

func TestDefaultInfoMatchesProtocolConventions(t *testing.T) {
	t.Parallel()

	info := daemon.DefaultInfo()
	if got, want := info.ProtocolVersion, protocol.ProtocolVersion; got != want {
		t.Errorf("ProtocolVersion = %q, want %q", got, want)
	}
	if got, want := info.MinimumClientVersion, protocol.MinimumClientVersion; got != want {
		t.Errorf("MinimumClientVersion = %q, want %q", got, want)
	}
	if got, want := info.EventSchemaVersion, protocol.EventSchemaVersion; got != want {
		t.Errorf("EventSchemaVersion = %d, want %d", got, want)
	}
	if info.Capabilities == nil {
		t.Error("Capabilities is nil; it must encode as [] rather than null")
	}
	pattern := regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	if !pattern.MatchString(info.Fingerprint) {
		t.Errorf("Fingerprint = %q, want a sha256 fingerprint", info.Fingerprint)
	}
}
