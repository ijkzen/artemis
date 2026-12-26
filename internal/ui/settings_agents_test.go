package ui

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// The Agents settings page against the wire fake: the primary and subagent
// usage groups, source badges, animated expandable tool lists, the user
// file's edit, create, toggle, and confirm-delete paths, and the invalid
// draft that never leaves the dialog.

// agentsWireList builds the fake's listing in the real server's output shape:
// explicit mode, raw tools/denyTools, and the server-computed effectiveTools,
// allTools, and toolAccess summary. Built-in effective lists mirror the V2-
// aligned runtime sets (build/plan all 15 non-CronPauseSelf tools, general 13
// without question/subagent, explore glob/grep/read), and solo (`mode: all`)
// belongs to both groups. archived carries an explicit empty allowlist.
func agentsWireList() string {
	full := []string{"CronCreate", "CronDelete", "CronList", "CronUpdate", "edit", "glob", "grep", "patch", "question", "read", "shell", "skill", "subagent", "todo", "write"}
	generalTools := make([]string, 0, len(full)-2)
	for _, name := range full {
		if name != "question" && name != "subagent" {
			generalTools = append(generalTools, name)
		}
	}
	accessFor := func(tools []string, partial map[string]bool) map[string]string {
		out := make(map[string]string, len(tools))
		for _, name := range tools {
			switch {
			case name == "CronCreate" || name == "CronUpdate" || name == "CronDelete":
				out[name] = "ask"
			case partial[name]:
				out[name] = "partial"
			default:
				out[name] = "allow"
			}
		}
		return out
	}
	builtin := func(id, name, mode, desc string, tools, effective []string, allTools bool, partial map[string]bool) map[string]any {
		m := map[string]any{
			"id": id, "name": name, "mode": mode, "description": desc, "prompt": "Prompt of " + id + ".",
			"builtin": true, "scope": "global", "source": "builtin", "enabled": true,
			"effectiveTools": effective, "allTools": allTools, "toolAccess": accessFor(effective, partial),
		}
		if tools != nil {
			m["tools"] = tools
		}
		return m
	}
	items := []map[string]any{
		builtin("build", "Build", "primary", "The default agent. Executes tools based on configured permissions.", nil, full, true, nil),
		builtin("plan", "Plan", "primary", "Read-only agent for exploring the codebase and planning work before implementation.",
			nil, full, true, map[string]bool{"edit": true, "write": true, "patch": true}),
		builtin("general", "General", "subagent", "General-purpose subagent.", nil, generalTools, false, nil),
		builtin("explore", "Explore", "subagent", "Fast explore subagent.",
			[]string{"read", "grep", "glob", "webfetch", "websearch"}, []string{"glob", "grep", "read"}, false, nil),
		{
			"id": "reviewer", "name": "reviewer", "description": "Reviews the working tree", "prompt": "Inspect first.",
			"model": "local/main", "mode": "subagent", "tools": []string{"read", "edit"},
			"effectiveTools": []string{"edit", "read"}, "allTools": false,
			"toolAccess": map[string]string{"edit": "allow", "read": "allow"},
			"builtin":    false, "scope": "global", "source": "file", "path": "/agents/reviewer.md", "enabled": true,
		},
		{
			"id": "archived", "name": "archived", "description": "An old helper", "prompt": "Help.",
			"mode": "subagent", "tools": []string{}, "effectiveTools": []string{}, "allTools": false,
			"toolAccess": map[string]string{}, "builtin": false, "scope": "global",
			"source": "file", "path": "/agents/archived.md", "enabled": false,
		},
		{
			"id": "solo", "name": "solo", "description": "Works alone", "prompt": "Work alone.",
			"mode": "all", "effectiveTools": full, "allTools": true, "toolAccess": accessFor(full, nil),
			"builtin": false, "scope": "global", "source": "config", "enabled": true,
		},
		{
			"id": "projected", "name": "projected", "description": "A project agent", "prompt": "Help the repo.",
			"mode": "subagent", "tools": []string{"read"}, "effectiveTools": []string{"read"}, "allTools": false,
			"toolAccess": map[string]string{"read": "allow"}, "builtin": false, "scope": "project",
			"source": "file", "path": "/repo/.artemis/agents/projected.md", "enabled": true,
		},
	}
	data, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		panic(err)
	}
	return string(data)
}

