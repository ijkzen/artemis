package mobileui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/audit"
)

func assertZeroAuditIssues(t *testing.T, issues []audit.Issue) {
	t.Helper()
	unwaived := 0
	for _, iss := range issues {
		if !iss.Waived {
			unwaived++
		}
	}
	if unwaived != 0 {
		t.Fatalf("%d unwaived audit issues (zero waivers permitted on Kanban)", unwaived)
	}
}

// TestMobileKanbanSharedTouchComponentsAudit44 audits the shared clientui
// touch pieces as embedded in the phone Kanban tab at 390x844 with a strict
// 44-DIP hit floor and zero waivers.
func TestMobileKanbanSharedTouchComponentsAudit44(t *testing.T) {
	t.Run("board toolbar and touch columns", func(t *testing.T) {
		selectorOpen, actionsOpen, showArchived := false, false, false
		boards := []clientui.KanbanBoardOption{
			{ID: "b1", Name: "Alpha Board"},
			{ID: "b2", Name: "A board with a deliberately long name to test truncation"},
		}
		cards := []clientui.KanbanCardVM{
			{ID: "c1", Status: clientui.KanbanTodo, Title: "First card", Notes: "short note"},
			{ID: "c2", Status: clientui.KanbanTodo, Title: "A card title that wraps onto two lines and truncates cleanly"},
			{ID: "c3", Status: clientui.KanbanDoing, Title: "Doing card"},
			{ID: "c4", Status: clientui.KanbanDone, Title: "Done card"},
		}
		viewState := clientui.NewKanbanViewState()
		tt := ui.NewTester(func(c *ui.Context) {
			col := ui.Column(c).FillWidth().FillHeight()
			col.Children(func() {
				clientui.KanbanToolbar(c, clientui.KanbanToolbarOptions{
					KeyPrefix:         "audit-kanban-toolbar",
					Touch:             true,
					SelectorOpen:      &selectorOpen,
					ActionsOpen:       &actionsOpen,
					ShowArchived:      &showArchived,
					Boards:            boards,
					SelectedBoardID:   "b1",
					SelectedBoardName: "Alpha Board",
					HasSelectedBoard:  true,
				})
				clientui.KanbanBoardBody(c, clientui.KanbanBoardViewOptions{
					KeyPrefix: "audit-kanban-board",
					State:     viewState,
					Width:     374,
					Touch:     true,
					Board:     clientui.KanbanBoardVM{ID: "b1", Name: "Alpha Board"},
					Cards:     cards,
				})
			})
		}, 390, 844)
		tt.Frame()
		tt.Frame()
		assertZeroAuditIssues(t, audit.Run(t, tt, audit.Options{
			Fixture: "mobile-kanban-shared-board-touch", WindowW: 390, WindowH: 844, MinHitSide: 44,
		}))
	})

	t.Run("archived board read-only body", func(t *testing.T) {
		selectorOpen, actionsOpen, showArchived := false, false, true
		tt := ui.NewTester(func(c *ui.Context) {
			col := ui.Column(c).FillWidth().FillHeight()
			col.Children(func() {
				clientui.KanbanToolbar(c, clientui.KanbanToolbarOptions{
					KeyPrefix:             "audit-kanban-arch-toolbar",
					Touch:                 true,
					SelectorOpen:          &selectorOpen,
					ActionsOpen:           &actionsOpen,
					ShowArchived:          &showArchived,
					SelectedBoardID:       "b1",
					SelectedBoardName:     "Alpha Board",
					HasSelectedBoard:      true,
					SelectedBoardArchived: true,
				})
				clientui.KanbanBoardBody(c, clientui.KanbanBoardViewOptions{
					KeyPrefix: "audit-kanban-arch-board",
					Width:     374,
					Touch:     true,
					Board:     clientui.KanbanBoardVM{ID: "b1", Name: "Alpha Board", Archived: true},
					Cards: []clientui.KanbanCardVM{
						{ID: "c1", Status: clientui.KanbanTodo, Title: "Archived card"},
					},
				})
			})
		}, 390, 844)
		tt.Frame()
		tt.Frame()
		assertZeroAuditIssues(t, audit.Run(t, tt, audit.Options{
			Fixture: "mobile-kanban-archived-board-touch", WindowW: 390, WindowH: 844, MinHitSide: 44,
		}))
	})

	t.Run("card form body footer and shared filter switch", func(t *testing.T) {
		draft := clientui.KanbanCardFormDraft{
			Editing: true, Title: "Card title", Notes: "Notes body", Status: clientui.KanbanDoing,
			Conflict: true,
		}
		showArchived := false
		tt := ui.NewTester(func(c *ui.Context) {
			ui.Column(c).FillWidth().FillHeight().Padding(8).Gap(8).Children(func() {
				clientui.KanbanCardFormBody(c, clientui.KanbanCardFormOptions{
					KeyPrefix: "audit-kanban-card-form", Draft: &draft, Touch: true,
				})
				clientui.KanbanArchivedFilterRow(c, "audit-kanban-filter", &showArchived, true)
				ui.Column(c).Grow(1).MinHeight(0)
				clientui.KanbanCardFormFooter(c, "audit-kanban-card-form", &draft)
			})
		}, 390, 844)
		tt.Frame()
		tt.Frame()
		assertZeroAuditIssues(t, audit.Run(t, tt, audit.Options{
			Fixture: "mobile-kanban-card-form-touch", WindowW: 390, WindowH: 844, MinHitSide: 44,
		}))
	})
}

