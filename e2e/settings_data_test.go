//go:build e2e

package e2e_test

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

// The Projects page over real server state: the top bar's + opens the add
// page, where the folder comes from the server's picker alone; the row
// renames through its display name, the relocate page points the same
// project at another folder picked the same way, and the details view
// summarizes it — the server's record following each step.

// pickProjectFolder enters a folder in the picker keyed prefix: pressing the
// row's trailing chevron opens it, which makes it the picker's choice. The
// picker takes no typed path.
func (f *appFixture) pickProjectFolder(prefix, path string) {
	f.t.Helper()
	open := f.waitTree(10*time.Second, "the "+filepath.Base(path)+" folder row", func(s *treeSnapshot) bool {
		return s.byKey(prefix+"-open-"+path) != nil
	}).byKey(prefix + "-open-" + path)
	f.pressNode(open)
}

// waitServerRoot waits for the workspace to point at root on the server.
func (f *appFixture) waitServerRoot(workspaceID, root string) {
	f.t.Helper()
	f.waitTree(15*time.Second, "the project to point at "+filepath.Base(root), func(s *treeSnapshot) bool {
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
			if ws.ID == workspaceID && ws.Root == root {
				return true
			}
		}
		return false
	})
}

// TestProjectsEditorAddRenameRootsDetails protects the Projects settings page:
// + opens the multi-directory create page (never a typed path field), roots and
// primary selection stay in the draft until Create, the auto name follows the
// first root while root is the chosen primary, the row's Edit project page
// renames it through the shared editor, and Details summarizes it.
func TestProjectsEditorAddRenameRootsDetails(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub: []stubTurn{{Text: []string{"a reply"}}},
	})
	// The folders sit under the daemon's home, where the picker starts.
	extraA := f.home + "/extra-a"
	extraB := f.home + "/extra-b"
	if err := writeFiles(extraA, map[string]string{"A.md": "# a\n"}); err != nil {
		t.Fatal(err)
	}
	if err := writeFiles(extraB, map[string]string{"B.md": "# b\n"}); err != nil {
		t.Fatal(err)
	}
	extraA = evalSymlinks(t, extraA)
	extraB = evalSymlinks(t, extraB)

	openSettings(f)
	gotoSettingsPage(f, "workspaces", "workspaces-add")
	if tree := f.client.tree(f.winID); !tree.hasText("No projects yet") {
		t.Errorf("the empty page does not say so\n%s", tree.summarize(80))
	}

	// + opens the third-level create editor in its form view (0-root Choose folder).
	f.press("workspaces-add")
	f.waitTree(10*time.Second, "the create editor page", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-browse-empty") != nil && s.byKey("project-editor-name") != nil
	})
	if tree := f.client.tree(f.winID); tree.byRolePrefix("textField", "Folder path") != nil {
		t.Errorf("the create editor still takes a folder path as typed text\n%s", tree.summarize(80))
	}

	// Add folder A, then folder B: each Choose only appends to the draft and
	// returns to the form; nothing is written to the server yet.
	f.press("project-editor-browse-empty")
	f.waitTree(10*time.Second, "the browse sub-view", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-dialog-browse-choose") != nil || s.byKey("project-editor-page-browse-choose") != nil || s.byKey("project-editor-browse-open-"+extraA) != nil
	})
	f.pickProjectFolder("project-editor-page-browse", extraA)
	pressDesktopBrowseChoose(f)
	f.waitTree(10*time.Second, "root A in the form's draft list", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-primary-badge-0") != nil
	})

	f.press("project-editor-add-folder")
	f.waitTree(10*time.Second, "reopened browse sub-view", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-page-browse-open-"+extraB) != nil
	})
	f.pickProjectFolder("project-editor-page-browse", extraB)
	pressDesktopBrowseChoose(f)
	f.waitTree(10*time.Second, "both roots in draft with A still primary", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-set-primary-1") != nil && s.byKey("project-editor-primary-badge-0") != nil
	})

	// Switch primary to B in the draft; server still has no project.
	f.press("project-editor-set-primary-1")
	f.waitTree(5*time.Second, "primary badge moved to root B", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-primary-badge-1") != nil
	})
	var beforeCreate struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := f.api.do("GET", "/api/v1/workspaces", nil, &beforeCreate); err != nil {
		t.Fatalf("list workspaces before create: %v", err)
	}
	if len(beforeCreate.Items) != 0 {
		t.Fatalf("ProjectEditor wrote to the server before Create: %s", string(beforeCreate.Items[0]))
	}

	f.press("project-editor-page-save")
	f.waitTree(15*time.Second, "back on the listing with the new project", func(s *treeSnapshot) bool {
		return s.byKey("workspaces-add") != nil && s.hasText("extra-a")
	})
	var list struct {
		Items []struct {
			ID         string `json:"id"`
			Name       string `json:"name"`
			Root       string `json:"root"`
			NameCustom bool   `json:"nameOverridden"`
			Roots      []struct {
				Root      string `json:"root"`
				IsPrimary bool   `json:"isPrimary"`
			} `json:"roots"`
		} `json:"items"`
	}
	if err := f.api.do("GET", "/api/v1/workspaces", nil, &list); err != nil {
		t.Fatalf("list workspaces: %v", err)
	}
	if len(list.Items) != 1 || list.Items[0].Root != extraB || list.Items[0].Name != "extra-a" ||
		list.Items[0].NameCustom || len(list.Items[0].Roots) != 2 {
		t.Fatalf("the server carries %+v, want roots [A,B], primary B, auto name extra-a", list.Items)
	}
	workspaceID := list.Items[0].ID

	// Edit project from the row: change only the display name through the shared page.
	f.press("workspace-edit")
	f.waitTree(10*time.Second, "the edit project page", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-name") != nil && s.byKey("project-editor-page-delete") != nil
	})
	f.typeInto("project-editor-name", "Extra Project")
	f.press("project-editor-page-save")
	f.waitTree(15*time.Second, "the renamed row back on the listing", func(s *treeSnapshot) bool {
		return s.byKey("workspaces-add") != nil && s.hasText("Extra Project")
	})
	f.waitServerRoot(workspaceID, extraB)

	// The details view summarizes the workspace with real overview counts.
	f.press("workspace-view")
	f.waitTree(15*time.Second, "the summary line", func(s *treeSnapshot) bool {
		return s.hasText("Sessions ") && s.hasText("Worktrees ")
	})
	if !f.client.tree(f.winID).hasText("Extra Project") {
		t.Error("the workspace row vanished during the overview")
	}
}

// pressDesktopBrowseChoose taps the browse sub-view's Choose footer button,
// which exists under either the dialog or the settings page key prefix.
func pressDesktopBrowseChoose(f *appFixture) {
	f.t.Helper()
	snap := f.waitTree(10*time.Second, "an enabled browse Choose button", func(s *treeSnapshot) bool {
		for _, key := range []string{"project-editor-dialog-browse-choose", "project-editor-page-browse-choose"} {
			if b := s.byKey(key); b != nil && !b.Disabled() {
				return true
			}
		}
		return false
	})
	for _, key := range []string{"project-editor-dialog-browse-choose", "project-editor-page-browse-choose"} {
		if b := snap.byKey(key); b != nil && !b.Disabled() {
			f.pressNode(b)
			return
		}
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
