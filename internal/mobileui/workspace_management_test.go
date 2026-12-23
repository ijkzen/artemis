package mobileui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// waitMobileWorkspace frames until cond holds, bounded so a broken sheet
// fails instead of hanging the suite.
func waitMobileWorkspace(t *testing.T, tt *ui.Tester, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s: %q", what, tt.Texts())
		}
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
}

// The Add project sheet names its one task in user vocabulary, exposes a
// labelled folder path field whose caption focuses the input, and keeps its
// primary action disabled until a folder is given. Touch targets and
// placement invariants ride the audit fixtures.
func TestMobileAddProjectSheetCopyAndDisabledGuard(t *testing.T) {
	h := newMobileHarness(t)
	h.tt.SetSize(320, 844)
	h.openWorkspacesPage()
	if err := h.tt.Click("Add project"); err != nil {
		t.Fatalf("open Add project: %v", err)
	}
	overlaySettle(h.tt)
	tt := h.tt

	if _, ok := tt.AccessByRole(ui.RoleDialog, "Add project"); !ok {
		t.Fatalf("the sheet is not titled Add project: %q", tt.Texts())
	}
	for _, gone := range []string{"Project management", "Browse server directories", "Submit project"} {
		if tt.HasText(gone) {
			t.Errorf("the sheet still shows implementation jargon %q", gone)
		}
	}
	if !tt.HasText("Choose an existing folder on Build box. The folder stays where it is.") {
		t.Errorf("the sheet does not explain where folders live: %q", tt.Texts())
	}
	caption, ok := tt.Access("Folder path")
	if !ok || caption.Role != ui.RoleText {
		t.Fatalf("the visible Folder path caption is missing: %+v", caption)
	}
	input, ok := tt.AccessByRole(ui.RoleTextField, "Folder path")
	if !ok {
		t.Fatalf("the Folder path input has no accessible name: %q", tt.Texts())
	}
	if input.Placeholder != "/path/to/project" {
		t.Errorf("input placeholder = %q, want /path/to/project", input.Placeholder)
	}
	// Tapping the visible caption focuses the input, as a native label does.
	tt.ClickAt(caption.Bounds.X+4, caption.Bounds.Y+caption.Bounds.H/2)
	tt.Frame()
	if input, _ = tt.AccessByRole(ui.RoleTextField, "Folder path"); !input.Focused {
		t.Error("tapping the Folder path caption did not focus the input")
	}
	primary := mobileSheetButton(t, tt, "Add project")
	if !primary.Disabled {
		t.Error("Add project is enabled with an empty folder path")
	}
	clickMobileSheetButton(t, tt, "Add project")
	tt.Frame()
	if h.fake.postHits("/workspaces") != 0 {
		t.Error("a disabled Add project still submitted")
	}
}

