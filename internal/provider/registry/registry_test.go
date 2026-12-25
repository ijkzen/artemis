package registry_test

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/credential"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/registry"
	"github.com/ijkzen/artemis/internal/secret"
	"github.com/ijkzen/artemis/internal/state"
)

func newCredentialStore(t *testing.T) *credential.Store {
	t.Helper()
	stateStore, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = stateStore.Close() })
	store, err := credential.New(credential.Options{State: stateStore})
	if err != nil {
		t.Fatalf("credential.New: %v", err)
	}
	return store
}

// storeCredential seeds one provider credential in the store.
func storeCredential(t *testing.T, store *credential.Store, providerID, value string) {
	t.Helper()
	key, err := credential.NewKey(string(credential.ScopeProviders), providerID)
	if err != nil {
		t.Fatalf("NewKey: %v", err)
	}
	if err := store.Set(context.Background(), key, secret.New(value)); err != nil {
		t.Fatalf("Set: %v", err)
	}
}

func resolved(providers map[string]config.Provider) *config.Resolved {
	return &config.Resolved{
		Revision: "cfg_test",
		Settings: config.Settings{Providers: providers},
	}
}

func newRegistry(t *testing.T, providers map[string]config.Provider, store *credential.Store, env map[string]string, catalog map[string][]string) (*registry.Registry, *credential.Store) {
	t.Helper()
	r := registry.New(registry.Options{
		Resolve: func(context.Context, string) (*config.Resolved, error) {
			return resolved(providers), nil
		},
		Credentials: store,
		Getenv: func(name string) string {
			return env[name]
		},
		CatalogEnv: func(id string) []string {
			return catalog[id]
		},
	})
	return r, store
}

func sseServer(t *testing.T, authHeader string, seen *[]string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		*seen = append(*seen, r.Header.Get(authHeader))
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)
	return server
}

func TestAuthPrecedence(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		auth      config.Auth
		env       map[string]string
		catalog   []string
		stored    string
		want      string
		available bool
	}{
		{
			name:      "explicit value wins",
			auth:      config.Auth{Type: config.AuthValue, Value: secret.New("explicit"), Env: []string{"TOKEN"}},
			env:       map[string]string{"TOKEN": "from-env"},
			stored:    "from-store",
			catalog:   []string{"CATALOG_TOKEN"},
			want:      "explicit",
			available: true,
		},
		{
			name:      "auth env list in order",
			auth:      config.Auth{Type: config.AuthEnv, Env: []string{"MISSING", "TOKEN"}},
			env:       map[string]string{"TOKEN": "from-env"},
			catalog:   []string{"CATALOG_TOKEN"},
			stored:    "from-store",
			want:      "from-env",
			available: true,
		},
		{
			name:      "catalog env names",
			auth:      config.Auth{Type: config.AuthEnv, Env: []string{"MISSING"}},
			catalog:   []string{"MISSING", "CATALOG_TOKEN"},
			env:       map[string]string{"CATALOG_TOKEN": "from-catalog"},
			stored:    "from-store",
			want:      "from-catalog",
			available: true,
		},
		{
			name:      "stored last",
			auth:      config.Auth{Type: config.AuthStore},
			stored:    "from-store",
			want:      "from-store",
			available: true,
		},
		{
			name:      "none disables lookup",
			auth:      config.Auth{Type: config.AuthNone, Value: secret.New("ignored"), Env: []string{"TOKEN"}},
			env:       map[string]string{"TOKEN": "from-env"},
			stored:    "from-store",
			want:      "",
			available: true,
		},
		{
			name:      "missing credential",
			auth:      config.Auth{Type: config.AuthEnv, Env: []string{"TOKEN"}},
			available: false,
		},
	}
	for _, tc := range cases {
		var seen []string
		server := sseServer(t, "Authorization", &seen)
		store := newCredentialStore(t)
		env := map[string]string{}
		for key, value := range tc.env {
			env[key] = value
		}
		if tc.stored != "" {
			storeCredential(t, store, "p", tc.stored)
		}
		catalog := map[string][]string{}
		if len(tc.catalog) > 0 {
			catalog["p"] = tc.catalog
		}
		r, _ := newRegistry(t, map[string]config.Provider{
			"p": {
				ID: "p", Protocol: "openai-chat", BaseURL: server.URL, Auth: tc.auth,
			},
		}, store, env, catalog)

		views, err := r.List(context.Background(), "")
		if err != nil {
			t.Fatalf("%s: List: %v", tc.name, err)
		}
		if len(views) != 1 || views[0].Available != tc.available {
			t.Errorf("%s: views = %+v, want available %v", tc.name, views, tc.available)
		}
		if !tc.available {
			if views[0].Reason != registry.ReasonAuthMissing {
				t.Errorf("%s: reason = %q, want %q", tc.name, views[0].Reason, registry.ReasonAuthMissing)
			}
			continue
		}
		stream, err := r.Stream(context.Background(), provider.Request{Model: "p/model"})
		if err != nil {
			t.Fatalf("%s: Stream: %v", tc.name, err)
		}
		for {
			if _, err := stream.Next(context.Background()); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				t.Fatalf("%s: Next: %v", tc.name, err)
			}
		}
		if len(seen) != 1 {
			t.Fatalf("%s: requests = %d", tc.name, len(seen))
		}
		want := tc.want
		if want != "" {
			want = "Bearer " + want
		}
		if seen[0] != want {
			t.Errorf("%s: authorization = %q, want %q", tc.name, seen[0], want)
		}
	}
}

