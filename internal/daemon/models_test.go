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
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/catalog"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/credential"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/provider/registry"
	"github.com/ijkzen/artemis/internal/secret"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

const modelCanary = "sk-model-catalog-canary-0123456789"

type modelSummaryBody struct {
	ID           string `json:"id"`
	ProviderID   string `json:"providerID"`
	ModelID      string `json:"modelID"`
	Name         string `json:"name"`
	Protocol     string `json:"protocol"`
	Available    bool   `json:"available"`
	Reason       string `json:"reason"`
	Capabilities struct {
		Tools  bool     `json:"tools"`
		Input  []string `json:"input"`
		Output []string `json:"output"`
	} `json:"capabilities"`
	Limits struct {
		Context int64 `json:"context"`
		Output  int64 `json:"output"`
	} `json:"limits"`
	Variants []struct {
		ID       string `json:"id"`
		Settings struct {
			ReasoningEffort string `json:"reasoningEffort"`
		} `json:"settings"`
	} `json:"variants"`
}

type modelListBody struct {
	Models      []modelSummaryBody `json:"models"`
	Diagnostics []struct {
		Code      string `json:"code"`
		VariantID string `json:"variantID"`
		Message   string `json:"message"`
	} `json:"diagnostics"`
}

func modelTestServer(t *testing.T) (*httptest.Server, *state.Store) {
	t.Helper()
	base := t.TempDir()
	configHome := filepath.Join(base, "config")
	if err := os.MkdirAll(configHome, 0o755); err != nil {
		t.Fatalf("mkdir config: %v", err)
	}
	writeConfig(t, filepath.Join(configHome, "artemis.json"), `{
		"model": "local/m1",
		"providers": {
			"local": {
				"name": "Local Models",
				"protocol": "openai-chat",
				"baseURL": "http://127.0.0.1:9/v1",
				"auth": {"type": "none"},
				"headers": {"X-Catalog-Secret": "`+modelCanary+`"},
				"body": {"api_key": "`+modelCanary+`"},
				"models": {
					"m1": {
						"name": "Mine",
						"limit": {"context": 4096, "output": 1024},
						"variants": [{"id": "fast", "settings": {"reasoningEffort": "low"}}]
					},
					"broken": {
						"variants": [{"id": "bad", "settings": {"unknownSetting": true}}]
					}
				}
			}
		}
	}`)
	manager := config.New(config.Options{Home: base, ConfigHome: configHome})
	t.Cleanup(manager.Close)
	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	var providers *registry.Registry
	models, err := catalog.New(catalog.Options{
		Dir:            t.TempDir(),
		DisableRefresh: true,
		Getenv:         func(string) string { return "" },
		Config: func(context.Context, string) (*config.Resolved, error) {
			return manager.Global(), nil
		},
		Providers: func(ctx context.Context, workspaceID string) ([]catalog.Status, error) {
			if providers == nil {
				return nil, nil
			}
			views, err := providers.List(ctx, workspaceID)
			if err != nil {
				return nil, err
			}
			out := make([]catalog.Status, 0, len(views))
			for _, view := range views {
				out = append(out, catalog.Status{
					ID: view.ID, Protocol: view.Protocol, BaseURL: view.BaseURL,
					Available: view.Available, Reason: view.Reason,
				})
			}
			return out, nil
		},
	})
	if err != nil {
		t.Fatalf("catalog.New: %v", err)
	}
	providers = registry.New(registry.Options{
		Resolve: func(context.Context, string) (*config.Resolved, error) {
			return manager.Global(), nil
		},
		Getenv: func(string) string { return "" },
	})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := daemon.NewHandler(store, protocol.Meta{}, logger, agent.New(store, agent.Options{}), nil, false,
		daemon.WithConfig(manager), daemon.WithProviders(providers), daemon.WithModels(models))
	generated, err := protocol.NewServer(handler)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(generated)
	t.Cleanup(ts.Close)
	return ts, store
}

