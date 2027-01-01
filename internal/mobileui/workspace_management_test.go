package mobileui

import (
	"fmt"
	"net/http"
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

const mobileServerHomeListing = `{"path":"/home/server","home":"/home/server","parent":"/home","items":[` +
	`{"name":"project-alpha","path":"/home/server/project-alpha","symlink":false},` +
	`{"name":"project-beta","path":"/home/server/project-beta","symlink":false},` +
	`{"name":".secret","path":"/home/server/.secret","symlink":false}],"truncated":false}`

// mobilePickerHasNoPathField fails when a surface still takes the folder as
// typed text.
func mobilePickerHasNoPathField(t *testing.T, tt *ui.Tester, where string) {
	t.Helper()
	if _, ok := tt.AccessByRole(ui.RoleTextField, "Folder path"); ok {
		t.Errorf("%s still takes a folder path as typed text: %q", where, tt.Texts())
	}
}

// The Add project sheet names its one task in user vocabulary, explains where
// folders live, and takes the folder from the picker alone — it opens the
// server's folders by itself and has no path field — with its primary action
// disabled until a folder is chosen.
func TestMobileAddProjectSheetCopyAndDisabledGuard(t *testing.T) {
	h := newMobileHarness(t)
	h.tt.SetSize(320, 844)
	h.openWorkspacesPage()
	chooseHomeMoreAction(t, h.tt, "Add project")
	overlaySettle(h.tt)
	tt := h.tt

	if _, ok := tt.AccessByRole(ui.RoleDialog, "Create project"); !ok {
		t.Fatalf("the sheet is not titled Create project: %q", tt.Texts())
	}
	mobilePickerHasNoPathField(t, tt, "the Create project sheet")
	// The editor opens as a form (name + 0-root Choose folder block), not an
	// auto-opened browser, and never auto-creates anything.
	if h.fake.getHits("/api/v1/server/directories") != 0 {
		t.Errorf("the editor browsed server folders before Add folder was tapped: %d", h.fake.getHits("/api/v1/server/directories"))
	}
	if h.fake.postHits("/workspaces") != 0 {
		t.Errorf("opening the editor wrote a project")
	}
	// 0-root projects are allowed (ZCode local project rules): Create is armed.
	primary := mobileSheetButton(t, tt, "Create project")
	if primary.Disabled {
		t.Error("Create project should be enabled for a 0-root project")
	}
	// Cancel closes without writing anything.
	clickMobileSheetButton(t, tt, "Cancel")
	overlaySettle(h.tt)
	if h.m.workspaceEditorOpen || h.fake.postHits("/workspaces") != 0 {
		t.Errorf("Cancel left the sheet open or wrote a project: open=%v posts=%d", h.m.workspaceEditorOpen, h.fake.postHits("/workspaces"))
	}
}

func enterMobileEditorBrowse(t *testing.T, h *mobileHarness) {
	t.Helper()
	label := "Choose folder"
	if h.m.projectEditor != nil && len(h.m.projectEditor.Roots) > 0 {
		label = "Add folder"
	}
	tapTouchControl(t, h.tt, label)
	h.tt.Frame()
}

func TestMobileAddProjectBrowsesAndSelectsFolders(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()
	h.fake.setRoute("GET", "/api/v1/server/directories", 200, mobileServerHomeListing)
	created := `{"id":"ws_0192f3a1-7b1c-7d2e-8f3a-123456789abc","root":"/home/server/project-beta","roots":[{"root":"/home/server/project-beta","isPrimary":true}],"name":"project-beta","revision":1,"created":6}`
	h.fake.setRoute("POST", "/api/v1/workspaces", 201, created)
	h.fake.setRoute("GET", "/api/v1/workspaces/ws_0192f3a1-7b1c-7d2e-8f3a-123456789abc/overview", 200,
		`{"workspace":`+created+`,"sessions":0,"activeExecutions":0,"jobs":0,"ptys":0,"worktrees":0}`)

	chooseHomeMoreAction(t, h.tt, "Add project")
	overlaySettle(h.tt)
	enterMobileEditorBrowse(t, h)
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
		t.Fatalf("selecting project-alpha chose %q", got)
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
		t.Error("the picker kept the parent folder's rows after opening project-alpha")
	}
	h.fake.setRoute("GET", "/api/v1/server/directories", 200, mobileServerHomeListing)
	if err := h.tt.Click("Go to parent folder"); err != nil {
		t.Fatalf("go up: %v", err)
	}
	waitMobileText(t, h.tt, "project-beta")
	if got := h.m.workspaceRootDraft; got != "/home/server" {
		t.Fatalf("going up chose %q, want /home/server", got)
	}

	// Choose first folder appends to draft and returns to form.
	if err := h.tt.Click("project-beta"); err != nil {
		t.Fatalf("select project-beta row: %v", err)
	}
	h.tt.Frame()
	clickMobileSheetButton(t, h.tt, "Choose folder")
	h.tt.Frame()
	if h.m.projectEditor == nil || len(h.m.projectEditor.Roots) != 1 || h.m.projectEditor.Primary != "/home/server/project-beta" {
		t.Fatalf("draft after choosing folder = %+v", h.m.projectEditor)
	}
	// Add second folder via browser again.
	h.tt.Frame()
	enterMobileEditorBrowse(t, h)
	waitMobileText(t, h.tt, "project-alpha")
	clickMobileSheetButton(t, h.tt, "Cancel") // cancel browse returns to form
	h.tt.Frame()
	if h.m.projectEditor.Browsing {
		t.Error("browser cancel should return to the form")
	}
	if err := h.tt.Click("Remove folder: /home/server/project-beta"); err != nil {
		t.Fatalf("remove draft root: %v", err)
	}
	h.tt.Frame()

	// Choose project-beta and create: POST carries roots array.
	enterMobileEditorBrowse(t, h)
	waitMobileText(t, h.tt, "project-beta")
	if err := h.tt.Click("project-beta"); err != nil {
		t.Fatal(err)
	}
	h.tt.Frame()
	clickMobileSheetButton(t, h.tt, "Choose folder")
	h.tt.Frame()
	clickMobileSheetButton(t, h.tt, "Create project")
	waitMobileWorkspace(t, h.tt, func() bool { return h.fake.postHits("/workspaces") == 1 }, "registration")
	if body := h.fake.lastPost("/workspaces"); !strings.Contains(body, `"roots":["/home/server/project-beta"]`) {
		t.Errorf("registration body = %q, want roots array", body)
	}
	waitMobileWorkspace(t, h.tt, func() bool { return !h.m.workspaceEditorOpen }, "editor sheet to close after create")
}

