//go:build e2e

package e2e_test

import (
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/version"
)

// TestMobileSettingsCategoriesPushPop protects the Settings category list
// and every category's push and back navigation on the phone shell.
func TestMobileSettingsCategoriesPushPop(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{})
	categories := []string{
		"general", "servers", "about",
		"providers", "agents", "commands", "skills", "mcp",
		"workspaces",
	}
	mf.selectBottomTab("Settings")
	mf.waitTree(10*time.Second, "the settings category list", func(s *treeSnapshot) bool {
		return s.byKey("settings-cat-general") != nil
	})
	for _, key := range categories {
		if mf.client.tree(mf.winID).byKey("settings-cat-"+key) == nil {
			t.Fatalf("category %s missing from the settings root list", key)
		}
		mf.press("settings-cat-" + key)
		mf.waitTree(8*time.Second, "the pushed page for "+key, func(s *treeSnapshot) bool {
			return s.byKey("settings-back") != nil && s.byKey("settings-cat-"+key) == nil
		})
		mf.press("settings-back")
		mf.waitTree(8*time.Second, "back at the category list after "+key, func(s *treeSnapshot) bool {
			return s.byKey("settings-cat-"+key) != nil && s.byKey("settings-back") == nil
		})
	}
}

// TestMobileSettingsSearchJumpsToRow searches settings, taps the
// Appearance hit and lands on General with the appearance control shown.
func TestMobileSettingsSearchJumpsToRow(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{})
	mf.goSettingsRoot()
	mf.press("settings-search-open")
	mf.waitTree(5*time.Second, "the settings search sheet", func(s *treeSnapshot) bool {
		return s.byKey("settings-search-query") != nil
	})
	mf.setField("settings-search-query", "Appearance")
	mf.waitTree(5*time.Second, "the appearance search hit", func(s *treeSnapshot) bool {
		return s.byKey("mobile-settings-hit-general.appearance") != nil
	})
	mf.tapNode(mf.client.tree(mf.winID).byKey("mobile-settings-hit-general.appearance"))
	mf.waitTree(10*time.Second, "the search sheet to close on the General page", func(s *treeSnapshot) bool {
		return s.byKey("settings-search-query") == nil && s.byKey("settings-appearance") != nil
	})
}

// TestMobileSettingsGeneralAppearanceAndStackPersist switches appearance
// to Dark, relaunches the app, and reopens on the saved General page with
// the Dark preference restored from disk.
func TestMobileSettingsGeneralAppearanceAndStackPersist(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{})
	mf.openSettingsCategory("general")
	mf.press("settings-appearance")
	mf.waitTree(5*time.Second, "the appearance popup menu", func(s *treeSnapshot) bool {
		return menuItemByLabel(s, "Dark") != nil
	})
	mf.pressNode(menuItemByLabel(mf.client.tree(mf.winID), "Dark"))
	mf.waitTree(10*time.Second, "the appearance trigger to read Dark", func(s *treeSnapshot) bool {
		b := s.byKey("settings-appearance")
		return b != nil && b.Label == "Appearance: Dark"
	})

	mf.relaunchApp("")
	mf.waitTree(25*time.Second, "the saved General page and Dark choice to restore", func(s *treeSnapshot) bool {
		b := s.byKey("settings-appearance")
		return b != nil && b.Label == "Appearance: Dark"
	})
}

// TestMobileSettingsAboutShowsVersions opens the About category and reads
// client, server and protocol version facts.
func TestMobileSettingsAboutShowsVersions(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{})
	mf.openSettingsCategory("about")
	mf.waitTree(10*time.Second, "the About version facts", func(s *treeSnapshot) bool {
		return s.hasText("Version") && s.hasText(version.Version) &&
			s.hasText("Server") && s.hasText("Protocol")
	})
}

