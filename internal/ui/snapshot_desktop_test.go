package ui

import (
	"os"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

// wireReviewChanges is the review tab's changes read: two changed files,
// the second added, each with its own diff.
func wireReviewChanges() string {
	return `{"baseSnapshotID":"snap_0192f3a0-7b1c-7d2e-8f3a-123456789abc","files":[
	  {"path":"main.go","status":"modified","added":2,"removed":1,"binary":false,
	   "diff":"diff --git a/main.go b/main.go\nindex 111..222 100644\n--- a/main.go\n+++ b/main.go\n@@ -1,2 +1,3 @@\n package main\n-func old() {}\n+func new() {}\n+// added\n"},
	  {"path":"lib/new.go","status":"added","added":1,"removed":0,"binary":false,
	   "diff":"diff --git a/lib/new.go b/lib/new.go\nnew file mode 100644\nindex 000..333\n--- /dev/null\n+++ b/lib/new.go\n@@ -0,0 +1,1 @@\n+package lib\n"
	  }]}`
}

// TestSnapshotDesktopSurfacesReview writes the desktop surfaces that the
// spacing cleanup touches: the shell (window, transcript, composer), the
// side pane and its review tab, the terminal panel, and the approval
// sheet. It writes nothing unless ARTEMIS_UI_SNAPSHOT names an output
// directory.
func TestSnapshotDesktopSurfacesReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}

	// The side pane on the launcher: the strip's tabs and the tool grid.
	pane := newDesktopHarness(t)
	openPaneOn(t, pane, paneTabLauncher)
	writeSnapshot(t, dir, "side-pane-light.png", pane.tt)
	pane.tt.SetDark(true)
	pane.tt.Frame()
	writeSnapshot(t, dir, "side-pane-dark.png", pane.tt)

	// The review tab: the source select over the changed-file list, one
	// row expanded to its inline diff, in both themes and at 200% text.
	review := newDesktopHarness(t)
	review.fake.setRoute("GET", "/api/v1/sessions/"+wireSession+"/changes", 200, wireReviewChanges())
	openPaneOn(t, review, paneTabReview)
	awaitPanel(t, review, func(tt *ui.Tester) bool { return tt.HasText("main.go") },
		"the changed-file list")
	if err := review.tt.Click("main.go"); err != nil {
		t.Fatalf("expand the first file's diff: %v", err)
	}
	awaitPanel(t, review, func(tt *ui.Tester) bool { return tt.HasText("-func old() {}") },
		"the inline diff")
	writeSnapshot(t, dir, "review-pane-light.png", review.tt)
	review.tt.SetDark(true)
	review.tt.Frame()
	writeSnapshot(t, dir, "review-pane-dark.png", review.tt)
	review.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	review.tt.Frame()
	writeSnapshot(t, dir, "review-pane-text-200.png", review.tt)

	// The terminal panel with its tab strip, shell label and replay.
	terminal := newDesktopHarness(t)
	terminal.fake.setPTYs(wirePTYS())
	terminal.fake.setPTYReplay("hello from the fake\r\n$ ", false)
	openTerminalPanel(t, terminal)
	awaitPanel(t, terminal, func(tt *ui.Tester) bool {
		return tt.HasText("hello from the fake") && tt.HasText("repo")
	}, "the terminal replay")
	if err := terminal.tt.Click("New terminal"); err != nil {
		t.Fatalf("start a second terminal: %v", err)
	}
	awaitPanel(t, terminal, func(tt *ui.Tester) bool { return tt.HasText("repo 2") },
		"the second tab")
	writeSnapshot(t, dir, "terminal-panel-light.png", terminal.tt)
	terminal.tt.SetDark(true)
	terminal.tt.Frame()
	writeSnapshot(t, dir, "terminal-panel-dark.png", terminal.tt)

	// The approval dock: the reference's PermissionDialog as the composer's
	// stand-in, in both themes and at 200% text.
	approval := newDesktopHarnessFull(t, wireSessionSync(), wireApprovalWithMetadata(false), "")
	awaitSheetOrNotice(t, approval, func(tt *ui.Tester) bool { return tt.HasText("Confirm") },
		"the approval dock")
	writeSnapshot(t, dir, "approval-dock-light.png", approval.tt)
	approval.tt.SetDark(true)
	approval.tt.Frame()
	writeSnapshot(t, dir, "approval-dock-dark.png", approval.tt)
	approval.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	approval.tt.Frame()
	writeSnapshot(t, dir, "approval-dock-text-200.png", approval.tt)

	// The edit ask: the collapsed file-chip row, then the expanded diff.
	edit := newDesktopHarnessFull(t, wireSessionSync(), wireEditApproval(), "")
	awaitSheetOrNotice(t, edit, func(tt *ui.Tester) bool { return tt.HasText("Confirm") },
		"the edit dock")
	writeSnapshot(t, dir, "approval-edit-light.png", edit.tt)
	if err := edit.tt.Click("Awaiting approval"); err != nil {
		t.Fatalf("expand the edit diff: %v", err)
	}
	awaitSheetOrNotice(t, edit, func(tt *ui.Tester) bool {
		return edit.tt.HasText(`fmt.Println("hello")`)
	}, "the diff to expand")
	edit.tt.SetDark(true)
	edit.tt.Frame()
	writeSnapshot(t, dir, "approval-edit-expanded-dark.png", edit.tt)
}

// TestSnapshotSettingsPageReview writes the Settings page as the shell's
// second level: the back row over the category list, the session view it
// replaces, and the return trip, in both themes and at 200% text.
func TestSnapshotSettingsPageReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}

	settings := newDesktopHarness(t)
	settings.tt.Frame()
	if err := settings.tt.Click("Settings"); err != nil {
		t.Fatalf("open the Settings page: %v", err)
	}
	settings.tt.Frame()
	writeSnapshot(t, dir, "settings-page-light.png", settings.tt)
	settings.tt.SetDark(true)
	settings.tt.Frame()
	writeSnapshot(t, dir, "settings-page-dark.png", settings.tt)
	settings.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	settings.tt.Frame()
	writeSnapshot(t, dir, "settings-page-text-200.png", settings.tt)
	settings.tt.SetPreferences(ui.Preferences{})
	settings.tt.SetDark(false)
	settings.tt.Frame()
	if err := settings.tt.Click("Close settings"); err != nil {
		t.Fatalf("close the Settings page: %v", err)
	}
	settings.tt.Frame()
	if !settings.tt.HasText("New session") {
		t.Fatalf("the back row did not return to the session view: %q", settings.tt.Texts())
	}
}

// TestSnapshotTranscriptBadgesReview writes the transcript badge states: a
// turn whose prompt carries a skill token, and one the server expanded from
// a command, in both themes. It writes nothing unless ARTEMIS_UI_SNAPSHOT
// names an output directory.
func TestSnapshotTranscriptBadgesReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	sync := strings.Replace(wireSessionSync(),
		`{"id":"`+wireUserMsg+`","role":"user","text":"fix the failing test","status":"complete","created":5}`,
		`{"id":"`+wireUserMsg+`","role":"user","text":"$code-review fix the failing test","status":"complete","created":5,"source":"review"}`, 1)
	h := newDesktopHarnessFull(t, sync, "", "")
	h.tt.Frame()
	if !h.tt.HasText("Code Review") {
		t.Fatalf("the skill badge is missing: %q", h.tt.Texts())
	}
	if !h.tt.HasText("Review") {
		t.Fatalf("the command badge is missing: %q", h.tt.Texts())
	}
	writeSnapshot(t, dir, "transcript-badges-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "transcript-badges-dark.png", h.tt)
}
