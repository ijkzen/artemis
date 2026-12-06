package catalog_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/catalog"
	"github.com/ijkzen/artemis/internal/config"
)

func TestOllamaDiscovery(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_, _ = w.Write([]byte(`{"models":[{"name":"llama3.2:latest"},{"name":"embed:latest"}]}`))
		case "/api/show":
			var request struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&request)
			if strings.HasPrefix(request.Model, "embed") {
				_, _ = w.Write([]byte(`{"capabilities":["embedding"]}`))
				return
			}
			_, _ = w.Write([]byte(`{"capabilities":["completion","tools","vision","thinking"],"model_info":{"llama.context_length":16384}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	discovery := catalog.NewDiscovery(catalog.DiscoveryOptions{
		HTTPClient: server.Client(),
		Endpoints: map[string]string{
			catalog.RuntimeOllama:   server.URL + "/v1",
			catalog.RuntimeLMStudio: "http://127.0.0.1:1",
			catalog.RuntimeVLLM:     "http://127.0.0.1:1",
		},
		Timeout: 2 * time.Second,
	})
	report, err := discovery.Probe(context.Background())
	if err == nil {
		t.Fatal("Probe succeeded, want the two dead endpoints to report failures")
	}
	if report.Failed != 2 {
		t.Errorf("failed = %d, want 2", report.Failed)
	}
	entry := findInventory(report.Providers, catalog.RuntimeOllama)
	if len(entry.Models) != 1 {
		t.Fatalf("ollama models = %+v, want one completion model", entry.Models)
	}
	model := entry.Models[0]
	if model.ID != "llama3.2:latest" || !model.Tools || !model.Vision || !model.Thinking {
		t.Errorf("model = %+v, want capabilities from the show response", model)
	}
	if model.Context != 16_384 {
		t.Errorf("context = %d, want 16384", model.Context)
	}
	if model.OutputLimit != 4_096 {
		t.Errorf("output limit = %d, want 4096", model.OutputLimit)
	}
}

func TestLMStudioDiscovery(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/models" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"models":[
			{"key":"qwen/qwen3-coder","display_name":"Qwen Coder","type":"llm","max_context_length":32768,"capabilities":["tool_use"]},
			{"key":"vision/vlm","display_name":"Vision","type":"vlm","max_context_length":8192},
			{"key":"embed/model","display_name":"Embed","type":"embeddings"}
		]}`))
	}))
	defer server.Close()

	discovery := catalog.NewDiscovery(catalog.DiscoveryOptions{
		HTTPClient: server.Client(),
		Endpoints: map[string]string{
			catalog.RuntimeOllama:   "http://127.0.0.1:1",
			catalog.RuntimeLMStudio: server.URL + "/v1",
			catalog.RuntimeVLLM:     "http://127.0.0.1:1",
		},
		Timeout: 2 * time.Second,
	})
	report, err := discovery.Probe(context.Background())
	if err == nil {
		t.Fatal("Probe succeeded, want the two dead endpoints to report failures")
	}
	entry := findInventory(report.Providers, catalog.RuntimeLMStudio)
	if len(entry.Models) != 2 {
		t.Fatalf("models = %+v, want the llm and vlm entries", entry.Models)
	}
	if !entry.Models[0].Tools || entry.Models[0].Context != 32_768 {
		t.Errorf("first model = %+v, want tool use and the reported context", entry.Models[0])
	}
	if !entry.Models[1].Vision || entry.Models[1].Tools {
		t.Errorf("second model = %+v, want vision without tool use", entry.Models[1])
	}
}

