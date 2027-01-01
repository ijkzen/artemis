package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

func desktopKanbanCardOrder(st *desktopKanbanState) string {
	ids := make([]string, 0, len(st.cards))
	for _, c := range st.cards {
		ids = append(ids, string(c.ID)+":"+string(c.Status))
	}
	return strings.Join(ids, "|")
}

// Invariant (spec §6.3): a failed optimistic /move restores the last
// server-confirmed snapshot IMMEDIATELY, so even when the forced detail
// refetch also fails offline, the unconfirmed position is never left on screen.
func TestKanbanMoveFailureRestoresSnapshotEvenWhenRefetchFails(t *testing.T) {
	h := newKanbanDesktopHarness(t, []string{"kanban"})
	b := h.fx.AddBoard(h.ws, "Snapshot rollback board", false)
	c1 := h.fx.AddCard(b.ID, "todo", "Snap card one", "")
	h.fx.AddCard(b.ID, "todo", "Snap card two", "")

	openKanbanPaneOnBoard(t, h, b.ID)

	h.d.mu.Lock()
	st := h.d.kanbanByWS[h.ws]
	if st == nil || len(st.cards) != 2 || st.confirmedCardsBoardID != b.ID {
		h.d.mu.Unlock()
		t.Fatalf("expected loaded board snapshot: %+v", st)
	}
	beforeOrder := desktopKanbanCardOrder(st)
	h.d.mu.Unlock()

	// Park the /move response so we can observe optimistic state before the
	// failure lands; next /move fails 409 AND follow-up refetch fails 500.
	gate := make(chan struct{})
	h.fx.mu.Lock()
	h.fx.failNextMove = "kanban_order_conflict"
	h.fx.failBoardDetailStatus = 500
	h.fx.moveGate = gate
	h.fx.mu.Unlock()

	server, _, ok := h.d.activeServer()
	if !ok || server == nil {
		t.Fatal("active server missing")
	}
	// Move c1 to end of todo (changes order optimistically first).
	h.d.commitKanbanMove(server, h.ws, b.ID, string(c1.ID), clientui.KanbanDoing, "")
	awaitKanban(t, h.tt, func() bool { return h.fx.moveArrivalCount() >= 1 }, "move arrived at parked gate")

	h.d.mu.Lock()
	optimisticOrder := desktopKanbanCardOrder(h.d.kanbanByWS[h.ws])
	h.d.mu.Unlock()
	if optimisticOrder == beforeOrder {
		t.Fatal("expected optimistic order change while move response parked")
	}
	releaseDesktopMoveGate(h.fx, gate)

	awaitKanban(t, h.tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		st := h.d.kanbanByWS[h.ws]
		return st != nil && !st.moveWorker && len(st.moveQueue) == 0 &&
			st.detailErr != "" && !st.detailGate.InFlight
	}, "failed move refetch settled with detail error")

	h.d.mu.Lock()
	finalOrder := desktopKanbanCardOrder(h.d.kanbanByWS[h.ws])
	h.d.mu.Unlock()
	if finalOrder != beforeOrder {
		t.Fatalf("cards not restored from confirmed snapshot when refetch failed: got %s want %s", finalOrder, beforeOrder)
	}
}

