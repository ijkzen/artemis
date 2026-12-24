//go:build e2e

package e2e_test

import (
	"testing"
	"time"
)

// TestMobileTabletShellRailSidebarPanelAndTasks runs the mobile shell at
// tablet width (1100 DIP) against a real window: server rail and sessions
// sidebar replace the phone bottom bar, sidebar rows open sessions in the
// content column, the right context panel toggles beside them, project
// groups collapse, and the Tasks section starts a loose draft.
func TestMobileTabletShellRailSidebarPanelAndTasks(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		windowSize:     "1100x800",
		stub:           []stubTurn{{Text: []string{"tablet reply"}}},
		workspaceFiles: map[string]string{"README.md": "# tablet\n"},
	})
	sid := mf.primary.api.createSession(mf.primary.workspace.ID, "Sidebar Tablet Session")

	// Rail, sidebar and no bottom destination bar.
	mf.waitTree(20*time.Second, "the tablet rail, sidebar and session row", func(s *treeSnapshot) bool {
		return s.byLabel("Server rail") != nil && s.byLabel("Sessions sidebar") != nil &&
			s.byKey("ses-row-"+sid) != nil && s.byRole("tab", "Settings") == nil
	})

	// Collapsing the project row hides its session rows, expanding restores.
	mf.press("ws-row-" + mf.primary.workspace.ID)
	mf.waitTree(5*time.Second, "collapsed project hides session row", func(s *treeSnapshot) bool {
		return s.byKey("ses-row-"+sid) == nil
	})
	mf.press("ws-row-" + mf.primary.workspace.ID)
	mf.waitTree(5*time.Second, "expanded project restores session row", func(s *treeSnapshot) bool {
		return s.byKey("ses-row-"+sid) != nil
	})

	// Open the session from the sidebar and toggle the right panel.
	mf.pressNode(mf.client.tree(mf.winID).byKey("ses-row-" + sid))
	mf.waitTree(15*time.Second, "the session page in the tablet content column", func(s *treeSnapshot) bool {
		return s.byKey("session-panel-toggle") != nil
	})
	mf.press("session-panel-toggle")
	mf.waitTree(10*time.Second, "the right context panel open on the launcher", func(s *treeSnapshot) bool {
		return s.byKey("panel-close") != nil && s.byKey("panel-launch-files") != nil
	})
	mf.press("panel-close")
	mf.waitTree(5*time.Second, "the right panel to close", func(s *treeSnapshot) bool {
		return s.byKey("panel-close") == nil
	})

	// Tasks section's New task opens a loose draft naming Tasks.
	mf.press("tasks-new")
	mf.waitTree(10*time.Second, "the loose task draft on tablet", func(s *treeSnapshot) bool {
		return s.byKey("draft-back") != nil && s.hasText("Tasks")
	})
	mf.press("draft-back")
	mf.waitTree(10*time.Second, "back from the loose draft on tablet", func(s *treeSnapshot) bool {
		return s.byLabel("Server rail") != nil
	})

	// The rail's settings gear switches the tablet tab to Settings.
	mf.press("rail-settings")
	mf.waitTree(10*time.Second, "the settings list in tablet content", func(s *treeSnapshot) bool {
		return s.byKey("settings-cat-general") != nil
	})

	// Deleting the open session from the tablet sidebar leaves its page
	// and clears the saved session pointer.
	mf.pressNode(mf.client.tree(mf.winID).byKey("ses-row-" + sid))
	mf.waitTree(10*time.Second, "the session open again on tablet", func(s *treeSnapshot) bool {
		return s.byKey("session-panel-toggle") != nil
	})
	mf.openMenuKey("ses-row-" + sid)
	mf.chooseAction("Delete session")
	mf.waitTree(5*time.Second, "the delete confirmation on tablet", func(s *treeSnapshot) bool {
		return s.byKey("session-remove-confirm") != nil
	})
	pressAndWaitM(mf, "the open session to be deleted", 12*time.Second, func(s *treeSnapshot) bool {
		return s.byKey("session-remove-confirm") == nil && s.byKey("session-panel-toggle") == nil
	}, func() {
		if b := mf.client.tree(mf.winID).byKey("session-remove-confirm"); b != nil {
			mf.tapNode(b)
		}
	})
	for _, id := range mf.sessionIDsList() {
		if id == sid {
			t.Errorf("deleted open session %s still on the daemon", sid)
		}
	}
	if saved := readMobileSaveState(t, mf.mobileDataDir).Session; string(saved) == sid {
		t.Errorf("savestate still records the deleted open session %s", sid)
	}
}
