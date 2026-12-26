//go:build e2e

package e2e_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The settings pages: the navigation sweep, the search jump, the general
// page's live language switch, and the entity CRUD flows (providers,
// agents, commands, skills, MCP) the way a user drives them.

// openSettings opens the settings page and waits for its navigation.
func openSettings(f *appFixture) {
	f.t.Helper()
	f.press("sidebar-settings")
	f.waitTree(10*time.Second, "the settings navigation", func(s *treeSnapshot) bool {
		return s.byRole("tab", "Servers") != nil
	})
}

// gotoSettingsPage switches to a settings category and waits for it. The
// press retries once: on a busy frame the tab can be replaced between the
// tree read and the act, and a press that lands nowhere would otherwise
// read as a missing page.
func gotoSettingsPage(f *appFixture, category, markerKey string) {
	f.t.Helper()
	f.press("settings-nav-" + category)
	if !f.waitTreeOk(5*time.Second, func(s *treeSnapshot) bool {
		return s.byKey(markerKey) != nil
	}) {
		f.press("settings-nav-" + category)
	}
	f.waitTree(10*time.Second, "the "+category+" page", func(s *treeSnapshot) bool {
		return s.byKey(markerKey) != nil
	})
}

// pressLabelWhenEnabled waits for a stock button by label to be enabled,
// then presses it: forms keep their save disabled until the bound fields
// settle, and a press on a disabled control is a silent no-op.
func pressLabelWhenEnabled(f *appFixture, label string) {
	f.t.Helper()
	button := f.waitTree(5*time.Second, label+" to enable", func(s *treeSnapshot) bool {
		button := s.byLabel(label)
		return button != nil && !button.Disabled()
	}).byLabel(label)
	f.pressNode(button)
}

// TestSettingsNavSweepAndBack protects the settings navigation: every
// category renders its own page, and the back row returns to the shell.
func TestSettingsNavSweepAndBack(t *testing.T) {
	t.Parallel()

	// The workspace-dependent pages (agents, commands, skills) need a
	// registered project to render their lists.
	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	openSettings(f)

	for _, step := range []struct{ category, marker string }{
		{"general", "settings-theme-select"},
		{"servers", "servers-add"},
		{"providers", "provider-add"},
		{"agents", "agents-search"},
		{"commands", "command-scope"},
		{"skills", "skill-search"},
		{"mcp", "mcp-search"},
		{"workspaces", "workspaces-add"},
	} {
		gotoSettingsPage(f, step.category, step.marker)
	}
	// The About page is versions alone: it carries no keyed control and no
	// release channel.
	f.press("settings-nav-about")
	f.waitTree(10*time.Second, "the About page", func(s *treeSnapshot) bool {
		return s.hasText("Protocol") && s.hasText("stable") == false && s.hasText("Change channel") == false
	})

	// Back returns to the shell's session view.
	f.press("settings-back")
	f.waitTree(5*time.Second, "the shell to return", func(s *treeSnapshot) bool {
		return s.byKey("server-switcher") != nil && s.byRole("tab", "Servers") == nil
	})
}

// TestSettingsSearchJumpsToThePage protects the settings search: the
// entry opens a dialog, typing a query narrows the results, picking the
// result jumps from another category to the target setting's page and
// closes the dialog, and a garbage query shows the search's empty state.
func TestSettingsSearchJumpsToThePage(t *testing.T) {
	t.Parallel()

	// The Agents page, where the session defaults live, needs a registered
	// project to render.
	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	openSettings(f)
	gotoSettingsPage(f, "servers", "servers-add")

	f.press("settings-search")
	f.waitTree(5*time.Second, "the search dialog", func(s *treeSnapshot) bool {
		return s.byKey("settings-search-query") != nil
	})
	f.typeIntoSearch("settings-search-query", "default model")
	f.waitTree(5*time.Second, "the filtered Default model result", func(s *treeSnapshot) bool {
		return s.byKey("settings-search-agents.defaultModel") != nil &&
			s.byKey("settings-search-agents.defaultAgent") == nil
	})

	f.press("settings-search-agents.defaultModel")
	f.waitTree(5*time.Second, "the Agents page after the jump", func(s *treeSnapshot) bool {
		return s.byKey("settings-search-panel") == nil &&
			s.byKey("settings-search-query") == nil &&
			s.byKey("agents-default-model-picker") != nil &&
			s.byKey("agents-default-agent") != nil &&
			s.byKey("servers-add") == nil
	})

	// A query with no match renders the empty state, and Escape closes.
	f.press("settings-search")
	f.waitTree(5*time.Second, "the search dialog again", func(s *treeSnapshot) bool {
		return s.byKey("settings-search-query") != nil
	})
	f.typeIntoSearch("settings-search-query", "zzz-no-such-setting")
	f.waitTree(5*time.Second, "the empty search message", func(s *treeSnapshot) bool {
		return s.hasText("No settings found") && s.byKeyPrefix("settings-search-agents.") == nil
	})
	// The first Escape clears the query inside SearchField; the second
	// one reaches the modal backdrop and closes the dialog.
	f.pressEscape()
	f.waitTree(5*time.Second, "the first Escape to clear the query", func(s *treeSnapshot) bool {
		return s.byKey("settings-search-query") != nil && s.hasText("No settings found") == false
	})
	f.pressEscape()
	f.waitTree(5*time.Second, "the second Escape to close the dialog", func(s *treeSnapshot) bool {
		return s.byKey("settings-search-query") == nil && s.byKey("settings-search-panel") == nil
	})
}

