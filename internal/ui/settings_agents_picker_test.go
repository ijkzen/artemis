package ui

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// pairSettingsModels returns three models on one provider with distinct
// reasoning variant lists: Alpha (low/high), Beta (low/medium/high), Gamma
// (low/high). Same-provider placement means the picker shows all rows without
// switching providers.
func pairSettingsModels() []clientui.ModelOption {
	return []clientui.ModelOption{
		{Reference: "openai/m-alpha", Title: "Alpha Model", ProviderID: "openai", Levels: []string{"low", "high"}},
		{Reference: "openai/m-beta", Title: "Beta Model", ProviderID: "openai", Levels: []string{"low", "medium", "high"}},
		{Reference: "openai/m-gamma", Title: "Gamma Model", ProviderID: "openai", Levels: []string{"low", "high"}},
	}
}

func pairSettingsAgentsJSON(buildModel, buildThought string) string {
	full := []string{"CronCreate", "CronDelete", "CronList", "CronUpdate", "edit", "glob", "grep", "patch", "question", "read", "shell", "skill", "subagent", "todo", "write"}
	generalTools := make([]string, 0, len(full)-2)
	for _, name := range full {
		if name != "question" && name != "subagent" {
			generalTools = append(generalTools, name)
		}
	}
	build := map[string]any{
		"id": "build", "name": "Build", "description": "Build pair row description",
		"prompt": "You are Artemis.", "mode": "primary", "builtin": true, "scope": "global", "source": "builtin", "enabled": true,
		"effectiveTools": full, "allTools": true, "toolAccess": map[string]string{"edit": "allow", "read": "allow"},
	}
	if buildModel != "" {
		build["model"] = buildModel
	}
	if buildThought != "" {
		build["thoughtLevel"] = buildThought
	}
	items := map[string]any{
		"items": []map[string]any{
			build,
			{
				"id": "general", "name": "General", "description": "Subagent general",
				"prompt": "Work.", "mode": "subagent", "model": "openai/m-beta", "thoughtLevel": "high",
				"builtin": true, "scope": "global", "source": "builtin", "enabled": true,
				"effectiveTools": generalTools, "allTools": false, "toolAccess": map[string]string{"read": "allow"},
			},
			{
				"id": "reviewer", "name": "reviewer", "description": "User file agent",
				"prompt": "Review.", "model": "openai/m-beta", "mode": "subagent",
				"tools":          []string{"read", "edit"},
				"effectiveTools": []string{"edit", "read"}, "allTools": false,
				"toolAccess": map[string]string{"edit": "allow", "read": "allow"},
				"builtin":    false, "scope": "global", "source": "file", "path": "/agents/reviewer.md", "enabled": true,
			},
		},
	}
	data, err := json.Marshal(items)
	if err != nil {
		panic(err)
	}
	return string(data)
}

// pairSettingsCatalog is the server-side /models payload mirroring
// pairSettingsModels, loaded through the real catalog converter so a later
// async refresh cannot overwrite display titles with bare model IDs.
const pairSettingsCatalog = `{"models":[
	{"id":"openai/m-alpha","providerID":"openai","modelID":"m-alpha","name":"Alpha Model","protocol":"openai_chat","available":true,
	 "capabilities":{"tools":true,"input":["text"],"output":["text"]},"limits":{"context":4096,"input":4096,"output":1024},
	 "variants":[{"id":"low","settings":{"reasoningEffort":"low"}},{"id":"high","settings":{"reasoningEffort":"high"}}]},
	{"id":"openai/m-beta","providerID":"openai","modelID":"m-beta","name":"Beta Model","protocol":"openai_chat","available":true,
	 "capabilities":{"tools":true,"input":["text"],"output":["text"]},"limits":{"context":4096,"input":4096,"output":1024},
	 "variants":[{"id":"low","settings":{"reasoningEffort":"low"}},{"id":"medium","settings":{"reasoningEffort":"medium"}},{"id":"high","settings":{"reasoningEffort":"high"}}]},
	{"id":"openai/m-gamma","providerID":"openai","modelID":"m-gamma","name":"Gamma Model","protocol":"openai_chat","available":true,
	 "capabilities":{"tools":true,"input":["text"],"output":["text"]},"limits":{"context":4096,"input":4096,"output":1024},
	 "variants":[{"id":"low","settings":{"reasoningEffort":"low"}},{"id":"high","settings":{"reasoningEffort":"high"}}]}],
	"diagnostics":[]}`

