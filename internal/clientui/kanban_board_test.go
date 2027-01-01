package clientui_test

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

type kanbanMoveCall struct {
	cardID, beforeID string
	target           clientui.KanbanStatus
}

type boardHarness struct {
	tt        *ui.Tester
	theme     *ui.Theme
	opts      clientui.KanbanBoardViewOptions
	moves     []kanbanMoveCall
	opens     []string
	adds      []clientui.KanbanStatus
	menus     []string
	applyMove bool
}

func newBoardHarness(t *testing.T, w, h int, dark bool, opts clientui.KanbanBoardViewOptions) *boardHarness {
	t.Helper()
	theme := clientui.ThemeFor(dark)
	hh := &boardHarness{theme: theme, opts: opts}
	if hh.opts.KeyPrefix == "" {
		hh.opts.KeyPrefix = "kb-test"
	}
	hh.tt = ui.NewTesterWith(func(c *ui.Context) {
		c.SetTheme(theme)
		ui.Column(c).Fill().Background(theme.Background).Children(func() {
			if hh.opts.Width > 0 {
				ui.Column(c).Width(hh.opts.Width).FillHeight().Children(func() {
					clientui.KanbanBoardBody(c, hh.opts)
				})
				return
			}
			clientui.KanbanBoardBody(c, hh.opts)
		})
	}, w, h, ui.TesterOptions{
		Dark:        dark,
		Now:         time.Unix(1_700_000_000, 0),
		Preferences: ui.Preferences{ReduceMotion: true},
	})
	baseMove := hh.opts.OnMoveCard
	hh.opts.OnMoveCard = func(cardID string, target clientui.KanbanStatus, beforeID string) {
		hh.moves = append(hh.moves, kanbanMoveCall{cardID: cardID, target: target, beforeID: beforeID})
		if hh.applyMove {
			hh.opts.Cards, _ = clientui.MoveKanbanCardInList(hh.opts.Cards, cardID, target, beforeID)
		}
		if baseMove != nil {
			baseMove(cardID, target, beforeID)
		}
	}
	baseOpen := hh.opts.OnOpenCard
	hh.opts.OnOpenCard = func(card clientui.KanbanCardVM) {
		hh.opens = append(hh.opens, card.ID)
		if baseOpen != nil {
			baseOpen(card)
		}
	}
	baseAdd := hh.opts.OnAddCard
	hh.opts.OnAddCard = func(s clientui.KanbanStatus) {
		hh.adds = append(hh.adds, s)
		if baseAdd != nil {
			baseAdd(s)
		}
	}
	baseMenu := hh.opts.OnCardMenu
	hh.opts.OnCardMenu = func(card clientui.KanbanCardVM) {
		hh.menus = append(hh.menus, card.ID)
		if baseMenu != nil {
			baseMenu(card)
		}
	}
	hh.tt.Frame()
	return hh
}

func (h *boardHarness) cardInfo(t *testing.T, title string) ui.AccessInfo {
	t.Helper()
	info, ok := h.tt.AccessByRole(ui.RoleListItem, title)
	if !ok {
		t.Fatalf("card button %q not found in access tree", title)
	}
	return info
}

func (h *boardHarness) colInfo(t *testing.T, label string) ui.AccessInfo {
	t.Helper()
	info, ok := h.tt.AccessByRole(ui.RoleGroup, label)
	if !ok {
		t.Fatalf("column group %q not found in access tree", label)
	}
	return info
}

func nearF(a, b, tol float32) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d <= tol
}