// A failed listing offers Try again, which reloads the list and clears the
// error; a failed registration shows the server's reason inline and keeps
// the sheet and the chosen folder, so the next step is the user's.
func TestMobileAddProjectErrorsStayInlineAndRetry(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()
	h.fake.setRoute("GET", "/api/v1/server/directories", 500,
		`{"error":{"type":"internal","code":"internal","message":"the folder is unreadable"}}`)
	h.fake.setRoute("POST", "/api/v1/workspaces", 400,
		`{"error":{"type":"invalid_request","code":"invalid_path","message":"path must name an existing readable directory"}}`)

	chooseHomeMoreAction(t, h.tt, "Add project")
	overlaySettle(h.tt)
	enterMobileEditorBrowse(t, h)
	waitMobileText(t, h.tt, "the folder is unreadable")
	if !h.tt.HasText("Could not open") {
		t.Errorf("the browse error does not say what failed: %q", h.tt.Texts())
	}
	h.fake.setRoute("GET", "/api/v1/server/directories", 200,
		`{"path":"/home/server/recovered","home":"/home/server","parent":"/home/server","items":[],"truncated":false}`)
	if err := h.tt.Click("Try again"); err != nil {
		t.Fatalf("retry the folder load: %v", err)
	}
	waitMobileWorkspace(t, h.tt, func() bool {
		h.m.viewMu.Lock()
		defer h.m.viewMu.Unlock()
		return !h.m.workspaceBrowseBusy && h.m.workspaceRootDraft == "/home/server/recovered"
	}, "the recovered listing to load")
	h.tt.Frame()

	clickMobileSheetButton(t, h.tt, "Choose folder")
	h.tt.Frame()
	if h.m.projectEditor == nil || len(h.m.projectEditor.Roots) != 1 || h.m.projectEditor.Roots[0] != "/home/server/recovered" {
		t.Fatalf("draft root after choosing recovered folder = %+v", h.m.projectEditor)
	}
	clickMobileSheetButton(t, h.tt, "Create project")
	waitMobileText(t, h.tt, "path must name an existing readable directory")
	if !h.m.workspaceEditorOpen {
		t.Error("a failed create closed the editor sheet")
	}
	if len(h.m.projectEditor.Roots) != 1 || h.m.projectEditor.Roots[0] != "/home/server/recovered" {
		t.Errorf("the failed create lost the chosen draft roots: %+v", h.m.projectEditor.Roots)
	}
}