func openPairSettingsAgents(t *testing.T, h *desktopHarness, buildModel, buildThought string) *ui.Tester {
	t.Helper()
	h.fake.setRoute(http.MethodGet, agentsPath(), http.StatusOK, pairSettingsAgentsJSON(buildModel, buildThought))
	h.fake.setRoute(http.MethodPatch, agentsPath()+"/build", http.StatusOK, "{}")
	h.fake.setRoute(http.MethodPatch, agentsPath()+"/general", http.StatusOK, "{}")
	loadModelCatalog(t, h, pairSettingsCatalog)

	tt := settingsTester(t, h)
	tt.Frame()
	if err := tt.Click("Agents"); err != nil {
		t.Fatalf("click Agents category: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Build pair row description")
	}, "the agents listing with pair picker")
	return tt
}

func clickAccessNamePair(t *testing.T, tt *ui.Tester, name string) {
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
		t.Fatalf("no accessible element named %q in %v", name, tt.Texts())
	}
	tt.ClickAt(target.X+target.W/2, target.Y+target.H/2)
	tt.Frame()
}

func hasAccessNamePair(tt *ui.Tester, name string) bool {
	for _, info := range tt.AccessAll() {
		if info.Name == name && info.Bounds.W > 0 {
			return true
		}
	}
	return false
}

func pairPatchMaps(h *desktopHarness, agentID string) []map[string]any {
	bodies := h.fake.postBodies("/" + agentID)
	out := make([]map[string]any, 0, len(bodies))
	for _, body := range bodies {
		var m map[string]any
		if err := json.Unmarshal([]byte(body), &m); err == nil {
			out = append(out, m)
		}
	}
	return out
}

func awaitPairPatches(t *testing.T, tt *ui.Tester, h *desktopHarness, agentID string, count int) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if bodies := pairPatchMaps(h, agentID); len(bodies) >= count {
			return bodies
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("agent %s patches = %v, want at least %d", agentID, pairPatchMaps(h, agentID), count)
	return nil
}

func pressPairSliderAt(t *testing.T, tt *ui.Tester, frac float32) {
	t.Helper()
	var info ui.AccessInfo
	ok := false
	for i := 0; i < 30; i++ {
		tt.Advance(100 * time.Millisecond)
		tt.Frame()
		info, ok = tt.AccessByRole(ui.RoleSlider, "Adjust reasoning effort")
		if ok && info.Bounds.W > 0 && info.Bounds.H > 0 && !info.Offscreen {
			break
		}
	}
	if !ok || info.Bounds.W <= 0 || info.Bounds.H <= 0 {
		panel, _ := tt.Find("Agent model picker")
		t.Fatalf("effort slider never laid out: ok=%v bounds=%+v offscreen=%v panel=%+v", ok, info.Bounds, info.Offscreen, panel)
	}
	r := info.Bounds
	x := r.X + (r.W-2)*frac + 1
	y := r.Y + r.H/2
	tt.Press(x, y)
	tt.Frame()
	tt.Release(x, y)
	tt.Frame()
	tt.Frame()
}

