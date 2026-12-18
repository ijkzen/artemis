package ui

import (
	"net/http"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// The Agents settings page against the wire fake: the three groups' rows,
// the user file's edit, create, toggle, and confirm-delete paths, and the
// invalid draft that never leaves the dialog.

// agentsWireList is the fake's listing: the built-in profile, two user files
// (one disabled), an inline configuration agent, and a project file.
const agentsWireList = `{"items":[
	{"id":"build","name":"Build","description":"The default coding agent with every tool.","prompt":"You are Artemis.",
	 "builtin":true,"scope":"global","source":"builtin","enabled":true},
	{"id":"reviewer","name":"reviewer","description":"Reviews the working tree","prompt":"Inspect first.",
	 "model":"local/main","mode":"subagent","tools":["read","edit"],
	 "builtin":false,"scope":"global","source":"file","path":"/agents/reviewer.md","enabled":true},
	{"id":"archived","name":"archived","description":"An old helper","prompt":"Help.",
	 "builtin":false,"scope":"global","source":"file","path":"/agents/archived.md","enabled":false},
	{"id":"solo","name":"solo","description":"Works alone","prompt":"Work alone.",
	 "builtin":false,"scope":"global","source":"config","enabled":true},
	{"id":"projected","name":"projected","description":"A project agent","prompt":"Help the repo.",
	 "builtin":false,"scope":"project","source":"file","path":"/repo/.artemis/agents/projected.md","enabled":true}]}`

// agentsPath is the fake's agents route for the harness's workspace.
func agentsPath() string {
	return "/api/v1/workspaces/" + wireWorkspace + "/agents"
}

// agentsItemPath is one agent's route.
func agentsItemPath(id string) string {
	return agentsPath() + "/" + id
}

// openAgentsSettings opens the Settings page's Agents category with the fake
// listing served, and waits for the groups.
func openAgentsSettings(t *testing.T, h *desktopHarness) *ui.Tester {
	t.Helper()
	h.fake.setRoute("GET", agentsPath(), http.StatusOK, agentsWireList)
	tt := settingsTester(t, h)
	tt.Frame()
	if err := tt.Click("Agents"); err != nil {
		t.Fatalf("the agents category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "The default coding agent with every tool.")
	}, "the agents listing")
	return tt
}

// agentRequests reports how many requests of "METHOD /path" reached the fake.
func agentRequests(h *desktopHarness, method, path string) int {
	h.fake.mu.Lock()
	defer h.fake.mu.Unlock()
	n := 0
	for _, request := range h.fake.requests {
		if request == method+" "+path {
			n++
		}
	}
	return n
}

// settleFrames advances a bounded number of frames, for the nothing-happens
// assertions that cannot await a change.
func settleFrames(tt *ui.Tester, n int) {
	for i := 0; i < n; i++ {
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
}

// The listing splits into the three groups: the built-in card, the project
// card, and the user card whose rows carry the state badges and the
// editable-only controls.
func TestAgentsSettingsShowsTheThreeGroups(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openAgentsSettings(t, h)

	texts := tt.Texts()
	for _, want := range []string{
		"Built-in", "Project", "User",
		"All tools", "from config", // the build row's and solo row's badges
		"local/main", "2 tools", "Disabled", // the reviewer and archived rows
		"A project agent", // the project group's row
	} {
		if !textsContain(texts, want) {
			t.Errorf("the listing lost %q: %q", want, texts)
		}
	}
	// The read-only rows carry no switch; the two user files do.
	switches := 0
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleSwitch {
			switches++
		}
	}
	if switches != 2 {
		t.Errorf("switches = %d, want one per user file", switches)
	}
}

// The edit view replaces the listing in place, prefilled from it; a save
// issues the update, closes the view, and refetches.
// scrollSaveIntoView wheels the settings scroll down until the form's Save
// button is visible, as the form reads below the fold at the tester's
// height.
func scrollSaveIntoView(t *testing.T, tt *ui.Tester) {
	t.Helper()
	for i := 0; i < 12; i++ {
		if info, ok := tt.AccessByRole(ui.RoleButton, "Save"); ok && info.Bounds.H >= 20 {

			return
		}
		tt.Scroll(400, 600, 0, 400)
		tt.Frame()
	}
	if info, ok := tt.AccessByRole(ui.RoleButton, "Save"); !ok || info.Bounds.H == 0 {
		t.Fatalf("the Save button never scrolled into view")
	}
}

func TestAgentsSettingsEditsAUserAgent(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openAgentsSettings(t, h)
	h.fake.setRoute("PUT", agentsItemPath("reviewer"), http.StatusOK, `{"id":"reviewer","name":"reviewer",
		"description":"Reviews the working tree","prompt":"Inspect first.","model":"local/main",
		"mode":"subagent","tools":["read","edit"],"builtin":false,"scope":"global","source":"file","enabled":true}`)

	if err := tt.Click("Edit"); err != nil {
		t.Fatalf("Edit is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return tt.HasText("Edit agent")
	}, "the edit view")
	// The draft is prefilled from the listing: the text fields carry their
	// values, the model and thought are selects whose triggers read the
	// choice, the tools section is the custom grid, and the view carries the
	// delete action the reference's form does.
	for _, check := range []struct{ field, want string }{
		{"Name", "reviewer"},
		{"Description", "Reviews the working tree"},
	} {
		info, ok := tt.AccessByRole(ui.RoleTextField, check.field)
		if !ok {
			t.Fatalf("the %s field is missing: %q", check.field, tt.Texts())
		}
		if info.Value != check.want {
			t.Errorf("the %s field = %q, want %q", check.field, info.Value, check.want)
		}
	}
	for _, check := range []struct{ selectName, want string }{
		{"local/main", "the model select"},
		{"Default", "the thought select"},
	} {
		if _, ok := tt.AccessByRole(ui.RoleMenuButton, check.selectName); !ok {
			t.Errorf("%s is missing: %q", check.want, tt.Texts())
		}
	}
	if !textsContain(tt.Texts(), "Custom tools") || !textsContain(tt.Texts(), "CronPauseSelf") {
		t.Errorf("the tools grid is missing: %q", tt.Texts())
	}
	if prompt, ok := tt.AccessByRole(ui.RoleTextField, "System prompt"); !ok || prompt.Value != "Inspect first." {
		t.Errorf("the prompt field = %q (%v), want the file's prompt", prompt.Value, ok)
	}
	if !tt.HasText("Delete") {
		t.Errorf("the edit view has no delete action: %q", tt.Texts())
	}
	before := agentRequests(h, "PUT", agentsItemPath("reviewer"))
	scrollSaveIntoView(t, tt)
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("Save is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "PUT", agentsItemPath("reviewer")) > before
	}, "the update")
	awaitSettings(t, tt, func() bool {
		return !tt.HasText("Edit agent")
	}, "the view to close")
	// The save refetches the listing.
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "GET", agentsPath()) >= 2
	}, "the refetch")
}