func TestMobileAddProjectBrowsesAndSelectsFolders(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()
	h.fake.setRoute("GET", "/api/v1/server/directories", 200,
		`{"path":"/home/server","home":"/home/server","parent":"/home","items":[`+
			`{"name":"project-alpha","path":"/home/server/project-alpha","symlink":false},`+
			`{"name":"project-beta","path":"/home/server/project-beta","symlink":false},`+
			`{"name":".secret","path":"/home/server/.secret","symlink":false}],"truncated":false}`)
	created := `{"id":"ws_0192f3a1-7b1c-7d2e-8f3a-123456789abc","root":"/home/server/project-beta","name":"project-beta","revision":1,"created":6}`
	h.fake.setRoute("POST", "/api/v1/workspaces", 201, created)
	h.fake.setRoute("GET", "/api/v1/workspaces/ws_0192f3a1-7b1c-7d2e-8f3a-123456789abc/overview", 200,
		`{"workspace":`+created+`,"sessions":0,"activeExecutions":0,"jobs":0,"ptys":0,"worktrees":0}`)

	if err := h.tt.Click("Add project"); err != nil {
		t.Fatalf("open Add project: %v", err)
	}
	overlaySettle(h.tt)
	if err := h.tt.Click("Browse folders"); err != nil {
		t.Fatalf("open the folder browser: %v", err)
	}
	waitMobileText(t, h.tt, "project-alpha")
	overlaySettle(h.tt)
	if h.tt.HasText(".secret") {
		t.Error("a hidden folder showed before Show hidden folders")
	}
	if err := h.tt.Click("Show hidden folders"); err != nil {
		t.Fatalf("show hidden folders: %v", err)
	}
	h.tt.Frame()
	if !h.tt.HasText(".secret") {
		t.Error("Show hidden folders did not reveal .secret")
	}
	if err := h.tt.Click("Hide hidden folders"); err != nil {
		t.Fatalf("hide hidden folders: %v", err)
	}
	h.tt.Frame()

	if err := h.tt.Click("project-alpha"); err != nil {
		t.Fatalf("select project-alpha: %v", err)
	}
	h.tt.Frame()
	if got := h.m.workspaceRootDraft; got != "/home/server/project-alpha" {
		t.Fatalf("selecting project-alpha set path %q", got)
	}
	input, _ := h.tt.AccessByRole(ui.RoleTextField, "Folder path")
	if input.Value != "/home/server/project-alpha" {
		t.Errorf("the path input shows %q, want /home/server/project-alpha", input.Value)
	}

	// The trailing chevron opens the folder without a double-click.
	h.fake.setRoute("GET", "/api/v1/server/directories", 200,
		`{"path":"/home/server/project-alpha","home":"/home/server","parent":"/home/server","items":[`+
			`{"name":"cmd","path":"/home/server/project-alpha/cmd","symlink":false}],"truncated":false}`)
	if err := h.tt.Click("Open project-alpha"); err != nil {
		t.Fatalf("open project-alpha: %v", err)
	}
	waitMobileText(t, h.tt, "cmd")
	if h.tt.HasText("project-beta") {
		t.Error("the browser kept the parent folder's rows after opening project-alpha")
	}
	h.fake.setRoute("GET", "/api/v1/server/directories", 200,
		`{"path":"/home/server","home":"/home/server","parent":"/home","items":[`+
			`{"name":"project-alpha","path":"/home/server/project-alpha","symlink":false},`+
			`{"name":"project-beta","path":"/home/server/project-beta","symlink":false}],"truncated":false}`)
	if err := h.tt.Click("Go to parent folder"); err != nil {
		t.Fatalf("go up: %v", err)
	}
	waitMobileText(t, h.tt, "project-beta")
	if got := h.m.workspaceRootDraft; got != "/home/server" {
		t.Fatalf("going up set path %q, want /home/server", got)
	}

	if err := h.tt.Click("project-beta"); err != nil {
		t.Fatalf("select project-beta: %v", err)
	}
	h.tt.Frame()
	clickMobileSheetButton(t, h.tt, "Add project")
	waitMobileWorkspace(t, h.tt, func() bool { return h.fake.postHits("/workspaces") == 1 }, "registration")
	if body := h.fake.lastPost("/workspaces"); !strings.Contains(body, `"root":"/home/server/project-beta"`) {
		t.Errorf("registration body = %q", body)
	}
}

// A failed registration shows the server's reason inline in the field's
// alert, marks the input invalid, and keeps the typed path; a failed browse
// offers Try again, which reloads the list and clears the error.
func TestMobileAddProjectErrorsStayInlineAndRetry(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()
	h.fake.setRoute("POST", "/api/v1/workspaces", 400,
		`{"error":{"type":"invalid_request","code":"invalid_path","message":"path must name an existing readable directory"}}`)

	if err := h.tt.Click("Add project"); err != nil {
		t.Fatalf("open Add project: %v", err)
	}
	overlaySettle(h.tt)
	if err := h.tt.Click("Folder path"); err != nil {
		t.Fatalf("focus Folder path: %v", err)
	}
	h.tt.Type("/missing")
	h.tt.Frame()
	clickMobileSheetButton(t, h.tt, "Add project")
	waitMobileText(t, h.tt, "Could not add the project: path must name an existing readable directory")
	input, ok := h.tt.AccessByRole(ui.RoleTextField, "Folder path")
	if !ok || !input.Invalid {
		t.Fatalf("the failed path input is not marked invalid: %+v", input)
	}
	if input.Value != "/missing" {
		t.Errorf("the failed registration lost the draft: %q", input.Value)
	}
	if !h.m.workspaceEditorOpen {
		t.Error("a failed registration closed the sheet")
	}

	// A failed directory listing offers Try again in place.
	h.fake.setRoute("GET", "/api/v1/server/directories", 500,
		`{"error":{"type":"internal","code":"internal","message":"the folder is unreadable"}}`)
	if err := h.tt.Click("Browse folders"); err != nil {
		t.Fatalf("open the folder browser: %v", err)
	}
	waitMobileText(t, h.tt, "the folder is unreadable")
	if !h.tt.HasText("Could not open /missing.") {
		t.Errorf("the browse error does not name the failed path: %q", h.tt.Texts())
	}
	h.fake.setRoute("GET", "/api/v1/server/directories", 200,
		`{"path":"/home/server","home":"/home/server","items":[`+
			`{"name":"recovered","path":"/home/server/recovered","symlink":false}],"truncated":false}`)
	if err := h.tt.Click("Try again"); err != nil {
		t.Fatalf("retry the folder load: %v", err)
	}
	waitMobileText(t, h.tt, "recovered")
	if h.tt.HasText("the folder is unreadable") {
		t.Error("the browse error outlived a successful retry")
	}
}

