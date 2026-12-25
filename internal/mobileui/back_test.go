package mobileui

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/richtext"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// These tests protect mobile navigation on MyGo's ui.Router: pages slide on
// push and slide back on pop, bottom tab roots cross-fade and sit at history
// index 0 (so Android's back at a tab root is left to the system), sheets and
// menus take back before the page stack, and non-dismissible asks stay up.

// Android's surface.back() tries Escape first and only sends KeyBack when
// Escape was not taken (it never sends both on one press). pressOverlayEscape
// models the press where an overlay's Escape shortcut takes the key;
// pressSystemBack models the press with no Escape handler, where KeyBack
// reaches ui.Router. Both advance past the 250ms route slide.
func pressOverlayEscape(tt *ui.Tester) {
	tt.Key(0, ui.KeyEscape)
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	overlaySettle(tt)
}

func pressSystemBack(tt *ui.Tester) {
	tt.Key(0, ui.KeyBack)
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	overlaySettle(tt)
}

func openThreeLevelSessionStack(h *mobileHarness) {
	h.openWorkspacesPage()
	h.m.pushRoute(route{kind: routeSessions, workspace: clientcore.ParseID(wireWorkspace)})
	h.m.selectSession(wireWorkspace, wireSession)
	h.tt.Advance(300 * time.Millisecond)
	h.tt.Frame()
}

func TestMobileRouterPushSlidesInFromRight(t *testing.T) {
	t.Parallel()
	h := newMobileHarness(t)
	tt := h.tt
	h.openWorkspacesPage()
	tt.Advance(300 * time.Millisecond)
	tt.Frame()

	// Push the session list on the router and catch the slide mid-way.
	h.m.pushRoute(route{kind: routeSessions, workspace: clientcore.ParseID(wireWorkspace)})
	tt.Frame()
	tt.Advance(40 * time.Millisecond)
	tt.Frame()
	mid, ok := tt.AccessByRole(ui.RoleButton, "Back")
	if !ok {
		t.Fatal("session list Back button missing during slide-in")
	}
	if mid.Bounds.X < 40 {
		t.Fatalf("mid-slide Back button X = %.1f, want offset from the right (>40), not cut instantly", mid.Bounds.X)
	}

	tt.Advance(400 * time.Millisecond)
	tt.Frame()
	settled, ok := tt.AccessByRole(ui.RoleButton, "Back")
	if !ok {
		t.Fatal("session list Back button missing after slide settled")
	}
	if settled.Bounds.X > 40 {
		t.Fatalf("settled Back button X = %.1f, want resting margin (<40)", settled.Bounds.X)
	}
	if !h.m.sessionsRouter.CanGoBack() {
		t.Fatal("ui.Router should have somewhere to go back to after push")
	}
}

func TestMobileRouterTabSwitchKeepsPerTabStacksAndRootsClean(t *testing.T) {
	t.Parallel()
	h := newMobileHarness(t)
	tt := h.tt
	openThreeLevelSessionStack(h)
	sessionLoc := h.m.sessionsRouter.Location()

	// Switching to Settings keeps the Sessions stack intact in its own router,
	// while Settings shows its root and has CanGoBack=false.
	h.m.setTab(2)
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if h.m.settingsRouter.Path() != settingsRootPath || h.m.activeTab() != 2 {
		t.Fatalf("tab switch path=%q tab=%d, want /settings tab=2", h.m.settingsRouter.Path(), h.m.activeTab())
	}
	if h.m.settingsRouter.CanGoBack() {
		t.Fatal("Settings tab root must have CanGoBack=false so system back backgrounds the app")
	}
	if h.m.sessionsRouter.Location() != sessionLoc {
		t.Fatalf("Sessions router stack was disturbed by tab switch: %q -> %q", sessionLoc, h.m.sessionsRouter.Location())
	}

	// KeyBack on the Settings root is not registered by Settings router (and
	// Sessions router is not even rendered), so it leaves Settings in place.
	tt.Key(0, ui.KeyBack)
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	if h.m.activeTab() != 2 || h.m.settingsRouter.Path() != settingsRootPath {
		t.Fatalf("KeyBack on settings root moved to tab=%d path=%q", h.m.activeTab(), h.m.settingsRouter.Path())
	}

	// Switching back to Sessions tab returns to the same open session page.
	h.m.setTab(0)
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if h.m.activeTab() != 0 || h.m.topRoute().kind != routeSessionPage {
		t.Fatalf("returning to Sessions tab lost its stack: tab=%d top=%+v", h.m.activeTab(), h.m.topRoute())
	}
}

