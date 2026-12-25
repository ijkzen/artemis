package mobileui

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

func mobilePairModels() []clientui.ModelOption {
	return []clientui.ModelOption{
		{Reference: "openai/m-alpha", Title: "Alpha Model", ProviderID: "openai", Levels: []string{"low", "high"}},
		{Reference: "openai/m-beta", Title: "Beta Model", ProviderID: "openai", Levels: []string{"low", "medium", "high"}},
	}
}

func mobilePairAgentsJSON(buildModel, buildThought string) string {
	build := map[string]any{
		"id": "build", "name": "Build", "description": "Mobile build pair row",
		"prompt": "You are Artemis.", "mode": "primary",
		"builtin": true, "scope": "global", "source": "builtin", "enabled": true,
	}
	if buildModel != "" {
		build["model"] = buildModel
	}
	if buildThought != "" {
		build["thoughtLevel"] = buildThought
	}
	data, err := json.Marshal(map[string]any{
		"items": []map[string]any{build},
	})
	if err != nil {
		panic(err)
	}
	return string(data)
}

func openMobilePairAgents(t *testing.T, h *mobileHarness, buildModel, buildThought string) *ui.Tester {
	t.Helper()
	path := "/api/v1/workspaces/" + wireWorkspace + "/agents"
	h.fake.setRoute(http.MethodGet, path, http.StatusOK, mobilePairAgentsJSON(buildModel, buildThought))
	h.fake.setRoute(http.MethodPatch, path+"/build", http.StatusOK, "{}")
	h.m.mu.Lock()
	h.m.models = mobilePairModels()
	h.m.mu.Unlock()

	tt := openSettingsList(t, h)
	if err := tt.Click("Agents"); err != nil {
		t.Fatalf("open mobile Agents settings: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("Mobile build pair row")
	}, "mobile agents listing")
	return tt
}

func mobilePairClickAccess(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	var target ui.Rect
	found := false
	for _, info := range tt.AccessAll() {
		if info.Name == name && info.Bounds.W > 0 {
			target = info.Bounds
			found = true
		}
	}
	if !found {
		t.Fatalf("mobile accessible element %q missing in %q", name, tt.Texts())
	}
	tt.ClickAt(target.X+target.W/2, target.Y+target.H/2)
	tt.Frame()
}

func settleMobileSheet(tt *ui.Tester) {
	for i := 0; i < 6; i++ {
		tt.Advance(100 * time.Millisecond)
		tt.Frame()
	}
}

func mobilePairPostBodies(h *mobileHarness, agentID string) []string {
	h.fake.mu.Lock()
	defer h.fake.mu.Unlock()
	return append([]string(nil), h.fake.posts["/"+agentID]...)
}

func awaitMobilePairPatches(t *testing.T, h *mobileHarness, tt *ui.Tester, agentID string, count int) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		tt.Advance(20 * time.Millisecond)
		raw := mobilePairPostBodies(h, agentID)
		if len(raw) >= count {
			out := make([]map[string]any, 0, len(raw))
			for _, body := range raw {
				var m map[string]any
				if err := json.Unmarshal([]byte(body), &m); err == nil {
					out = append(out, m)
				}
			}
			return out
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("mobile agent %s patches never reached %d", agentID, count)
	return nil
}

