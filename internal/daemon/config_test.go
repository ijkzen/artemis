package daemon_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

const configCanary = "sk-config-canary-0123456789"

// configTestServer serves the API with a manager rooted in a temp home and
// config directory.
func configTestServer(t *testing.T) (*httptest.Server, *daemon.Handler, *config.Manager, string) {
	t.Helper()

	base := t.TempDir()
	home := filepath.Join(base, "home")
	configHome := filepath.Join(base, "config")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}
	if err := os.MkdirAll(configHome, 0o755); err != nil {
		t.Fatalf("mkdir config: %v", err)
	}

	manager := newTestConfigManager(t, config.Options{
		Home:         home,
		ConfigHome:   configHome,
		ScanInterval: 20 * time.Millisecond,
		Debounce:     40 * time.Millisecond,
	})

	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	handler := daemon.NewHandler(store, protocol.Meta{}, logger, agent.New(store, agent.Options{}), nil, false,
		daemon.WithConfig(manager))
	generated, err := protocol.NewServer(handler)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(generated)
	t.Cleanup(ts.Close)
	return ts, handler, manager, configHome
}

func configRequest(t *testing.T, method, url, body string) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out bytes.Buffer
	if _, err := out.ReadFrom(resp.Body); err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, out.Bytes()
}

func configValue(t *testing.T, values protocol.ConfigRevisionValues, key string, target any) {
	t.Helper()
	raw, ok := values[key]
	if !ok {
		t.Fatalf("values.%s is absent (%v)", key, values)
	}
	if err := json.Unmarshal(raw, target); err != nil {
		t.Fatalf("decode values.%s: %v", key, err)
	}
}

