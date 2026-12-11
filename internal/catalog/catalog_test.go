package catalog_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/catalog"
	"github.com/ijkzen/artemis/internal/config"
)

func TestParseReference(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     string
		want    catalog.Reference
		wantErr bool
	}{
		{
			name: "provider and model",
			raw:  "anthropic/claude-sonnet-5",
			want: catalog.Reference{ProviderID: "anthropic", ModelID: "claude-sonnet-5"},
		},
		{
			name: "variant",
			raw:  "openai/gpt-5.6#high",
			want: catalog.Reference{ProviderID: "openai", ModelID: "gpt-5.6", Variant: "high"},
		},
		{
			name: "model may contain a slash",
			raw:  "openrouter/meta-llama/llama-4#fast",
			want: catalog.Reference{ProviderID: "openrouter", ModelID: "meta-llama/llama-4", Variant: "fast"},
		},
		{
			name: "empty variant falls back to default",
			raw:  "openai/gpt-5.6#",
			want: catalog.Reference{ProviderID: "openai", ModelID: "gpt-5.6"},
		},
		{name: "missing provider", raw: "/gpt", wantErr: true},
		{name: "missing model", raw: "openai/", wantErr: true},
		{name: "missing separator", raw: "gpt-5.6", wantErr: true},
		{name: "empty", raw: "", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, err := catalog.ParseReference(test.raw)
			if test.wantErr {
				if err == nil {
					t.Fatalf("ParseReference(%q) = %+v, want an error", test.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseReference(%q): %v", test.raw, err)
			}
			if got != test.want {
				t.Errorf("ParseReference(%q) = %+v, want %+v", test.raw, got, test.want)
			}
			if formatted := got.String(); formatted != test.raw && test.want.Variant != "" {
				// An empty variant is normalized away; everything else round-trips.
				if formatted != test.raw {
					t.Errorf("Reference.String() = %q, want %q", formatted, test.raw)
				}
			}
		})
	}
}

// TestNewServesTheEmbeddedCatalogOffline proves the embedded snapshot is the
// offline floor: no cache, no network client, and models are still known.
func TestNewServesTheEmbeddedCatalogOffline(t *testing.T) {
	t.Parallel()

	service, err := catalog.New(catalog.Options{
		Dir:            t.TempDir(),
		DisableRefresh: true,
		Getenv:         func(string) string { return "" },
		HTTPClient:     &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("network disabled") })},
		Config:         configuredProvider("anthropic", "anthropic-messages", "https://api.anthropic.com"),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	list, err := service.Models(context.Background(), catalog.ListRequest{IncludeUnavailable: true})
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	model, ok := findModel(list.Models, "anthropic/claude-sonnet-5")
	if !ok {
		t.Fatalf("embedded catalog does not carry anthropic/claude-sonnet-5")
	}
	if !model.Tools {
		t.Error("claude-sonnet-5 should advertise tool calls")
	}
	if model.Context != 1_000_000 {
		t.Errorf("context = %d, want 1000000", model.Context)
	}
	if model.Source != catalog.SourceCatalog {
		t.Errorf("source = %q, want %q", model.Source, catalog.SourceCatalog)
	}
	if model.Available {
		t.Error("a catalog entry with no credential must be unavailable")
	}
	if len(model.Variants) == 0 {
		t.Error("claude-sonnet-5 should expose catalog-generated variants")
	}
	// Without includeUnavailable no provider is configured, so the default
	// listing is empty rather than falling back to entitlements.
	visible, err := service.Models(context.Background(), catalog.ListRequest{})
	if err != nil {
		t.Fatalf("Models default: %v", err)
	}
	if len(visible.Models) != 0 {
		t.Errorf("default listing = %d models, want 0 with no configured provider", len(visible.Models))
	}
}

// TestCorruptCacheFallsBackToTheEmbeddedSnapshot proves a corrupt disk cache
// never empties the catalog.
func TestCorruptCacheFallsBackToTheEmbeddedSnapshot(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "catalog")
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, "models-dev.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write corrupt cache: %v", err)
	}
	service, err := catalog.New(catalog.Options{
		Dir: dir, DisableRefresh: true,
		Config: configuredProvider("anthropic", "anthropic-messages", "https://api.anthropic.com"),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	list, err := service.Models(context.Background(), catalog.ListRequest{IncludeUnavailable: true})
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if len(list.Models) == 0 {
		t.Fatal("a corrupt cache emptied the catalog")
	}
	if _, ok := findModel(list.Models, "anthropic/claude-sonnet-5"); !ok {
		t.Error("embedded snapshot was not used after a corrupt cache")
	}
}

// configuredProvider declares one stored-credential provider, the way the
// user adds one. The catalog describes its models; it never invents the entry.
func configuredProvider(id, protocol, baseURL string) func(context.Context, string) (*config.Resolved, error) {
	return func(context.Context, string) (*config.Resolved, error) {
		return &config.Resolved{Settings: config.Settings{Providers: map[string]config.Provider{
			id: {ID: id, Protocol: protocol, BaseURL: baseURL, Auth: config.Auth{Type: config.AuthStore}},
		}}}, nil
	}
}

func findModel(models []catalog.Model, id string) (catalog.Model, bool) {
	for _, model := range models {
		if model.Reference.String() == id {
			return model, true
		}
	}
	return catalog.Model{}, false
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