// TestMobileAgentRowPairSheetAndTouchTarget proves mobile override rows use a
// single 44-high composer-shaped trigger opening the model picker bottom sheet
// with the settings-only inherit row, applying pairs at once.
func TestMobileAgentRowPairSheetAndTouchTarget(t *testing.T) {
	h := newMobileHarness(t)
	tt := openMobilePairAgents(t, h, "", "")

	// Touch trigger must exist and meet A11Y-03's 44pt floor.
	triggerH := float32(0)
	for _, info := range tt.AccessAll() {
		if info.Name == "Agent model for Build (Primary agents): Inherit default" {
			triggerH = info.Bounds.H
		}
	}
	if triggerH < 44 {
		t.Fatalf("mobile override trigger height = %v, want >= 44", triggerH)
	}

	mobilePairClickAccess(t, tt, "Agent model for Build (Primary agents): Inherit default")
	settleMobileSheet(tt)
	foundInherit := false
	for _, info := range tt.AccessAll() {
		if info.Name == "Inherit default" && info.Bounds.H >= 44 {
			foundInherit = true
		}
	}
	if !foundInherit {
		t.Fatalf("mobile settings model sheet missing inherit row (or row below 44pt): %q", tt.Texts())
	}

	path := "/api/v1/workspaces/" + wireWorkspace + "/agents"
	h.fake.setRoute(http.MethodGet, path, http.StatusOK, mobilePairAgentsJSON("openai/m-alpha", ""))
	mobilePairClickAccess(t, tt, "Alpha Model")
	bodies := awaitMobilePairPatches(t, h, tt, "build", 1)
	if bodies[0]["model"] != "openai/m-alpha" {
		t.Errorf("mobile model pick PATCH model = %v, want openai/m-alpha", bodies[0]["model"])
	}
	if level, ok := bodies[0]["thoughtLevel"]; !ok || level != "" {
		t.Errorf("mobile model pick PATCH thoughtLevel = %v, want empty string", level)
	}
}

// TestMobileAgentInheritClearsExistingPair proves choosing "inherit default"
// on mobile when model+level are both set sends empty strings for both.
func TestMobileAgentInheritClearsExistingPair(t *testing.T) {
	h := newMobileHarness(t)
	tt := openMobilePairAgents(t, h, "openai/m-alpha", "high")

	mobilePairClickAccess(t, tt, "Agent model for Build (Primary agents): Alpha Model · High")
	settleMobileSheet(tt)

	path := "/api/v1/workspaces/" + wireWorkspace + "/agents"
	h.fake.setRoute(http.MethodGet, path, http.StatusOK, mobilePairAgentsJSON("", ""))
	mobilePairClickAccess(t, tt, "Inherit default")
	bodies := awaitMobilePairPatches(t, h, tt, "build", 1)
	if bodies[0]["model"] != "" {
		t.Errorf("mobile inherit PATCH model = %v, want empty", bodies[0]["model"])
	}
	if level, ok := bodies[0]["thoughtLevel"]; !ok || level != "" {
		t.Errorf("mobile inherit PATCH thoughtLevel = %v, want explicit empty (clears prior high)", level)
	}
}

// TestMobileComposerAgentMenuListsOnlyBuildAndPlan protects the mobile
// composer agent sheet: subagent profiles General and Explore are never
// offered as main-agent picks.
func TestMobileComposerAgentMenuListsOnlyBuildAndPlan(t *testing.T) {
	h := newMobileHarness(t)
	h.m.wireComposerSources()
	tt := h.tt
	tt.Frame()
	clicked := false
	for _, info := range tt.AccessAll() {
		if strings.HasPrefix(info.Name, "Agent: ") && info.Bounds.H >= 44 {
			tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
			clicked = true
			break
		}
	}
	if !clicked {
		t.Fatalf("mobile agent chip not found in %q", tt.Texts())
	}
	for i := 0; i < 6; i++ {
		tt.Advance(100 * time.Millisecond)
		tt.Frame()
	}
	primaryCount := 0
	for _, info := range tt.AccessAll() {
		switch info.Name {
		case "Build", "Plan":
			primaryCount++
		case "General", "Explore":
			t.Errorf("mobile agent sheet lists subagent %q as a main agent", info.Name)
		}
	}
	if primaryCount != 2 {
		t.Errorf("mobile agent sheet primary entries = %d, want Build and Plan (%q)", primaryCount, tt.Texts())
	}
}

// TestMobileConfigAgentModelsPairsThoughtLevel protects the mobile chip's
// agent-default fallback reading model and thoughtLevel as one pair.
func TestMobileConfigAgentModelsPairsThoughtLevel(t *testing.T) {
	t.Parallel()
	out := composerConfigAgentModels(map[string]any{
		"build":  map[string]any{"model": "openai/m-alpha", "thoughtLevel": "high"},
		"orphan": map[string]any{"thoughtLevel": "low"},
	})
	if out["build"] != "openai/m-alpha#high" {
		t.Errorf("composerConfigAgentModels build = %q, want openai/m-alpha#high", out["build"])
	}
	if _, ok := out["orphan"]; ok {
		t.Errorf("composerConfigAgentModels emitted orphan thought level: %v", out)
	}
}
