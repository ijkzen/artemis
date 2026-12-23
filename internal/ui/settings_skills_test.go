package ui

import (
	"net/http"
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
