//go:build e2e

package e2e_test

import (
	"testing"
	"time"
)

// The sidebar's real-window behavior: session search, the row context
// menus (rename, copy, delete) with their confirm dialogs, and the
// project picker's CRUD.

// rightClick opens an in-window context menu at an element's center.
func (f *appFixture) rightClick(n *treeNode) {
	f.t.Helper()
	f.client.rawInput(f.winID, inputEvent{
		Type:   "click",
		Button: "right",
		X:      n.Bounds.X + n.Bounds.Width/2,
		Y:      n.Bounds.Y + n.Bounds.Height/2,
	})
	f.settle()
}

// hover rests the pointer on an element, revealing the hover-only
// controls around it.
func (f *appFixture) hover(n *treeNode) {
	f.t.Helper()
	f.client.rawInput(f.winID, inputEvent{
		Type: "pointerMove",
		X:    n.Bounds.X + n.Bounds.Width/2,
		Y:    n.Bounds.Y + n.Bounds.Height/2,
	})
	f.settle()
}

// clickNode sends a left click at an element's center: it moves the real
// pointer, so it both focuses and blurs the way a user's click does.
func (f *appFixture) clickNode(n *treeNode) {
	f.t.Helper()
	f.client.rawInput(f.winID, inputEvent{
		Type: "click",
		X:    n.Bounds.X + n.Bounds.Width/2,
		Y:    n.Bounds.Y + n.Bounds.Height/2,
	})
	f.settle()
}

// commitRename drives an inline rename editor home: Enter is the row's
// own save key, a click away the focus-loss save. A rebuild between the
// two can drop either, so both fire, Enter up to three times.
func (f *appFixture) commitRename(inputKey string) {
	f.t.Helper()
	for attempt := 0; attempt < 3; attempt++ {
		f.settle()
		if f.client.tree(f.winID).byKey(inputKey) == nil {
			return
		}
		f.client.rawInput(f.winID, inputEvent{Type: "key", Key: "Enter"})
	}
	f.settle()
	if f.client.tree(f.winID).byKey(inputKey) == nil {
		return
	}
	if editor := f.client.tree(f.winID).byRolePrefix("textField", composerInputPrefix); editor != nil {
		f.clickNode(editor)
	}
	f.settle()
}

// pressLabel presses a stock button by label through a fresh tree read:
// modals animate after they open, and an element ID captured before the
// animation's frames can name a rebuilt node.
func (f *appFixture) pressLabel(label string) {
	f.t.Helper()
	f.settle()
	n := f.client.tree(f.winID).byLabel(label)
	if n == nil {
		f.t.Fatalf("no %q to press\n%s", label, f.client.tree(f.winID).summarize(80))
	}
	f.pressNode(n)
}

// pressInDialog presses a button that lives inside the dialog panel with
// the key: a confirm dialog can sit over a page that renders a
// same-labeled button — a row's own Delete under a delete dialog — and
// byLabel would return the page's first. The panel's own subtree is the
// only safe scope.
func (f *appFixture) pressInDialog(panelKey, label string) {
	f.t.Helper()
	f.settle()
	tree := f.client.tree(f.winID)
	panel := tree.byKey(panelKey)
	if panel == nil {
		f.t.Fatalf("no dialog panel %q\n%s", panelKey, tree.summarize(80))
	}
	inside := map[nodeID]bool{panel.ID: true}
	for changed := true; changed; {
		changed = false
		for i := range tree.Nodes {
			if n := &tree.Nodes[i]; !inside[n.ID] && inside[n.Parent] {
				inside[n.ID] = true
				changed = true
			}
		}
	}
	target := tree.find(func(n *treeNode) bool { return n.Label == label && inside[n.ID] })
	if target == nil {
		f.t.Fatalf("no %q inside the %q panel\n%s", label, panelKey, tree.summarize(80))
	}
	f.pressNode(target)
}

// chooseMenuItem presses the context menu item of the label, waiting for
// the menu to open first.
func (f *appFixture) chooseMenuItem(label string) {
	f.t.Helper()
	item := f.waitTree(5*time.Second, "the menu item "+label, func(s *treeSnapshot) bool {
		return s.byRole("menuItem", label) != nil
	}).byRole("menuItem", label)
	f.pressNode(item)
}