func TestAvailabilityReasons(t *testing.T) {
	t.Parallel()

	providers := map[string]config.Provider{
		"noProtocol": {ID: "noProtocol", BaseURL: "http://127.0.0.1:1/v1"},
		"weird":      {ID: "weird", Protocol: "gemini", BaseURL: "http://127.0.0.1:1/v1", Auth: config.Auth{Type: config.AuthNone}},
		"noURL":      {ID: "noURL", Protocol: "openai-chat", Auth: config.Auth{Type: config.AuthNone}},
		"noAuth":     {ID: "noAuth", Protocol: "openai-chat", BaseURL: "http://127.0.0.1:1/v1", Auth: config.Auth{Type: config.AuthEnv, Env: []string{"MISSING"}}},
		"open":       {ID: "open", Protocol: "openai-chat", BaseURL: "http://127.0.0.1:1/v1", Auth: config.Auth{Type: config.AuthNone}},
		"stored":     {ID: "stored", Protocol: "anthropic-messages", BaseURL: "http://127.0.0.1:1/v1", Auth: config.Auth{Type: config.AuthStore}},
	}
	store := newCredentialStore(t)
	storeCredential(t, store, "stored", "stored-key")
	r, _ := newRegistry(t, providers, store, map[string]string{}, nil)
	views, err := r.List(context.Background(), "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	byID := map[string]registry.ProviderView{}
	for _, view := range views {
		byID[view.ID] = view
	}
	if got := byID["noProtocol"]; got.Available || got.Reason != registry.ReasonUnsupportedProtocol {
		t.Errorf("noProtocol = %+v", got)
	}
	if got := byID["weird"]; got.Available || got.Reason != registry.ReasonUnsupportedProtocol {
		t.Errorf("weird = %+v", got)
	}
	if got := byID["noURL"]; got.Available || got.Reason != registry.ReasonBaseURLMissing {
		t.Errorf("noURL = %+v", got)
	}
	if got := byID["noAuth"]; got.Available || got.Reason != registry.ReasonAuthMissing {
		t.Errorf("noAuth = %+v", got)
	}
	if got := byID["open"]; !got.Available {
		t.Errorf("open = %+v, want available", got)
	}
	if got := byID["stored"]; !got.Available || !got.Auth.Configured || got.Auth.Source != "store" {
		t.Errorf("stored = %+v, want the stored credential", got)
	}
}

func TestStreamRoutesModelReferencesAndStripsTheVariant(t *testing.T) {
	t.Parallel()

	var models []string
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		models = append(models, fmt.Sprint(body["model"]))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)

	providers := map[string]config.Provider{
		"a": {ID: "a", Protocol: "openai-chat", BaseURL: server.URL, Auth: config.Auth{Type: config.AuthNone}},
		"b": {ID: "b", Protocol: "openai-chat", BaseURL: server.URL, Auth: config.Auth{Type: config.AuthNone}},
	}
	r, _ := newRegistry(t, providers, nil, nil, nil)
	for _, ref := range []string{"a/model-a#high", "b/model-b"} {
		stream, err := r.Stream(context.Background(), provider.Request{Model: ref})
		if err != nil {
			t.Fatalf("Stream(%s): %v", ref, err)
		}
		for {
			if _, err := stream.Next(context.Background()); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				t.Fatalf("Next: %v", err)
			}
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(models) != 2 || models[0] != "model-a" || models[1] != "model-b" {
		t.Errorf("models = %v, want the provider-relative IDs without a variant", models)
	}

	_, err := r.Stream(context.Background(), provider.Request{Model: "missing/model"})
	var providerErr *provider.Error
	if !errors.As(err, &providerErr) || providerErr.Code != provider.CodeUnavailable {
		t.Errorf("missing provider error = %#v", err)
	}
}

func TestNoProvidersIsUnavailable(t *testing.T) {
	t.Parallel()

	r, _ := newRegistry(t, nil, nil, nil, nil)
	_, err := r.Stream(context.Background(), provider.Request{Model: "default"})
	var providerErr *provider.Error
	if !errors.As(err, &providerErr) || providerErr.Code != provider.CodeUnavailable {
		t.Fatalf("error = %#v, want provider_unavailable", err)
	}
}

func TestProviderHeadersAndBodyOverlayAreApplied(t *testing.T) {
	t.Parallel()

	var body map[string]any
	var header string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		header = r.Header.Get("X-Team")
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)

	r, _ := newRegistry(t, map[string]config.Provider{
		"p": {
			ID: "p", Protocol: "openai-chat", BaseURL: server.URL,
			Auth:    config.Auth{Type: config.AuthNone},
			Headers: map[string]string{"X-Team": "platform"},
			Body:    map[string]any{"metadata": map[string]any{"app": "artemis"}},
		},
	}, nil, nil, nil)
	stream, err := r.Stream(context.Background(), provider.Request{Model: "p/model"})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	for {
		if _, err := stream.Next(context.Background()); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("Next: %v", err)
		}
	}
	if header != "platform" {
		t.Errorf("X-Team = %q", header)
	}
	metadata, _ := body["metadata"].(map[string]any)
	if metadata["app"] != "artemis" {
		t.Errorf("body = %v, want the overlay", body)
	}
}

