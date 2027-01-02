package ui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// The project editor modal is a two-state dialog: form (name + source folders
// + primary badge) and an embedded server directory browser that appends to
// draft roots on Choose and returns to the form. Nothing reaches the server
// until Create / Save.

func clickRoleButton(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleButton, label)
	if !ok || info.Bounds.W <= 0 || info.Bounds.H <= 0 {
		t.Fatalf("no visible button with accessible name %q: %q", label, tt.Texts())
	}
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	tt.Frame()
}

func openBrowseSubView(t *testing.T, h *desktopHarness) {
	t.Helper()
	label := "Choose folder"
	if h.d.projectEditor != nil && len(h.d.projectEditor.Roots) > 0 {
		label = "Add folder"
	}
	clickRoleButton(t, h.tt, label)
}

func TestProjectEditorCreatesMultiRootProjectFromBrowser(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute("GET", "/api/v1/server/directories", 200,
		`{"path":"/home/server","home":"/home/server","items":[`+
			`{"name":"project-alpha","path":"/home/server/project-alpha","symlink":false},`+
			`{"name":"project-beta","path":"/home/server/project-beta","symlink":false}],"truncated":false}`)
	created := `{"id":"ws_0192f3a1-7b1c-7d2e-8f3a-123456789abc","root":"/home/server/project-alpha",` +
		`"roots":[{"root":"/home/server/project-alpha","isPrimary":true},{"root":"/home/server/project-beta","isPrimary":false}],` +
		`"name":"project-alpha","revision":1,"created":6}`
	h.fake.setRoute("POST", "/api/v1/workspaces", 201, created)
	h.fake.setRoute("GET", "/api/v1/workspaces/ws_0192f3a1-7b1c-7d2e-8f3a-123456789abc/overview", 200,
		`{"workspace":`+created+`,"sessions":0,"activeExecutions":0,"jobs":0,"ptys":0,"worktrees":0}`)

	h.d.quickAddWorkspace()
	h.tt.Frame()
	// Opening create shows the form, not a directory browser, and creates nothing.
	if !h.d.workspaceDialog || h.d.projectEditor == nil || len(h.d.projectEditor.Roots) != 0 {
		t.Fatalf("quickAddWorkspace did not open an empty editor draft: %+v", h.d.projectEditor)
	}
	if !h.tt.HasText("Create project") {
		t.Fatalf("missing Create project title: %q", h.tt.Texts())
	}
	if _, ok := h.tt.AccessByRole(ui.RoleTextField, "Folder path"); ok {
		t.Errorf("the editor takes a typed folder path: %q", h.tt.Texts())
	}

	// Add first folder via browser sub-view.
	openBrowseSubView(t, h)
	awaitSettings(t, h.tt, func() bool { return h.tt.HasText("project-alpha") }, "the server's folder list")
	if err := h.tt.Click("project-alpha"); err != nil {
		t.Fatalf("select first folder row: %v", err)
	}
	h.tt.Frame()
	openBrowseSubViewChoose(t, h)
	if h.d.projectEditor.Browsing || !containsStringUI(h.d.projectEditor.Roots, "/home/server/project-alpha") {
		t.Fatalf("after choosing first folder draft = %+v", h.d.projectEditor)
	}
	h.tt.Frame()

	// Add second folder; first stays primary.
	openBrowseSubView(t, h)
	awaitSettings(t, h.tt, func() bool { return h.tt.HasText("project-beta") }, "the folder list again")
	if err := h.tt.Click("project-beta"); err != nil {
		t.Fatalf("select second folder row: %v", err)
	}
	h.tt.Frame()
	openBrowseSubViewChoose(t, h)
	h.tt.Frame()

	draft := h.d.projectEditor
	if len(draft.Roots) != 2 || draft.Primary != "/home/server/project-alpha" || draft.Browsing {
		t.Fatalf("draft after two adds = %+v, want roots [A,B] and primary A", draft)
	}
	// Set primary B via row action label.
	if err := h.tt.Click("Set as primary: /home/server/project-beta"); err != nil {
		t.Fatalf("click Set as primary for B: %v", err)
	}
	h.tt.Frame()
	if h.d.projectEditor.Primary != "/home/server/project-beta" {
		t.Errorf("draft primary after Set as primary = %q, want B", h.d.projectEditor.Primary)
	}
	// Nothing posted yet.
	if h.fake.lastPost("/workspaces") != "" {
		t.Errorf("roots changed were persisted before Create was pressed: %s", h.fake.lastPost("/workspaces"))
	}

	// Save / Create project (button label is "Create project" — click by button role or exact candidate).
	clickRoleButton(t, h.tt, "Create project")

	awaitSettings(t, h.tt, func() bool {
		body := h.fake.lastPost("/workspaces")
		return strings.Contains(body, `"roots":["/home/server/project-alpha","/home/server/project-beta"]`) &&
			strings.Contains(body, `"primaryRoot":"/home/server/project-beta"`)
	}, "the multi-root workspace create to reach the server")
	h.tt.Frame()
	h.d.mu.Lock()
	openAfterCreate := h.d.workspaceDialog || h.d.projectEditor != nil
	h.d.mu.Unlock()
	if openAfterCreate {
		t.Error("the editor stayed open after Create")
	}
	body := h.fake.lastPost("/workspaces")
	if strings.Contains(body, `"name":"`) {
		t.Errorf("untouched name field pinned a custom name: %s", body)
	}
}

