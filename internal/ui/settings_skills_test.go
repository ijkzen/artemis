package ui

import (
	"net/http"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

// The Skills settings page against the wire fake: the two groups' rows, the
// managed skill's toggle, confirm-delete paths, the detail dialog, the
// diagnostics banner, and the create form.

// skillsWireList is the fake's listing: two user files (one disabled), a
// compatibility skill, a configuration-listed skill, and a project file.
const skillsWireList = `{"items":[
	{"id":"release-notes","name":"release-notes","description":"Write the release notes",
	 "scope":"global","source":"file","path":"/skills/release-notes/SKILL.md","enabled":true},
	{"id":"archived","name":"archived","description":"An old helper",
	 "scope":"global","source":"file","path":"/skills/archived/SKILL.md","enabled":false},
	{"id":"claude-skill","name":"claude-skill","description":"From Claude",
	 "scope":"global","source":"compat","path":"/home/.claude/skills/claude-skill/SKILL.md","enabled":true},
	{"id":"pinned","name":"pinned","description":"Configured","scope":"global","source":"config","enabled":true},
	{"id":"project-checks","name":"project-checks","description":"Project rules",
	 "scope":"project","source":"file","path":"/repo/.artemis/skills/project-checks/SKILL.md","enabled":true}]}`

// skillsWireEmpty is the fake's empty listing.
const skillsWireEmpty = `{"items":[]}`

// skillsPath is the fake's skills route for the harness's workspace.
func skillsPath() string {
	return "/api/v1/workspaces/" + wireWorkspace + "/skill-definitions"
}

// skillsItemPath is one skill's route.
func skillsItemPath(id string) string {
	return skillsPath() + "/" + id
}

// openSkillsSettings opens the Settings page's Skills category with the fake
// listing served, and waits for the rows.
func openSkillsSettings(t *testing.T, h *desktopHarness) *ui.Tester {
	t.Helper()
	return openSkillsSettingsWith(t, h, skillsWireList, "Write the release notes")
}

// openSkillsSettingsWith opens the category with a caller-chosen listing and
// waits for the caller's needle.
func openSkillsSettingsWith(t *testing.T, h *desktopHarness, body, needle string) *ui.Tester {
	t.Helper()
	h.fake.setRoute("GET", skillsPath(), http.StatusOK, body)
	tt := settingsTester(t, h)
	tt.Frame()
	if err := tt.Click("Skills"); err != nil {
		t.Fatalf("the skills category is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), needle)
	}, "the skills listing")
	return tt
}

// TestSkillsSettingsShowsOneScopeAtATime protects the scope model: the
// user scope's listing carries the file and foreign rows, and the project
// skill stays behind its scope; the select names the workspace, so the page
// always names the project it shows.
func TestSkillsSettingsShowsOneScopeAtATime(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openSkillsSettings(t, h)

	for _, want := range []string{
		"Write the release notes", // the user group's enabled row
		"An old helper",           // the disabled user file
		"From Claude",             // the compatibility skill, read-only
		"Configured",              // the configuration-listed skill, read-only
	} {
		if !textsContain(tt.Texts(), want) {
			t.Errorf("the user scope lost %q: %q", want, tt.Texts())
		}
	}
	if textsContain(tt.Texts(), "Project rules") {
		t.Errorf("the project skill leaked into the user scope: %q", tt.Texts())
	}
	// The three file skills carry switches — the two user files and the
	// project file across scopes — and the compat and config rows carry
	// none.
	switches := 0
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleSwitch {
			switches++
		}
	}
	if switches != 2 {
		t.Errorf("switches = %d, want one per user-scope file skill", switches)
	}

	// The scope select swaps the listing to the workspace's rows, and its
	// choice reads the workspace's name.
	if err := tt.Click("User"); err != nil {
		t.Fatalf("the scope select is not clickable: %v", err)
	}
	if err := tt.Click("repo"); err != nil {
		t.Fatalf("the workspace choice is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Project rules")
	}, "the project listing")
	if textsContain(tt.Texts(), "Write the release notes") {
		t.Errorf("the user skill leaked into the project scope: %q", tt.Texts())
	}
	if !textsContain(tt.Texts(), "repo") {
		t.Errorf("the scope select lost the workspace's name: %q", tt.Texts())
	}
}