// TestSidebarSessionSearchFilters protects the session search: the toggle
// reveals the filter field, a query hides non-matching sessions, and
// Escape clears and closes.
func TestSidebarSessionSearchFilters(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	// Seed one session through the API with a distinctive title, then one
	// through the draft.
	f.api.createSession(f.workspaceID, "Alpha Search Target")
	f.waitTree(10*time.Second, "the seeded session to appear", func(s *treeSnapshot) bool {
		return s.byLabel("Session Alpha Search Target") != nil
	})
	f.pressNode(f.waitProjectRow("workspace", 10*time.Second))
	f.waitComposer()
	f.typeComposer("seed the second session")
	f.press("primary-send")
	f.waitTree(20*time.Second, "the second session to appear", func(s *treeSnapshot) bool {
		return s.byLabel("Session E2E Session") != nil
	})

	// Open the filter and type the query.
	f.press("session-search")
	filter := f.waitTree(5*time.Second, "the filter field", func(s *treeSnapshot) bool {
		return s.byKey("session-filter") != nil
	}).byKey("session-filter")
	f.client.actIDText(f.winID, filter.ID, "setValue", "Alpha")
	f.settle()

	// Only the alpha session's row remains.
	f.waitTree(5*time.Second, "the list to narrow to the alpha session", func(s *treeSnapshot) bool {
		return s.byLabel("Session Alpha Search Target") != nil && s.byLabel("Session E2E Session") == nil
	})

	// Escape clears and closes: both rows return.
	f.pressEscape()
	f.waitTree(5*time.Second, "the filter to close and both rows to return", func(s *treeSnapshot) bool {
		return s.byKey("session-filter") == nil &&
			s.byLabel("Session Alpha Search Target") != nil &&
			s.byLabel("Session E2E Session") != nil
	})
}

// TestSidebarSessionContextMenuRenameCopyDelete protects the session row's
// context menu: right-click opens it, Copy session ID fills the real
// clipboard, Rename opens the inline editor whose focus loss saves, and
// Delete confirms through its dialog before the row goes.
func TestSidebarSessionContextMenuRenameCopyDelete(t *testing.T) {
	// Not parallel: real key / inline-focus edits need OS window focus.

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	sessionID := f.api.createSession(f.workspaceID, "Context Menu Target")
	f.waitTree(10*time.Second, "the session row", func(s *treeSnapshot) bool {
		return s.byLabel("Session Context Menu Target") != nil
	})
	menuRow := f.client.tree(f.winID).byKey("ses-row-" + sessionID)
	if menuRow == nil {
		t.Fatalf("no session row button for %s\n%s", sessionID, f.client.tree(f.winID).summarize(80))
	}

	// Copy the session ID through the menu.
	gotClip := func() string {
		clipboardMu.Lock()
		defer clipboardMu.Unlock()
		f.rightClick(menuRow)
		f.chooseMenuItem("Copy session ID")
		f.settle()
		return pbpaste(t)
	}()
	if gotClip != sessionID {
		t.Errorf("the clipboard after Copy session ID = %q, want %q", gotClip, sessionID)
	}

	menuRow = f.client.tree(f.winID).byKey("ses-row-" + sessionID)
	// Rename through the menu: the inline editor autofocuses; the typing
	// lands and Enter — the row's own save key — commits.
	f.rightClick(menuRow)
	f.chooseMenuItem("Rename session")
	input := f.waitTree(5*time.Second, "the rename editor", func(s *treeSnapshot) bool {
		return s.byKey("ses-rename-input") != nil
	}).byKey("ses-rename-input")
	f.client.actIDText(f.winID, input.ID, "setValue", "Renamed By Menu")
	f.commitRename("ses-rename-input")
	f.waitTree(15*time.Second, "the renamed row", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byLabel("Session Renamed By Menu") != nil
	})
	menuRow = f.client.tree(f.winID).byKey("ses-row-" + sessionID)

	// Delete through the menu and confirm in the dialog.
	f.rightClick(menuRow)
	f.chooseMenuItem("Delete session")
	f.waitTree(5*time.Second, "the delete dialog", func(s *treeSnapshot) bool {
		return s.byKey("session-delete-panel") != nil || s.byLabelPrefix("Delete “") != nil
	})
	f.pressLabel("Delete")
	f.waitTree(10*time.Second, "the deleted row to vanish", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byLabel("Session Renamed By Menu") == nil
	})
}

