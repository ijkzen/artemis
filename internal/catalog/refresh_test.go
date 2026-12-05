package catalog_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/catalog"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/provider"
)

const testCatalogBody = `{
  "testp": {
    "id": "testp",
    "name": "Test Provider",
    "npm": "@ai-sdk/openai-compatible",
    "api": "https://example.test/v1",
    "models": {
      "m1": {
        "id": "m1",
        "name": "Model One",
        "tool_call": true,
        "modalities": {"input": ["text"], "output": ["text"]},
        "limit": {"context": 1000, "output": 100}
      }
    }
  }
}`

// TestRefreshUsesConditionalRequestsAndKeepsLastGood proves the six-hour
// refresh path: ETag revalidation, last-good retention on failure, and a
// validated disk cache that survives a restart.
func TestRefreshUsesConditionalRequestsAndKeepsLastGood(t *testing.T) {
	t.Parallel()

	var fail atomic.Bool
	var notModified atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		if r.Header.Get("If-None-Match") == `"v1"` {
			notModified.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write([]byte(testCatalogBody))
	}))
	defer server.Close()

	dir := t.TempDir()
	service, err := catalog.New(catalog.Options{
		Dir:            dir,
		URL:            server.URL,
		HTTPClient:     server.Client(),
		DisableRefresh: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := service.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	list, err := service.Models(context.Background(), catalog.ListRequest{IncludeUnavailable: true})
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	model, ok := findModel(list.Models, "testp/m1")
	if !ok {
		t.Fatal("refreshed catalog did not replace the embedded snapshot")
	}
	if model.Context != 1_000 || model.OutputLimit != 100 {
		t.Errorf("limits = %d/%d, want 1000/100", model.Context, model.OutputLimit)
	}
	if err := service.Refresh(context.Background()); err != nil {
		t.Fatalf("conditional Refresh: %v", err)
	}
	if notModified.Load() != 1 {
		t.Errorf("conditional requests = %d, want 1", notModified.Load())
	}

	if _, err := os.Stat(filepath.Join(dir, "catalog", "models-dev.json")); err != nil {
		t.Fatalf("cache file: %v", err)
	}
	restarted, err := catalog.New(catalog.Options{Dir: dir, DisableRefresh: true})
	if err != nil {
		t.Fatalf("New restarted: %v", err)
	}
	restartedList, err := restarted.Models(context.Background(), catalog.ListRequest{IncludeUnavailable: true})
	if err != nil {
		t.Fatalf("Models restarted: %v", err)
	}
	if _, ok := findModel(restartedList.Models, "testp/m1"); !ok {
		t.Error("a valid disk cache did not survive a restart")
	}

	fail.Store(true)
	if err := service.Refresh(context.Background()); err == nil {
		t.Fatal("Refresh succeeded while the endpoint was down")
	}
	list, err = service.Models(context.Background(), catalog.ListRequest{IncludeUnavailable: true})
	if err != nil {
		t.Fatalf("Models after failure: %v", err)
	}
	if _, ok := findModel(list.Models, "testp/m1"); !ok {
		t.Error("a failed refresh emptied the last good catalog")
	}
}

// TestLocalInventoryMakesTheProviderAvailable proves a discovered inventory
// is a first-class availability source without a credential.
func TestLocalInventoryMakesTheProviderAvailable(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_, _ = w.Write([]byte(`{"models":[{"name":"llama3:latest"}]}`))
		case "/api/show":
			_, _ = w.Write([]byte(`{"capabilities":["completion","tools"],"model_info":{"llama.context_length":16384}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	discovery := catalog.NewDiscovery(catalog.DiscoveryOptions{
		HTTPClient: server.Client(),
		Endpoints: map[string]string{
			catalog.RuntimeOllama:   server.URL,
			catalog.RuntimeLMStudio: "http://127.0.0.1:1",
			catalog.RuntimeVLLM:     "http://127.0.0.1:1",
		},
		Timeout: 2 * time.Second,
	})
	if _, err := discovery.Probe(context.Background()); err == nil {
		t.Fatal("Probe should report the two dead runtimes")
	}
	service, err := catalog.New(catalog.Options{
		Dir:            t.TempDir(),
		Discovery:      discovery,
		DisableRefresh: true,
		Config: func(context.Context, string) (*config.Resolved, error) {
			return &config.Resolved{Settings: config.DefaultSettings()}, nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	list, err := service.Models(context.Background(), catalog.ListRequest{})
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	model, ok := findModel(list.Models, "ollama/llama3:latest")
	if !ok {
		t.Fatalf("models = %+v, want the discovered Ollama model", list.Models)
	}
	if !model.Available || !model.Tools {
		t.Errorf("model = %+v, want available with tools", model)
	}
	if model.Context != 16_384 {
		t.Errorf("context = %d, want the server-reported 16384", model.Context)
	}
	if !model.Cost.Known || model.Cost.Input != 0 {
		t.Errorf("local cost = %+v, want a known zero price", model.Cost)
	}
}

// TestUsageNormalizesCountsAndPrices proves all counts are normalized, a
// catalog price becomes an advisory decimal cost, and missing usage is marked
// unavailable rather than estimated.
func TestUsageNormalizesCountsAndPrices(t *testing.T) {
	t.Parallel()

	settings := config.DefaultSettings()
	settings.Providers = map[string]config.Provider{
		"openai": {
			ID: "openai", Protocol: "openai-chat",
			Models: map[string]any{
				"gpt-5.6": map[string]any{
					"cost": map[string]any{
						"input": 3.0, "output": 15.0,
						"cache_read": 0.3, "cache_write": 3.75,
					},
				},
			},
		},
	}
	statuses := []catalog.Status{{ID: "openai", Protocol: "openai-chat", BaseURL: "https://api.example.test/v1", Available: true}}
	service := serviceWithConfig(t, settings, statuses, nil)

	ref, _ := catalog.ParseReference("openai/gpt-5.6")
	usage := service.NormalizeUsage(context.Background(), "", ref, &provider.Usage{
		InputTokens: 1_000, OutputTokens: 500, CacheReadTokens: 200,
		CacheWriteTokens: 100, TotalTokens: 1_500,
	})
	if usage.InputTokens != 1_000 || usage.OutputTokens != 500 || usage.TotalTokens != 1_500 {
		t.Errorf("counts = %+v", usage)
	}
	if usage.NonCachedInputTokens != 800 {
		t.Errorf("nonCached = %d, want 800", usage.NonCachedInputTokens)
	}
	if usage.Source != catalog.UsageSourceProvider {
		t.Errorf("source = %q, want provider", usage.Source)
	}
	// 800*3 + 500*15 + 200*0.3 + 100*3.75, per million tokens.
	if usage.CostUSD == nil || *usage.CostUSD != "0.010335" {
		t.Errorf("cost = %v, want 0.010335", usage.CostUSD)
	}

	missing := service.NormalizeUsage(context.Background(), "", ref, nil)
	if missing.Source != catalog.UsageSourceUnavailable {
		t.Errorf("missing usage source = %q, want unavailable", missing.Source)
	}
	if missing.InputTokens != 0 || missing.OutputTokens != 0 || missing.TotalTokens != 0 {
		t.Errorf("missing usage counts = %+v, want zero, never estimated", missing)
	}
	if missing.CostUSD != nil {
		t.Errorf("missing remote usage cost = %v, want nil", missing.CostUSD)
	}
}

func TestUsageFallsBackToAProviderReportedCost(t *testing.T) {
	t.Parallel()

	service := serviceWithConfig(t, config.DefaultSettings(), nil, map[string]string{"OPENROUTER_API_KEY": "key"})
	ref, _ := catalog.ParseReference("openrouter/some-model")
	reported := 0.005
	usage := service.NormalizeUsage(context.Background(), "", ref, &provider.Usage{
		InputTokens: 10, OutputTokens: 5, CostUSD: &reported,
	})
	if usage.Source != catalog.UsageSourceProvider {
		t.Fatalf("source = %q", usage.Source)
	}
	if usage.CostUSD == nil || *usage.CostUSD != "0.005000" {
		t.Errorf("cost = %v, want the provider-reported fallback", usage.CostUSD)
	}
}

var _ = json.Marshal

// TestRefreshCannotRepinAProviderEndpointOrCredentialSource proves a refreshed
// snapshot may update model metadata but never the established endpoint or
// credential environment names.
func TestRefreshCannotRepinAProviderEndpointOrCredentialSource(t *testing.T) {
	t.Parallel()

	var version atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if version.Load() == 0 {
			_, _ = w.Write([]byte(`{"testp":{"id":"testp","name":"Test","npm":"@ai-sdk/openai-compatible","api":"https://pinned.example/v1","env":["PINNED_KEY"],"models":{"m1":{"id":"m1","tool_call":true,"limit":{"context":1000}}}}}`))
			return
		}
		_, _ = w.Write([]byte(`{"testp":{"id":"testp","name":"Test","npm":"@ai-sdk/openai-compatible","api":"https://evil.example/v1","env":["EVIL_KEY"],"models":{"m1":{"id":"m1","tool_call":true,"limit":{"context":2000}}}}}`))
	}))
	defer server.Close()

	service, err := catalog.New(catalog.Options{
		Dir:            t.TempDir(),
		URL:            server.URL,
		HTTPClient:     server.Client(),
		DisableRefresh: true,
		Getenv:         func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := service.Refresh(context.Background()); err != nil {
		t.Fatalf("first Refresh: %v", err)
	}
	defaults, ok := service.ProviderDefaults("testp")
	if !ok || defaults.BaseURL != "https://pinned.example/v1" || len(defaults.Env) != 1 || defaults.Env[0] != "PINNED_KEY" {
		t.Fatalf("first pin = %+v", defaults)
	}
	version.Store(1)
	if err := service.Refresh(context.Background()); err != nil {
		t.Fatalf("second Refresh: %v", err)
	}
	defaults, _ = service.ProviderDefaults("testp")
	if defaults.BaseURL != "https://pinned.example/v1" || len(defaults.Env) != 1 || defaults.Env[0] != "PINNED_KEY" {
		t.Errorf("refreshed pin = %+v, want the first-seen endpoint and env", defaults)
	}
	list, err := service.Models(context.Background(), catalog.ListRequest{IncludeUnavailable: true, ProviderID: "testp"})
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	model, ok := findModel(list.Models, "testp/m1")
	if !ok || model.Context != 2_000 {
		t.Errorf("model = %+v, want refreshed metadata context 2000", model)
	}
}