func TestMobileSystemBackPopsSessionStackOneStepAtATime(t *testing.T) {
	t.Parallel()
	h := newMobileHarness(t)
	tt := h.tt
	openThreeLevelSessionStack(h)

	pressSystemBack(tt)
	top := h.m.topRoute()
	if top.kind != routeSessions {
		t.Fatalf("after first back top route = %+v, want routeSessions (one step)", top)
	}
	if h.m.activeSessionID != "" {
		t.Errorf("activeSessionID after popping session = %q, want empty", h.m.activeSessionID)
	}
	if _, ok := tt.AccessByRole(ui.RoleTextField, "Filter sessions"); !ok {
		t.Errorf("session list filter missing after popping to session list: %q", tt.Texts())
	}

	pressSystemBack(tt)
	top = h.m.topRoute()
	if top.kind != routeWorkspaces {
		t.Fatalf("after second back top route = %+v, want routeWorkspaces", top)
	}
	if _, ok := tt.AccessByRole(ui.RoleMenuButton, "More"); !ok {
		t.Fatalf("workspace root More button missing after popping to root: %q", tt.Texts())
	}
	if !h.m.tabBarVisible() {
		t.Error("bottom tab bar should be visible again at the workspaces root")
	}
	state := h.m.saveState.State()
	if string(state.Workspace) != "" || string(state.Session) != "" {
		t.Errorf("saved navigation at root kept workspace=%q session=%q", state.Workspace, state.Session)
	}
	if h.m.sessionsRouter.CanGoBack() {
		t.Error("router CanGoBack should be false at sessions root")
	}
	pressSystemBack(tt)
	if h.m.topRoute().kind != routeWorkspaces {
		t.Fatal("root system back popped below workspaces root")
	}
}

func TestMobileSystemBackDraftPageStashesAndPops(t *testing.T) {
	t.Parallel()
	h := newMobileHarness(t)
	tt := h.tt
	h.openWorkspacesPage()
	h.m.pushRoute(route{kind: routeSessions, workspace: clientcore.ParseID(wireWorkspace)})
	tt.Advance(300 * time.Millisecond)
	h.m.openDraft(wireWorkspace)
	h.m.composer.doc.SetText(richtext.NewText("unsent draft words"))
	tt.Advance(300 * time.Millisecond)
	tt.Frame()

	pressSystemBack(tt)
	if top := h.m.topRoute(); top.kind != routeSessions {
		t.Fatalf("back from draft top = %+v, want routeSessions", top)
	}
	h.m.mu.Lock()
	_, stashed := h.m.drafts[wireWorkspace]
	h.m.mu.Unlock()
	if !stashed {
		t.Error("draft text was not stashed when system back left the draft page")
	}
}

func TestMobileSystemBackClosesSheetsAndMenusBeforePoppingPages(t *testing.T) {
	t.Parallel()

	t.Run("row action sheet on session page closes first", func(t *testing.T) {
		h := newMobileHarness(t)
		tt := h.tt
		openThreeLevelSessionStack(h)

		h.m.openRowMenu(wireSession)
		tt.Frame()
		overlaySettle(tt)
		if _, ok := tt.AccessByRole(ui.RoleDialog, ""); !ok {
			t.Fatal("row action sheet did not open as a dialog")
		}

		pressOverlayEscape(tt)
		if h.m.actionSheetOpen {
			t.Fatal("system back did not close the open row action sheet")
		}
		if top := h.m.topRoute(); top.kind != routeSessionPage {
			t.Fatalf("closing the sheet also popped the page behind it: %+v", top)
		}

		pressSystemBack(tt)
		if top := h.m.topRoute(); top.kind != routeSessions {
			t.Fatalf("second system back after sheet close = (%v), want routeSessions", top)
		}
	})

	t.Run("More popover menu on root consumes back without touching stack", func(t *testing.T) {
		h := newMobileHarness(t)
		tt := h.tt
		h.openWorkspacesPage()

		tapTouchControl(t, tt, "More")
		if _, ok := tt.AccessByRole(ui.RoleMenuItem, "Scan"); !ok {
			t.Fatal("More menu did not open")
		}

		pressOverlayEscape(tt)
		if _, ok := tt.AccessByRole(ui.RoleMenuItem, "Scan"); ok {
			t.Fatal("system back did not close the More popover menu")
		}
		if top := h.m.topRoute(); top.kind != routeWorkspaces {
			t.Fatalf("More menu dismissal changed route to %+v", top)
		}
		if h.m.sessionsRouter.CanGoBack() {
			t.Fatal("More menu dismissal left CanGoBack true at root")
		}
	})
}

