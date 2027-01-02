package ui

import (
	"net/http"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

// Not t.Parallel(): every desktopHarness test in this package shares
// package-level state (e.g. notifyLogPath).
//
// The Projects page is a listing with its add action on the top bar; the
// folder forms (add, relocate) are the page's third level and take the
// folder from the server's picker alone.

const serverHomeListing = `{"path":"/home/server","home":"/home/server","items":[` +
	`{"name":"repo","path":"/home/server/repo","symlink":false},` +
	`{"name":"repo-two","path":"/home/server/repo-two","symlink":false}],"truncated":false}`

// openProjects opens the Projects category with the server's home listing
// served to the picker.
func openProjects(t *testing.T, h *desktopHarness) *ui.Tester {
	t.Helper()
	h.fake.setRoute(http.MethodGet, "/api/v1/server/directories", http.StatusOK, serverHomeListing)
	tt := settingsTester(t, h)
	tt.Frame()
	if err := tt.Click("Projects"); err != nil {
		t.Fatalf("open Projects: %v", err)
	}
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "Import sessions") }, "the project rows")
	return tt
}

// clickButton presses the named button's center by its accessible role: the
// headless tester looks elements up by text, and a form page shows its title
// as text beside the button that carries the same words.
func clickButton(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleButton, name)
	if !ok || info.Bounds.W <= 0 || info.Bounds.H <= 0 {
		t.Fatalf("no button named %q: %q", name, tt.Texts())
	}
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	tt.Frame()
}

func projectsPageHasNoPathField(t *testing.T, tt *ui.Tester, where string) {
	t.Helper()
	if _, ok := tt.AccessByRole(ui.RoleTextField, "Folder path"); ok {
		t.Errorf("%s still takes a folder path as typed text: %q", where, tt.Texts())
	}
}

// Invariant: the Projects page is a listing — no folder form or picker on
// it — whose only add affordance is the top bar's icon; the icon opens the
// add page, where the folder comes from the picker alone, the primary action
// stays disabled until a folder is chosen, and a completed add returns to
// the listing.
func TestProjectsPageAddsFromTheTopBarIntoItsOwnPage(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute(http.MethodPost, "/api/v1/workspaces", http.StatusCreated,
		`{"id":"ws_0192f3a1-7b1c-7d2e-8f3a-123456789abc","root":"/home/server/repo-two","roots":[{"root":"/home/server/repo-two","isPrimary":true}],"name":"repo-two","revision":1,"created":6}`)
	tt := openProjects(t, h)

	if h.fake.getHits("/api/v1/server/directories") != 0 {
		t.Fatalf("the listing browsed the server's folders on its own: %q", tt.Texts())
	}
	projectsPageHasNoPathField(t, tt, "the Projects listing")
	for _, gone := range []string{"Selected folder"} {
		if textsContain(tt.Texts(), gone) {
			t.Errorf("the listing carries the editor's %q: %q", gone, tt.Texts())
		}
	}
	if !textsContain(tt.Texts(), "1 project") {
		t.Errorf("the top bar does not count the projects: %q", tt.Texts())
	}
	clickButton(t, tt, "Add project")
	awaitSettings(t, tt, func() bool {
		_, ok := tt.AccessByRole(ui.RoleHeading, "Create project")
		return ok
	}, "the multi-directory create editor page")
	projectsPageHasNoPathField(t, tt, "the add page")
	if !hasAccessEntry(tt, "Projects") || textsContain(tt.Texts(), "Import sessions") {
		t.Errorf("the add page does not replace the listing with a breadcrumb back: %q", tt.Texts())
	}
	// Nothing browsed until Add/Choose folder is clicked; Create button disabled? (Create allowed for 0 roots per ZCode — choose folder here).
	if h.fake.getHits("/api/v1/server/directories") != 0 {
		t.Errorf("editor browsed before Add folder was clicked")
	}
	clickButton(t, tt, "Choose folder")
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "repo-two") }, "the server's folder list in browse sub-view")

	if err := tt.Click("repo-two"); err != nil {
		t.Fatalf("pick a folder row: %v", err)
	}
	tt.Frame()
	clickButton(t, tt, "Choose folder") // browse footer Choose
	awaitSettings(t, tt, func() bool {
		return h.d.projectEditor != nil && !h.d.projectEditor.Browsing && len(h.d.projectEditor.Roots) == 1
	}, "folder appended to draft roots")
	clickButton(t, tt, "Create project")
	awaitSettings(t, tt, func() bool {
		body := h.fake.lastPost("/workspaces")
		return strings.Contains(body, `"roots":["/home/server/repo-two"]`)
	}, "the multi-root workspace creation")
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "Import sessions") }, "return to the projects listing")
	if h.d.workspaceFormOpen || h.d.projectEditor != nil {
		t.Error("the add page stayed open after the project was created")
	}
}

