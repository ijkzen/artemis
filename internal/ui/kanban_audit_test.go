package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/audit"
)

// TestKanbanAuditFixtures audits the desktop shell's Kanban surface and every
// Kanban Modal directly (rendered by kanbanPaneView / kanbanDialogsView, not a
// lookalike component tree) at the 28-DIP desktop target floor with zero
// waivers, plus a full-shell audit scoped to the Kanban side pane's bounds.
func TestKanbanAuditFixtures(t *testing.T) {
	newFocusedAuditTester := func(t *testing.T, h *kanbanHarness, w, height float32) *ui.Tester {
		t.Helper()
		tt := ui.NewTester(func(c *ui.Context) {
			c.SetTheme(h.d.themeFor(c))
			d := h.d
			d.kanbanPaneView(c, w)
			d.kanbanDialogsView(c)
		}, int(w), int(height))
		return tt
	}

	t.Run("board body with cards and long titles", func(t *testing.T) {
		h := newKanbanDesktopHarness(t, []string{"kanban"})
		b := h.fx.AddBoard(h.ws, "2026 十二月 发布与回归看板长标题示例", false)
		h.fx.AddCard(b.ID, "todo", "一条很长的卡片标题用来检查两行省略不会挤压相邻卡片或按钮", "备注信息不应溢出")
		h.fx.AddCard(b.ID, "todo", "重名卡片", "first")
		h.fx.AddCard(b.ID, "todo", "重名卡片", "second")
		h.fx.AddCard(b.ID, "doing", "进行中的任务卡片", "")
		h.fx.AddCard(b.ID, "done", "已完成的卡片", "done notes")
		openKanbanPaneOnBoard(t, h, b.ID)

		tt := newFocusedAuditTester(t, h, 900, 640)
		auditSettle(tt, auditMotionPrefs)
		audit.Run(t, tt, audit.Options{
			Fixture: "desktop kanban board body", WindowW: 900, WindowH: 640, MinHitSide: 28,
		})
	})

	t.Run("archived read-only banner and board actions", func(t *testing.T) {
		h := newKanbanDesktopHarness(t, []string{"kanban"})
		b := h.fx.AddBoard(h.ws, "已归档项目看板", true)
		h.fx.AddCard(b.ID, "doing", "归档看板卡片", "只读备注")
		dSelectBoard(h.d, h.ws, b.ID)
		openKanbanPaneOnBoard(t, h, b.ID)
		tt := newFocusedAuditTester(t, h, 900, 640)
		awaitKanban(t, tt, func() bool {
			return tt.HasText("Archived")
		}, "archived banner on standalone tester")
		auditSettle(tt, auditMotionPrefs)
		audit.Run(t, tt, audit.Options{
			Fixture: "desktop kanban archived banner", WindowW: 900, WindowH: 640, MinHitSide: 28,
		})
	})

	t.Run("card edit modal and step buttons and footer", func(t *testing.T) {
		h := newKanbanDesktopHarness(t, []string{"kanban"})
		b := h.fx.AddBoard(h.ws, "Audit cards board", false)
		h.fx.AddCard(b.ID, "todo", "第一张卡", "notes")
		h.fx.AddCard(b.ID, "todo", "第二张卡", "more notes")
		openKanbanPaneOnBoard(t, h, b.ID)

		tt := newFocusedAuditTester(t, h, 800, 600)
		awaitKanban(t, tt, func() bool { _, ok := tt.AccessByRole(ui.RoleListItem, "第一张卡"); return ok }, "card rendered on audit tester")
		clickAccessNamed(t, tt, ui.RoleListItem, "第一张卡")
		awaitKanban(t, tt, func() bool {
			_, ok := tt.AccessByRole(ui.RoleTextField, "Title")
			return ok
		}, "card edit modal open on audit tester")
		auditSettle(tt, auditMotionPrefs)
		audit.Run(t, tt, audit.Options{
			Fixture: "desktop kanban card edit modal", WindowW: 800, WindowH: 600, MinHitSide: 28,
		})
	})

	t.Run("board create form and delete confirm modals", func(t *testing.T) {
		t.Run("board form", func(t *testing.T) {
			h := newKanbanDesktopHarness(t, []string{"kanban"})
			b := h.fx.AddBoard(h.ws, "Board form anchor", false)
			openKanbanPaneOnBoard(t, h, b.ID)
			h.d.openKanbanNewBoard(h.ctx, h.ws)
			tt := newFocusedAuditTester(t, h, 800, 600)
			awaitKanban(t, tt, func() bool { _, ok := tt.AccessByRole(ui.RoleTextField, "Name"); return ok }, "board form modal")
			auditSettle(tt, auditMotionPrefs)
			audit.Run(t, tt, audit.Options{
				Fixture: "desktop kanban board form modal", WindowW: 800, WindowH: 600, MinHitSide: 28,
			})
		})
		t.Run("delete card confirm from edit form", func(t *testing.T) {
			h := newKanbanDesktopHarness(t, []string{"kanban"})
			b := h.fx.AddBoard(h.ws, "Confirm board", false)
			h.fx.AddCard(b.ID, "todo", "Confirm target card", "")
			openKanbanPaneOnBoard(t, h, b.ID)
			cards := h.fx.cardsFor(b.ID)
			h.d.openKanbanDeleteCardConfirm(h.ws, b.ID, cards[0].ID, cards[0].Title, cards[0].Revision, false)
			tt := newFocusedAuditTester(t, h, 800, 600)
			awaitKanban(t, tt, func() bool { return tt.HasText("This cannot be undone.") }, "confirm modal body")
			auditSettle(tt, auditMotionPrefs)
			audit.Run(t, tt, audit.Options{
				Fixture: "desktop kanban delete confirm modal", WindowW: 800, WindowH: 600, MinHitSide: 28,
			})
		})
	})

	t.Run("search dialog empty query and filter row", func(t *testing.T) {
		h := newKanbanDesktopHarness(t, []string{"kanban"})
		b := h.fx.AddBoard(h.ws, "Search audit board", false)
		h.fx.AddCard(b.ID, "todo", "Audit search hit", "notes")
		openKanbanPaneOnBoard(t, h, b.ID)

		tt := newFocusedAuditTester(t, h, 900, 700)
		h.d.openKanbanSearch(h.ctx, h.ws)
		awaitKanban(t, tt, func() bool {
			open, _, _, _, _ := searchInputSnapshot(h.d, h.ws)
			return open
		}, "search open on audit tester")
		auditSettle(tt, auditMotionPrefs)
		audit.Run(t, tt, audit.Options{
			Fixture: "desktop kanban search dialog empty query", WindowW: 900, WindowH: 700, MinHitSide: 28,
		})
	})

	t.Run("search result rows status chips and pagination body", func(t *testing.T) {
		items := []clientui.KanbanSearchHitVM{
			{Card: clientui.KanbanCardVM{ID: "c1", Status: clientui.KanbanTodo, Title: "Active search result title"}, BoardID: "b1", BoardName: "Active board"},
			{Card: clientui.KanbanCardVM{ID: "c2", Status: clientui.KanbanDoing, Title: "Archived board result title"}, BoardID: "b2", BoardName: "Archived board name", BoardArchived: true},
		}
		tt := ui.NewTester(func(c *ui.Context) {
			ui.Column(c).FillWidth().Padding(16).Children(func() {
				clientui.KanbanSearchResultsBody(c, clientui.KanbanSearchResultsOptions{
					KeyPrefix: "audit-kanban-results", Items: items, SelectedIndex: 1,
					HasMore: true, ShowEmpty: true, Touch: false,
				})
			})
		}, 480, 320)
		tt.Frame()
		auditSettle(tt, auditMotionPrefs)
		audit.Run(t, tt, audit.Options{
			Fixture: "desktop kanban search results body", WindowW: 480, WindowH: 320, MinHitSide: 28,
		})
	})

	t.Run("full shell audit restricted to Kanban pane bounds", func(t *testing.T) {
		h := newKanbanDesktopHarness(t, []string{"kanban"})
		b := h.fx.AddBoard(h.ws, "Shell kanban", false)
		h.fx.AddCard(b.ID, "todo", "Shell card", "shell notes")
		openKanbanPaneOnBoard(t, h, b.ID)
		h.tt.SetPreferences(auditMotionPrefs)
		h.tt.Frame()
		auditSettle(h.tt, auditMotionPrefs)
		pane, ok := h.tt.Access("Side pane")
		if !ok {
			t.Fatal("Side pane missing on full shell")
		}
		opts := audit.Options{
			Fixture: "desktop shell kanban pane", WindowW: 1600, WindowH: 900, MinHitSide: 24,
		}
		bodyTop := pane.Bounds.Y + 44 // below the shared PaneStrip tab bar
		for _, issue := range audit.Audit(h.tt.AccessAll(), opts) {
			cx := issue.Bounds.X + issue.Bounds.W/2
			cy := issue.Bounds.Y + issue.Bounds.H/2
			inBody := cx >= pane.Bounds.X && cx <= pane.Bounds.X+pane.Bounds.W &&
				cy >= bodyTop && cy <= pane.Bounds.Y+pane.Bounds.H
			if inBody && issue.Bounds.Y >= bodyTop {
				t.Errorf("full-shell Kanban body issue: %s %s %s @ %+v", issue.Rule, issue.Target, issue.Detail, issue.Bounds)
			}
		}
	})
}
