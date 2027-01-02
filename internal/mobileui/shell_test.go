package mobileui

import (
	"context"
	"math"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

// The phone shell renders the platform bottom bar and the Sessions
// router's workspace list; each project row shows its single-line name and
// its running sessions, without the project path or a trailing more button.
func TestPhoneShellWorkspaces(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()
	tt := h.tt

	for _, want := range []string{
		"Sessions", "Settings", "Projects",
		"Workspace repo", "1 running",
	} {
		if !tt.HasText(want) {
			t.Errorf("the workspaces page is missing %q: %q", want, tt.Texts())
		}
	}
	if tt.HasText("/repo") {
		t.Errorf("the project row still shows its path: %q", tt.Texts())
	}
	// Home bar trailing action is only the More menu trigger: Switch server
	// and Add project live inside its menu, not as standalone bar icons.
	for _, label := range []string{"Switch server", "Add project"} {
		if btn, ok := tt.AccessByRole(ui.RoleButton, label); ok {
			t.Errorf("home bar still shows standalone %q button: %+v", label, btn.Bounds)
		}
	}
	if btn, ok := tt.AccessByRole(ui.RoleMenuButton, "More"); !ok || btn.Bounds.W < 44 || btn.Bounds.H < 44 {
		t.Errorf("home bar More menu trigger missing or under 44pt: %+v ok=%v", btn, ok)
	}
	// Tasks leads the list above the Projects section.
	tasksRow, ok := tt.Access("Tasks")
	if !ok {
		t.Fatalf("the Tasks row is missing: %q", tt.Texts())
	}
	projectsHeader, ok := tt.Access("Projects")
	if !ok {
		t.Fatalf("the Projects header is missing: %q", tt.Texts())
	}
	if tasksRow.Bounds.Y >= projectsHeader.Bounds.Y {
		t.Errorf("Tasks row %+v is not above the Projects section %+v", tasksRow.Bounds, projectsHeader.Bounds)
	}

	// The platform bar sits at the window's bottom, full width.
	bar, ok := tt.AccessByRole(ui.RoleTabList, "")
	if !ok {
		t.Fatalf("the tab bar did not render")
	}
	if int(bar.Bounds.Y)+int(bar.Bounds.H) < 844-70 {
		t.Errorf("the tab bar is not at the bottom: %+v", bar.Bounds)
	}
}

// chooseHomeMoreAction opens the workspaces page's trailing More menu and
// taps the menu item with the given accessible label.
func chooseHomeMoreAction(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	tapTouchControl(t, tt, "More")
	item, ok := tt.AccessByRole(ui.RoleMenuItem, label)
	if !ok {
		t.Fatalf("home More menu lacks menu item %q: texts=%q", label, tt.Texts())
	}
	tt.ClickAt(item.Bounds.X+item.Bounds.W/2, item.Bounds.Y+item.Bounds.H/2)
	tt.Frame()
}

// menuItemNamesTopToBottom lists the open drawn menu's item labels in
// vertical order.
func menuItemNamesTopToBottom(tt *ui.Tester) []string {
	var items []ui.AccessInfo
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleMenuItem && info.Bounds.W > 0 {
			items = append(items, info)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Bounds.Y < items[j].Bounds.Y })
	names := make([]string, len(items))
	for i, info := range items {
		names[i] = info.Name
	}
	return names
}

