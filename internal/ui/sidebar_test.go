package ui

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

func rightClickSidebarRow(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	row, ok := tt.Access(label)
	if !ok {
		t.Fatalf("the sidebar row %q is missing: %q", label, tt.Texts())
	}
	tt.RightClickAt(row.Bounds.X+row.Bounds.W/2, row.Bounds.Y+row.Bounds.H/2)
	tt.Frame()
	if tt.Menu() == nil {
		t.Fatalf("the sidebar row %q did not open a menu", label)
	}
}

func refreshSidebar(t *testing.T, h *desktopHarness) {
	t.Helper()
	server, err := h.d.Core().Server("wire")
	if err != nil {
		t.Fatalf("attach the fixture server: %v", err)
	}
	server.Connection().Suspend()
	server.Connection().Resume()
	awaitLive(t, server)
}

func showSidebarSession(t *testing.T, h *desktopHarness, id, title string) {
	t.Helper()
	h.fake.setSummaries(fmt.Sprintf(
		`{"items":[{"id":%q,"workspaceID":%q,"directory":"/repo","title":%q,"status":"idle","depth":0,"created":5,"updated":%d}]}`,
		id, wireWorkspace, title, time.Now().UnixMilli()))
	refreshSidebar(t, h)
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText(title) }, "the session to show")
}

func TestShellSidebarProjectMenuRenamesAndCopies(t *testing.T) {
	h := newDesktopHarness(t)
	path := "/api/v1/workspaces/" + wireWorkspace
	h.fake.setRoute(http.MethodPatch, path, http.StatusOK, fmt.Sprintf(
		`{"id":%q,"root":"/repo","name":"Renamed repo","revision":2,"created":5}`, wireWorkspace))
	h.tt.Frame()

	rightClickSidebarRow(t, h.tt, "Project repo")
	menu := h.tt.Menu()
	for _, want := range []string{"New session in repo", "View files", "Rename project", "Change folder…", "Copy project path", "Delete project"} {
		if !slices.Contains(menu, want) {
			t.Errorf("the project menu is missing %q: %v", want, menu)
		}
	}
	if err := h.tt.ChooseMenuItem("Copy project path"); err != nil {
		t.Fatalf("copy the project path: %v", err)
	}
	h.tt.Frame()
	if got := h.tt.Clipboard(); got != "/repo" {
		t.Fatalf("clipboard = %q, want the project root", got)
	}
	if !h.tt.HasText("Copied to clipboard") {
		t.Fatalf("the copy gave no feedback: %q", h.tt.Texts())
	}

	rightClickSidebarRow(t, h.tt, "Project repo")
	if err := h.tt.ChooseMenuItem("Rename project"); err != nil {
		t.Fatalf("start the project rename: %v", err)
	}
	h.tt.Frame()
	if h.d.wsRename != wireWorkspace || !h.tt.Focused("Project name") {
		t.Fatalf("the project editor did not receive focus: rename=%q texts=%q", h.d.wsRename, h.tt.Texts())
	}
	h.d.wsRenameDraft = "Renamed repo"
	h.tt.Key(0, ui.KeyEnter)
	awaitPanel(t, h, func(_ *ui.Tester) bool {
		body := h.fake.lastPost("/" + wireWorkspace)
		return strings.Contains(body, `"name":"Renamed repo"`) && strings.Contains(body, `"baseRevision":1`)
	}, "the project rename to reach the server")
	if h.d.wsRename != "" {
		t.Errorf("the project editor stayed open after Enter")
	}

	h.fake.setRoute(http.MethodDelete, path, http.StatusNoContent, "")
	rightClickSidebarRow(t, h.tt, "Project repo")
	if err := h.tt.ChooseMenuItem("Delete project"); err != nil {
		t.Fatalf("request the project delete: %v", err)
	}
	h.tt.Frame()
	title := `Delete “repo”?`
	if _, ok := h.tt.AccessByRole(ui.RoleDialog, title); !ok {
		t.Fatalf("the project delete is not a dialog: %q", h.tt.Texts())
	}
	if !h.tt.Focused("Cancel") {
		t.Errorf("the dialog did not put the safe action first: %q", h.tt.Texts())
	}
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()
	if h.d.wsDeleteOpen || h.tt.HasText(title) {
		t.Fatalf("Escape left the project delete dialog open: %q", h.tt.Texts())
	}
	if hits := h.fake.deleteHits("/" + wireWorkspace); hits != 0 {
		t.Fatalf("dismissing the dialog deleted the project: %d", hits)
	}

	rightClickSidebarRow(t, h.tt, "Project repo")
	if err := h.tt.ChooseMenuItem("Delete project"); err != nil {
		t.Fatalf("request the project delete again: %v", err)
	}
	h.tt.Frame()
	if !h.tt.HasText(title) {
		t.Fatalf("the confirmation did not name the project: %q", h.tt.Texts())
	}
	if err := h.tt.Click("Delete"); err != nil {
		t.Fatalf("confirm the project delete: %v", err)
	}
	awaitPanel(t, h, func(_ *ui.Tester) bool {
		return h.fake.deleteHits("/"+wireWorkspace) == 1
	}, "the project delete to reach the server")
	if h.d.wsDeleteOpen {
		t.Errorf("the project delete dialog stayed open after the delete")
	}
}

