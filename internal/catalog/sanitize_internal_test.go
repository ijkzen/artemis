package catalog

import (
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