// agentsPath is the fake's agents route for the harness's workspace.
func agentsPath() string {
	return "/api/v1/workspaces/" + wireWorkspace + "/agents"
}

// openAgentsSettings opens the Settings page's Agents category with the fake
// listing served, and waits for the groups.
func openAgentsSettings(t *testing.T, h *desktopHarness) *ui.Tester {
	t.Helper()
	return openAgentsSettingsSize(t, h, 840, 1000)
}

// openAgentsSettingsSize renders the listing at a chosen window size; the
// audit fixture uses a tall window so the whole listing is on screen and no
// scroll clip slices a control in half on any platform's font metrics.
func openAgentsSettingsSize(t *testing.T, h *desktopHarness, w, height int) *ui.Tester {
	t.Helper()
	h.fake.setRoute("GET", agentsPath(), http.StatusOK, agentsWireList())
	tt := ui.NewTester(func(c *ui.Context) { h.d.settingsView(c) }, w, height)
	tt.Frame()
	if err := tt.Click("Agents"); err != nil {
		t.Fatalf("the agents category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "The default agent. Executes tools based on configured permissions.")
	}, "the agents listing")
	return tt
}

// agentRequests reports how many requests of "METHOD /path" reached the fake.
func agentRequests(h *desktopHarness, method, path string) int {
	h.fake.mu.Lock()
	defer h.fake.mu.Unlock()
	n := 0
	for _, request := range h.fake.requests {
		if request == method+" "+path {
			n++
		}
	}
	return n
}