func TestGetConfigIsRedacted(t *testing.T) {
	t.Parallel()

	ts, _, _, configHome := configTestServer(t)
	if err := os.WriteFile(filepath.Join(configHome, "artemis.json"), []byte(`{
		"model": "local/main",
		"providers": {
			"remote": {
				"protocol": "openai",
				"baseURL": "https://user:pass@api.example.com/v1?token=`+configCanary+`",
				"auth": {"type": "value", "value": "`+configCanary+`"},
				"headers": {"Authorization": "Bearer `+configCanary+`"}
			}
		},
		"credentials": {"remote": "`+configCanary+`"}
	}`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	status, body := configRequest(t, http.MethodGet, ts.URL+"/api/v1/config", "")
	if status != http.StatusOK {
		t.Fatalf("GET /config status = %d, want 200 (%s)", status, body)
	}
	if strings.Contains(string(body), configCanary) {
		t.Fatalf("GET /config leaked the canary: %s", body)
	}
	var revision protocol.ConfigRevision
	if err := json.Unmarshal(body, &revision); err != nil {
		t.Fatalf("decode ConfigRevision: %v (%s)", err, body)
	}
	if !strings.HasPrefix(revision.Revision, "cfg_") {
		t.Errorf("revision = %q, want a cfg_ identifier", revision.Revision)
	}
	if revision.Scope != protocol.ConfigRevisionScopeGlobal {
		t.Errorf("scope = %q, want global", revision.Scope)
	}
	if revision.WorkspaceID.Set {
		t.Errorf("workspaceID = %v, want absent for a global resolution", revision.WorkspaceID)
	}
	var model string
	configValue(t, revision.Values, "model", &model)
	if model != "local/main" {
		t.Errorf("values.model = %q, want local/main", model)
	}
	if revision.Updated == 0 {
		t.Error("updated = 0, want a timestamp")
	}
}

func TestGetConfigReadsAWorkspace(t *testing.T) {
	t.Parallel()

	ts, _, _, configHome := configTestServer(t)
	if err := os.WriteFile(filepath.Join(configHome, "artemis.json"), []byte(`{"model": "local/main"}`), 0o600); err != nil {
		t.Fatalf("write global config: %v", err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "artemis.json"), []byte(`{"defaultAgent": "plan"}`), 0o600); err != nil {
		t.Fatalf("write project config: %v", err)
	}

	rootBody, err := json.Marshal(map[string]any{"root": root})
	if err != nil {
		t.Fatalf("encode workspace: %v", err)
	}
	status, body := configRequest(t, http.MethodPost, ts.URL+"/api/v1/workspaces", string(rootBody))
	if status != http.StatusCreated {
		t.Fatalf("create workspace status = %d (%s)", status, body)
	}
	var workspace protocol.Workspace
	if err := json.Unmarshal(body, &workspace); err != nil {
		t.Fatalf("decode workspace: %v", err)
	}

	status, body = configRequest(t, http.MethodGet,
		ts.URL+"/api/v1/config?workspaceID="+string(workspace.ID), "")
	if status != http.StatusOK {
		t.Fatalf("GET /config status = %d, want 200 (%s)", status, body)
	}
	var revision protocol.ConfigRevision
	if err := json.Unmarshal(body, &revision); err != nil {
		t.Fatalf("decode ConfigRevision: %v (%s)", err, body)
	}
	if revision.Scope != protocol.ConfigRevisionScopeProject {
		t.Errorf("scope = %q, want project", revision.Scope)
	}
	if got, want := string(revision.WorkspaceID.Or("")), string(workspace.ID); got != want {
		t.Errorf("workspaceID = %q, want %q", got, want)
	}
	var defaultAgent string
	configValue(t, revision.Values, "defaultAgent", &defaultAgent)
	if defaultAgent != "plan" {
		t.Errorf("values.defaultAgent = %q, want plan", defaultAgent)
	}

	status, body = configRequest(t, http.MethodGet, ts.URL+"/api/v1/config?workspaceID=ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc", "")
	if status != http.StatusNotFound {
		t.Fatalf("GET /config for an unknown workspace = %d, want 404 (%s)", status, body)
	}
	if code := apiErrorCode(t, body); code != "workspace_not_found" {
		t.Errorf("error code = %q, want workspace_not_found", code)
	}
}

func TestPatchConfigAcceptsOnlyTheGlobalAllowlist(t *testing.T) {
	t.Parallel()

	ts, _, manager, configHome := configTestServer(t)
	shellPath := filepath.Join(t.TempDir(), "zsh")
	patch, err := json.Marshal(map[string]any{
		"model":         "local/new",
		"defaultAgent":  "plan",
		"updateChannel": "beta",
		"shell":         map[string]any{"path": shellPath},
	})
	if err != nil {
		t.Fatalf("encode patch: %v", err)
	}

	status, body := configRequest(t, http.MethodPatch, ts.URL+"/api/v1/config", string(patch))
	if status != http.StatusOK {
		t.Fatalf("PATCH /config status = %d, want 200 (%s)", status, body)
	}
	var revision protocol.ConfigRevision
	if err := json.Unmarshal(body, &revision); err != nil {
		t.Fatalf("decode ConfigRevision: %v (%s)", err, body)
	}
	var model string
	configValue(t, revision.Values, "model", &model)
	if model != "local/new" {
		t.Errorf("values.model = %q, want local/new", model)
	}
	var shell map[string]any
	configValue(t, revision.Values, "shell", &shell)
	if shell["path"] != shellPath {
		t.Errorf("values.shell = %v, want the patched path", shell)
	}
	if got := manager.Global().Settings.Model; got != "local/new" {
		t.Errorf("manager model = %q, want local/new", got)
	}

	data, err := os.ReadFile(filepath.Join(configHome, "artemis.jsonc"))
	if err != nil {
		t.Fatalf("read patched file: %v", err)
	}
	if !strings.Contains(string(data), "local/new") {
		t.Errorf("patched file = %s, want the new model", data)
	}

	// The revision the API reports is the one the next step resolves against.
	if got, want := manager.Revision(""), revision.Revision; got != want {
		t.Errorf("pinned revision = %q, want the patched %q", got, want)
	}
}

func TestPatchConfigAcceptsShellTimeouts(t *testing.T) {
	t.Parallel()

	ts, _, manager, _ := configTestServer(t)
	shellPath := filepath.Join(t.TempDir(), "zsh")
	// Each shell timeout is patchable, alone and together with the others.
	payloads := []map[string]any{
		{"shell": map[string]any{"defaultTimeoutMs": 1000}},
		{"shell": map[string]any{"maxTimeoutMs": 2000}},
		{"shell": map[string]any{"path": shellPath, "defaultTimeoutMs": 1500, "maxTimeoutMs": 3000}},
	}
	for _, patch := range payloads {
		raw, err := json.Marshal(patch)
		if err != nil {
			t.Fatalf("encode patch: %v", err)
		}
		status, body := configRequest(t, http.MethodPatch, ts.URL+"/api/v1/config", string(raw))
		if status != http.StatusOK {
			t.Fatalf("PATCH %s status = %d, want 200 (%s)", raw, status, body)
		}
	}

	var shell map[string]any
	status, body := configRequest(t, http.MethodGet, ts.URL+"/api/v1/config", "")
	if status != http.StatusOK {
		t.Fatalf("GET /config status = %d, want 200 (%s)", status, body)
	}
	var revision protocol.ConfigRevision
	if err := json.Unmarshal(body, &revision); err != nil {
		t.Fatalf("decode ConfigRevision: %v (%s)", err, body)
	}
	configValue(t, revision.Values, "shell", &shell)
	if got, want := shell["defaultTimeoutMs"], float64(1500); got != want {
		t.Errorf("values.shell.defaultTimeoutMs = %v, want %v", got, want)
	}
	if got, want := shell["maxTimeoutMs"], float64(3000); got != want {
		t.Errorf("values.shell.maxTimeoutMs = %v, want %v", got, want)
	}
	if got, want := manager.Global().Settings.Shell.DefaultTimeoutMs, int64(1500); got != want {
		t.Errorf("manager defaultTimeoutMs = %d, want %d", got, want)
	}
	if got, want := manager.Global().Settings.Shell.MaxTimeoutMs, int64(3000); got != want {
		t.Errorf("manager maxTimeoutMs = %d, want %d", got, want)
	}
}

func TestPatchConfigRejectsWideningKeys(t *testing.T) {
	t.Parallel()

	ts, _, _, _ := configTestServer(t)
	for _, payload := range []string{
		`{"permissions": {"rules": []}}`,
		`{"policies": []}`,
		`{"providers": {"remote": {"baseURL": "https://example.com"}}}`,
		`{"credentials": {"remote": "x"}}`,
		`{"shell": {"path": "relative"}}`,
		`{"updateChannel": "nightly"}`,
	} {
		status, body := configRequest(t, http.MethodPatch, ts.URL+"/api/v1/config", payload)
		if status != http.StatusBadRequest {
			t.Errorf("PATCH %s status = %d, want 400 (%s)", payload, status, body)
			continue
		}
		if !strings.Contains(string(body), "config_forbidden") &&
			!strings.Contains(string(body), "invalid_params") &&
			!strings.Contains(string(body), "config_invalid") &&
			!strings.Contains(string(body), "invalid_body") {
			t.Errorf("PATCH %s error = %s, want a rejection", payload, body)
		}
	}
}

func TestReloadConfigForcesResolution(t *testing.T) {
	t.Parallel()

	ts, _, manager, configHome := configTestServer(t)
	if err := os.WriteFile(filepath.Join(configHome, "artemis.json"), []byte(`{"model": "local/one"}`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	before := manager.Global().Revision
	if err := os.WriteFile(filepath.Join(configHome, "artemis.json"), []byte(`{"model": "local/two"}`), 0o600); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}

	status, body := configRequest(t, http.MethodPost, ts.URL+"/api/v1/config/reload", "")
	if status != http.StatusOK {
		t.Fatalf("POST /config/reload status = %d, want 200 (%s)", status, body)
	}
	var revision protocol.ConfigRevision
	if err := json.Unmarshal(body, &revision); err != nil {
		t.Fatalf("decode ConfigRevision: %v (%s)", err, body)
	}
	if revision.Revision == before {
		t.Errorf("revision = %q after the edit, want a new one", revision.Revision)
	}
	var model string
	configValue(t, revision.Values, "model", &model)
	if model != "local/two" {
		t.Errorf("values.model = %q, want local/two", model)
	}
}

func TestStartSurvivesBrokenConfiguration(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	home := filepath.Join(base, "home")
	configHome := filepath.Join(base, "config")
	for _, dir := range []string{home, configHome} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}
	if err := os.WriteFile(filepath.Join(configHome, "artemis.json"), []byte(`{"model":`), 0o600); err != nil {
		t.Fatalf("write bad config: %v", err)
	}
	srv := startTestServer(t, daemon.Options{
		StateDir:   t.TempDir(),
		Listen:     "127.0.0.1:0",
		Home:       home,
		ConfigHome: configHome,
	})
	resp, body := doJSON(t, testClient(t), http.MethodGet, srv.Endpoint()+"/api/v1/config", srv.LocalToken())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /config status = %d, want 200 (%s)", resp.StatusCode, body)
	}
	var revision protocol.ConfigRevision
	if err := json.Unmarshal(body, &revision); err != nil {
		t.Fatalf("decode ConfigRevision: %v (%s)", err, body)
	}
	if len(revision.Diagnostics) == 0 {
		t.Error("diagnostics = none, want the parse error of the broken global document")
	}
	if revision.Revision == "" {
		t.Error("revision is empty; startup did not resolve the built-in layer")
	}
}

func TestConfigEditPublishesConfigUpdatedEvent(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	home := filepath.Join(base, "home")
	configHome := filepath.Join(base, "config")
	for _, dir := range []string{home, configHome} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}
	configPath := filepath.Join(configHome, "artemis.json")
	if err := os.WriteFile(configPath, []byte(`{"model": "local/one"}`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	srv := startTestServerWithConfigWatch(t, daemon.Options{
		StateDir:   t.TempDir(),
		Listen:     "127.0.0.1:0",
		Home:       home,
		ConfigHome: configHome,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.Endpoint()+"/api/v1/events", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+srv.LocalToken())
	response, err := testClient(t).Do(req)
	if err != nil {
		t.Fatalf("GET /events: %v", err)
	}
	defer func() { _ = response.Body.Close() }()

	if err := os.WriteFile(configPath, []byte(`{"model": "local/two"}`), 0o600); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}

	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var envelope struct {
			Type string          `json:"type"`
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &envelope); err != nil {
			continue
		}
		if envelope.Type != protocol.EventConfigUpdated {
			continue
		}
		var updated protocol.ConfigUpdatedData
		if err := json.Unmarshal(envelope.Data, &updated); err != nil {
			t.Fatalf("decode config.updated: %v", err)
		}
		if !strings.HasPrefix(updated.Revision, "cfg_") {
			t.Errorf("revision = %q, want cfg_", updated.Revision)
		}
		if updated.Scope != "global" || updated.WorkspaceID != "" {
			t.Errorf("scope = %q workspace = %q, want global with no workspace", updated.Scope, updated.WorkspaceID)
		}
		return
	}
	t.Fatalf("no config.updated event: %v", scanner.Err())
}