// TestMobileProjectsAddPagePicksAFolder protects the Projects page's add flow
// on the phone: the listing's + pushes the add page, whose folder comes from
// the server's list alone — no path field — and a completed add pops back to
// the listing with the new project's row and its toast.
func TestMobileProjectsAddPagePicksAFolder(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{})
	// A folder on disk, not yet a project, under the daemon's home where the
	// browser sub-view starts.
	extra := mf.primary.home + "/settings-added"
	if err := writeFiles(extra, map[string]string{"NOTES.md": "# added\n"}); err != nil {
		t.Fatal(err)
	}
	extra = evalSymlinks(t, extra)

	mf.openSettingsCategory("workspaces")
	mf.waitTree(10*time.Second, "the Projects listing", func(s *treeSnapshot) bool {
		return s.byKey("workspaces-add") != nil
	})
	if tree := mf.client.tree(mf.winID); tree.byRolePrefix("textField", "Folder path") != nil ||
		tree.hasText("settings-added") {
		t.Errorf("the Projects listing carries a folder form or the unadded folder\n%s", tree.summarize(80))
	}

	// + pushes the create ProjectEditor page in its form view (0-root block),
	// not a bare directory list.
	mf.press("workspaces-add")
	mf.waitTree(10*time.Second, "the create editor page form view", func(s *treeSnapshot) bool {
		return s.byKey("mobile-project-editor-page-browse-empty") != nil && s.byKey("mobile-ws-page-save") != nil
	})
	if tree := mf.client.tree(mf.winID); tree.byRolePrefix("textField", "Folder path") != nil {
		t.Errorf("the create editor still takes a folder path as typed text\n%s", tree.summarize(80))
	}

	// Choose folder enters the embedded browser; picking a row and tapping
	// Choose appends to the draft and returns to the form view.
	mf.press("mobile-project-editor-page-browse-empty")
	mf.waitTree(10*time.Second, "the browser sub-view listing the folder", func(s *treeSnapshot) bool {
		return s.byKey("mobile-ws-page-browse-choose") != nil && s.byKey("mobile-dir-pick-"+extra) != nil
	})
	pickMobileFolder(mf, "mobile-dir-pick-"+extra, extra)
	mf.press("mobile-ws-page-browse-choose")
	mf.waitTree(10*time.Second, "back on the form with the folder in draft", func(s *treeSnapshot) bool {
		return s.byKey("mobile-project-editor-page-primary-badge-0") != nil && s.byKey("mobile-ws-page-save") != nil
	})
	// Nothing written before Create.
	mf.press("mobile-ws-page-save")
	mf.waitTree(15*time.Second, "back on the listing with the added project", func(s *treeSnapshot) bool {
		return s.byKey("mobile-project-editor-page-name") == nil && s.byKey("workspaces-add") != nil &&
			s.hasText("settings-added")
	})
	mf.waitServerWorkspaceRoot("settings-added", extra)
}