// Invariant (cross-board queue safety): switching selected board while a
// move is parked on the wire does not send the second board's move with board
// A's cardsRevision, nor merge board A's card into board B's visible slice.
func TestKanbanMoveQueueRoutesEachOpToItsOwnBoardAndRevision(t *testing.T) {
	h := newKanbanDesktopHarness(t, []string{"kanban"})
	bA := h.fx.AddBoard(h.ws, "Board A moves", false)
	cardA := h.fx.AddCard(bA.ID, "todo", "Card A to move", "")
	bB := h.fx.AddBoard(h.ws, "Board B moves", false)
	cardB1 := h.fx.AddCard(bB.ID, "todo", "B first", "")
	h.fx.AddCard(bB.ID, "todo", "B second", "")
	bBMeta, _ := h.fx.boardByID(bB.ID)
	bAMeta, _ := h.fx.boardByID(bA.ID)
	if bAMeta.CardsRevision == bBMeta.CardsRevision {
		t.Fatalf("fixture boards should have distinct cardsRevisions for a distinguishing test: %d vs %d", bAMeta.CardsRevision, bBMeta.CardsRevision)
	}

	openKanbanPaneOnBoard(t, h, bA.ID)
	gate := make(chan struct{})
	h.fx.setMoveGate(gate)

	server, _, ok := h.d.activeServer()
	if !ok || server == nil {
		t.Fatal("active server missing")
	}
	h.d.commitKanbanMove(server, h.ws, bA.ID, string(cardA.ID), clientui.KanbanDoing, "")
	awaitKanban(t, h.tt, func() bool { return h.fx.moveArrivalCount() >= 1 }, "first move arrived and parked on gate")

	// Switch selected board to B while A's /move is still parked on gate.
	dSelectBoard(h.d, h.ws, bB.ID)
	openKanbanPaneOnBoard(t, h, bB.ID)
	h.d.commitKanbanMove(server, h.ws, bB.ID, string(cardB1.ID), clientui.KanbanDoing, "")

	releaseDesktopMoveGate(h.fx, gate)
	awaitKanban(t, h.tt, func() bool {
		cardBMoved, _ := h.fx.cardByID(bB.ID, cardB1.ID)
		h.d.mu.Lock()
		st := h.d.kanbanByWS[h.ws]
		done := st != nil && !st.moveWorker && len(st.moveQueue) == 0 && cardBMoved.Status == "doing"
		h.d.mu.Unlock()
		return done
	}, "both serial moves completed after gate release")

	revs := h.fx.moveBaseRevisionList()
	if len(revs) < 2 {
		t.Fatalf("expected two recorded move baseRevisions, got %v", revs)
	}
	if revs[1] != bBMeta.CardsRevision {
		t.Fatalf("second move sent baseCardsRevision %d, want board B's %d (not board A's %d)", revs[1], bBMeta.CardsRevision, bAMeta.CardsRevision)
	}

	// Visible cards slice for board B must not contain board A's card.
	h.d.mu.Lock()
	defer h.d.mu.Unlock()
	cur := h.d.kanbanByWS[h.ws]
	if cur == nil {
		t.Fatal("kanban state missing")
	}
	for _, c := range cur.cards {
		if string(c.ID) == string(cardA.ID) {
			t.Fatal("board A's moved card leaked into board B's visible cards after board A move response")
		}
	}
}

// Invariant (KANBAN-08 draft/conflict matrix): board rename 409 never
// silently overwrites the other client's rename on next Save — it disables
// Save, preserves the user's draft, and Load latest reloads canonical name +
// fresh baseRevision so a subsequent Save succeeds.
func TestKanbanRenameConflictRequiresLoadLatestBeforeRetrySucceeds(t *testing.T) {
	h := newKanbanDesktopHarness(t, []string{"kanban"})
	b := h.fx.AddBoard(h.ws, "Original rename board", false)
	openKanbanPaneOnBoard(t, h, b.ID)

	clickAccessNamed(t, h.tt, ui.RoleMenuButton, "Board actions")
	chooseOpenMenu(t, h.tt, "Rename board")
	awaitKanban(t, h.tt, func() bool {
		in, ok := h.tt.AccessByRole(ui.RoleTextField, "Name")
		return ok && in.Value == "Original rename board"
	}, "rename dialog prefilled with current name")

	fillFocusedOrLabelledText(t, h.tt, "Name", "User conflict draft", true)
	h.fx.renameBoardExternally(b.ID, "Other client rename")
	clickAccessNamed(t, h.tt, ui.RoleButton, "Save")

	awaitKanban(t, h.tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		st := h.d.kanbanByWS[h.ws]
		return st != nil && st.boardFormDraft != nil && st.boardFormDraft.Conflict
	}, "rename conflict flagged on draft")

	h.d.mu.Lock()
	draftName := h.d.kanbanByWS[h.ws].boardFormDraft.Name
	h.d.mu.Unlock()
	if draftName != "User conflict draft" {
		t.Fatalf("user draft text overwritten on conflict: %q", draftName)
	}
	saveInfo, ok := h.tt.AccessByRole(ui.RoleButton, "Save")
	if !ok || !saveInfo.Disabled {
		t.Fatalf("Save must be disabled during board conflict: %+v", saveInfo)
	}

	clickAccessNamed(t, h.tt, ui.RoleButton, "Load latest")
	awaitKanban(t, h.tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		st := h.d.kanbanByWS[h.ws]
		return st != nil && st.boardFormDraft != nil && !st.boardFormDraft.Conflict
	}, "Load latest clears board form conflict")

	h.d.mu.Lock()
	draftAfterLoad := h.d.kanbanByWS[h.ws].boardFormDraft.Name
	baseRev := h.d.kanbanByWS[h.ws].boardFormBaseRevision
	h.d.mu.Unlock()
	bLatest, _ := h.fx.boardByID(b.ID)
	if draftAfterLoad != "Other client rename" || baseRev != bLatest.Revision {
		t.Fatalf("Load latest got name=%q baseRev=%d, want canonical %q rev %d", draftAfterLoad, baseRev, bLatest.Name, bLatest.Revision)
	}

	fillFocusedOrLabelledText(t, h.tt, "Name", "Saved after load latest", true)
	clickAccessNamed(t, h.tt, ui.RoleButton, "Save")
	awaitKanban(t, h.tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		st := h.d.kanbanByWS[h.ws]
		bNow, _ := h.fx.boardByID(b.ID)
		return st != nil && !st.boardFormOpen && bNow.Name == "Saved after load latest"
	}, "Save after Load latest succeeds with fresh baseRevision")
}