// settleFrames advances a bounded number of frames, for the nothing-happens
// assertions that cannot await a change.
func settleFrames(tt *ui.Tester, n int) {
	for i := 0; i < n; i++ {
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
}

// hasAccessPrefix reports whether any accessibility node name in the built
// tree starts with prefix (regardless of scroll position, for negatives).
func hasAccessPrefix(tt *ui.Tester, prefix string) bool {
	for _, info := range tt.AccessAll() {
		if strings.HasPrefix(info.Name, prefix) {
			return true
		}
	}
	return false
}

// hasAccessEntry reports whether any node in the built accessibility tree has
// exactly this name, onscreen or below the fold.
func hasAccessEntry(tt *ui.Tester, name string) bool {
	for _, info := range tt.AccessAll() {
		if info.Name == name {
			return true
		}
	}
	return false
}

// hasExactText matches a whole rendered text node: ui.Tester.HasText does
// substring matching, which a page's own description could satisfy on its
// own.
func hasExactText(tt *ui.Tester, want string) bool {
	for _, text := range tt.Texts() {
		if text == want {
			return true
		}
	}
	return false
}

// The listing separates primary agents from subagents by OpenCode V2's mode
// rules (`all` in both groups), labels each row's source, and shows effective
// tool counts from the server's runtime summary rather than raw allowlists.
func TestAgentsSettingsSeparatesPrimaryAndSubagents(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openAgentsSettings(t, h)

	texts := tt.Texts()
	for _, want := range []string{
		"Primary agents", "Subagents",
		"Agents you talk to directly in a session. New sessions start on Build; /plan and /build switch the agent.",
		"Agents a primary agent spawns through the subagent tool. Built-in subagents: General and Explore.",
	} {
		if !textsContain(texts, want) {
			t.Errorf("the listing lost %q", want)
		}
	}
	// Source badges and runtime-effective tool badges (exact text nodes so
	// "3 tools" never matches "13 tools").
	for _, want := range []string{
		"Built-in", "User", "Project", "from config", "Disabled",
		"All tools", "13 tools", "3 tools", "2 tools", "1 tool", "No tools",
	} {
		if !hasExactText(tt, want) {
			t.Errorf("missing exact text %q in %q", want, tt.Texts())
		}
	}

	// Mode membership: build/plan only primary, explore/general only subagent,
	// and `all` (solo, inline config) in BOTH with distinct accessible names.
	// Presence in the accessibility tree is checked without a Bounds filter:
	// the defaults card sits above the groups, and the lower rows sit below
	// the 1000pt window's fold.
	if !hasAccessEntry(tt, "Agent model for Build (Primary agents): Inherit default") ||
		hasAccessPrefix(tt, "Agent model for Build (Subagents)") {
		t.Errorf("build placement wrong: want primary only (%v)", tt.Texts())
	}
	if !hasAccessEntry(tt, "Agent model for Explore (Subagents): Inherit default") ||
		hasAccessPrefix(tt, "Agent model for Explore (Primary agents)") {
		t.Errorf("explore placement wrong: want subagent only (%v)", tt.Texts())
	}
	if !hasAccessEntry(tt, "Agent model for solo (Primary agents): Inherit default") ||
		!hasAccessEntry(tt, "Agent model for solo (Subagents): Inherit default") {
		t.Errorf("mode=all solo should appear in both groups with group-scoped labels: %v", tt.Texts())
	}

	// Only the two user files toggle (archived is subagent-only, so its mode
	// must not place a second switch in another group); labels are unique.
	switches := 0
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleSwitch {
			switches++
		}
	}
	if switches != 2 {
		t.Errorf("switches = %d, want one per user file", switches)
	}
	if !hasAccessEntry(tt, "Enable reviewer (Subagents)") ||
		!hasAccessEntry(tt, "Enable archived (Subagents)") {
		t.Errorf("row-scoped switch names missing")
	}

	// Every tools disclosure carries a distinct accessible name (no audit
	// waivers needed), and tool lists stay unbuilt before expansion.
	disclosureNames := map[string]bool{}
	for _, info := range tt.AccessAll() {
		if info.Role != ui.RoleDisclosure {
			continue
		}
		if disclosureNames[info.Name] {
			t.Errorf("duplicate tools disclosure name %q", info.Name)
		}
		disclosureNames[info.Name] = true
		if info.Expanded {
			t.Errorf("disclosure %q starts expanded, want collapsed", info.Name)
		}
	}
	if len(disclosureNames) != 9 {
		t.Errorf("disclosures = %d, want 9 (9 row instances), names %v", len(disclosureNames), disclosureNames)
	}
	if hasExactText(tt, "grep") {
		t.Errorf("collapsed rows must not build their tool list yet")
	}
}

