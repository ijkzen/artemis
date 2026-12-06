package daemon_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/credential"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/mcp"
	"github.com/ijkzen/artemis/internal/secret"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// headerRecorder records the Authorization header of each request.
type headerRecorder struct {
	mu      sync.Mutex
	headers []string
}

func (r *headerRecorder) record(header string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.headers = append(r.headers, header)
}

func (r *headerRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.headers...)
}

// TestMCPCredentialsAreWriteOnlyAndMergeUnderExplicitValues is the CFG-3 and
// SEC-3 acceptance test: an mcp/<server> credential object supplies the
// Authorization header, the value is never returned or logged, and the
// listing never carries it.
func TestMCPCredentialsAreWriteOnlyAndMergeUnderExplicitValues(t *testing.T) {
	const canary = "mcp-bearer-canary-0123456789"

	base := t.TempDir()
	home := filepath.Join(base, "home")
	configHome := filepath.Join(base, "config")
	root := filepath.Join(base, "workspace")
	for _, dir := range []string{home, configHome, root} {
		mustMkdir(t, dir)
	}
	// The declared headers set a non-secret value; the credential object
	// supplies the secret and also overrides X-Static, which the explicit
	// config must win.
	recorder := &headerRecorder{}
	endpoint := mcpHTTPRecordingServer(t, func(r *http.Request) {
		recorder.record(r.Header.Get("Authorization") + "\x00" + r.Header.Get("X-Static") + "\x00" + r.Header.Get("X-Other"))
	})
	writeText(t, filepath.Join(configHome, "artemis.json"), `{
		"mcp": {
			"remote": {
				"type": "http",
				"url": "`+endpoint+`",
				"headers": {"X-Static": "explicit", "X-Other": "kept"},
				"credential": "mcp/remote"
			}
		}
	}`)

	// The credential store is the age file, so the value lives outside the
	// database.
	passFile := filepath.Join(base, "passphrase")
	writeText(t, passFile, "mcp-credential-test-passphrase\n")
	credStore, err := credential.New(context.Background(), credential.Options{
		Path:             filepath.Join(base, "credentials.age"),
		Mode:             credential.ModeFile,
		PassphraseFile:   passFile,
		ScryptWorkFactor: 10,
	})
	if err != nil {
		t.Fatalf("credential.New: %v", err)
	}
	object, err := json.Marshal(map[string]any{
		"headers": map[string]string{"Authorization": "Bearer " + canary, "X-Static": "credential"},
	})
	if err != nil {
		t.Fatalf("marshal credential object: %v", err)
	}
	key, err := credential.NewKey(string(credential.ScopeMCP), "remote")
	if err != nil {
		t.Fatalf("NewKey: %v", err)
	}
	if err := credStore.Set(context.Background(), key, secretOf(t, string(object))); err != nil {
		t.Fatalf("Set: %v", err)
	}

	var logs strings.Builder
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	manager := config.New(config.Options{Home: home, ConfigHome: configHome, Logger: logger})
	t.Cleanup(manager.Close)
	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(context.Background(), root)
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	manager.WatchWorkspace(workspace.Root)

	mcpManager := mcp.NewManager(mcp.ManagerOptions{
		Store:  store,
		Logger: logger,
		ConnectOptions: mcp.ConnectOptions{
			Guard: fixtureGuard(),
		},
	})
	t.Cleanup(mcpManager.Close)
	var eventMu sync.Mutex
	var events []protocol.EventData
	handler := daemon.NewHandler(store, protocol.Meta{}, logger, agent.New(store, agent.Options{}), nil, false,
		daemon.WithConfig(manager), daemon.WithMCP(mcpManager), daemon.WithCredentials(credStore),
		daemon.WithPublisher(func(_ string, _ string, _ string, data protocol.EventData) {
			eventMu.Lock()
			defer eventMu.Unlock()
			events = append(events, data)
		}))
	generated, err := protocol.NewServer(handler)
	if err != nil {
		t.Fatalf("protocol.NewServer: %v", err)
	}
	ts := httptest.NewServer(generated)
	t.Cleanup(ts.Close)

	get := func(path string) (int, []byte) {
		resp, err := ts.Client().Get(ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		return resp.StatusCode, body
	}
	status, body := get("/api/v1/workspaces/" + workspace.ID + "/mcp")
	if status != http.StatusOK {
		t.Fatalf("GET mcp = %d (%s)", status, body)
	}
	if strings.Contains(string(body), canary) {
		t.Fatalf("the listing leaked the credential: %s", body)
	}
	// The server connected using the merged headers, so the tool is
	// advertised and the connection succeeded.
	var list protocol.MCPServerList
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(list.Servers) != 1 || list.Servers[0].State != protocol.MCPServerStateReady {
		t.Fatalf("servers = %+v, want one ready server", list.Servers)
	}
	if logs.String() != "" && containsSecret(logs.String(), canary) {
		t.Fatalf("the log leaked the credential: %s", logs.String())
	}
	// Every request carried the credential header, and an explicit config
	// value won over the credential object's value for the same name.
	seen := recorder.snapshot()
	if len(seen) == 0 {
		t.Fatal("the server saw no request")
	}
	for _, header := range seen {
		parts := strings.Split(header, "\x00")
		if len(parts) != 3 {
			t.Fatalf("recorded %q, want three header values", header)
		}
		if parts[0] != "Bearer "+canary {
			t.Errorf("Authorization = %q, want the stored credential", parts[0])
		}
		if parts[1] != "explicit" {
			t.Errorf("X-Static = %q, want the explicit configuration to win", parts[1])
		}
		if parts[2] != "kept" {
			t.Errorf("X-Other = %q, want the explicit value", parts[2])
		}
	}
	// No endpoint returns the value.
	status, body = get("/api/v1/credentials/mcp/remote")
	if status == http.StatusOK && strings.Contains(string(body), canary) {
		t.Fatalf("GET credential leaked the value: %s", body)
	}
	// No transient event carries the value either.
	eventMu.Lock()
	encoded, err := json.Marshal(events)
	eventMu.Unlock()
	if err != nil {
		t.Fatalf("marshal events: %v", err)
	}
	if len(events) == 0 {
		t.Fatal("no MCP status event was published")
	}
	if strings.Contains(string(encoded), canary) {
		t.Fatalf("an event leaked the credential: %s", encoded)
	}
	// The resolved config is redacted too.
	status, body = get("/api/v1/config?workspaceID=" + workspace.ID)
	if status == http.StatusOK && strings.Contains(string(body), canary) {
		t.Fatalf("GET config leaked the value: %s", body)
	}
}

func containsSecret(haystack, needle string) bool { return strings.Contains(haystack, needle) }

func mustMkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
}

func writeText(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// secretOf wraps a test value as the store's secret type.
func secretOf(t *testing.T, value string) secret.Secret {
	t.Helper()
	return secret.New(value)
}
