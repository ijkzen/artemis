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
		`{"id":"ws_0192f3a1-7b1c-7d2e-8f3a-123456789abc","root":"/home/server/repo","name":"repo","revision":1,"created":6}`)
	tt := openProjects(t, h)

	if h.fake.getHits("/api/v1/server/directories") != 0 {
		t.Fatalf("the listing browsed the server's folders on its own: %q", tt.Texts())
	}
	projectsPageHasNoPathField(t, tt, "the Projects listing")
	for _, gone := range []string{"Browse folders", "Selected folder", "Adding project…"} {
		if textsContain(tt.Texts(), gone) {
			t.Errorf("the listing carries the add form's %q: %q", gone, tt.Texts())
		}
	}
	if !textsContain(tt.Texts(), "1 project") {
		t.Errorf("the top bar does not count the projects: %q", tt.Texts())
	}
	add, ok := tt.AccessByRole(ui.RoleButton, "Add project")
	if !ok {
		t.Fatalf("the top bar has no add action: %q", tt.Texts())
	}
	tt.ClickAt(add.Bounds.X+add.Bounds.W/2, add.Bounds.Y+add.Bounds.H/2)
	tt.Frame()

	awaitSettings(t, tt, func() bool {
		_, ok := tt.AccessByRole(ui.RoleHeading, "Add project")
		return ok
	}, "the add page")
	projectsPageHasNoPathField(t, tt, "the add page")
	if !hasAccessEntry(tt, "Projects") || textsContain(tt.Texts(), "Import sessions") {
		t.Errorf("the add page does not replace the listing with a breadcrumb back: %q", tt.Texts())
	}
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "repo-two") }, "the server's folder list")

	// The opened folder is the choice: with the listing landed, the primary
	// action is armed, and it carries the clicked row's folder.
	if err := tt.Click("repo-two"); err != nil {
		t.Fatalf("pick a folder: %v", err)
	}
	tt.Frame()
	awaitSettings(t, tt, func() bool {
		info, ok := tt.AccessByRole(ui.RoleButton, "Add project")
		return ok && !info.Disabled
	}, "the primary action to arm")
	if !textsContain(tt.Texts(), "/home/server/repo-two") {
		t.Errorf("the page does not show the chosen folder: %q", tt.Texts())
	}
	clickButton(t, tt, "Add project")
	awaitSettings(t, tt, func() bool {
		return strings.Contains(h.fake.lastPost("/workspaces"), `"root":"/home/server/repo-two"`)
	}, "the registration")
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "Project added") }, "the add's note")
	if h.d.workspaceFormOpen {
		t.Error("the add page stayed open after the project was added")
	}
	if !textsContain(tt.Texts(), "Import sessions") {
		t.Errorf("a completed add did not return to the listing: %q", tt.Texts())
	}
}

// Invariant: leaving the add page — by its breadcrumb or by Cancel — returns
// to the listing without writing anything, and the next open starts at the
// server's home with no earlier choice.
func TestProjectsAddPageLeavesWithoutWriting(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openProjects(t, h)
	clickButton(t, tt, "Add project")
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "repo-two") }, "the server's folder list")
	if err := tt.Click("repo-two"); err != nil {
		t.Fatalf("pick a folder: %v", err)
	}
	tt.Frame()

	clickAccessNamePair(t, tt, "Projects")
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "Import sessions") }, "the listing behind the breadcrumb")
	if got := h.fake.postHits("/workspaces"); got != 0 {
		t.Errorf("the breadcrumb's back wrote a project: %d POSTs", got)
	}

	clickButton(t, tt, "Add project")
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "repo-two") }, "the server's folder list")
	if err := tt.Click("Cancel"); err != nil {
		t.Fatalf("cancel the add page: %v", err)
	}
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "Import sessions") }, "the listing behind Cancel")
	if got := h.fake.postHits("/workspaces"); got != 0 {
		t.Errorf("Cancel wrote a project: %d POSTs", got)
	}
	if h.d.workspaceSelectedPath != "" {
		t.Errorf("the closed add page kept its choice: %q", h.d.workspaceSelectedPath)
	}
}

// Invariant: a row's Change folder opens the same picker as its own page,
// names the project in the hint, and commits the chosen folder to
// PATCH /workspaces/{id}; a refused relocation stays on the page with the
// server's reason.
func TestProjectsRelocatePicksTheNewFolderOnItsOwnPage(t *testing.T) {
	h := newDesktopHarness(t)
	const update = "PATCH /api/v1/workspaces/" + wireWorkspace
	h.fake.setRoute(http.MethodPatch, "/api/v1/workspaces/"+wireWorkspace, http.StatusBadRequest,
		`{"error":{"type":"invalid_request","code":"invalid_request","message":"the folder does not exist"}}`)
	tt := openProjects(t, h)

	clickButton(t, tt, "Change folder")
	awaitSettings(t, tt, func() bool {
		_, ok := tt.AccessByRole(ui.RoleHeading, "Change folder")
		return ok
	}, "the relocate page")
	projectsPageHasNoPathField(t, tt, "the relocate page")
	if !textsContain(tt.Texts(), "Choose a new folder for repo.") {
		t.Errorf("the relocate page does not name the project: %q", tt.Texts())
	}
	awaitSettings(t, tt, func() bool { return textsContain(tt.Texts(), "repo-two") }, "the server's folder list")
	if err := tt.Click("repo-two"); err != nil {
		t.Fatalf("pick the new folder: %v", err)
	}
	tt.Frame()
	clickButton(t, tt, "Change folder")
	awaitSettings(t, tt, func() bool {
		return h.fake.requestOrder(update) >= 0 &&
			strings.Contains(h.fake.lastPost("/"+wireWorkspace), `"root":"/home/server/repo-two"`)
	}, "the relocation's PATCH")
	awaitSettings(t, tt, func() bool { return hasAlertContaining(tt, "the folder does not exist") },
		"the refused relocation's reason")
	if !h.d.workspaceFormOpen {
		t.Error("a refused relocation left the page and hid its reason")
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
