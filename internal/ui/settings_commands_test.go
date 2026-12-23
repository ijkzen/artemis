package ui

import (
	"net/http"
	"testing"

	"github.com/egoist/mygo/ui"
)

// The Commands settings page against the wire fake: the installed group's
// rows with their scope filter and search, the Markdown file's edit, create,
// toggle, and confirm-delete paths, and the breadcrumb back to the listing.

// commandsWireList is the fake's listing: two global files (one disabled), an
// inline configuration command, and a project file.
const commandsWireList = `{"items":[
	{"id":"review","description":"Review the working tree","argumentHint":"[scope]",
	 "prompt":"Review the diff.","scope":"global","source":"file",
	 "path":"/commands/review.md","enabled":true},
	{"id":"archived","description":"An old helper","prompt":"Help.",
	 "scope":"global","source":"file","path":"/commands/archived.md","enabled":false},
	{"id":"note","prompt":"Take a note.","scope":"global","source":"config","enabled":true},
	{"id":"deploy","description":"Deploy the service","prompt":"Deploy now.",
	 "scope":"project","source":"file","path":"/repo/.artemis/commands/deploy.md","enabled":true}]}`

// commandDefinitionsPath is the fake's command definitions route for the
// harness's workspace.
func commandDefinitionsPath() string {
	return "/api/v1/workspaces/" + wireWorkspace + "/command-definitions"
}

func commandItemPath(id string) string {
	return commandDefinitionsPath() + "/" + id
}

// openCommandsSettings opens the Settings page's Commands category with the
// fake listing served, and waits for the rows.
func openCommandsSettings(t *testing.T, h *desktopHarness) *ui.Tester {
	t.Helper()
	h.fake.setRoute("GET", commandDefinitionsPath(), http.StatusOK, commandsWireList)
	tt := settingsTester(t, h)
	tt.Frame()
	if err := tt.Click("Commands"); err != nil {
		t.Fatalf("the commands category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Review the working tree")
	}, "the commands listing")
	return tt
}

// The user scope's listing carries the file and inline rows, and the project
// command stays behind its scope.
func TestCommandsSettingsShowsTheInstalledGroup(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openCommandsSettings(t, h)

	texts := tt.Texts()
	for _, want := range []string{
		"Installed", "User", "/review", "[scope]", "Review the working tree",
		"/archived", "/note", "No description",
	} {
		if !textsContain(texts, want) {
			t.Errorf("the listing lost %q: %q", want, texts)
		}
	}
	if textsContain(texts, "/deploy") {
		t.Errorf("the project command leaked into the user scope: %q", texts)
	}
	// Every listed row carries the enable switch, the built-ins excepted.
	switches := 0
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleSwitch {
			switches++
		}
	}
	if switches != 3 {
		t.Errorf("switches = %d, want one per listed command", switches)
	}
}

// The scope select swaps the listing to the project's file.
func TestCommandsSettingsSwitchesTheScope(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openCommandsSettings(t, h)

	if err := tt.Click("User"); err != nil {
		t.Fatalf("the scope select is not clickable: %v", err)
	}
	if err := tt.Click("Project"); err != nil {
		t.Fatalf("the project choice is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Deploy the service")
	}, "the project listing")
	if textsContain(tt.Texts(), "Review the working tree") {
		t.Errorf("the user command leaked into the project scope: %q", tt.Texts())
	}
}

// The breadcrumb's list crumb returns to the listing, as the reference's
// breadcrumb navigates back.
func TestCommandsSettingsBreadcrumbReturnsToTheListing(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openCommandsSettings(t, h)
	if err := tt.Click("New"); err != nil {
		t.Fatalf("New is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("New command") }, "the create view")
	// The nav item is a tab; the breadcrumb's list crumb is the button.
	info, ok := tt.AccessByRole(ui.RoleButton, "Commands")
	if !ok {
		t.Fatalf("the breadcrumb's list crumb is missing: %q", tt.Texts())
	}
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	awaitSettings(t, tt, func() bool {
		return tt.HasText("Installed") && tt.HasText("/review")
	}, "the listing to return")
}

func TestCommandsSettingsDeletesWithConfirmation(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openCommandsSettings(t, h)
	h.fake.setRoute("DELETE", commandItemPath("archived"), http.StatusNoContent, "")

	if err := tt.Click("/archived"); err != nil {
		t.Fatalf("the archived row is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("Edit command") }, "the edit view")
	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("Delete is not clickable: %v", err)
	}
	// The confirmation is up, and the row's click has issued nothing.
	awaitSettings(t, tt, func() bool {
		return tt.HasText(`Are you sure you want to delete the command "/archived"?`)
	}, "the delete dialog")
	if got := agentRequests(h, "DELETE", commandItemPath("archived")); got != 0 {
		t.Fatalf("the row's click issued %d deletes before the confirmation", got)
	}
	before := agentRequests(h, "DELETE", commandItemPath("archived"))
	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("confirm delete: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "DELETE", commandItemPath("archived")) > before
	}, "the delete")
}
