package mobileui

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// mobileAgentsGroupsWireJSON mirrors the server's AgentDefinition output:
// explicit modes, effectiveTools/allTools/toolAccess summaries, `all` config
// agent appearing in both groups, and an explicit empty allowlist archived row.
func mobileAgentsGroupsWireJSON() string {
	full := []string{"CronCreate", "CronDelete", "CronList", "CronUpdate", "edit", "glob", "grep", "patch", "question", "read", "shell", "skill", "subagent", "todo", "write"}
	generalTools := make([]string, 0, len(full)-2)
	for _, name := range full {
		if name != "question" && name != "subagent" {
			generalTools = append(generalTools, name)
		}
	}
	builtin := func(id, name, mode string, eff []string, all bool) map[string]any {
		return map[string]any{
			"id": id, "name": name, "mode": mode, "description": name + " description", "prompt": id + " prompt",
			"builtin": true, "scope": "global", "source": "builtin", "enabled": true,
			"effectiveTools": eff, "allTools": all, "toolAccess": map[string]string{"read": "allow"},
		}
	}
	items := []map[string]any{
		builtin("build", "Build", "primary", full, true),
		builtin("plan", "Plan", "primary", full, true),
		builtin("general", "General", "subagent", generalTools, false),
		builtin("explore", "Explore", "subagent", []string{"glob", "grep", "read"}, false),
		{
			"id": "reviewer", "name": "reviewer", "mode": "subagent", "description": "Reviews changes", "prompt": "Review.",
			"tools": []string{"read", "edit"}, "effectiveTools": []string{"edit", "read"}, "allTools": false,
			"toolAccess": map[string]string{"edit": "allow", "read": "allow"},
			"builtin":    false, "scope": "global", "source": "file", "path": "/agents/reviewer.md", "enabled": true,
		},
		{
			"id": "solo", "name": "solo", "mode": "all", "description": "Dual mode agent", "prompt": "Work.",
			"effectiveTools": full, "allTools": true, "toolAccess": map[string]string{"read": "allow"},
			"builtin": false, "scope": "global", "source": "config", "enabled": true,
		},
	}
	data, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		panic(err)
	}
	return string(data)
}

func mobileExactTextPresent(tt *ui.Tester, want string) bool {
	for _, text := range tt.Texts() {
		if text == want {
			return true
		}
	}
	return false
}

func openMobileAgentsGroupsPage(t *testing.T, h *mobileHarness) *ui.Tester {
	t.Helper()
	path := "/api/v1/workspaces/" + wireWorkspace + "/agents"
	h.fake.setRoute(http.MethodGet, path, http.StatusOK, mobileAgentsGroupsWireJSON())
	tt := openSettingsList(t, h)
	if err := tt.Click("Agents"); err != nil {
		t.Fatalf("open mobile Agents settings: %v", err)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("Primary agents") && tt.HasText("Subagents")
	}, "mobile agents usage groups")
	return tt
}

// openAuditMobileAgentsPage returns a fresh tall tester over the loaded mobile
// Agents page so the whole listing is on screen (no scroll clip slices a
// control on any platform font); `expandExplore` opens Explore's disclosure.
func openAuditMobileAgentsPage(t *testing.T, height int, expandExplore bool) *ui.Tester {
	t.Helper()
	h := newMobileHarness(t)
	openMobileAgentsGroupsPage(t, h)
	tt := ui.NewTester(h.m.view, 390, height)
	tt.Frame()
	auditSettle(tt, auditMotionPrefs)
	if expandExplore {
		label := "Tools for Explore (Subagents): 3 tools"
		info, ok := tt.AccessByRole(ui.RoleDisclosure, label)
		if !ok || info.Bounds.W <= 0 || info.Bounds.H <= 0 {
			t.Fatalf("audit fixture explore disclosure missing: ok=%v bounds=%+v", ok, info.Bounds)
		}
		tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
		tt.Frame()
		auditSettle(tt, auditMotionPrefs)
	}
	return tt
}