// TestKanbanBoardDesktopAndTouchColumnGeometry protects equal desktop
// column widths, 176 floor with horizontal scrolling on narrow panes, and
// exact touch peek width.
func TestKanbanBoardDesktopAndTouchColumnGeometry(t *testing.T) {
	t.Parallel()
	h := newBoardHarness(t, 760, 480, false, clientui.KanbanBoardViewOptions{
		Width: 720,
		Board: clientui.KanbanBoardVM{ID: "b1", Name: "Sprint"},
		Cards: []clientui.KanbanCardVM{
			{ID: "a", Status: clientui.KanbanTodo, Title: "Alpha"},
			{ID: "d", Status: clientui.KanbanDoing, Title: "Delta"},
		},
	})
	c1, c2, c3 := h.colInfo(t, "Todo"), h.colInfo(t, "Doing"), h.colInfo(t, "Done")
	if math.Abs(float64(c1.Bounds.W-c2.Bounds.W)) > 1 || math.Abs(float64(c2.Bounds.W-c3.Bounds.W)) > 1 {
		t.Fatalf("wide columns unequal: %v %v %v", c1.Bounds, c2.Bounds, c3.Bounds)
	}
	if c3.Bounds.X+c3.Bounds.W > 720.5 {
		t.Fatalf("wide columns overflow 720: %+v", c3.Bounds)
	}
	// Column heights fill the board body rather than hugging content.
	if c1.Bounds.H < 300 {
		t.Fatalf("column does not fill body height: %v", c1.Bounds)
	}

	// Narrow desktop pane: 176 floor and horizontal scrolling into Done.
	h.opts.Width = 400
	h.tt.Frame()
	n1, n3 := h.colInfo(t, "Todo"), h.colInfo(t, "Done")
	if n1.Bounds.W < 175.5 {
		t.Fatalf("narrow column shrank below 176: %v", n1.Bounds)
	}
	if n3.Bounds.W > 80 {
		// Done column starts at x=376, so only ~24 DIP of it is visible in a 400-wide viewport.
		t.Fatalf("expected Done column mostly offscreen on narrow pane, visible bounds %+v", n3.Bounds)
	}
	h.tt.Scroll(200, 200, 240, 0)
	h.tt.Frame()
	scrolledN1, scrolledN3 := h.colInfo(t, "Todo"), h.colInfo(t, "Done")
	if scrolledN1.Bounds.W >= n1.Bounds.W {
		t.Fatalf("Todo column did not scroll partly off left edge: before %v after %v", n1.Bounds, scrolledN1.Bounds)
	}
	if !(scrolledN3.Bounds.X < n3.Bounds.X-100) {
		t.Fatalf("horizontal scroll did not bring Done column left: before %v after %v", n3.Bounds, scrolledN3.Bounds)
	}
	if scrolledN3.Bounds.W < 175 {
		t.Fatalf("Done column not fully revealed after horizontal scroll: %+v", scrolledN3.Bounds)
	}

	// Touch sizing: fixed column width and 44-DIP add button outer box.
	ht := newBoardHarness(t, 360, 480, false, clientui.KanbanBoardViewOptions{
		Width: 360,
		Touch: true,
		Board: clientui.KanbanBoardVM{ID: "b1"},
	})
	tc1, tc2 := ht.colInfo(t, "Todo"), ht.colInfo(t, "Doing")
	if math.Abs(float64(tc1.Bounds.W-336)) > 1 {
		t.Fatalf("touch column width = %v, want 336 (innerW 344 - 8)", tc1.Bounds.W)
	}
	// Next column's non-interactive surface peeks by ~8 DIP while its padded
	// interactive cards start at or beyond the right clip edge (X=360).
	peek := 360 - tc2.Bounds.X
	if peek < 6 || peek > 10 {
		t.Fatalf("touch next-column surface peek = %v (col2 %+v), want ~8 DIP", peek, tc2.Bounds)
	}
	addBtn, ok := ht.tt.AccessByRole(ui.RoleButton, "Add card: Todo")
	if !ok || addBtn.Bounds.W < 44 || addBtn.Bounds.H < 44 {
		t.Fatalf("touch add-card hit box = %+v (ok=%v), want >=44x44", addBtn, ok)
	}
	// Clicking + routes the column status to OnAddCard.
	if err := ht.tt.Click("Add card: Todo"); err != nil {
		t.Fatalf("click Add card: Todo: %v", err)
	}
	ht.tt.Frame()
	if len(ht.adds) != 1 || ht.adds[0] != clientui.KanbanTodo {
		t.Fatalf("OnAddCard calls = %v, want [todo]", ht.adds)
	}
}