func TestVLLMDiscovery(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			_, _ = w.Write([]byte("ok"))
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[
				{"id":"meta-llama/Llama-4","owned_by":"vllm","max_model_len":65536},
				{"id":"some-other","owned_by":"other"}
			]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	discovery := catalog.NewDiscovery(catalog.DiscoveryOptions{
		HTTPClient: server.Client(),
		Endpoints: map[string]string{
			catalog.RuntimeOllama:   "http://127.0.0.1:1",
			catalog.RuntimeLMStudio: "http://127.0.0.1:1",
			catalog.RuntimeVLLM:     server.URL + "/v1",
		},
		Timeout: 2 * time.Second,
	})
	report, err := discovery.Probe(context.Background())
	if err == nil {
		t.Fatal("Probe succeeded, want the two dead endpoints to report failures")
	}
	entry := findInventory(report.Providers, catalog.RuntimeVLLM)
	if len(entry.Models) != 1 {
		t.Fatalf("models = %+v, want only the vllm-owned entry", entry.Models)
	}
	model := entry.Models[0]
	if model.ID != "meta-llama/Llama-4" || model.Context != 65_536 {
		t.Errorf("model = %+v, want the reported context", model)
	}
	if model.Tools {
		t.Error("vLLM flags are not discoverable; tools must default false")
	}
}

// TestDiscoveryFailureKeepsLastInventory proves a failed probe keeps the
// models discovered earlier and records a diagnostic.
func TestDiscoveryFailureKeepsLastInventory(t *testing.T) {
	t.Parallel()

	var fail atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		switch r.URL.Path {
		case "/api/tags":
			_, _ = w.Write([]byte(`{"models":[{"name":"llama"}]}`))
		case "/api/show":
			_, _ = w.Write([]byte(`{"capabilities":["completion"],"model_info":{"llama.context_length":8192}}`))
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
		t.Fatal("first probe failed")
	}
	before := findInventory(discovery.Inventory(), catalog.RuntimeOllama)
	if len(before.Models) != 1 {
		t.Fatalf("initial inventory = %+v", before)
	}
	fail.Store(true)
	if _, err := discovery.Probe(context.Background()); err == nil {
		t.Fatal("second probe should report the failure")
	}
	after := findInventory(discovery.Inventory(), catalog.RuntimeOllama)
	if len(after.Models) != 1 || after.Models[0].ID != "llama" {
		t.Errorf("inventory after failure = %+v, want the last successful models", after)
	}
	if after.LastError == "" {
		t.Error("a failed probe must record a diagnostic")
	}
	if after.LastSuccess.IsZero() {
		t.Error("the last successful probe time must survive a failure")
	}
}