// TestMobileMCPCreateEditAndDelete creates an MCP server through the touch
// form, opens its edit form prefilled, renames and saves with replace, then
// deletes it through the edit page's confirm dialog.
func TestMobileMCPCreateEditAndDelete(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		workspaceFiles: map[string]string{"README.md": "# mcp\n"},
	})
	mf.openSettingsCategory("mcp")
	mf.pressMenuButton("mcp-add", "New")
	mf.waitTree(8*time.Second, "the MCP create form", func(s *treeSnapshot) bool {
		return s.byKey("mcp-form-name") != nil
	})
	mf.setField("mcp-form-name", "mobile-mcp-one")
	mf.setField("mcp-form-command", "/usr/bin/true")
	pressAndWaitM(mf, "the MCP create form to save", 15*time.Second, func(s *treeSnapshot) bool {
		return s.byKey("mcp-form-name") == nil
	}, func() {
		if b := mf.client.tree(mf.winID).byKey("mcp-form-save"); b != nil && !b.Disabled() {
			mf.tapNode(b)
		}
	})
	mf.waitTree(15*time.Second, "the created MCP tile", func(s *treeSnapshot) bool {
		return s.byKey("mcp-tile-mobile-mcp-one") != nil
	})

	// Search narrows the tile list to the typed name.
	mf.setField("mcp-search", "mobile-mcp-one")
	mf.waitTree(5*time.Second, "the filtered MCP tile kept", func(s *treeSnapshot) bool {
		return s.byKey("mcp-tile-mobile-mcp-one") != nil
	})

	// Open the edit form through the tile's action sheet: name is fixed on
	// edit, args are editable and round-trip through the daemon config.
	mf.openMenuKey("mcp-tile-mobile-mcp-one")
	mf.chooseAction("Edit mobile-mcp-one")
	mf.waitTree(10*time.Second, "the prefilled MCP edit form", func(s *treeSnapshot) bool {
		n := s.byKey("mcp-form-name")
		cmd := s.byKey("mcp-form-command")
		return n != nil && n.Disabled() && cmd != nil && cmd.Value == "/usr/bin/true" &&
			s.byKey("mcp-form-timeout") != nil
	})
	mf.setField("mcp-form-args", "--verbose one")
	pressAndWaitM(mf, "the MCP edit form to save", 15*time.Second, func(s *treeSnapshot) bool {
		return s.byKey("mcp-form-name") == nil
	}, func() {
		if b := mf.client.tree(mf.winID).byKey("mcp-form-save"); b != nil && !b.Disabled() {
			mf.tapNode(b)
		}
	})
	mf.waitTree(10*time.Second, "the MCP tile still listed after edit", func(s *treeSnapshot) bool {
		return s.byKey("mcp-tile-mobile-mcp-one") != nil
	})

	// Reopen edit to verify the args persisted, then delete from it.
	mf.openMenuKey("mcp-tile-mobile-mcp-one")
	mf.chooseAction("Edit mobile-mcp-one")
	mf.waitTree(10*time.Second, "the reopened edit form with saved args", func(s *treeSnapshot) bool {
		n := s.byKey("mcp-form-args")
		return n != nil && n.Value == "--verbose one" && s.byKey("mcp-form-delete") != nil
	})
	mf.press("mcp-form-delete")
	mf.waitTree(5*time.Second, "the MCP delete confirmation", func(s *treeSnapshot) bool {
		return s.byKey("mcp-remove-action") != nil
	})
	pressAndWaitM(mf, "the MCP server row to be deleted", 15*time.Second, func(s *treeSnapshot) bool {
		return s.byKey("mcp-tile-mobile-mcp-one") == nil && s.byKey("mcp-form-delete") == nil
	}, func() {
		if b := mf.client.tree(mf.winID).byKey("mcp-remove-action"); b != nil {
			mf.tapNode(b)
		}
	})
}