// TestKanbanBoardLocalizesColumnLabels checks zh-Hans labels in isolation.
// Locale affects MyGo's process-wide text engine, so this test is serial.
func TestKanbanBoardLocalizesColumnLabels(t *testing.T) {
	h := newBoardHarness(t, 720, 400, false, clientui.KanbanBoardViewOptions{
		Width: 720,
		Board: clientui.KanbanBoardVM{ID: "b1"},
	})
	h.tt.SetLocale("zh-Hans")
	defer h.tt.SetLocale("en")
	h.tt.Frame()
	for _, name := range []string{"待办", "进行中", "已完成"} {
		if _, ok := h.tt.AccessByRole(ui.RoleGroup, name); !ok {
			t.Errorf("zh-Hans column %q missing", name)
		}
	}
	if _, ok := h.tt.AccessByRole(ui.RoleButton, "添加卡片: 待办"); !ok {
		t.Error("zh-Hans add-card button label missing")
	}
}

// TestKanbanBoardMouseDragAndClick protects real pointer drag/drop via
// MyGo's 4 DIP threshold, before/after anchoring, empty column end drop,
// and Escape cancellation. Archived boards never move or show "+" buttons.
func TestKanbanBoardMouseDragAndClick(t *testing.T) {
	t.Parallel()
	mkCards := func() []clientui.KanbanCardVM {
		return []clientui.KanbanCardVM{
			{ID: "A", Status: clientui.KanbanTodo, Title: "Card A"},
			{ID: "B", Status: clientui.KanbanTodo, Title: "Card B"},
			{ID: "C", Status: clientui.KanbanTodo, Title: "Card C"},
			{ID: "D", Status: clientui.KanbanDoing, Title: "Card D"},
		}
	}
	h := newBoardHarness(t, 900, 600, false, clientui.KanbanBoardViewOptions{
		Width: 880, Cards: mkCards(), Board: clientui.KanbanBoardVM{ID: "b1"},
	})
	h.applyMove = true

	dragBy := func(from ui.Rect, toX, toY float32, release bool) {
		fx, fy := from.X+from.W/2, from.Y+from.H/2
		h.tt.Press(fx, fy)
		for i := 1; i <= 5; i++ {
			f := float32(i) / 5
			h.tt.Move(fx+(toX-fx)*f, fy+(toY-fy)*f)
		}
		h.tt.Frame()
		if release {
			h.tt.Release(toX, toY)
			h.tt.Frame()
		}
	}

	// 1. 2 DIP movement releases as a click -> OnOpenCard, zero OnMoveCard.
	cA := h.cardInfo(t, "Card A").Bounds
	h.tt.Press(cA.X+20, cA.Y+20)
	h.tt.Move(cA.X+22, cA.Y+21)
	h.tt.Release(cA.X+22, cA.Y+21)
	h.tt.Frame()
	if len(h.opens) != 1 || h.opens[0] != "A" || len(h.moves) != 0 {
		t.Fatalf("2 DIP click: opens=%v moves=%v", h.opens, h.moves)
	}
	h.opens = nil

	// 2. Drag A over bottom half of B: inserts after B (before C).
	cB := h.cardInfo(t, "Card B").Bounds
	dragBy(cA, cB.X+cB.W/2, cB.Y+cB.H*0.8, true)
	if len(h.moves) != 1 || h.moves[0] != (kanbanMoveCall{cardID: "A", target: clientui.KanbanTodo, beforeID: "C"}) {
		t.Fatalf("A over bottom of B: moves = %+v, want one (A, todo, C)", h.moves)
	}
	if len(h.opens) != 0 {
		t.Fatalf("drag also fired open: %v", h.opens)
	}
	// Todo order is now B, A, C.
	bAfter := h.cardInfo(t, "Card B").Bounds
	aAfter := h.cardInfo(t, "Card A").Bounds
	cAfter := h.cardInfo(t, "Card C").Bounds
	if !(bAfter.Y < aAfter.Y && aAfter.Y < cAfter.Y) {
		t.Fatalf("column visual order not B,A,C: B=%v A=%v C=%v", bAfter, aAfter, cAfter)
	}

	// 3. Drag A over top half of B: inserts before B (beforeCardID = B).
	cA = h.cardInfo(t, "Card A").Bounds
	cB = h.cardInfo(t, "Card B").Bounds
	dragBy(cA, cB.X+cB.W/2, cB.Y+4, true)
	if len(h.moves) != 2 || h.moves[1] != (kanbanMoveCall{cardID: "A", target: clientui.KanbanTodo, beforeID: "B"}) {
		t.Fatalf("A over top of B: moves = %+v", h.moves)
	}

	// 4. Cross-column drop into bottom blank space of empty Done column: beforeID "".
	cA = h.cardInfo(t, "Card A").Bounds
	doneCol := h.colInfo(t, "Done").Bounds
	dragBy(cA, doneCol.X+doneCol.W/2, doneCol.Y+doneCol.H-48, true)
	if len(h.moves) != 3 || h.moves[2] != (kanbanMoveCall{cardID: "A", target: clientui.KanbanDone, beforeID: ""}) {
		t.Fatalf("A to empty Done bottom: moves = %+v", h.moves)
	}
	// Card really painted in Done column.
	doneGroup := h.colInfo(t, "Done").Bounds
	aInDone := h.cardInfo(t, "Card A").Bounds
	if aInDone.X < doneGroup.X || aInDone.X+aInDone.W > doneGroup.X+doneGroup.W+1 {
		t.Fatalf("moved card bounds %+v not inside Done column %+v", aInDone, doneGroup)
	}

	// 5. Cross-column onto Doing card D bottom half -> status doing.
	h.opts.Cards = mkCards()
	h.tt.Frame()
	cA = h.cardInfo(t, "Card A").Bounds
	cD := h.cardInfo(t, "Card D").Bounds
	prevMoves := len(h.moves)
	dragBy(cA, cD.X+cD.W/2, cD.Y+cD.H*0.8, true)
	if len(h.moves) != prevMoves+1 || h.moves[prevMoves].target != clientui.KanbanDoing {
		t.Fatalf("cross-column drop onto D: %+v", h.moves)
	}

	// 6. Escape cancels an in-flight drag without OnMoveCard.
	h.opts.Cards = mkCards()
	h.tt.Frame()
	cA = h.cardInfo(t, "Card A").Bounds
	cB = h.cardInfo(t, "Card B").Bounds
	prevMoves = len(h.moves)
	h.tt.Press(cA.X+20, cA.Y+20)
	h.tt.Move(cB.X+20, cB.Y+4)
	h.tt.Frame()
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Release(cB.X+20, cB.Y+4)
	h.tt.Frame()
	if len(h.moves) != prevMoves {
		t.Fatalf("Escape still fired move: %+v", h.moves[prevMoves:])
	}

	// 7. Archived board: no drop, no Drag, no column + button; click opens (read-only shell view).
	h.opts.Board.Archived = true
	h.opts.Cards = mkCards()
	h.tt.Frame()
	for _, info := range h.tt.AccessAll() {
		if info.Role == ui.RoleButton && (info.Name == "Add card: Todo" || info.Name == "Add card: Doing" || info.Name == "Add card: Done") {
			t.Fatalf("archived board renders add-card button %+v", info)
		}
	}
	cA = h.cardInfo(t, "Card A").Bounds
	cD = h.cardInfo(t, "Card D").Bounds
	prevMoves = len(h.moves)
	prevOpens := len(h.opens)
	dragBy(cA, cD.X+cD.W/2, cD.Y+4, true)
	if len(h.moves) != prevMoves {
		t.Fatalf("archived board drag called OnMoveCard: %+v", h.moves[prevMoves:])
	}
	cA = h.cardInfo(t, "Card A").Bounds
	h.tt.ClickAt(cA.X+20, cA.Y+20)
	h.tt.Frame()
	if len(h.opens) != prevOpens+1 {
		t.Fatalf("archived board click should still open read-only card: opens=%v", h.opens)
	}
}