// TestAgentsToolsDisclosureAnimatesOpenAndClose proves the tools count badge
// is a real disclosure that animates both expansion and collapse (content
// stays mounted mid-close and leaves only after the height reaches zero),
// toggles the accessibility expanded state, and keeps `all` rows in different
// groups on independent open pointers.
func TestAgentsToolsDisclosureAnimatesOpenAndClose(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openAgentsSettings(t, h)
	// Motion on (explicitly not reduced), clock driven by Advance like MyGo's
	// own TestCollapsibleAnimates.
	tt.SetPreferences(ui.Preferences{})
	tt.Frame()
	for i := 0; i < 8 && tt.FramePending(); i++ {
		tt.Advance(250 * time.Millisecond)
		tt.Frame()
	}

	const buildToggle = "Tools for Build (Primary agents): All tools"
	y0 := -1.0
	if rect, ok := tt.Find("Plan"); ok {
		y0 = float64(rect.Y)
	} else {
		t.Fatalf("Plan row anchor not found")
	}
	clickDisclosure := func(label string) {
		t.Helper()
		info, ok := tt.AccessByRole(ui.RoleDisclosure, label)
		if !ok || info.Bounds.W <= 0 || info.Bounds.H <= 0 {
			t.Fatalf("tools disclosure %q not clickable: ok=%v bounds=%+v", label, ok, info.Bounds)
		}
		tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
		tt.Frame()
	}

	clickDisclosure(buildToggle)
	tt.Advance(60 * time.Millisecond)
	tt.Frame()
	midOpenInfo, ok := tt.AccessByRole(ui.RoleDisclosure, buildToggle)
	if !ok || !midOpenInfo.Expanded {
		t.Fatalf("mid-open disclosure should report Expanded=true: ok=%v info=%+v", ok, midOpenInfo)
	}
	rectMid, ok := tt.Find("Plan")
	if !ok {
		t.Fatal("Plan anchor missing mid-open")
	}
	yMidOpen := float64(rectMid.Y)
	if yMidOpen <= y0+1 {
		t.Fatalf("mid-open Plan Y = %v, want grown past %v during animation", yMidOpen, y0)
	}
	if !hasExactText(tt, "grep") {
		t.Fatalf("opening panel should already mount tool list lines mid-animation")
	}

	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	rectOpen, _ := tt.Find("Plan")
	yOpen := float64(rectOpen.Y)
	if yOpen <= yMidOpen+1 {
		t.Fatalf("open Plan Y = %v, want further grown past mid-animation %v", yOpen, yMidOpen)
	}
	if !hasExactText(tt, "· ask") {
		t.Fatalf("Build's ask-by-default Cron tools should carry the inline · ask chip suffix")
	}
	// Chip-cloud geometry (measured from the render, not eyeballed): the 15
	// tool names share flow-wrapped lines rather than stacking into 15 tall
	// rows, and the whole cloud stays compact vertically.
	cloudNames := []string{"CronCreate", "CronDelete", "CronList", "CronUpdate", "edit", "glob", "grep", "patch", "question", "read", "shell", "skill", "subagent", "todo", "write"}
	var lineYs []float64
	minY, maxY := 1e9, -1e9
	for _, name := range cloudNames {
		r, ok := tt.Find(name)
		if !ok || r.W <= 0 || r.H <= 0 {
			t.Fatalf("tool chip text %q not rendered: ok=%v bounds=%+v", name, ok, r)
		}
		y := float64(r.Y)
		found := false
		for i := range lineYs {
			if y-lineYs[i] < 2 && y-lineYs[i] > -2 {
				found = true
				break
			}
		}
		if !found {
			lineYs = append(lineYs, y)
		}
		if y < minY {
			minY = y
		}
		if y > maxY {
			maxY = y
		}
	}
	if len(lineYs) < 2 || len(lineYs) > 6 {
		t.Fatalf("chip cloud rows = %d (%v), want 2..6 wrapped lines for 15 tools", len(lineYs), lineYs)
	}
	if maxY-minY > 200 {
		t.Fatalf("chip cloud spans %.1fpt vertically, want compact flow wrap", maxY-minY)
	}

	// Collapse: mid-close content is still mounted while height shrinks partway.
	clickDisclosure(buildToggle)
	tt.Advance(60 * time.Millisecond)
	tt.Frame()
	midCloseInfo, ok := tt.AccessByRole(ui.RoleDisclosure, buildToggle)
	if !ok || midCloseInfo.Expanded {
		t.Fatalf("mid-close disclosure should report Expanded=false: ok=%v info=%+v", ok, midCloseInfo)
	}
	rectCloseMid, _ := tt.Find("Plan")
	yCloseMid := float64(rectCloseMid.Y)
	if yCloseMid >= yOpen-1 || yCloseMid <= y0+1 {
		t.Fatalf("mid-close Plan Y = %v, want shrinking between open %v and closed %v", yCloseMid, yOpen, y0)
	}
	if !hasExactText(tt, "grep") {
		t.Fatalf("mid-close panel content must stay mounted until height reaches 0")
	}

	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	rectEnd, _ := tt.Find("Plan")
	diff := float64(rectEnd.Y) - y0
	if diff < -1 || diff > 1 {
		t.Fatalf("settled closed Plan Y = %v, want back at initial %v", rectEnd.Y, y0)
	}
	if hasExactText(tt, "grep") {
		t.Fatalf("fully closed panel must unbuild its tool list")
	}
	if info, ok := tt.AccessByRole(ui.RoleDisclosure, buildToggle); !ok || info.Expanded {
		t.Fatalf("closed disclosure should report Expanded=false")
	}

	// `mode: all` in primary vs subagent toggles its own group's state only.
	clickDisclosure("Tools for solo (Primary agents): All tools")
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	h.d.mu.Lock()
	pPrimary := h.d.agentToolsOpen["primary/solo"]
	pSub := h.d.agentToolsOpen["subagent/solo"]
	h.d.mu.Unlock()
	if pPrimary == nil || !*pPrimary {
		t.Fatalf("primary/solo open pointer should be true after click")
	}
	if pSub != nil && *pSub {
		t.Fatalf("subagent/solo open pointer must stay independent of primary/solo")
	}
}

