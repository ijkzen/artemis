package ui

import (
	"os"
	"testing"

	"github.com/egoist/mygo/ui"
)

// TestSnapshotDesktopSurfacesReview writes the desktop surfaces that the
// spacing cleanup touches: the shell (window, transcript, composer), the
// changes and todos panels, the terminal panel, and the approval sheet. It
// writes nothing unless ARTEMIS_UI_SNAPSHOT names an output directory.
func TestSnapshotDesktopSurfacesReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}

	// Changes: the staged revert banner and the grouped diff.
	changes := newDesktopHarnessWith(t, wireStagedRevertSync())
	awaitPanel(t, changes, func(tt *ui.Tester) bool { return tt.HasText("staged") },
		"the staged-revert banner")
	if err := changes.tt.Click("Changes"); err != nil {
		t.Fatalf("switch to Changes: %v", err)
	}
	awaitPanel(t, changes, func(tt *ui.Tester) bool { return tt.HasText("main.go") },
		"the grouped diff")
	writeSnapshot(t, dir, "panel-changes-light.png", changes.tt)
	changes.tt.SetDark(true)
	changes.tt.Frame()
	writeSnapshot(t, dir, "panel-changes-dark.png", changes.tt)

	// Todos: the right panel's third tab.
	todos := newDesktopHarnessWith(t, wireTodoSync())
	todos.tt.Frame()
	if err := todos.tt.Click("Todos"); err != nil {
		t.Fatalf("switch to Todos: %v", err)
	}
	awaitPanel(t, todos, func(tt *ui.Tester) bool { return tt.HasText("patch the parser") },
		"the todo list")
	writeSnapshot(t, dir, "panel-todos-light.png", todos.tt)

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