func TestMobileSystemBackSettingsHierarchy(t *testing.T) {
	t.Parallel()
	h := newMobileHarness(t)
	tt := h.tt

	h.m.setTab(2)
	tt.Advance(300 * time.Millisecond)
	tt.Frame()

	forms := []struct {
		category string
		open     func(m *Mobile)
		closed   func(m *Mobile) bool
	}{
		{category: "agents", open: func(m *Mobile) { m.openAgentForm("") }, closed: func(m *Mobile) bool { return !m.agentFormOpen }},
		{category: "skills", open: func(m *Mobile) { m.openSkillForm() }, closed: func(m *Mobile) bool { return !m.skillFormOpen }},
		{category: "commands", open: func(m *Mobile) { m.openCommandForm("") }, closed: func(m *Mobile) bool { return !m.commandFormOpen }},
		{
			category: "mcp",
			open:     func(m *Mobile) { m.openMCPForm(wireWorkspace, "existing-server") },
			closed:   func(m *Mobile) bool { return !m.mcpFormOpen && m.mcpFormEdit == "" },
		},
	}

	for _, tc := range forms {
		t.Run(tc.category, func(t *testing.T) {
			h.m.openSettingsCategory(tc.category)
			tt.Advance(300 * time.Millisecond)
			tt.Frame()
			tc.open(h.m)
			tt.Frame()
			switch tc.category {
			case "agents":
				if !h.m.agentFormOpen {
					t.Fatalf("agent form flag not open on %s", h.m.settingsRouter.Path())
				}
			case "skills":
				if !h.m.skillFormOpen {
					t.Fatalf("skill form flag not open on %s", h.m.settingsRouter.Path())
				}
			case "commands":
				if !h.m.commandFormOpen {
					t.Fatalf("command form flag not open on %s", h.m.settingsRouter.Path())
				}
			case "mcp":
				if !h.m.mcpFormOpen {
					t.Fatalf("MCP form flag not open on %s", h.m.settingsRouterPath())
				}
			}
			if !h.m.settingsRouter.CanGoBack() || h.m.topSettingsCategory() != tc.category {
				t.Fatalf("form push missing history for %s: path=%q canBack=%v", tc.category, h.m.settingsRouter.Path(), h.m.settingsRouter.CanGoBack())
			}
			if _, ok := tt.AccessByRole(ui.RoleButton, "Back"); !ok {
				t.Fatalf("%s inner form page does not show its Back bar", tc.category)
			}
			tt.Advance(300 * time.Millisecond)
			tt.Frame()

			tt.Key(0, ui.KeyBack)
			tt.Advance(300 * time.Millisecond)
			tt.Frame()
			overlaySettle(tt)
			if !tc.closed(h.m) {
				t.Fatalf("first KeyBack did not close %s inner form (path=%q)", tc.category, h.m.settingsRouter.Path())
			}
			if top := h.m.topSettingsCategory(); top != tc.category {
				t.Fatalf("closing %s inner form also popped category to %q", tc.category, top)
			}

			tt.Key(0, ui.KeyBack)
			tt.Advance(300 * time.Millisecond)
			tt.Frame()
			overlaySettle(tt)
			if top := h.m.topSettingsCategory(); top != "" {
				t.Fatalf("second KeyBack from %s did not return to settings list (top=%q, path=%q)", tc.category, top, h.m.settingsRouter.Path())
			}
			if h.m.activeTab() != 2 {
				t.Fatalf("settings back switched bottom tab to %d", h.m.activeTab())
			}
			if _, ok := tt.AccessByRole(ui.RoleButton, "Back"); ok {
				t.Errorf("settings list still shows a Back button after returning to root")
			}
		})
	}
}