// The home More menu owns Switch server and Add project only while a server
// is attached (followed by Scan), and only Scan while unconnected. The
// unconnected prompt centers horizontally and vertically in the content
// region between the top bar and the bottom tab bar.
func TestMobileHomeMoreMenuContentsAndUnconnectedCentering(t *testing.T) {
	t.Run("connected menu lists Switch server, Add project, Scan and actions work", func(t *testing.T) {
		h := newMobileHarness(t)
		h.openWorkspacesPage()
		tt := h.tt

		tapTouchControl(t, tt, "More")
		got := menuItemNamesTopToBottom(tt)
		want := []string{"Switch server", "Add project", "Scan"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("connected More menu items = %q, want %q", got, want)
		}
		tt.Key(0, ui.KeyEscape)
		overlaySettle(tt)
		if _, ok := tt.AccessByRole(ui.RoleMenuItem, "Scan"); ok {
			t.Fatal("Escape did not close home More menu")
		}

		chooseHomeMoreAction(t, tt, "Switch server")
		if _, ok := tt.AccessByRole(ui.RoleDialog, "Server switcher"); !ok {
			t.Fatalf("menu Switch server did not open switcher sheet: %q", tt.Texts())
		}
		tt.Key(0, ui.KeyEscape)
		overlaySettle(tt)

		chooseHomeMoreAction(t, tt, "Add project")
		if _, ok := tt.AccessByRole(ui.RoleDialog, "Create project"); !ok {
			t.Fatalf("menu Add project did not open create-project editor sheet: %q", tt.Texts())
		}
		tt.Key(0, ui.KeyEscape)
		overlaySettle(tt)
	})

	for _, tc := range []struct {
		name  string
		w     float32
		prefs bool
	}{
		{name: "standard phone width", w: 390},
		{name: "narrow phone at 200% text", w: 320, prefs: true},
	} {
		t.Run("unconnected hides server actions and centers prompt: "+tc.name, func(t *testing.T) {
			h := newMobileHarness(t)
			tt := h.tt
			if tc.prefs {
				tt.SetPreferences(auditTextScalePrefs)
			}
			// Real removal path clears activeServerID and pops to workspaces.
			h.m.core.Detach("wire")
			h.m.finishRemoveServer("wire")
			if tc.w != 390 {
				tt.SetSize(int(tc.w), 844)
			}
			tt.Frame()
			auditSettle(tt, auditMotionPrefs)

			// Measure top bar geometry without and with a simulated status bar
			// and gesture-bar inset to also prove the root applies it once.
			more0, ok := tt.AccessByRole(ui.RoleMenuButton, "More")
			if !ok {
				t.Fatalf("More menu trigger missing while unconnected: %q", tt.Texts())
			}
			moreCenterY0 := more0.Bounds.Y + more0.Bounds.H/2

			for _, label := range []string{"Switch server", "Add project"} {
				if _, ok := tt.AccessByRole(ui.RoleButton, label); ok {
					t.Errorf("unconnected bar still shows %q button", label)
				}
			}
			tapTouchControl(t, tt, "More")
			if got := menuItemNamesTopToBottom(tt); !reflect.DeepEqual(got, []string{"Scan"}) {
				t.Fatalf("unconnected More menu items = %q, want only [Scan]", got)
			}
			tt.Key(0, ui.KeyEscape)
			overlaySettle(tt)

			const topInset = 46.15
			const bottomInset = 20.0
			tt.SetInsets(topInset, 0, bottomInset, 0)
			more1, ok := tt.AccessByRole(ui.RoleMenuButton, "More")
			if !ok {
				t.Fatal("More missing after SetInsets")
			}
			moreCenterY1 := more1.Bounds.Y + more1.Bounds.H/2
			if math.Abs(float64(moreCenterY1-(moreCenterY0+topInset))) > 0.5 {
				t.Errorf("More center Y moved by %.2f with %.2f top inset, want single root inset (not doubled)",
					moreCenterY1-moreCenterY0, topInset)
			}

			tabBar, ok := tt.AccessByRole(ui.RoleTabList, "")
			if !ok {
				t.Fatal("bottom tab bar missing")
			}
			textRect, ok := tt.Find("No server attached")
			if !ok {
				t.Fatalf("No server attached text rect missing: %q", tt.Texts())
			}
			// Top bar bottom = (More center Y + half bar height above More):
			// More is centered in the top bar row, whose height is
			// 2*(MoreCenterY - barTop) below the bar's top edge; barTop equals
			// the single root top inset (verified above).
			barHeight := moreCenterY0 * 2
			contentTop := float32(topInset) + barHeight
			contentBottom := tabBar.Bounds.Y
			wantCX := tc.w / 2
			wantCY := (contentTop + contentBottom) / 2
			gotCX := textRect.X + textRect.W/2
			gotCY := textRect.Y + textRect.H/2
			if math.Abs(float64(gotCX-wantCX)) > 1 {
				t.Errorf("no-server text center X = %.2f, want content center %.2f (rect=%+v)", gotCX, wantCX, textRect)
			}
			if math.Abs(float64(gotCY-wantCY)) > 2 {
				t.Errorf("no-server text center Y = %.2f, want content center %.2f (contentTop=%.2f tabTop=%.2f rect=%+v)",
					gotCY, wantCY, contentTop, contentBottom, textRect)
			}
			if textRect.X < 8 || textRect.X+textRect.W > tc.w-8 {
				t.Errorf("no-server text touches screen edges: rect=%+v width=%.0f", textRect, tc.w)
			}
		})
	}
}