// Escape and Cancel dismiss the sheet and drop its choice; Cancel inside a
// project's Rename form returns to its overview rather than losing context.
func TestMobileWorkspaceEditorDismissalAndCancel(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()
	h.fake.setRoute("GET", "/api/v1/server/directories", 200, mobileServerHomeListing)
	chooseHomeMoreAction(t, h.tt, "Add project")
	overlaySettle(h.tt)
	enterMobileEditorBrowse(t, h)
	waitMobileText(t, h.tt, "project-beta")
	h.tt.Key(0, ui.KeyEscape)
	overlaySettle(h.tt)
	if h.m.workspaceEditorOpen || h.m.workspaceMode != "" {
		t.Fatalf("Escape left the sheet in (%v, %q)", h.m.workspaceEditorOpen, h.m.workspaceMode)
	}
	if h.m.workspaceBrowse != nil || h.m.projectEditor != nil {
		t.Error("Escape kept the dismissed editor's draft or listing")
	}

	chooseHomeMoreAction(t, h.tt, "Add project")
	overlaySettle(h.tt)
	// Fresh editor form starts empty with no path field and 0 roots.
	if _, ok := h.tt.AccessByRole(ui.RoleTextField, "Folder path"); ok {
		t.Errorf("the reopened editor shows a path field: %q", h.tt.Texts())
	}
	if len(h.m.projectEditor.Roots) != 0 {
		t.Errorf("reopened editor kept earlier roots: %v", h.m.projectEditor.Roots)
	}
	clickMobileSheetButton(t, h.tt, "Cancel")
	overlaySettle(h.tt)
	if h.m.workspaceEditorOpen {
		t.Error("Cancel did not close Create project")
	}

	// Legacy "rename" mode entry now redirects into the unified edit editor,
	// and Cancel closes it without writing.
	h.m.openWorkspaceEditor("rename", clientcore.Workspace{ID: wireWorkspace, Root: "/repo", Name: "repo", Revision: 1})
	h.tt.Frame()
	overlaySettle(h.tt)
	if h.m.workspaceMode != "edit" || h.m.projectEditor == nil {
		t.Fatalf("rename mode did not open unified editor: mode=%q", h.m.workspaceMode)
	}
	clickMobileSheetButton(t, h.tt, "Cancel")
	overlaySettle(h.tt)
	if h.m.workspaceEditorOpen {
		t.Error("Cancel from edit editor did not close the sheet")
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
	chooseHomeMoreAction(t, h.tt, "Add project")
	overlaySettle(h.tt)
	enterMobileEditorBrowse(t, h)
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

// Switching to 200% text after the sheet and its picker are already open
// keeps both the header and the pinned footer inside the visible sheet
// (A11Y-06), with or without motion.
func TestMobileAddProjectDynamicTextScaleChange(t *testing.T) {
	for _, reduceMotion := range []bool{false, true} {
		h := newMobileHarness(t)
		h.tt.SetSize(320, 844)
		h.openWorkspacesPage()
		h.fake.setRoute("GET", "/api/v1/server/directories", 200, mobileServerHomeListing)
		chooseHomeMoreAction(t, h.tt, "Add project")
		overlaySettle(h.tt)
		enterMobileEditorBrowse(t, h)
		waitMobileText(t, h.tt, "project-beta")
		overlaySettle(h.tt)

		h.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: reduceMotion})
		overlaySettle(h.tt)

		dialog, ok := h.tt.AccessByRole(ui.RoleDialog, "Choose folder")
		if !ok {
			t.Fatal("the sheet closed on a text-scale change")
		}
		title, ok := h.tt.AccessByRole(ui.RoleHeading, "Choose folder")
		if !ok || title.Bounds.Y < dialog.Bounds.Y-0.5 {
			t.Errorf("reduceMotion=%v: title %+v is clipped above dialog %+v", reduceMotion, title.Bounds, dialog.Bounds)
		}
		primary := mobileSheetButton(t, h.tt, "Choose folder")
		cancel := mobileSheetButton(t, h.tt, "Cancel")
		if primary.Bounds.H < 44 || cancel.Bounds.H < 44 {
			t.Errorf("reduceMotion=%v: footer targets under 44 DIP: %+v %+v", reduceMotion, primary.Bounds, cancel.Bounds)
		}
		if cancel.Bounds.Y+cancel.Bounds.H > dialog.Bounds.Y+dialog.Bounds.H+0.5 || cancel.Bounds.Y+cancel.Bounds.H > 844 {
			t.Errorf("reduceMotion=%v: Cancel %+v left dialog %+v", reduceMotion, cancel.Bounds, dialog.Bounds)
		}
		if primary.Bounds.Y < dialog.Bounds.Y || cancel.Bounds.Y < dialog.Bounds.Y {
			t.Errorf("reduceMotion=%v: a footer button scrolled above the sheet: primary %+v cancel %+v", reduceMotion, primary.Bounds, cancel.Bounds)
		}
	}
}