func TestListModelsMergesConfigAndRedactsSecrets(t *testing.T) {
	t.Parallel()

	ts, _ := modelTestServer(t)
	status, body := configRequest(t, http.MethodGet, ts.URL+"/api/v1/models", "")
	if status != http.StatusOK {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	if strings.Contains(string(body), modelCanary) {
		t.Fatalf("response leaks a provider secret: %s", body)
	}
	var list modelListBody
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode models: %v", err)
	}
	byID := map[string]int{}
	for i, model := range list.Models {
		byID[model.ID] = i
	}
	index, ok := byID["local/m1"]
	if !ok {
		t.Fatalf("local/m1 missing from %s", body)
	}
	model := list.Models[index]
	if !model.Available || model.Protocol != "openai-chat" || !model.Capabilities.Tools {
		t.Errorf("model = %+v, want available openai-chat with tools", model)
	}
	if model.Limits.Context != 4_096 || model.Limits.Output != 1_024 {
		t.Errorf("limits = %+v", model.Limits)
	}
	foundVariant := false
	for _, variant := range model.Variants {
		if variant.ID == "fast" && variant.Settings.ReasoningEffort == "low" {
			foundVariant = true
		}
	}
	if !foundVariant {
		t.Errorf("variants = %+v, want the configured fast variant", model.Variants)
	}
	for _, model := range list.Models {
		if strings.HasPrefix(model.ID, "anthropic/") {
			t.Error("an uncredentialed catalog provider leaked into the default listing")
		}
	}
	foundDiagnostic := false
	for _, diagnostic := range list.Diagnostics {
		if diagnostic.Code == catalog.CodeVariantInvalid && diagnostic.VariantID == "bad" {
			foundDiagnostic = true
		}
	}
	if !foundDiagnostic {
		t.Errorf("diagnostics = %+v, want the unknown variant setting rejected", list.Diagnostics)
	}

	status, body = configRequest(t, http.MethodGet, ts.URL+"/api/v1/models?includeUnavailable=true", "")
	if status != http.StatusOK {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	var all modelListBody
	if err := json.Unmarshal(body, &all); err != nil {
		t.Fatalf("decode models: %v", err)
	}
	for _, model := range all.Models {
		if strings.HasPrefix(model.ID, "anthropic/") {
			t.Errorf("includeUnavailable listed an unconfigured catalog provider: %s", model.ID)
		}
	}
}

// TestSessionModelSelectionIsValidatedAndDurable proves PATCH /sessions/{id}
// stores the exact selection and rejects an unknown variant.
func TestSessionModelSelectionIsValidatedAndDurable(t *testing.T) {
	t.Parallel()

	ts, store := modelTestServer(t)
	ctx := context.Background()
	workspace, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	status, body := configRequest(t, http.MethodPatch, ts.URL+"/api/v1/sessions/"+session.ID,
		`{"model":"local/m1#fast"}`)
	if status != http.StatusOK {
		t.Fatalf("PATCH status = %d, body = %s", status, body)
	}
	var updated struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &updated); err != nil {
		t.Fatalf("decode session: %v", err)
	}
	if updated.Model != "local/m1#fast" {
		t.Errorf("model = %q, want the exact selection", updated.Model)
	}
	stored, err := store.GetSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if stored.Model != "local/m1#fast" {
		t.Errorf("stored model = %q", stored.Model)
	}

	status, body = configRequest(t, http.MethodPatch, ts.URL+"/api/v1/sessions/"+session.ID,
		`{"model":"local/m1#missing"}`)
	if status != http.StatusBadRequest {
		t.Fatalf("unknown variant status = %d, body = %s", status, body)
	}
	if code := decodeErrorCode(t, body); code != "model_variant_unavailable" {
		t.Errorf("error code = %q, want model_variant_unavailable", code)
	}
	if stored, err = store.GetSession(ctx, session.ID); err != nil || stored.Model != "local/m1#fast" {
		t.Errorf("a rejected selection changed the session: %+v (%v)", stored, err)
	}
}

