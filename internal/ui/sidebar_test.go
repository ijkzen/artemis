package ui

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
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
	if !h.d.rightOpen || h.d.rightTab != 0 || h.d.filesWorkspace() != wireWorkspace {
		t.Errorf("the project files panel has the wrong target: open=%v tab=%d workspace=%q",
			h.d.rightOpen, h.d.rightTab, h.d.filesWorkspace())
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
	if !h.tt.HasText("The session joins the list after you send the first message.") {
		t.Fatalf("the draft view is missing its hint: %q", h.tt.Texts())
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
	if h.d.composer.draft != "keep this draft" {
		t.Errorf("the failed send lost the draft: %q", h.d.composer.draft)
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