// The edit view replaces the listing in place, prefilled from it; a save
// issues the update, closes the view, and refetches.
// scrollSaveIntoView wheels the settings scroll down until the form's Save
// button is visible, as the form reads below the fold at the tester's
// height.
func scrollSaveIntoView(t *testing.T, tt *ui.Tester) {
	t.Helper()
	for i := 0; i < 12; i++ {
		if info, ok := tt.AccessByRole(ui.RoleButton, "Save"); ok && info.Bounds.H >= 20 {

			return
		}
		tt.Scroll(400, 600, 0, 400)
		tt.Frame()
	}
	if info, ok := tt.AccessByRole(ui.RoleButton, "Save"); !ok || info.Bounds.H == 0 {
		t.Fatalf("the Save button never scrolled into view")
	}
}

// The breadcrumb's list crumb returns to the listing, as the reference's
// breadcrumb navigates back.
func TestAgentsSettingsBreadcrumbReturnsToTheListing(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openAgentsSettings(t, h)
	if err := tt.Click("New agent"); err != nil {
		t.Fatalf("New agent is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("System prompt") }, "the create view")
	// The nav item is a tab; the breadcrumb's list crumb is the button.
	info, ok := tt.AccessByRole(ui.RoleButton, "Agents")
	if !ok {
		t.Fatalf("the breadcrumb's list crumb is missing: %q", tt.Texts())
	}
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	awaitSettings(t, tt, func() bool {
		return tt.HasText("New agent") && tt.HasText("All tools")
	}, "the listing to return")
}

// The create dialog starts blank, and an invalid draft keeps the save from
// firing.
func TestAgentsSettingsRefusesAnInvalidDraft(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openAgentsSettings(t, h)

	if err := tt.Click("New agent"); err != nil {
		t.Fatalf("New agent is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("New agent") && tt.HasText("System prompt") },
		"the create dialog")
	before := agentRequests(h, "POST", agentsPath())
	// A disabled save refuses the click; either way an empty draft must not
	// fire.
	scrollSaveIntoView(t, tt)
	_ = tt.Click("Save")
	settleFrames(tt, 8)
	if got := agentRequests(h, "POST", agentsPath()); got != before {
		t.Fatalf("an invalid draft fired %d requests, want none", got-before)
	}
	// Filling the required fields makes the draft leave.
	clickField(t, tt, "Name")
	tt.Type("reviewer")
	clickField(t, tt, "Description")
	tt.Type("Reviews changes")
	clickField(t, tt, "System prompt")
	tt.Type("Inspect first.")
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("Save is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "POST", agentsPath()) > before
	}, "the create")
}
