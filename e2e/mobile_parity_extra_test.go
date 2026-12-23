//go:build e2e

package e2e_test

import (
	"strings"
	"testing"
	"time"
)

// TestMobileSlashReloadRefreshesSlashCatalog drops a new workspace command
// file on disk after the draft's slash catalog was fetched, runs /reload
// from the slash panel, and sees both a cleared draft and the new command
// in the refreshed panel.
func TestMobileSlashReloadRefreshesSlashCatalog(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		workspaceFiles: map[string]string{
			"README.md":                      "# reload\n",
			".artemis/commands/first-cmd.md": "---\ndescription: Seeded before launch\n---\n\nFirst.\n",
		},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()

	mf.focusComposer()
	mf.typeRaw("/")
	mf.waitTree(10*time.Second, "the initially fetched command catalog", func(s *treeSnapshot) bool {
		return s.byKey("slash-row-command-first-cmd") != nil && s.byKey("slash-row-command-reload") != nil
	})
	// The late command did not exist when the catalog was fetched; it also
	// is not written yet, so the panel cannot know it.
	if mf.client.tree(mf.winID).byKey("slash-row-command-late-cmd") != nil {
		t.Fatal("late command appeared before being written to disk")
	}

	if err := writeFiles(mf.workspace, map[string]string{
		".artemis/commands/late-cmd.md": "---\ndescription: Added after initial fetch\n---\n\nLate.\n",
	}); err != nil {
		t.Fatal(err)
	}

	// Type /reload and run its client-local action row.
	mf.setEditorValue("")
	mf.focusComposer()
	mf.typeRaw("/reload")
	row := mf.waitTree(5*time.Second, "the reload action row", func(s *treeSnapshot) bool {
		return s.byKey("slash-row-command-reload") != nil
	}).byKey("slash-row-command-reload")
	mf.clickNode(row)
	mf.waitTree(15*time.Second, "/reload to clear the draft and close the slash panel", func(s *treeSnapshot) bool {
		return s.byKey("slash-panel") == nil && composerValue(s) == ""
	})

	mf.focusComposer()
	mf.typeRaw("/late-cmd")
	mf.waitTree(15*time.Second, "the newly written command after /reload", func(s *treeSnapshot) bool {
		return s.byKey("slash-row-command-late-cmd") != nil
	})
}

// TestMobileModelPickerDrillsIntoSecondProvider opens the provider
// drill-down from the model sheet, browses another provider's models,
// picks one and sends a prompt to that model on the real daemon.
func TestMobileModelPickerDrillsIntoSecondProvider(t *testing.T) {
	t.Parallel()

	config := `{
  "model": "alpha/a1",
  "providers": {
    "alpha": {
      "protocol": "openai-chat",
      "baseURL": "__STUB_URL__/v1",
      "auth": {"type": "none"},
      "models": {"a1": {"name": "Alpha One", "limit": {"context": 200000, "output": 8192}, "tools": true}}
    },
    "beta": {
      "protocol": "openai-chat",
      "baseURL": "__STUB_URL__/v1",
      "auth": {"type": "none"},
      "models": {"b1": {"name": "Beta One", "limit": {"context": 200000, "output": 8192}, "tools": true}}
    }
  }
}`
	mf := startMobile(t, mobileOptions{
		stub:           []stubTurn{{Text: []string{"beta model reply"}}},
		config:         config,
		workspaceFiles: map[string]string{"README.md": "# drill\n"},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()

	mf.press("model-picker")
	mf.waitTree(10*time.Second, "the model sheet's provider trigger", func(s *treeSnapshot) bool {
		return s.byKey("model-provider-trigger") != nil
	})
	mf.press("model-provider-trigger")
	mf.waitTree(5*time.Second, "the provider drill-down list", func(s *treeSnapshot) bool {
		return s.byKey("provider-list") != nil && s.byKey("provider-alpha") != nil && s.byKey("provider-beta") != nil
	})
	mf.press("provider-beta")
	mf.waitTree(10*time.Second, "the beta model row in the browsed provider", func(s *treeSnapshot) bool {
		return s.byRole("button", "Beta One") != nil
	})
	// Picking a model switches the provider trigger's viewed provider too.
	mf.tapNode(mf.client.tree(mf.winID).byRole("button", "Beta One"))
	time.Sleep(200 * time.Millisecond)
	mf.tapAt(10, 10)
	mf.waitTree(5*time.Second, "the model sheet to close", func(s *treeSnapshot) bool {
		return s.byKey("model-provider-trigger") == nil
	})
	mf.waitTree(10*time.Second, "the model chip to switch to Beta One", func(s *treeSnapshot) bool {
		chip := s.byKey("model-picker")
		return chip != nil && strings.Contains(chip.Label, "Beta One")
	})

	mf.sendPrompt("hello beta model")
	mf.waitTree(25*time.Second, "the beta model turn to complete", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("beta model reply")
	})
	for _, req := range mf.stub.recorded() {
		for _, u := range req.userTexts() {
			if strings.Contains(u, "hello beta model") {
				if req.Model != "b1" {
					t.Fatalf("provider request model = %q, want b1", req.Model)
				}
				return
			}
		}
	}
	t.Fatal("no model request reached b1 after provider drill-down")
}

// TestMobilePromptHistoryRecallsWithArrows drives the editor's real key
// handler through raw Up/Down key input in a focused composer and walks
// older -> newest -> empty prompt history with boundary holds.
// Not parallel: editor keys need this window to hold macOS focus.
func TestMobilePromptHistoryRecallsWithArrows(t *testing.T) {
	mf := startMobile(t, mobileOptions{
		stub: []stubTurn{
			{Text: []string{"older reply"}},
			{Text: []string{"newer reply"}},
		},
		workspaceFiles: map[string]string{"README.md": "# history\n"},
	})
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openNewDraft()
	mf.sendPrompt("older")
	mf.waitTree(25*time.Second, "the older turn to finish", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("older reply")
	})
	mf.sendPrompt("newer")
	mf.waitTree(25*time.Second, "the newer turn to finish", func(s *treeSnapshot) bool {
		return composerIdle(s) && s.hasText("newer reply")
	})

	mf.focusComposer()
	steps := []struct {
		key  string
		want string
	}{
		{"Up", "newer"},
		{"Up", "older"},
		{"Up", "older"},
		{"Down", "newer"},
		{"Down", ""},
	}
	for _, step := range steps {
		mf.client.rawInput(mf.winID, inputEvent{Type: "key", Key: step.key})
		mf.settle()
		mf.waitTree(5*time.Second, "history step to reach "+step.want, func(s *treeSnapshot) bool {
			return composerValue(s) == step.want
		})
	}
}
