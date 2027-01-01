//go:build e2e

package e2e_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// TestSettingsCommandAndSkillRefreshComposerSlash protects the cross-page
// loop from Settings CRUD to the composer's slash catalog: commands and
// skills created in Settings appear in an already-fetched workspace's
// slash panel without restarting, executing a created command expands
// its body to the model, and disabling a skill removes it from the panel.
func TestSettingsCommandAndSkillRefreshComposerSlash(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"command ran reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()

	// Populate the once-per-workspace catalog cache first: the new command
	// and skill do not exist yet.
	f.focusComposer()
	f.typeRaw("/")
	f.waitTree(5*time.Second, "the initial slash panel", func(s *treeSnapshot) bool {
		return s.byKey("slash-row-command-init") != nil
	})
	if f.client.tree(f.winID).byKey("slash-row-command-live-cmd") != nil {
		t.Fatal("live-cmd was unexpectedly present before it was created")
	}
	f.clickNode(f.client.tree(f.winID).byKey("session-list"))
	f.typeComposer("")
	f.waitTree(5*time.Second, "the cleared draft to render a frame", func(s *treeSnapshot) bool {
		ed := s.byRolePrefix("textField", composerInputPrefix)
		return ed != nil && ed.Value == ""
	})

	// Create the command through Settings.
	openSettings(f)
	gotoSettingsPage(f, "commands", "command-scope")
	newCmd := f.client.tree(f.winID).byLabel("New")
	if newCmd == nil {
		newCmd = f.client.tree(f.winID).byLabel("Create a command")
	}
	f.pressNode(newCmd)
	f.waitTree(5*time.Second, "the command create form", func(s *treeSnapshot) bool {
		return s.byKey("command-name") != nil
	})
	f.typeInto("command-name", "live-cmd")
	f.typeInto("command-description", "a command made in settings")
	if p := f.client.tree(f.winID).byKey("command-prompt"); p != nil {
		f.client.actIDText(f.winID, p.ID, "setValue", "COMMAND_BODY_MARKER_9 review the tree")
	}
	pressLabelWhenEnabled(f, "Save")
	f.waitTree(10*time.Second, "the command row", func(s *treeSnapshot) bool {
		return s.byKeyPrefix("command-open-live-cmd") != nil
	})

	// Create the skill through Settings.
	gotoSettingsPage(f, "skills", "skill-search")
	newSkill := f.client.tree(f.winID).byLabel("New skill")
	if newSkill == nil {
		newSkill = f.client.tree(f.winID).byLabel("Create a skill")
	}
	f.pressNode(newSkill)
	f.waitTree(5*time.Second, "the skill create form", func(s *treeSnapshot) bool {
		return s.byKey("skill-name") != nil
	})
	f.typeInto("skill-name", "live-skill")
	f.typeInto("skill-description", "a skill made in settings")
	if b := f.client.tree(f.winID).byKey("skill-body"); b != nil {
		f.client.actIDText(f.winID, b.ID, "setValue", "Use this live skill in tests.")
	}
	pressLabelWhenEnabled(f, "Save")
	f.waitTree(10*time.Second, "the skill row", func(s *treeSnapshot) bool {
		return s.byKey("skill-row-live-skill") != nil
	})

	// Back to the same workspace's draft: both new entries appear in `/`.
	f.press("settings-back")
	f.waitComposer()
	f.focusComposer()
	f.typeRaw("/")
	f.waitTree(10*time.Second, "both Settings-created entries in the slash panel", func(s *treeSnapshot) bool {
		return s.byKey("slash-row-command-live-cmd") != nil && s.byKey("slash-row-skill-live-skill") != nil
	})

	// Execute the created command: the server expands its prompt body to
	// the model and the scripted reply comes back.
	f.press("slash-row-command-live-cmd")
	f.waitTree(5*time.Second, "the command token in the draft", func(s *treeSnapshot) bool {
		ed := s.byRolePrefix("textField", composerInputPrefix)
		return ed != nil && strings.Contains(ed.Value, "live-cmd")
	})
	f.press("primary-send")
	f.waitTree(20*time.Second, "the command turn to complete", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("command ran reply")
	})
	if !strings.Contains(strings.Join(f.stub.userTexts(), "\n"), "COMMAND_BODY_MARKER_9") {
		t.Error("the model never received the created command's expanded prompt body")
	}

	// Disable the skill in Settings: it leaves the slash panel too.
	openSettings(f)
	gotoSettingsPage(f, "skills", "skill-search")
	sw := f.waitTree(10*time.Second, "the live-skill switch", func(s *treeSnapshot) bool {
		return s.byRole("switch", "Enable skill") != nil
	}).byRole("switch", "Enable skill")
	f.pressNode(sw)
	f.waitTree(10*time.Second, "the server to record the disabled skill", func(s *treeSnapshot) bool {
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
			if item.Name == "live-skill" && !item.Enabled {
				return true
			}
		}
		return false
	})

	f.press("settings-back")
	f.waitComposer()
	f.focusComposer()
	f.typeRaw("/")
	f.waitTree(10*time.Second, "the disabled skill to leave the slash panel", func(s *treeSnapshot) bool {
		return s.byKey("slash-row-command-init") != nil &&
			s.byKey("slash-row-skill-live-skill") == nil
	})
}

