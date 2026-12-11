package ui

import (
	"os"
	"testing"

	"github.com/egoist/mygo/ui"
)

// TestSnapshotDesktopSurfacesReview writes the desktop surfaces that the
// spacing cleanup touches: the shell (window, transcript, composer), the
// changes and todos panels, the terminal drawer, and the approval sheet. It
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

	// The terminal drawer with an attached PTY and its replay.
	terminal := newDesktopHarness(t)
	terminal.d.cfg.TerminalFactory = gridFactory
	terminal.fake.setPTYs(wirePTYS())
	terminal.fake.setPTYReplay("hello from the fake\r\n$ ", false)
	if err := terminal.tt.Click("Toggle terminal"); err != nil {
		t.Fatalf("open the terminal drawer: %v", err)
	}
	awaitPanel(t, terminal, func(tt *ui.Tester) bool { return tt.HasText("Attach zsh") },
		"the PTY list")
	if err := terminal.tt.Click("Attach zsh"); err != nil {
		t.Fatalf("attach the PTY: %v", err)
	}
	awaitPanel(t, terminal, func(tt *ui.Tester) bool { return tt.HasText("hello from the fake") },
		"the terminal replay")
	writeSnapshot(t, dir, "terminal-drawer-light.png", terminal.tt)
	terminal.tt.SetDark(true)
	terminal.tt.Frame()
	writeSnapshot(t, dir, "terminal-drawer-dark.png", terminal.tt)

	// The approval sheet: title, resources, shell program, diff, actions.
	approval := newDesktopHarnessFull(t, wireSessionSync(), wireApprovalWithMetadata(false), "")
	awaitSheetOrNotice(t, approval, func(tt *ui.Tester) bool { return tt.HasText("Allow once") },
		"the approval sheet")
	writeSnapshot(t, dir, "sheet-approval-light.png", approval.tt)
	approval.tt.SetDark(true)
	approval.tt.Frame()
	writeSnapshot(t, dir, "sheet-approval-dark.png", approval.tt)
	approval.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	approval.tt.Frame()
	writeSnapshot(t, dir, "sheet-approval-text-200.png", approval.tt)
}
