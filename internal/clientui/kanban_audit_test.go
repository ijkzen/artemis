package clientui_test

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/audit"
)

// Invariant: the shared Kanban toolbar, three-column board, card form, filter
// switch row, and search result rows pass rendered-frame audit (no overlap,
// no clipped interactive bounds, desktop >=28 / touch >=44 hit sides) without
// needing waivers on either density.
func TestKanbanSharedSurfacesPassRenderedAudit(t *testing.T) {
	t.Parallel()

	boards := []clientui.KanbanBoardOption{
		{ID: "b1", Name: "2026 十二月"},
		{ID: "b2", Name: "Release hardening board with a long name"},
	}
	cards := []clientui.KanbanCardVM{
		{ID: "c1", Status: clientui.KanbanTodo, Title: "First todo card", Notes: "Optional notes line"},
		{ID: "c2", Status: clientui.KanbanDoing, Title: "Doing card", Notes: "Note"},
		{ID: "c3", Status: clientui.KanbanDone, Title: "Done card"},
	}
	hits := []clientui.KanbanSearchHitVM{
		{Card: cards[0], BoardID: "b1", BoardName: "2026 十二月"},
		{Card: cards[1], BoardID: "b2", BoardName: "Archived board", BoardArchived: true},
	}

	for _, tc := range []struct {
		name  string
		touch bool
		w, h  int
		min   float32
	}{
		{"desktop compact", false, 900, 700, 28},
		{"touch comfortable", true, 390, 844, 44},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			t.Run("board with toolbar", func(t *testing.T) {
				t.Parallel()
				showArchived := false
				selOpen, actOpen := false, false
				st := clientui.NewKanbanViewState()
				tt := ui.NewTesterWith(func(c *ui.Context) {
					ui.Column(c).Fill().Background(c.Theme().Background).Padding(8).Children(func() {
						clientui.KanbanToolbar(c, clientui.KanbanToolbarOptions{
							KeyPrefix: "k-audit", Touch: tc.touch,
							SelectorOpen: &selOpen, ActionsOpen: &actOpen, ShowArchived: &showArchived,
							Boards: boards, SelectedBoardID: "b1", SelectedBoardName: "2026 十二月", HasSelectedBoard: true,
						})
						ui.Column(c).FillWidth().Grow(1).MinHeight(0).Children(func() {
							clientui.KanbanBoardBody(c, clientui.KanbanBoardViewOptions{
								KeyPrefix: "k-audit", State: st, Width: float32(tc.w) - 16, Touch: tc.touch,
								Board: clientui.KanbanBoardVM{ID: "b1", Name: "2026 十二月"}, Cards: cards,
							})
						})
					})
				}, tc.w, tc.h, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
				tt.Frame()
				audit.Run(t, tt, audit.Options{Fixture: "kanban board " + tc.name, WindowW: tc.w, WindowH: tc.h, MinHitSide: tc.min})
			})

			t.Run("card form and filter switch", func(t *testing.T) {
				t.Parallel()
				on := false
				draft := &clientui.KanbanCardFormDraft{Editing: true, Title: "Card title", Notes: "Notes", Status: clientui.KanbanDoing}
				tt := ui.NewTesterWith(func(c *ui.Context) {
					ui.Column(c).Fill().Background(c.Theme().Background).Padding(16).Gap(12).Children(func() {
						clientui.KanbanArchivedFilterRow(c, "k-audit-filter", &on, tc.touch)
						ui.Column(c).FillWidth().Children(func() {
							clientui.KanbanCardFormBody(c, clientui.KanbanCardFormOptions{KeyPrefix: "k-audit-form", Draft: draft, Touch: tc.touch})
						})
						clientui.KanbanCardFormFooter(c, "k-audit-form", draft)
					})
				}, tc.w, tc.h, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
				tt.Frame()
				audit.Run(t, tt, audit.Options{Fixture: "kanban form " + tc.name, WindowW: tc.w, WindowH: tc.h, MinHitSide: tc.min})
			})

			t.Run("search results", func(t *testing.T) {
				t.Parallel()
				tt := ui.NewTesterWith(func(c *ui.Context) {
					ui.Column(c).Fill().Background(c.Theme().Background).Padding(16).Children(func() {
						ui.Scroll(c).FillWidth().MaxHeight(600).Children(func() {
							ui.Column(c).FillWidth().Children(func() {
								clientui.KanbanSearchResultsBody(c, clientui.KanbanSearchResultsOptions{
									KeyPrefix: "k-audit-search", Items: hits, SelectedIndex: 0, Touch: tc.touch,
								})
							})
						})
					})
				}, tc.w, tc.h, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
				tt.Frame()
				audit.Run(t, tt, audit.Options{Fixture: "kanban search " + tc.name, WindowW: tc.w, WindowH: tc.h, MinHitSide: tc.min})
			})
		})
	}
}

// Invariant: two cards with identical titles on one board and two search hits
// with identical titles across boards are legal and never trigger duplicate
// name or button hit-region audit failures (cards and hits are RoleListItem).
func TestKanbanDuplicateCardTitlesNeverTripAudit(t *testing.T) {
	t.Parallel()

	dupCards := []clientui.KanbanCardVM{
		{ID: "d1", Status: clientui.KanbanTodo, Title: "Fix parser"},
		{ID: "d2", Status: clientui.KanbanTodo, Title: "Fix parser"},
		{ID: "d3", Status: clientui.KanbanDoing, Title: "Fix parser"},
	}
	dupHits := []clientui.KanbanSearchHitVM{
		{Card: dupCards[0], BoardID: "b1", BoardName: "Board A"},
		{Card: clientui.KanbanCardVM{ID: "d4", Status: clientui.KanbanTodo, Title: "Fix parser"}, BoardID: "b2", BoardName: "Board B"},
	}
	showArchived := true
	selOpen, actOpen := false, false
	st := clientui.NewKanbanViewState()
	tt := ui.NewTesterWith(func(c *ui.Context) {
		ui.Column(c).Fill().Background(c.Theme().Background).Padding(8).Gap(8).Children(func() {
			clientui.KanbanToolbar(c, clientui.KanbanToolbarOptions{
				KeyPrefix: "k-dup", Touch: true,
				SelectorOpen: &selOpen, ActionsOpen: &actOpen, ShowArchived: &showArchived,
				Boards: []clientui.KanbanBoardOption{{ID: "b1", Name: "Board A"}}, SelectedBoardID: "b1", SelectedBoardName: "Board A", HasSelectedBoard: true,
			})
			ui.Column(c).FillWidth().Children(func() {
				clientui.KanbanSearchResultsBody(c, clientui.KanbanSearchResultsOptions{
					KeyPrefix: "k-dup-s", Items: dupHits, Touch: true,
				})
			})
			ui.Column(c).FillWidth().Grow(1).MinHeight(0).Children(func() {
				clientui.KanbanBoardBody(c, clientui.KanbanBoardViewOptions{
					KeyPrefix: "k-dup-b", State: st, Width: 374, Touch: true,
					Board: clientui.KanbanBoardVM{ID: "b1", Name: "Board A"}, Cards: dupCards,
				})
			})
		})
	}, 390, 844, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()
	audit.Run(t, tt, audit.Options{Fixture: "kanban duplicate titles touch", WindowW: 390, WindowH: 844, MinHitSide: 44})
}