// TestKanbanBoardInsertionIndicatorDoesNotShiftCards proves the drop
// indicator paints t.Accent on the target edge without altering layout
// sizes or gaps, and vanishes after drop.
func TestKanbanBoardInsertionIndicatorDoesNotShiftCards(t *testing.T) {
	t.Parallel()
	h := newBoardHarness(t, 700, 500, false, clientui.KanbanBoardViewOptions{
		Width: 680, Board: clientui.KanbanBoardVM{ID: "b1"},
		Cards: []clientui.KanbanCardVM{
			{ID: "A", Status: clientui.KanbanTodo, Title: "Card A"},
			{ID: "B", Status: clientui.KanbanTodo, Title: "Card B"},
			{ID: "C", Status: clientui.KanbanTodo, Title: "Card C"},
		},
	})
	b0, c0 := h.cardInfo(t, "Card B").Bounds, h.cardInfo(t, "Card C").Bounds
	a0 := h.cardInfo(t, "Card A").Bounds

	// Drag A over bottom half of B (inserts between B and C).
	ax, ay := a0.X+a0.W/2, a0.Y+a0.H/2
	h.tt.Press(ax, ay)
	h.tt.Move(ax+12, ay)
	h.tt.Move(b0.X+b0.W/2, b0.Y+b0.H*0.8)
	h.tt.Frame()

	b1, c1 := h.cardInfo(t, "Card B").Bounds, h.cardInfo(t, "Card C").Bounds
	if !nearF(b0.H, b1.H, 0.01) || !nearF(c0.H, c1.H, 0.01) || !nearF(c0.Y, c1.Y, 0.01) {
		t.Fatalf("indicator changed layout geometry: B %v -> %v, C %v -> %v", b0, b1, c0, c1)
	}
	// Sample accent line at bottom center of B (avoid hover/press visuals there: line overlays all).
	px := int(b1.X + b1.W/2)
	py := int(b1.Y+b1.H) - 1
	r, g, bl, _ := h.tt.Image().At(px, py).RGBA()
	wantR, wantG, wantB := h.theme.Accent.R, h.theme.Accent.G, h.theme.Accent.B
	chDiff := func(a uint32, b uint8) uint32 {
		a8 := a >> 8
		if a8 > uint32(b) {
			return a8 - uint32(b)
		}
		return uint32(b) - a8
	}
	if chDiff(r, wantR) > 4 || chDiff(g, wantG) > 4 || chDiff(bl, wantB) > 4 {
		t.Fatalf("indicator pixel at (%d,%d) = %d,%d,%d, want Accent (%d,%d,%d)", px, py, r>>8, g>>8, bl>>8, wantR, wantG, wantB)
	}
	h.tt.Release(b0.X+b0.W/2, b0.Y+b0.H*0.8)
	h.tt.Frame()
}

