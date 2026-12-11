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
	"testing"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/catalog"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/provider/registry"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// providerDocHarness is one daemon over a config home with an annotated
// global document, wired the way the server wires the catalog.
type providerDocHarness struct {
	ts         *httptest.Server
	manager    *config.Manager
	configPath string
}

func newProviderDocHarness(t *testing.T, document string) *providerDocHarness {
	t.Helper()
	base := t.TempDir()
	configHome := filepath.Join(base, "config")
	if err := os.MkdirAll(configHome, 0o755); err != nil {
		t.Fatalf("mkdir config: %v", err)
	}
	configPath := filepath.Join(configHome, "artemis.jsonc")
	if document != "" {
		writeConfig(t, configPath, document)
	}
	manager := config.New(config.Options{Home: base, ConfigHome: configHome})
	t.Cleanup(manager.Close)

	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	models, err := catalog.New(catalog.Options{
		DisableRefresh: true,
		Getenv:         func(string) string { return "" },
		Config: func(context.Context, string) (*config.Resolved, error) {
			return manager.Global(), nil
		},
	})
	if err != nil {
		t.Fatalf("catalog.New: %v", err)
	}
	providers := registry.New(registry.Options{
		Resolve: func(context.Context, string) (*config.Resolved, error) {
			return manager.Global(), nil
		},
		Getenv: func(string) string { return "" },
		CatalogProvider: func(providerID string) (registry.CatalogProvider, bool) {
			defaults, ok := models.ProviderDefaults(providerID)
			if !ok {
				return registry.CatalogProvider{}, false
			}
			return catalogProviderView(defaults), true
		},
		CatalogProviders: func() []registry.CatalogProvider {
			return catalogProviderViews(models.CatalogProviders())
		},
		AllCatalogProviders: func() []registry.CatalogProvider {
			return catalogProviderViews(models.AllProviderDefaults())
		},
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
	return &providerDocHarness{ts: ts, manager: manager, configPath: configPath}
}

// The provider editor's document endpoints: a redacted read with the
// revision to write against, a structured write that keeps the document's
// comments, a write-only credential path, and the conflicts the editor
// resolves.

// The settings search asks for the whole catalog; the default listing still
// carries only configured or usable providers.
func TestListProvidersIncludesTheCatalogOnRequest(t *testing.T) {
	h := newProviderDocHarness(t, "")
	status, body := configRequest(t, http.MethodGet, h.ts.URL+"/api/v1/providers", "")
	if status != http.StatusOK {
		t.Fatalf("default list status = %d, body = %s", status, body)
	}
	if !strings.Contains(string(body), `"providers":[]`) {
		t.Fatalf("default list = %s, want empty", body)
	}

	status, body = configRequest(t, http.MethodGet, h.ts.URL+"/api/v1/providers?includeCatalog=true", "")
	if status != http.StatusOK {
		t.Fatalf("catalog list status = %d, body = %s", status, body)
	}
	var list struct {
		Providers []struct {
			ID        string `json:"id"`
			Source    string `json:"source"`
			Available bool   `json:"available"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode catalog list: %v", err)
	}
	var found bool
	for _, provider := range list.Providers {
		if provider.ID == "anthropic" {
			found = true
			if provider.Source != "catalog" || provider.Available {
				t.Errorf("anthropic = %+v, want an unavailable catalog entry", provider)
			}
		}
	}
	if !found {
		t.Fatalf("the catalog list has no anthropic entry: %s", body)
	}
}

// The model editor's endpoints write one overlay, list it, and remove it.
func TestProviderModelWriteAndList(t *testing.T) {
	h := newProviderDocHarness(t, `{
  "providers": {"gateway": {"name": "Gateway", "protocol": "openai-chat",
    "baseURL": "https://api.example.test/v1", "auth": {"type": "store"}}}
}`)
	revision := h.manager.Global().Revision
	status, body := configRequest(t, http.MethodGet, h.ts.URL+"/api/v1/providers/gateway/models", "")
	if status != http.StatusOK {
		t.Fatalf("list status = %d, body = %s", status, body)
	}
	var empty struct {
		ProviderID string `json:"providerID"`
		Revision   string `json:"revision"`
		Models     []any  `json:"models"`
	}
	if err := json.Unmarshal(body, &empty); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if empty.ProviderID != "gateway" || len(empty.Models) != 0 {
		t.Fatalf("empty list = %+v", empty)
	}

	write := `{"baseRevision":"` + revision + `","modelID":"claude-test","model":{
		"context":200000,"maxOutput":64000,"tools":true,"input":["text","image"],
		"reasoning":true,"variants":[{"id":"low","settings":{"reasoningEffort":"low"}},
		{"id":"high","settings":{"reasoningEffort":"high"}}]}}`
	status, body = configRequest(t, http.MethodPut, h.ts.URL+"/api/v1/providers/gateway/models", write)
	if status != http.StatusOK {
		t.Fatalf("write status = %d, body = %s", status, body)
	}
	var listed struct {
		Revision string `json:"revision"`
		Models   []struct {
			ID         string `json:"id"`
			Configured bool   `json:"configured"`
			Context    int64  `json:"context"`
			MaxOutput  int64  `json:"maxOutput"`
			Reasoning  bool   `json:"reasoning"`
			Variants   []struct {
				ID string `json:"id"`
			} `json:"variants"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &listed); err != nil {
		t.Fatalf("decode write: %v", err)
	}
	if len(listed.Models) != 1 {
		t.Fatalf("models = %+v, want one", listed.Models)
	}
	model := listed.Models[0]
	if model.ID != "claude-test" || !model.Configured || model.Context != 200000 ||
		model.MaxOutput != 64000 || !model.Reasoning || len(model.Variants) != 2 {
		t.Fatalf("written model = %+v", model)
	}

	status, body = configRequest(t, http.MethodDelete,
		h.ts.URL+"/api/v1/providers/gateway/models?modelID=claude-test&baseRevision="+listed.Revision, "")
	if status != http.StatusNoContent {
		t.Fatalf("delete status = %d, body = %s", status, body)
	}
	status, body = configRequest(t, http.MethodGet, h.ts.URL+"/api/v1/providers/gateway/models", "")
	if status != http.StatusOK {
		t.Fatalf("list after delete status = %d, body = %s", status, body)
	}
	if err := json.Unmarshal(body, &empty); err != nil {
		t.Fatalf("decode list after delete: %v", err)
	}
	if len(empty.Models) != 0 {
		t.Fatalf("models after delete = %+v", empty.Models)
	}
}

// Creating a provider refuses an existing ID and a catalog ID.
func TestCreateProviderDocumentRefusesCollisions(t *testing.T) {
	h := newProviderDocHarness(t, "")
	revision := h.manager.Global().Revision
	create := `{"id":"my-gateway","baseRevision":"` + revision + `","provider":{"name":"My gateway",
		"protocol":"openai-chat","baseURL":"https://api.example.test/v1","auth":{"type":"store"},"disabled":false}}`
	status, body := configRequest(t, http.MethodPost, h.ts.URL+"/api/v1/providers", create)
	if status != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", status, body)
	}
	var doc struct {
		ID       string `json:"id"`
		Revision string `json:"revision"`
		Source   string `json:"source"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	if doc.ID != "my-gateway" || doc.Source != "configured" {
		t.Fatalf("created = %+v", doc)
	}

	duplicate := strings.Replace(create, revision, doc.Revision, 1)
	status, body = configRequest(t, http.MethodPost, h.ts.URL+"/api/v1/providers", duplicate)
	if status != http.StatusConflict || !strings.Contains(string(body), "provider_exists") {
		t.Fatalf("duplicate create = %d %s, want provider_exists", status, body)
	}

	catalogCreate := `{"id":"openai","baseRevision":"` + doc.Revision + `","provider":{"name":"OpenAI",
		"protocol":"openai-chat","baseURL":"https://api.openai.com/v1","auth":{"type":"store"},"disabled":false}}`
	status, body = configRequest(t, http.MethodPost, h.ts.URL+"/api/v1/providers", catalogCreate)
	if status != http.StatusConflict || !strings.Contains(string(body), "provider_exists") {
		t.Fatalf("catalog create = %d %s, want provider_exists", status, body)
	}
}

// The recommendation endpoint returns matched metadata or the fallback.
func TestRecommendModelEndpoint(t *testing.T) {
	h := newProviderDocHarness(t, "")
	status, body := configRequest(t, http.MethodGet,
		h.ts.URL+"/api/v1/models/recommendation?modelID=claude-sonnet-4-5&providerID=gateway&protocol=openai-chat", "")
	if status != http.StatusOK {
		t.Fatalf("recommend status = %d, body = %s", status, body)
	}
	var recommendation struct {
		Matched   bool  `json:"matched"`
		Context   int64 `json:"context"`
		MaxOutput int64 `json:"maxOutput"`
		Variants  []struct {
			ID       string `json:"id"`
			Settings struct {
				ReasoningEffort string `json:"reasoningEffort"`
			} `json:"settings"`
		} `json:"variants"`
	}
	if err := json.Unmarshal(body, &recommendation); err != nil {
		t.Fatalf("decode recommendation: %v", err)
	}
	if !recommendation.Matched || recommendation.Context <= 0 || recommendation.MaxOutput <= 0 {
		t.Fatalf("recommendation = %+v, want a catalog match", recommendation)
	}
	for _, variant := range recommendation.Variants {
		if variant.Settings.ReasoningEffort == "" {
			t.Errorf("openai recommendation kept a non-effort variant: %+v", variant)
		}
	}

	status, body = configRequest(t, http.MethodGet,
		h.ts.URL+"/api/v1/models/recommendation?modelID=unknown-model", "")
	if status != http.StatusOK {
		t.Fatalf("miss status = %d, body = %s", status, body)
	}
	if !strings.Contains(string(body), `"matched":false`) {
		t.Fatalf("miss = %s, want matched false", body)
	}
}

func TestProviderDocumentReadsTheConfiguredProvider(t *testing.T) {
	h := newProviderDocHarness(t, `{
  // The model providers.
  "providers": {
    "openai": {"name": "OpenAI", "protocol": "openai-chat", "baseURL": "https://api.example.test/v1",
      "auth": {"type": "store"}, "headers": {"X-Note": "keep me"}}
  }
}`)
	status, body := configRequest(t, http.MethodGet, h.ts.URL+"/api/v1/providers/openai", "")
	if status != http.StatusOK {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	var doc struct {
		ID       string `json:"id"`
		Revision string `json:"revision"`
		Source   string `json:"source"`
		Provider struct {
			Name     string `json:"name"`
			Protocol string `json:"protocol"`
			BaseURL  string `json:"baseURL"`
			Auth     struct {
				Type string   `json:"type"`
				Env  []string `json:"env"`
			} `json:"auth"`
			Disabled bool `json:"disabled"`
		} `json:"provider"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if doc.ID != "openai" || doc.Source != "configured" {
		t.Errorf("id = %q source = %q, want openai/configured", doc.ID, doc.Source)
	}
	if !strings.HasPrefix(doc.Revision, "cfg_") {
		t.Errorf("revision = %q, want a cfg_ identifier", doc.Revision)
	}
	if doc.Provider.Protocol != "openai-chat" || doc.Provider.BaseURL != "https://api.example.test/v1" {
		t.Errorf("provider = %+v, want the configured values", doc.Provider)
	}
}

func TestProviderDocumentReadsCatalogDefaults(t *testing.T) {
	h := newProviderDocHarness(t, "{}")
	status, body := configRequest(t, http.MethodGet, h.ts.URL+"/api/v1/providers/openai", "")
	if status != http.StatusOK {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	var doc struct {
		Source  string `json:"source"`
		Catalog bool   `json:"catalog"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if doc.Source != "catalog" || !doc.Catalog {
		t.Errorf("source = %q catalog = %v, want catalog/true", doc.Source, doc.Catalog)
	}
}

// A hand-written document may carry credentials in its base URL; the
// document the editor reads never echoes them (SEC-12).
func TestProviderDocumentRedactsTheBaseURL(t *testing.T) {
	h := newProviderDocHarness(t, `{"providers": {
		"openai": {"protocol": "openai-chat",
			"baseURL": "https://user:pass@api.example.test/v1?key=sk-canary#f"}}}`)
	status, body := configRequest(t, http.MethodGet, h.ts.URL+"/api/v1/providers/openai", "")
	if status != http.StatusOK {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	for _, leaked := range []string{"user:pass", "sk-canary", "#f"} {
		if strings.Contains(string(body), leaked) {
			t.Fatalf("the response leaks %q: %s", leaked, body)
		}
	}
	if !strings.Contains(string(body), "https://api.example.test/v1") {
		t.Errorf("the redacted endpoint is missing: %s", body)
	}
}

// The list endpoint answers under the same rule (SEC-12).
func TestProviderListRedactsTheBaseURL(t *testing.T) {
	h := newProviderDocHarness(t, `{"providers": {
		"openai": {"protocol": "openai-chat",
			"baseURL": "https://user:pass@api.example.test/v1?key=sk-canary"}}}`)
	status, body := configRequest(t, http.MethodGet, h.ts.URL+"/api/v1/providers", "")
	if status != http.StatusOK {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	if strings.Contains(string(body), "user:pass") || strings.Contains(string(body), "sk-canary") {
		t.Fatalf("the list leaks the credentials: %s", body)
	}
}

func TestProviderDocumentRefusesAnUnknownProvider(t *testing.T) {
	h := newProviderDocHarness(t, "{}")
	status, body := configRequest(t, http.MethodGet, h.ts.URL+"/api/v1/providers/no-such-provider", "")
	if status != http.StatusNotFound {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	if !strings.Contains(string(body), "provider_not_found") {
		t.Errorf("error code missing: %s", body)
	}
}

func TestProviderDocumentWriteRejectsALiteralCredential(t *testing.T) {
	h := newProviderDocHarness(t, `{"providers": {"openai": {"protocol": "openai-chat", "baseURL": "https://api.example.test/v1"}}}`)
	body := `{"baseRevision": "` + h.manager.Global().Revision + `", "provider": {"protocol": "openai-chat",
		"baseURL": "https://api.example.test/v1", "auth": {"type": "value"}, "disabled": false}}`
	status, out := configRequest(t, http.MethodPut, h.ts.URL+"/api/v1/providers/openai", body)
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", status, out)
	}
	if !strings.Contains(string(out), "provider_credential") {
		t.Errorf("error code missing: %s", out)
	}
}

func TestProviderDocumentWriteEnforcesTheBaseRevision(t *testing.T) {
	h := newProviderDocHarness(t, `{"providers": {"openai": {"protocol": "openai-chat", "baseURL": "https://api.example.test/v1"}}}`)
	body := `{"baseRevision": "cfg_00000000000000000000000000000000", "provider": {"protocol": "openai-responses",
		"baseURL": "https://api.example.test/v1", "auth": {"type": "store"}, "disabled": false}}`
	status, out := configRequest(t, http.MethodPut, h.ts.URL+"/api/v1/providers/openai", body)
	if status != http.StatusConflict {
		t.Fatalf("status = %d, body = %s", status, out)
	}
	if !strings.Contains(string(out), "provider_conflict") {
		t.Errorf("error code missing: %s", out)
	}
}

func TestProviderDocumentWritePreservesCommentsAndAdvancedKeys(t *testing.T) {
	h := newProviderDocHarness(t, `{
  // The model providers.
  "providers": {
    "openai": {
      "protocol": "openai-chat",
      "baseURL": "https://api.example.test/v1",
      // Note about the overlay.
      "body": {"temperature": 0},
      "auth": {"type": "store"}
    }
  }
}`)
	body := `{"baseRevision": "` + h.manager.Global().Revision + `", "provider": {"name": "OpenAI",
		"protocol": "openai-responses", "baseURL": "https://api.example.test/v1", "auth": {"type": "store"}, "disabled": false}}`
	status, out := configRequest(t, http.MethodPut, h.ts.URL+"/api/v1/providers/openai", body)
	if status != http.StatusOK {
		t.Fatalf("status = %d, body = %s", status, out)
	}
	data, err := os.ReadFile(h.configPath)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !strings.Contains(string(data), "// The model providers.") ||
		!strings.Contains(string(data), "// Note about the overlay.") {
		t.Errorf("comments were lost:\n%s", data)
	}
	if !strings.Contains(string(data), `"temperature": 0`) {
		t.Errorf("the advanced key was lost:\n%s", data)
	}
	if !strings.Contains(string(data), "openai-responses") {
		t.Errorf("the write never landed:\n%s", data)
	}
}

func TestProviderDocumentDeleteRefusesTheDefault(t *testing.T) {
	h := newProviderDocHarness(t, `{"model": "openai/gpt-5", "providers": {"openai": {"protocol": "openai-chat", "baseURL": "https://api.example.test/v1"}}}`)
	status, out := configRequest(t, http.MethodDelete,
		h.ts.URL+"/api/v1/providers/openai?baseRevision="+h.manager.Global().Revision, "")
	if status != http.StatusConflict {
		t.Fatalf("status = %d, body = %s", status, out)
	}
	if !strings.Contains(string(out), "provider_default") {
		t.Errorf("error code missing: %s", out)
	}
}

func TestProviderDocumentDeleteRemovesTheEntry(t *testing.T) {
	h := newProviderDocHarness(t, `{
  // The model providers.
  "providers": {
    "openai": {"protocol": "openai-chat", "baseURL": "https://api.example.test/v1"},
    "local": {"protocol": "openai-chat", "baseURL": "http://127.0.0.1:11434/v1", "auth": {"type": "none"}}
  }
}`)
	status, out := configRequest(t, http.MethodDelete,
		h.ts.URL+"/api/v1/providers/openai?baseRevision="+h.manager.Global().Revision, "")
	if status != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", status, out)
	}
	data, err := os.ReadFile(h.configPath)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if strings.Contains(string(data), `"openai"`) {
		t.Errorf("the entry survived the delete:\n%s", data)
	}
	if !strings.Contains(string(data), "local") || !strings.Contains(string(data), "// The model providers.") {
		t.Errorf("the sibling entry or comment was lost:\n%s", data)
	}
}

// A document that parses but cannot be spliced is a malformed global
// configuration, answered as config_invalid, not as an unclassified error.
func TestProviderDocumentWriteAnswersConfigInvalid(t *testing.T) {
	h := newProviderDocHarness(t, `{"providers": []}`)
	body := `{"baseRevision": "` + h.manager.Global().Revision + `", "provider": {"protocol": "openai-chat",
		"baseURL": "https://api.example.test/v1", "auth": {"type": "store"}, "disabled": false}}`
	status, out := configRequest(t, http.MethodPut, h.ts.URL+"/api/v1/providers/openai", body)
	if status != http.StatusConflict {
		t.Fatalf("status = %d, body = %s", status, out)
	}
	if !strings.Contains(string(out), "config_invalid") {
		t.Errorf("error code missing: %s", out)
	}
}

func TestProviderDocumentDeleteResetsACatalogProvider(t *testing.T) {
	h := newProviderDocHarness(t, "{}")
	status, out := configRequest(t, http.MethodDelete,
		h.ts.URL+"/api/v1/providers/openai?baseRevision="+h.manager.Global().Revision, "")
	if status != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", status, out)
	}
}

func catalogProviderView(defaults catalog.ProviderDefaults) registry.CatalogProvider {
	return registry.CatalogProvider{
		ID: defaults.ID, Name: defaults.Name, Protocol: defaults.Protocol,
		BaseURL: defaults.BaseURL, Env: defaults.Env, NoAuth: defaults.NoAuth,
	}
}

func catalogProviderViews(defaults []catalog.ProviderDefaults) []registry.CatalogProvider {
	out := make([]registry.CatalogProvider, 0, len(defaults))
	for _, item := range defaults {
		out = append(out, catalogProviderView(item))
	}
	return out
}