// TestSkillsSettingsSearchFiltersTheRows protects the search's contract: the
// field narrows the rows by their text, and a miss renders the search empty
// state.
func TestSkillsSettingsSearchFiltersTheRows(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openSkillsSettings(t, h)

	clickField(t, tt, "Search skills...")
	tt.Type("release notes")
	awaitSettings(t, tt, func() bool {
		return !textsContain(tt.Texts(), "An old helper")
	}, "the filtered rows")
	if !textsContain(tt.Texts(), "Write the release notes") {
		t.Errorf("the search dropped the matching row: %q", tt.Texts())
	}
	settleFrames(tt, 8)
	clickField(t, tt, "Search skills...")
	for i := 0; i < len("release notes"); i++ {
		tt.Key(0, ui.KeyBackspace)
	}
	tt.Type("zzz-no-such-skill")
	awaitSettings(t, tt, func() bool {
		return tt.HasText("No skills match your search")
	}, "the search empty state")
}

// TestSkillsSettingsTogglesASkill protects the toggle's contract: the
// switch issues the enable patch at once, so the state never waits for a
// save, and the refetch carries the server's truth.
func TestSkillsSettingsTogglesASkill(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openSkillsSettings(t, h)
	h.fake.setRoute("PATCH", skillsItemPath("release-notes"), http.StatusOK, `{"id":"release-notes",
		"name":"release-notes","description":"Write the release notes","scope":"global",
		"source":"file","path":"/skills/release-notes/SKILL.md","enabled":false}`)

	info, ok := tt.AccessByRole(ui.RoleSwitch, "Enable skill")
	if !ok {
		t.Fatalf("the release-notes switch is missing: %q", tt.Texts())
	}
	before := agentRequests(h, "PATCH", skillsItemPath("release-notes"))
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "PATCH", skillsItemPath("release-notes")) > before
	}, "the enable patch")
}

// TestSkillsSettingsDeletesWithConfirmation protects the delete's contract:
// the row's delete asks for confirmation, the confirmation issues the
// delete, and the listing loses the row.
func TestSkillsSettingsDeletesWithConfirmation(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openSkillsSettings(t, h)
	h.fake.setRoute("DELETE", skillsItemPath("release-notes"), http.StatusNoContent, "")

	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("Delete is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return tt.HasText(`Delete skill "release-notes"?`)
	}, "the delete dialog")
	if got := agentRequests(h, "DELETE", skillsItemPath("release-notes")); got != 0 {
		t.Fatalf("the row's click issued %d deletes before the confirmation", got)
	}
	before := agentRequests(h, "DELETE", skillsItemPath("release-notes"))
	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("confirm delete: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "DELETE", skillsItemPath("release-notes")) > before
	}, "the delete")
}

// TestSkillsSettingsOpensTheDetailDialog protects the detail's contract:
// the row's name and description open the read-out with the scope, the
// status, and the path, and nothing fires on the wire.
func TestSkillsSettingsOpensTheDetailDialog(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openSkillsSettings(t, h)

	if err := tt.Click("release-notes"); err != nil {
		t.Fatalf("the row's name is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return tt.HasText("Skill release-notes details")
	}, "the detail dialog")
	for _, want := range []string{"Description", "Scope", "Status", "Enabled", "Path",
		"/skills/release-notes/SKILL.md"} {
		if !tt.HasText(want) {
			t.Errorf("the detail dialog lost %q: %q", want, tt.Texts())
		}
	}
	// Opening the read-out fires nothing.
	if agentRequests(h, "PATCH", skillsItemPath("release-notes")) != 0 {
		t.Errorf("opening the detail issued a patch")
	}
}

