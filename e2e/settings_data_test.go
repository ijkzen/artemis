//go:build e2e

package e2e_test

import (
	"path/filepath"
	"testing"
	"time"
)

// The data pages over real server state: the Permissions page's saved
// rules grow out of the UI's own Always-allow decisions, and the Projects
// page registers, renames, relocates, and summarizes a real folder.

// TestPermissionsSavedRuleLifecycle protects the Permissions page: the
// Always-allow answer lands a rule, the row's inline edit patches the
// resource through the server, and the row's delete empties the list —
// the server's records matching at each step.
func TestPermissionsSavedRuleLifecycle(t *testing.T) {
	t.Parallel()

	ask := stubTool{Name: "read", Args: `{"path":".env"}`}
	f := startApp(t, startOptions{
		stub: []stubTurn{
			{Tools: []stubTool{ask}},
			{Text: []string{"first answer"}},
			{Tools: []stubTool{ask}},
			{Text: []string{"second answer"}},
		},
		workspaceFiles: map[string]string{
			".env":      "SECRET_TOKEN=e2e-token-value\n",
			"README.md": "# e2e workspace\n",
		},
		registerWorkspace: true,
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))

	// The Always allow answer writes the rule the way the approval dock's
	// second option does.
	approvalAskAndOpen(f, "read the env file")
	chooseDockOption(f, "approval-option-1")
	f.waitTree(20*time.Second, "the first turn to complete", composerIdle)

	var saved struct {
		Items []struct {
			ID       string `json:"id"`
			Action   string `json:"action"`
			Resource string `json:"resource"`
		} `json:"items"`
	}
	if err := f.api.do("GET", "/api/v1/permissions/saved?workspaceID="+f.workspaceID, nil, &saved); err != nil {
		t.Fatalf("list saved rules: %v", err)
	}
	if len(saved.Items) != 1 {
		t.Fatalf("the Always answer saved %d rules, want 1", len(saved.Items))
	}
	rule := saved.Items[0]

	// The page's row carries the rule: its Edit control is the marker the
	// navigation waits for.
	openSettings(f)
	gotoSettingsPage(f, "permissions", "rule-edit-"+rule.ID)
	f.waitTree(5*time.Second, "the rule's action and resource to show", func(s *treeSnapshot) bool {
		return s.hasText(rule.Action) && s.hasText(rule.Resource)
	})

	// The inline edit patches the resource: the row re-renders with the
	// saved value once the edit closes.
	f.press("rule-edit-" + rule.ID)
	f.waitTree(5*time.Second, "the inline editor", func(s *treeSnapshot) bool {
		return s.byKey("rule-edit") != nil
	})
	f.typeInto("rule-edit", ".envx")
	pressLabelWhenEnabled(f, "Save")
	f.waitTree(10*time.Second, "the edited resource to show", func(s *treeSnapshot) bool {
		tree := f.client.tree(f.winID)
		return tree.byKey("rule-edit") == nil && tree.hasText(".envx")
	})
	var after struct {
		Items []struct {
			ID       string `json:"id"`
			Resource string `json:"resource"`
		} `json:"items"`
	}
	if err := f.api.do("GET", "/api/v1/permissions/saved?workspaceID="+f.workspaceID, nil, &after); err != nil {
		t.Fatalf("list saved rules after the edit: %v", err)
	}
	if len(after.Items) != 1 || after.Items[0].Resource != ".envx" {
		t.Errorf("the edit patched %+v, want one rule with resource .envx", after.Items)
	}

	// The row's delete empties the list, on the page and on the server.
	f.pressLabel("Delete")
	f.waitTree(10*time.Second, "the rule row to vanish", func(s *treeSnapshot) bool {
		tree := f.client.tree(f.winID)
		return tree.byKey("rule-edit-"+rule.ID) == nil && tree.hasText("No saved rules")
	})
	var empty struct {
		Items []struct{} `json:"items"`
	}
	if err := f.api.do("GET", "/api/v1/permissions/saved?workspaceID="+f.workspaceID, nil, &empty); err != nil {
		t.Fatalf("list saved rules after the delete: %v", err)
	}
	if len(empty.Items) != 0 {
		t.Errorf("the delete left %d rules on the server", len(empty.Items))
	}
}

// evalSymlinks resolves one path the way the server records it.
func evalSymlinks(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("resolve %s: %v", path, err)
	}
	return resolved
}