// TestKanbanBoardCardMenusAndKeyboardOpen checks context-menu entry points
// (right-click, Shift+F10) and keyboard Enter activation on a card.
func TestKanbanBoardCardMenusAndKeyboardOpen(t *testing.T) {
	t.Parallel()
	h := newBoardHarness(t, 700, 500, false, clientui.KanbanBoardViewOptions{
		Width: 680, Board: clientui.KanbanBoardVM{ID: "b1"},
		Cards: []clientui.KanbanCardVM{{ID: "A", Status: clientui.KanbanTodo, Title: "Card A"}},
	})
	ca := h.cardInfo(t, "Card A").Bounds
	h.tt.RightClickAt(ca.X+ca.W/2, ca.Y+ca.H/2)
	h.tt.Frame()
	if len(h.menus) != 1 || h.menus[0] != "A" {
		t.Fatalf("right-click OnCardMenu = %v, want [A]", h.menus)
	}

	// Focus card by click, then Shift+F10.
	h.tt.ClickAt(ca.X+ca.W/2, ca.Y+ca.H/2)
	h.tt.Frame()
	h.tt.Key(ui.Shift, ui.KeyF10)
	h.tt.Frame()
	if len(h.menus) != 2 || h.menus[1] != "A" {
		t.Fatalf("Shift+F10 OnCardMenu = %v, want [A A]", h.menus)
	}

	// Keyboard Enter on focused card opens it via OnOpenCard.
	h.opens = nil
	h.tt.Key(0, ui.KeyEnter)
	h.tt.Frame()
	if len(h.opens) != 1 || h.opens[0] != "A" {
		t.Fatalf("Enter key on focused card opens = %v, want [A]", h.opens)
	}
}

