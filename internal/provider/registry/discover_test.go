package registry_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/credential"
	"github.com/ijkzen/artemis/internal/provider/registry"
	"github.com/ijkzen/artemis/internal/secret"
)

// The discovery request carries the provider's credential in the protocol's
// header and returns the sorted model IDs.
func TestRemoteModelsUsesTheProtocolHeaders(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		protocol string
		check    func(*testing.T, *http.Request)
	}{
		{
			name:     "openai",
			protocol: "openai-chat",
			check: func(t *testing.T, r *http.Request) {
				t.Helper()
				if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
					t.Errorf("Authorization = %q, want the bearer key", got)
				}
			},
		},
		{
			name:     "anthropic",
			protocol: "anthropic-messages",
			check: func(t *testing.T, r *http.Request) {
				t.Helper()
				if got := r.Header.Get("x-api-key"); got != "test-key" {
					t.Errorf("x-api-key = %q, want the key", got)
				}
				if got := r.Header.Get("anthropic-version"); got == "" {
					t.Error("anthropic-version header is missing")
				}
			},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/models" {
					t.Errorf("request = %s %s, want GET /models", r.Method, r.URL.Path)
				}
				tc.check(t, r)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":[{"id":"zeta"},{"id":"alpha","display_name":"Alpha"}]}`))
			}))
			t.Cleanup(server.Close)
			keychain := newFakeKeychain()
			if err := keychain.Set(context.Background(), credential.Service, "providers/p", secret.New("test-key")); err != nil {
				t.Fatalf("seed the keychain: %v", err)
			}
			registryService, _ := newRegistry(t, map[string]config.Provider{
				"p": {
					ID:       "p",
					Protocol: tc.protocol,
					BaseURL:  server.URL,
					Auth:     config.Auth{Type: config.AuthStore},
				},
			}, keychain, nil, nil)
			models, err := registryService.RemoteModels(context.Background(), "p")
			if err != nil {
				t.Fatalf("RemoteModels: %v", err)
			}
			if len(models) != 2 || models[0].ID != "alpha" || models[1].ID != "zeta" {
				t.Fatalf("models = %+v, want alpha then zeta", models)
			}
			if models[0].Name != "Alpha" {
				t.Errorf("alpha name = %q, want Alpha", models[0].Name)
			}
		})
	}
}

// A provider without a usable endpoint or credential is refused before any
// request leaves.
func TestRemoteModelsRefusesAProviderThatIsNotReady(t *testing.T) {
	t.Parallel()
	registryService, _ := newRegistry(t, map[string]config.Provider{
		"p": {ID: "p", Protocol: "openai-chat"},
	}, nil, nil, nil)
	if _, err := registryService.RemoteModels(context.Background(), "p"); !errors.Is(err, registry.ErrProviderNotReady) {
		t.Fatalf("RemoteModels error = %v, want ErrProviderNotReady", err)
	}
}