func TestMobileSystemBackProviderDetailMatchesArrowAndDiscardFlow(t *testing.T) {
	t.Parallel()
	h := newMobileHarness(t)
	tt := h.tt

	h.m.setTab(2)
	tt.Advance(300 * time.Millisecond)
	h.m.openSettingsCategory("providers")
	tt.Advance(300 * time.Millisecond)
	tt.Frame()

	h.m.selectProvider(h.server, "openai")
	tt.Frame()
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	pressSystemBack(tt)
	if got := h.m.providerOpenID; got != "" {
		t.Fatalf("back on clean provider detail kept open id %q", got)
	}
	if top := h.m.topSettingsCategory(); top != "providers" {
		t.Fatalf("clean provider detail back popped category to %q", top)
	}

	h.m.requestProviderDraft(h.server)
	tt.Frame()
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	if h.m.settingsRouterPath() != providerNewRoutePath || !h.m.providerCreating {
		t.Fatalf("provider create draft did not open on route: path=%q creating=%v", h.m.settingsRouterPath(), h.m.providerCreating)
	}
	pressSystemBack(tt)
	if h.m.providerCreating || h.m.providerOpenID != "" {
		t.Fatalf("system back left provider create draft flags set: creating=%v open=%q", h.m.providerCreating, h.m.providerOpenID)
	}
	if top := h.m.topSettingsCategory(); top != "providers" {
		t.Fatalf("provider draft back left providers category: %q", top)
	}
}

func TestMobileSystemBackClosesModalDialogsLackingEscapeWiring(t *testing.T) {
	t.Parallel()

	t.Run("MCP resources dialog closes without popping session page", func(t *testing.T) {
		h := newMobileHarness(t)
		tt := h.tt
		openThreeLevelSessionStack(h)

		h.m.mu.Lock()
		h.m.mcpResourcesName = "res://guide"
		h.m.mu.Unlock()
		tt.Frame()
		if _, ok := tt.AccessByRole(ui.RoleAlertDialog, ""); !ok {
			t.Fatal("MCP resources dialog did not open")
		}

		pressOverlayEscape(tt)
		h.m.mu.Lock()
		name := h.m.mcpResourcesName
		h.m.mu.Unlock()
		if name != "" {
			t.Fatalf("system back did not close MCP resources dialog (name=%q)", name)
		}
		if top := h.m.topRoute(); top.kind != routeSessionPage {
			t.Fatalf("closing MCP resources dialog popped page behind it: %+v", top)
		}
	})

	t.Run("server remove confirm card cancels via system back", func(t *testing.T) {
		h := newMobileHarness(t)
		tt := h.tt
		h.openWorkspacesPage()
		h.m.setTab(2)
		h.m.mu.Lock()
		h.m.removeServerOpen = true
		h.m.removeServerID = "wire"
		h.m.mu.Unlock()
		tt.Frame()
		if _, ok := tt.AccessByRole(ui.RoleAlertDialog, ""); !ok {
			t.Fatal("remove server confirm dialog did not open")
		}

		pressOverlayEscape(tt)
		if h.m.removeServerOpen {
			t.Fatal("system back left remove server confirm card open")
		}
		if _, err := h.m.core.Server("wire"); err != nil {
			t.Fatalf("dismissing confirm card removed the server: %v", err)
		}
	})
}