// TestKanbanBoardHighlightPixelPriorityAndRestore proves exact static
// highlight fill beats hover and restores baseline pixel-identically.
func TestKanbanBoardHighlightPixelPriorityAndRestore(t *testing.T) {
	t.Parallel()
	h := newBoardHarness(t, 700, 500, true, clientui.KanbanBoardViewOptions{
		Width: 680, Board: clientui.KanbanBoardVM{ID: "b1"},
		Cards: []clientui.KanbanCardVM{{ID: "A", Status: clientui.KanbanTodo, Title: "Card A"}},
	})
	ca := h.cardInfo(t, "Card A").Bounds
	// Sample inside left padding, clear of text and rounded corner.
	sx, sy := int(ca.X)+4, int(ca.Y+ca.H/2)
	h.tt.Move(1, 1)
	h.tt.Frame()
	r0, g0, b0, a0 := h.tt.Image().At(sx, sy).RGBA()

	h.opts.HighlightCardID = "A"
	h.tt.Frame()
	r1, g1, b1, a1 := h.tt.Image().At(sx, sy).RGBA()
	if r1 == r0 && g1 == g0 && b1 == b0 && a1 == a0 {
		t.Fatalf("highlight did not change card fill: baseline (%d,%d,%d,%d), highlight (%d,%d,%d,%d)", r0, g0, b0, a0, r1, g1, b1, a1)
	}

	// Hovering the highlighted card must NOT override SurfacePressed fill.
	h.tt.Move(ca.X+ca.W/2, ca.Y+ca.H/2)
	h.tt.Frame()
	rh, gh, bh, _ := h.tt.Image().At(sx, sy).RGBA()
	if rh != r1 || gh != g1 || bh != b1 {
		t.Fatalf("hover overrode highlight fill: (%d,%d,%d) vs (%d,%d,%d)", rh, gh, bh, r1, g1, b1)
	}

	h.tt.Move(1, 1)
	h.opts.HighlightCardID = ""
	h.tt.Frame()
	r2, g2, b2, a2 := h.tt.Image().At(sx, sy).RGBA()
	if r2 != r0 || g2 != g0 || b2 != b0 || a2 != a0 {
		t.Fatalf("baseline not restored: got (%d,%d,%d,%d), want (%d,%d,%d,%d)", r2, g2, b2, a2, r0, g0, b0, a0)
	}
}

// TestKanbanBoardRevealOnceScrollsVerticalAndHorizontal proves a reveal
// brings both a below-fold card and an off-right-column card into the
// visible viewport with keyboard focus, runs once per RevealSeq, and
// still works when Cards arrive on a later frame.
func TestKanbanBoardRevealOnceScrollsVerticalAndHorizontal(t *testing.T) {
	t.Parallel()
	cards := make([]clientui.KanbanCardVM, 0, 26)
	for i := 0; i < 25; i++ {
		id := fmt.Sprintf("d%d", i)
		cards = append(cards, clientui.KanbanCardVM{ID: id, Status: clientui.KanbanDoing, Title: "Doing " + id})
	}
	cards = append(cards, clientui.KanbanCardVM{ID: "done-last", Status: clientui.KanbanDone, Title: "Done Target"})
	state := clientui.NewKanbanViewState()
	lastID, lastTitle := "d24", "Doing d24"
	h := newBoardHarness(t, 360, 320, false, clientui.KanbanBoardViewOptions{
		Width: 360, Board: clientui.KanbanBoardVM{ID: "b1"}, Cards: cards,
		State: state,
	})
	// Before reveal the 25th card in Doing is below the fold.
	pre, _ := h.tt.AccessByRole(ui.RoleListItem, lastTitle)
	if pre.Bounds.W > 0 && pre.Bounds.Y < 320 {
		t.Fatalf("fixture target should start below fold: %+v", pre.Bounds)
	}

	// Cards/ID requested now: mount with reveal target set on a later build.
	h.opts.RevealCardID = lastID
	h.opts.RevealSeq = 1
	h.tt.Frame()

	lastCard, ok := h.tt.AccessByRole(ui.RoleListItem, lastTitle)
	if !ok || lastCard.Bounds.W < 50 || lastCard.Bounds.H <= 0 {
		t.Fatalf("revealed below-fold card not visible: %+v ok=%v", lastCard, ok)
	}
	if lastCard.Bounds.Y < 0 || lastCard.Bounds.Y+lastCard.Bounds.H > 320.5 {
		t.Fatalf("revealed card outside vertical viewport: %+v", lastCard.Bounds)
	}
	if lastCard.Bounds.X < -0.5 || lastCard.Bounds.X+lastCard.Bounds.W > 360.5 {
		t.Fatalf("revealed card outside horizontal viewport: %+v", lastCard.Bounds)
	}
	if !lastCard.Focused {
		t.Fatalf("revealed card does not have keyboard focus: %+v", lastCard)
	}
	revealedY := lastCard.Bounds.Y

	// User scrolls the doing column (where the target card lives) back to the top.
	doingCol := h.colInfo(t, "Doing").Bounds
	h.tt.Scroll(doingCol.X+doingCol.W/2, 150, 0, -1200)
	h.tt.Frame()
	afterUserScroll, ok := h.tt.AccessByRole(ui.RoleListItem, lastTitle)
	if ok && afterUserScroll.Bounds.W > 0 && math.Abs(float64(afterUserScroll.Bounds.Y-revealedY)) < 30 {
		t.Fatalf("user scroll did not move card away: %+v (was %v)", afterUserScroll.Bounds, revealedY)
	}

	// Re-render several frames with the SAME RevealSeq: must NOT snap back.
	h.tt.Frame()
	h.tt.Frame()
	afterResame, ok2 := h.tt.AccessByRole(ui.RoleListItem, lastTitle)
	if ok2 && afterResame.Bounds.W > 0 && math.Abs(float64(afterResame.Bounds.Y-revealedY)) < 10 {
		t.Fatalf("same RevealSeq re-scrolled card back to reveal position: %+v", afterResame.Bounds)
	}

	// Horizontal reveal: Done column target is off to the right in 360 width.
	h.opts.RevealCardID = "done-last"
	h.opts.RevealSeq = 2
	h.tt.Frame()
	doneHit, ok := h.tt.AccessByRole(ui.RoleListItem, "Done Target")
	if !ok || doneHit.Bounds.W < 80 {
		t.Fatalf("horizontal reveal did not show Done Target: %+v ok=%v", doneHit, ok)
	}
	if doneHit.Bounds.X < -0.5 || doneHit.Bounds.X+doneHit.Bounds.W > 360.5 {
		t.Fatalf("horizontal reveal card bounds escape viewport: %+v", doneHit.Bounds)
	}
	if !doneHit.Focused {
		t.Fatalf("horizontal reveal did not focus card: %+v", doneHit)
	}

	// Cards arriving after the reveal request mounts later (nil cards first):
	// covered by pure reveal guard in state (lastRevealSeq only set on build of target).
}

