package clientui

import (
	"strings"
	"testing"
)

// catalog returns the picker fixture the tests resolve against: two usable
// models and one whose provider cannot run it.
func selectionCatalog() []ModelOption {
	return []ModelOption{
		{Reference: "openai/gpt-test", Title: "GPT Test", ProviderID: "openai"},
		{Reference: "anthropic/claude-test", Title: "Claude Test", ProviderID: "anthropic"},
		{Reference: "llm-gateway/glm-test", Title: "GLM Test", ProviderID: "llm-gateway", Unavailable: true},
	}
}

// TestResolveModelSelectionPrefersTheStoredPick protects the chain's head:
// an explicit pick wins over every remembered or configured default.
func TestResolveModelSelectionPrefersTheStoredPick(t *testing.T) {
	got := ResolveModelSelection("anthropic/claude-test#high", "openai/gpt-test", "openai/gpt-test",
		[]string{"openai/gpt-test"}, selectionCatalog())
	if got != "anthropic/claude-test#high" {
		t.Errorf("ResolveModelSelection = %q, want the stored pick", got)
	}
}

// TestResolveModelSelectionWalksTheDefaults protects the chain's middle: the
// agent's model, then the config default, both only when the catalog can
// actually run them.
func TestResolveModelSelectionWalksTheDefaults(t *testing.T) {
	models := selectionCatalog()
	if got := ResolveModelSelection("", "anthropic/claude-test", "openai/gpt-test", nil, models); got != "anthropic/claude-test" {
		t.Errorf("agent model rung = %q, want the agent's model", got)
	}
	if got := ResolveModelSelection("", "", "openai/gpt-test", nil, models); got != "openai/gpt-test" {
		t.Errorf("config rung = %q, want the config default", got)
	}
	// A default the catalog cannot run is skipped, and the chain still lands
	// on its tail: the first usable model.
	if got := ResolveModelSelection("", "llm-gateway/glm-test", "", nil, models); got != "openai/gpt-test" {
		t.Errorf("unusable agent model = %q, want the fallback pick", got)
	}
}

// TestResolveModelSelectionRemembersTheRecentPick protects the rung the
// remembered choices sit at: the most recent still-usable pick preselects
// the picker for a draft that has none of its own.
func TestResolveModelSelectionRemembersTheRecentPick(t *testing.T) {
	recent := []string{"anthropic/claude-test", "openai/gpt-test"}
	if got := ResolveModelSelection("", "", "", recent, selectionCatalog()); got != "anthropic/claude-test" {
		t.Errorf("recent rung = %q, want the newest remembered pick", got)
	}
	// A remembered pick whose model is gone skips to the next one.
	stale := []string{"llm-gateway/glm-test", "openai/gpt-test"}
	if got := ResolveModelSelection("", "", "", stale, selectionCatalog()); got != "openai/gpt-test" {
		t.Errorf("stale recent rung = %q, want the usable pick", got)
	}
}

// TestResolveModelSelectionFallsBackToTheFirstUsable protects the chain's
// tail: with nothing remembered or configured, the picker preselects the
// first model the catalog can run, never an unavailable one.
func TestResolveModelSelectionFallsBackToTheFirstUsable(t *testing.T) {
	models := []ModelOption{
		{Reference: "llm-gateway/glm-test", ProviderID: "llm-gateway", Unavailable: true},
		{Reference: "openai/gpt-test", ProviderID: "openai"},
	}
	if got := ResolveModelSelection("", "", "", nil, models); got != "openai/gpt-test" {
		t.Errorf("fallback = %q, want the first usable model", got)
	}
	if got := ResolveModelSelection("", "", "", nil, nil); got != "" {
		t.Errorf("empty catalog fallback = %q, want empty", got)
	}
}

// TestResolveAgentSelectionNeverShowsAPlaceholder protects the reference's
// rule: the agent picker names a profile — the pick, the config default, or
// the built-in — and has no "default" state.
func TestResolveAgentSelectionNeverShowsAPlaceholder(t *testing.T) {
	if got := ResolveAgentSelection("plan", "build"); got != "plan" {
		t.Errorf("own pick = %q, want plan", got)
	}
	if got := ResolveAgentSelection("", "plan"); got != "plan" {
		t.Errorf("configured default = %q, want plan", got)
	}
	if got := ResolveAgentSelection("", ""); got != "build" {
		t.Errorf("bare default = %q, want build", got)
	}
}

// TestPushRecentModelKeepsTheNewestFive protects the remembered list: a push
// moves the model to the front, collapses its duplicate, keeps five, and a
// level variant never enters it — the reference's effort slider leaves the
// remembered list alone.
func TestPushRecentModelKeepsTheNewestFive(t *testing.T) {
	recent := []string{"a/m1", "b/m2", "c/m3", "d/m4", "e/m5"}
	got := PushRecentModel(recent, "b/m2#high", 5)
	if strings.Join(got, ",") != strings.Join(recent, ",") {
		t.Errorf("a variant push changed the list: %v", got)
	}
	recent = PushRecentModel(recent, "b/m2", 5)
	if recent[0] != "b/m2" {
		t.Errorf("front = %q, want the pushed model", recent[0])
	}
	if len(recent) != 5 || recent[len(recent)-1] != "e/m5" {
		t.Errorf("list = %v, want five entries with the duplicate collapsed", recent)
	}
	got = PushRecentModel(recent, "f/m6", 5)
	if got[0] != "f/m6" || len(got) != 5 || got[0] == "a/m1" {
		t.Errorf("list = %v, want f/m6 first and a/m1 dropped", got)
	}
	if got := PushRecentModel(nil, "", 5); got != nil {
		t.Errorf("empty push = %v, want no change", got)
	}
}

// TestGroupCatalogModels protects the picker's grouped layout: groups keep
// the catalog's first-seen provider order, carry the provider's display
// name, and sort their models by title.
func TestGroupCatalogModels(t *testing.T) {
	models := []ModelOption{
		{Reference: "zeta/z2", Title: "Zeta 2", ProviderID: "zeta"},
		{Reference: "alpha/a1", Title: "Alpha 1", ProviderID: "alpha"},
		{Reference: "alpha/a0", Title: "Alpha 0", ProviderID: "alpha"},
	}
	groups := groupCatalogModels(models, func(id string) string {
		if id == "zeta" {
			return "Zeta Ltd"
		}
		return id
	})
	if len(groups) != 2 || groups[0].provider != "zeta" || groups[1].provider != "alpha" {
		t.Fatalf("groups = %+v, want catalog order", groups)
	}
	if groups[0].title != "Zeta Ltd" || groups[1].title != "alpha" {
		t.Errorf("titles = %q, %q; want the display name then the raw ID", groups[0].title, groups[1].title)
	}
	if groups[1].models[0].Title != "Alpha 0" || groups[1].models[1].Title != "Alpha 1" {
		t.Errorf("models = %+v, want title order", groups[1].models)
	}
}
