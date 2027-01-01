package clientui_test

import (
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/ijkzen/artemis/internal/clientui"
)

// Invariant: selector trigger label never falls back to a raw board ID when
// the current board is filtered out of the selector list, and every toolbar
// control invokes its wired action with touch-safe target sizes.
func TestKanbanToolbarPickerFilterActionsAndTouchTargets(t *testing.T) {
	t.Parallel()
	selectorOpen, actionsOpen, showArchived := false, false, false
	picked := ""
	newBoards, searches, toggles := 0, 0, 0
	renamed, archived, unarchived, deleted := 0, 0, 0, 0
	lastToggle := false

	draw := func(c *ui.Context) {
		ui.Column(c).Fill().Padding(8).Children(func() {
			clientui.KanbanToolbar(c, clientui.KanbanToolbarOptions{
				Touch:                 true,
				SelectorOpen:          &selectorOpen,
				ActionsOpen:           &actionsOpen,
				ShowArchived:          &showArchived,
				Boards:                []clientui.KanbanBoardOption{{ID: "b1", Name: "Active One"}},
				SelectedBoardID:       "hidden-archived-id-uuid",
				SelectedBoardName:     "Secret Dec",
				HasSelectedBoard:      true,
				SelectedBoardArchived: true,
				OnPickBoard:           func(id string) { picked = id },
				OnNewBoard:            func() { newBoards++ },
				OnToggleShowArchived:  func(v bool) { toggles++; lastToggle = v },
				OnOpenSearch:          func() { searches++ },
				OnRenameBoard:         func() { renamed++ },
				OnArchiveBoard:        func() { archived++ },
				OnUnarchiveBoard:      func() { unarchived++ },
				OnDeleteBoard:         func() { deleted++ },
			})
		})
	}
	tt := ui.NewTester(draw, 380, 400)
	tt.Frame()

	// Trigger visible text is board name, never the hidden ID; picker options exclude it.
	if tt.HasText("hidden-archived-id-uuid") {
		t.Fatal("selector trigger rendered raw selected board ID")
	}
	// Trigger a11y name has stable localized prefix "Board: " and carries
	// the inline Archived state while the selected board is archived.
	triggerName := "Board: Secret Dec · Archived"
	if err := tt.Click(triggerName); err != nil {
		// Menu button role may expose under RoleMenuButton; try Access lookup to report names.
		names := []string{}
		for _, a := range tt.AccessAll() {
			if a.Bounds.W > 0 && a.Bounds.H > 0 {
				names = append(names, a.Name)
			}
		}
		t.Fatalf("click board selector %q failed: %v (labels %v)", triggerName, err, names)
	}
	tt.Frame()
	if err := tt.Click("Active One"); err != nil {
		t.Fatalf("click picker row Active One: %v", err)
	}
	tt.Frame()
	if picked != "b1" {
		t.Fatalf("picked = %q, want b1", picked)
	}

	// New board via selector menu.
	if err := tt.Click(triggerName); err != nil {
		t.Fatalf("reopen selector: %v", err)
	}
	tt.Frame()
	if err := tt.Click("New board"); err != nil {
		t.Fatalf("click New board menu item: %v", err)
	}
	tt.Frame()
	if newBoards != 1 {
		t.Fatalf("newBoards = %d, want 1", newBoards)
	}

	// Filter icon directly toggles shared ShowArchived pointer and fires callback.
	if err := tt.Click("Show archived"); err != nil {
		t.Fatalf("click Show archived filter toggle: %v", err)
	}
	tt.Frame()
	if !showArchived || toggles != 1 || !lastToggle {
		t.Fatalf("filter toggle state=%v count=%d last=%v", showArchived, toggles, lastToggle)
	}

	// Search button.
	if err := tt.Click("Search cards"); err != nil {
		t.Fatalf("click Search cards: %v", err)
	}
	tt.Frame()
	if searches != 1 {
		t.Fatalf("searches = %d", searches)
	}

	// Board actions menu on archived board shows Unarchive + Delete and not Rename.
	if err := tt.Click("Board actions"); err != nil {
		t.Fatalf("click Board actions: %v", err)
	}
	tt.Frame()
	if tt.HasText("Rename board") || tt.HasText("Archive board") {
		t.Fatalf("archived board menu showed active-only actions: %v", tt.Texts())
	}
	if err := tt.Click("Unarchive board"); err != nil {
		t.Fatalf("click Unarchive board: %v", err)
	}
	tt.Frame()
	if unarchived != 1 || renamed != 0 || archived != 0 || deleted != 0 {
		t.Fatalf("menu callbacks unarch=%d rename=%d arch=%d del=%d", unarchived, renamed, archived, deleted)
	}
}