// TestSkillsSettingsCreatesASkill protects the create's contract: an invalid
// draft never leaves the form, and a filled one posts the body and refetches.
func TestSkillsSettingsCreatesASkill(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openSkillsSettings(t, h)
	h.fake.setRoute("POST", skillsPath(), http.StatusCreated, `{"id":"ops-runbook","name":"ops-runbook",
		"description":"Run the ops runbook","scope":"global","source":"file",
		"path":"/skills/ops-runbook/SKILL.md","enabled":true}`)
	h.fake.setRoute("GET", skillsPath(), http.StatusOK, `{"items":[
		{"id":"ops-runbook","name":"ops-runbook","description":"Run the ops runbook",
		 "scope":"global","source":"file","path":"/skills/ops-runbook/SKILL.md","enabled":true}]}`)

	if err := tt.Click("New skill"); err != nil {
		t.Fatalf("New skill is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return tt.HasText("This creates <ConfigHome>/skills/<name>/SKILL.md")
	}, "the create form")

	before := agentRequests(h, "POST", skillsPath())
	// A short name never leaves.
	clickField(t, tt, "Name")
	tt.Type("ab")
	clickField(t, tt, "Description")
	tt.Type("Run the ops runbook")
	clickField(t, tt, "Instructions")
	tt.Type("Follow the runbook.")
	settleFrames(tt, 8)
	if got := agentRequests(h, "POST", skillsPath()); got != before {
		t.Fatalf("an invalid draft fired %d requests, want none", got-before)
	}
	// A valid draft does.
	clickField(t, tt, "Name")
	tt.Type("c")
	settleFrames(tt, 8)
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("Save is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return agentRequests(h, "POST", skillsPath()) > before
	}, "the create")
	bodies := h.fake.postBodies("/skill-definitions")
	if len(bodies) == 0 {
		t.Fatalf("no create body reached the fake")
	}
	body := bodies[len(bodies)-1]
	for _, want := range []string{`"name":"abc"`, `"body":"Follow the runbook."`} {
		if !strings.Contains(body, want) {
			t.Errorf("the create body lost %s: %s", want, body)
		}
	}
	awaitSettings(t, tt, func() bool {
		return textsContain(tt.Texts(), "Run the ops runbook")
	}, "the refetched listing")
}

// TestSkillsSettingsEmptyStateOffersCreate protects the empty state's
// contract: the dashed state offers the create, and it opens the form.
func TestSkillsSettingsEmptyStateOffersCreate(t *testing.T) {
	h := newDesktopHarness(t)
	tt := openSkillsSettingsWith(t, h, skillsWireEmpty, "No skills yet")

	if !tt.HasText("No skills yet") {
		t.Fatalf("the empty state is missing: %q", tt.Texts())
	}
	if err := tt.Click("Create a skill"); err != nil {
		t.Fatalf("Create a skill is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return tt.HasText("This creates <ConfigHome>/skills/<name>/SKILL.md")
	}, "the create form")
}

// TestSkillsDiagnosticsBannerExpands protects the banner's contract: the
// collapsed summary is always there when findings exist, and opening it
// lists each finding's severity, code, and message.
func TestSkillsDiagnosticsBannerExpands(t *testing.T) {
	h := newDesktopHarness(t)
	body := `{"items":[{"id":"claude-skill","name":"claude-skill","description":"From Claude",
		"scope":"global","source":"compat","enabled":true}],
		"diagnostics":[{"severity":"error","code":"config_skill_unavailable",
		"path":"skills.remote","source":"/x","message":"skill definition could not be read"}]}`
	tt := openSkillsSettingsWith(t, h, body, "From Claude")

	if !tt.HasText("1 errors, 0 warnings") {
		t.Fatalf("the diagnostics summary is missing: %q", tt.Texts())
	}
	if tt.HasText("skill definition could not be read") {
		t.Fatalf("the findings show before the banner opens")
	}
	if err := tt.Click("1 errors, 0 warnings loading this workspace's skills"); err != nil {
		t.Fatalf("the banner is not clickable: %v", err)
	}
	awaitSettings(t, tt, func() bool {
		return tt.HasText("skill definition could not be read")
	}, "the expanded findings")
	if !tt.HasText("config_skill_unavailable") || !tt.HasText("ERROR") {
		t.Errorf("the expanded finding lost its code or severity: %q", tt.Texts())
	}
}
