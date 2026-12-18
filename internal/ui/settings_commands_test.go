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

// commandItemPath is one command's route, escaped the way the wire names a
// nested ID.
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

// The search field filters the rows by their text, and a miss renders the
// search empty state.
func TestCommandsSettingsSearchFiltersTheRows(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openCommandsSettings(t, h)

	clickField(t, tt, "Search commands...")
	tt.Type("Take a note")
	awaitSettings(t, tt, func() bool {
		texts := tt.Texts()
		return textsContain(texts, "/note") && !textsContain(texts, "/review")
	}, "the filtered listing")

	clickField(t, tt, "Search commands...")
	tt.Type("zzz-nothing")
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "No commands match your search")
	}, "the search empty state")
}

// The edit view replaces the listing in place, prefilled from it; a save
// issues the update, closes the view, and refetches.
func TestCommandsSettingsEditsAFileCommand(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openCommandsSettings(t, h)
	h.fake.setRoute("PUT", commandItemPath("review"), http.StatusOK, `{"id":"review",
		"description":"Reviews the working tree","argumentHint":"[scope]",
		"prompt":"Review the diff again.","scope":"global","source":"file",
		"path":"/commands/review.md","enabled":true}`)

	if err := tt.Click("/review"); err != nil {
		t.Fatalf("the review row is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return tt.HasText("Edit command")
	}, "the edit view")
	// The name is pinned to the file being replaced: the input is disabled
	// and the other fields carry the listing's values.
	info, ok := tt.AccessByRole(ui.RoleTextField, "Name")
	if !ok {
		t.Fatalf("the Name field is missing: %q", tt.Texts())
	}
	if !info.Disabled {
		t.Errorf("the Name field is editable on an edit: %+v", info)
	}
	for _, check := range []struct{ field, want string }{
		{"Description (optional)", "Review the working tree"},
		{"Argument hint (optional)", "[scope]"},
		{"Prompt", "Review the diff."},
	} {
		info, ok := tt.AccessByRole(ui.RoleTextField, check.field)
		if !ok {
			t.Fatalf("the %s field is missing: %q", check.field, tt.Texts())
		}
		if info.Value != check.want {
			t.Errorf("the %s field = %q, want %q", check.field, info.Value, check.want)
		}
	}
	if !tt.HasText("Delete") {
		t.Errorf("the edit view has no delete action: %q", tt.Texts())
	}
	before := agentRequests(h, "PUT", commandItemPath("review"))
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("Save is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "PUT", commandItemPath("review")) > before
	}, "the update")
	awaitSettings(t, tt, func() bool {
		return !tt.HasText("Edit command")
	}, "the view to close")
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "GET", commandDefinitionsPath()) >= 2
	}, "the refetch")
}

// The create view starts blank, the name rules keep a malformed draft from
// firing, and a valid draft creates the command.
func TestCommandsSettingsCreatesACommand(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openCommandsSettings(t, h)
	h.fake.setRoute("POST", commandDefinitionsPath(), http.StatusCreated, `{"id":"deploy",
		"description":"Deploy the service","prompt":"Deploy now.","scope":"global",
		"source":"file","path":"/commands/deploy.md","enabled":true}`)

	if err := tt.Click("New"); err != nil {
		t.Fatalf("New is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return tt.HasText("New command")
	}, "the create view")
	before := agentRequests(h, "POST", commandDefinitionsPath())
	// An empty prompt keeps the save from firing.
	_ = tt.Click("Save")
	settleFrames(tt, 8)
	if got := agentRequests(h, "POST", commandDefinitionsPath()); got != before {
		t.Fatalf("an invalid draft fired %d requests, want none", got-before)
	}
	// A nested name fails the reference's pattern, and the save stays off.
	clickField(t, tt, "Name")
	tt.Type("has/slash")
	clickField(t, tt, "Prompt")
	tt.Type("Deploy now.")
	settleFrames(tt, 8)
	if got := agentRequests(h, "POST", commandDefinitionsPath()); got != before {
		t.Fatalf("a malformed name fired %d requests, want none", got-before)
	}
	// A valid draft leaves: the name is fixed, the description filled.
	clickField(t, tt, "Name")
	for i := 0; i < len("has/slash"); i++ {
		tt.Key(0, ui.KeyBackspace)
	}
	tt.Type("deploy")
	clickField(t, tt, "Description (optional)")
	tt.Type("Deploy the service")
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("Save is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "POST", commandDefinitionsPath()) > before
	}, "the create")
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

// A file command's switch issues the enable patch at once.
func TestCommandsSettingsTogglesACommand(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openCommandsSettings(t, h)
	h.fake.setRoute("PATCH", commandItemPath("review"), http.StatusOK, `{"id":"review",
		"description":"Review the working tree","argumentHint":"[scope]",
		"prompt":"Review the diff.","scope":"global","source":"file",
		"path":"/commands/review.md","enabled":false}`)

	info, ok := tt.AccessByRole(ui.RoleSwitch, "Enabled")
	if !ok {
		t.Fatalf("the review switch is missing: %q", tt.Texts())
	}
	before := agentRequests(h, "PATCH", commandItemPath("review"))
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "PATCH", commandItemPath("review")) > before
	}, "the enable patch")
}

// The file command's delete asks for confirmation from the edit view, and the
// confirmation issues the delete; the row's own click never deletes.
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