// A project row carries no trailing more button: a tap opens its sessions,
// while a long-press opens the app's bottom action sheet — never the native
// pop-up menu, whose choice does not reach ui.Menu on Android — and Manage
// opens the workspace sheet without navigating into the project.
func TestMobileWorkspaceRowLongPressOpensManageMenu(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()
	h.fake.setRoute("GET", "/api/v1/workspaces/"+wireWorkspace+"/overview", 200,
		`{"workspace":{"id":"`+wireWorkspace+`","root":"/repo","name":"repo","revision":1,"created":6},"sessions":1,"activeExecutions":0,"jobs":0,"ptys":0,"worktrees":0}`)
	h.tt.Frame()

	if _, ok := h.tt.Access("Manage workspace repo"); ok {
		t.Fatalf("the project row still shows a trailing Manage button")
	}
	row, ok := h.tt.Access("Workspace repo")
	if !ok {
		t.Fatalf("project row missing: %q", h.tt.Texts())
	}
	cx, cy := row.Bounds.X+row.Bounds.W/2, row.Bounds.Y+row.Bounds.H/2
	h.tt.FingerDown(cx, cy)
	h.tt.Advance(600 * time.Millisecond)
	h.tt.Frame()
	h.tt.FingerUp(cx, cy)
	overlaySettle(h.tt)

	if menu := h.tt.Menu(); menu != nil {
		t.Fatalf("long-press opened the native context menu %q instead of the action sheet", menu)
	}
	for _, label := range []string{"Manage", "Edit project", "Copy project path", "Delete"} {
		if _, ok := h.tt.AccessByRole(ui.RoleButton, label); !ok {
			t.Fatalf("action sheet is missing %q: %q", label, h.tt.Texts())
		}
	}
	if h.m.topRoute().kind != routeWorkspaces {
		t.Fatalf("long-press navigated to route %v, want the workspace list", h.m.topRoute().kind)
	}
	if err := h.tt.Click("Manage"); err != nil {
		t.Fatalf("choose Manage: %v", err)
	}
	overlaySettle(h.tt)
	if !h.m.workspaceEditorOpen || h.m.workspaceMode != "overview" {
		t.Fatalf("workspace sheet = (%v, %q), want the overview sheet", h.m.workspaceEditorOpen, h.m.workspaceMode)
	}
}