// TestWorkspacesRegisterRenameRelocate protects the Projects page: the
// register form adds a real folder, the row renames through its display
// name, the relocate points the same workspace at another folder, and the
// details view summarizes the workspace — the server's record following
// each step.
func TestWorkspacesRegisterRenameRelocate(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub: []stubTurn{{Text: []string{"a reply"}}},
	})
	extraA := f.dir + "/extra-a"
	extraB := f.dir + "/extra-b"
	if err := writeFiles(extraA, map[string]string{"A.md": "# a\n"}); err != nil {
		t.Fatal(err)
	}
	if err := writeFiles(extraB, map[string]string{"B.md": "# b\n"}); err != nil {
		t.Fatal(err)
	}
	// The daemon records the resolved root: macOS resolves /var/folders
	// through /private/var.
	extraA = evalSymlinks(t, extraA)
	extraB = evalSymlinks(t, extraB)

	openSettings(f)
	gotoSettingsPage(f, "workspaces", "workspace-root")
	if f.client.tree(f.winID).hasText("No projects yet") == false {
		t.Errorf("the empty page does not say so\n%s", f.client.tree(f.winID).summarize(80))
	}

	// The register's submit stays disabled while the path is empty.
	f.waitTree(5*time.Second, "the submit to stay disabled while empty", func(s *treeSnapshot) bool {
		submit := f.client.tree(f.winID).byKey("workspace-submit-root")
		return submit != nil && submit.Disabled()
	})

	// The registered row appears with the folder's own name. The typed
	// path registers the folder.
	f.typeInto("workspace-root", extraA)
	f.press("workspace-submit-root")
	f.waitTree(15*time.Second, "the registered row", func(s *treeSnapshot) bool {
		return s.hasText("extra-a")
	})
	var list struct {
		Items []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			Root string `json:"root"`
		} `json:"items"`
	}
	if err := f.api.do("GET", "/api/v1/workspaces", nil, &list); err != nil {
		t.Fatalf("list workspaces: %v", err)
	}
	if len(list.Items) != 1 || list.Items[0].Root != extraA {
		t.Fatalf("the server carries %+v, want one workspace at %s", list.Items, extraA)
	}
	workspaceID := list.Items[0].ID

	// Rename through the row's form: the display name changes, the folder
	// does not. The press waits for the row's control — the row's render
	// can land a frame before its buttons do.
	f.pressNode(f.waitTree(5*time.Second, "the row's rename control", func(s *treeSnapshot) bool {
		return s.byKey("workspace-rename") != nil
	}).byKey("workspace-rename"))
	f.waitTree(5*time.Second, "the rename form", func(s *treeSnapshot) bool {
		return s.byKey("workspace-name") != nil
	})
	f.typeInto("workspace-name", "Extra Project")
	f.press("workspace-submit-name")
	f.waitTree(10*time.Second, "the renamed row", func(s *treeSnapshot) bool {
		return s.hasText("Extra Project")
	})

	// Relocate through the row's form: the same workspace points at the
	// other folder; sessions keep their history. The press waits for the
	// row's control and retries once — the page's re-renders can swallow
	// a press that lands between two frames.
	f.pressNode(f.waitTree(5*time.Second, "the row's relocate control", func(s *treeSnapshot) bool {
		return s.byKey("workspace-relocate") != nil
	}).byKey("workspace-relocate"))
	if !f.waitTreeOk(5*time.Second, func(s *treeSnapshot) bool {
		return s.byKey("workspace-root") != nil
	}) {
		f.pressNode(f.client.tree(f.winID).byKey("workspace-relocate"))
	}
	f.waitTree(5*time.Second, "the relocate form", func(s *treeSnapshot) bool {
		return s.byKey("workspace-root") != nil
	})
	f.typeInto("workspace-root", extraB)
	f.press("workspace-submit-root")
	f.waitTree(15*time.Second, "the relocation to land", func(s *treeSnapshot) bool {
		var fresh struct {
			Items []struct {
				ID   string `json:"id"`
				Root string `json:"root"`
			} `json:"items"`
		}
		if err := f.api.do("GET", "/api/v1/workspaces", nil, &fresh); err != nil {
			return false
		}
		for _, ws := range fresh.Items {
			if ws.ID == workspaceID && ws.Root == extraB {
				return true
			}
		}
		return false
	})
	f.waitTree(5*time.Second, "the relocation's note", func(s *treeSnapshot) bool {
		return s.hasText("Project folder updated")
	})

	// The details view summarizes the workspace: real counts from the
	// server's overview. The row itself is a keyed column with no role —
	// it emits no a11y node — so the row's presence is its name.
	f.press("workspace-view")
	f.waitTree(15*time.Second, "the summary line", func(s *treeSnapshot) bool {
		return s.hasText("Sessions ") && s.hasText("Worktrees ")
	})
	if !f.client.tree(f.winID).hasText("Extra Project") {
		t.Error("the workspace row vanished during the overview")
	}
}
