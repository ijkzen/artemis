package daemon_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

func startTestServer(t *testing.T, opts daemon.Options) *daemon.Server {
	t.Helper()
	// Tests that exercise reload or prompt pinning call the reload API or
	// resolve on demand; none of them except the explicit config-watch test
	// needs a live fsnotify watcher. Avoiding one keeps parallel runs from
	// wedging on Windows fsnotify directory-handle contention.
	opts.DisableConfigWatch = true
	return startTestServerWithConfigWatch(t, opts)
}

// startTestServerWithConfigWatch starts a test server that keeps its live
// filesystem config watcher running.
func startTestServerWithConfigWatch(t *testing.T, opts daemon.Options) *daemon.Server {
	t.Helper()
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if opts.ConfigHome == "" {
		// The gate must not read the developer's Artemis config: a changed
		// global model or provider would change these fake-provider tests.
		opts.ConfigHome = t.TempDir()
	}
	if opts.Home == "" {
		// Keep compatibility directories and the user home out of tests; on
		// Windows an empty Home would otherwise watch the runner profile dir.
		opts.Home = t.TempDir()
	}
	srv, err := daemon.Start(context.Background(), opts)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	return srv
}

// newTestConfigManager builds a config.Manager for handler fixtures that
// resolve config on demand, with its fsnotify watcher already closed. Fresh
// resolution still re-reads source files on every Resolve/Reload call.
func newTestConfigManager(t *testing.T, opts config.Options) *config.Manager {
	t.Helper()
	manager := config.New(opts)
	manager.Close()
	t.Cleanup(manager.Close)
	return manager
}

// testClient trusts any certificate. It exists only because the test knows the
// fingerprint out of band; the SDK never offers this option.
func testClient(t *testing.T) *http.Client {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true,
			MinVersion:         tls.VersionTLS13,
		},
	}}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func doJSON(t *testing.T, client *http.Client, method, url, token string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	_ = resp.Body.Close()
	return resp, body
}

