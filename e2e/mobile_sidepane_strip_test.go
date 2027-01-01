//go:build e2e

package e2e_test

import (
	"testing"
	"time"
)

// TestMobilePanelStripActiveCloseAndOverviewReopen drives the mobile panel
// strip in a real window: active-only close hit box at the tab's right edge
// (pointer tap, proving the nested 44 close target beats the outer select
// box), then the overview popover inside the modal sheet reopening the
// closed tab from Recently closed tabs.
func TestMobilePanelStripActiveCloseAndOverviewReopen(t *testing.T) {
	t.Parallel()

	mf := startMobile(t, mobileOptions{
		workspaceFiles: map[string]string{"notes.txt": "hello from strip test\n"},
	})
	mf.primary.api.createSession(mf.primary.workspace.ID, "Strip Session")
	mf.openWorkspaceByName(mf.primary.workspace.Name)
	mf.openSessionByTitle("Strip Session")

	mf.press("session-panel-toggle")
	mf.waitTree(10*time.Second, "the panel strip with only the default launcher tab and overview button", func(s *treeSnapshot) bool {
		return s.byKey("pt-select-launcher") != nil && s.byKey("panel-launch-files") != nil &&
			s.byKey("pt-select-review") == nil && s.byKey("pt-select-files") == nil &&
			s.byLabel("Search tabs") != nil && s.byKey("panel-close") == nil
	})

	// Open Review from the launcher's entry so its active close target is shown.
	mf.press("panel-launch-review")
	mf.waitTree(5*time.Second, "Review tab active after picking it from the launcher", func(s *treeSnapshot) bool {
		return s.byKey("panel-close") == nil && s.byKey("pt-select-review") != nil
	})

	// Outer touch boxes meet the 44-DIP touch floor in the real window tree.
	rev := mf.client.tree(mf.winID).byKey("pt-select-review")
	ovNode := mf.client.tree(mf.winID).byLabel("Search tabs")
	if rev == nil || ovNode == nil {
		t.Fatalf("strip nodes missing: review=%v overview=%v", rev != nil, ovNode != nil)
	}
	if rev.Bounds.Height < 43.5 || ovNode.Bounds.Width < 43.5 || ovNode.Bounds.Height < 43.5 {
		t.Errorf("touch outer bounds below 44: review=%+v overview=%+v", rev.Bounds, ovNode.Bounds)
	}

	// Tap the active tab's close icon center (tab right - 15, vertical
	// center): must close Review rather than activating its outer box.
	mf.tapAt(rev.Bounds.X+rev.Bounds.Width-15, rev.Bounds.Y+rev.Bounds.Height/2)
	mf.waitTree(5*time.Second, "Review tab to close from the strip's close target", func(s *treeSnapshot) bool {
		return s.byKey("pt-select-review") == nil
	})
	if s := mf.client.tree(mf.winID); s.byKey("pt-select-launcher") == nil {
		t.Fatalf("closing Review also removed launcher tab")
	}

	// Open overview inside the phone's modal sheet and find the closed tab
	// in Recently closed tabs by its stable row key.
	mf.press("pane-overview")
	mf.waitTree(5*time.Second, "overview popover search input to show", func(s *treeSnapshot) bool {
		return s.byKey("pane-overview-query") != nil
	})
	mf.waitTree(5*time.Second, "Recently closed group with closed Review row", func(s *treeSnapshot) bool {
		return s.hasText("Recently closed tabs") && s.byKey("pane-overview-recent-review") != nil
	})

	mf.press("pane-overview-recent-review")
	mf.waitTree(5*time.Second, "Review tab reopened and overview closed", func(s *treeSnapshot) bool {
		return s.byKey("pt-select-review") != nil && s.byKey("pane-overview-query") == nil
	})
}
