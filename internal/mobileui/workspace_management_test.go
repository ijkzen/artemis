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
	mobilePickerHasNoPathField(t, tt, "the Add project sheet")
	if h.fake.getHits("/api/v1/server/directories") == 0 {
		t.Error("the sheet did not open the server's folders by itself")
	}
	// Nothing answered the listing, so nothing is chosen: the primary action
	// stays disabled and a tap on it submits nothing.
	primary := mobileSheetButton(t, tt, "Add project")
	if !primary.Disabled {
		t.Error("Add project is enabled with no folder chosen")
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
	h.fake.setRoute("GET", "/api/v1/server/directories", 200, mobileServerHomeListing)
	created := `{"id":"ws_0192f3a1-7b1c-7d2e-8f3a-123456789abc","root":"/home/server/project-beta","name":"project-beta","revision":1,"created":6}`
	h.fake.setRoute("POST", "/api/v1/workspaces", 201, created)
	h.fake.setRoute("GET", "/api/v1/workspaces/ws_0192f3a1-7b1c-7d2e-8f3a-123456789abc/overview", 200,
		`{"workspace":`+created+`,"sessions":0,"activeExecutions":0,"jobs":0,"ptys":0,"worktrees":0}`)

	chooseHomeMoreAction(t, h.tt, "Add project")
	overlaySettle(h.tt)
	// The picker is the sheet's body: the server's folders list without a
	// Browse step.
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
	h.fake.setRoute("GET", "/api/v1/server/directories", 200,
		`{"path":"/home/server","home":"/home/server","parent":"/home","items":[`+
			`{"name":"project-alpha","path":"/home/server/project-alpha","symlink":false},`+
			`{"name":"project-beta","path":"/home/server/project-beta","symlink":false}],"truncated":false}`)
	if err := h.tt.Click("Go to parent folder"); err != nil {
		t.Fatalf("go up: %v", err)
	}
	waitMobileText(t, h.tt, "project-beta")
	if got := h.m.workspaceRootDraft; got != "/home/server" {
		t.Fatalf("going up chose %q, want /home/server", got)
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
	waitMobileText(t, h.tt, "the folder is unreadable")
	if !h.tt.HasText("Could not open") {
		t.Errorf("the browse error does not say what failed: %q", h.tt.Texts())
	}
	h.fake.setRoute("GET", "/api/v1/server/directories", 200,
		`{"path":"/home/server/recovered","home":"/home/server","parent":"/home/server","items":[],"truncated":false}`)
	if err := h.tt.Click("Try again"); err != nil {
		t.Fatalf("retry the folder load: %v", err)
	}
	// Retrying clears workspaceBrowseError synchronously, before the reload
	// answers: waiting on the error text alone races the recovered listing's
	// arrival and its assignment to workspaceRootDraft.
	waitMobileWorkspace(t, h.tt, func() bool {
		h.m.viewMu.Lock()
		defer h.m.viewMu.Unlock()
		return !h.m.workspaceBrowseBusy && h.m.workspaceRootDraft == "/home/server/recovered"
	}, "the recovered listing to load")
	h.tt.Frame()
	if h.tt.HasText("the folder is unreadable") {
		t.Errorf("the recovered listing kept the browse error: %q", h.tt.Texts())
	}
	if got := h.m.workspaceRootDraft; got != "/home/server/recovered" {
		t.Fatalf("the recovered listing chose %q", got)
	}

	clickMobileSheetButton(t, h.tt, "Add project")
	waitMobileText(t, h.tt, "Could not add the project: path must name an existing readable directory")
	if !h.m.workspaceEditorOpen {
		t.Error("a failed registration closed the sheet")
	}
	if got := h.m.workspaceRootDraft; got != "/home/server/recovered" {
		t.Errorf("the failed registration lost the chosen folder: %q", got)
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
	waitMobileText(t, h.tt, "project-beta")
	if err := h.tt.Click("project-beta"); err != nil {
		t.Fatalf("select project-beta: %v", err)
	}
	h.tt.Frame()
	h.tt.Key(0, ui.KeyEscape)
	overlaySettle(h.tt)
	if h.m.workspaceEditorOpen || h.m.workspaceMode != "" {
		t.Fatalf("Escape left the sheet in (%v, %q)", h.m.workspaceEditorOpen, h.m.workspaceMode)
	}
	if h.m.workspaceBrowse != nil {
		t.Error("Escape kept the dismissed sheet's folder listing")
	}

	chooseHomeMoreAction(t, h.tt, "Add project")
	overlaySettle(h.tt)
	waitMobileText(t, h.tt, "project-beta")
	if _, ok := h.tt.AccessByRole(ui.RoleTextField, "Folder path"); ok {
		t.Errorf("the reopened sheet shows a path field: %q", h.tt.Texts())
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
	chooseHomeMoreAction(t, h.tt, "Add project")
	overlaySettle(h.tt)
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
		primary := mobileSheetButton(t, h.tt, "Add project")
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
	// The registration parks until released: its completion — and the toast
	// it queues for the next build — is then read before any build runs.
	release := make(chan struct{})
	h.fake.setRouteFunc(http.MethodPost, "/api/v1/workspaces", func(w http.ResponseWriter, _ *http.Request) {
		<-release
		writeRawJSON(w, http.StatusCreated,
			`{"id":"ws_0192f3a1-7b1c-7d2e-8f3a-123456789abc","root":"/home/server/project-alpha","name":"project-alpha","revision":1,"created":6}`)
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
	if got := h.fake.getHits("/api/v1/server/directories"); got != 0 {
		t.Fatalf("the Projects listing browsed the server's folders on its own: %d GETs", got)
	}

	tapTouchControl(t, tt, "Add project")
	settleMobileRoute(tt)
	awaitMobile(t, tt, func(tt *ui.Tester) bool { return tt.HasText("project-beta") }, "the add page's folder list")
	if got := h.m.settingsRouterPath(); got != workspaceFormRoutePath {
		t.Fatalf("the + pushed %q, want the add page %q", got, workspaceFormRoutePath)
	}
	if _, ok := tt.AccessByRole(ui.RoleHeading, "Add project"); !ok {
		t.Errorf("the add page has no title: %q", tt.Texts())
	}
	mobilePickerHasNoPathField(t, tt, "the add page")

	if err := tt.Click("project-alpha"); err != nil {
		t.Fatalf("pick a folder: %v", err)
	}
	tt.Frame()
	submit, ok := tt.AccessByRole(ui.RoleButton, "Add project")
	if !ok || submit.Disabled {
		t.Fatalf("the add page's primary action is not armed after a pick: found=%v %q", ok, tt.Texts())
	}
	tt.ClickAt(submit.Bounds.X+submit.Bounds.W/2, submit.Bounds.Y+submit.Bounds.H/2)
	awaitMobile(t, tt, func(tt *ui.Tester) bool { return h.fake.postHits("/workspaces") == 1 }, "the registration to leave")
	close(release)
	// The completion queues its toast for the next build to show, so it is
	// read with no frame rendered in between; the toast proves the write
	// landed.
	deadline := time.Now().Add(5 * time.Second)
	var toast *ui.Toast
	errText := ""
	for toast == nil && time.Now().Before(deadline) {
		h.m.mu.Lock()
		toast, errText = h.m.pendingToast, h.m.workspaceErr
		h.m.mu.Unlock()
		if toast == nil {
			time.Sleep(2 * time.Millisecond)
		}
	}
	if toast == nil || toast.Title != "Project added" {
		t.Errorf("a completed add did not report itself: %+v (err=%q path=%q posts=%d)", toast, errText, h.m.settingsRouterPath(), h.fake.postHits("/workspaces"))
	}
	if got := h.fake.postHits("/workspaces"); got != 1 {
		t.Errorf("the add page sent %d registrations, want one", got)
	}
	if body := h.fake.lastPost("/workspaces"); !strings.Contains(body, `"root":"/home/server/project-alpha"`) {
		t.Errorf("registration body = %q", body)
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return h.m.settingsRouterPath() == settingsCategoryPath("workspaces")
	}, "the add page to pop back to the Projects listing")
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
	awaitMobile(t, tt, func(tt *ui.Tester) bool { return tt.HasText("project-beta") }, "the add page's folder list")
	if err := tt.Click("project-beta"); err != nil {
		t.Fatalf("pick a folder: %v", err)
	}
	tt.Frame()
	tapTouchControl(t, tt, "Back")
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return h.m.settingsRouterPath() == settingsCategoryPath("workspaces")
	}, "Back to pop the add page")
	if h.m.workspaceRootDraft != "" {
		t.Errorf("the popped add page kept its choice: %q", h.m.workspaceRootDraft)
	}

	settleMobileRoute(tt)
	tapTouchControl(t, tt, "Add project")
	settleMobileRoute(tt)
	awaitMobile(t, tt, func(tt *ui.Tester) bool { return tt.HasText("project-beta") }, "the add page's folder list")
	cancel, ok := tt.AccessByRole(ui.RoleButton, "Cancel")
	if !ok {
		t.Fatalf("the add page has no Cancel: %q", tt.Texts())
	}
	tt.ClickAt(cancel.Bounds.X+cancel.Bounds.W/2, cancel.Bounds.Y+cancel.Bounds.H/2)
	tt.Frame()
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		return h.m.settingsRouterPath() == settingsCategoryPath("workspaces")
	}, "Cancel to pop the add page")
	if got := h.fake.postHits("/workspaces"); got != 0 {
		t.Errorf("leaving the add page wrote a project: %d POSTs", got)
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
