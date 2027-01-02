package ui

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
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
	for _, want := range []string{"New session in repo", "View files · /repo", "Edit project", "Copy project path", "Delete project"} {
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
	if err := h.tt.ChooseMenuItem("Edit project"); err != nil {
		t.Fatalf("open the edit project dialog: %v", err)
	}
	h.tt.Frame()
	if h.d.projectEditor == nil || !h.d.projectEditor.Editing || !h.tt.Focused("Project name") {
		t.Fatalf("the project editor did not receive focus: %+v texts=%q", h.d.projectEditor, h.tt.Texts())
	}
	h.d.projectEditor.Name = "Renamed repo"
	h.d.projectEditor.NameEdited = true
	h.tt.Frame()
	if err := h.tt.Click("Save"); err != nil {
		t.Fatalf("click Save in project editor: %v", err)
	}
	awaitPanel(t, h, func(_ *ui.Tester) bool {
		body := h.fake.lastPost("/" + wireWorkspace)
		return strings.Contains(body, `"name":"Renamed repo"`) && strings.Contains(body, `"baseRevision":1`)
	}, "the project name update to reach the server")
	h.tt.Frame()
	h.d.mu.Lock()
	stillOpen := h.d.projectEditor != nil || h.d.workspaceDialog
	h.d.mu.Unlock()
	if stillOpen {
		t.Errorf("the project editor stayed open after Save")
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

func TestShellSidebarFilterHidesChildSessions(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setSummaries(`{"items":[` +
		`{"id":"ses_0192f3a1-7b1c-7d2e-8f3a-123456789001","workspaceID":"` + wireWorkspace + `","directory":"/repo","title":"Parent","status":"idle","depth":0,"created":5,"updated":9},` +
		`{"id":"ses_0192f3a1-7b1c-7d2e-8f3a-123456789002","workspaceID":"` + wireWorkspace + `","parentID":"ses_0192f3a1-7b1c-7d2e-8f3a-123456789001","directory":"/repo","title":"Child needle","status":"idle","depth":1,"created":6,"updated":8},` +
		`{"id":"ses_0192f3a1-7b1c-7d2e-8f3a-123456789003","workspaceID":"` + wireWorkspace + `","directory":"/repo","title":"Unrelated","status":"idle","depth":0,"created":7,"updated":7}]}`)
	refreshSidebar(t, h)
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("Parent") }, "the parent fixture to show")
	if h.tt.HasText("Child needle") {
		t.Fatalf("a child session shows in the sidebar: %q", h.tt.Texts())
	}
	if err := h.tt.Click("Search sessions"); err != nil {
		t.Fatalf("open the filter: %v", err)
	}
	h.tt.Type("needle")
	h.tt.Frame()
	if h.tt.HasText("Child needle") || h.tt.HasText("Parent") {
		t.Errorf("a hidden child matched the filter: %q", h.tt.Texts())
	}
	if !h.tt.HasText("No projects or sessions match") {
		t.Errorf("the filter has no empty result state: %q", h.tt.Texts())
	}
	h.d.filter = "Unrelated"
	h.tt.Frame()
	if !h.tt.HasText("Unrelated") || h.tt.HasText("Parent") {
		t.Errorf("the root session filter did not keep only the match: %q", h.tt.Texts())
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
	if err := h.tt.ChooseMenuItem("View files · /repo"); err != nil {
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

	// Exercise double-click -> inline rename -> Escape on a static session
	// row tree. In the live desktop harness each Tester.ClickAt pumps up to
	// 20 settle frames, and an async feed/open update landing between two
	// clicks can re-key an unkeyed ancestor; MyGo then correctly treats the
	// two presses as separate elements rather than one double click.
	session := groupSession{ID: sessionID, Title: "Side quest", Status: "idle", Workspace: wireWorkspace}
	staticTT := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Padding(8).Children(func() {
			h.d.sessionRow(c, session, 0)
		})
	}, 400, 200)
	row, ok := staticTT.Access("Session Side quest")
	if !ok {
		t.Fatalf("the session row is missing: %q", staticTT.Texts())
	}
	x, y := row.Bounds.X+40, row.Bounds.Y+row.Bounds.H/2
	staticTT.ClickAt(x, y)
	staticTT.ClickAt(x, y)
	if h.d.sessionRename != sessionID {
		t.Fatalf("double-click did not start the rename: %q", staticTT.Texts())
	}
	staticTT.Key(0, ui.KeyEscape)
	staticTT.Frame()
	if h.d.sessionRename != "" {
		t.Errorf("Escape did not cancel the rename")
	}

	// Keyboard context menu on the live shell.
	showSidebarSession(t, h, sessionID, "Side quest")
	liveRow, ok := h.tt.Access("Session Side quest")
	if !ok {
		t.Fatalf("the live session row is missing: %q", h.tt.Texts())
	}
	lx, ly := liveRow.Bounds.X+40, liveRow.Bounds.Y+liveRow.Bounds.H/2
	h.tt.ClickAt(lx, ly)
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
// switcher: its popover opens above the footer at the reference menu's 256
// width, names every server with its connection state, marks the active one,
// and switches on a choice.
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
	if !serverMenuNear(panel.Bounds.W, serverMenuWidth) {
		t.Errorf("the popover is %.1f wide, want the reference menu's %.1f", panel.Bounds.W, serverMenuWidth)
	}
	if !serverMenuNear(panel.Bounds.X, trigger.Bounds.X) {
		t.Errorf("the popover starts at x %.1f, the switcher at %.1f", panel.Bounds.X, trigger.Bounds.X)
	}
	if gap := trigger.Bounds.Y - (panel.Bounds.Y + panel.Bounds.H); !serverMenuNear(gap, clientui.Space2) {
		t.Errorf("the popover opens %.1f above the switcher, want %.1f", gap, clientui.Space2)
	}
	live, ok := tt.AccessByRole(ui.RoleMenuItemRadio, "Build box")
	if !ok {
		t.Fatalf("the popover does not list the live server: %q", tt.Texts())
	}
	if !live.Checked {
		t.Error("the live server is not the popover's chosen server")
	}
	if !serverMenuNear(live.Bounds.H, serverMenuRowHeight) {
		t.Errorf("the server row is %.1f high, want %.1f", live.Bounds.H, serverMenuRowHeight)
	}
	// The row sits 4 DIP inside the panel, past its one-DIP hairline.
	if d := live.Bounds.X - panel.Bounds.X; !serverMenuNear(d, clientui.Hairline+clientui.Space4) {
		t.Errorf("the menu row starts %.1f inside the panel, want %.1f", d, clientui.Hairline+clientui.Space4)
	}
	if d := panel.Bounds.X + panel.Bounds.W - (live.Bounds.X + live.Bounds.W); !serverMenuNear(d, clientui.Hairline+clientui.Space4) {
		t.Errorf("the menu row ends %.1f inside the panel, want %.1f", d, clientui.Hairline+clientui.Space4)
	}
	if live.Description != "Connected" {
		t.Errorf("the live server's state reads %q, want Connected", live.Description)
	}
	// The connection state is painted as text on the row, not only implied
	// by the dot: once for the footer, once for the row.
	if got := serverMenuCountText(tt.Texts(), "Connected"); got != 2 {
		t.Errorf("Connected shows %d times, want the footer and the row", got)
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
	if got := serverMenuCountText(tt.Texts(), "Disconnected"); got != 1 {
		t.Errorf("Disconnected shows %d times, want the offline row's status", got)
	}
	// The status ends 32 DIP before the row's end: the reference's radio
	// check zone (8 padding + 16 check + 8 gap), kept on every server row.
	if status, ok := tt.Find("Disconnected"); !ok {
		t.Errorf("the offline row's status text is not painted")
	} else if d := offline.Bounds.X + offline.Bounds.W - (status.X + status.W); !serverMenuNear(d, 32) {
		t.Errorf("the status text ends %.1f before the row's end, want 32 (8+16+8)", d)
	}
	if err := tt.Click("Offline box"); err != nil {
		t.Fatalf("choose the offline server: %v", err)
	}
	tt.Frame()
	if active := h.d.activeServerID; active != "down" {
		t.Errorf("the chosen server is %q, want down", active)
	}
	if h.d.serverMenuOpen {
		t.Error("choosing a server left the popover open")
	}

	// Reopened on the new server, the check moved with the active row, and
	// Escape closes the menu.
	if err := tt.Click("Server Offline box"); err != nil {
		t.Fatalf("open the server switcher on the chosen server: %v", err)
	}
	tt.Frame()
	overlaySettle(tt)
	if offline, ok := tt.AccessByRole(ui.RoleMenuItemRadio, "Offline box"); !ok || !offline.Checked {
		t.Errorf("the chosen server is not checked: %v", ok)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if h.d.serverMenuOpen {
		t.Errorf("Escape did not close the server switcher")
	}
	if _, ok := tt.AccessByRole(ui.RoleMenu, ""); ok {
		t.Errorf("the server menu stayed painted after Escape")
	}
}

// TestSidebarServerMenuFollowsTheDesignSystem measures the rendered popover:
// the opaque menu surface, 1-DIP hairline and 256-DIP width of the reference
// dropdown, its 4-DIP padding and 2-DIP item gaps, 28-high rows with 8-DIP
// side padding, the full-bleed divider, the menu-hover fill in both themes,
// the state dots, and the end check with its reserved slot.
func TestSidebarServerMenuFollowsTheDesignSystem(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	if _, err := h.d.Core().Attach("down", wireConnection(h.fake)); err != nil {
		t.Fatalf("attach an offline server: %v", err)
	}
	h.d.setServerName("down", "Offline box")
	tt.Frame()
	trigger, ok := tt.AccessByRole(ui.RoleMenuButton, "Server Build box")
	if !ok {
		t.Fatalf("the server switcher is not a menu button: %q", tt.Texts())
	}
	if err := tt.Click("Server Build box"); err != nil {
		t.Fatalf("open the server switcher: %v", err)
	}
	tt.Frame()
	overlaySettle(tt)
	panel, ok := tt.AccessByRole(ui.RoleMenu, "")
	if !ok {
		t.Fatalf("the switcher popover is not a menu: %q", tt.Texts())
	}
	live, ok := tt.AccessByRole(ui.RoleMenuItemRadio, "Build box")
	if !ok {
		t.Fatalf("the live server row is missing: %q", tt.Texts())
	}
	offline, ok := tt.AccessByRole(ui.RoleMenuItemRadio, "Offline box")
	if !ok {
		t.Fatalf("the offline server row is missing: %q", tt.Texts())
	}
	add, ok := tt.AccessByRole(ui.RoleMenuItem, "Add server")
	if !ok {
		t.Fatalf("the Add server row is missing: %q", tt.Texts())
	}
	if gap := trigger.Bounds.Y - (panel.Bounds.Y + panel.Bounds.H); !serverMenuNear(gap, clientui.Space2) {
		t.Errorf("the popover opens %.1f above the switcher, want %.1f", gap, clientui.Space2)
	}

	// The panel is the opaque menu surface, not a translucent layer over the
	// sidebar page.
	if r, g, b := serverMenuRGB(tt, panel.Bounds.X+3, live.Bounds.Y+live.Bounds.H/2); r != 255 || g != 255 || b != 255 {
		t.Errorf("light menu surface = (%d,%d,%d), want the menu's #ffffff", r, g, b)
	}
	// Rows follow the reference dropdown item: 28 high, 5 inside the panel
	// (hairline + 4 padding), 2 between items, 5 from the panel's top.
	for name, row := range map[string]ui.Rect{"live": live.Bounds, "offline": offline.Bounds, "add": add.Bounds} {
		if !serverMenuNear(row.H, serverMenuRowHeight) {
			t.Errorf("%s row is %.1f high, want %.1f", name, row.H, serverMenuRowHeight)
		}
		if d := row.X - panel.Bounds.X; !serverMenuNear(d, clientui.Hairline+clientui.Space4) {
			t.Errorf("%s row starts %.1f inside the panel, want %.1f", name, d, clientui.Hairline+clientui.Space4)
		}
		if d := panel.Bounds.X + panel.Bounds.W - (row.X + row.W); !serverMenuNear(d, clientui.Hairline+clientui.Space4) {
			t.Errorf("%s row ends %.1f inside the panel, want %.1f", name, d, clientui.Hairline+clientui.Space4)
		}
	}
	if d := offline.Bounds.Y - (live.Bounds.Y + live.Bounds.H); !serverMenuNear(d, clientui.Space2) {
		t.Errorf("server rows are %.1f apart, want %.1f", d, clientui.Space2)
	}
	if d := live.Bounds.Y - panel.Bounds.Y; !serverMenuNear(d, clientui.Hairline+clientui.Space4) {
		t.Errorf("the first row starts %.1f below the panel top, want %.1f", d, clientui.Hairline+clientui.Space4)
	}

	// The group divider is one hairline spanning the panel's inside, 6 DIP
	// below the last server row (2 item gap + 4 margin), with the same 6
	// above the add row.
	offBottom := offline.Bounds.Y + offline.Bounds.H
	lineY := -1
	for y := int(offBottom) + 1; y < int(add.Bounds.Y); y++ {
		r, _, _, _ := tt.Image().At(int(panel.Bounds.X+3), y).RGBA()
		if r>>8 < 245 {
			lineY = y
			break
		}
	}
	if lineY < 0 {
		t.Errorf("no divider is painted between the servers and Add server")
	} else {
		if d := float32(lineY) - offBottom; d < 5.5 || d > 6.5 {
			t.Errorf("the divider starts %.1f below the server row, want 6 (2 gap + 4 margin)", d)
		}
		if d := add.Bounds.Y - (float32(lineY) + clientui.Hairline); d < 5.5 || d > 6.5 {
			t.Errorf("the add row starts %.1f below the divider, want 6 (4 margin + 2 gap)", d)
		}
		cols := 0
		for x := panel.Bounds.X + clientui.Hairline; x < panel.Bounds.X+panel.Bounds.W-clientui.Hairline; x++ {
			r, _, _, _ := tt.Image().At(int(x), lineY).RGBA()
			if r>>8 < 245 {
				cols++
			}
		}
		if want := int(panel.Bounds.W) - 2*int(clientui.Hairline); cols < want-2 {
			t.Errorf("the divider spans %d columns, want the panel's inside width %d", cols, want)
		}
	}

	// State dots: the live server's is a filled success dot centered in the
	// leading 16-DIP icon column; the offline one is a hollow ring whose
	// center stays the menu surface.
	dotX := live.Bounds.X + clientui.Space8 + clientui.Space8
	dotY := live.Bounds.Y + live.Bounds.H/2
	if r, g, b := serverMenuRGB(tt, dotX, dotY); g <= r || g <= b {
		t.Errorf("the live dot's center = (%d,%d,%d), want the success green", r, g, b)
	}
	offDotX := offline.Bounds.X + clientui.Space8 + clientui.Space8
	offDotY := offline.Bounds.Y + offline.Bounds.H/2
	if r, g, b := serverMenuRGB(tt, offDotX, offDotY); r != 255 || g != 255 || b != 255 {
		t.Errorf("the hollow dot's center = (%d,%d,%d), want the menu surface", r, g, b)
	}
	if !serverMenuDiffers(tt, offDotX-3, offDotY-3, offDotX+3, offDotY+3, 255, 255, 255, 20) {
		t.Errorf("the offline server's hollow dot draws no ring")
	}

	// The active server carries a 16-DIP check in the quiet step at the row's
	// end (8 from the edge); the inactive row keeps that zone empty so the
	// trailing statuses line up.
	if !serverMenuDiffers(tt, live.Bounds.X+live.Bounds.W-24, live.Bounds.Y+7,
		live.Bounds.X+live.Bounds.W-8, live.Bounds.Y+live.Bounds.H-7, 255, 255, 255, 20) {
		t.Errorf("the active server row carries no check in its end slot")
	}
	if serverMenuDiffers(tt, offline.Bounds.X+offline.Bounds.W-24, offline.Bounds.Y+7,
		offline.Bounds.X+offline.Bounds.W-8, offline.Bounds.Y+offline.Bounds.H-7, 255, 255, 255, 10) {
		t.Errorf("the inactive server row paints in the reserved check slot")
	}

	// Hovering a row fills it with the menu-hover token, leaving its text in
	// the foreground color instead of inverting it on the page accent.
	tt.Move(offline.Bounds.X+offline.Bounds.W/2, offline.Bounds.Y+offline.Bounds.H/2)
	tt.Frame()
	if r, g, b := serverMenuRGB(tt, offline.Bounds.X+offline.Bounds.W-4, offline.Bounds.Y+offline.Bounds.H/2); r != 240 || g != 240 || b != 240 {
		t.Errorf("the hovered row fills (%d,%d,%d), want menu-hover #f0f0f0", r, g, b)
	}
	if status, ok := tt.Find("Disconnected"); !ok {
		t.Errorf("the offline row's status text is missing")
	} else if !serverMenuDiffers(tt, status.X, status.Y, status.X+status.W, status.Y+status.H, 240, 240, 240, 40) {
		t.Errorf("the hovered row's status text lost its foreground ink")
	}
	// The active row carries no resting fill: the end check is its only
	// selection signal, so a row away from the pointer stays the menu surface.
	if r, g, b := serverMenuRGB(tt, live.Bounds.X+live.Bounds.W-4, live.Bounds.Y+live.Bounds.H/2); r != 255 || g != 255 || b != 255 {
		t.Errorf("the active row carries a resting fill (%d,%d,%d), want only the end check", r, g, b)
	}

	// Dark theme: the menu surface, hairline and hover token follow the
	// reference's dark menu colors, not the sidebar page's.
	tt.Move(600, 400)
	tt.SetDark(true)
	tt.Frame()
	if r, g, b := serverMenuRGB(tt, panel.Bounds.X+3, live.Bounds.Y+live.Bounds.H/2); r != 43 || g != 43 || b != 43 {
		t.Errorf("dark menu surface = (%d,%d,%d), want the menu's #2b2b2b", r, g, b)
	}
	if !serverMenuDiffers(tt, live.Bounds.X+live.Bounds.W-24, live.Bounds.Y+7,
		live.Bounds.X+live.Bounds.W-8, live.Bounds.Y+live.Bounds.H-7, 43, 43, 43, 20) {
		t.Errorf("the dark active server row carries no check in its end slot")
	}
	tt.Move(offline.Bounds.X+offline.Bounds.W/2, offline.Bounds.Y+offline.Bounds.H/2)
	tt.Frame()
	if r, g, b := serverMenuRGB(tt, offline.Bounds.X+offline.Bounds.W-4, offline.Bounds.Y+offline.Bounds.H/2); r != 54 || g != 54 || b != 54 {
		t.Errorf("the dark hovered row fills (%d,%d,%d), want menu-hover #363636", r, g, b)
	}
	if status, ok := tt.Find("Disconnected"); !ok {
		t.Errorf("the dark offline row's status text is missing")
	} else if !serverMenuDiffers(tt, status.X, status.Y, status.X+status.W, status.Y+status.H, 54, 54, 54, 25) {
		t.Errorf("the dark hovered row's status text is not painted over the fill")
	}
}

// TestSidebarServerMenuTextScaleKeepsRowsInsidePanel proves the popover at
// 200% text scale: its width grows with the font scale, every row stays
// inside the panel, and the full server name remains the accessible label
// while the row truncates to one line.
func TestSidebarServerMenuTextScaleKeepsRowsInsidePanel(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	const longName = "A very long offline build server name that must truncate"
	if _, err := h.d.Core().Attach("down", wireConnection(h.fake)); err != nil {
		t.Fatalf("attach an offline server: %v", err)
	}
	h.d.setServerName("down", longName)
	tt.SetSize(1200, 800)
	tt.SetPreferences(ui.Preferences{TextScale: 2})
	tt.Frame()
	if err := tt.Click("Server Build box"); err != nil {
		t.Fatalf("open the server switcher at 200%% text: %v", err)
	}
	tt.Frame()
	overlaySettle(tt)
	panel, ok := tt.AccessByRole(ui.RoleMenu, "")
	if !ok {
		t.Fatalf("the switcher popover is not a menu: %q", tt.Texts())
	}
	if !serverMenuNear(panel.Bounds.W, serverMenuWidth*2) {
		t.Errorf("the 200%% popover is %.1f wide, want %.1f", panel.Bounds.W, serverMenuWidth*2)
	}
	if panel.Bounds.X < 0 || panel.Bounds.Y < 0 ||
		panel.Bounds.X+panel.Bounds.W > 1200 || panel.Bounds.Y+panel.Bounds.H > 800 {
		t.Errorf("the 200%% popover escapes the window: %+v", panel.Bounds)
	}
	rows := []ui.AccessInfo{}
	for _, roleName := range []struct {
		role ui.Role
		name string
	}{
		{ui.RoleMenuItemRadio, "Build box"},
		{ui.RoleMenuItemRadio, longName},
		{ui.RoleMenuItem, "Add server"},
	} {
		row, ok := tt.AccessByRole(roleName.role, roleName.name)
		if !ok {
			t.Fatalf("the 200%% popover is missing %v %q: %q", roleName.role, roleName.name, tt.Texts())
		}
		rows = append(rows, row)
	}
	for _, row := range rows {
		b := row.Bounds
		if b.X < panel.Bounds.X || b.Y < panel.Bounds.Y ||
			b.X+b.W > panel.Bounds.X+panel.Bounds.W+0.5 ||
			b.Y+b.H > panel.Bounds.Y+panel.Bounds.H+0.5 {
			t.Errorf("row %q at %+v escapes the panel %+v", row.Name, b, panel.Bounds)
		}
		if b.H < serverMenuRowHeight {
			t.Errorf("row %q is %.1f high at 200%%, want at least %.1f", row.Name, b.H, serverMenuRowHeight)
		}
	}
	if got := serverMenuCountText(tt.Texts(), "Disconnected"); got != 1 {
		t.Errorf("Disconnected shows %d times at 200%%, want the offline row's status", got)
	}
	if rows[1].Name != longName {
		t.Errorf("the truncated row's accessible name is %q, want the full %q", rows[1].Name, longName)
	}
}

// TestSidebarServerMenuWithoutServersOffersAddOnly proves the empty state:
// with no attached server the footer names the lack, and the popover lists
// only the Add server action, with no divider and no server row.
func TestSidebarServerMenuWithoutServersOffersAddOnly(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	h.d.Core().Detach("wire")
	tt.Frame()
	if !tt.HasText("No server attached") {
		t.Fatalf("the footer does not say there is no server: %q", tt.Texts())
	}
	if err := tt.Click("Server No server attached"); err != nil {
		t.Fatalf("open the server switcher with no server: %v", err)
	}
	tt.Frame()
	overlaySettle(tt)
	panel, ok := tt.AccessByRole(ui.RoleMenu, "")
	if !ok {
		t.Fatalf("the empty switcher popover is not a menu: %q", tt.Texts())
	}
	// One 28-high row inside the 4-DIP panel padding and one-DIP hairlines.
	if want := serverMenuRowHeight + 2*clientui.Space4 + 2*clientui.Hairline; !serverMenuNear(panel.Bounds.H, want) {
		t.Errorf("the empty popover is %.1f high, want %.1f", panel.Bounds.H, want)
	}
	if _, ok := tt.AccessByRole(ui.RoleMenuItem, "Add server"); !ok {
		t.Fatalf("the empty popover is missing Add server: %q", tt.Texts())
	}
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleMenuItemRadio {
			t.Errorf("the empty popover still lists a server row: %q", info.Name)
		}
	}
}

// TestServerStateDotFollowsTheConnection proves the server list's dots carry
// the footer's connection state colors: success green and filled while live,
// warning yellow for connecting states, danger red for unreachable ones, and
// the muted neutral for a disconnected server, always hollow while not live.
func TestServerStateDotFollowsTheConnection(t *testing.T) {
	t.Parallel()
	theme := clientui.SidebarTheme(clientui.LightTheme())
	if color, filled := serverStateDotStyle(theme, clientkit.StateLive); color != theme.Success || !filled {
		t.Errorf("a live server's dot = %v filled %v, want the success color and filled",
			color, filled)
	}
	want := map[clientkit.State]ui.Color{
		clientkit.StateDisconnected:   theme.TextMuted,
		clientkit.StateConnecting:     theme.Warning,
		clientkit.StateAuthenticating: theme.Warning,
		clientkit.StateSyncing:        theme.Warning,
		clientkit.StateDegraded:       theme.Warning,
		clientkit.StateUnreachable:    theme.Danger,
		clientkit.StateServerOffline:  theme.Danger,
		clientkit.StateUnauthorized:   theme.Danger,
		clientkit.StateIncompatible:   theme.Danger,
		clientkit.StateTLSMismatch:    theme.Danger,
	}
	for state, color := range want {
		if got, filled := serverStateDotStyle(theme, state); got != color || filled {
			t.Errorf("a server in %s: dot = %v filled %v, want %v and hollow",
				state, got, filled, color)
		}
	}
}

// serverMenuNear reports whether a measured distance matches its spec within
// half a DIP.
func serverMenuNear(got, want float32) bool {
	d := got - want
	return d >= -0.5 && d <= 0.5
}

// serverMenuCountText counts exact visible texts in the shell's paint.
func serverMenuCountText(texts []string, want string) int {
	n := 0
	for _, text := range texts {
		if text == want {
			n++
		}
	}
	return n
}

// serverMenuRGB reads one painted pixel as 8-bit channels.
func serverMenuRGB(tt *ui.Tester, x, y float32) (uint8, uint8, uint8) {
	r, g, b, _ := tt.Image().At(int(x), int(y)).RGBA()
	return uint8(r >> 8), uint8(g >> 8), uint8(b >> 8)
}

// serverMenuDiffers reports whether a region paints ink: a pixel whose
// channels differ from the given background by more than delta.
func serverMenuDiffers(tt *ui.Tester, x0, y0, x1, y1 float32, bgR, bgG, bgB uint8, delta int) bool {
	diff := func(a, b uint8) int {
		if a > b {
			return int(a - b)
		}
		return int(b - a)
	}
	for y := int(y0); y < int(y1); y++ {
		for x := int(x0); x < int(x1); x++ {
			r, g, b, _ := tt.Image().At(x, y).RGBA()
			if diff(uint8(r>>8), bgR) > delta || diff(uint8(g>>8), bgG) > delta || diff(uint8(b>>8), bgB) > delta {
				return true
			}
		}
	}
	return false
}

// TestShellTasksSectionOpensLooseDraftAndListsLooseTasks protects the loose
// task flow: the Tasks section exists without projects, its own action opens
// a projectless draft whose first prompt creates the session in the reserved
// loose workspace, and its rows live under Tasks rather than Projects.
func TestShellTasksSectionOpensLooseDraftAndListsLooseTasks(t *testing.T) {
	t.Parallel()
	h := newDesktopHarness(t)
	const draftSession = "ses_0192f3a1-7b1c-7d2e-8f3a-1234567890ab"
	looseID := string(clientcore.LooseWorkspaceID)
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions", http.StatusCreated, fmt.Sprintf(
		`{"id":%q,"workspaceID":%q,"directory":"/tasks","title":"","status":"idle","created":10,"updated":10}`,
		draftSession, looseID))
	h.fake.setSync(draftSession, fmt.Sprintf(`{
	  "session": {"id":%q,"workspaceID":%q,"directory":"/tasks","title":"Loose errand","status":"idle","depth":0,"created":10,"updated":10},
	  "watermark": 3,
	  "messages": [{"id":"msg_0192f3a1-7b1c-7d2e-8f3a-1234567890ac","role":"user","text":"loose errand","status":"complete","created":10}],
	  "inbox": [], "questions": [], "todos": [], "compactions": []
	}`, draftSession, looseID))
	h.tt.Frame()

	if !h.tt.HasText("Tasks") {
		t.Fatalf("the sidebar has no Tasks section: %q", h.tt.Texts())
	}
	if !h.tt.HasText("No tasks yet") {
		t.Errorf("the empty Tasks section has no hint: %q", h.tt.Texts())
	}
	if err := h.tt.Click("New task"); err != nil {
		t.Fatalf("start a loose task: %v", err)
	}
	h.tt.Frame()
	if h.d.draftWorkspace != looseID {
		t.Fatalf("draft workspace = %q, want %q", h.d.draftWorkspace, looseID)
	}
	if _, ok := h.tt.Access("Project: repo"); ok {
		t.Error("a loose task draft showed a project chip")
	}
	before := h.fake.postHits("/sessions")
	if err := h.tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the loose draft composer: %v", err)
	}
	h.tt.Type("loose errand")
	h.tt.Key(0, ui.KeyEnter)
	awaitPanel(t, h, func(_ *ui.Tester) bool {
		return h.fake.postHits("/sessions") == before+1
	}, "the loose draft to create its session")
	if body := h.fake.lastPost("/sessions"); !strings.Contains(body, `"workspaceID":"`+looseID+`"`) {
		t.Errorf("the loose task created a session outside the loose workspace: %s", body)
	}

	const projectSession = "ses_0192f3a1-7b1c-7d2e-8f3a-1234567890ad"
	h.fake.setSummaries(fmt.Sprintf(`{"items":[
	  {"id":%q,"workspaceID":%q,"directory":"/repo","title":"Project errand","status":"idle","depth":0,"created":5,"updated":20},
	  {"id":%q,"workspaceID":%q,"directory":"/tasks","title":"Loose errand","status":"idle","depth":0,"created":6,"updated":30}
	]}`, projectSession, wireWorkspace, draftSession, looseID))
	refreshSidebar(t, h)
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.Access("Session Loose errand")
		return ok
	}, "the loose task row")
	tasks, ok := h.tt.Find("Tasks")
	if !ok {
		t.Fatalf("the Tasks header is missing: %q", h.tt.Texts())
	}
	looseRow, ok := h.tt.Access("Session Loose errand")
	if !ok || looseRow.Bounds.Y <= tasks.Y {
		t.Errorf("the loose session row is not under Tasks: row=%+v header=%+v", looseRow.Bounds, tasks)
	}
	projectRow, ok := h.tt.Access("Session Project errand")
	if !ok || projectRow.Bounds.Y >= tasks.Y {
		t.Errorf("the project session row is not above Tasks: row=%+v header=%+v", projectRow.Bounds, tasks)
	}

	// A title filter keeps a matching loose task and hides unrelated project
	// rows without reporting an empty project match.
	h.d.filter = "Loose"
	h.tt.Frame()
	if _, ok := h.tt.Access("Session Loose errand"); !ok {
		t.Errorf("the loose task vanished under a matching filter: %q", h.tt.Texts())
	}
	if _, ok := h.tt.Access("Session Project errand"); ok {
		t.Errorf("an unrelated project session survived the filter: %q", h.tt.Texts())
	}
	if h.tt.HasText("No projects or sessions match") {
		t.Errorf("the sidebar reported no matches while a loose task matched: %q", h.tt.Texts())
	}
	h.d.filter = "nothing-matches"
	h.tt.Frame()
	if !h.tt.HasText("No projects or sessions match") {
		t.Errorf("the sidebar lost its empty filter state: %q", h.tt.Texts())
	}
}