// TestMobileAutomationsCreateEditDiscardAndDelete drives the Scheduled
// tasks bottom tab: draft discard confirmation, scheduled creation,
// status filter and confirmed deletion.
func TestMobileAutomationsCreateDiscardAndDelete(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		workspaceFiles: map[string]string{"README.md": "# auto\n"},
	})
	mf.selectBottomTab("Scheduled tasks")
	mf.waitTree(10*time.Second, "the scheduled tasks list page", func(s *treeSnapshot) bool {
		return s.byKey("automations-add") != nil
	})

	// Create a daily task.
	mf.press("automations-add")
	mf.waitTree(5*time.Second, "the create form", func(s *treeSnapshot) bool {
		return s.byKey("automation-title") != nil
	})
	mf.setField("automation-title", "Mobile Nightly Digest")
	mf.setField("automation-prompt", "Summarize the readme")
	mf.pressMenuButton("automation-schedule-add", "Daily")
	mf.waitTree(5*time.Second, "the Daily schedule row", func(s *treeSnapshot) bool {
		return s.byKey("automation-schedule-remove") != nil && s.hasText("Daily at")
	})
	mf.press("automation-create")
	mf.waitTree(15*time.Second, "the created task card", func(s *treeSnapshot) bool {
		return s.find(func(n *treeNode) bool {
			return n.Role == "button" && strings.HasPrefix(n.keyString, "automation-card-") &&
				n.Label == "Mobile Nightly Digest"
		}) != nil
	})

	// Edit then Back offers the discard prompt; Cancel stays, Discard leaves.
	mf.pressNode(mf.automationCard("Mobile Nightly Digest"))
	mf.waitTree(5*time.Second, "the edit form for the saved task", func(s *treeSnapshot) bool {
		return s.byKey("automation-save") != nil
	})
	mf.setField("automation-title", "Mobile Nightly Digest edited")
	mf.tapNode(mf.client.tree(mf.winID).byKey("automation-back"))
	mf.waitTree(5*time.Second, "the discard confirmation dialog", func(s *treeSnapshot) bool {
		return s.hasText("Discard scheduled task draft?")
	})
	pressAndWaitM(mf, "Cancel to keep the edit draft", 8*time.Second, func(s *treeSnapshot) bool {
		return !s.hasText("Discard scheduled task draft?") && s.byKey("automation-save") != nil
	}, func() {
		if b := mf.client.tree(mf.winID).byRole("button", "Cancel"); b != nil {
			mf.tapNode(b)
		}
	})
	mf.tapNode(mf.client.tree(mf.winID).byKey("automation-back"))
	mf.waitTree(5*time.Second, "the discard dialog to reopen", func(s *treeSnapshot) bool {
		return s.hasText("Discard scheduled task draft?")
	})
	pressAndWaitM(mf, "Discard to return to the list unchanged", 8*time.Second, func(s *treeSnapshot) bool {
		return s.byKey("automation-save") == nil && s.byKey("automations-add") != nil
	}, func() {
		if b := mf.client.tree(mf.winID).byRole("button", "Discard"); b != nil {
			mf.tapNode(b)
		}
	})
	mf.waitTree(5*time.Second, "the original title kept after discard", func(s *treeSnapshot) bool {
		return s.byLabel("Mobile Nightly Digest") != nil
	})

	mf.press("automations-filter-failed")
	mf.waitTree(5*time.Second, "the failed filter to empty", func(s *treeSnapshot) bool {
		return s.hasText("No tasks match this filter")
	})
	mf.press("automations-filter-all")
	card := mf.waitTree(5*time.Second, "the card back under All", func(s *treeSnapshot) bool {
		return s.byLabel("Mobile Nightly Digest") != nil
	}).byLabel("Mobile Nightly Digest")

	mf.chooseCardMenuItem(card, "Delete")
	mf.waitTree(5*time.Second, "the delete confirmation", func(s *treeSnapshot) bool {
		return s.byKey("automation-delete-panel") != nil
	})
	mf.pressInDialog("automation-delete-panel", "Delete")
	mf.waitTree(15*time.Second, "the task deleted and empty state back", func(s *treeSnapshot) bool {
		return s.byLabel("Mobile Nightly Digest") == nil && s.hasText("No scheduled tasks yet")
	})
	mf.selectBottomTab("Sessions")
	mf.waitTree(5*time.Second, "Sessions tab to show the workspace root", func(s *treeSnapshot) bool {
		return s.byKey("workspaces-more") != nil
	})
}

func (mf *mobileFixture) goSettingsRoot() {
	mf.t.Helper()
	mf.selectBottomTab("Settings")
	for i := 0; i < 3; i++ {
		if mf.client.tree(mf.winID).byKey("settings-back") == nil {
			break
		}
		mf.press("settings-back")
	}
	mf.waitTree(8*time.Second, "the settings root list", func(s *treeSnapshot) bool {
		return s.byKey("settings-cat-general") != nil
	})
}

func menuItemByLabel(s *treeSnapshot, label string) *treeNode {
	for i := range s.Nodes {
		n := &s.Nodes[i]
		if strings.HasPrefix(n.Role, "menuItem") && n.Label == label {
			return n
		}
	}
	return nil
}