// TestAgentsRowPairPickerPatchesAndInheritClearsBoth protects the built-in
// override row's end-to-end behavior with the composer model picker: one
// trigger per overrideable profile, inherit row only in settings, model pick
// resets level to default, slider patches a variant of that model, and
// choosing inherit clears BOTH model and thoughtLevel on the wire.
func TestAgentsRowPairPickerPatchesAndInheritClearsBoth(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openPairSettingsAgents(t, h, "", "")

	if !hasAccessNamePair(tt, "Agent model for Build (Primary agents): Inherit default") {
		t.Fatalf("Build row is missing its inherit trigger: %v", tt.Texts())
	}
	if !hasAccessNamePair(tt, "Agent model for General (Subagents): Beta Model · High") {
		t.Fatalf("General row is missing its pair trigger label: %v", tt.Texts())
	}
	overrideTriggers := 0
	for _, info := range tt.AccessAll() {
		if strings.HasPrefix(info.Name, "Agent model for ") {
			overrideTriggers++
		}
	}
	if overrideTriggers != 2 {
		t.Fatalf("override triggers = %d, want 2 (file profile reviewer has none)", overrideTriggers)
	}

	// Open Build's composer-shaped picker popup.
	clickAccessNamePair(t, tt, "Agent model for Build (Primary agents): Inherit default")
	overlaySettle(tt)
	overlaySettle(tt)
	if _, ok := tt.Find("Agent model picker"); !ok {
		t.Fatalf("settings model popover did not open: %v", tt.Texts())
	}
	if !hasAccessNamePair(tt, "Inherit default") {
		t.Fatalf("settings picker popover is missing its inherit row")
	}

	// 1. Choosing a model applies base model with empty level and keeps popup open.
	h.fake.setRoute(http.MethodGet, agentsPath(), http.StatusOK, pairSettingsAgentsJSON("openai/m-alpha", ""))
	clickAccessNamePair(t, tt, "Alpha Model")
	bodies := awaitPairPatches(t, tt, h, "build", 1)
	if bodies[0]["model"] != "openai/m-alpha" {
		t.Errorf("model pick PATCH model = %v, want openai/m-alpha", bodies[0]["model"])
	}
	if level, present := bodies[0]["thoughtLevel"]; !present || level != "" {
		t.Errorf("model pick PATCH thoughtLevel = %v (present %v), want explicit empty string", level, present)
	}
	if _, ok := tt.Find("Agent model picker"); !ok {
		t.Fatalf("choosing a model closed the settings popover")
	}

	// 2. Moving effort slider to highest stop applies #high on the same model.
	h.fake.setRoute(http.MethodGet, agentsPath(), http.StatusOK, pairSettingsAgentsJSON("openai/m-alpha", "high"))
	pressPairSliderAt(t, tt, 0.999)
	bodies = awaitPairPatches(t, tt, h, "build", 2)
	if bodies[1]["model"] != "openai/m-alpha" || bodies[1]["thoughtLevel"] != "high" {
		t.Errorf("slider PATCH = %v, want model openai/m-alpha and thoughtLevel high", bodies[1])
	}
	awaitSettings(t, tt, func() bool {
		return hasAccessNamePair(tt, "Agent model for Build (Primary agents): Alpha Model · High")
	}, "the row trigger to show Alpha Model at High")

	// 3. Choosing inherit clears model AND thoughtLevel together (regression
	// guard against the old residual thoughtLevel on inherit).
	h.fake.setRoute(http.MethodGet, agentsPath(), http.StatusOK, pairSettingsAgentsJSON("", ""))
	clickAccessNamePair(t, tt, "Inherit default")
	bodies = awaitPairPatches(t, tt, h, "build", 3)
	if bodies[2]["model"] != "" {
		t.Errorf("inherit PATCH model = %v, want empty", bodies[2]["model"])
	}
	if level, present := bodies[2]["thoughtLevel"]; !present || level != "" {
		t.Errorf("inherit PATCH thoughtLevel = %v (present %v), want explicit empty (no residual level)", level, present)
	}
}

// TestComposerModelPickerNeverShowsInherit protects the explicit boundary:
// the composer's model popover never offers an "Inherit default" row.
func TestComposerModelPickerNeverShowsInherit(t *testing.T) {
	h := newDesktopHarness(t)
	loadModelCatalog(t, h, modelPickerCatalog)
	clickLabelled(t, h.tt, "Model: ")
	h.tt.Frame()
	overlaySettle(h.tt)
	overlaySettle(h.tt)
	if _, ok := h.tt.Find("Model picker"); !ok {
		t.Fatal("composer model popover did not open")
	}
	for _, text := range h.tt.Texts() {
		if strings.Contains(text, "Inherit default") {
			t.Fatalf("composer popover contains Inherit default: %q", h.tt.Texts())
		}
	}
	for _, info := range h.tt.AccessAll() {
		if info.Name == "Inherit default" {
			t.Fatalf("composer popover exposes an inherit row accessibility node")
		}
	}
}