// TestSettingsLanguageSwitchesLive protects the general page's language
// select: choosing 简体中文 re-renders the shell's labels at once, and
// choosing English returns them.
func TestSettingsLanguageSwitchesLive(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{})
	openSettings(f)

	// Choose the Chinese locale from the select's menu.
	f.press("settings-locale-select")
	if zh := f.waitTree(5*time.Second, "the locale menu", func(s *treeSnapshot) bool {
		return s.byLabel("简体中文") != nil
	}).byLabel("简体中文"); zh != nil {
		f.pressNode(zh)
	} else {
		t.Fatal("the locale menu has no 简体中文 item")
	}

	// The settings navigation re-renders in Chinese at once.
	f.waitTree(10*time.Second, "the labels to switch to Chinese", func(s *treeSnapshot) bool {
		return s.byRole("tab", "服务器") != nil
	})

	// Back to English.
	f.press("settings-locale-select")
	if en := f.waitTree(5*time.Second, "the locale menu again", func(s *treeSnapshot) bool {
		return s.byLabel("English") != nil
	}).byLabel("English"); en != nil {
		f.pressNode(en)
	}
	f.waitTree(10*time.Second, "the labels to switch back", func(s *treeSnapshot) bool {
		return s.byRole("tab", "Servers") != nil
	})
}

// TestSettingsGeneralAppearanceSelect protects the appearance select:
// choosing Dark renames the trigger to the choice.
func TestSettingsGeneralAppearanceSelect(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{})
	openSettings(f)
	gotoSettingsPage(f, "general", "settings-theme-select")

	f.press("settings-theme-select")
	if dark := f.waitTree(5*time.Second, "the appearance menu", func(s *treeSnapshot) bool {
		return s.byLabel("Dark") != nil
	}).byLabel("Dark"); dark != nil {
		f.pressNode(dark)
	}
	f.waitTree(5*time.Second, "the select to show Dark", func(s *treeSnapshot) bool {
		button := s.byKey("settings-theme-select")
		return button != nil && strings.Contains(button.Label, "Dark")
	})
}