// Escape and Cancel dismiss the sheet and drop its draft; Cancel inside a
// project's Rename form returns to its overview rather than losing context.
func TestMobileWorkspaceEditorDismissalAndCancel(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()
	if err := h.tt.Click("Add project"); err != nil {
		t.Fatalf("open Add project: %v", err)
	}
	overlaySettle(h.tt)
	if err := h.tt.Click("Folder path"); err != nil {
		t.Fatalf("focus Folder path: %v", err)
	}
	h.tt.Type("/tmp/abandoned")
	h.tt.Frame()
	h.tt.Key(0, ui.KeyEscape)
	overlaySettle(h.tt)
	if h.m.workspaceEditorOpen || h.m.workspaceMode != "" {
		t.Fatalf("Escape left the sheet in (%v, %q)", h.m.workspaceEditorOpen, h.m.workspaceMode)
	}

	if err := h.tt.Click("Add project"); err != nil {
		t.Fatalf("reopen Add project: %v", err)
	}
	overlaySettle(h.tt)
	if input, _ := h.tt.AccessByRole(ui.RoleTextField, "Folder path"); input.Value != "" {
		t.Errorf("reopening kept the abandoned draft %q", input.Value)
	}
	clickMobileSheetButton(t, h.tt, "Cancel")
	overlaySettle(h.tt)
	if h.m.workspaceEditorOpen {
		t.Error("Cancel did not close Add project")
	}

	h.fake.setRoute("GET", "/api/v1/workspaces/"+wireWorkspace+"/overview", 200,
		`{"workspace":{"id":"`+wireWorkspace+`","root":"/repo","name":"repo","revision":1,"created":6},"sessions":1,"activeExecutions":0,"jobs":0,"ptys":0,"worktrees":0}`)
	h.m.openWorkspaceEditor("rename", clientcore.Workspace{ID: wireWorkspace, Root: "/repo", Name: "repo", Revision: 1})
	h.tt.Frame()
	overlaySettle(h.tt)
	clickMobileSheetButton(t, h.tt, "Cancel")
	overlaySettle(h.tt)
	if !h.m.workspaceEditorOpen || h.m.workspaceMode != "overview" {
		t.Fatalf("Cancel from Rename left (%v, %q), want the overview sheet", h.m.workspaceEditorOpen, h.m.workspaceMode)
	}
}

func TestMobileWorkspaceBrowserVirtualizesLongFolderLists(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()
	items := make([]string, 300)
	for i := range items {
		name := fmt.Sprintf("bulk-%03d", i)
		items[i] = fmt.Sprintf(`{"name":%q,"path":"/home/server/%s","symlink":false}`, name, name)
	}
	h.fake.setRoute("GET", "/api/v1/server/directories", 200,
		`{"path":"/home/server","home":"/home/server","items":[`+strings.Join(items, ",")+`],"truncated":false}`)
	if err := h.tt.Click("Add project"); err != nil {
		t.Fatalf("open Add project: %v", err)
	}
	overlaySettle(h.tt)
	if err := h.tt.Click("Browse folders"); err != nil {
		t.Fatalf("open the folder browser: %v", err)
	}
	waitMobileText(t, h.tt, "bulk-000")
	built := 0
	for _, text := range h.tt.Texts() {
		if strings.HasPrefix(text, "bulk-") {
			built++
		}
	}
	if built == 0 || built >= 100 {
		t.Fatalf("built %d of 300 folder rows, want a virtualized window", built)
	}
}