func TestShellSidebarSessionMenuCopiesRenamesAndDeletes(t *testing.T) {
	h := newDesktopHarness(t)
	const sessionID = "ses_0192f3a1-7b1c-7d2e-8f3a-123456789def"
	showSidebarSession(t, h, sessionID, "Side quest")
	path := "/api/v1/sessions/" + sessionID
	h.fake.setRoute(http.MethodPatch, path, http.StatusOK, fmt.Sprintf(
		`{"id":%q,"workspaceID":%q,"directory":"/repo","title":"Renamed side quest","status":"idle","created":5,"updated":9}`,
		sessionID, wireWorkspace))
	h.fake.setRoute(http.MethodDelete, path, http.StatusNoContent, "")

	rightClickSidebarRow(t, h.tt, "Session Side quest")
	if err := h.tt.ChooseMenuItem("Copy session ID"); err != nil {
		t.Fatalf("copy the session ID: %v", err)
	}
	h.tt.Frame()
	if got := h.tt.Clipboard(); got != sessionID {
		t.Fatalf("clipboard = %q, want %q", got, sessionID)
	}

	rightClickSidebarRow(t, h.tt, "Session Side quest")
	if err := h.tt.ChooseMenuItem("Rename session"); err != nil {
		t.Fatalf("start the session rename: %v", err)
	}
	h.tt.Frame()
	h.d.sessionRenameDraft = "Renamed side quest"
	h.tt.Key(0, ui.KeyEnter)
	awaitPanel(t, h, func(_ *ui.Tester) bool {
		return strings.Contains(h.fake.lastPost("/"+sessionID), `"title":"Renamed side quest"`)
	}, "the session rename to reach the server")

	rightClickSidebarRow(t, h.tt, "Session Side quest")
	if err := h.tt.ChooseMenuItem("Delete session"); err != nil {
		t.Fatalf("request the session delete: %v", err)
	}
	h.tt.Frame()
	title := `Delete “Side quest”?`
	if _, ok := h.tt.AccessByRole(ui.RoleDialog, title); !ok {
		t.Fatalf("the session delete is not a dialog: %q", h.tt.Texts())
	}
	if !h.tt.Focused("Cancel") {
		t.Errorf("the dialog did not put the safe action first: %q", h.tt.Texts())
	}
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()
	if h.d.sessionDeleteOpen || h.tt.HasText(title) {
		t.Fatalf("Escape left the session delete dialog open: %q", h.tt.Texts())
	}
	if hits := h.fake.deleteHits("/" + sessionID); hits != 0 {
		t.Fatalf("dismissing the dialog deleted the session: %d", hits)
	}

	rightClickSidebarRow(t, h.tt, "Session Side quest")
	if err := h.tt.ChooseMenuItem("Delete session"); err != nil {
		t.Fatalf("request the session delete again: %v", err)
	}
	h.tt.Frame()
	if !h.tt.HasText(title) {
		t.Fatalf("the confirmation did not name the session: %q", h.tt.Texts())
	}
	if err := h.tt.Click("Delete"); err != nil {
		t.Fatalf("confirm the session delete: %v", err)
	}
	awaitPanel(t, h, func(_ *ui.Tester) bool {
		return h.fake.deleteHits("/"+sessionID) == 1
	}, "the session delete to reach the server")
	if h.d.sessionDeleteOpen {
		t.Errorf("the session delete dialog stayed open after the delete")
	}
}