// The breadcrumb's list crumb returns to the listing, as the reference's
// breadcrumb navigates back.
func TestAgentsSettingsBreadcrumbReturnsToTheListing(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openAgentsSettings(t, h)
	if err := tt.Click("New agent"); err != nil {
		t.Fatalf("New agent is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("System prompt") }, "the create view")
	// The nav item is a tab; the breadcrumb's list crumb is the button.
	info, ok := tt.AccessByRole(ui.RoleButton, "Agents")
	if !ok {
		t.Fatalf("the breadcrumb's list crumb is missing: %q", tt.Texts())
	}
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	awaitSettings(t, tt, func() bool {
		return tt.HasText("New agent") && tt.HasText("All tools")
	}, "the listing to return")
}

// The create dialog starts blank, and an invalid draft keeps the save from
// firing.
func TestAgentsSettingsRefusesAnInvalidDraft(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openAgentsSettings(t, h)

	if err := tt.Click("New agent"); err != nil {
		t.Fatalf("New agent is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("New agent") && tt.HasText("System prompt") },
		"the create dialog")
	before := agentRequests(h, "POST", agentsPath())
	// A disabled save refuses the click; either way an empty draft must not
	// fire.
	scrollSaveIntoView(t, tt)
	_ = tt.Click("Save")
	settleFrames(tt, 8)
	if got := agentRequests(h, "POST", agentsPath()); got != before {
		t.Fatalf("an invalid draft fired %d requests, want none", got-before)
	}
	// Filling the required fields makes the draft leave.
	clickField(t, tt, "Name")
	tt.Type("reviewer")
	clickField(t, tt, "Description")
	tt.Type("Reviews changes")
	clickField(t, tt, "System prompt")
	tt.Type("Inspect first.")
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("Save is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "POST", agentsPath()) > before
	}, "the create")
}

// The user file's switch issues the enable patch at once.
func TestAgentsSettingsTogglesAUserAgent(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openAgentsSettings(t, h)
	h.fake.setRoute("PATCH", agentsItemPath("reviewer"), http.StatusOK, `{"id":"reviewer","name":"reviewer",
		"description":"Reviews the working tree","prompt":"Inspect first.","builtin":false,
		"scope":"global","source":"file","enabled":false}`)

	info, ok := tt.AccessByRole(ui.RoleSwitch, "Enabled")
	if !ok {
		t.Fatalf("the reviewer switch is missing: %q", tt.Texts())
	}
	before := agentRequests(h, "PATCH", agentsItemPath("reviewer"))
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "PATCH", agentsItemPath("reviewer")) > before
	}, "the enable patch")
}

// The user file's delete asks for confirmation, and the confirmation issues
// the delete; the row's own click never deletes.
func TestAgentsSettingsDeletesWithConfirmation(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openAgentsSettings(t, h)
	h.fake.setRoute("DELETE", agentsItemPath("reviewer"), http.StatusNoContent, "")

	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("Delete is not clickable: %v", err)
	}
	// The confirmation is up, and the row's click has issued nothing.
	awaitSettings(t, tt, func() bool {
		return tt.HasText(`Delete agent "reviewer"?`)
	}, "the delete dialog")
	if got := agentRequests(h, "DELETE", agentsItemPath("reviewer")); got != 0 {
		t.Fatalf("the row's click issued %d deletes before the confirmation", got)
	}
	before := agentRequests(h, "DELETE", agentsItemPath("reviewer"))
	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("confirm delete: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "DELETE", agentsItemPath("reviewer")) > before
	}, "the delete")
}
