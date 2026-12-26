package ui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

// The add-project picker is a modal over the main window: it lists the
// server's folders, keeps the clicked one selected, and registers exactly
// that path.
func TestProjectPickerBrowsesAndAddsAFolder(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute("GET", "/api/v1/server/directories", 200,
		`{"path":"/home/server","home":"/home/server","items":[`+
			`{"name":"project-alpha","path":"/home/server/project-alpha","symlink":false},`+
			`{"name":"project-beta","path":"/home/server/project-beta","symlink":false}],"truncated":false}`)
	created := `{"id":"ws_0192f3a1-7b1c-7d2e-8f3a-123456789abc","root":"/home/server/project-alpha","name":"project-alpha","revision":1,"created":6}`
	h.fake.setRoute("POST", "/api/v1/workspaces", 201, created)
	h.fake.setRoute("GET", "/api/v1/workspaces/ws_0192f3a1-7b1c-7d2e-8f3a-123456789abc/overview", 200,
		`{"workspace":`+created+`,"sessions":0,"activeExecutions":0,"jobs":0,"ptys":0,"worktrees":0}`)

	h.d.quickAddWorkspace()
	awaitSettings(t, h.tt, func() bool { return h.tt.HasText("project-alpha") },
		"the server's folder list")
	if !h.tt.HasText("/home/server") {
		t.Errorf("the picker does not name the folder it opened: %q", h.tt.Texts())
	}
	// The folder always comes from the list: the dialog has no path field.
	if _, ok := h.tt.AccessByRole(ui.RoleTextField, "Folder path"); ok {
		t.Errorf("the picker still takes a folder path as typed text: %q", h.tt.Texts())
	}

	if err := h.tt.Click("project-alpha"); err != nil {
		t.Fatalf("select a folder: %v", err)
	}
	h.tt.Frame()
	if got := h.d.workspaceSelectedPath; got != "/home/server/project-alpha" {
		t.Fatalf("the selection = %q, want the clicked folder", got)
	}
	if !h.tt.HasText("/home/server/project-alpha") {
		t.Errorf("the footer does not show the selected path: %q", h.tt.Texts())
	}

	if err := h.tt.Click("Add project"); err != nil {
		t.Fatalf("add the project: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return strings.Contains(h.fake.lastPost("/workspaces"), `"root":"/home/server/project-alpha"`)
	}, "the workspace registration")
	h.tt.Frame()
	if h.d.workspaceDialog {
		t.Error("the picker stayed open after the project was added")
	}
	if h.tt.HasText("Choose a project folder") {
		t.Errorf("the picker's title outlived the dialog: %q", h.tt.Texts())
	}
}

// Escape dismisses the picker the way a dialog should, and the next open
// starts from a clean selection rather than the dismissed one.
func TestProjectPickerClosesOnEscape(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute("GET", "/api/v1/server/directories", 200,
		`{"path":"/home/server","home":"/home/server","items":[`+
			`{"name":"project-alpha","path":"/home/server/project-alpha","symlink":false}],"truncated":false}`)

	h.d.quickAddWorkspace()
	awaitSettings(t, h.tt, func() bool { return h.tt.HasText("project-alpha") },
		"the server's folder list")
	if err := h.tt.Click("project-alpha"); err != nil {
		t.Fatalf("select a folder: %v", err)
	}
	h.tt.Frame()

	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()
	if h.d.workspaceDialog {
		t.Error("Escape did not close the picker")
	}
	if h.d.workspaceSelectedPath != "" || h.d.workspaceBrowse != nil {
		t.Errorf("the dismissed picker kept its listing: selected %q, listing %v",
			h.d.workspaceSelectedPath, h.d.workspaceBrowse != nil)
	}
	if h.tt.HasText("Choose a project folder") {
		t.Errorf("the picker's title outlived Escape: %q", h.tt.Texts())
	}
}

// A failed listing names the folder, keeps the server's reason, and the
// retry it offers actually loads the folder on the next try.
func TestProjectPickerReportsLoadFailureAndRetries(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute("GET", "/api/v1/server/directories", 500,
		`{"error":{"type":"internal","code":"internal","message":"the folder is unreadable"}}`)
	h.d.quickAddWorkspace()
	awaitSettings(t, h.tt, func() bool { return h.tt.HasText("Could not open") },
		"the folder load failure")
	if !h.tt.HasText("the folder is unreadable") {
		t.Errorf("the load failure lost the server's reason: %q", h.tt.Texts())
	}
	if !h.tt.HasText("Try again") {
		t.Errorf("the load failure offers no next step: %q", h.tt.Texts())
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

// Hidden folders stay out of the list until the eye is toggled; the eye's
// label and icon name the action, not just the color.
func TestProjectPickerRevealsHiddenFolders(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute("GET", "/api/v1/server/directories", 200,
		`{"path":"/home/server","home":"/home/server","items":[`+
			`{"name":"project-alpha","path":"/home/server/project-alpha","symlink":false},`+
			`{"name":".secret","path":"/home/server/.secret","symlink":false}],"truncated":false}`)

	h.d.quickAddWorkspace()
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

// The virtual list is one keyboard stop: the arrows move the choice and
// Enter opens the chosen folder, so the picker needs no pointer at all.
func TestProjectPickerKeyboardSelectsAndOpensFolders(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute("GET", "/api/v1/server/directories", 200,
		`{"path":"/home/server","home":"/home/server","items":[`+
			`{"name":"project-alpha","path":"/home/server/project-alpha","symlink":false},`+
			`{"name":"project-beta","path":"/home/server/project-beta","symlink":false}],"truncated":false}`)

	h.d.quickAddWorkspace()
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

// A directory past the virtualization threshold builds only the rows in
// view, so a thousand-entry folder costs what a small one does (PERF-02).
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