func openBrowseSubViewChoose(t *testing.T, h *desktopHarness) {
	t.Helper()
	clickRoleButton(t, h.tt, "Choose folder")
}

func containsStringUI(items []string, s string) bool {
	for _, item := range items {
		if item == s {
			return true
		}
	}
	return false
}

func TestProjectEditorRemovePrimaryFallsBackAndEscapeCloses(t *testing.T) {
	h := newDesktopHarness(t)
	server, _, _ := h.d.activeServer()
	ws := server.Workspaces()[0]
	ws.Roots = []clientcore.WorkspaceRoot{
		{Root: "/repo", IsPrimary: true},
		{Root: "/repo-side", IsPrimary: false},
	}
	h.d.openProjectEditorEdit(ws)
	h.tt.Frame()
	if h.d.projectEditor == nil || len(h.d.projectEditor.Roots) != 2 {
		t.Fatalf("edit draft roots = %+v", h.d.projectEditor)
	}
	if err := h.tt.Click("Remove folder: /repo"); err != nil {
		t.Fatalf("remove primary A: %v", err)
	}
	h.tt.Frame()
	if h.d.projectEditor.Primary != "/repo-side" || len(h.d.projectEditor.Roots) != 1 {
		t.Errorf("after removing primary A draft = %+v, want sole B primary", h.d.projectEditor)
	}
	if err := h.tt.Click("Remove folder: /repo-side"); err != nil {
		t.Fatalf("remove remaining root: %v", err)
	}
	h.tt.Frame()
	if len(h.d.projectEditor.Roots) != 0 || h.d.projectEditor.Primary != "" {
		t.Errorf("after removing all roots draft = %+v, want 0 roots", h.d.projectEditor)
	}
	// 0-root draft shows the large Choose folder block again; Escape closes and resets state.
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()
	if h.d.workspaceDialog || h.d.projectEditor != nil || h.d.workspaceBrowse != nil {
		t.Errorf("Escape did not clean up the editor: dialog=%v draft=%v", h.d.workspaceDialog, h.d.projectEditor)
	}
}

func TestProjectPickerReportsLoadFailureAndRetries(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute("GET", "/api/v1/server/directories", 500,
		`{"error":{"type":"internal","code":"internal","message":"the folder is unreadable"}}`)
	h.d.quickAddWorkspace()
	h.d.startProjectEditorBrowse()
	awaitSettings(t, h.tt, func() bool { return h.tt.HasText("Could not open") },
		"the folder load failure")
	if !h.tt.HasText("the folder is unreadable") {
		t.Errorf("the load failure lost the server's reason: %q", h.tt.Texts())
	}

	h.fake.setRoute("GET", "/api/v1/server/directories", 200,
		`{"path":"/home/server","home":"/home/server","items":[`+
			`{"name":"project-alpha","path":"/home/server/project-alpha","symlink":false}],"truncated":false}`)
	if err := h.tt.Click("Try again"); err != nil {
		t.Fatalf("retry the folder load: %v", err)
	}
	awaitSettings(t, h.tt, func() bool { return h.tt.HasText("project-alpha") },
		"the folder list after a retry")
	if h.tt.HasText("Could not open") {
		t.Errorf("the failure notice outlived the retry: %q", h.tt.Texts())
	}
}