// TestSlashReloadRefreshesExternalCommandFiles protects /reload: an
// external command file written after the catalog was cached is not in
// the cached panel, and running /reload makes it appear.
func TestSlashReloadRefreshesExternalCommandFiles(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()

	f.focusComposer()
	f.typeRaw("/")
	f.waitTree(5*time.Second, "the initial slash catalog", func(s *treeSnapshot) bool {
		return s.byKey("slash-row-command-init") != nil
	})
	if f.client.tree(f.winID).byKey("slash-row-command-disk-cmd") != nil {
		t.Fatal("disk-cmd listed before the file existed")
	}

	if err := writeFiles(f.workspace, map[string]string{
		".artemis/commands/disk-cmd.md": "---\ndescription: A disk command after reload\n---\n\nDisk body.\n",
	}); err != nil {
		t.Fatal(err)
	}

	// Run /reload from the slash panel (client action, runs on choice).
	f.typeComposer("")
	f.focusComposer()
	f.typeRaw("/reload")
	row := f.waitTree(5*time.Second, "the /reload action row", func(s *treeSnapshot) bool {
		return s.byKey("slash-row-command-reload") != nil
	}).byKey("slash-row-command-reload")
	f.pressNode(row)

	// Reopen the panel: the external command now lists without restart.
	f.waitComposer()
	f.focusComposer()
	f.typeRaw("/")
	f.waitTree(10*time.Second, "the disk command after /reload", func(s *treeSnapshot) bool {
		return s.byKey("slash-row-command-disk-cmd") != nil
	})
}

// TestAgentProfileSelectionReachesModelRequest verifies the aligned build
// and title prompts reach model requests: build carries Artemis default.txt
// plus <env>, and the title side-call carries only title.txt without <env>.
func TestAgentProfileSelectionReachesModelRequest(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Text: []string{"build reply"}},
		},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()
	f.focusComposer()
	f.typeComposer("build the change")
	f.press("primary-send")
	f.waitTree(20*time.Second, "the build turn to complete", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("build reply")
	})

	deadline := time.Now().Add(5 * time.Second)
	for {
		sawBuild := false
		sawTitle := false
		for _, req := range f.stub.recorded() {
			if strings.Contains(req.System, "You are a title generator.") {
				if strings.Contains(req.System, "<env>") || strings.Contains(req.System, "You are Artemis, an interactive CLI tool") {
					t.Fatalf("title request system still carries outer sections: %q", req.System[:min(len(req.System), 200)])
				}
				sawTitle = true
			}
			if strings.Contains(strings.Join(req.userTexts(), "\n"), "build the change") {
				hasEnv := strings.Contains(req.System, "<env>")
				for _, m := range req.Messages {
					var text string
					if json.Unmarshal(m.Content, &text) != nil {
						text = string(m.Content)
					}
					if strings.Contains(text, "<env>") {
						hasEnv = true
					}
				}
				if !strings.Contains(req.System, "You are Artemis, an interactive CLI tool") ||
					!strings.Contains(req.System, "# Tone and style") ||
					!hasEnv ||
					strings.Contains(req.System, "You are in Plan mode") {
					t.Fatalf("main model system prompt mismatch: len=%d artemis=%v tone=%v env=%v plan=%v tail=%q",
						len(req.System),
						strings.Contains(req.System, "You are Artemis, an interactive CLI tool"),
						strings.Contains(req.System, "# Tone and style"),
						strings.Contains(req.System, "<env>"),
						strings.Contains(req.System, "You are in Plan mode"),
						req.System[max(0, len(req.System)-300):])
				}
				sawBuild = true
			}
		}
		if sawBuild && sawTitle {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("missing recorded requests: build=%v title=%v", sawBuild, sawTitle)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestSettingsDefaultModelReachesModelRequest protects the Settings to
// model loop: picking a new default model on the Agents page reaches the
// model server with that model ID on the next session turn.
func TestSettingsDefaultModelReachesModelRequest(t *testing.T) {
	t.Parallel()
	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"default model reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	openSettings(f)
	gotoSettingsPage(f, "agents", "agents-default-model-picker")
	f.press("agents-default-model-picker")
	m2 := f.waitTree(5*time.Second, "the default model popover's m2 row", func(s *treeSnapshot) bool {
		return s.find(func(n *treeNode) bool {
			return strings.HasPrefix(n.Role, "menuItem") && n.Label == "Scripted model two"
		}) != nil
	}).find(func(n *treeNode) bool {
		return strings.HasPrefix(n.Role, "menuItem") && n.Label == "Scripted model two"
	})
	f.pressNode(m2)
	f.waitTree(10*time.Second, "the model patch on the server", func(s *treeSnapshot) bool {
		return configValue(f, "model") == `"scripted/m2"`
	})
	// The popover stays open after a pick; its trigger toggles it closed
	// before the page's back row takes the press.
	f.press("agents-default-model-picker")
	f.waitTree(5*time.Second, "the default model popover to close", func(s *treeSnapshot) bool {
		return s.byKey("model-effort-slider") == nil
	})

	f.press("settings-back")
	f.waitComposer()
	f.press("new-session")
	f.waitComposer()
	f.waitTree(10*time.Second, "the model chip on the new default model", func(s *treeSnapshot) bool {
		n := s.byKey("model-picker")
		return n != nil && strings.Contains(n.Label, "Scripted model two")
	})
	f.typeComposer("run with settings default model")
	f.press("primary-send")
	f.waitTree(20*time.Second, "the turn on the new default model to complete", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("default model reply")
	})
	for _, req := range f.stub.recorded() {
		for _, u := range req.userTexts() {
			if strings.Contains(u, "run with settings default model") {
				if req.Model != "m2" {
					t.Fatalf("model request model = %q, want m2 from Settings", req.Model)
				}
				return
			}
		}
	}
	t.Fatal("no model request carried the settings default-model prompt")
}
