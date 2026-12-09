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
	if !h.tt.HasText(`Delete “repo”?`) {
		t.Fatalf("the confirmation did not name the project: %q", h.tt.Texts())
	}
	if err := h.tt.Click("Delete"); err != nil {
		t.Fatalf("confirm the project delete: %v", err)
	}
	awaitPanel(t, h, func(_ *ui.Tester) bool {
		return h.fake.deleteHits("/"+wireWorkspace) == 1
	}, "the project delete to reach the server")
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
	if !h.tt.HasText(`Delete “Side quest”?`) {
		t.Fatalf("the confirmation did not name the session: %q", h.tt.Texts())
	}
	if err := h.tt.Click("Delete"); err != nil {
		t.Fatalf("confirm the session delete: %v", err)
	}
	awaitPanel(t, h, func(_ *ui.Tester) bool {
		return h.fake.deleteHits("/"+sessionID) == 1
	}, "the session delete to reach the server")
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

func TestShellSidebarNewSessionUsesTheCurrentProject(t *testing.T) {
	h := newDesktopHarness(t)
	h.tt.Frame()
	before := h.fake.postHits("/sessions")
	if err := h.tt.Click("New session"); err != nil {
		t.Fatalf("start a session: %v", err)
	}
	awaitPanel(t, h, func(_ *ui.Tester) bool {
		return h.fake.postHits("/sessions") == before+1
	}, "the new session request")
	if body := h.fake.lastPost("/sessions"); !strings.Contains(body, `"workspaceID":"`+wireWorkspace+`"`) {
		t.Errorf("the new session used the wrong project: %s", body)
	}
	if h.d.sessionCreating {
		t.Errorf("the new-session action stayed busy after the response")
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

func TestSidebarThemeMatchesZCode(t *testing.T) {
	light := sidebarTheme(ui.LightTheme())
	if light.Background != ui.Hex("#f0f0f0") || light.Text != ui.Hex("#171717") ||
		light.Accent != ui.Hex("#000000") || light.Danger != ui.Hex("#e03131") {
		t.Errorf("the light sidebar drifted from Zai Light: %+v", light)
	}
	dark := sidebarTheme(ui.DarkTheme())
	if dark.Background != ui.Hex("#161616") || dark.Text != ui.Hex("#f5f5f5") ||
		dark.Accent != ui.Hex("#ffffff") || dark.Danger != ui.Hex("#ff5c5c") {
		t.Errorf("the dark sidebar drifted from Zai Dark: %+v", dark)
	}
	if sidebarMenuColor(true) != ui.Hex("#2b2b2b") || sidebarMenuColor(false) != ui.Hex("#ffffff") {
		t.Errorf("the menu surfaces drifted from ZCode")
	}
}