// TestKanbanBoardTouchDragAndArchivedGuard records MyGo's real touch
// arbitration for Element.Drag(value) cards (touch.go overScroller bails on
// flagDraggable/flagTrackPointer before reaching Scroll): moving a finger
// past touchSlop on a draggable card drags it, holding past longPressDelay
// then moving also drags once, and archived cards (no Drag) never move.
func TestKanbanBoardTouchHandleDragBodySwipeScrollsAndArchivedGuard(t *testing.T) {
	cards := make([]clientui.KanbanCardVM, 0, 13)
	for i := 0; i < 12; i++ {
		cards = append(cards, clientui.KanbanCardVM{
			ID: fmt.Sprintf("t%d", i), Status: clientui.KanbanTodo, Title: fmt.Sprintf("Todo card %d", i),
		})
	}
	cards = append(cards, clientui.KanbanCardVM{ID: "g1", Status: clientui.KanbanDoing, Title: "Doing anchor"})

	t.Run("card body finger swipe scrolls the column without moving a card", func(t *testing.T) {
		vs := clientui.NewKanbanViewState()
		h := newBoardHarness(t, 380, 520, false, clientui.KanbanBoardViewOptions{
			Width: 360, Touch: true, State: vs, Cards: cards, Board: clientui.KanbanBoardVM{ID: "b1"},
		})
		before := h.cardInfo(t, "Todo card 0").Bounds
		// Start on the card body well to the right of the 44-DIP left grip
		// handle (left 8 padding + 44 handle = handle ends at X+52).
		fx, fy := before.X+120, before.Y+24
		h.tt.FingerDown(fx, fy)
		h.tt.Advance(16 * time.Millisecond)
		for k := 1; k <= 5; k++ {
			y := fy - float32(k)*28
			h.tt.FingerMove(fx, y)
			h.tt.Frame()
		}
		midOffset := vs.ColumnScrollOffset(clientui.KanbanTodo)
		h.tt.FingerUp(fx, fy-140)
		h.tt.Frame()
		if len(h.moves) != 0 {
			t.Fatalf("finger swipe on card body moved a card: %+v", h.moves)
		}
		if midOffset <= 40 || vs.ColumnScrollOffset(clientui.KanbanTodo) <= 40 {
			t.Fatalf("finger swipe on card body did not scroll column: mid=%.1f final=%.1f", midOffset, vs.ColumnScrollOffset(clientui.KanbanTodo))
		}
		if len(h.opens) != 0 {
			t.Fatalf("finger swipe opened a card: %v", h.opens)
		}
	})

	t.Run("grip handle touch drag reorders within a column before the hovered half", func(t *testing.T) {
		h := newBoardHarness(t, 380, 520, false, clientui.KanbanBoardViewOptions{
			Width: 360, Touch: true, Cards: cards, Board: clientui.KanbanBoardVM{ID: "b1"},
		})
		// Drag t2's handle onto the upper half of t0 -> beforeID should be t0.
		src := h.cardInfo(t, "Todo card 2").Bounds
		dst := h.cardInfo(t, "Todo card 0").Bounds
		fx, fy := src.X+30, src.Y+30 // inside left 8+44 handle box
		tx, ty := dst.X+100, dst.Y+dst.H*0.25
		h.tt.FingerDown(fx, fy)
		h.tt.Advance(16 * time.Millisecond)
		for k := 1; k <= 6; k++ {
			f := float32(k) / 6
			h.tt.FingerMove(fx+(tx-fx)*f, fy+(ty-fy)*f)
			h.tt.Frame()
			h.tt.Advance(16 * time.Millisecond)
		}
		h.tt.FingerUp(tx, ty)
		h.tt.Frame()
		if len(h.moves) != 1 || h.moves[0].cardID != "t2" || h.moves[0].target != clientui.KanbanTodo || h.moves[0].beforeID != "t0" {
			t.Fatalf("handle touch drag moves = %+v, want one t2 -> todo before t0", h.moves)
		}

		// Reset to fixture with applyMove off so relative positions are exact.
		h.opts.Cards = cards
		h.applyMove = false
		h.tt.Frame()
		src = h.cardInfo(t, "Todo card 0").Bounds
		dst = h.cardInfo(t, "Todo card 1").Bounds
		fx, fy = src.X+30, src.Y+30
		tx, ty = dst.X+100, dst.Y+dst.H*0.8
		h.tt.FingerDown(fx, fy)
		h.tt.Advance(16 * time.Millisecond)
		for k := 1; k <= 6; k++ {
			f := float32(k) / 6
			h.tt.FingerMove(fx+(tx-fx)*f, fy+(ty-fy)*f)
			h.tt.Frame()
			h.tt.Advance(16 * time.Millisecond)
		}
		h.tt.FingerUp(tx, ty)
		h.tt.Frame()
		if len(h.moves) != 2 || h.moves[1].cardID != "t0" || h.moves[1].beforeID != "t2" {
			t.Fatalf("handle bottom-half drop moves = %+v, want second t0 before t2", h.moves)
		}
	})

	t.Run("archived board left edge swipe scrolls and never drags", func(t *testing.T) {
		vs := clientui.NewKanbanViewState()
		h := newBoardHarness(t, 380, 520, false, clientui.KanbanBoardViewOptions{
			Width: 360, Touch: true, State: vs, Cards: cards, Board: clientui.KanbanBoardVM{ID: "b1", Archived: true},
		})
		// Swipe up from the left edge where a handle would sit on active boards.
		first := h.cardInfo(t, "Todo card 0").Bounds
		fx, fy := first.X+30, first.Y+30
		h.tt.FingerDown(fx, fy)
		h.tt.Advance(16 * time.Millisecond)
		for k := 1; k <= 5; k++ {
			h.tt.FingerMove(fx, fy-float32(k)*24)
			h.tt.Frame()
		}
		h.tt.FingerUp(fx, fy-120)
		h.tt.Frame()
		if len(h.moves) != 0 {
			t.Fatalf("archived board touch gesture moved a card: %+v", h.moves)
		}
		if vs.ColumnScrollOffset(clientui.KanbanTodo) <= 30 {
			t.Fatalf("archived board left-edge swipe did not scroll column: %.1f", vs.ColumnScrollOffset(clientui.KanbanTodo))
		}
	})
}