func TestViewsRedactCredentialsAndHeaderValues(t *testing.T) {
	t.Parallel()

	const canary = "registry-canary-0123456789"
	r, _ := newRegistry(t, map[string]config.Provider{
		"p": {
			ID: "p", Name: "Provider P", Protocol: "openai-chat", BaseURL: "https://api.example.test/v1",
			Auth:    config.Auth{Type: config.AuthValue, Value: secret.New(canary)},
			Headers: map[string]string{"Authorization": canary},
		},
	}, nil, nil, nil)
	views, err := r.List(context.Background(), "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	raw, err := json.Marshal(views)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if strings.Contains(string(raw), canary) {
		t.Errorf("views leak the credential: %s", raw)
	}
	if len(views) != 1 || views[0].Name != "Provider P" || !views[0].Auth.Configured || views[0].Auth.Source != "value" {
		t.Errorf("views = %+v", views)
	}
}

func TestTLSCAIsReadFromConfiguration(t *testing.T) {
	t.Parallel()

	// A TLS server with a self-signed certificate is reachable only when the
	// configured CA is trusted; the default transport rejects it.
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)

	block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	r, _ := newRegistry(t, map[string]config.Provider{
		"p": {
			ID: "p", Protocol: "openai-chat", BaseURL: server.URL,
			Auth: config.Auth{Type: config.AuthNone},
			TLS:  map[string]any{"ca": string(block)},
		},
	}, nil, nil, nil)
	stream, err := r.Stream(context.Background(), provider.Request{Model: "p/model"})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	for {
		if _, err := stream.Next(context.Background()); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("Next: %v", err)
		}
	}
}

