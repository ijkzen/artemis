package catalog

import "testing"

// The matcher's layers are exact same-provider, exact cross-provider,
// normalized, family, and prefix.
func TestMatchModelLayers(t *testing.T) {
	t.Parallel()
	snapshot := &Snapshot{Providers: map[string]Provider{
		"anthropic": {ID: "anthropic", Models: map[string]Model{
			"claude-sonnet-4-5": {
				Reference:   Reference{ProviderID: "anthropic", ModelID: "claude-sonnet-4-5"},
				Name:        "Claude Sonnet 4.5",
				Family:      "claude-sonnet-4",
				ReleaseDate: "2025-01-01",
				Context:     200000,
				OutputLimit: 64000,
				Tools:       true,
				Input:       []string{"text", "image"},
				Reasoning:   true,
				Variants: []Variant{
					{ID: "low", Settings: Settings{ReasoningEffort: "low"}},
					{ID: "high", Settings: Settings{ReasoningEffort: "high"}},
				},
			},
		}},
		"gateway": {ID: "gateway", Models: map[string]Model{
			"claude-sonnet-4-5": {
				Reference: Reference{ProviderID: "gateway", ModelID: "claude-sonnet-4-5"},
				Name:      "Gateway Claude",
				Context:   100000,
			},
		}},
	}}
	cases := []struct {
		name     string
		provider string
		modelID  string
		wantKind MatchKind
		wantID   string
		matched  bool
	}{
		{name: "same provider", provider: "gateway", modelID: "claude-sonnet-4-5", wantKind: MatchProvider, wantID: "gateway", matched: true},
		{name: "cross provider", modelID: "claude-sonnet-4-5", wantKind: MatchCatalog, wantID: "anthropic", matched: true},
		{name: "date suffix", modelID: "claude-sonnet-4-5-20250929", wantKind: MatchNormalized, wantID: "anthropic", matched: true},
		{name: "family", modelID: "claude-sonnet-4-6", wantKind: MatchFamily, wantID: "anthropic", matched: true},
		{name: "prefix", modelID: "claude-sonnet-4-5-xyz", wantKind: MatchFamily, wantID: "anthropic", matched: true},
		{name: "miss", modelID: "unknown-model", matched: false},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			model, kind, ok := matchModel(snapshot, tc.provider, tc.modelID)
			if ok != tc.matched {
				t.Fatalf("matched = %v, want %v (kind %q)", ok, tc.matched, kind)
			}
			if !ok {
				return
			}
			if kind != tc.wantKind {
				t.Errorf("kind = %q, want %q", kind, tc.wantKind)
			}
			if model.Reference.ProviderID != tc.wantID {
				t.Errorf("source provider = %q, want %q", model.Reference.ProviderID, tc.wantID)
			}
		})
	}
}

// OpenAI protocols keep effort levels; Anthropic keeps thinking and budgets.
func TestFilterVariantsByProtocol(t *testing.T) {
	t.Parallel()
	variants := []Variant{
		{ID: "low", Settings: Settings{ReasoningEffort: "low"}},
		{ID: "thinking", Settings: Settings{Thinking: ThinkingAdaptive}},
		{ID: "deep", Settings: Settings{ThinkingBudgetTokens: 16000}},
	}
	if got := filterVariants(variants, "openai-chat"); len(got) != 1 || got[0].ID != "low" {
		t.Errorf("openai variants = %+v, want only the effort level", got)
	}
	if got := filterVariants(variants, "anthropic-messages"); len(got) != 3 {
		t.Errorf("anthropic variants = %+v, want all three", got)
	}
	if got := filterVariants(variants, ""); len(got) != 3 {
		t.Errorf("unfiltered variants = %+v, want all three", got)
	}
}

// Normalization strips only the matching decorations.
func TestNormalizeModelID(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"models/Claude-Sonnet-4-5":      "claude-sonnet-4-5",
		"claude-sonnet-4-5-20250929":    "claude-sonnet-4-5",
		"claude-sonnet-4-5-latest":      "claude-sonnet-4-5",
		"claude_sonnet_4_5":             "claude-sonnet-4-5",
		"gpt-5:latest":                  "gpt-5",
		"openrouter/meta-llama/llama-4": "openrouter/meta-llama/llama-4",
	}
	for input, want := range cases {
		if got := normalizeModelID(input); got != want {
			t.Errorf("normalizeModelID(%q) = %q, want %q", input, got, want)
		}
	}
}