func TestMobileAddProjectDoubleTapFolderEntersIt(t *testing.T) {
	h := newMobileHarness(t)
	h.openWorkspacesPage()
	h.fake.setRoute("GET", "/api/v1/server/directories", 200,
		`{"path":"/home/server","home":"/home/server","parent":"/home","items":[`+
			`{"name":"project-alpha","path":"/home/server/project-alpha","symlink":false}],"truncated":false}`)
	chooseHomeMoreAction(t, h.tt, "Add project")
	overlaySettle(h.tt)
	enterMobileEditorBrowse(t, h)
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
		t.Fatalf("single tap chose %q, want /home/server/project-alpha", got)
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
		t.Fatalf("double tap chose %q, want /home/server/project-alpha", got)
	}
}

// The Projects settings page is a listing whose top-bar + pushes the add
// page: the picker fills the page, the folder comes from it alone, and a
// completed add pops back to the listing with a toast.
func TestMobileProjectsPagePlusPushesTheAddPage(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.setRoute("GET", "/api/v1/server/directories", 200, mobileServerHomeListing)
	release := make(chan struct{})
	h.fake.setRouteFunc(http.MethodPost, "/api/v1/workspaces", func(w http.ResponseWriter, _ *http.Request) {
		<-release
		writeRawJSON(w, http.StatusCreated,
			`{"id":"ws_0192f3a1-7b1c-7d2e-8f3a-123456789abc","root":"/home/server/project-alpha","roots":[{"root":"/home/server/project-alpha","isPrimary":true}],"name":"project-alpha","revision":1,"created":6}`)
	})
	tt := openSettingsList(t, h)
	if err := tt.Click("Projects"); err != nil {
		t.Fatalf("open the Projects category: %v", err)
	}
	settleMobileRoute(tt)
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("The projects the server tracks and their folders.")
	}, "the Projects page")
	mobilePickerHasNoPathField(t, tt, "the Projects listing")

	tapTouchControl(t, tt, "Add project")
	settleMobileRoute(tt)
	if got := h.m.settingsRouterPath(); got != workspaceFormRoutePath {
		t.Fatalf("the + pushed %q, want the add page %q", got, workspaceFormRoutePath)
	}
	if !tt.HasText("Create project") {
		t.Errorf("the add page lacks Create project title: %q", tt.Texts())
	}
	// Folder list is behind the editor's Choose folder action, not auto-open.
	if got := h.fake.getHits("/api/v1/server/directories"); got != 0 {
		t.Fatalf("the add page auto-browsed: %d GETs", got)
	}
	tapTouchControl(t, tt, "Choose folder")
	awaitMobile(t, tt, func(tt *ui.Tester) bool { return tt.HasText("project-alpha") }, "the browser sub-view folder list")
	mobilePickerHasNoPathField(t, tt, "the browser sub-view")

	if err := tt.Click("project-alpha"); err != nil {
		t.Fatalf("pick a folder row: %v", err)
	}
	tt.Frame()
	tapTouchControl(t, tt, "Choose folder") // browser footer Choose
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return h.m.projectEditor != nil && !h.m.projectEditor.Browsing && len(h.m.projectEditor.Roots) == 1
	}, "root added to page draft")
	tapTouchControl(t, tt, "Create project")
	awaitMobile(t, tt, func(tt *ui.Tester) bool { return h.fake.postHits("/workspaces") == 1 }, "the registration to leave")
	close(release)
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return h.m.settingsRouterPath() == settingsCategoryPath("workspaces")
	}, "the add page to pop back to the Projects listing")
	if got := h.fake.postHits("/workspaces"); got != 1 {
		t.Errorf("the add page sent %d registrations, want one", got)
	}
	if body := h.fake.lastPost("/workspaces"); !strings.Contains(body, `"roots":["/home/server/project-alpha"]`) {
		t.Errorf("registration body = %q, want roots array", body)
	}
}

