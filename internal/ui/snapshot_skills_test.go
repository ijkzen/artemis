package ui

import (
	"os"
	"testing"

	"github.com/egoist/mygo/ui"
)

// The Skills settings page's review shots: the listing at two themes and a
// doubled text scale, the diagnostics banner expanded, the detail dialog,
// the delete confirmation, and the empty state.
func TestSnapshotSkillsSettingsReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}

	h := newDesktopHarness(t)
	h.fake.setRoute("GET", skillsPath(), 200, `{"items":[
		{"id":"release-notes","name":"release-notes","description":"Write the release notes from the changelog",
		 "scope":"global","source":"file","path":"/skills/release-notes/SKILL.md","enabled":true},
		{"id":"archived","name":"archived","description":"An old helper",
		 "scope":"global","source":"file","path":"/skills/archived/SKILL.md","enabled":false},
		{"id":"claude-skill","name":"claude-skill","description":"Imported from Claude, read in place",
		 "scope":"global","source":"compat","path":"/home/.claude/skills/claude-skill/SKILL.md","enabled":true},
		{"id":"pinned","name":"pinned","description":"Listed in the configuration",
		 "scope":"global","source":"config","enabled":true},
		{"id":"project-checks","name":"project-checks","description":"Project review rules",
		 "scope":"project","source":"file","path":"/repo/.artemis/skills/project-checks/SKILL.md","enabled":true}],
		"diagnostics":[{"severity":"error","code":"config_skill_unavailable","path":"skills.remote",
		 "source":"/repo/artemis.json","message":"skill definition could not be read"}]}`)
	h.tt.Frame()
	if err := h.tt.Click("Settings"); err != nil {
		t.Fatalf("open the Settings page: %v", err)
	}
	if err := h.tt.Click("Skills"); err != nil {
		t.Fatalf("open the Skills category: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return textsContain(h.tt.Texts(), "Write the release notes from the changelog")
	}, "the Skills listing")
	h.tt.Frame()
	writeSnapshot(t, dir, "skills-settings-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "skills-settings-dark.png", h.tt)
	h.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	h.tt.Frame()
	writeSnapshot(t, dir, "skills-settings-text-200.png", h.tt)
	h.tt.SetPreferences(ui.Preferences{})
	h.tt.SetDark(false)
	h.tt.Frame()
	// The workspace scope: the select reads the workspace's name, and the
	// listing swaps to the project's rows.
	if err := h.tt.Click("User"); err != nil {
		t.Fatalf("the scope select is not clickable: %v", err)
	}
	if err := h.tt.Click("repo"); err != nil {
		t.Fatalf("the workspace choice is not clickable: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return h.tt.HasText("Project review rules")
	}, "the project listing")
	h.tt.Frame()
	writeSnapshot(t, dir, "skills-settings-project-light.png", h.tt)
	h.d.mu.Lock()
	h.d.skillScope = "user"
	h.d.mu.Unlock()
	h.tt.Frame()

	// The diagnostics banner opens over the findings.
	if err := h.tt.Click("1 errors, 0 warnings loading this workspace's skills"); err != nil {
		t.Fatalf("the diagnostics banner is not clickable: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return h.tt.HasText("skill definition could not be read")
	}, "the expanded findings")
	h.tt.Frame()
	writeSnapshot(t, dir, "skills-settings-diagnostics-light.png", h.tt)

	// The detail read-out.
	if err := h.tt.Click("release-notes"); err != nil {
		t.Fatalf("the row's name is not clickable: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return h.tt.HasText("Skill release-notes details")
	}, "the detail dialog")
	overlaySettle(h.tt)
	writeSnapshot(t, dir, "skills-settings-detail-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "skills-settings-detail-dark.png", h.tt)
	h.tt.SetDark(false)
	h.tt.Frame()
	h.d.mu.Lock()
	h.d.skillDetailOpen = false
	h.d.skillDiagOpen = false
	h.d.mu.Unlock()
	overlaySettle(h.tt)

	// The delete confirmation.
	if err := h.tt.Click("Delete"); err != nil {
		t.Fatalf("the delete trigger is not clickable: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return h.tt.HasText(`Delete skill "release-notes"?`)
	}, "the delete dialog")
	overlaySettle(h.tt)
	writeSnapshot(t, dir, "skills-settings-delete-light.png", h.tt)
	h.d.mu.Lock()
	h.d.skillDeleteOpen = false
	h.d.mu.Unlock()
	overlaySettle(h.tt)

	// The create form replaces the listing in place.
	if err := h.tt.Click("New skill"); err != nil {
		t.Fatalf("New skill is not clickable: %v", err)
	}
	awaitSettings(t, h.tt, func() bool {
		return h.tt.HasText("This creates <ConfigHome>/skills/<name>/SKILL.md")
	}, "the create form")
	writeSnapshot(t, dir, "skills-settings-create-light.png", h.tt)
	h.d.mu.Lock()
	h.d.skillFormOpen = false
	h.d.mu.Unlock()
	overlaySettle(h.tt)

	// The empty state.
	h.fake.setRoute("GET", skillsPath(), 200, `{"items":[]}`)
	h.d.mu.Lock()
	delete(h.d.skillTried, wireWorkspace)
	h.d.mu.Unlock()
	h.tt.Frame()
	awaitSettings(t, h.tt, func() bool {
		return h.tt.HasText("No skills yet")
	}, "the empty state")
	h.tt.Frame()
	writeSnapshot(t, dir, "skills-settings-empty-light.png", h.tt)
}
