package wire_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/wire"
)

// TestPostWithBaseOverridesEndpoint proves a per-request baseURL directs the
// call to that endpoint, keeps a base query string, and leaves the configured
// endpoint untouched.
func TestPostWithBaseOverridesEndpoint(t *testing.T) {
	t.Parallel()

	var configuredHits, overrideHits atomic.Int64
	configured := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		configuredHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer configured.Close()
	override := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		overrideHits.Add(1)
		if r.URL.Path != "/v2/chat/completions" {
			t.Errorf("override path = %q, want /v2/chat/completions", r.URL.Path)
		}
		if got := r.URL.Query().Get("api-version"); got != "2026" {
			t.Errorf("override query api-version = %q, want 2026", got)
		}
		if got := r.Header.Get("x-hook"); got != "yes" {
			t.Errorf("override header x-hook = %q, want yes", got)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer override.Close()

	client, err := wire.New(wire.Config{BaseURL: configured.URL})
	if err != nil {
		t.Fatalf("wire.New: %v", err)
	}
	resp, err := client.PostWithBase(context.Background(), override.URL+"/v2?api-version=2026",
		"/chat/completions", []byte(`{}`), map[string]string{"x-hook": "yes"})
	if err != nil {
		t.Fatalf("PostWithBase: %v", err)
	}
	_ = resp.Body.Close()
	if configuredHits.Load() != 0 || overrideHits.Load() != 1 {
		t.Errorf("hits = configured %d override %d, want 0/1", configuredHits.Load(), overrideHits.Load())
	}
}

// TestPostWithBaseRejectsUnsafeOverride proves an override to a public HTTP
// host is refused before any network call.
func TestPostWithBaseRejectsUnsafeOverride(t *testing.T) {
	t.Parallel()

	client, err := wire.New(wire.Config{BaseURL: "https://configured.example.test/v1"})
	if err != nil {
		t.Fatalf("wire.New: %v", err)
	}
	_, err = client.PostWithBase(context.Background(), "http://public.example.test/v1",
		"/chat/completions", []byte(`{}`), nil)
	var providerErr *provider.Error
	if !errors.As(err, &providerErr) || providerErr.Code != provider.CodeInvalidRequest {
		t.Fatalf("PostWithBase error = %v, want invalid_request", err)
	}
}