func TestMobileSystemBackDismissesSlashPanelBeforePoppingPage(t *testing.T) {
	t.Parallel()
	h := newMobileHarness(t)
	tt := h.tt
	openThreeLevelSessionStack(h)

	h.m.composer.doc.SetText(richtext.NewText("/"))
	tt.Frame()
	if !h.m.composer.slashActive() {
		t.Fatal("slash panel did not open for '/' draft")
	}

	pressOverlayEscape(tt)
	if h.m.composer.slashActive() {
		t.Fatal("system back left the slash panel open")
	}
	if top := h.m.topRoute(); top.kind != routeSessionPage {
		t.Fatalf("dismissing slash panel popped page: %+v", top)
	}

	pressSystemBack(tt)
	if top := h.m.topRoute(); top.kind != routeSessions {
		t.Fatalf("next back after slash dismissal = %+v, want routeSessions", top)
	}
}

func TestMobileSystemBackNeverDismissesPendingAskSheetOrPopsBehindIt(t *testing.T) {
	t.Parallel()
	h := newMobileHarnessSync(t, wireSessionSync(), wirePermission())
	tt := h.tt
	for i := 0; i < 200; i++ {
		tt.Frame()
		h.m.mu.Lock()
		open := h.m.sheetAsk != "" && h.m.sheetOpen != nil && *h.m.sheetOpen
		h.m.mu.Unlock()
		if open {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.m.mu.Lock()
	askBefore := h.m.sheetAsk
	sheetOpenBefore := h.m.sheetOpen != nil && *h.m.sheetOpen
	h.m.mu.Unlock()
	if askBefore == "" || !sheetOpenBefore {
		t.Fatalf("approval sheet never opened (sheetAsk=%q open=%v)", askBefore, sheetOpenBefore)
	}
	pathBefore := h.m.sessionsRouter.Path()

	pressSystemBack(tt)

	h.m.mu.Lock()
	askAfter := h.m.sheetAsk
	sheetOpenAfter := h.m.sheetOpen != nil && *h.m.sheetOpen
	h.m.mu.Unlock()
	if askAfter != askBefore || !sheetOpenAfter {
		t.Fatalf("system back dismissed non-dismissible approval sheet: ask %q->%q open %v->%v",
			askBefore, askAfter, sheetOpenBefore, sheetOpenAfter)
	}
	if pathAfter := h.m.sessionsRouter.Path(); pathAfter != pathBefore {
		t.Fatalf("system back on non-dismissible ask changed route: %q -> %q", pathBefore, pathAfter)
	}

	pressSystemBack(tt)
	h.m.mu.Lock()
	askAfterKeyBack := h.m.sheetAsk
	sheetOpenAfterKeyBack := h.m.sheetOpen != nil && *h.m.sheetOpen
	h.m.mu.Unlock()
	if askAfterKeyBack != askBefore || !sheetOpenAfterKeyBack || h.m.sessionsRouter.Path() != pathBefore {
		t.Fatal("KeyBack while non-dismissible ask modal is up touched the sheet or route")
	}
}

func TestMobileBottomTabSwitchCrossfadesBetweenTabPages(t *testing.T) {
	t.Parallel()
	h := newMobileHarness(t)
	tt := h.tt
	h.openWorkspacesPage()
	tt.Advance(300 * time.Millisecond)
	tt.Frame()

	// Switching Sessions -> Settings runs a 150ms ElementTransition fade in
	// which the outgoing tab remains as a non-inert paint copy (in rt.labels)
	// while the incoming tab paints: mid-fade both tabs' text render, and once
	// past 150ms only Settings remains.
	h.m.setTab(2)
	tt.Frame()
	tt.Advance(50 * time.Millisecond)
	tt.Frame()
	textsMid := tt.Texts()
	joinedMid := ""
	for _, s := range textsMid {
		joinedMid += s + "\n"
	}
	// During crossfade the incoming Settings heading is on screen.
	if !strings.Contains(joinedMid, "Settings") {
		t.Fatalf("Settings tab content not rendered during tab crossfade: %q", tt.Texts())
	}

	tt.Advance(400 * time.Millisecond)
	tt.Frame()
	if h.m.activeTab() != 2 {
		t.Fatalf("active tab after settle = %d, want Settings (2)", h.m.activeTab())
	}
	if _, ok := tt.AccessByRole(ui.RoleMenuButton, "More"); ok {
		t.Fatal("Sessions More button still accessible on settled Settings tab")
	}
}