func TestProjectPickerRevealsHiddenFolders(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute("GET", "/api/v1/server/directories", 200,
		`{"path":"/home/server","home":"/home/server","items":[`+
			`{"name":"project-alpha","path":"/home/server/project-alpha","symlink":false},`+
			`{"name":".secret","path":"/home/server/.secret","symlink":false}],"truncated":false}`)

	h.d.quickAddWorkspace()
	h.d.startProjectEditorBrowse()
	awaitSettings(t, h.tt, func() bool { return h.tt.HasText("project-alpha") },
		"the server's folder list")
	if h.tt.HasText(".secret") {
		t.Error("a hidden folder is listed before Show hidden folders")
	}
	if err := h.tt.Click("Show hidden folders"); err != nil {
		t.Fatalf("reveal hidden folders: %v", err)
	}
	h.tt.Frame()
	if !h.tt.HasText(".secret") {
		t.Errorf("the hidden folder stayed hidden: %q", h.tt.Texts())
	}
}

func TestProjectPickerKeyboardSelectsAndOpensFolders(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute("GET", "/api/v1/server/directories", 200,
		`{"path":"/home/server","home":"/home/server","items":[`+
			`{"name":"project-alpha","path":"/home/server/project-alpha","symlink":false},`+
			`{"name":"project-beta","path":"/home/server/project-beta","symlink":false}],"truncated":false}`)

	h.d.quickAddWorkspace()
	h.d.startProjectEditorBrowse()
	awaitSettings(t, h.tt, func() bool { return h.tt.HasText("project-alpha") },
		"the server's folder list")
	if err := h.tt.Click("project-alpha"); err != nil {
		t.Fatalf("focus the folder list: %v", err)
	}
	h.tt.Frame()

	h.tt.Key(0, ui.KeyDown)
	h.tt.Frame()
	if got := h.d.workspaceSelectedPath; got != "/home/server/project-beta" {
		t.Fatalf("Down chose %q, want the next folder", got)
	}

	before := h.fake.getHits("/api/v1/server/directories")
	h.tt.Key(0, ui.KeyEnter)
	awaitSettings(t, h.tt, func() bool {
		return h.fake.getHits("/api/v1/server/directories") > before
	}, "Enter opening the chosen folder")
	if got := h.d.workspaceSelectedPath; got != "/home/server" {
		t.Errorf("the opened folder is not the selection: %q", got)
	}
}

func TestProjectPickerVirtualizesLongFolderLists(t *testing.T) {
	h := newDesktopHarness(t)
	var items []string
	for i := range 300 {
		name := fmt.Sprintf("bulk-%03d", i)
		items = append(items, fmt.Sprintf(
			`{"name":%q,"path":"/home/server/%s","symlink":false}`, name, name))
	}
	h.fake.setRoute("GET", "/api/v1/server/directories", 200,
		`{"path":"/home/server","home":"/home/server","items":[`+
			strings.Join(items, ",")+`],"truncated":false}`)

	h.d.quickAddWorkspace()
	h.d.startProjectEditorBrowse()
	awaitSettings(t, h.tt, func() bool { return h.tt.HasText("bulk-000") },
		"the first folders of a long directory")
	built := 0
	for _, text := range h.tt.Texts() {
		if strings.Contains(text, "bulk-") {
			built++
		}
	}
	if built == 0 {
		t.Fatalf("no folder row was built: %q", h.tt.Texts())
	}
	if built >= 100 {
		t.Errorf("%d of 300 folder rows were built, want only those in view", built)
	}
}
