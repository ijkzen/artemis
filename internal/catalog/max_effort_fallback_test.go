package catalog_test

import (
	"context"
	"testing"

	"github.com/ijkzen/artemis/internal/catalog"
	"github.com/ijkzen/artemis/internal/config"
)

// TestResolveMaxEffortOnPureCatalogFallback proves that only a pure catalog
// fallback (no explicit reference anywhere) with the flag set promotes the
// fallback model to its strongest reasoning variant, ranked by reasoning
// strength rather than slice order.
func TestResolveMaxEffortOnPureCatalogFallback(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		protocol string
		variants []any
		req      catalog.ResolveRequest
		wantRef  string
		wantVar  string
	}{
		{
			name:     "unordered effort variants pick highest rank not last element",
			protocol: "openai-chat",
			variants: []any{
				map[string]any{"id": "high", "settings": map[string]any{"reasoningEffort": "high"}},
				map[string]any{"id": "low", "settings": map[string]any{"reasoningEffort": "low"}},
				map[string]any{"id": "medium", "settings": map[string]any{"reasoningEffort": "medium"}},
			},
			req:     catalog.ResolveRequest{PreferMaxEffortOnFallback: true},
			wantRef: "p/alpha#high", wantVar: "high",
		},
		{
			name:     "max outranks xhigh regardless of array position",
			protocol: "openai-chat",
			variants: []any{
				map[string]any{"id": "max", "settings": map[string]any{"reasoningEffort": "max"}},
				map[string]any{"id": "xhigh", "settings": map[string]any{"reasoningEffort": "xhigh"}},
				map[string]any{"id": "high", "settings": map[string]any{"reasoningEffort": "high"}},
			},
			req:     catalog.ResolveRequest{PreferMaxEffortOnFallback: true},
			wantRef: "p/alpha#max", wantVar: "max",
		},
		{
			name:     "budget variants pick largest thinking budget",
			protocol: "anthropic-messages",
			variants: []any{
				map[string]any{"id": "max", "settings": map[string]any{"thinkingBudgetTokens": 32000}},
				map[string]any{"id": "high", "settings": map[string]any{"thinkingBudgetTokens": 16000}},
			},
			req:     catalog.ResolveRequest{PreferMaxEffortOnFallback: true},
			wantRef: "p/alpha#max", wantVar: "max",
		},
		{
			name:     "toggle-only model picks thinking enabled over none",
			protocol: "anthropic-messages",
			variants: []any{
				map[string]any{"id": "thinking", "settings": map[string]any{"thinking": "adaptive"}},
				map[string]any{"id": "none", "settings": map[string]any{"thinking": "off"}},
			},
			req:     catalog.ResolveRequest{PreferMaxEffortOnFallback: true},
			wantRef: "p/alpha#thinking", wantVar: "thinking",
		},
		{
			name:     "model without reasoning variants keeps bare default reference",
			protocol: "openai-chat",
			variants: nil,
			req:      catalog.ResolveRequest{PreferMaxEffortOnFallback: true},
			wantRef:  "p/alpha", wantVar: "default",
		},
		{
			name:     "flag off keeps default variant in fallback",
			protocol: "openai-chat",
			variants: []any{
				map[string]any{"id": "low", "settings": map[string]any{"reasoningEffort": "low"}},
				map[string]any{"id": "high", "settings": map[string]any{"reasoningEffort": "high"}},
			},
			req:     catalog.ResolveRequest{},
			wantRef: "p/alpha", wantVar: "default",
		},
		{
			name:     "manual bare model session pick is never promoted to max",
			protocol: "openai-chat",
			variants: []any{
				map[string]any{"id": "high", "settings": map[string]any{"reasoningEffort": "high"}},
			},
			req:     catalog.ResolveRequest{SessionModel: "p/alpha", PreferMaxEffortOnFallback: true},
			wantRef: "p/alpha", wantVar: "default",
		},
		{
			name:     "configured default model is not pure fallback",
			protocol: "openai-chat",
			variants: []any{
				map[string]any{"id": "high", "settings": map[string]any{"reasoningEffort": "high"}},
			},
			req:     catalog.ResolveRequest{ConfigDefault: "p/alpha", PreferMaxEffortOnFallback: true},
			wantRef: "p/alpha", wantVar: "default",
		},
		{
			name:     "agent default bare model is not pure fallback",
			protocol: "openai-chat",
			variants: []any{
				map[string]any{"id": "high", "settings": map[string]any{"reasoningEffort": "high"}},
			},
			req:     catalog.ResolveRequest{AgentModel: "p/alpha", PreferMaxEffortOnFallback: true},
			wantRef: "p/alpha", wantVar: "default",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			modelEntry := map[string]any{"name": "Alpha"}
			if tc.variants != nil {
				modelEntry["variants"] = tc.variants
			}
			settings := config.DefaultSettings()
			settings.Model = "" // no top-level default model unless test sets req.ConfigDefault
			settings.Providers = map[string]config.Provider{
				"p": {
					ID: "p", Name: "P", Protocol: tc.protocol,
					BaseURL: "http://127.0.0.1:9/v1",
					Models:  map[string]any{"alpha": modelEntry},
				},
			}
			statuses := []catalog.Status{{
				ID: "p", Name: "P", Protocol: tc.protocol, BaseURL: "http://127.0.0.1:9/v1", Available: true,
			}}
			svc := serviceWithConfig(t, settings, statuses, nil)
			req := tc.req
			req.WorkspaceID = ""
			got, err := svc.Resolve(context.Background(), req)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if got.Reference.String() != tc.wantRef || got.Variant.ID != tc.wantVar {
				t.Errorf("Resolve = ref %q variant %q, want %q variant %q", got.Reference.String(), got.Variant.ID, tc.wantRef, tc.wantVar)
			}
		})
	}
}