// TestSettingsProvidersCRUD protects the provider page's create, rename
// and delete through its forms, checking the server's provider list at
// each step rather than only the tile's presence.
func TestSettingsProvidersCRUD(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub: []stubTurn{{Text: []string{"a reply"}}},
	})
	openSettings(f)
	gotoSettingsPage(f, "providers", "provider-add")

	providerListed := func(wantName string, present bool) bool {
		var list struct {
			Providers []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"providers"`
		}
		if err := f.api.do("GET", "/api/v1/providers", nil, &list); err != nil {
			return false
		}
		for _, p := range list.Providers {
			if p.ID == "stub-two" {
				return present && p.Name == wantName
			}
		}
		return !present
	}

	f.press("provider-add")
	f.waitTree(5*time.Second, "the provider draft", func(s *treeSnapshot) bool {
		return s.byKey("prov-new-name") != nil
	})
	f.typeInto("prov-new-name", "Stub Two")
	f.typeInto("prov-new-url", f.stub.server.URL+"/v1")
	f.typeInto("prov-new-key", "e2e-key")
	pressLabelWhenEnabled(f, "Create provider")
	row := f.waitTree(10*time.Second, "the new provider row", func(s *treeSnapshot) bool {
		return s.byKey("provider-stub-two") != nil
	}).byKey("provider-stub-two")
	f.waitTree(10*time.Second, "the server to list stub-two", func(s *treeSnapshot) bool {
		return providerListed("Stub Two", true)
	})

	// Update: rename in the detail form; the idle/debounced save patches
	// the provider on the server.
	f.pressNode(row)
	f.waitTree(5*time.Second, "the provider detail", func(s *treeSnapshot) bool {
		return s.byKey("prov-name") != nil && s.byKey("provider-more") != nil
	})
	f.typeInto("prov-name", "Stub Two Renamed")
	f.waitTree(15*time.Second, "the rename to reach the server", func(s *treeSnapshot) bool {
		return providerListed("Stub Two Renamed", true)
	})

	// Delete through the detail's more menu and confirm, then the server
	// list loses stub-two too.
	f.press("provider-more")
	f.waitTree(5*time.Second, "the delete item", func(s *treeSnapshot) bool {
		return s.byLabel("Delete") != nil
	})
	f.pressLabel("Delete")
	f.waitTree(5*time.Second, "the delete confirmation", func(s *treeSnapshot) bool {
		return s.byLabel("Delete provider") != nil
	})
	f.pressLabel("Delete provider")
	f.waitTree(10*time.Second, "the provider row and server record to vanish", func(s *treeSnapshot) bool {
		return s.byKey("provider-stub-two") == nil && providerListed("", false)
	})
}

// TestSettingsAgentsCRUD protects the agents page's create and delete.
func TestSettingsAgentsCRUD(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	openSettings(f)
	gotoSettingsPage(f, "agents", "agents-search")
	// The list settles its fetch before the actions are live.
	f.waitTree(10*time.Second, "the agents list to settle", func(s *treeSnapshot) bool {
		return s.byLabel("New agent") != nil || s.hasText("0 agents")
	})

	// The create form opens; the press retries once — the list's settle
	// frame can swallow the first one.
	f.pressNode(f.client.tree(f.winID).byLabel("New agent"))
	if !f.waitTreeOk(3*time.Second, func(s *treeSnapshot) bool {
		return s.byKey("agent-name") != nil
	}) {
		if again := f.client.tree(f.winID).byLabel("New agent"); again != nil {
			f.pressNode(again)
		}
	}
	f.waitTree(5*time.Second, "the agent form", func(s *treeSnapshot) bool {
		return s.byKey("agent-name") != nil
	})
	f.typeInto("agent-name", "E2E-Agent")
	f.typeInto("agent-description", "created by the e2e suite")
	if prompt := f.client.tree(f.winID).byKey("agent-prompt"); prompt != nil {
		f.client.actIDText(f.winID, prompt.ID, "setValue", "You are a test agent.")
	}
	pressLabelWhenEnabled(f, "Save")
	f.waitTree(10*time.Second, "the agent row", func(s *treeSnapshot) bool {
		return s.byLabelPrefix("E2E-Agent") != nil
	})

	// The row's switch disables the profile: the PATCH lands on the server
	// and the row wears the disabled badge.
	sw := f.waitTree(10*time.Second, "the row's switch", func(s *treeSnapshot) bool {
		return s.byRole("switch", "Enabled") != nil
	}).byRole("switch", "Enabled")
	f.pressNode(sw)
	f.waitTree(10*time.Second, "the row to disable", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).hasText("Disabled")
	})
	// The server's own listing carries the disable: poll it, the write
	// lags the UI badge by a beat.
	f.waitTree(10*time.Second, "the server to keep the disable", func(s *treeSnapshot) bool {
		var agents struct {
			Items []struct {
				ID      string `json:"id"`
				Name    string `json:"name"`
				Enabled bool   `json:"enabled"`
			} `json:"items"`
		}
		if err := f.api.do("GET", "/api/v1/workspaces/"+f.workspaceID+"/agents", nil, &agents); err != nil {
			return false
		}
		for _, item := range agents.Items {
			if item.Name == "E2E-Agent" && !item.Enabled {
				return true
			}
		}
		return false
	})
	// The switch re-enables it for the edit that follows.
	sw2 := f.client.tree(f.winID).byRole("switch", "Enabled")
	if sw2 == nil {
		t.Fatal("the disabled row lost its switch")
	}
	f.pressNode(sw2)
	f.waitTree(10*time.Second, "the badge to leave", func(s *treeSnapshot) bool {
		return !f.client.tree(f.winID).hasText("Disabled")
	})

	// The row's Edit opens the form prefilled from the server; a renamed
	// description lands back on the row.
	f.pressLabel("Edit")
	f.waitTree(5*time.Second, "the edit form", func(s *treeSnapshot) bool {
		return s.byKey("agent-name") != nil
	})
	if got := f.client.tree(f.winID).byKey("agent-name").Value; got != "E2E-Agent" {
		t.Errorf("the name field = %q, want the saved name", got)
	}
	f.typeInto("agent-description", "edited by the e2e suite")
	pressLabelWhenEnabled(f, "Save")
	f.waitTree(10*time.Second, "the edited description to land", func(s *treeSnapshot) bool {
		return s.hasText("edited by the e2e suite")
	})

	// The row's own Delete control opens the confirmation. While no dialog
	// is open it is the only "Delete" in the tree: the built-in rows show
	// "Inherit default" menus instead. The press retries once — the row
	// re-renders right after the edit save and can swallow a press.
	f.pressLabel("Delete")
	if !f.waitTreeOk(3*time.Second, func(s *treeSnapshot) bool {
		return s.byKey("agents-delete-panel") != nil
	}) {
		f.pressLabel("Delete")
	}
	f.waitTree(5*time.Second, "the agent delete confirmation", func(s *treeSnapshot) bool {
		return s.byKey("agents-delete-panel") != nil
	})
	// The confirm press must land inside the panel: the row's own Delete
	// is still drawn under the dialog and byLabel would return it.
	f.pressInDialog("agents-delete-panel", "Delete")
	f.waitTree(10*time.Second, "the agent row to vanish", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byLabelPrefix("E2E-Agent") == nil
	})
}

// TestSettingsCommandsCRUD protects the commands page's create and delete.
func TestSettingsCommandsCRUD(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	openSettings(f)
	gotoSettingsPage(f, "commands", "command-scope")

	newCommand := f.client.tree(f.winID).byLabel("New")
	if newCommand == nil {
		newCommand = f.client.tree(f.winID).byLabel("Create a command")
	}
	if newCommand == nil {
		t.Fatalf("no create action\n%s", f.client.tree(f.winID).summarize(80))
	}
	f.pressNode(newCommand)
	f.waitTree(5*time.Second, "the command form", func(s *treeSnapshot) bool {
		return s.byKey("command-name") != nil
	})
	f.typeInto("command-name", "e2e-command")
	f.typeInto("command-description", "a command the e2e suite made")
	if prompt := f.client.tree(f.winID).byKey("command-prompt"); prompt != nil {
		f.client.actIDText(f.winID, prompt.ID, "setValue", "Summarize the workspace.")
	}
	pressLabelWhenEnabled(f, "Save")
	f.waitTree(10*time.Second, "the command row", func(s *treeSnapshot) bool {
		return s.byKeyPrefix("command-open-e2e-command") != nil
	})

	// The search narrows the listing and its garbage query empties it.
	f.typeIntoSearch("command-search", "e2e-command")
	f.waitTree(5*time.Second, "the search to keep the row", func(s *treeSnapshot) bool {
		return s.byKeyPrefix("command-open-e2e-command") != nil
	})
	f.typeIntoSearch("command-search", "zzz-nothing")
	f.waitTree(5*time.Second, "the search to empty", func(s *treeSnapshot) bool {
		return s.byKeyPrefix("command-open-e2e-command") == nil
	})
	f.typeIntoSearch("command-search", "")
	f.waitTree(5*time.Second, "the clear to return the row", func(s *treeSnapshot) bool {
		return s.byKeyPrefix("command-open-e2e-command") != nil
	})

	// The row's switch disables the command; the server keeps it.
	sw := f.waitTree(10*time.Second, "the command's switch", func(s *treeSnapshot) bool {
		return s.byRole("switch", "Enabled") != nil
	}).byRole("switch", "Enabled")
	f.pressNode(sw)
	f.waitTree(10*time.Second, "the server to keep the disable", func(s *treeSnapshot) bool {
		var defs struct {
			Items []struct {
				ID      string `json:"id"`
				Enabled bool   `json:"enabled"`
			} `json:"items"`
		}
		if err := f.api.do("GET", "/api/v1/workspaces/"+f.workspaceID+"/command-definitions", nil, &defs); err != nil {
			return false
		}
		for _, item := range defs.Items {
			if item.ID == "e2e-command" && !item.Enabled {
				return true
			}
		}
		return false
	})
	// The switch re-enables it for the edit that follows.
	sw2 := f.client.tree(f.winID).byRole("switch", "Enabled")
	if sw2 == nil {
		t.Fatal("the disabled row lost its switch")
	}
	f.pressNode(sw2)
	f.waitTree(10*time.Second, "the server to keep the enable", func(s *treeSnapshot) bool {
		var defs struct {
			Items []struct {
				ID      string `json:"id"`
				Enabled bool   `json:"enabled"`
			} `json:"items"`
		}
		if err := f.api.do("GET", "/api/v1/workspaces/"+f.workspaceID+"/command-definitions", nil, &defs); err != nil {
			return false
		}
		for _, item := range defs.Items {
			if item.ID == "e2e-command" && item.Enabled {
				return true
			}
		}
		return false
	})

	// The row's click opens the edit view prefilled, the name pinned to
	// the file; an edited description saves back to the server.
	row := f.client.tree(f.winID).byKeyPrefix("command-open-e2e-command")
	f.pressNode(row)
	f.waitTree(5*time.Second, "the edit view", func(s *treeSnapshot) bool {
		return s.byKey("command-description") != nil
	})
	if name := f.client.tree(f.winID).byKey("command-name"); name == nil || !name.Disabled() {
		t.Errorf("the name field is editable on an edit\n%s", f.client.tree(f.winID).summarize(60))
	}
	f.typeInto("command-description", "edited by the e2e suite")
	pressLabelWhenEnabled(f, "Save")
	f.waitTree(10*time.Second, "the edited description to land", func(s *treeSnapshot) bool {
		return s.hasText("edited by the e2e suite") &&
			s.byKeyPrefix("command-open-e2e-command") != nil
	})

	// Delete from the edit form: Cancel keeps the command on the server;
	// the second confirmation removes it and closes the form and dialog.
	row = f.client.tree(f.winID).byKeyPrefix("command-open-e2e-command")
	f.pressNode(row)
	f.waitTree(5*time.Second, "the command edit form before delete", func(s *treeSnapshot) bool {
		return s.byKey("command-description") != nil
	})
	commandOnServer := func() bool {
		var defs struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		if err := f.api.do("GET", "/api/v1/workspaces/"+f.workspaceID+"/command-definitions", nil, &defs); err != nil {
			return true
		}
		for _, item := range defs.Items {
			if item.ID == "e2e-command" {
				return true
			}
		}
		return false
	}
	f.pressLabel("Delete")
	f.waitTree(5*time.Second, "the command delete dialog", func(s *treeSnapshot) bool {
		return s.byKey("commands-delete-panel") != nil
	})
	f.pressInDialog("commands-delete-panel", "Cancel")
	f.waitTree(5*time.Second, "cancel closes the dialog without deleting", func(s *treeSnapshot) bool {
		return s.byKey("commands-delete-panel") == nil && s.byKey("command-description") != nil
	})
	if !commandOnServer() {
		t.Fatal("cancel deleted the command on the server")
	}

	f.pressLabel("Delete")
	f.waitTree(5*time.Second, "the command delete dialog again", func(s *treeSnapshot) bool {
		return s.byKey("commands-delete-panel") != nil
	})
	f.pressInDialog("commands-delete-panel", "Delete")
	f.waitTree(10*time.Second, "the dialog, form, row and server record to go", func(s *treeSnapshot) bool {
		return s.byKey("commands-delete-panel") == nil &&
			s.byKey("command-description") == nil &&
			s.byKeyPrefix("command-open-e2e-command") == nil &&
			!commandOnServer()
	})
}

// TestSettingsSkillsCRUD protects the skills page's create, search,
// toggle, and delete.
func TestSettingsSkillsCRUD(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	openSettings(f)
	gotoSettingsPage(f, "skills", "skill-search")

	newSkill := f.client.tree(f.winID).byLabel("New skill")
	if newSkill == nil {
		// The empty state offers the create action under its own name.
		newSkill = f.client.tree(f.winID).byLabel("Create a skill")
	}
	if newSkill == nil {
		t.Fatalf("no create action\n%s", f.client.tree(f.winID).summarize(80))
	}
	f.pressNode(newSkill)
	f.waitTree(5*time.Second, "the skill form", func(s *treeSnapshot) bool {
		return s.byKey("skill-name") != nil
	})
	f.typeInto("skill-name", "e2e-skill")
	f.typeInto("skill-description", "a skill the e2e suite made")
	if body := f.client.tree(f.winID).byKey("skill-body"); body != nil {
		f.client.actIDText(f.winID, body.ID, "setValue", "Use this skill in tests.")
	}
	pressLabelWhenEnabled(f, "Save")
	f.waitTree(10*time.Second, "the skill row", func(s *treeSnapshot) bool {
		return s.byKey("skill-row-e2e-skill") != nil
	})

	// A second user skill gives the search something to drop.
	newOther := f.client.tree(f.winID).byLabel("New skill")
	if newOther == nil {
		t.Fatal("no New skill action")
	}
	f.pressNode(newOther)
	f.waitTree(5*time.Second, "the second skill form", func(s *treeSnapshot) bool {
		return s.byKey("skill-name") != nil
	})
	f.typeInto("skill-name", "e2e-other")
	f.typeInto("skill-description", "the other skill")
	if body := f.client.tree(f.winID).byKey("skill-body"); body != nil {
		f.client.actIDText(f.winID, body.ID, "setValue", "Another skill for the search to drop.")
	}
	pressLabelWhenEnabled(f, "Save")
	f.waitTree(10*time.Second, "the other row", func(s *treeSnapshot) bool {
		return s.byKey("skill-row-e2e-other") != nil
	})

	// The search narrows to the match and drops the other skill's row.
	f.typeIntoSearch("skill-search", "e2e-skill")
	f.waitTree(5*time.Second, "the search to narrow", func(s *treeSnapshot) bool {
		return s.byKey("skill-row-e2e-skill") != nil &&
			s.byKey("skill-row-e2e-other") == nil
	})

	// The narrowed row's switch disables the skill; the server keeps it.
	sw := f.waitTree(10*time.Second, "the skill's switch", func(s *treeSnapshot) bool {
		return s.byRole("switch", "Enable skill") != nil
	}).byRole("switch", "Enable skill")
	f.pressNode(sw)
	f.waitTree(10*time.Second, "the server to keep the disable", func(s *treeSnapshot) bool {
		var defs struct {
			Items []struct {
				Name    string `json:"name"`
				Enabled bool   `json:"enabled"`
			} `json:"items"`
		}
		if err := f.api.do("GET", "/api/v1/workspaces/"+f.workspaceID+"/skill-definitions", nil, &defs); err != nil {
			return false
		}
		for _, item := range defs.Items {
			if item.Name == "e2e-skill" && !item.Enabled {
				return true
			}
		}
		return false
	})

	// The clear returns both rows.
	f.typeIntoSearch("skill-search", "")
	f.waitTree(5*time.Second, "the clear to return both rows", func(s *treeSnapshot) bool {
		return s.byKey("skill-row-e2e-skill") != nil &&
			s.byKey("skill-row-e2e-other") != nil
	})

	// Delete through the row's own delete control and the confirmation.
	if deleteBtn := f.client.tree(f.winID).byKey("skill-delete-e2e-skill"); deleteBtn != nil {
		f.pressNode(deleteBtn)
	} else {
		t.Fatalf("no delete control on the skill row\n%s", f.client.tree(f.winID).summarize(80))
	}
	f.waitTree(5*time.Second, "the skill delete dialog", func(s *treeSnapshot) bool {
		return s.byKey("skills-delete-panel") != nil
	})
	// The row's own delete control is still drawn under the dialog, so the
	// confirm press must be scoped to the panel.
	f.pressInDialog("skills-delete-panel", "Delete")
	f.waitTree(10*time.Second, "the skill row to vanish", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byKey("skill-row-e2e-skill") == nil
	})
}

// TestSettingsMCPPicksFormAndValidation protects the MCP page: the form
// validates an empty name, a filled stdio form saves, the row's switch
// toggles, and delete confirms.
func TestSettingsMCPPicksFormAndValidation(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	openSettings(f)
	gotoSettingsPage(f, "mcp", "mcp-search")

	newServer := f.client.tree(f.winID).byLabel("New")
	if newServer == nil {
		newServer = f.client.tree(f.winID).byLabel("New MCP server")
	}
	if newServer == nil {
		t.Fatalf("no New MCP action\n%s", f.client.tree(f.winID).summarize(80))
	}
	f.pressNode(newServer)
	f.waitTree(5*time.Second, "the MCP form", func(s *treeSnapshot) bool {
		return s.byKey("mcp-form-name") != nil
	})

	// The empty draft's validation is the disabled Save: nothing leaves
	// the form until the name fills.
	f.waitTree(5*time.Second, "Save to stay disabled on the empty draft", func(s *treeSnapshot) bool {
		save := f.client.tree(f.winID).byLabel("Save")
		return save != nil && save.Disabled()
	})

	// Fill the stdio form and save.
	f.typeInto("mcp-form-name", "e2e-echo")
	commandField := f.client.tree(f.winID).byKey("mcp-form-command")
	if commandField == nil {
		t.Fatal("no command field on the MCP form")
	}
	f.client.actIDText(f.winID, commandField.ID, "setValue", "/bin/echo")
	pressLabelWhenEnabled(f, "Save")
	f.waitTree(15*time.Second, "the MCP row", func(s *treeSnapshot) bool {
		return s.byKey("mcp-row-e2e-echo") != nil
	})

	// A second server whose binary cannot exec: the row reports the real
	// failure, and its Details popover carries the error.
	f.pressNode(f.waitTree(5*time.Second, "the New action again", func(s *treeSnapshot) bool {
		return s.byLabel("New") != nil || s.byLabel("New MCP server") != nil
	}).find(func(n *treeNode) bool {
		return n.Label == "New" || n.Label == "New MCP server"
	}))
	f.waitTree(5*time.Second, "the broken form", func(s *treeSnapshot) bool {
		return s.byKey("mcp-form-name") != nil
	})
	f.typeInto("mcp-form-name", "e2e-broken")
	if command := f.client.tree(f.winID).byKey("mcp-form-command"); command != nil {
		f.client.actIDText(f.winID, command.ID, "setValue", "/e2e-no-such-binary")
	}
	pressLabelWhenEnabled(f, "Save")
	// The row's failure line: the Details trigger only exists when the
	// connection failed.
	f.waitTree(20*time.Second, "the broken row", func(s *treeSnapshot) bool {
		return s.byKey("mcp-row-e2e-broken") != nil &&
			s.byKey("mcp-failure-e2e-broken") != nil
	})
	f.press("mcp-failure-e2e-broken")
	f.waitTree(5*time.Second, "the failure popover", func(s *treeSnapshot) bool {
		return s.hasText("Error details")
	})
	f.pressEscape()
	f.waitTree(5*time.Second, "the popover to close", func(s *treeSnapshot) bool {
		return !f.client.tree(f.winID).hasText("Error details")
	})

	// The search narrows the listing; the garbage query empties it.
	f.typeIntoSearch("mcp-search", "e2e-echo")
	f.waitTree(5*time.Second, "the search to narrow", func(s *treeSnapshot) bool {
		return s.byKey("mcp-row-e2e-echo") != nil && s.byKey("mcp-row-e2e-broken") == nil
	})
	f.typeIntoSearch("mcp-search", "zzz-nothing")
	f.waitTree(5*time.Second, "the search to empty", func(s *treeSnapshot) bool {
		return s.byKey("mcp-row-e2e-echo") == nil
	})
	f.typeIntoSearch("mcp-search", "")
	f.waitTree(5*time.Second, "the clear to return both rows", func(s *treeSnapshot) bool {
		return s.byKey("mcp-row-e2e-echo") != nil && s.byKey("mcp-row-e2e-broken") != nil
	})

	// The row's click opens the edit form with the name locked; an edited
	// command saves back to the server's declaration.
	row := f.client.tree(f.winID).byKey("mcp-row-e2e-echo")
	f.pressNode(row)
	f.waitTree(5*time.Second, "the edit form", func(s *treeSnapshot) bool {
		return s.byKey("mcp-form-name") != nil
	})
	if name := f.client.tree(f.winID).byKey("mcp-form-name"); name == nil || !name.Disabled() {
		t.Errorf("the edit form's name field is not locked\n%s", f.client.tree(f.winID).summarize(60))
	}
	editCommand := f.client.tree(f.winID).byKey("mcp-form-command")
	if editCommand == nil {
		t.Fatal("no command field on the MCP edit form")
	}
	f.client.actIDText(f.winID, editCommand.ID, "setValue", "/bin/true")
	pressLabelWhenEnabled(f, "Save")
	type mcpServerInfo struct {
		Name    string   `json:"name"`
		State   string   `json:"state"`
		Command []string `json:"command"`
	}
	mcpServer := func(name string) *mcpServerInfo {
		var list struct {
			Servers []mcpServerInfo `json:"servers"`
		}
		if err := f.api.do("GET", "/api/v1/workspaces/"+f.workspaceID+"/mcp", nil, &list); err != nil {
			return nil
		}
		for i := range list.Servers {
			if list.Servers[i].Name == name {
				return &list.Servers[i]
			}
		}
		return nil
	}
	f.waitTree(15*time.Second, "the edited command to reach the server", func(s *treeSnapshot) bool {
		item := mcpServer("e2e-echo")
		return item != nil && len(item.Command) == 1 && item.Command[0] == "/bin/true" &&
			s.byKey("mcp-row-e2e-echo") != nil
	})

	// Toggle the row's enable switch off and back on: the server's state
	// leaves and re-enters the disabled state.
	f.press("mcp-switch-e2e-echo")
	f.waitTree(10*time.Second, "the server to mark e2e-echo disabled", func(s *treeSnapshot) bool {
		item := mcpServer("e2e-echo")
		return item != nil && item.State == "disabled"
	})
	f.press("mcp-switch-e2e-echo")
	f.waitTree(10*time.Second, "the server to re-enable e2e-echo", func(s *treeSnapshot) bool {
		item := mcpServer("e2e-echo")
		return item != nil && item.State != "disabled"
	})

	// Delete from the edit form: Cancel leaves the server entry in place;
	// confirming clicks "Delete server" inside the dialog panel.
	row = f.client.tree(f.winID).byKey("mcp-row-e2e-echo")
	f.pressNode(row)
	f.waitTree(5*time.Second, "the form's delete", func(s *treeSnapshot) bool {
		return s.byKey("mcp-form-delete") != nil
	})
	f.press("mcp-form-delete")
	f.waitTree(5*time.Second, "the MCP delete dialog", func(s *treeSnapshot) bool {
		return s.byKey("mcp-delete-panel") != nil
	})
	f.pressInDialog("mcp-delete-panel", "Cancel")
	f.waitTree(5*time.Second, "cancel closes the MCP delete dialog", func(s *treeSnapshot) bool {
		return s.byKey("mcp-delete-panel") == nil && s.byKey("mcp-form-delete") != nil
	})
	if mcpServer("e2e-echo") == nil {
		t.Fatal("cancel deleted the MCP server on the server")
	}

	f.press("mcp-form-delete")
	f.waitTree(5*time.Second, "the MCP delete dialog again", func(s *treeSnapshot) bool {
		return s.byKey("mcp-delete-panel") != nil
	})
	f.pressInDialog("mcp-delete-panel", "Delete server")
	f.waitTree(10*time.Second, "the dialog, form, row and server entry to go", func(s *treeSnapshot) bool {
		return s.byKey("mcp-delete-panel") == nil &&
			s.byKey("mcp-form-delete") == nil &&
			s.byKey("mcp-row-e2e-echo") == nil &&
			mcpServer("e2e-echo") == nil
	})
}

// TestSettingsAgentsDefaultsCommit protects the Agents page's defaults card:
// the default agent select and the default model picker take picks alone —
// no text field — and each pick lands in the server's config, checked there
// rather than in the control.
func TestSettingsAgentsDefaultsCommit(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	openSettings(f)
	gotoSettingsPage(f, "agents", "agents-default-agent")
	f.waitTree(5*time.Second, "the defaults card", func(s *treeSnapshot) bool {
		return s.byKey("agents-default-model-picker") != nil && s.byKey("cfg-model") == nil
	})
	if tree := f.client.tree(f.winID); tree.byKey("cfg-agent") != nil || tree.hasText("Release channel") {
		t.Errorf("the retired config controls are still on screen\n%s", tree.summarize(80))
	}

	// The default agent: the select offers the primary profiles.
	f.press("agents-default-agent")
	plan := f.waitTree(5*time.Second, "the default agent menu", func(s *treeSnapshot) bool {
		return s.byRole("menuItem", "Plan") != nil && s.byRole("menuItem", "General") == nil
	}).byRole("menuItem", "Plan")
	f.pressNode(plan)
	f.waitTree(10*time.Second, "the default agent on the server", func(s *treeSnapshot) bool {
		return configValue(f, "defaultAgent") == `"plan"`
	})
	f.waitTree(5*time.Second, "the select to show the pick", func(s *treeSnapshot) bool {
		node := s.byKey("agents-default-agent")
		return node != nil && strings.Contains(node.Label, "Plan")
	})

	// The default model: the shared picker's rows are picked, not typed.
	f.press("agents-default-model-picker")
	m2 := f.waitTree(5*time.Second, "the default model popover's m2 row", func(s *treeSnapshot) bool {
		return s.find(func(n *treeNode) bool {
			return strings.HasPrefix(n.Role, "menuItem") && n.Label == "Scripted model two"
		}) != nil
	}).find(func(n *treeNode) bool {
		return strings.HasPrefix(n.Role, "menuItem") && n.Label == "Scripted model two"
	})
	f.pressNode(m2)
	f.waitTree(10*time.Second, "the default model on the server", func(s *treeSnapshot) bool {
		return configValue(f, "model") == `"scripted/m2"`
	})
	f.press("agents-default-model-picker")
	f.waitTree(5*time.Second, "the default model popover to close", func(s *treeSnapshot) bool {
		return s.byKey("model-effort-slider") == nil
	})
}

// configValue reads one value of the server's redacted config as raw JSON,
// empty when it is absent.
func configValue(f *appFixture, key string) string {
	var cfg struct {
		Values map[string]json.RawMessage `json:"values"`
	}
	if err := f.api.do("GET", "/api/v1/config", nil, &cfg); err != nil {
		return ""
	}
	return string(cfg.Values[key])
}