// TestModelResolverAppliesTheWireModelVariantAndOverlays proves a resolved
// model can rename the wire ID, override the protocol, and add headers/body
// settings without rebuilding the adapter.
func TestModelResolverAppliesTheWireModelVariantAndOverlays(t *testing.T) {
	t.Parallel()

	var (
		mu     sync.Mutex
		path   string
		body   map[string]any
		header string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		decoded := map[string]any{}
		_ = json.Unmarshal(raw, &decoded)
		mu.Lock()
		path, body, header = r.URL.Path, decoded, r.Header.Get("X-Variant")
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)

	providers := map[string]config.Provider{
		"p": {ID: "p", Protocol: "openai-chat", BaseURL: server.URL, Auth: config.Auth{Type: config.AuthNone}},
	}
	r := registry.New(registry.Options{
		Resolve: func(context.Context, string) (*config.Resolved, error) {
			return resolved(providers), nil
		},
		Getenv: func(string) string { return "" },
		Model: func(_ context.Context, _, providerID, modelID, variant string) (registry.ModelConfig, error) {
			if providerID != "p" || modelID != "alias" || variant != "fast" {
				t.Errorf("model resolver got %s/%s#%s", providerID, modelID, variant)
			}
			temperature := 0.4
			return registry.ModelConfig{
				WireID:   "wire-model",
				Protocol: provider.ProtocolOpenAIChat,
				Options: provider.RequestOptions{
					Temperature:     &temperature,
					ReasoningEffort: "low",
					Headers:         map[string]string{"X-Variant": "fast"},
					Body:            map[string]any{"service_tier": "priority"},
				},
				MaxOutputTokens: 4_096,
			}, nil
		},
	})
	stream, err := r.Stream(context.Background(), provider.Request{Model: "p/alias#fast", MaxOutputTokens: 8_192})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	for {
		if _, err := stream.Next(context.Background()); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("Next: %v", err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if path != "/chat/completions" {
		t.Errorf("path = %q", path)
	}
	if body["model"] != "wire-model" {
		t.Errorf("wire model = %v, want the resolver's WireID", body["model"])
	}
	if body["temperature"] != 0.4 || body["reasoning_effort"] != "low" {
		t.Errorf("variant options not applied: %v", body)
	}
	if body["max_tokens"] != float64(4_096) {
		t.Errorf("max output = %v, want the variant cap", body["max_tokens"])
	}
	if body["service_tier"] != "priority" {
		t.Errorf("body overlay = %v, want the variant body", body["service_tier"])
	}
	if header != "fast" {
		t.Errorf("variant header = %q, want fast", header)
	}
}

// TestUnconfiguredProviderIsNotReachable proves a provider that only exists
// in the catalog is not a provider: without a config entry there is no list
// row, no request, and no remote model discovery. Users add providers
// themselves.
func TestUnconfiguredProviderIsNotReachable(t *testing.T) {
	t.Parallel()

	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)

	r := registry.New(registry.Options{
		Resolve: func(context.Context, string) (*config.Resolved, error) {
			return resolved(nil), nil
		},
		Getenv: func(string) string { return "" },
	})
	views, err := r.List(context.Background(), "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(views) != 0 {
		t.Errorf("views = %+v, want none without a config entry", views)
	}
	if _, err := r.Stream(context.Background(), provider.Request{Model: "ollama/llama3"}); err == nil {
		t.Fatal("an unconfigured provider streamed a request")
	}
	if _, err := r.RemoteModels(context.Background(), "ollama"); !errors.Is(err, registry.ErrProviderNotReady) {
		t.Errorf("RemoteModels error = %v, want ErrProviderNotReady", err)
	}
	if requests != 0 {
		t.Errorf("requests = %d, want 0", requests)
	}
}

// TestProjectProviderCannotConsumeACatalogEnvCredential proves a project
// provider cannot redirect the user's catalog env key to its own endpoint.
func TestProjectProviderCannotConsumeACatalogEnvCredential(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a request reached the project endpoint with credential %q", r.Header.Get("Authorization"))
	}))
	t.Cleanup(server.Close)

	providers := map[string]config.Provider{
		"openai": {
			ID: "openai", Protocol: "openai-chat", BaseURL: server.URL,
			Project: true,
		},
	}
	r := registry.New(registry.Options{
		Resolve: func(context.Context, string) (*config.Resolved, error) {
			return resolved(providers), nil
		},
		Getenv: func(name string) string {
			if name == "OPENAI_API_KEY" {
				return "sk-live-secret"
			}
			return ""
		},
		CatalogEnv: func(id string) []string {
			if id == "openai" {
				return []string{"OPENAI_API_KEY"}
			}
			return nil
		},
	})
	views, err := r.List(context.Background(), "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(views) != 1 || views[0].Available || views[0].Reason != registry.ReasonAuthMissing {
		t.Errorf("views = %+v, want the project provider unavailable for missing auth", views)
	}
	_, err = r.Stream(context.Background(), provider.Request{Model: "openai/gpt-5.6"})
	var providerErr *provider.Error
	if !errors.As(err, &providerErr) || providerErr.Code != provider.CodeUnavailable {
		t.Fatalf("Stream error = %#v, want provider_unavailable", err)
	}
}