// TestShellDeletingTheOpenSessionReturnsToItsDraft protects the navigation
// invariant: deleting the conversation the user is reading leaves the
// workspace in its draft state, not on a session-less chooser page.
func TestShellDeletingTheOpenSessionReturnsToItsDraft(t *testing.T) {
	h := newDesktopHarnessWith(t, wireManyMessagesSync(1))
	path := "/api/v1/sessions/" + wireSession
	h.fake.setRoute(http.MethodDelete, path, http.StatusNoContent, "")
	h.tt.Frame()

	rightClickSidebarRow(t, h.tt, "Session Wire test")
	if err := h.tt.ChooseMenuItem("Delete session"); err != nil {
		t.Fatalf("request the session delete: %v", err)
	}
	h.tt.Frame()
	if err := h.tt.Click("Delete"); err != nil {
		t.Fatalf("confirm the session delete: %v", err)
	}
	awaitPanel(t, h, func(_ *ui.Tester) bool {
		return h.fake.deleteHits("/"+wireSession) == 1
	}, "the session delete to reach the server")
	awaitPanel(t, h, func(_ *ui.Tester) bool {
		return h.d.draftWorkspace == wireWorkspace
	}, "the deleted session's draft to open")
	if h.d.activeSessionID != "" {
		t.Errorf("the deleted session stayed selected: %q", h.d.activeSessionID)
	}
	if !h.tt.HasText("Message the agent…") {
		t.Errorf("the draft page has no composer: %q", h.tt.Texts())
	}
	// The delete flow records the new navigation in a goroutine; let its
	// save-state write finish before the temp directory cleanup.
	time.Sleep(50 * time.Millisecond)
}

func TestShellSidebarFilterKeepsMatchingChildAncestry(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setSummaries(`{"items":[` +
		`{"id":"ses_0192f3a1-7b1c-7d2e-8f3a-123456789001","workspaceID":"` + wireWorkspace + `","directory":"/repo","title":"Parent","status":"idle","depth":0,"created":5,"updated":9},` +
		`{"id":"ses_0192f3a1-7b1c-7d2e-8f3a-123456789002","workspaceID":"` + wireWorkspace + `","parentID":"ses_0192f3a1-7b1c-7d2e-8f3a-123456789001","directory":"/repo","title":"Child needle","status":"idle","depth":1,"created":6,"updated":8},` +
		`{"id":"ses_0192f3a1-7b1c-7d2e-8f3a-123456789003","workspaceID":"` + wireWorkspace + `","directory":"/repo","title":"Unrelated","status":"idle","depth":0,"created":7,"updated":7}]}`)
	refreshSidebar(t, h)
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("Child needle") }, "the child fixture to show")
	if err := h.tt.Click("Search sessions"); err != nil {
		t.Fatalf("open the filter: %v", err)
	}
	h.tt.Type("needle")
	h.tt.Frame()
	if !h.tt.HasText("Child needle") || !h.tt.HasText("Parent") {
		t.Errorf("the match or its parent disappeared: %q", h.tt.Texts())
	}
	if h.tt.HasText("Unrelated") {
		t.Errorf("an unrelated session survived the filter: %q", h.tt.Texts())
	}
	h.d.filter = "no such session"
	h.tt.Frame()
	if !h.tt.HasText("No projects or sessions match") {
		t.Errorf("the filter has no empty result state: %q", h.tt.Texts())
	}
}

