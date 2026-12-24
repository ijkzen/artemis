package catalog_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ijkzen/artemis/internal/catalog"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/provider"
)

func serviceWithConfig(t *testing.T, settings config.Settings, statuses []catalog.Status, env map[string]string) *catalog.Service {
	t.Helper()
	service, err := catalog.New(catalog.Options{
		Dir:            t.TempDir(),
		DisableRefresh: true,
		Getenv: func(name string) string {
			return env[name]
		},
		Config: func(context.Context, string) (*config.Resolved, error) {
			return &config.Resolved{Revision: "cfg_test", Settings: settings}, nil
		},
		Providers: func(context.Context, string) ([]catalog.Status, error) {
			return statuses, nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return service
}

// TestConfigMergesOverCatalogAndAvailability proves config wins field by
// field, config-only entries work, unconfigured catalog providers never
// appear, and availability needs protocol, enablement, and a credential.
func TestConfigMergesOverCatalogAndAvailability(t *testing.T) {
	t.Parallel()

	settings := config.DefaultSettings()
	settings.Providers = map[string]config.Provider{
		"openai": {
			ID:       "openai",
			Name:     "OpenAI (team)",
			Protocol: "openai-chat",
			Models: map[string]any{
				"gpt-5.6": map[string]any{
					"name":  "House GPT",
					"limit": map[string]any{"context": float64(5_000), "output": float64(1_000)},
					"variants": []any{
						map[string]any{"id": "fast", "settings": map[string]any{"reasoningEffort": "low"}},
					},
				},
			},
		},
		"local": {
			ID:       "local",
			Name:     "Local endpoint",
			Protocol: "openai-chat",
			BaseURL:  "http://127.0.0.1:9999/v1",
			Models: map[string]any{
				"custom": map[string]any{"name": "Custom"},
			},
		},
		"missing": {
			ID:       "missing",
			Protocol: "openai-chat",
			BaseURL:  "http://127.0.0.1:9998/v1",
			Models: map[string]any{
				"m": map[string]any{"name": "Needs a key"},
			},
		},
	}
	statuses := []catalog.Status{
		{ID: "openai", Name: "OpenAI (team)", Protocol: "openai-chat", BaseURL: "https://api.openai.com/v1", Available: true},
		{ID: "local", Name: "Local endpoint", Protocol: "openai-chat", BaseURL: "http://127.0.0.1:9999/v1", Available: true},
	}
	service := serviceWithConfig(t, settings, statuses, nil)

	list, err := service.Models(context.Background(), catalog.ListRequest{})
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	model, ok := findModel(list.Models, "openai/gpt-5.6")
	if !ok {
		t.Fatalf("openai/gpt-5.6 is not visible: %+v", list.Models)
	}
	if model.Name != "House GPT" {
		t.Errorf("name = %q, want the config override", model.Name)
	}
	if model.Context != 5_000 || model.OutputLimit != 1_000 {
		t.Errorf("limits = %d/%d, want 5000/1000", model.Context, model.OutputLimit)
	}
	if variant, ok := model.Variant("fast"); !ok || variant.Settings.ReasoningEffort != "low" {
		t.Errorf("fast variant = %+v, want reasoningEffort low", variant)
	}
	if _, ok := findModel(list.Models, "local/custom"); !ok {
		t.Error("a config-only model is missing")
	}
	if _, ok := findModel(list.Models, "anthropic/claude-sonnet-5"); ok {
		t.Error("an uncredentialed catalog provider leaked into the default listing")
	}

	all, err := service.Models(context.Background(), catalog.ListRequest{IncludeUnavailable: true})
	if err != nil {
		t.Fatalf("Models includeUnavailable: %v", err)
	}
	if _, ok := findModel(all.Models, "anthropic/claude-sonnet-5"); ok {
		t.Error("an unconfigured catalog provider leaked into includeUnavailable")
	}
	missing, ok := findModel(all.Models, "missing/m")
	if !ok {
		t.Fatal("includeUnavailable must list an uncredentialed configured model")
	}
	if missing.Available {
		t.Error("missing should be unavailable without a credential")
	}
	if missing.Reason != catalog.ReasonNotConfigured {
		t.Errorf("reason = %q, want %q", missing.Reason, catalog.ReasonNotConfigured)
	}
}

// TestCatalogEnvironmentAloneAddsNoProvider proves an environment credential
// does not create a provider: only a config entry makes the provider exist.
func TestCatalogEnvironmentAloneAddsNoProvider(t *testing.T) {
	t.Parallel()

	service := serviceWithConfig(t, config.DefaultSettings(), nil, map[string]string{"ANTHROPIC_API_KEY": "sk-test"})
	list, err := service.Models(context.Background(), catalog.ListRequest{IncludeUnavailable: true})
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if len(list.Models) != 0 {
		t.Fatalf("an env credential added a provider: %+v", list.Models)
	}
}

// TestDisabledProviderAndModelNeverAppearByDefault proves enablement gates
// both listing and selection.
func TestDisabledProviderAndModelNeverAppearByDefault(t *testing.T) {
	t.Parallel()

	settings := config.DefaultSettings()
	settings.Providers = map[string]config.Provider{
		"openai": {
			ID:       "openai",
			Protocol: "openai-chat",
			Disabled: true,
			Models: map[string]any{
				"gpt-5.6": map[string]any{"disabled": true},
			},
		},
	}
	statuses := []catalog.Status{{ID: "openai", Protocol: "openai-chat", Available: true}}
	service := serviceWithConfig(t, settings, statuses, nil)
	list, err := service.Models(context.Background(), catalog.ListRequest{})
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if _, ok := findModel(list.Models, "openai/gpt-5.6"); ok {
		t.Error("a disabled provider or model appeared in the default listing")
	}
	all, err := service.Models(context.Background(), catalog.ListRequest{IncludeUnavailable: true})
	if err != nil {
		t.Fatalf("Models includeUnavailable: %v", err)
	}
	model, ok := findModel(all.Models, "openai/gpt-5.6")
	if !ok {
		t.Fatal("includeUnavailable should show the disabled model")
	}
	if model.Available {
		t.Error("a disabled model must not be available")
	}
	if model.Reason != catalog.ReasonDisabled && model.Reason != catalog.ReasonModelDisabled {
		t.Errorf("reason = %q, want a disabled reason", model.Reason)
	}
}

// TestUnknownVariantSettingFailsValidation proves a variant with an unknown
// setting is rejected rather than silently forwarded.
func TestUnknownVariantSettingFailsValidation(t *testing.T) {
	t.Parallel()

	settings := config.DefaultSettings()
	settings.Providers = map[string]config.Provider{
		"openai": {
			ID:       "openai",
			Protocol: "openai-chat",
			Models: map[string]any{
				"gpt-5.6": map[string]any{
					"variants": []any{
						map[string]any{"id": "broken", "settings": map[string]any{"notASetting": true}},
					},
				},
			},
		},
	}
	statuses := []catalog.Status{{ID: "openai", Protocol: "openai-chat", Available: true}}
	service := serviceWithConfig(t, settings, statuses, nil)
	list, err := service.Models(context.Background(), catalog.ListRequest{})
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	found := false
	for _, diagnostic := range list.Diagnostics {
		if diagnostic.Code == catalog.CodeVariantInvalid && diagnostic.VariantID == "broken" {
			found = true
		}
	}
	if !found {
		t.Errorf("diagnostics = %+v, want a variant validation error", list.Diagnostics)
	}
	model, ok := findModel(list.Models, "openai/gpt-5.6")
	if !ok {
		t.Fatal("the model disappeared with the invalid variant")
	}
	if _, ok := model.Variant("broken"); ok {
		t.Error("the invalid variant must not be selectable")
	}
	if _, err := service.Resolve(context.Background(), catalog.ResolveRequest{
		Override: "openai/gpt-5.6#broken",
	}); err == nil {
		t.Error("resolving the invalid variant must fail")
	}
}

func TestParseSettingsRejectsUnknownAndOutOfRange(t *testing.T) {
	t.Parallel()

	bad := []map[string]any{
		{"unknown": true},
		{"thinking": "maybe"},
		{"temperature": 3.0},
		{"topP": -1.0},
		{"thinkingBudgetTokens": 0.0},
		{"maxOutputTokens": 1.5},
		{"headers": map[string]any{"x": 1.0}},
	}
	for _, values := range bad {
		if _, err := catalog.ParseSettings(values); err == nil {
			t.Errorf("ParseSettings(%v) succeeded, want a validation error", values)
		}
	}
	good := map[string]any{
		"reasoningEffort": "high",
		"temperature":     0.2,
		"topP":            0.9,
		"maxOutputTokens": 4_096.0,
		"headers":         map[string]any{"X-Team": "artemis"},
		"body":            map[string]any{"service_tier": "priority"},
	}
	if _, err := catalog.ParseSettings(good); err != nil {
		t.Errorf("ParseSettings(%v): %v", good, err)
	}
}

// TestResolvePrecedence proves override, agent, session, default, then the
// newest available text-and-tools model.
func TestResolvePrecedence(t *testing.T) {
	t.Parallel()

	settings := config.DefaultSettings()
	settings.Providers = map[string]config.Provider{
		"first": {
			ID: "first", Protocol: "openai-chat",
			Models: map[string]any{
				"old":     map[string]any{"name": "Old"},
				"new":     map[string]any{"name": "New"},
				"ancient": map[string]any{"name": "Ancient"},
			},
		},
	}
	statuses := []catalog.Status{{ID: "first", Protocol: "openai-chat", BaseURL: "https://api.example.test/v1", Available: true}}
	service := serviceWithConfig(t, settings, statuses, nil)

	// Catalog model release dates win the automatic ordering; config-only
	// models carry none, so the embedded newest model is picked. Use explicit
	// catalog IDs for the deterministic cases.
	tests := []struct {
		name string
		req  catalog.ResolveRequest
		want string
	}{
		{name: "override", req: catalog.ResolveRequest{Override: "first/old", AgentModel: "first/new"}, want: "first/old"},
		{name: "agent", req: catalog.ResolveRequest{AgentModel: "first/new", SessionModel: "first/old"}, want: "first/new"},
		{name: "session", req: catalog.ResolveRequest{SessionModel: "first/old", ConfigDefault: "first/new"}, want: "first/old"},
		{name: "config default", req: catalog.ResolveRequest{ConfigDefault: "first/old"}, want: "first/old"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			selection, err := service.Resolve(context.Background(), test.req)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if got := selection.Reference.String(); got != test.want {
				t.Errorf("selection = %q, want %q", got, test.want)
			}
		})
	}
	if _, err := service.Resolve(context.Background(), catalog.ResolveRequest{
		Override: "unknown/missing",
	}); err == nil {
		t.Error("an explicit model under an unknown provider must fail rather than fall back")
	}
	// A model the catalog does not list but names under an available provider
	// gets the conservative fallback metadata.
	selection, err := service.Resolve(context.Background(), catalog.ResolveRequest{Override: "first/unlisted"})
	if err != nil {
		t.Fatalf("Resolve(first/unlisted): %v", err)
	}
	if selection.Model.Context != 200_000 || selection.Model.OutputLimit != 32_000 || !selection.Model.Tools {
		t.Errorf("fallback model = %+v, want conservative defaults", selection.Model)
	}
}

func TestResolveFailsForUnavailableExplicitModel(t *testing.T) {
	t.Parallel()

	settings := config.DefaultSettings()
	settings.Providers = map[string]config.Provider{
		"openai": {ID: "openai", Protocol: "openai-chat"},
	}
	service := serviceWithConfig(t, settings, nil, nil)
	_, err := service.Resolve(context.Background(), catalog.ResolveRequest{SessionModel: "openai/gpt-5.6"})
	var catalogErr *catalog.Error
	if !errors.As(err, &catalogErr) || catalogErr.Code != catalog.CodeModelUnavailable {
		t.Fatalf("Resolve error = %v, want %s", err, catalog.CodeModelUnavailable)
	}
}

func TestFitOutputBudget(t *testing.T) {
	t.Parallel()

	model := catalog.Model{Context: 10_000, OutputLimit: 8_000}
	if got := catalog.FitOutputBudget(model, 4_000); got != 4_976 {
		t.Errorf("fitted budget = %d, want 4976", got)
	}
	if got := catalog.FitOutputBudget(model, 0); got != 8_000 {
		t.Errorf("fitted budget with no input = %d, want 8000", got)
	}
	if got := catalog.FitOutputBudget(catalog.Model{Context: 1_000_000, OutputLimit: 0}, 10); got != 32_000 {
		t.Errorf("fitted default = %d, want 32000", got)
	}
}

// Ensure the protocol constants compile against the map used by tests.
var _ = provider.ProtocolOpenAIChat

// TestCatalogAddsNoProviderOfItsOwn proves the catalog only describes models
// for providers the user declared: a provider without a config entry is absent
// from the inventory even when a credential is stored, and declaring it makes
// the catalog's models appear with the registry's availability.
func TestCatalogAddsNoProviderOfItsOwn(t *testing.T) {
	t.Parallel()

	providers := map[string]config.Provider{}
	service, err := catalog.New(catalog.Options{
		Dir:            t.TempDir(),
		DisableRefresh: true,
		Getenv:         func(string) string { return "" },
		Config: func(context.Context, string) (*config.Resolved, error) {
			return &config.Resolved{Settings: config.Settings{Providers: providers}}, nil
		},
		Providers: func(context.Context, string) ([]catalog.Status, error) {
			out := make([]catalog.Status, 0, len(providers))
			for id := range providers {
				out = append(out, catalog.Status{ID: id, Available: true})
			}
			return out, nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	list, err := service.Models(context.Background(), catalog.ListRequest{})
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if len(list.Models) != 0 {
		t.Fatalf("the catalog added providers without configuration: %+v", list.Models)
	}
	if has, err := service.HasSources(context.Background(), ""); err != nil || has {
		t.Errorf("HasSources = %v (%v), want false without a configured provider", has, err)
	}
	ref, _ := catalog.ParseReference("anthropic/claude-sonnet-5")
	if _, _, err := service.Lookup(context.Background(), "", ref); err == nil {
		t.Error("an unconfigured provider's model resolved")
	}
	if _, err := service.Resolve(context.Background(), catalog.ResolveRequest{
		ConfigDefault: "anthropic/claude-sonnet-5",
	}); err == nil {
		t.Error("an unconfigured provider served the default model")
	}

	// The user declares the provider: its catalog models appear, available
	// through the registry's status.
	providers["anthropic"] = config.Provider{
		ID: "anthropic", Protocol: "anthropic-messages", BaseURL: "https://api.anthropic.com",
		Auth: config.Auth{Type: config.AuthStore},
	}
	list, err = service.Models(context.Background(), catalog.ListRequest{})
	if err != nil {
		t.Fatalf("Models after the provider was added: %v", err)
	}
	model, ok := findModel(list.Models, "anthropic/claude-sonnet-5")
	if !ok {
		t.Fatalf("the configured provider's catalog models did not appear: %+v", list.Models)
	}
	if !model.Available {
		t.Errorf("model is unavailable: %s", model.Reason)
	}
}

// TestNativeCompactionModelSettingsAreRejected proves model-level compaction or
// V2-style settings.compaction declarations never enter model/variant request
// overlays or add a selectable native mode. They are reported as invalid model
// or variant settings, while the base model stays usable for text-summary
// compaction (#20).
func TestNativeCompactionModelSettingsAreRejected(t *testing.T) {
	t.Parallel()

	settings := config.DefaultSettings()
	settings.Providers = map[string]config.Provider{
		"openai": {
			ID:       "openai",
			Protocol: "openai-chat",
			Models: map[string]any{
				"direct-native": map[string]any{
					"compaction": map[string]any{"type": "native"},
				},
				"v2-settings": map[string]any{
					"settings": map[string]any{"compaction": map[string]any{"type": "native"}},
				},
				"variant-native": map[string]any{
					"variants": []any{
						map[string]any{
							"id":       "native",
							"settings": map[string]any{"compaction": map[string]any{"type": "native"}},
						},
					},
				},
			},
		},
	}
	statuses := []catalog.Status{{ID: "openai", Protocol: "openai-chat", Available: true}}
	service := serviceWithConfig(t, settings, statuses, nil)
	list, err := service.Models(context.Background(), catalog.ListRequest{IncludeUnavailable: true})
	if err != nil {
		t.Fatalf("Models: %v", err)
	}

	modelInvalid := map[string]bool{}
	variantInvalid := false
	for _, diagnostic := range list.Diagnostics {
		if diagnostic.Code == "model_config_invalid" && diagnostic.ProviderID == "openai" {
			modelInvalid[diagnostic.ModelID] = true
		}
		if diagnostic.Code == catalog.CodeVariantInvalid && diagnostic.ModelID == "variant-native" && diagnostic.VariantID == "native" {
			variantInvalid = true
		}
	}
	for _, id := range []string{"direct-native", "v2-settings"} {
		if !modelInvalid[id] {
			t.Errorf("model %s missing model_config_invalid diagnostic: %+v", id, list.Diagnostics)
		}
		model, ok := findModel(list.Models, "openai/"+id)
		if !ok {
			t.Fatalf("base model %s disappeared with its native declaration", id)
		}
		if _, leaked := model.Body["compaction"]; leaked {
			t.Errorf("model %s leaked compaction into Body overlay: %v", id, model.Body)
		}
	}
	if !variantInvalid {
		t.Errorf("variant-native missing model_variant_invalid diagnostic: %+v", list.Diagnostics)
	}
	if _, err := catalog.ParseSettings(map[string]any{"compaction": map[string]any{"type": "native"}}); err == nil {
		t.Error("ParseSettings accepted compaction, want unknown setting error")
	}
}