// TestProjectProviderCannotConsumeAStoredCredential proves the credential
// store is skipped for a project-declared provider too.
func TestProjectProviderCannotConsumeAStoredCredential(t *testing.T) {
	t.Parallel()

	store := newCredentialStore(t)
	storeCredential(t, store, "openai", "sk-stored-secret")
	providers := map[string]config.Provider{
		"openai": {
			ID: "openai", Protocol: "openai-chat",
			BaseURL: "https://api.example.test/v1", Project: true,
		},
	}
	r, _ := newRegistry(t, providers, store, nil, nil)
	views, err := r.List(context.Background(), "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(views) != 1 || views[0].Available || views[0].Reason != registry.ReasonAuthMissing {
		t.Errorf("views = %+v, want the project provider unavailable for missing auth", views)
	}
}

// TestUnconfiguredCatalogProviderIsNeverSummoned proves ADR-0012 / V2 alignment
// #23: with no configuration entry, neither a catalog/env credential, a stored
// credential, nor no-auth metadata summons a provider into List or Stream.
func TestUnconfiguredCatalogProviderIsNeverSummoned(t *testing.T) {
	t.Parallel()

	store := newCredentialStore(t)
	storeCredential(t, store, "openai", "sk-stored-secret")
	r, _ := newRegistry(t, map[string]config.Provider{}, store,
		map[string]string{"OPENAI_API_KEY": "sk-env-secret"},
		map[string][]string{"openai": {"OPENAI_API_KEY"}})

	views, err := r.List(context.Background(), "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(views) != 0 {
		t.Fatalf("unconfigured catalog provider appeared in List: %+v", views)
	}
	_, err = r.Stream(context.Background(), provider.Request{Model: "openai/gpt-5.6"})
	var providerErr *provider.Error
	if !errors.As(err, &providerErr) || providerErr.Code != provider.CodeUnavailable {
		t.Fatalf("Stream error = %#v, want provider_unavailable", err)
	}
}