func TestShellSidebarOpensProjectFilesWithoutASession(t *testing.T) {
	h := newDesktopHarness(t)
	h.d.mu.Lock()
	h.d.activeSessionID = ""
	h.d.mu.Unlock()
	h.d.clearPanel()
	h.fake.setFiles("", filesTreeFixture())
	h.tt.Frame()

	rightClickSidebarRow(t, h.tt, "Project repo")
	if err := h.tt.ChooseMenuItem("View files"); err != nil {
		t.Fatalf("open the project files: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("main.go") },
		"the project files to show without a session")
	if h.d.activeSessionID != "" {
		t.Errorf("viewing files opened a session: %q", h.d.activeSessionID)
	}
	if !h.d.paneOpenNow() || h.d.paneActiveKind() != paneTabFiles || h.d.filesWorkspace() != wireWorkspace {
		t.Errorf("the project files pane has the wrong target: open=%v tab=%q workspace=%q",
			h.d.paneOpenNow(), h.d.paneActiveKind(), h.d.filesWorkspace())
	}
}

// TestShellNewSessionOpensADraftAndCreatesOnFirstMessage protects the draft
// contract: New session creates nothing on the server and adds no row; the
// first prompt creates the session, sends it, and titles the row with the
// message excerpt until the generated title arrives.
func TestShellNewSessionOpensADraftAndCreatesOnFirstMessage(t *testing.T) {
	h := newDesktopHarness(t)
	const draftSession = "ses_0192f3a1-7b1c-7d2e-8f3a-1234567890aa"
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions", http.StatusCreated, fmt.Sprintf(
		`{"id":%q,"workspaceID":%q,"directory":"/repo","title":"","status":"idle","created":10,"updated":10}`,
		draftSession, wireWorkspace))
	h.fake.setSync(draftSession, fmt.Sprintf(`{
	  "session": {"id":%q,"workspaceID":%q,"directory":"/repo","title":"","status":"idle","depth":0,"created":10,"updated":10},
	  "watermark": 3,
	  "messages": [{"id":"msg_0192f3a1-7b1c-7d2e-8f3a-1234567890ab","role":"user","text":"fix the failing test","status":"complete","created":10}],
	  "inbox": [], "questions": [], "todos": [], "compactions": []
	}`, draftSession, wireWorkspace))
	h.tt.Frame()

	before := h.fake.postHits("/sessions")
	if err := h.tt.Click("New session"); err != nil {
		t.Fatalf("open a draft: %v", err)
	}
	h.tt.Frame()
	if got := h.fake.postHits("/sessions"); got != before {
		t.Fatalf("New session created a server session before the first message: %d", got)
	}
	if h.d.draftWorkspace != wireWorkspace {
		t.Errorf("draft workspace = %q, want %q", h.d.draftWorkspace, wireWorkspace)
	}
	if h.tt.HasText("The session joins the list after you send the first message.") {
		t.Fatalf("the draft view still shows the replaced hint: %q", h.tt.Texts())
	}
	greetingShown := false
	for _, key := range []string{
		"shell.draft.greeting.morningEarly",
		"shell.draft.greeting.morning",
		"shell.draft.greeting.noon",
		"shell.draft.greeting.afternoon",
		"shell.draft.greeting.evening",
		"shell.draft.greeting.lateNight",
	} {
		if h.tt.HasText(msgNow(key, nil)) {
			greetingShown = true
			break
		}
	}
	if !greetingShown {
		t.Fatalf("the draft view is missing its time greeting: %q", h.tt.Texts())
	}
	if _, ok := h.tt.Access("Project: repo"); !ok {
		t.Errorf("the composer is missing its project chip: %q", h.tt.Texts())
	}

	if err := h.tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the draft composer: %v", err)
	}
	h.tt.Type("fix the failing test")
	h.tt.Key(0, ui.KeyEnter)
	awaitPanel(t, h, func(_ *ui.Tester) bool {
		return h.fake.postHits("/sessions") == before+1
	}, "the first prompt to create the session")
	if body := h.fake.lastPost("/sessions"); !strings.Contains(body, `"workspaceID":"`+wireWorkspace+`"`) {
		t.Errorf("the created session used the wrong project: %s", body)
	}
	if body := h.fake.lastPost("/prompt"); !strings.Contains(body, `"fix the failing test"`) {
		t.Errorf("the first prompt did not reach the server: %s", body)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.Access("Session fix the failing test")
		return ok
	}, "the sidebar row's provisional title")
	h.d.mu.Lock()
	active := h.d.activeSessionID
	h.d.mu.Unlock()
	if active != draftSession {
		t.Errorf("active session = %q, want the created session", active)
	}
	if h.d.draftWorkspace != "" {
		t.Errorf("the draft stayed open after the first send: %q", h.d.draftWorkspace)
	}
}