// TestDiscoveryCadence proves the timer probes repeatedly after startup.
func TestDiscoveryCadence(t *testing.T) {
	t.Parallel()

	var hits atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer server.Close()

	discovery := catalog.NewDiscovery(catalog.DiscoveryOptions{
		HTTPClient: server.Client(),
		Endpoints: map[string]string{
			catalog.RuntimeOllama:   server.URL,
			catalog.RuntimeLMStudio: server.URL,
			catalog.RuntimeVLLM:     server.URL,
		},
		Timeout: 2 * time.Second,
	})
	service, err := catalog.New(catalog.Options{
		Dir:               t.TempDir(),
		Discovery:         discovery,
		DiscoveryInterval: 20 * time.Millisecond,
		RefreshInterval:   time.Hour,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service.Start(ctx)
	defer service.Close()

	deadline := time.Now().Add(2 * time.Second)
	for hits.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := hits.Load(); got < 3 {
		t.Fatalf("probe hits = %d, want the startup probe and at least one tick", got)
	}
}

func findInventory(entries []catalog.InventoryEntry, providerID string) catalog.InventoryEntry {
	for _, entry := range entries {
		if entry.ProviderID == providerID {
			return entry
		}
	}
	return catalog.InventoryEntry{}
}

var _ = fmt.Sprintf

// TestReloadAppliesConfiguredLoopbackEndpoints proves a config reload moves a
// configured local runtime endpoint into discovery without a restart.
func TestReloadAppliesConfiguredLoopbackEndpoints(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_, _ = w.Write([]byte(`{"models":[{"name":"reloaded"}]}`))
		case "/api/show":
			_, _ = w.Write([]byte(`{"capabilities":["completion"],"model_info":{"llama.context_length":4096}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	discovery := catalog.NewDiscovery(catalog.DiscoveryOptions{
		HTTPClient: server.Client(),
		Endpoints: map[string]string{
			catalog.RuntimeOllama:   "http://127.0.0.1:1",
			catalog.RuntimeLMStudio: "http://127.0.0.1:1",
			catalog.RuntimeVLLM:     "http://127.0.0.1:1",
		},
		Timeout: 2 * time.Second,
	})
	settings := config.DefaultSettings()
	settings.Providers = map[string]config.Provider{
		"ollama": {ID: "ollama", Protocol: "openai-chat", BaseURL: server.URL + "/v1"},
	}
	service, err := catalog.New(catalog.Options{
		Dir:            t.TempDir(),
		Discovery:      discovery,
		DisableRefresh: true,
		Config: func(context.Context, string) (*config.Resolved, error) {
			return &config.Resolved{Settings: settings}, nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := service.Reload(context.Background()); err == nil {
		t.Fatal("Reload should report the two dead runtimes")
	}
	entry := findInventory(service.DiscoveryReport().Providers, catalog.RuntimeOllama)
	if len(entry.Models) != 1 || entry.Models[0].ID != "reloaded" {
		t.Fatalf("inventory = %+v, want the reloaded endpoint's model", entry)
	}
}

// TestDiscoveryProviderDefaultsUseTheOpenAICompatiblePath proves a native
// runtime address becomes the /v1 base URL an adapter expects.
func TestDiscoveryProviderDefaultsUseTheOpenAICompatiblePath(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_, _ = w.Write([]byte(`{"models":[{"name":"llama"}]}`))
		case "/api/show":
			_, _ = w.Write([]byte(`{"capabilities":["completion"],"model_info":{"llama.context_length":4096}}`))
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
	service, err := catalog.New(catalog.Options{Dir: t.TempDir(), Discovery: discovery, DisableRefresh: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defaults, ok := service.ProviderDefaults(catalog.RuntimeOllama)
	if !ok {
		t.Fatal("ollama defaults missing")
	}
	if want := server.URL + "/v1"; defaults.BaseURL != want {
		t.Errorf("base URL = %q, want %q", defaults.BaseURL, want)
	}
	if !defaults.NoAuth {
		t.Error("a discovered local runtime must report no auth")
	}
}

// TestDiscoverySanitizesLocalModelText proves names a local runtime reports
// are sanitized before they reach the inventory or the merged catalog
// (INJ-8, ST-29): control characters are flattened, never carried through.
func TestDiscoverySanitizesLocalModelText(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_, _ = w.Write([]byte(`{"models":[{"name":"llama\u00073:latest"},{"name":"bad\nname"}]}`))
		case "/api/show":
			_, _ = w.Write([]byte(`{"capabilities":["completion","tools"]}`))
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
	report, err := discovery.Probe(context.Background())
	if err == nil {
		t.Fatal("Probe should report the two dead runtimes")
	}
	entry := findInventory(report.Providers, catalog.RuntimeOllama)
	if len(entry.Models) != 2 {
		t.Fatalf("ollama models = %+v, want two sanitized models", entry.Models)
	}
	first := entry.Models[0]
	if first.ID != "llama3:latest" || first.Name != "llama3:latest" {
		t.Errorf("first model = %+v, want the sanitized id llama3:latest", first)
	}
	second := entry.Models[1]
	if second.ID != "bad name" || second.Name != "bad name" {
		t.Errorf("second model = %+v, want the flattened name %q", second, "bad name")
	}

	service, err := catalog.New(catalog.Options{Dir: t.TempDir(), Discovery: discovery, DisableRefresh: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	list, err := service.Models(context.Background(), catalog.ListRequest{})
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	model, ok := findModel(list.Models, "ollama/llama3:latest")
	if !ok {
		t.Fatalf("models = %+v, want the discovered ollama model", list.Models)
	}
	if model.Name != "llama3:latest" {
		t.Errorf("merged model name = %q, want llama3:latest", model.Name)
	}
}