// The badge mirrors session, list, and tab state: the focused session's
// pending ask shows above the composer, on its row, on the workspace card,
// and on the Sessions tab.
func TestBadgeMirrorsPendingState(t *testing.T) {
	h := newMobileHarnessSync(t, wireSessionSync(), wirePermission())
	h.openWorkspacesPage()
	tt := h.tt

	deadline := time.Now().Add(10 * time.Second)
	for {
		tt.Frame()
		if tt.HasText("Awaiting approval") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the pending badge never showed: %q", tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}

	// The workspace card mirrors the same count.
	if !tt.HasText("1 running") {
		t.Errorf("the workspace card lost the running count")
	}

	// The Sessions tab mirrors the app-wide count while the user is on the
	// Sessions tab: the dot is there, and the composer badge is the count's
	// source.
	server, err := h.m.Core().Server("wire")
	if err != nil {
		t.Fatalf("the fixture server vanished: %v", err)
	}
	counts := clientui.PendingBySession(server, h.m.Core())
	if counts[wireSession] != 1 {
		t.Fatalf("pending counts = %v, want one ask on the fixture session", counts)
	}
}

// A subagent child session's approval ask counts on its ROOT session's badge
// (the child itself has no session-list row to carry a badge). While the root
// is focused its merged projection supplies the count; once unfocused, the
// approval intent re-homed onto the root supplies it.
func TestBadgeCountsUnfocusedIntents(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()

	// wireSession2 in wireSummaries is the unfocused child of wireSession.
	askEvent := func(id, callID string) {
		h.fake.publish(wireTransientEnvelope("permission.asked", wireSession2,
			`{"request":{"id":"`+id+`","sessionID":"`+wireSession2+`",`+
				`"workspaceID":"`+wireWorkspace+`","toolCallID":"`+callID+`",`+
				`"tool":"bash","action":"bash","resources":[],"required":false,"reason":"rule","createdAt":11}}`))
	}
	askEvent("per_0192f3a1-7b1c-7d2e-8f3a-123456789abc", "call_0192f3a1-7b1c-7d2e-8f3a-123456789abc")

	awaitMobile(t, h.tt, func(*ui.Tester) bool {
		counts := clientui.PendingBySession(h.server, h.m.Core())
		return counts[wireSession] == 1 && counts[wireSession2] == 0
	}, "the subagent's ask counted on the focused root's badge, never on the child")

	// Unfocus the root too: now the ask's intent carries the count, and it
	// must still land on the root session rather than the hidden child.
	if err := h.server.SetFocus(nil); err != nil {
		t.Fatalf("SetFocus(nil): %v", err)
	}
	askEvent("per_0192f3a1-7b1c-7d2e-8f3a-123456789abd", "call_0192f3a1-7b1c-7d2e-8f3a-123456789abd")
	awaitMobile(t, h.tt, func(*ui.Tester) bool {
		counts := clientui.PendingBySession(h.server, h.m.Core())
		return counts[wireSession] == 1 && counts[wireSession2] == 0
	}, "the unfocused root's intent badge carries the subagent asks")
}

// The tablet shell switches at 900 DIP: rail, sidebar, content, and a
// collapsible right panel at the documented widths.
func TestTabletShellSwitchesAt900(t *testing.T) {
	h := newMobileHarness(t)
	tt := h.tt
	tt.SetSize(1100, 844)
	tt.Frame()

	rail, ok := tt.Access("Server rail")
	if !ok || int(rail.Bounds.W) != railWidth {
		t.Errorf("rail width = %v (%v), want %d", rail.Bounds.W, ok, railWidth)
	}
	sidebar, ok := tt.Access("Sessions sidebar")
	if !ok || int(sidebar.Bounds.W) != sidebarWidth {
		t.Errorf("sidebar width = %v (%v), want %d", sidebar.Bounds.W, ok, sidebarWidth)
	}
	// The right panel starts collapsed and opens to its documented width.
	if _, ok := tt.Access("Context panel"); ok {
		t.Errorf("the right panel started open")
	}
	if err := tt.Click("Toggle side pane"); err != nil {
		t.Fatalf("open the panel: %v", err)
	}
	tt.Frame()
	panel, ok := tt.Access("Context panel")
	if !ok || int(panel.Bounds.W) != rightPanelWidth {
		t.Errorf("panel width = %v (%v), want %d", panel.Bounds.W, ok, rightPanelWidth)
	}
	if err := tt.Click("Close panel"); err != nil {
		t.Fatalf("close the panel: %v", err)
	}
	tt.Frame()
	if _, ok := tt.Access("Context panel"); ok {
		t.Errorf("the panel did not collapse")
	}

	// Just under the switch width, the phone shell renders. The bottom bar
	// belongs to the root destinations, so the assertion starts from the
	// workspace list.
	tt.SetSize(899, 844)
	tt.Frame()
	if _, ok := tt.Access("Server rail"); ok {
		t.Errorf("the phone shell rendered the tablet rail at 899 DIP")
	}
	h.openWorkspacesPage()
	if _, ok := tt.AccessByRole(ui.RoleTabList, ""); !ok {
		t.Errorf("the phone shell lost its tab bar at 899 DIP")
	}
}

// The tabs: the approval card replaces the composer and its badge while a
// permission waits — the card is the pending indicator — and the Settings
// tab opens the settings page.
func TestTabSwitchAndBadge(t *testing.T) {
	h := newMobileHarnessSync(t, wireSessionSync(), wirePermission())
	tt := h.tt
	tt.Frame()

	deadline := time.Now().Add(10 * time.Second)
	for {
		tt.Frame()
		if tt.HasText("Confirm") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the approval card never showed: %q", tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if tt.HasText("1 approval pending") {
		t.Errorf("the composer badge shows beside the approval card: %q", tt.Texts())
	}

	// The Settings tab lives on the bottom bar, a root destination: the
	// session page hides it, so the switch starts from the workspace list.
	h.openWorkspacesPage()
	if err := tt.Click("Settings"); err != nil {
		t.Fatalf("switch to settings: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Settings") || !tt.HasText("About & Updates") {
		t.Fatalf("the settings page did not open: %q", tt.Texts())
	}
	if err := tt.Click("Sessions"); err != nil {
		t.Fatalf("switch back: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Projects") || !tt.HasText("Workspace repo") {
		t.Errorf("the sessions tab's root did not return after the round trip: %q", tt.Texts())
	}
}

// Save-state restores navigation only: server, workspace, session, and tab,
// never conversation.
func TestSaveStateRestoresNavigation(t *testing.T) {
	dir := t.TempDir()
	fake := newWireServer()
	fake.setSync(wireSession, wireSessionSync())
	fake.setSummaries(wireSummaries())

	m, err := NewMobile(MobileConfig{
		RegistryPath:  dir + "/registry.json",
		SaveStatePath: dir + "/savestate.json",
		Secrets:       newMemorySecrets(),
	})
	if err != nil {
		t.Fatalf("NewMobile: %v", err)
	}
	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	server, err := m.core.Attach("wire", clientkit.ConnectionConfig{
		Endpoint:      "http://artemis.invalid",
		Pin:           [32]byte{0x02},
		Tokens:        clientkit.StaticToken("test-token"),
		Transport:     clientkit.NewHandlerTransport(fake),
		ClientVersion: "0.1.0",
	})
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	if err := server.Connection().Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	awaitLive(t, server)
	m.selectServer("wire")
	m.selectSession(wireWorkspace, wireSession)
	awaitSession(t, server)
	m.setTab(2) // the user was last on Settings
	if state := decodeSaveState(t, readSaveState(t, dir+"/savestate.json")); state.Session != wireSession || state.Tab != "settings" {
		t.Fatalf("saved state = %+v, want the session and the settings tab", state)
	}

	// A fresh shell over the same files reopens there.
	m.Close()
	second, err := NewMobile(MobileConfig{
		RegistryPath:  dir + "/registry.json",
		SaveStatePath: dir + "/savestate.json",
		Secrets:       newMemorySecrets(),
	})
	if err != nil {
		t.Fatalf("NewMobile again: %v", err)
	}
	if err := second.Start(context.Background()); err != nil {
		t.Fatalf("Start again: %v", err)
	}
	defer second.Close()
	server2, err := second.core.Attach("wire", clientkit.ConnectionConfig{
		Endpoint:      "http://artemis.invalid",
		Pin:           [32]byte{0x02},
		Tokens:        clientkit.StaticToken("test-token"),
		Transport:     clientkit.NewHandlerTransport(fake),
		ClientVersion: "0.1.0",
	})
	if err != nil {
		t.Fatalf("Attach again: %v", err)
	}
	if err := server2.Connection().Connect(); err != nil {
		t.Fatalf("Connect again: %v", err)
	}
	awaitLive(t, server2)
	second.restoreNavigation()
	state := second.saveState.State()
	if state.Session != clientcore.ParseID(wireSession) || state.Tab != "settings" {
		t.Fatalf("restored state = %+v, want the saved session and tab", state)
	}
	second.mu.Lock()
	tab := second.tab
	active := second.activeSessionID
	second.mu.Unlock()
	if tab != 2 {
		t.Errorf("the restored tab = %d, want settings", tab)
	}
	if active != wireSession {
		t.Errorf("the restored session = %q, want the fixture session", active)
	}
}

// Switching servers from the tablet rail leaves the previous server's
// session behind in both the visible navigation and its save-state.
func TestServerSwitchClearsSession(t *testing.T) {
	h := newMobileHarness(t)
	other, err := h.m.Core().Attach("other", clientkit.ConnectionConfig{
		Endpoint:      "http://artemis.invalid",
		Pin:           [32]byte{0x03},
		Tokens:        clientkit.StaticToken("test-token"),
		Transport:     clientkit.NewHandlerTransport(newWireServer()),
		ClientVersion: "0.1.0",
	})
	if err != nil {
		t.Fatalf("attach the second server: %v", err)
	}
	_ = other
	h.m.setServerName("other", "Other")
	h.tt.SetSize(1100, 844)
	h.tt.Frame()
	if err := h.tt.Click("Server Other"); err != nil {
		t.Fatalf("switch server: %v", err)
	}
	h.m.mu.Lock()
	active := h.m.activeSessionID
	h.m.mu.Unlock()
	if active != "" {
		t.Errorf("the previous server's session stayed active: %q", active)
	}
	if state := h.m.saveState.State(); state.Server != "other" || state.Session != "" {
		t.Errorf("saved navigation = %+v, want the other server's workspace list", state)
	}
}

// Starting the shell marks the core foreground, so a focused session's ask
// updates its projection without producing a background attention intent.
func TestStartSuppressesFocusedAttention(t *testing.T) {
	sync := strings.Replace(wireSessionSync(), `"watermark": 100`, `"watermark": 0`, 1)
	h := newMobileHarnessSync(t, sync, "")
	h.fake.publish(wireEnvelope("permission.asked", wireSession,
		`{"request":{"id":"per_0192f3a0-7b1c-7d2e-8f3a-123456789abc","sessionID":"`+wireSession+`",`+
			`"workspaceID":"`+wireWorkspace+`","toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc",`+
			`"tool":"bash","action":"bash","resources":[],"required":false,"reason":"rule","createdAt":11}}`))
	deadline := time.Now().Add(10 * time.Second)
	for {
		proj, ok := h.server.Session(wireSession)
		if ok && len(proj.Permissions) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the focused ask never arrived")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if intents := h.m.Core().Attention(); len(intents) != 0 {
		t.Fatalf("a foreground focused ask produced intents: %v", intents)
	}
}

// Suspend closes the streams; resume reconnects and re-syncs the focused
// session with the gap fill.
func TestSuspendResume(t *testing.T) {
	h := newMobileHarness(t)
	tt := h.tt
	tt.Frame()

	h.m.Suspend()
	deadline := time.Now().Add(10 * time.Second)
	for h.server.State() != clientkit.StateSuspended {
		if time.Now().After(deadline) {
			t.Fatalf("after suspend the connection is %s, want suspended", h.server.State())
		}
		time.Sleep(5 * time.Millisecond)
	}

	// While suspended, the server moved on: the fixture's sync read changes.
	h.fake.setSync(wireSession, strings.Replace(wireSessionSync(),
		`"text":"done: fixed"`, `"text":"done: fixed while you were away"`, 1))

	h.m.Resume()
	awaitLive(t, h.server)
	deadline = time.Now().Add(10 * time.Second)
	for {
		if proj, ok := h.server.Session(wireSession); ok {
			for _, message := range proj.Messages {
				if message.Text == "done: fixed while you were away" {
					return
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the resumed sync never carried the fresh read")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Without an injected picker the composer still offers its attach action,
// backed by the system document picker (mygo.Dialog.Open).
func TestComposerOffersSystemAttachmentPickerByDefault(t *testing.T) {
	h := newMobileHarness(t)
	h.tt.Frame()
	if h.m.composer.actions.Attach == nil {
		t.Fatal("the shell left Attach nil without an injected picker")
	}
	info, ok := h.tt.Access("Add attachment")
	if !ok {
		t.Fatalf("the attach action is missing without an injected picker: %q", h.tt.Texts())
	}
	if info.Bounds.W != 44 || info.Bounds.H != 44 {
		t.Errorf("attach touch target = %+v, want 44x44", info.Bounds)
	}
}

// An injected picker's already-uploaded references land directly as chips.
func TestComposerAttachLandsPickedFiles(t *testing.T) {
	h := newMobileHarnessConfig(t, wireSessionSync(), "", MobileConfig{
		PickFiles: func() ([]AttachedFile, error) {
			return []AttachedFile{{
				Name: "notes.md",
				Ref:  clientcore.AttachmentRef{AttachmentID: "att_0192f3a0-7b1c-7d2e-8f3a-123456789abc"},
			}}, nil
		},
	})
	h.tt.Frame()
	if err := h.tt.Click("Add attachment"); err != nil {
		t.Fatalf("attach is not clickable: %v", err)
	}
	h.tt.Frame()
	if !h.tt.HasText("notes.md") {
		t.Fatalf("the picked file never became a chip: %q", h.tt.Texts())
	}
}

// A memory warning drops the image and markdown caches, then the previews,
// and the unfocused projections.
func TestMemoryPressureEvicts(t *testing.T) {
	h := newMobileHarness(t)

	h.m.Core().CachePut("img:1", clientcore.CacheImage, 100, "image")
	h.m.Core().CachePut("md:1", clientcore.CacheMarkdown, 100, "layout")
	h.m.Core().CachePut("pv:1", clientcore.CachePreview, 100, "preview")
	h.m.MemoryPressure()

	if _, ok := h.m.Core().CacheGet("img:1"); ok {
		t.Errorf("the image cache survived the memory warning")
	}
	if _, ok := h.m.Core().CacheGet("md:1"); ok {
		t.Errorf("the markdown cache survived the memory warning")
	}
	if _, ok := h.m.Core().CacheGet("pv:1"); ok {
		t.Errorf("the preview cache survived the memory warning")
	}
}
