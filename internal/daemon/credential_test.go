package daemon_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/credential"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

const (
	credentialCanary   = "sk-daemon-canary-0123456789"
	credentialPassEnv  = "ARTEMIS_TEST_DAEMON_SECRETS_PASSPHRASE"
	credentialPassFile = "test secrets passphrase"
)

// credentialTestServer serves the API with a file-backed credential store.
func credentialTestServer(t *testing.T, logger *slog.Logger, withStore bool) (*httptest.Server, *credential.Store) {
	t.Helper()

	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	var credStore *credential.Store
	var opts []daemon.HandlerOption
	if withStore {
		passFile := filepath.Join(t.TempDir(), "passphrase")
		if err := os.WriteFile(passFile, []byte(credentialPassFile+"\n"), 0o600); err != nil {
			t.Fatalf("write passphrase: %v", err)
		}
		credStore, err = credential.New(context.Background(), credential.Options{
			Path:             filepath.Join(t.TempDir(), "credentials.age"),
			Mode:             credential.ModeFile,
			PassphraseEnv:    credentialPassEnv,
			PassphraseFile:   passFile,
			ScryptWorkFactor: 10,
		})
		if err != nil {
			t.Fatalf("credential.New: %v", err)
		}
		opts = append(opts, daemon.WithCredentials(credStore))
	}

	if logger == nil {
		logger = slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	}
	handler := daemon.NewHandler(store, protocol.Meta{}, logger, agent.New(store, agent.Options{}), nil, false, opts...)
	generated, err := protocol.NewServer(handler)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(generated)
	t.Cleanup(ts.Close)
	return ts, credStore
}

func credentialRequest(t *testing.T, method, url, body string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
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
	return resp.StatusCode, resp.Header, out.Bytes()
}

func apiErrorCode(t *testing.T, body []byte) string {
	t.Helper()
	var envelope struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("decode error envelope: %v (%s)", err, body)
	}
	return envelope.Error.Code
}

func TestCredentialEndpointsAreWriteOnly(t *testing.T) {
	t.Parallel()

	ts, credStore := credentialTestServer(t, nil, true)
	base := ts.URL + "/api/v1/credentials"

	status, header, body := credentialRequest(t, http.MethodPut,
		base+"/providers/openai", `{"value":"`+credentialCanary+`"}`)
	if status != http.StatusNoContent {
		t.Fatalf("PUT status = %d, want 204 (%s)", status, body)
	}
	if len(body) != 0 {
		t.Errorf("PUT body = %q, want no echo", body)
	}
	for name, values := range header {
		if strings.Contains(strings.Join(values, " "), credentialCanary) {
			t.Errorf("PUT header %s leaked the value", name)
		}
	}

	stored, err := credStore.Get(context.Background(), mustCredentialKey(t, "providers", "openai"))
	if err != nil {
		t.Fatalf("stored credential: %v", err)
	}
	if stored.Value() != credentialCanary {
		t.Error("the write endpoint did not store the value")
	}

	status, _, body = credentialRequest(t, http.MethodGet, base+"/providers/openai", "")
	if status != http.StatusOK {
		t.Fatalf("GET status = %d, want 200 (%s)", status, body)
	}
	if strings.Contains(string(body), credentialCanary) {
		t.Fatalf("GET leaked the credential value: %s", body)
	}
	var ref protocol.CredentialRef
	if err := json.Unmarshal(body, &ref); err != nil {
		t.Fatalf("decode credential: %v (%s)", err, body)
	}
	if ref.Scope != protocol.CredentialScopeProviders || ref.ID != "openai" || ref.Name != "providers/openai" {
		t.Errorf("credential = %+v, want providers/openai", ref)
	}

	status, _, body = credentialRequest(t, http.MethodGet, base+"/providers/missing", "")
	if status != http.StatusNotFound {
		t.Fatalf("GET missing status = %d, want 404 (%s)", status, body)
	}
	if got := apiErrorCode(t, body); got != "credential_not_found" {
		t.Errorf("GET missing code = %q, want credential_not_found", got)
	}

	status, _, body = credentialRequest(t, http.MethodDelete, base+"/providers/openai", "")
	if status != http.StatusNoContent {
		t.Fatalf("DELETE status = %d, want 204 (%s)", status, body)
	}
	if _, err := credStore.Get(context.Background(), mustCredentialKey(t, "providers", "openai")); err == nil {
		t.Error("DELETE left the credential stored")
	}
	status, _, _ = credentialRequest(t, http.MethodGet, base+"/providers/openai", "")
	if status != http.StatusNotFound {
		t.Errorf("GET after DELETE status = %d, want 404", status)
	}
}