// TestStoredCredentialNeedsAConfiguredProvider proves a stored credential
// adds no provider of its own: the catalog lists models only for a provider
// the user declared, and the stored credential then makes them available.
func TestStoredCredentialNeedsAConfiguredProvider(t *testing.T) {
	t.Setenv("ARTEMIS_TEST_CREDENTIAL_PASS", "test-passphrase")

	credentials, err := credential.New(context.Background(), credential.Options{
		Mode:             credential.ModeFile,
		Path:             filepath.Join(t.TempDir(), "credentials.age"),
		PassphraseEnv:    "ARTEMIS_TEST_CREDENTIAL_PASS",
		ScryptWorkFactor: 10,
	})
	if err != nil {
		t.Fatalf("credential.New: %v", err)
	}
	configHome := filepath.Join(t.TempDir(), "config")
	if err := os.MkdirAll(configHome, 0o755); err != nil {
		t.Fatalf("mkdir config: %v", err)
	}
	srv := startTestServer(t, daemon.Options{
		StateDir:    t.TempDir(),
		ConfigHome:  configHome,
		Listen:      "127.0.0.1:0",
		Credentials: credentials,
	})
	client := testClient(t)
	token := srv.LocalToken()
	response, body := doJSONBody(t, client, http.MethodPut,
		srv.Endpoint()+"/api/v1/credentials/providers/anthropic", token,
		map[string]string{"value": "sk-stored-anthropic"})
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("PUT credential status = %d, body = %s", response.StatusCode, body)
	}
	response, body = doJSON(t, client, http.MethodGet, srv.Endpoint()+"/api/v1/models", token)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET models status = %d, body = %s", response.StatusCode, body)
	}
	if strings.Contains(string(body), "sk-stored-anthropic") {
		t.Fatalf("models leaked the stored credential: %s", body)
	}
	var list modelListBody
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode models: %v", err)
	}
	if _, ok := findModelInList(list, "anthropic/claude-sonnet-5"); ok {
		t.Fatal("a stored credential added a provider without a configuration entry")
	}

	// The user declares the provider: its catalog models appear, available
	// through the stored credential.
	writeConfig(t, filepath.Join(configHome, "artemis.json"), `{"providers": {"anthropic": {
		"name": "Anthropic", "protocol": "anthropic-messages",
		"baseURL": "https://api.anthropic.com", "auth": {"type": "store"}}}}`)
	response, body = doJSON(t, client, http.MethodPost, srv.Endpoint()+"/api/v1/config/reload", token)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("reload status = %d, body = %s", response.StatusCode, body)
	}
	response, body = doJSON(t, client, http.MethodGet, srv.Endpoint()+"/api/v1/models", token)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET models status = %d, body = %s", response.StatusCode, body)
	}
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode models: %v", err)
	}
	model, ok := findModelInList(list, "anthropic/claude-sonnet-5")
	if !ok {
		t.Fatal("the configured provider's catalog models are missing")
	}
	if !model.Available {
		t.Errorf("anthropic model is unavailable: %s", model.Reason)
	}
}

func findModelInList(list modelListBody, id string) (modelSummaryBody, bool) {
	for _, model := range list.Models {
		if model.ID == id {
			return model, true
		}
	}
	return modelSummaryBody{}, false
}

// TestConfiguredProviderCredentialSurvivesARestart proves a declared catalog
// provider whose credential sits in the store is available immediately after
// a restart.
func TestConfiguredProviderCredentialSurvivesARestart(t *testing.T) {
	t.Setenv("ARTEMIS_TEST_CREDENTIAL_PASS", "test-passphrase")

	configHome := filepath.Join(t.TempDir(), "config")
	if err := os.MkdirAll(configHome, 0o755); err != nil {
		t.Fatalf("mkdir config: %v", err)
	}
	writeConfig(t, filepath.Join(configHome, "artemis.json"), `{"providers": {"anthropic": {
		"name": "Anthropic", "protocol": "anthropic-messages",
		"baseURL": "https://api.anthropic.com", "auth": {"type": "store"}}}}`)
	path := filepath.Join(t.TempDir(), "credentials.age")
	open := func() *credential.Store {
		t.Helper()
		store, err := credential.New(context.Background(), credential.Options{
			Mode:             credential.ModeFile,
			Path:             path,
			PassphraseEnv:    "ARTEMIS_TEST_CREDENTIAL_PASS",
			ScryptWorkFactor: 10,
		})
		if err != nil {
			t.Fatalf("credential.New: %v", err)
		}
		return store
	}

	// The previous run stored the key; the fresh store over the same file is
	// the restarted daemon's store.
	key, err := credential.NewKey(string(credential.ScopeProviders), "anthropic")
	if err != nil {
		t.Fatalf("NewKey: %v", err)
	}
	if err := open().Set(context.Background(), key, secret.New("sk-stored-anthropic")); err != nil {
		t.Fatalf("Set: %v", err)
	}
	restarted := open()
	srv := startTestServer(t, daemon.Options{
		StateDir:    t.TempDir(),
		ConfigHome:  configHome,
		Listen:      "127.0.0.1:0",
		Credentials: restarted,
	})
	client := testClient(t)
	token := srv.LocalToken()
	response, body := doJSON(t, client, http.MethodGet, srv.Endpoint()+"/api/v1/models", token)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET models status = %d, body = %s", response.StatusCode, body)
	}
	if strings.Contains(string(body), "sk-stored-anthropic") {
		t.Fatalf("models leaked the stored credential: %s", body)
	}
	var list modelListBody
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode models: %v", err)
	}
	model, ok := findModelInList(list, "anthropic/claude-sonnet-5")
	if !ok {
		t.Fatal("the configured provider lost its catalog models after a restart")
	}
	if !model.Available {
		t.Errorf("anthropic model is unavailable after restart: %s", model.Reason)
	}
}