func decodeErrorCode(t *testing.T, body []byte) string {
	t.Helper()
	var envelope struct {
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
			Status  int    `json:"status"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("decode error envelope: %v (%s)", err, body)
	}
	if envelope.Error.Type == "" || envelope.Error.Message == "" {
		t.Fatalf("incomplete error envelope: %s", body)
	}
	return envelope.Error.Code
}

func TestStartServesTLSHealthAndMeta(t *testing.T) {
	t.Parallel()

	srv := startTestServer(t, daemon.Options{StateDir: t.TempDir(), Listen: "127.0.0.1:0"})
	if srv.Endpoint() == "" {
		t.Fatal("Endpoint is empty with a listener")
	}
	if !strings.HasPrefix(srv.Endpoint(), "https://") {
		t.Errorf("Endpoint = %q, want https", srv.Endpoint())
	}
	if !protocol.ValidFingerprint(srv.Fingerprint()) {
		t.Errorf("Fingerprint = %q, not canonical", srv.Fingerprint())
	}

	client := testClient(t)
	resp, body := doJSON(t, client, http.MethodGet, srv.Endpoint()+"/health", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health status = %d, want 200", resp.StatusCode)
	}
	var health struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(body, &health); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	if health.Status != "ok" {
		t.Errorf("health status = %q, want ok", health.Status)
	}
	if resp.TLS == nil || resp.TLS.Version != tls.VersionTLS13 {
		t.Errorf("TLS version = %v, want TLS 1.3", resp.TLS)
	}

	resp, body = doJSON(t, client, http.MethodGet, srv.Endpoint()+"/meta", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("meta status = %d, want 200", resp.StatusCode)
	}
	var meta protocol.Meta
	if err := json.Unmarshal(body, &meta); err != nil {
		t.Fatalf("decode meta: %v", err)
	}
	if meta.ProtocolVersion != protocol.ProtocolVersion {
		t.Errorf("protocolVersion = %q, want %q", meta.ProtocolVersion, protocol.ProtocolVersion)
	}
	if meta.MinClientVersion != protocol.MinClientVersion {
		t.Errorf("minClientVersion = %q, want %q", meta.MinClientVersion, protocol.MinClientVersion)
	}
	if meta.EventSchemaVersion != protocol.EventSchemaVersion {
		t.Errorf("eventSchemaVersion = %d, want %d", meta.EventSchemaVersion, protocol.EventSchemaVersion)
	}
	if meta.ServerVersion == "" {
		t.Error("serverVersion is empty")
	}
	if meta.Capabilities == nil {
		t.Error("capabilities is null, want []")
	}
	for _, capability := range []string{protocol.CapabilitySnapshots,
		protocol.CapabilityProviders} {
		found := false
		for _, advertised := range meta.Capabilities {
			if advertised == "sessionFork" {
				t.Errorf("removed sessionFork capability is still advertised: %v", meta.Capabilities)
			}
			if advertised == "revert" {
				t.Errorf("removed revert capability is still advertised: %v", meta.Capabilities)
			}
			if advertised == capability {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("capabilities = %v, want %s", meta.Capabilities, capability)
		}
	}
	if meta.Fingerprint != srv.Fingerprint() {
		t.Errorf("meta fingerprint = %q, want %q", meta.Fingerprint, srv.Fingerprint())
	}
	if resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 {
		t.Fatal("response has no peer certificate")
	}
	served := protocol.FormatFingerprint(protocol.FingerprintCert(resp.TLS.PeerCertificates[0].Raw))
	if served != meta.Fingerprint {
		t.Errorf("served certificate fingerprint = %q, want advertised %q", served, meta.Fingerprint)
	}
}

func TestListenerRejectsTLSBelow13(t *testing.T) {
	t.Parallel()

	srv := startTestServer(t, daemon.Options{StateDir: t.TempDir(), Listen: "127.0.0.1:0"})
	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true,
			MaxVersion:         tls.VersionTLS12,
		},
	}}
	defer client.CloseIdleConnections()

	if resp, err := client.Get(srv.Endpoint() + "/health"); err == nil {
		_ = resp.Body.Close()
		t.Fatal("TLS 1.2 handshake succeeded, want refusal")
	}
}

func TestDiscoveryFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	srv := startTestServer(t, daemon.Options{StateDir: dir, Listen: "127.0.0.1:0"})

	path := filepath.Join(dir, "server.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read discovery file: %v", err)
	}
	var discovery struct {
		PID             int    `json:"pid"`
		Endpoint        string `json:"endpoint"`
		ProtocolVersion string `json:"protocolVersion"`
		ServerVersion   string `json:"serverVersion"`
		Fingerprint     string `json:"fingerprint"`
		StartedAt       int64  `json:"startedAt"`
	}
	if err := json.Unmarshal(data, &discovery); err != nil {
		t.Fatalf("decode discovery file: %v", err)
	}
	if discovery.Endpoint != srv.Endpoint() {
		t.Errorf("endpoint = %q, want %q", discovery.Endpoint, srv.Endpoint())
	}
	if discovery.Fingerprint != srv.Fingerprint() {
		t.Errorf("fingerprint = %q, want %q", discovery.Fingerprint, srv.Fingerprint())
	}
	if discovery.PID != os.Getpid() {
		t.Errorf("pid = %d, want %d", discovery.PID, os.Getpid())
	}
	if discovery.ProtocolVersion != protocol.ProtocolVersion {
		t.Errorf("protocolVersion = %q, want %q", discovery.ProtocolVersion, protocol.ProtocolVersion)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat discovery file: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("discovery mode = %o, want 600", perm)
		}
	}
}

func TestUnauthenticatedSurfaceIsLimited(t *testing.T) {
	t.Parallel()

	srv := startTestServer(t, daemon.Options{StateDir: t.TempDir(), Listen: "127.0.0.1:0"})
	client := testClient(t)

	resp, _ := doJSON(t, client, http.MethodGet, srv.Endpoint()+"/health", "")
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /health = %d, want 200", resp.StatusCode)
	}
	resp, _ = doJSON(t, client, http.MethodGet, srv.Endpoint()+"/meta", "")
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /meta = %d, want 200", resp.StatusCode)
	}

	// Every API route is behind the token, the event feeds included.
	for _, path := range []string{"/api/v1/workspaces", "/api/v1/sessions", "/api/v1/events"} {
		resp, body := doJSON(t, client, http.MethodGet, srv.Endpoint()+path, "")
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("GET %s = %d, want 401 (%s)", path, resp.StatusCode, body)
		}
		if code := decodeErrorCode(t, body); code != "missing_token" {
			t.Errorf("GET %s: code = %q, want missing_token", path, code)
		}

		resp, body = doJSON(t, client, http.MethodGet, srv.Endpoint()+path, "wrong")
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("GET %s with a wrong token = %d, want 401", path, resp.StatusCode)
		}
		if code := decodeErrorCode(t, body); code != "invalid_token" {
			t.Errorf("GET %s with a wrong token: code = %q, want invalid_token", path, code)
		}
	}

	resp, _ = doJSON(t, client, http.MethodPost, srv.Endpoint()+"/health", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("POST /health without a token = %d, want 401", resp.StatusCode)
	}

	resp, _ = doJSON(t, client, http.MethodGet, srv.Endpoint()+"/api/v1/sessions", srv.LocalToken())
	if resp.StatusCode != http.StatusOK {
		t.Errorf("authenticated GET /api/v1/sessions = %d, want 200", resp.StatusCode)
	}
	resp, _ = doJSON(t, client, http.MethodGet, srv.Endpoint()+"/sessions", srv.LocalToken())
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("authenticated unknown route = %d, want 404", resp.StatusCode)
	}

	// A browser-style request is rejected even with a valid token.
	req, err := http.NewRequest(http.MethodGet, srv.Endpoint()+"/api/v1/sessions", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+srv.LocalToken())
	req.Header.Set("Origin", "https://evil.example")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("request with Origin: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("request with Origin = %d, want 403", resp.StatusCode)
	}
}

func TestSecondInstanceIsRefused(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	first := startTestServer(t, daemon.Options{StateDir: dir, Listen: "127.0.0.1:0"})

	second, err := daemon.Start(context.Background(), daemon.Options{
		StateDir:   dir,
		ConfigHome: t.TempDir(),
		Listen:     "127.0.0.1:0",
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err == nil {
		_ = second.Shutdown(context.Background())
		t.Fatal("second Start succeeded, want ErrLocked")
	}
	if !errors.Is(err, state.ErrLocked) {
		t.Errorf("second Start error = %v, want state.ErrLocked", err)
	}
	_ = first
}

func TestFingerprintIsStableAcrossRestarts(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	first := startTestServer(t, daemon.Options{StateDir: dir, Listen: "127.0.0.1:0"})
	fingerprint := first.Fingerprint()
	if err := first.Shutdown(context.Background()); err != nil {
		t.Fatalf("first Shutdown: %v", err)
	}

	second := startTestServer(t, daemon.Options{StateDir: dir, Listen: "127.0.0.1:0"})
	if got := second.Fingerprint(); got != fingerprint {
		t.Errorf("fingerprint changed across restarts: %q != %q", got, fingerprint)
	}
}

// A server on its way out must not present itself as healthy: a relaunch
// racing the shutdown probes /health before adopting an instance, and a
// draining server is not one to adopt.
func TestHealthReportsDraining(t *testing.T) {
	t.Parallel()

	h := daemon.NewHandler(nil, protocol.Meta{}, nil, nil, nil, false)
	if _, err := h.GetHealth(context.Background()); err != nil {
		t.Fatalf("GetHealth before draining: %v", err)
	}
	h.SetDraining()
	_, err := h.GetHealth(context.Background())
	var api *apierr.Error
	if !errors.As(err, &api) || api.Status != http.StatusServiceUnavailable {
		t.Fatalf("GetHealth while draining = %v, want a 503 API error", err)
	}

	// The wire answer is what a supervisor's probe actually reads.
	wire, err := protocol.NewServer(h)
	if err != nil {
		t.Fatalf("protocol.NewServer: %v", err)
	}
	ts := httptest.NewServer(wire)
	defer ts.Close()
	resp, err := http.Get(ts.URL + "/health")
	if err != nil {
		t.Fatalf("GET /health: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("/health status = %d, want 503", resp.StatusCode)
	}
}

func TestGracefulShutdownFlushesAndReleases(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	srv := startTestServer(t, daemon.Options{StateDir: dir, Listen: "127.0.0.1:0"})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	start := time.Now()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("Shutdown took %s, want <= 10s", elapsed)
	}
	if _, err := os.Stat(filepath.Join(dir, "server.json")); !os.IsNotExist(err) {
		t.Errorf("discovery file still exists after shutdown: %v", err)
	}
	if err := srv.Shutdown(ctx); err != nil {
		t.Errorf("second Shutdown: %v", err)
	}

	reopened, err := state.Open(context.Background(), dir)
	if err != nil {
		t.Fatalf("state.Open after shutdown: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Errorf("reopened Close: %v", err)
	}
}

func TestEmbeddedStartsWithoutListener(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	srv := startTestServer(t, daemon.Options{StateDir: dir})
	if srv.Endpoint() != "" {
		t.Errorf("Endpoint = %q, want empty without a listener", srv.Endpoint())
	}
	if _, err := os.Stat(filepath.Join(dir, "server.json")); !os.IsNotExist(err) {
		t.Errorf("discovery file exists without a listener: %v", err)
	}
	if srv.Handler() == nil {
		t.Fatal("Handler is nil")
	}
}

func TestStateDirectoryIsPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not model Unix permission bits")
	}
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create broad directory: %v", err)
	}
	srv := startTestServer(t, daemon.Options{StateDir: dir})
	_ = srv

	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat state directory: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Errorf("state directory mode = %o, want 700", perm)
	}
	info, err = os.Stat(filepath.Join(dir, "local-token"))
	if err != nil {
		t.Fatalf("stat local token: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("local token mode = %o, want 600", perm)
	}
}

func TestNewerSchemaRefusesStartup(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	store, err := state.Open(context.Background(), dir)
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	if _, err := store.DB.Exec(
		"INSERT INTO goose_db_version (version_id, is_applied) VALUES (999, 1)",
	); err != nil {
		t.Fatalf("record newer schema: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	srv, err := daemon.Start(context.Background(), daemon.Options{
		StateDir:   dir,
		ConfigHome: t.TempDir(),
		Listen:     "127.0.0.1:0",
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err == nil {
		_ = srv.Shutdown(context.Background())
		t.Fatal("Start succeeded with a newer schema")
	}
	var tooNew *state.SchemaTooNewError
	if !errors.As(err, &tooNew) {
		t.Errorf("Start error = %v, want *state.SchemaTooNewError", err)
	}
}