// TestSidebarProjectEditorCreateRenameDelete protects the sidebar's project
// editor: + opens the unified create modal (not a bare folder picker), the
// chosen folder stays unsaved until Create, the row's context menu Edit project
// renames through the modal's name field, and Delete project confirms and
// hard-deletes through the confirmation dialog.
func TestSidebarProjectEditorCreateRenameDelete(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{
		stub:              []stubTurn{{Text: []string{"a reply"}}},
		workspaceFiles:    map[string]string{"README.md": "# e2e workspace\n"},
		registerWorkspace: true,
	})
	extra := f.home + "/project-extra"
	if err := writeFiles(extra, map[string]string{"NOTES.md": "# extra\n"}); err != nil {
		t.Fatal(err)
	}
	extra = evalSymlinks(t, extra)

	// Add project through the sidebar's + control (hover-revealed).
	header := f.client.tree(f.winID).byKey("projects-toggle")
	if header == nil {
		t.Fatal("the Projects section header is missing")
	}
	f.hover(header)
	add := f.waitTree(5*time.Second, "the add control to appear on hover", func(s *treeSnapshot) bool {
		return s.byKey("add-workspace") != nil
	}).byKey("add-workspace")
	f.pressNode(add)
	f.waitTree(5*time.Second, "the ProjectEditor modal to open with a 0-root block", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-panel") != nil && s.byKey("project-editor-browse-empty") != nil
	})
	if f.client.tree(f.winID).byRolePrefix("textField", "Folder path") != nil {
		t.Error("the editor still takes a folder path as typed text")
	}

	// Browse inside the same modal and Choose folder A into the draft.
	f.press("project-editor-browse-empty")
	f.waitTree(5*time.Second, "embedded browse view", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-browse-open-"+extra) != nil
	})
	f.pickProjectFolder("project-editor-browse", extra)
	f.pressNode(f.waitTree(5*time.Second, "browse Choose enabled", func(s *treeSnapshot) bool {
		b := s.byKey("project-editor-dialog-browse-choose")
		return b != nil && !b.Disabled()
	}).byKey("project-editor-dialog-browse-choose"))
	f.waitTree(5*time.Second, "folder back in form with Primary badge", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-panel") != nil && s.byKey("project-editor-primary-badge-0") != nil
	})

	// Cancel on form closes without creating; reopen and finish to verify cancel purity.
	f.press("project-editor-dialog-cancel")
	f.waitTree(5*time.Second, "editor closed on Cancel", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-panel") == nil
	})
	if rows := f.client.tree(f.winID).byLabel("Project project-extra"); rows != nil {
		t.Fatal("Cancel still created the project")
	}

	header = f.client.tree(f.winID).byKey("projects-toggle")
	f.hover(header)
	f.pressNode(f.waitTree(5*time.Second, "add control again", func(s *treeSnapshot) bool { return s.byKey("add-workspace") != nil }).byKey("add-workspace"))
	f.waitTree(5*time.Second, "fresh editor open", func(s *treeSnapshot) bool { return s.byKey("project-editor-browse-empty") != nil })
	f.press("project-editor-browse-empty")
	f.waitTree(5*time.Second, "browse open", func(s *treeSnapshot) bool { return s.byKey("project-editor-browse-open-"+extra) != nil })
	f.pickProjectFolder("project-editor-browse", extra)
	pressDesktopBrowseChoose(f)
	f.waitTree(5*time.Second, "draft root listed", func(s *treeSnapshot) bool { return s.byKey("project-editor-primary-badge-0") != nil })
	f.press("project-editor-dialog-save")
	f.waitTree(15*time.Second, "the new project row", func(s *treeSnapshot) bool {
		return s.byLabel("Project project-extra") != nil && s.byKey("project-editor-panel") == nil
	})

	// Edit project from the context menu replaces Rename project: set a custom name.
	projectRow := f.waitTree(5*time.Second, "the project row button", func(s *treeSnapshot) bool {
		return s.byLabel("Project project-extra") != nil
	}).byLabel("Project project-extra")
	f.rightClick(projectRow)
	f.chooseMenuItem("Edit project")
	f.waitTree(5*time.Second, "the edit project modal", func(s *treeSnapshot) bool {
		return s.byKey("project-editor-name") != nil && s.byKey("project-editor-panel") != nil
	})
	f.typeInto("project-editor-name", "Extra Project")
	f.press("project-editor-dialog-save")
	f.waitTree(15*time.Second, "the renamed project row", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byLabel("Project Extra Project") != nil && s.byKey("project-editor-panel") == nil
	})

	// Delete the project through its context menu and confirm.
	projectRow = f.client.tree(f.winID).byLabel("Project Extra Project")
	f.rightClick(projectRow)
	f.chooseMenuItem("Delete project")
	f.waitTree(5*time.Second, "the project delete dialog", func(s *treeSnapshot) bool {
		return s.byKey("project-delete-panel") != nil
	})
	f.pressInDialog("project-delete-panel", "Delete")
	f.waitTree(15*time.Second, "the deleted project row to vanish", func(s *treeSnapshot) bool {
		return f.client.tree(f.winID).byLabel("Project Extra Project") == nil
	})
}