// Switching to 200% text after the sheet and its browser are already open
// keeps both the header and the pinned footer inside the visible sheet
// (A11Y-06), with or without motion.
func TestMobileAddProjectDynamicTextScaleChange(t *testing.T) {
	for _, reduceMotion := range []bool{false, true} {
		h := newMobileHarness(t)
		h.tt.SetSize(320, 844)
		h.openWorkspacesPage()
		h.fake.setRoute("GET", "/api/v1/server/directories", 200,
			`{"path":"/home/server","home":"/home/server","items":[`+
				`{"name":"project-alpha","path":"/home/server/project-alpha","symlink":false},`+
				`{"name":"project-beta","path":"/home/server/project-beta","symlink":false}],"truncated":false}`)
		if err := h.tt.Click("Add project"); err != nil {
			t.Fatalf("open Add project: %v", err)
		}
		overlaySettle(h.tt)
		if err := h.tt.Click("Browse folders"); err != nil {
			t.Fatalf("open the folder browser: %v", err)
		}
		waitMobileText(t, h.tt, "project-beta")
		overlaySettle(h.tt)

		h.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: reduceMotion})
		overlaySettle(h.tt)

		dialog, ok := h.tt.AccessByRole(ui.RoleDialog, "Add project")
		if !ok {
			t.Fatal("the sheet closed on a text-scale change")
		}
		title, ok := h.tt.AccessByRole(ui.RoleHeading, "Add project")
		if !ok || title.Bounds.Y < dialog.Bounds.Y-0.5 {
			t.Errorf("reduceMotion=%v: title %+v is clipped above dialog %+v", reduceMotion, title.Bounds, dialog.Bounds)
		}
		input, _ := h.tt.AccessByRole(ui.RoleTextField, "Folder path")
		browse := mobileSheetButton(t, h.tt, "Browse folders")
		if input.Bounds.Y+browse.Bounds.H > browse.Bounds.Y && browse.Bounds.Y < input.Bounds.Y+input.Bounds.H {
			t.Errorf("reduceMotion=%v: wrapped Browse folders %+v overlaps input %+v", reduceMotion, browse.Bounds, input.Bounds)
		}
		primary := mobileSheetButton(t, h.tt, "Add project")
		cancel := mobileSheetButton(t, h.tt, "Cancel")
		if primary.Bounds.H < 44 || cancel.Bounds.H < 44 {
			t.Errorf("reduceMotion=%v: footer targets under 44 DIP: %+v %+v", reduceMotion, primary.Bounds, cancel.Bounds)
		}
		if cancel.Bounds.Y+cancel.Bounds.H > dialog.Bounds.Y+dialog.Bounds.H+0.5 || cancel.Bounds.Y+cancel.Bounds.H > 844 {
			t.Errorf("reduceMotion=%v: Cancel %+v left dialog %+v", reduceMotion, cancel.Bounds, dialog.Bounds)
		}
	}
}

func TestMobileAddProjectDoubleTapFolderEntersIt(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()
	h.fake.setRoute("GET", "/api/v1/server/directories", 200,
		`{"path":"/home/server","home":"/home/server","parent":"/home","items":[`+
			`{"name":"project-alpha","path":"/home/server/project-alpha","symlink":false}],"truncated":false}`)
	if err := h.tt.Click("Add project"); err != nil {
		t.Fatalf("open Add project: %v", err)
	}
	overlaySettle(h.tt)
	if err := h.tt.Click("Browse folders"); err != nil {
		t.Fatalf("open the folder browser: %v", err)
	}
	waitMobileText(t, h.tt, "project-alpha")
	overlaySettle(h.tt)
	baseline := h.fake.getHits("/api/v1/server/directories")

	row, ok := h.tt.AccessByRole(ui.RoleButton, "project-alpha")
	if !ok {
		t.Fatalf("folder row missing: %q", h.tt.Texts())
	}
	cx, cy := row.Bounds.X+row.Bounds.W/2, row.Bounds.Y+row.Bounds.H/2
	h.tt.ClickAt(cx, cy)
	overlaySettle(h.tt)
	if h.fake.getHits("/api/v1/server/directories") != baseline {
		t.Fatal("a single tap on a folder row navigated into it")
	}
	if got := h.m.workspaceRootDraft; got != "/home/server/project-alpha" {
		t.Fatalf("single tap set path %q, want /home/server/project-alpha", got)
	}
	// Leave the platform's 500ms double-click window so the next two taps
	// are a fresh double tap rather than clicks two and three.
	h.tt.Advance(600 * time.Millisecond)
	h.tt.Frame()

	h.fake.setRoute("GET", "/api/v1/server/directories", 200,
		`{"path":"/home/server/project-alpha","home":"/home/server","parent":"/home/server","items":[`+
			`{"name":"cmd","path":"/home/server/project-alpha/cmd","symlink":false}],"truncated":false}`)
	h.tt.ClickAt(cx, cy)
	h.tt.ClickAt(cx, cy)
	waitMobileText(t, h.tt, "cmd")
	if got := h.m.workspaceRootDraft; got != "/home/server/project-alpha" {
		t.Fatalf("double tap set path %q, want /home/server/project-alpha", got)
	}
}

// waitMobileText frames until the text shows, bounded so a broken fixture
// fails instead of hanging the review run.
func waitMobileText(t *testing.T, tt *ui.Tester, text string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !tt.HasText(text) {
		if time.Now().After(deadline) {
			t.Fatalf("%q never rendered: %q", text, tt.Texts())
		}
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
}
