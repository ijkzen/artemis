package config_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/config"
)

// The model editor writes one overlay, keeps the entry's advanced keys, and
// replaces the reasoning-level list rather than merging it.
func TestPutProviderModelWritesTheOverlay(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.configHome, "artemis.jsonc")
	writeFile(t, path, `{
  // The gateway.
  "providers": {
    "gateway": {
      "protocol": "openai-chat",
      "baseURL": "https://api.example.test/v1",
      "auth": {"type": "store"},
      "headers": {"X-Tenant": "one"},
      "models": {
        "claude-test": {
          // Hand-written cost and body survive the editor.
          "cost": {"input": 1, "output": 2},
          "body": {"service_tier": "priority"},
          "limit": {"context": 1000, "output": 100}
        }
      }
    }
  }
}`)
	manager := newManager(t, f, config.Options{})
	revision := manager.Global().Revision

	resolved, err := manager.PutProviderModel("gateway", "claude-test", config.ModelFields{
		Context:   200000,
		MaxOutput: 64000,
		Tools:     true,
		Input:     []string{"text", "image"},
		Reasoning: true,
		Variants: []config.ModelVariantFields{
			{ID: "low", ReasoningEffort: "low"},
			{ID: "high", ReasoningEffort: "high"},
		},
	}, revision, nil)
	if err != nil {
		t.Fatalf("PutProviderModel: %v", err)
	}
	if resolved.Revision == revision {
		t.Error("the revision did not change under the model write")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	text := string(data)
	for _, want := range []string{
		"// The gateway.",
		"// Hand-written cost and body survive the editor.",
		`"X-Tenant": "one"`,
		`"service_tier": "priority"`,
		`"context": 200000`,
		`"output": 64000`,
		`"reasoning": true`,
		`"variantsMode": "replace"`,
		`"reasoningEffort": "high"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the written document is missing %q:\n%s", want, text)
		}
	}
	provider, ok := manager.GetProvider("gateway")
	if !ok {
		t.Fatal("the provider disappeared")
	}
	model, ok := provider.Models["claude-test"].(map[string]any)
	if !ok {
		t.Fatalf("model entry = %T, want an object", provider.Models["claude-test"])
	}
	if model["reasoning"] != true || model["tools"] != true {
		t.Errorf("model flags = %+v, want reasoning and tools true", model)
	}
}

// A catalog provider's first overlay seeds the provider entry with the
// catalog defaults.
func TestPutProviderModelSeedsACatalogProvider(t *testing.T) {
	f := newFixture(t)
	manager := newManager(t, f, config.Options{})
	seed := config.ProviderFields{
		Name:     "OpenAI",
		Protocol: "openai-chat",
		BaseURL:  "https://api.openai.com/v1",
		Auth:     config.Auth{Type: config.AuthEnv, Env: []string{"OPENAI_API_KEY"}},
	}
	_, err := manager.PutProviderModel("openai", "gpt-test", config.ModelFields{
		Context:   128000,
		MaxOutput: 16000,
		Tools:     true,
		Input:     []string{"text"},
	}, manager.Global().Revision, &seed)
	if err != nil {
		t.Fatalf("PutProviderModel: %v", err)
	}
	provider, ok := manager.GetProvider("openai")
	if !ok {
		t.Fatal("the seeded provider never landed")
	}
	if provider.Protocol != "openai-chat" || provider.BaseURL != "https://api.openai.com/v1" {
		t.Errorf("seeded provider = %+v, want the catalog defaults", provider)
	}
	if _, ok := provider.Models["gpt-test"]; !ok {
		t.Error("the seeded provider has no model entry")
	}
}

// Deleting a model a default reference still selects is refused.
func TestDeleteProviderModelRefusesTheDefault(t *testing.T) {
	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.jsonc"), `{
  "model": "gateway/claude-test#high",
  "providers": {"gateway": {
    "protocol": "openai-chat", "baseURL": "https://api.example.test/v1",
    "auth": {"type": "store"},
    "models": {"claude-test": {"limit": {"context": 1000, "output": 100}}}
  }}
}`)
	manager := newManager(t, f, config.Options{})
	_, err := manager.DeleteProviderModel("gateway", "claude-test", manager.Global().Revision)
	var refused *config.ModelDefaultError
	if !errors.As(err, &refused) {
		t.Fatalf("DeleteProviderModel error = %v, want ModelDefaultError", err)
	}
}

// A model with no default reference is removed, and a catalog model's reset
// is a no-op that does not move the revision.
func TestDeleteProviderModelRemovesTheOverlay(t *testing.T) {
	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.jsonc"), `{
  "providers": {"gateway": {
    "protocol": "openai-chat", "baseURL": "https://api.example.test/v1",
    "auth": {"type": "store"},
    "models": {"claude-test": {"limit": {"context": 1000, "output": 100}}}
  }}
}`)
	manager := newManager(t, f, config.Options{})
	revision := manager.Global().Revision
	if _, err := manager.DeleteProviderModel("gateway", "claude-test", revision); err != nil {
		t.Fatalf("DeleteProviderModel: %v", err)
	}
	provider, _ := manager.GetProvider("gateway")
	if _, ok := provider.Models["claude-test"]; ok {
		t.Error("the model entry survived the delete")
	}

	// A second delete is a reset with nothing to remove.
	resetRevision := manager.Global().Revision
	resolved, err := manager.DeleteProviderModel("gateway", "claude-test", resetRevision)
	if err != nil {
		t.Fatalf("the no-op reset: %v", err)
	}
	if resolved.Revision != resetRevision {
		t.Error("the no-op reset changed the revision")
	}
}

// Creating a provider refuses an ID that is already configured.
func TestCreateProviderRefusesAnExistingID(t *testing.T) {
	f := newFixture(t)
	manager := newManager(t, f, config.Options{})
	fields := config.ProviderFields{
		Name:     "Gateway",
		Protocol: "openai-chat",
		BaseURL:  "https://api.example.test/v1",
		Auth:     config.Auth{Type: config.AuthStore},
	}
	if _, err := manager.CreateProvider("gateway", fields, manager.Global().Revision); err != nil {
		t.Fatalf("CreateProvider: %v", err)
	}
	_, err := manager.CreateProvider("gateway", fields, manager.Global().Revision)
	var exists *config.ProviderExistsError
	if !errors.As(err, &exists) {
		t.Fatalf("the duplicate create error = %v, want ProviderExistsError", err)
	}
}