// TestMobileKanbanPhoneSheetSubViewsAudit44 audits the real mobile panel sheet
// in Kanban board, form, search, and confirm sub-views at 44-DIP floor.
func TestMobileKanbanPhoneSheetSubViewsAudit44(t *testing.T) {
	h, fx := newKanbanMobileHarness(t, []string{"worktrees", "kanban"})
	bid := fx.addBoard("Alpha Board", false)
	fx.addCard(bid, "todo", "Audit card one", "notes for audit card")
	fx.addCard(bid, "doing", "Audit card two", "")
	fx.addCard(bid, "done", "Audit card three", "")
	fx.installRoutes(h.fake, wireWorkspace)

	auditSheet := func(fixture string) {
		issues := audit.Audit(h.tt.AccessAll(), audit.Options{
			Fixture: fixture, WindowW: 390, WindowH: 844, MinHitSide: 44,
		})
		for _, iss := range issues {
			if !iss.Waived {
				t.Errorf("sheet audit %s [%s] %s: %s @ %+v", iss.Rule, iss.Rule, iss.Target, iss.Detail, iss.Bounds)
			}
		}
	}

	openKanbanMobileTab(t, h)
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Audit card one") }, "Kanban board loaded")
	overlaySettle(h.tt)
	h.tt.Frame()
	auditSheet("mobile-kanban-sheet-board")

	// Board create form sub-view.
	m := h.m
	m.kanbanOpenNewBoard(wireWorkspace)
	h.tt.Frame()
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleTextField, "Name")
		return ok
	}, "board form sub-view")
	h.tt.Frame()
	auditSheet("mobile-kanban-sheet-board-form")
	if !m.kanbanStepBackForEscape() {
		t.Fatal("Escape on boardForm did not consume")
	}
	h.tt.Frame()

	// Card edit form sub-view.
	m.kanbanOpenCard(wireWorkspace, clientui.KanbanCardVM{
		ID: cardIDOfTitle(fx, bid, "Audit card one"), Status: clientui.KanbanTodo, Title: "Audit card one", Notes: "notes for audit card", Revision: 1,
	})
	h.tt.Frame()
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleTextField, "Title")
		return ok
	}, "card form sub-view")
	h.tt.Frame()
	auditSheet("mobile-kanban-sheet-card-form")

	// Confirm delete card sub-view from form (draft preserved).
	m.kanbanOpenCardDeleteConfirm(wireWorkspace)
	h.tt.Frame()
	ttWaitText(t, h.tt, "This cannot be undone.")
	h.tt.Frame()
	auditSheet("mobile-kanban-sheet-confirm-card")
	m.kanbanStepBack(wireWorkspace)
	h.tt.Frame()

	// Search sub-view.
	m.kanbanOpenSearch(wireWorkspace)
	h.tt.Frame()
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleTextField, "Search cards")
		return ok
	}, "search sub-view")
	h.tt.Frame()
	auditSheet("mobile-kanban-sheet-search")
}

func cardIDOfTitle(fx *kanbanFixture, bid, title string) string {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	b := fx.boards[bid]
	if b == nil {
		return ""
	}
	for _, c := range b.Cards {
		if c.Title == title {
			return c.ID
		}
	}
	return ""
}