// restartKeychain is an enumerable in-memory keychain standing in for the OS
// secret service. Its Names method satisfies the credential store's optional
// enumeration seam, like the macOS dump or the Secret Service search do.
type restartKeychain struct {
	mu    sync.Mutex
	items map[string]string
}

func (k *restartKeychain) Available(context.Context) error { return nil }

func (k *restartKeychain) Get(_ context.Context, service, account string) (secret.Secret, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if value, ok := k.items[service+"/"+account]; ok {
		return secret.New(value), nil
	}
	return secret.Secret{}, credential.ErrNotFound
}

func (k *restartKeychain) Set(_ context.Context, service, account string, value secret.Secret) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.items[service+"/"+account] = value.Value()
	return nil
}

func (k *restartKeychain) Delete(_ context.Context, service, account string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.items, service+"/"+account)
	return nil
}

func (k *restartKeychain) Names(context.Context) ([]string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	names := make([]string, 0, len(k.items))
	for key := range k.items {
		if name, ok := strings.CutPrefix(key, credential.Service+"/"); ok && name != "" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names, nil
}

// TestKeychainConfiguredProviderCredentialSurvivesARestart proves the
// keychain path of the restart: a configured provider whose only credential
// sits in an enumerable keychain is available in GET /models after a restart.
func TestKeychainConfiguredProviderCredentialSurvivesARestart(t *testing.T) {
	configHome := filepath.Join(t.TempDir(), "config")
	if err := os.MkdirAll(configHome, 0o755); err != nil {
		t.Fatalf("mkdir config: %v", err)
	}
	writeConfig(t, filepath.Join(configHome, "artemis.json"), `{"providers": {"anthropic": {
		"name": "Anthropic", "protocol": "anthropic-messages",
		"baseURL": "https://api.anthropic.com", "auth": {"type": "store"}}}}`)
	keychain := &restartKeychain{items: map[string]string{}}
	newStore := func() *credential.Store {
		t.Helper()
		store, err := credential.New(context.Background(), credential.Options{
			Mode:     credential.ModeKeychain,
			Keychain: keychain,
		})
		if err != nil {
			t.Fatalf("credential.New: %v", err)
		}
		return store
	}

	// The previous run stored the key; the fresh store over the same keychain
	// is the restarted daemon's store.
	key, err := credential.NewKey(string(credential.ScopeProviders), "anthropic")
	if err != nil {
		t.Fatalf("NewKey: %v", err)
	}
	if err := newStore().Set(context.Background(), key, secret.New("sk-stored-anthropic")); err != nil {
		t.Fatalf("Set: %v", err)
	}
	restarted := newStore()
	srv := startTestServer(t, daemon.Options{
		StateDir:    t.TempDir(),
		ConfigHome:  configHome,
		Listen:      "127.0.0.1:0",
		Credentials: restarted,
	})
	client := testClient(t)
	token := srv.LocalToken()
	response, body := doJSON(t, client, http.MethodGet, srv.Endpoint()+"/api/v1/models", token)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET models status = %d, body = %s", response.StatusCode, body)
	}
	if strings.Contains(string(body), "sk-stored-anthropic") {
		t.Fatalf("models leaked the stored credential: %s", body)
	}
	var list modelListBody
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode models: %v", err)
	}
	model, ok := findModelInList(list, "anthropic/claude-sonnet-5")
	if !ok {
		t.Fatal("the configured provider lost its keychain-backed catalog models after a restart")
	}
	if !model.Available {
		t.Errorf("anthropic model is unavailable after restart: %s", model.Reason)
	}
}