// TestMobileAgentsGroupsAndTouchDisclosure proves mobile groups primary vs
// subagent by mode (all in both), shows source badges and effective tool
// counts, gives every tools disclosure a >=44pt touch target with a unique
// accessible name, and expands/collapses Explore's 3-tool list on tap.
func TestMobileAgentsGroupsAndTouchDisclosure(t *testing.T) {
	h := newMobileHarness(t)
	tt := openMobileAgentsGroupsPage(t, h)
	tt.Advance(300 * time.Millisecond)
	tt.Frame()

	for _, want := range []string{
		"Primary agents", "Subagents", "Built-in", "User", "from config", "All tools",
	} {
		if !mobileExactTextPresent(tt, want) {
			t.Errorf("missing text %q on mobile agents page", want)
		}
	}
	for _, badge := range []string{"13 tools", "3 tools", "2 tools"} {
		if !mobileExactTextPresent(tt, badge) {
			t.Errorf("missing exact tool count badge %q", badge)
		}
	}
	if mobileExactTextPresent(tt, "grep") {
		t.Fatalf("collapsed mobile rows must not build tool lists")
	}

	// All tool disclosures have unique accessible names; touch height is
	// asserted on triggers that are not clipped by the scroll viewport edge
	// (a partially visible row's AccessInfo.Bounds is its clipped rect).
	seen := map[string]bool{}
	for _, info := range tt.AccessAll() {
		if info.Role != ui.RoleDisclosure {
			continue
		}
		if seen[info.Name] {
			t.Errorf("duplicate disclosure accessible name %q", info.Name)
		}
		seen[info.Name] = true
	}
	if len(seen) != 7 {
		t.Fatalf("disclosures total = %d, want 7 row instances", len(seen))
	}
	topBuild, ok := tt.AccessByRole(ui.RoleDisclosure, "Tools for Build (Primary agents): All tools")
	if !ok || topBuild.Bounds.H < 43.5 || topBuild.Bounds.H > 44.5 {
		t.Fatalf("unclipped mobile Build tools disclosure height = %+v, want 44pt touch target", topBuild.Bounds)
	}

	// Explore is further down; wheel until its disclosure is fully onscreen,
	// then tap it and verify the expanded/collapsed states and 3 tools.
	exploreLabel := "Tools for Explore (Subagents): 3 tools"
	scrolled := false
	for i := 0; i < 20; i++ {
		if info, ok := tt.AccessByRole(ui.RoleDisclosure, exploreLabel); ok &&
			!info.Offscreen && info.Bounds.H >= 44 && info.Bounds.Y >= 0 {
			tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
			tt.Frame()
			scrolled = true
			break
		}
		tt.Scroll(200, 600, 0, 280)
		tt.Frame()
	}
	if !scrolled {
		t.Fatal("Explore tools disclosure never scrolled into view")
	}
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	info, ok := tt.AccessByRole(ui.RoleDisclosure, exploreLabel)
	if !ok || !info.Expanded || !mobileExactTextPresent(tt, "grep") {
		t.Fatalf("expanded Explore disclosure state wrong: open=%v hasGrep=%v", info.Expanded, mobileExactTextPresent(tt, "grep"))
	}

	// Tap again to collapse.
	for i := 0; i < 10; i++ {
		info, ok = tt.AccessByRole(ui.RoleDisclosure, exploreLabel)
		if ok && !info.Offscreen && info.Bounds.H >= 44 {
			break
		}
		tt.Scroll(200, 600, 0, 200)
		tt.Frame()
	}
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	tt.Frame()
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	info, ok = tt.AccessByRole(ui.RoleDisclosure, exploreLabel)
	if !ok || info.Expanded || mobileExactTextPresent(tt, "grep") {
		t.Fatalf("collapsed Explore disclosure state wrong: open=%v stillHasGrep=%v", info.Expanded, mobileExactTextPresent(tt, "grep"))
	}
}
