package mobileui

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// Invariant (spec §7.1 / §11): a board that was auto-selected by the initial
// list (explicitBoard=false) must stay open and turn read-only when another
// client archives it while Show archived is off — not be silently replaced
// by the next board in the filtered list.
func TestMobileKanbanAutoSelectedBoardStaysOpenWhenArchivedExternally(t *testing.T) {
	h, fx := newKanbanMobileHarness(t, []string{"kanban"})
	firstID := fx.addBoard("Auto selected first board", false)
	fx.addCard(firstID, "todo", "Auto board card", "")
	secondID := fx.addBoard("Second board", false)
	fx.addCard(secondID, "todo", "Other board card", "")

	openKanbanMobileTab(t, h)
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		st := h.m.kanbanByWS[wireWorkspace]
		return st != nil && st.selectedBoardID == firstID && st.board != nil &&
			string(st.board.ID) == firstID && !st.detailGate.InFlight && !st.boardsLoading
	}, "first board auto-selected and loaded")

	h.m.mu.Lock()
	st := h.m.kanbanByWS[wireWorkspace]
	wasExplicit := st.explicitBoard
	h.m.mu.Unlock()
	if wasExplicit {
		t.Fatal("initial auto-selected board should have explicitBoard=false for this regression test")
	}

	// Externally archive the auto-selected board; list filter excludes it now.
	fx.mu.Lock()
	b := fx.boards[firstID]
	b.Archived = true
	b.ArchivedAt = time.Now().UnixMilli()
	b.Revision++
	fx.mu.Unlock()

	env := fmt.Sprintf(`{"id":"evt_kanban_archive_%d","created":11,"type":"kanban.changed","data":{"boardID":%q},"workspaceID":%q}`,
		time.Now().UnixNano(), firstID, wireWorkspace)
	h.fake.publish(env)

	awaitApproval(t, h, func(tt *ui.Tester) bool {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		st := h.m.kanbanByWS[wireWorkspace]
		return st != nil && st.board != nil && st.board.ArchivedAt.Set &&
			st.detailLoadedFor == firstID && !st.detailLoading
	}, "open board detail refreshed to archived state")

	h.m.mu.Lock()
	st = h.m.kanbanByWS[wireWorkspace]
	gotSelected := st.selectedBoardID
	showArchived := st.showArchived
	h.m.mu.Unlock()
	if gotSelected != firstID {
		t.Fatalf("auto-selected board was swapped when externally archived: selected=%s want %s (second board %s)", gotSelected, firstID, secondID)
	}
	if showArchived {
		t.Fatal("external archive changed includeArchived filter state")
	}
	if !h.tt.HasText("Archived") {
		t.Fatal("archived badge missing on externally archived open board")
	}
}

// Invariant (KANBAN-08 draft/conflict matrix on mobile): board rename 409
// disables Save and preserves user draft; Load latest loads canonical name +
// fresh baseRevision and a subsequent Save succeeds (no 409 dead loop).
func TestMobileKanbanRenameConflictLoadLatestThenSaveSucceeds(t *testing.T) {
	h, fx := newKanbanMobileHarness(t, []string{"kanban"})
	bid := fx.addBoard("Mobile original board", false)
	fx.addCard(bid, "todo", "Some card", "")
	openKanbanMobileTab(t, h)
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		st := h.m.kanbanByWS[wireWorkspace]
		return st != nil && st.selectedBoardID == bid && st.board != nil && !st.detailGate.InFlight
	}, "mobile board loaded")

	clickMobileRole(t, h.tt, ui.RoleButton, "Board actions")
	chooseMobileMenuItem(t, h.tt, "Rename board")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		in, ok := tt.AccessByRole(ui.RoleTextField, "Name")
		return ok && in.Value == "Mobile original board"
	}, "rename form prefilled with original name")

	replaceMobileTextField(t, h.tt, "Name", "Mobile user draft name")
	// External rename on fixture bumps server revision so PATCH CAS fails.
	fx.mu.Lock()
	fb := fx.boards[bid]
	fb.Name = "Mobile external name"
	fb.Revision++
	fx.mu.Unlock()

	clickMobileRole(t, h.tt, ui.RoleButton, "Save")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		st := h.m.kanbanByWS[wireWorkspace]
		return st != nil && st.boardFormDraft != nil && st.boardFormDraft.Conflict && !st.boardFormDraft.Busy
	}, "board rename conflict state set on draft")

	h.m.mu.Lock()
	draftName := h.m.kanbanByWS[wireWorkspace].boardFormDraft.Name
	h.m.mu.Unlock()
	if draftName != "Mobile user draft name" {
		t.Fatalf("rename conflict overwrote user draft: %q", draftName)
	}
	saveInfo, ok := h.tt.AccessByRole(ui.RoleButton, "Save")
	if !ok || !saveInfo.Disabled {
		t.Fatalf("Save must be disabled during rename conflict on mobile: %+v", saveInfo)
	}
	if _, ok := h.tt.AccessByRole(ui.RoleButton, "Load latest"); !ok {
		t.Fatal("Load latest button missing in mobile rename conflict")
	}

	clickMobileRole(t, h.tt, ui.RoleButton, "Load latest")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		st := h.m.kanbanByWS[wireWorkspace]
		return st != nil && st.boardFormDraft != nil && !st.boardFormDraft.Conflict
	}, "Load latest clears mobile board conflict")

	h.m.mu.Lock()
	loadedName := h.m.kanbanByWS[wireWorkspace].boardFormDraft.Name
	baseRev := h.m.kanbanByWS[wireWorkspace].boardFormBaseRevision
	h.m.mu.Unlock()
	fx.mu.Lock()
	freshRev := fx.boards[bid].Revision
	fx.mu.Unlock()
	if loadedName != "Mobile external name" || baseRev != freshRev {
		t.Fatalf("Load latest loaded name=%q baseRev=%d, want name %q rev %d", loadedName, baseRev, "Mobile external name", freshRev)
	}

	replaceMobileTextField(t, h.tt, "Name", "Mobile saved after load latest")
	clickMobileRole(t, h.tt, ui.RoleButton, "Save")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		fx.mu.Lock()
		name := fx.boards[bid].Name
		fx.mu.Unlock()
		h.m.mu.Lock()
		mode := h.m.kanbanByWS[wireWorkspace].mode
		h.m.mu.Unlock()
		return mode == mobileKanbanModeBoard && name == "Mobile saved after load latest"
	}, "mobile rename Save succeeds after Load latest")
}