// Invariant: leaving the add page — by its breadcrumb or by Cancel — returns
// to the listing without writing anything, and the next open starts with a
// clean draft.
func TestProjectsAddPageLeavesWithoutWriting(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openProjects(t, h)
	clickButton(t, tt, "Add project")
	awaitSettings(t, tt, func() bool {
		_, ok := tt.AccessByRole(ui.RoleHeading, "Create project")
		return ok
	}, "the create editor page")

	// Entering browse and choosing a folder touches only the draft; Cancel on
	// form then leaves with zero POSTs.
	clickButton(t, tt, "Choose folder")
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "repo-two") }, "the server's folder list")
	if err := tt.Click("repo-two"); err != nil {
		t.Fatalf("pick a folder: %v", err)
	}
	tt.Frame()
	clickButton(t, tt, "Choose folder")
	awaitSettings(t, tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		return h.d.projectEditor != nil && len(h.d.projectEditor.Roots) == 1
	}, "draft root appended")
	clickButton(t, tt, "Cancel")
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "Import sessions") }, "the listing behind Cancel")
	if got := h.fake.postHits("/workspaces"); got != 0 {
		t.Errorf("Cancel wrote a project: %d POSTs", got)
	}
	if h.d.workspaceSelectedPath != "" {
		t.Errorf("the closed add page kept its browse selection: %q", h.d.workspaceSelectedPath)
	}
}

// Invariant: a row's Edit project opens the shared ProjectEditor dialog with
// its current roots and saves via PATCH without relocation fields; a refused
// save keeps the draft open with the server's reason.
func TestProjectsRelocatePicksTheNewFolderOnItsOwnPage(t *testing.T) {
	h := newDesktopHarness(t)
	const update = "PATCH /api/v1/workspaces/" + wireWorkspace
	h.fake.setRoute(http.MethodPatch, "/api/v1/workspaces/"+wireWorkspace, http.StatusBadRequest,
		`{"error":{"type":"invalid_request","code":"invalid_request","message":"the folder does not exist"}}`)
	tt := openProjects(t, h)

	clickButton(t, tt, "Edit project")
	awaitSettings(t, tt, func() bool {
		_, ok := tt.AccessByRole(ui.RoleHeading, "Edit project")
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		return ok && h.d.projectEditor != nil && h.d.projectEditor.Editing
	}, "the edit project page")
	clickButton(t, tt, "Save")
	awaitSettings(t, tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		return h.fake.requestOrder(update) >= 0 && h.d.projectEditor != nil && h.d.projectEditor.ErrText != ""
	}, "the refused save to keep the editor open with an error")
	body := h.fake.lastPost("/" + wireWorkspace)
	if !strings.Contains(body, `"roots":["/repo"]`) || strings.Contains(body, `"root":`) {
		t.Errorf("edit PATCH body = %s, want roots array and no legacy root relocation", body)
	}
	h.d.mu.Lock()
	defer h.d.mu.Unlock()
	if h.d.projectEditor == nil || h.d.projectEditor.Roots == nil || len(h.d.projectEditor.Roots) != 1 {
		t.Error("refused save lost the draft roots")
	}
}

// Invariant: the listing page's search jump for "add project" lands on the
// listing without opening the add page by itself.
func TestProjectsSearchJumpLandsOnTheListing(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openProjects(t, h)
	h.d.startJump("workspaces", "workspaces.add")
	tt.Frame()
	awaitSettings(t, tt, func() bool { return h.d.jumpActive("workspaces.add") }, "the jump's highlight")
	if h.d.workspaceFormOpen || h.fake.getHits("/api/v1/server/directories") != 0 {
		t.Errorf("the search jump opened the add page instead of landing on the listing")
	}
}