// Back and Cancel leave the add page without writing, and the page's picker
// starts the next visit at the server's home with no earlier choice.
func TestMobileProjectsAddPageLeavesWithoutWriting(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.setRoute("GET", "/api/v1/server/directories", 200, mobileServerHomeListing)
	tt := openSettingsList(t, h)
	if err := tt.Click("Projects"); err != nil {
		t.Fatalf("open the Projects category: %v", err)
	}
	settleMobileRoute(tt)
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return tt.HasText("The projects the server tracks and their folders.")
	}, "the Projects page")

	tapTouchControl(t, tt, "Add project")
	settleMobileRoute(tt)
	tapTouchControl(t, tt, "Choose folder")
	awaitMobile(t, tt, func(tt *ui.Tester) bool { return tt.HasText("project-beta") }, "the browser sub-view folder list")
	if err := tt.Click("project-beta"); err != nil {
		t.Fatalf("pick a folder: %v", err)
	}
	tt.Frame()
	// Back inside the browser sub-view returns to the editor form first.
	tapTouchControl(t, tt, "Back")
	settleMobileRoute(tt)
	awaitMobile(t, tt, func(tt *ui.Tester) bool { return h.m.projectEditor != nil && !h.m.projectEditor.Browsing }, "browser Back to return to editor form")
	// Cancel on form pops the whole add page with zero writes.
	tapTouchControl(t, tt, "Cancel")
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return h.m.settingsRouterPath() == settingsCategoryPath("workspaces")
	}, "Cancel to pop the add page")
	if got := h.fake.postHits("/workspaces"); got != 0 {
		t.Errorf("leaving the add page wrote a project: %d POSTs", got)
	}

	// Reopening starts a clean 0-root draft with no leftover browser listing.
	settleMobileRoute(tt)
	tapTouchControl(t, tt, "Add project")
	settleMobileRoute(tt)
	if h.m.projectEditor == nil || len(h.m.projectEditor.Roots) != 0 || h.m.workspaceRootDraft != "" {
		t.Errorf("reopened add page kept old draft/choice: %+v rootDraft=%q", h.m.projectEditor, h.m.workspaceRootDraft)
	}
	if h.m.workspaceBrowse != nil {
		t.Error("reopened add page kept an old folder listing")
	}
}

// settleMobileRoute lets a pushed page's slide-in finish. Mid-transition the
// page sits partly outside the window, so its top bar reports clipped —
// zero-size — bounds and a control tapped then is missing.
func settleMobileRoute(tt *ui.Tester) {
	for i := 0; i < 6; i++ {
		tt.Advance(100 * time.Millisecond)
		tt.Frame()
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