// TestAgentFormPairPickerEditsDraftOnlyUntilSave protects the create/edit
// form's pair field: merged field, model switch resets a level even when the
// next model also offers that level, local draft edits never call the network,
// and Save writes the coupled pair.
func TestAgentFormPairPickerEditsDraftOnlyUntilSave(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openPairSettingsAgents(t, h, "", "")
	h.fake.setRoute(http.MethodPost, agentsPath(), http.StatusOK, `{"id":"pairform","name":"pairform","description":"Pair form","prompt":"Do it.","model":"openai/m-gamma","thoughtLevel":"high","builtin":false,"scope":"global","source":"file","enabled":true}`)

	if err := tt.Click("New agent"); err != nil {
		t.Fatalf("click New agent: %v", err)
	}
	awaitSettings(t, tt, func() bool { return hasAccessNamePair(tt, "Agent model: Inherit default") },
		"the form's pair picker trigger")
	for _, text := range tt.Texts() {
		if text == "Thought level" {
			t.Fatalf("form still shows a separate Thought level field: %v", tt.Texts())
		}
	}

	clickAccessNamePair(t, tt, "Agent model: Inherit default")
	overlaySettle(tt)
	overlaySettle(tt)
	clickAccessNamePair(t, tt, "Beta Model")
	awaitSettings(t, tt, func() bool { return hasAccessNamePair(tt, "Agent model: Beta Model") },
		"the form trigger on Beta Model")

	// Set level high on Beta via slider (max stop).
	pressPairSliderAt(t, tt, 0.999)
	awaitSettings(t, tt, func() bool { return hasAccessNamePair(tt, "Agent model: Beta Model · High") },
		"the form trigger on Beta Model High")

	// Switch to Gamma (which ALSO supports high): level resets to default.
	clickAccessNamePair(t, tt, "Gamma Model")
	awaitSettings(t, tt, func() bool { return hasAccessNamePair(tt, "Agent model: Gamma Model") },
		"the form trigger reset to Gamma default level")
	if hasAccessNamePair(tt, "Agent model: Gamma Model · High") {
		t.Fatalf("switching model kept the previous model's level")
	}
	if got := agentRequests(h, "POST", agentsPath()); got != 0 {
		t.Fatalf("form picker fired %d create requests before Save, want 0", got)
	}

	// Set Gamma's level to high again before saving.
	pressPairSliderAt(t, tt, 0.999)
	awaitSettings(t, tt, func() bool { return hasAccessNamePair(tt, "Agent model: Gamma Model · High") },
		"Gamma Model High in form trigger")

	// Close the popover, fill required fields, save.
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	overlaySettle(tt)
	scrollSaveIntoView(t, tt)
	clickField(t, tt, "Name")
	tt.Type("pairform")
	clickField(t, tt, "Description")
	tt.Type("Pair form")
	clickField(t, tt, "System prompt")
	tt.Type("Do it.")
	scrollSaveIntoView(t, tt)
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("click Save: %v", err)
	}
	awaitSettings(t, tt, func() bool { return agentRequests(h, "POST", agentsPath()) == 1 }, "one create POST")
	bodies := h.fake.postBodies("/agents")
	var last map[string]any
	for _, b := range bodies {
		if strings.Contains(b, `"name":"pairform"`) {
			_ = json.Unmarshal([]byte(b), &last)
		}
	}
	if last == nil || last["model"] != "openai/m-gamma" || last["thoughtLevel"] != "high" {
		t.Fatalf("create payload model/thoughtLevel = %v, want pair openai/m-gamma + high", last)
	}
}

// TestConfigAgentModelsBuildsCoupledPairReferences protects the composer chip's
// agent-default fallback reading model and thoughtLevel from config together.
func TestConfigAgentModelsBuildsCoupledPairReferences(t *testing.T) {
	t.Parallel()
	out := configAgentModels(map[string]any{
		"build":  map[string]any{"model": "openai/m-alpha", "thoughtLevel": "high"},
		"bare":   map[string]any{"model": "openai/m-alpha"},
		"orphan": map[string]any{"thoughtLevel": "low"},
	})
	if out["build"] != "openai/m-alpha#high" || out["bare"] != "openai/m-alpha" {
		t.Fatalf("configAgentModels pairs = %v", out)
	}
	if _, ok := out["orphan"]; ok {
		t.Fatalf("configAgentModels emitted a thought level without its model: %v", out)
	}
}
