package catalog

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// TestSanitizeTextFlattensControlCharacters proves catalog text is flattened
// the same way provider error text is: line breaks become spaces and every
// other control character is dropped, while ordinary text survives.
func TestSanitizeTextFlattensControlCharacters(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"plain", "GPT-5.6 Turbo", "GPT-5.6 Turbo"},
		{"line breaks become spaces", "a\nb\rc\td", "a b c d"},
		{"other control characters drop", "a\x00b\ac\x1bd\x7fe\u009f", "abcde"},
		{"non-ASCII text survives", "Modèle 中文 🤖", "Modèle 中文 🤖"},
		{"empty", "", ""},
	}
	for _, item := range cases {
		if got := sanitizeText(item.in); got != item.want {
			t.Errorf("%s: sanitizeText(%q) = %q, want %q", item.name, item.in, got, item.want)
		}
	}
}

// TestParseSnapshotSanitizesCatalogText proves a poisoned snapshot cannot
// carry control characters into provider or model text: identifiers, display
// names, status, family, dates, env names, modalities, and mode IDs are all
// sanitized (INJ-8, ST-29).
func TestParseSnapshotSanitizesCatalogText(t *testing.T) {
	raw := []byte(`{
	  "prov\u0007x": {
	    "id": "prov\u0007x",
	    "name": "P\nrov\u001bider\u007f X",
	    "npm": "@ai-sdk/openai",
	    "env": ["TEST\u0007_KEY", "TEST_KEY\n"],
	    "models": {
	      "m\u00071": {
	        "id": "m\u00071",
	        "name": "M\u000bo\ndel\u007f",
	        "status": "act\u001bive",
	        "family": "fam\u0000ily",
	        "release_date": "2026-\u000101",
	        "tool_call": true,
	        "modalities": {"input": ["te\u0007xt"], "output": ["tex\nt"]},
	        "experimental": {"modes": {"thi\u0007nk": {"cost": {"input": 1, "output": 2}}}}
	      }
	    }
	  }
	}`)
	snapshot, err := parseSnapshot(raw)
	if err != nil {
		t.Fatalf("parseSnapshot: %v", err)
	}
	provider, ok := snapshot.Providers["provx"]
	if !ok {
		t.Fatalf("providers = %v, want the sanitized provider provx", snapshot.Providers)
	}
	if provider.Name != "P rovider X" {
		t.Errorf("provider name = %q, want %q", provider.Name, "P rovider X")
	}
	if len(provider.Env) != 2 || provider.Env[0] != "TEST_KEY" || provider.Env[1] != "TEST_KEY " {
		t.Errorf("env = %q, want [TEST_KEY TEST_KEY ]", provider.Env)
	}
	model, ok := provider.Models["m1"]
	if !ok {
		t.Fatalf("models = %v, want the sanitized model m1", provider.Models)
	}
	if model.Name != "Mo del" {
		t.Errorf("model name = %q, want %q", model.Name, "Mo del")
	}
	if model.Status != "active" || model.Family != "family" || model.ReleaseDate != "2026-01" {
		t.Errorf("model metadata = %q/%q/%q, want active/family/2026-01", model.Status, model.Family, model.ReleaseDate)
	}
	if len(model.Input) != 1 || model.Input[0] != "text" || len(model.Output) != 1 || model.Output[0] != "tex t" {
		t.Errorf("modalities = %q/%q, want [text]/[tex t]", model.Input, model.Output)
	}
	if _, ok := provider.Models["m1-think"]; !ok {
		t.Errorf("mode model = %v, want m1-think", provider.Models)
	}
	for _, entry := range []string{provider.Name, provider.ID, model.Name, model.WireID, model.Status, model.Family, model.ReleaseDate} {
		for _, r := range entry {
			if r == '\n' || r == '\r' || r == '\t' {
				continue
			}
			if r < 0x20 || r == 0x7f {
				t.Errorf("text %q still carries control character %#x", entry, r)
			}
		}
	}
}

// TestParseSnapshotBoundsAndSanitizesModeHeaders proves a mode's provider
// header block — runtime refresh data that provider requests send as HTTP
// headers — cannot carry control characters or unbounded text into the
// catalog: names and values are sanitized, oversized names are dropped,
// values are truncated, non-string values are ignored, and the count is
// capped (INJ-8, ST-29).
func TestParseSnapshotBoundsAndSanitizesModeHeaders(t *testing.T) {
	headers := map[string]any{
		"anthropic-beta":    "fast-mode-2026-02-01",
		"x-trick\r\ninject": "va\x00lue\r\n",
		"x-huge-value":      strings.Repeat("v", maxCatalogNameBytes+50),
		"x-number":          12345.0,
		"x-bool":            true,
		strings.Repeat("x", maxCatalogNameBytes+1): "oversized name",
	}
	for i := 0; i < 13; i++ {
		headers[fmt.Sprintf("x-fill-%02d", i)] = fmt.Sprintf("v-%02d", i)
	}
	payload := map[string]any{
		"provx": map[string]any{
			"id":   "provx",
			"name": "Provider X",
			"npm":  "@ai-sdk/openai",
			"models": map[string]any{
				"m1": map[string]any{
					"id":   "m1",
					"name": "Model",
					"experimental": map[string]any{
						"modes": map[string]any{
							"fast": map[string]any{
								"provider": map[string]any{
									"body":    map[string]any{"speed": "fast"},
									"headers": headers,
								},
							},
						},
					},
				},
			},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal the payload: %v", err)
	}
	snapshot, err := parseSnapshot(raw)
	if err != nil {
		t.Fatalf("parseSnapshot: %v", err)
	}
	provider := snapshot.Providers["provx"]
	base, ok := provider.Models["m1"]
	if !ok {
		t.Fatalf("models = %v, want m1", provider.Models)
	}
	if len(base.Headers) != 0 {
		t.Errorf("base model headers = %q, want none: the overlay is mode-only", base.Headers)
	}
	mode, ok := provider.Models["m1-fast"]
	if !ok {
		t.Fatalf("models = %v, want the m1-fast mode model", provider.Models)
	}
	got := mode.Headers
	if len(got) != maxCatalogHeaders {
		t.Errorf("mode headers count = %d, want the cap %d", len(got), maxCatalogHeaders)
	}
	if got["anthropic-beta"] != "fast-mode-2026-02-01" {
		t.Errorf("legitimate header = %q, want %q", got["anthropic-beta"], "fast-mode-2026-02-01")
	}
	if got["x-trick  inject"] != "value  " {
		t.Errorf("trick header = %q, want %q", got["x-trick  inject"], "value  ")
	}
	if want := strings.Repeat("v", maxCatalogNameBytes); got["x-huge-value"] != want {
		t.Errorf("huge value length = %d, want the %d byte truncation", len(got["x-huge-value"]), maxCatalogNameBytes)
	}
	if _, ok := got[strings.Repeat("x", maxCatalogNameBytes+1)]; ok {
		t.Error("the oversized header name survived")
	}
	for name, value := range got {
		for _, r := range name + value {
			if r == '\n' || r == '\r' || r == '\t' {
				continue
			}
			if r < 0x20 || r == 0x7f {
				t.Errorf("header %q still carries control character %#x", name, r)
			}
		}
	}
}