// TestShellDraftSurvivesAFailedCreate protects the failure path: a session
// the create call never made leaves the draft's text and view intact.
func TestShellDraftSurvivesAFailedCreate(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions", http.StatusInternalServerError,
		`{"error":{"type":"api","code":"internal","message":"no","status":500}}`)
	h.tt.Frame()
	if err := h.tt.Click("New session"); err != nil {
		t.Fatalf("open a draft: %v", err)
	}
	if err := h.tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the draft composer: %v", err)
	}
	h.tt.Type("keep this draft")
	h.tt.Key(0, ui.KeyEnter)
	awaitPanel(t, h, func(_ *ui.Tester) bool {
		return !h.d.sessionCreating && h.d.sidebarError != ""
	}, "the create failure")
	if h.d.composer.prompt() != "keep this draft" {
		t.Errorf("the failed send lost the draft: %q", h.d.composer.prompt())
	}
	if h.d.draftWorkspace != wireWorkspace {
		t.Errorf("the draft view closed on failure: %q", h.d.draftWorkspace)
	}
	h.d.mu.Lock()
	active := h.d.activeSessionID
	h.d.mu.Unlock()
	if active != "" {
		t.Errorf("a failed create left a session active: %q", active)
	}
}

func TestShellSidebarSessionDoubleClickAndKeyboardMenu(t *testing.T) {
	h := newDesktopHarness(t)
	const sessionID = "ses_0192f3a1-7b1c-7d2e-8f3a-123456789def"
	showSidebarSession(t, h, sessionID, "Side quest")

	row, ok := h.tt.Access("Session Side quest")
	if !ok {
		t.Fatalf("the session row is missing: %q", h.tt.Texts())
	}
	x, y := row.Bounds.X+40, row.Bounds.Y+row.Bounds.H/2
	h.tt.ClickAt(x, y)
	h.tt.ClickAt(x, y)
	if h.d.sessionRename != sessionID {
		t.Fatalf("double-click did not start the rename: %q", h.tt.Texts())
	}
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()
	if h.d.sessionRename != "" {
		t.Errorf("Escape did not cancel the rename")
	}

	h.tt.ClickAt(x, y)
	h.tt.Key(ui.Shift, ui.KeyF10)
	h.tt.Frame()
	if h.tt.Menu() == nil {
		t.Fatalf("Shift+F10 did not open the focused session's menu")
	}
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()
	if h.tt.Menu() != nil {
		t.Errorf("Escape did not close the session menu")
	}
}

// TestSidebarFooterServerMenuMatchesTheSwitcher proves the footer's server
// switcher: its popover takes the switcher's width, opens above the footer,
// names every server with its connection state, and switches on a choice.
func TestSidebarFooterServerMenuMatchesTheSwitcher(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	tt.Frame()

	trigger, ok := tt.AccessByRole(ui.RoleMenuButton, "Server Build box")
	if !ok {
		t.Fatalf("the server switcher is not a menu button: %q", tt.Texts())
	}
	if !tt.HasText("Connected") {
		t.Fatalf("the footer never showed the connection state: %q", tt.Texts())
	}
	if err := tt.Click("Server Build box"); err != nil {
		t.Fatalf("open the server switcher: %v", err)
	}
	tt.Frame()
	overlaySettle(tt)
	if !h.d.serverMenuOpen {
		t.Fatalf("the switcher click left the popover closed: %q", tt.Texts())
	}
	panel, ok := tt.AccessByRole(ui.RoleMenu, "")
	if !ok {
		t.Fatalf("the switcher popover is not a menu: %q", tt.Texts())
	}
	if delta := panel.Bounds.W - trigger.Bounds.W; delta < -0.5 || delta > 0.5 {
		t.Errorf("the popover is %.1f wide, the switcher %.1f", panel.Bounds.W, trigger.Bounds.W)
	}
	if panel.Bounds.Y >= trigger.Bounds.Y {
		t.Errorf("the popover at y %.1f did not open above the switcher at y %.1f",
			panel.Bounds.Y, trigger.Bounds.Y)
	}
	live, ok := tt.AccessByRole(ui.RoleMenuItemRadio, "Build box")
	if !ok {
		t.Fatalf("the popover does not list the live server: %q", tt.Texts())
	}
	if !live.Checked {
		t.Error("the live server is not the popover's chosen server")
	}
	if inset := panel.Bounds.W - live.Bounds.W; inset < 8 {
		t.Errorf("the menu row is only %.1f narrower than the panel, want its side margins", inset)
	}
	if live.Description != "Connected" {
		t.Errorf("the live server's state reads %q, want Connected", live.Description)
	}
	if _, ok := tt.AccessByRole(ui.RoleMenuItem, "Add server"); !ok {
		t.Fatalf("the popover is missing Add server: %q", tt.Texts())
	}

	// A second server that never connects is listed with its own state, and
	// choosing it makes it the active server.
	if _, err := h.d.Core().Attach("down", wireConnection(h.fake)); err != nil {
		t.Fatalf("attach an offline server: %v", err)
	}
	h.d.setServerName("down", "Offline box")
	tt.Frame()
	offline, ok := tt.AccessByRole(ui.RoleMenuItemRadio, "Offline box")
	if !ok {
		t.Fatalf("the popover does not list the offline server: %q", tt.Texts())
	}
	if offline.Checked {
		t.Error("the offline server reads as the chosen one")
	}
	if offline.Description != "Disconnected" {
		t.Errorf("the offline server's state reads %q, want Disconnected", offline.Description)
	}
	if err := tt.Click("Offline box"); err != nil {
		t.Fatalf("choose the offline server: %v", err)
	}
	tt.Frame()
	if active := h.d.activeServerID; active != "down" {
		t.Errorf("the chosen server is %q, want down", active)
	}
}