// Invariant (§7.2): Esc closes search on first press and returns keyboard
// focus to the toolbar Search cards button.
func TestKanbanSearchEscapeRestoresFocusToToolbarSearchButton(t *testing.T) {
	h := newKanbanDesktopHarness(t, []string{"kanban"})
	b := h.fx.AddBoard(h.ws, "Search focus board", false)
	openKanbanPaneOnBoard(t, h, b.ID)

	clickAccessNamed(t, h.tt, ui.RoleButton, "Search cards")
	awaitKanban(t, h.tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		return h.d.kanbanByWS[h.ws].searchOpen
	}, "search dialog opened")
	fillFocusedOrLabelledText(t, h.tt, "Search cards", "query", true)
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()

	awaitKanban(t, h.tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		return !h.d.kanbanByWS[h.ws].searchOpen
	}, "Escape closes search")
	awaitKanban(t, h.tt, func() bool {
		b, ok := h.tt.AccessByRole(ui.RoleButton, "Search cards")
		return ok && b.Focused
	}, "toolbar Search cards button regains focus after Escape close")
}

func releaseDesktopMoveGate(fx *kanbanFixture, gate chan struct{}) {
	fx.mu.Lock()
	if fx.moveGate == gate {
		fx.moveGate = nil
	}
	fx.mu.Unlock()
	close(gate)
}

// Invariant (§11 search state matrix): typing a new query during the 200ms
// debounce keeps previous results on screen and never flashes "No matching
// cards"; after debounce + new server response settles with 0 hits, the
// empty result line appears.
func TestKanbanSearchDebounceKeepsOldResultsWithoutNoResultsFlash(t *testing.T) {
	h := newKanbanDesktopHarness(t, []string{"kanban"})
	b := h.fx.AddBoard(h.ws, "Search debounce board", false)
	h.fx.AddCard(b.ID, "todo", "Alpha card", "has notes")
	openKanbanPaneOnBoard(t, h, b.ID)

	clickAccessNamed(t, h.tt, ui.RoleButton, "Search cards")
	awaitKanban(t, h.tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		return h.d.kanbanByWS[h.ws].searchOpen
	}, "search dialog open")

	fillFocusedOrLabelledText(t, h.tt, "Search cards", "alpha", true)
	h.tt.Advance(clientui.KanbanHighlightWindow) // advance past 200ms debounce; highlight unused here
	h.tt.Frame()
	awaitKanban(t, h.tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		st := h.d.kanbanByWS[h.ws]
		return !st.searchInFlight && !st.searchDirty && len(st.searchItems) >= 1
	}, "initial search returned matching items")

	// Change query to something with zero matches; before 200ms debounce ends,
	// old results must still be present and No matching cards must not show.
	fillFocusedOrLabelledText(t, h.tt, "Search cards", "zzz-no-such-card", true)
	h.tt.Advance(50 * time.Millisecond)
	h.tt.Frame()

	h.d.mu.Lock()
	st := h.d.kanbanByWS[h.ws]
	itemsDuringDebounce := len(st.searchItems)
	h.d.mu.Unlock()
	if itemsDuringDebounce == 0 {
		t.Fatal("old search results were cleared during debounce")
	}
	if ttHasTextExact(h.tt, "No matching cards") {
		t.Fatal("No matching cards flashed during debounce")
	}

	// Past debounce, new query runs and settles to 0 hits -> No matching cards appears.
	h.tt.Advance(400 * time.Millisecond)
	h.tt.Frame()
	awaitKanban(t, h.tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		st := h.d.kanbanByWS[h.ws]
		return !st.searchInFlight && !st.searchDirty && len(st.searchItems) == 0 && ttHasTextExact(h.tt, "No matching cards")
	}, "No matching cards rendered after settled empty search response")
}

func ttHasTextExact(tt *ui.Tester, want string) bool {
	for _, s := range tt.Texts() {
		if s == want {
			return true
		}
	}
	return false
}
