//go:build e2e

package e2e_test

import (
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

// TestProjectsAddRenameRelocateDetails protects the Projects page: the
// listing carries no folder form; + opens the add page, whose picker adds a
// real folder; the row renames through its display name; the relocate page
// points the same workspace at another folder; and the details view
// summarizes it.
func TestProjectsAddRenameRelocateDetails(t *testing.T) {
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
	// The daemon records the resolved root: macOS resolves /var/folders
	// through /private/var.
	extraA = evalSymlinks(t, extraA)
	extraB = evalSymlinks(t, extraB)

	openSettings(f)
	gotoSettingsPage(f, "workspaces", "workspaces-add")
	if tree := f.client.tree(f.winID); tree.hasText("No projects yet") == false {
		t.Errorf("the empty page does not say so\n%s", tree.summarize(80))
	}
	if tree := f.client.tree(f.winID); tree.byKey("workspace-form-home") != nil ||
		tree.byRolePrefix("textField", "Folder path") != nil {
		t.Errorf("the Projects listing carries a folder form of its own\n%s", tree.summarize(80))
	}

	// + opens the add page: the server's picker and no path field.
	f.press("workspaces-add")
	f.waitTree(10*time.Second, "the add page", func(s *treeSnapshot) bool {
		return s.byKey("workspace-submit-folder") != nil && s.byKey("workspace-form-home") != nil
	})
	if tree := f.client.tree(f.winID); tree.byRolePrefix("textField", "Folder path") != nil {
		t.Errorf("the add page still takes a folder path as typed text\n%s", tree.summarize(80))
	}

	// Entering the folder makes it the choice — the page names it under the
	// list — and the primary action follows.
	f.pickProjectFolder("workspace-form", extraA)
	submit := f.waitTree(10*time.Second, "the picked folder to become the choice", func(s *treeSnapshot) bool {
		button := s.byKey("workspace-submit-folder")
		return button != nil && !button.Disabled() && s.hasText(extraA)
	}).byKey("workspace-submit-folder")
	f.pressNode(submit)
	f.waitTree(15*time.Second, "back on the listing with the registered row", func(s *treeSnapshot) bool {
		return s.hasText("extra-a") && s.byKey("workspaces-add") != nil && s.hasText("Project added")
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

	// Relocate through its own page: the same picker, pointed at the other
	// folder. The press waits for the row's control and retries once — the
	// page's re-renders can swallow a press that lands between two frames.
	f.pressNode(f.waitTree(5*time.Second, "the row's relocate control", func(s *treeSnapshot) bool {
		return s.byKey("workspace-relocate") != nil
	}).byKey("workspace-relocate"))
	if !f.waitTreeOk(10*time.Second, func(s *treeSnapshot) bool {
		return s.byKey("workspace-form-home") != nil
	}) {
		f.pressNode(f.client.tree(f.winID).byKey("workspace-relocate"))
		f.waitTree(10*time.Second, "the relocate page", func(s *treeSnapshot) bool {
			return s.byKey("workspace-form-home") != nil
		})
	}
	if !f.client.tree(f.winID).hasText("Choose a new folder for Extra Project.") {
		t.Errorf("the relocate page does not name the project\n%s", f.client.tree(f.winID).summarize(80))
	}
	f.pickProjectFolder("workspace-form", extraB)
	f.pressNode(f.waitTree(10*time.Second, "the new folder to become the choice", func(s *treeSnapshot) bool {
		button := s.byKey("workspace-submit-folder")
		return button != nil && !button.Disabled() && s.hasText(extraB)
	}).byKey("workspace-submit-folder"))
	f.waitServerRoot(workspaceID, extraB)
	f.waitTree(10*time.Second, "back on the listing with the relocation's note", func(s *treeSnapshot) bool {
		return s.hasText("Project folder updated") && s.byKey("workspaces-add") != nil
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

// evalSymlinks resolves one path the way the server records it.
func evalSymlinks(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("resolve %s: %v", path, err)
	}
	return resolved
}