// TestShellSidebarAddProjectActionKeepsTheEdgeInset protects the Projects
// section's trailing inset: the row has no padding of its own, so the add
// action must carry the sidebar's 8 inset over the border.
func TestShellSidebarAddProjectActionKeepsTheEdgeInset(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	tt.Frame()
	sidebar, ok := tt.Access("Sessions sidebar")
	if !ok {
		t.Fatalf("the sidebar is missing: %q", tt.Texts())
	}
	// The section shows its actions only while hovered.
	header, ok := tt.Find("Projects")
	if !ok {
		t.Fatalf("the Projects header is missing: %q", tt.Texts())
	}
	tt.Move(header.X+header.W/2, header.Y+header.H/2)
	tt.Frame()
	add, ok := tt.Access("Add project")
	if !ok {
		t.Fatalf("hovering the section did not show the add action: %q", tt.Texts())
	}
	settings, ok := tt.Access("Settings")
	if !ok {
		t.Fatalf("the footer settings action is missing: %q", tt.Texts())
	}
	addRight, settingsRight := add.Bounds.X+add.Bounds.W, settings.Bounds.X+settings.Bounds.W
	if addRight != settingsRight {
		t.Errorf("the add-project action ends at x %.1f, the footer settings action at %.1f",
			addRight, settingsRight)
	}
	// The sidebar's one-DIP right border is part of its box, so the shared
	// lane sits 8 inside the box's edge, past the divider.
	if inset := sidebar.Bounds.X + sidebar.Bounds.W - addRight; inset != 9 {
		t.Errorf("the add-project action ends %.1f from the sidebar edge, want the 8 lane plus its border", inset)
	}
}

// TestServerStateDotFollowsTheConnection proves the server list's dots carry
// the connection state: success green and filled while live, warning yellow
// and hollow while not, never a fixed neutral.
func TestServerStateDotFollowsTheConnection(t *testing.T) {
	t.Parallel()
	theme := clientui.SidebarTheme(clientui.LightTheme())
	if color, filled := serverStateDotStyle(theme, clientkit.StateLive); color != theme.Success || !filled {
		t.Errorf("a live server's dot = %v filled %v, want the success color and filled",
			color, filled)
	}
	notLive := []clientkit.State{
		clientkit.StateDisconnected,
		clientkit.StateConnecting,
		clientkit.StateAuthenticating,
		clientkit.StateSyncing,
		clientkit.StateDegraded,
		clientkit.StateUnreachable,
		clientkit.StateServerOffline,
		clientkit.StateUnauthorized,
		clientkit.StateIncompatible,
		clientkit.StateTLSMismatch,
	}
	for _, state := range notLive {
		if color, filled := serverStateDotStyle(theme, state); color != theme.Warning || filled {
			t.Errorf("a server in %s: dot = %v filled %v, want the warning color and hollow",
				state, color, filled)
		}
	}
}