func TestCredentialEndpointsValidateInput(t *testing.T) {
	t.Parallel()

	ts, _ := credentialTestServer(t, nil, true)
	base := ts.URL + "/api/v1/credentials"
	cases := []struct {
		name   string
		method string
		path   string
		body   string
		status int
		code   string
	}{
		{name: "bad scope", method: http.MethodPut, path: "/other/openai", body: `{"value":"x"}`, status: http.StatusBadRequest, code: "invalid_params"},
		{name: "bad id", method: http.MethodPut, path: "/providers/bad%20id", body: `{"value":"x"}`, status: http.StatusBadRequest, code: "invalid_params"},
		{name: "empty value", method: http.MethodPut, path: "/providers/openai", body: `{"value":""}`, status: http.StatusBadRequest, code: "invalid_body"},
		{name: "oversized value", method: http.MethodPut, path: "/providers/openai", body: `{"value":"` + strings.Repeat("a", credential.MaxValueBytes+1) + `"}`, status: http.StatusBadRequest, code: "invalid_body"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status, _, body := credentialRequest(t, tc.method, base+tc.path, tc.body)
			if status != tc.status {
				t.Fatalf("status = %d, want %d (%s)", status, tc.status, body)
			}
			if got := apiErrorCode(t, body); got != tc.code {
				t.Errorf("code = %q, want %q", got, tc.code)
			}
			if strings.Contains(string(body), credentialCanary) {
				t.Errorf("error body leaked the value: %s", body)
			}
		})
	}
}

func TestCredentialEndpointsReportAnUnavailableStore(t *testing.T) {
	t.Parallel()

	ts, _ := credentialTestServer(t, nil, false)
	base := ts.URL + "/api/v1/credentials"
	cases := []struct{ method, path, body string }{
		{method: http.MethodGet, path: "/providers/openai"},
		{method: http.MethodPut, path: "/providers/openai", body: `{"value":"` + credentialCanary + `"}`},
		{method: http.MethodDelete, path: "/providers/openai"},
	}
	for _, tc := range cases {
		status, _, body := credentialRequest(t, tc.method, base+tc.path, tc.body)
		if status != http.StatusServiceUnavailable {
			t.Fatalf("%s %s status = %d, want 503 (%s)", tc.method, tc.path, status, body)
		}
		if got := apiErrorCode(t, body); got != "secret_store_unavailable" {
			t.Errorf("%s code = %q, want secret_store_unavailable", tc.method, got)
		}
		if strings.Contains(string(body), credentialCanary) {
			t.Errorf("%s leaked the value: %s", tc.method, body)
		}
	}
}

func TestCredentialWritesAreLoggedWithoutValues(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	ts, _ := credentialTestServer(t, logger, true)
	base := ts.URL + "/api/v1/credentials"

	status, _, body := credentialRequest(t, http.MethodPut,
		base+"/mcp/github", `{"value":"`+credentialCanary+`"}`)
	if status != http.StatusNoContent {
		t.Fatalf("PUT status = %d, want 204 (%s)", status, body)
	}
	if status, _, _ := credentialRequest(t, http.MethodDelete, base+"/mcp/github", ""); status != http.StatusNoContent {
		t.Fatalf("DELETE status = %d, want 204", status)
	}

	text := logs.String()
	for _, want := range []string{"credential.stored", "credential.deleted", "mcp/github"} {
		if !strings.Contains(text, want) {
			t.Errorf("security log lacks %q: %s", want, text)
		}
	}
	if strings.Contains(text, credentialCanary) {
		t.Fatalf("security log leaked the value: %s", text)
	}
}

func mustCredentialKey(t *testing.T, scope, id string) credential.Key {
	t.Helper()
	key, err := credential.NewKey(scope, id)
	if err != nil {
		t.Fatalf("NewKey(%q, %q): %v", scope, id, err)
	}
	return key
}
