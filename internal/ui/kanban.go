package ui

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// Desktop shell controller and views for project Kanban boards. All network
// work runs on background goroutines and reports through d.onMain; all form
// drafts live apart from canonical board/card projections so silent refetches
// never overwrite what the user is typing.

const (
	kanbanSearchDebounce   = 200 * time.Millisecond
	kanbanRequestTimeout   = 15 * time.Second
	kanbanPageSize         = 50
	kanbanDialogWidth      = 480
	kanbanConfirmCardLimit = 200
)

type kanbanMoveOp struct {
	boardID      string
	cardID       string
	status       clientui.KanbanStatus
	beforeCardID string
}

// desktopKanbanState is one workspace's in-memory Kanban state. Map access
// and cross-goroutine fields are guarded by d.mu; fields bound directly to
// shared form/search widgets are mutated on the UI thread (or inside d.onMain,
// which is serialized with the view), never on worker goroutines.
type desktopKanbanState struct {
	serverID string

	showArchived        bool
	appliedShowArchived bool
	selectorOpen        bool
	actionsOpen         bool

	boards            []clientcore.KanbanBoard
	boardsCursor      string
	boardsLoading     bool
	boardsLoadingMore bool
	boardsErr         string
	listGate          clientcore.FetchGate

	selectedBoardID string // also the workspace's remembered last board
	explicitBoard   bool
	detailBoardKey  string
	board           *clientcore.KanbanBoard
	cards           []clientcore.KanbanCard
	detailErr       string
	detailGate      clientcore.FetchGate
	knownCardsRev   int64

	cardsRevByBoard       map[string]int64
	confirmedCards        []clientcore.KanbanCard
	confirmedCardsBoardID string
	focusToolbarSearch    bool

	viewState    *clientui.KanbanViewState
	revealCardID string
	revealSeq    uint64
	jumpSeq      uint64
	hlBoardID    string
	hlCardID     string
	hlStartSeq   uint64
	hlAt         time.Time
	hlReady      bool

	moveQueue  []kanbanMoveOp // [0] is in flight while moveWorker is true
	moveWorker bool

	boardFormOpen         bool
	boardFormDraft        *clientui.KanbanBoardFormDraft
	boardFormTargetID     string
	boardFormBaseRevision int64
	boardFormConflictRev  int64
	boardFormConflictName string
	boardFormWorkspaceID  string

	cardFormOpen         bool
	cardFormDraft        *clientui.KanbanCardFormDraft
	cardFormBaseRevision int64
	cardFormBoardID      string
	cardFormCardID       string
	cardFormWorkspaceID  string

	cardMenuOpen        bool
	cardMenuCard        clientui.KanbanCardVM
	cardMenuBoardID     string
	cardMenuWorkspaceID string

	confirmKind             string // "" / "board" / "card"
	confirmBoardID          string
	confirmCardID           string
	confirmTitle            string
	confirmBaseRevision     int64
	confirmBusy             bool
	confirmReturnToCardForm bool
	confirmWorkspaceID      string

	modalWorkspaceID string
	modalServerID    string

	searchOpen             bool
	searchQuery            string
	searchLastQuery        string
	searchLastShowArchived bool
	searchGen              uint64
	searchCancel           context.CancelFunc
	searchInFlight         bool
	searchLoadingMore      bool
	searchItems            []clientui.KanbanSearchHitVM
	searchCursor           string
	searchHasMore          bool
	searchErr              string
	searchSelected         int
	searchDirtyAt          time.Time
	searchDirty            bool
	searchWorkspaceID      string
	searchFocus            bool
}

type kanbanListFetch struct {
	wsID            string
	serverID        string
	includeArchived bool
	cursor          string
	limit           int
	appendPage      bool
	tok             clientcore.FetchToken
}

type kanbanDetailFetch struct {
	wsID     string
	serverID string
	boardID  string
	tok      clientcore.FetchToken
}

func kanbanBoardVM(b clientcore.KanbanBoard) clientui.KanbanBoardVM {
	return clientui.KanbanBoardVM{
		ID:            string(b.ID),
		Name:          b.Name,
		Archived:      b.ArchivedAt.Set,
		ArchivedAt:    b.ArchivedAt.Or(0),
		Revision:      b.Revision,
		CardsRevision: b.CardsRevision,
	}
}

func kanbanCardVM(c clientcore.KanbanCard) clientui.KanbanCardVM {
	return clientui.KanbanCardVM{
		ID:       string(c.ID),
		Status:   clientui.KanbanStatus(c.Status),
		Title:    c.Title,
		Notes:    c.Notes,
		Position: c.Position,
		Revision: c.Revision,
	}
}

func kanbanCardVMs(cards []clientcore.KanbanCard) []clientui.KanbanCardVM {
	out := make([]clientui.KanbanCardVM, 0, len(cards))
	for _, c := range cards {
		out = append(out, kanbanCardVM(c))
	}
	return out
}

func kanbanStatusRank(s clientcore.KanbanCardStatus) int {
	switch s {
	case clientcore.KanbanCardStatusTodo:
		return 0
	case clientcore.KanbanCardStatusDoing:
		return 1
	case clientcore.KanbanCardStatusDone:
		return 2
	default:
		return 3
	}
}

// kanbanCardsFromVMs reorders and re-statuses the canonical records by vms.
func kanbanCardsFromVMs(base []clientcore.KanbanCard, vms []clientui.KanbanCardVM) []clientcore.KanbanCard {
	byID := make(map[string]clientcore.KanbanCard, len(base))
	for _, c := range base {
		byID[string(c.ID)] = c
	}
	out := make([]clientcore.KanbanCard, 0, len(vms))
	for _, vm := range vms {
		c, ok := byID[vm.ID]
		if !ok {
			continue
		}
		c.Status = clientcore.KanbanCardStatus(vm.Status)
		out = append(out, c)
	}
	return out
}

// kanbanMergeServerCards applies outstanding optimistic move ops in order on
// top of the server snapshot so an SSE-triggered refetch mid-move never snaps
// a card back to its pre-drag column or index.
func kanbanMergeServerCards(serverCards []clientcore.KanbanCard, pending []kanbanMoveOp) []clientcore.KanbanCard {
	canonical := append([]clientcore.KanbanCard(nil), serverCards...)
	sort.Slice(canonical, func(i, j int) bool {
		ri, rj := kanbanStatusRank(canonical[i].Status), kanbanStatusRank(canonical[j].Status)
		if ri != rj {
			return ri < rj
		}
		if canonical[i].Position != canonical[j].Position {
			return canonical[i].Position < canonical[j].Position
		}
		return string(canonical[i].ID) < string(canonical[j].ID)
	})
	vms := kanbanCardVMs(canonical)
	for _, op := range pending {
		if next, changed := clientui.MoveKanbanCardInList(vms, op.cardID, op.status, op.beforeCardID); changed {
			vms = next
		}
	}
	return kanbanCardsFromVMs(canonical, vms)
}

func kanbanCardsContain(cards []clientcore.KanbanCard, cardID string) bool {
	for _, c := range cards {
		if string(c.ID) == cardID {
			return true
		}
	}
	return false
}

func kanbanFindCard(cards []clientcore.KanbanCard, cardID string) *clientcore.KanbanCard {
	for i := range cards {
		if string(cards[i].ID) == cardID {
			c := cards[i]
			return &c
		}
	}
	return nil
}

func kanbanReplaceCard(cards []clientcore.KanbanCard, card clientcore.KanbanCard) []clientcore.KanbanCard {
	out := append([]clientcore.KanbanCard(nil), cards...)
	for i := range out {
		if string(out[i].ID) == string(card.ID) {
			out[i] = card
			return out
		}
	}
	return append(out, card)
}

func kanbanRemoveCard(cards []clientcore.KanbanCard, cardID string) []clientcore.KanbanCard {
	out := make([]clientcore.KanbanCard, 0, len(cards))
	for _, c := range cards {
		if string(c.ID) != cardID {
			out = append(out, c)
		}
	}
	return out
}

func kanbanMergeBoardInList(list []clientcore.KanbanBoard, b clientcore.KanbanBoard, includeArchived bool) []clientcore.KanbanBoard {
	if b.ArchivedAt.Set && !includeArchived {
		out := make([]clientcore.KanbanBoard, 0, len(list))
		for _, item := range list {
			if string(item.ID) != string(b.ID) {
				out = append(out, item)
			}
		}
		return out
	}
	out := append([]clientcore.KanbanBoard(nil), list...)
	for i := range out {
		if string(out[i].ID) == string(b.ID) {
			out[i] = b
			return out
		}
	}
	return append(out, b)
}

func (d *Desktop) kanbanStateLocked(wsID string) *desktopKanbanState {
	if d.kanbanByWS == nil {
		d.kanbanByWS = map[string]*desktopKanbanState{}
	}
	st := d.kanbanByWS[wsID]
	if st == nil {
		st = &desktopKanbanState{
			viewState:      clientui.NewKanbanViewState(),
			searchSelected: -1,
		}
		d.kanbanByWS[wsID] = st
	}
	if st.viewState == nil {
		st.viewState = clientui.NewKanbanViewState()
	}
	return st
}

func (d *Desktop) closeKanbanDialogsLocked(st *desktopKanbanState) {
	if st.searchCancel != nil {
		st.searchCancel()
		st.searchCancel = nil
	}
	st.searchOpen = false
	st.searchInFlight = false
	st.searchGen++
	st.boardFormOpen = false
	st.cardFormOpen = false
	st.cardMenuOpen = false
	st.confirmKind = ""
	st.confirmBusy = false
	st.confirmReturnToCardForm = false
}

func (d *Desktop) claimKanbanDialogLocked(st *desktopKanbanState, wsID string) {
	d.kanbanModalWS = wsID
	st.modalWorkspaceID = wsID
	st.modalServerID = st.serverID
}

func (d *Desktop) clearKanbanHighlightLocked(st *desktopKanbanState) {
	st.hlBoardID = ""
	st.hlCardID = ""
	st.hlStartSeq = 0
	st.hlReady = false
	st.revealCardID = ""
}

// kanbanPaneView renders the active workspace's Kanban side-pane tab. It is
// only mounted while the pane is open on the kanban tab, which is also the
// fetch activity gate (IA-08 / ADR-0026: never fetch in the background for a
// hidden pane or an unsupported/loose workspace).
func (d *Desktop) kanbanPaneView(c *ui.Context, width float32) {
	server, serverID, ok := d.activeServer()
	wsID := d.paneWorkspaceID()
	now := c.Now()
	if !ok || server == nil || !server.SupportsKanban() || wsID == "" ||
		clientcore.IsLooseWorkspace(clientcore.ParseID(wsID)) {
		ui.Column(c.Key("kanban-unsupported")).Grow(1).FillWidth().MinHeight(0)
		return
	}

	stamp := int64(server.KanbanStamp())
	var listReq *kanbanListFetch
	var detailReq *kanbanDetailFetch
	var hlAfter time.Duration

	d.mu.Lock()
	st := d.kanbanStateLocked(wsID)
	if st.serverID != serverID {
		if st.serverID != "" {
			d.closeKanbanDialogsLocked(st)
		}
		st.serverID = serverID
		st.boards = nil
		st.boardsCursor = ""
		st.boardsErr = ""
		st.listGate = st.listGate.Reset()
		st.selectedBoardID = ""
		st.explicitBoard = false
		st.detailBoardKey = ""
		st.board = nil
		st.cards = nil
		st.detailErr = ""
		st.detailGate = st.detailGate.Reset()
		st.knownCardsRev = 0
		st.moveQueue = nil
		st.moveWorker = false
		d.clearKanbanHighlightLocked(st)
		st.jumpSeq++
	}
	// Both the toolbar icon toggle and the search dialog's Switch row mutate
	// showArchived directly; syncing against appliedShowArchived catches both
	// without double-flipping on the toolbar callback.
	if st.showArchived != st.appliedShowArchived {
		st.appliedShowArchived = st.showArchived
		st.listGate = st.listGate.Reset()
		st.boardsErr = ""
	}
	if gate, tok, start := st.listGate.Begin(stamp); start {
		st.listGate = gate
		limit := kanbanPageSize
		if len(st.boards) > 0 {
			limit = len(st.boards)
			if limit < kanbanPageSize {
				limit = kanbanPageSize
			}
			if limit > kanbanConfirmCardLimit {
				limit = kanbanConfirmCardLimit
			}
		}
		st.boardsLoading = len(st.boards) == 0
		listReq = &kanbanListFetch{
			wsID: wsID, serverID: serverID, includeArchived: st.showArchived,
			limit: limit, tok: tok,
		}
	}
	if st.selectedBoardID != st.detailBoardKey {
		st.detailBoardKey = st.selectedBoardID
		st.detailGate = st.detailGate.Reset()
		st.detailErr = ""
	}
	if st.selectedBoardID != "" {
		if gate, tok, start := st.detailGate.Begin(stamp); start {
			st.detailGate = gate
			detailReq = &kanbanDetailFetch{
				wsID: wsID, serverID: serverID, boardID: st.selectedBoardID, tok: tok,
			}
		}
	}

	// Render snapshots (values only, safe after unlock).
	boardOpts := make([]clientui.KanbanBoardOption, 0, len(st.boards))
	var selectedName string
	selectedArchived := false
	for _, b := range st.boards {
		if string(b.ID) == st.selectedBoardID {
			selectedName = b.Name
			selectedArchived = b.ArchivedAt.Set
		}
		if b.ArchivedAt.Set && !st.showArchived {
			continue
		}
		boardOpts = append(boardOpts, clientui.KanbanBoardOption{
			ID: string(b.ID), Name: b.Name, Archived: b.ArchivedAt.Set,
		})
	}
	selectedID := st.selectedBoardID
	boardCount := len(st.boards)
	showArchivedVal := st.showArchived
	var viewBoard clientui.KanbanBoardVM
	var cardsVM []clientui.KanbanCardVM
	if selectedID != "" {
		if st.board != nil && string(st.board.ID) == selectedID {
			viewBoard = kanbanBoardVM(*st.board)
			cardsVM = kanbanCardVMs(st.cards)
		} else {
			viewBoard = clientui.KanbanBoardVM{
				ID: selectedID, Name: selectedName, Archived: selectedArchived,
			}
		}
		if st.board != nil && string(st.board.ID) == selectedID {
			selectedName = st.board.Name
			selectedArchived = st.board.ArchivedAt.Set
		}
	}
	boardsCursor := st.boardsCursor
	boardsInFlight := st.listGate.InFlight || st.boardsLoading
	boardsInitialDone := st.listGate.Started && !st.listGate.InFlight
	boardsErr := st.boardsErr
	detailErr := st.detailErr
	viewState := st.viewState
	revealID, revealSeq := st.revealCardID, st.revealSeq
	focusToolbarSearch := st.focusToolbarSearch
	st.focusToolbarSearch = false

	highlightID := ""
	if st.hlBoardID != "" && st.hlBoardID == selectedID && st.hlCardID != "" && st.hlReady {
		if kanbanCardsContain(st.cards, st.hlCardID) {
			if st.hlStartSeq != st.jumpSeq {
				st.hlStartSeq = st.jumpSeq
				st.hlAt = now
			}
			remaining := clientui.KanbanHighlightWindow - now.Sub(st.hlAt)
			if remaining > 0 {
				highlightID = st.hlCardID
				hlAfter = remaining
			} else {
				d.clearKanbanHighlightLocked(st)
			}
		}
	}
	d.mu.Unlock()

	if listReq != nil {
		go d.fetchKanbanList(server, *listReq)
	}
	if detailReq != nil {
		go d.fetchKanbanDetail(server, *detailReq)
	}
	if hlAfter > 0 {
		c.After(hlAfter)
	}

	root := ui.Column(c.Key("kanban-pane")).Grow(1).FillWidth().MinHeight(0)
	root.Children(func() {
		clientui.KanbanToolbar(c, clientui.KanbanToolbarOptions{
			KeyPrefix:             "kanban-toolbar",
			Touch:                 false,
			FocusSearch:           focusToolbarSearch,
			SelectorOpen:          &st.selectorOpen,
			ActionsOpen:           &st.actionsOpen,
			ShowArchived:          &st.showArchived,
			Boards:                boardOpts,
			HasMoreBoards:         boardsCursor != "",
			BoardsLoading:         boardsInFlight,
			SelectedBoardID:       selectedID,
			SelectedBoardName:     selectedName,
			HasSelectedBoard:      selectedID != "",
			SelectedBoardArchived: selectedArchived,
			OnPickBoard: func(boardID string) {
				d.mu.Lock()
				cur := d.kanbanByWS[wsID]
				if cur != nil && cur.selectedBoardID != boardID {
					cur.selectedBoardID = boardID
					cur.explicitBoard = true
					cur.detailGate = cur.detailGate.Reset()
					cur.detailBoardKey = boardID
					cur.detailErr = ""
					cur.jumpSeq++
					d.clearKanbanHighlightLocked(cur)
				}
				d.mu.Unlock()
				c.Invalidate()
			},
			OnNewBoard: func() {
				d.openKanbanNewBoard(c, wsID)
			},
			OnLoadMoreBoards: func() {
				d.loadMoreKanbanBoards(server, wsID)
			},
			OnToggleShowArchived: func(value bool) {
				// clientui already flipped *ShowArchived; do not flip again.
				d.mu.Lock()
				cur := d.kanbanByWS[wsID]
				if cur != nil {
					cur.appliedShowArchived = value
					cur.listGate = cur.listGate.Reset()
					cur.boardsErr = ""
				}
				d.mu.Unlock()
				c.Invalidate()
			},
			OnOpenSearch: func() {
				d.openKanbanSearch(c, wsID)
			},
			OnRenameBoard: func() {
				d.openKanbanRenameBoard(c, wsID)
			},
			OnArchiveBoard: func() {
				d.setKanbanBoardArchived(server, wsID, selectedID, true)
			},
			OnUnarchiveBoard: func() {
				d.setKanbanBoardArchived(server, wsID, selectedID, false)
			},
			OnDeleteBoard: func() {
				d.openKanbanDeleteBoardConfirm(wsID, selectedID)
			},
		})

		if selectedID == "" {
			switch {
			case boardsErr != "" && boardCount == 0:
				d.kanbanInlineRetry(c, boardsErr, func() {
					d.mu.Lock()
					cur := d.kanbanByWS[wsID]
					if cur != nil {
						cur.listGate = cur.listGate.Reset()
						cur.boardsErr = ""
					}
					d.mu.Unlock()
					c.Invalidate()
				})
			case boardsInitialDone && boardCount == 0:
				clientui.KanbanNoBoardsState(c, false, !showArchivedVal,
					func() { d.openKanbanNewBoard(c, wsID) },
					func() {
						d.mu.Lock()
						cur := d.kanbanByWS[wsID]
						if cur != nil {
							cur.showArchived = true
							cur.appliedShowArchived = true
							cur.listGate = cur.listGate.Reset()
						}
						d.mu.Unlock()
						c.Invalidate()
					})
			default:
				d.kanbanEmptyBoardColumns(c, width, viewState, viewBoard)
			}
			return
		}

		if detailErr != "" && stBoardHasNoData(viewBoard, cardsVM) {
			d.kanbanInlineRetry(c, detailErr, func() {
				d.mu.Lock()
				cur := d.kanbanByWS[wsID]
				if cur != nil {
					cur.detailGate = cur.detailGate.Reset()
					cur.detailErr = ""
				}
				d.mu.Unlock()
				c.Invalidate()
			})
		}

		clientui.KanbanBoardBody(c, clientui.KanbanBoardViewOptions{
			KeyPrefix:       "kanban",
			State:           viewState,
			Width:           width,
			Touch:           false,
			Board:           viewBoard,
			Cards:           cardsVM,
			HighlightCardID: highlightID,
			RevealCardID:    revealID,
			RevealSeq:       revealSeq,
			OnAddCard: func(status clientui.KanbanStatus) {
				if !viewBoard.Archived {
					d.openKanbanNewCard(c, wsID, selectedID, status)
				}
			},
			OnOpenCard: func(card clientui.KanbanCardVM) {
				d.openKanbanCardForm(c, wsID, viewBoard, card, viewBoard.Archived)
			},
			OnMoveCard: func(cardID string, target clientui.KanbanStatus, beforeCardID string) {
				d.commitKanbanMove(server, wsID, selectedID, cardID, target, beforeCardID)
				c.Invalidate()
			},
			OnCardMenu: func(card clientui.KanbanCardVM) {
				if viewBoard.Archived {
					d.openKanbanCardForm(c, wsID, viewBoard, card, true)
					return
				}
				d.mu.Lock()
				cur := d.kanbanByWS[wsID]
				if cur != nil {
					d.claimKanbanDialogLocked(cur, wsID)
					cur.cardMenuOpen = true
					cur.cardMenuCard = card
					cur.cardMenuBoardID = selectedID
					cur.cardMenuWorkspaceID = wsID
					cur.cardFormOpen = false
					cur.confirmKind = ""
				}
				d.mu.Unlock()
				c.Invalidate()
			},
		})
	})
}

func stBoardHasNoData(board clientui.KanbanBoardVM, cards []clientui.KanbanCardVM) bool {
	return board.Revision == 0 && len(cards) == 0
}

func (d *Desktop) kanbanEmptyBoardColumns(c *ui.Context, width float32, vs *clientui.KanbanViewState, board clientui.KanbanBoardVM) {
	clientui.KanbanBoardBody(c, clientui.KanbanBoardViewOptions{
		KeyPrefix: "kanban",
		State:     vs,
		Width:     width,
		Board:     board,
	})
}

func (d *Desktop) kanbanInlineRetry(c *ui.Context, errText string, retry func()) {
	row := ui.Row(c).FillWidth().Padding(4, 12).Gap(8).AlignItems(ui.Center)
	row.Children(func() {
		ui.Text(c, errText).FontSize(12).TextColor(c.Theme().Danger).Role(ui.RoleAlert).Grow(1).MinWidth(0).SingleLine()
		btn := ui.Button(c.Key("kanban-inline-retry"), msg(c, "kanban.retry", nil)).Height(32)
		if btn.Clicked() && retry != nil {
			retry()
		}
	})
}

// --- Fetch workers (FetchGate + KanbanStamp) ---

func (d *Desktop) fetchKanbanList(server *clientcore.ServerCore, req kanbanListFetch) {
	ctx, cancel := context.WithTimeout(context.Background(), kanbanRequestTimeout)
	defer cancel()
	boards, nextCursor, err := server.ListKanbanBoards(ctx, req.wsID, req.includeArchived, req.cursor, req.limit)
	d.onMain(func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		st := d.kanbanByWS[req.wsID]
		if st == nil || st.serverID != req.serverID {
			return
		}
		gate, apply := st.listGate.Done(req.tok)
		st.listGate = gate
		if !apply {
			return
		}
		st.boardsLoading = false
		if err != nil {
			if len(st.boards) == 0 {
				st.boardsErr = msgNow("kanban.loadFailed", nil)
			}
			return
		}
		st.boardsErr = ""
		if req.includeArchived != st.showArchived {
			// Filter changed without a gate reset; drop stale-filter rows.
			st.listGate = st.listGate.Reset()
			return
		}
		if req.appendPage {
			seen := make(map[string]bool, len(st.boards)+len(boards))
			for _, b := range st.boards {
				seen[string(b.ID)] = true
			}
			merged := append([]clientcore.KanbanBoard(nil), st.boards...)
			for _, b := range boards {
				if !seen[string(b.ID)] {
					merged = append(merged, b)
					seen[string(b.ID)] = true
				}
			}
			st.boards = merged
		} else {
			st.boards = boards
		}
		st.boardsCursor = nextCursor

		if st.selectedBoardID == "" && len(st.boards) > 0 {
			st.selectedBoardID = string(st.boards[0].ID)
			st.explicitBoard = false
			st.detailGate = st.detailGate.Reset()
			st.detailBoardKey = st.selectedBoardID
			st.detailErr = ""
		} else if st.selectedBoardID != "" {
			found := false
			for _, b := range st.boards {
				if string(b.ID) == st.selectedBoardID {
					found = true
					break
				}
			}
			if !found {
				// Selected board left the filtered list page (e.g. archived on
				// another client while Show archived is off). Keep the current
				// board mounted and let detail arbitrate: an archived board
				// stays open read-only (§7.1); a deleted board returns 404 and
				// the detail 404 path clears selection and refreshes the list.
				st.explicitBoard = true
				st.detailGate = st.detailGate.Reset()
			}
		}
	})
}

func (d *Desktop) loadMoreKanbanBoards(server *clientcore.ServerCore, wsID string) {
	if server == nil {
		return
	}
	d.mu.Lock()
	st := d.kanbanByWS[wsID]
	if st == nil || st.boardsLoadingMore || st.boardsCursor == "" {
		d.mu.Unlock()
		return
	}
	st.boardsLoadingMore = true
	cursor := st.boardsCursor
	includeArchived := st.showArchived
	serverID := st.serverID
	limit := kanbanPageSize
	d.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), kanbanRequestTimeout)
		defer cancel()
		boards, nextCursor, err := server.ListKanbanBoards(ctx, wsID, includeArchived, cursor, limit)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			cur := d.kanbanByWS[wsID]
			if cur == nil || cur.serverID != serverID {
				return
			}
			cur.boardsLoadingMore = false
			if err != nil || includeArchived != cur.showArchived {
				return
			}
			seen := make(map[string]bool, len(cur.boards)+len(boards))
			for _, b := range cur.boards {
				seen[string(b.ID)] = true
			}
			merged := append([]clientcore.KanbanBoard(nil), cur.boards...)
			for _, b := range boards {
				if !seen[string(b.ID)] {
					merged = append(merged, b)
					seen[string(b.ID)] = true
				}
			}
			cur.boards = merged
			cur.boardsCursor = nextCursor
		})
	}()
}

func (d *Desktop) fetchKanbanDetail(server *clientcore.ServerCore, req kanbanDetailFetch) {
	ctx, cancel := context.WithTimeout(context.Background(), kanbanRequestTimeout)
	defer cancel()
	board, cards, err := server.GetKanbanBoard(ctx, req.wsID, req.boardID)
	d.onMain(func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		st := d.kanbanByWS[req.wsID]
		if st == nil || st.serverID != req.serverID {
			return
		}
		gate, apply := st.detailGate.Done(req.tok)
		st.detailGate = gate
		if !apply || st.selectedBoardID != req.boardID {
			return
		}
		if err != nil {
			code := clientcore.KanbanErrorCode(err)
			if clientcore.KanbanHTTPStatus(err) == 404 &&
				(code == "kanban_board_not_found" || code == "workspace_not_found" || code == "") {
				st.selectedBoardID = ""
				st.explicitBoard = false
				st.board = nil
				st.cards = nil
				st.detailBoardKey = ""
				st.detailGate = st.detailGate.Reset()
				st.listGate = st.listGate.Reset()
				d.clearKanbanHighlightLocked(st)
				st.jumpSeq++
				d.pendingToast = msgNow("kanban.boardDeletedToast", nil)
				return
			}
			st.detailErr = msgNow("kanban.loadFailed", nil)
			return
		}
		if board == nil {
			return
		}
		b := *board
		st.board = &b
		st.boards = kanbanMergeBoardInList(st.boards, b, st.showArchived)
		st.detailErr = ""
		if st.cardsRevByBoard == nil {
			st.cardsRevByBoard = map[string]int64{}
		}
		if !kanbanHasPendingMoveForBoard(st.moveQueue, req.boardID) {
			st.cardsRevByBoard[req.boardID] = b.CardsRevision
			if req.boardID == st.selectedBoardID {
				st.knownCardsRev = b.CardsRevision
			}
		}
		st.confirmedCards = append([]clientcore.KanbanCard(nil), cards...)
		st.confirmedCardsBoardID = req.boardID
		st.cards = kanbanMergeServerCards(cards, st.moveQueue)

		// Draft conflict check: never touch draft text, only flag Conflict.
		if st.cardFormOpen && st.cardFormDraft != nil && st.cardFormDraft.Editing &&
			!st.cardFormDraft.ReadOnly && st.cardFormBoardID == req.boardID &&
			st.cardFormCardID != "" {
			if canonical := kanbanFindCard(cards, st.cardFormCardID); canonical != nil &&
				canonical.Revision != st.cardFormBaseRevision {
				st.cardFormDraft.Conflict = true
			}
		}

		if st.hlBoardID == req.boardID && st.hlCardID != "" {
			if kanbanCardsContain(st.cards, st.hlCardID) {
				st.hlReady = true
			} else {
				d.clearKanbanHighlightLocked(st)
				d.pendingToast = msgNow("kanban.cardDeletedToast", nil)
			}
		}
	})
}

// --- Optimistic moves (serial per-board queue, coalesced per card) ---

func (d *Desktop) commitKanbanMove(server *clientcore.ServerCore, wsID, boardID, cardID string, target clientui.KanbanStatus, beforeCardID string) {
	if server == nil || boardID == "" || cardID == "" {
		return
	}
	d.mu.Lock()
	st := d.kanbanByWS[wsID]
	if st == nil || st.board == nil || string(st.board.ID) != boardID || st.board.ArchivedAt.Set {
		d.mu.Unlock()
		return
	}
	vms := kanbanCardVMs(st.cards)
	next, changed := clientui.MoveKanbanCardInList(vms, cardID, target, beforeCardID)
	if !changed {
		d.mu.Unlock()
		return
	}
	st.cards = kanbanCardsFromVMs(st.cards, next)
	if st.cardsRevByBoard == nil {
		st.cardsRevByBoard = map[string]int64{}
	}
	if _, ok := st.cardsRevByBoard[boardID]; !ok {
		st.cardsRevByBoard[boardID] = st.board.CardsRevision
	}

	// Index 0 is the request currently on the wire; never coalesce it away.
	startIdx := 0
	if st.moveWorker {
		startIdx = 1
	}
	existing := -1
	for i := startIdx; i < len(st.moveQueue); i++ {
		if st.moveQueue[i].cardID == cardID {
			existing = i
			break
		}
	}
	op := kanbanMoveOp{boardID: boardID, cardID: cardID, status: target, beforeCardID: beforeCardID}
	if existing >= 0 {
		st.moveQueue[existing] = op
	} else {
		st.moveQueue = append(st.moveQueue, op)
	}
	needStart := !st.moveWorker
	st.moveWorker = true
	d.mu.Unlock()
	if needStart {
		d.startNextKanbanMove(server, wsID)
	}
}

func kanbanHasPendingMoveForBoard(queue []kanbanMoveOp, boardID string) bool {
	for _, op := range queue {
		if op.boardID == boardID {
			return true
		}
	}
	return false
}

// startNextKanbanMove runs one serial move worker for this workspace. Each
// queue item carries its own boardID and uses that board's cardsRevision, so
// switching the selected board mid-flight never mixes board revisions or IDs.
func (d *Desktop) startNextKanbanMove(server *clientcore.ServerCore, wsID string) {
	d.mu.Lock()
	st := d.kanbanByWS[wsID]
	if st == nil || len(st.moveQueue) == 0 {
		if st != nil {
			st.moveWorker = false
		}
		d.mu.Unlock()
		return
	}
	st.moveWorker = true
	op := st.moveQueue[0]
	baseRev := st.cardsRevByBoard[op.boardID]
	serverID := st.serverID
	d.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), kanbanRequestTimeout)
		var beforePtr *string
		if op.beforeCardID != "" {
			b := op.beforeCardID
			beforePtr = &b
		}
		card, cardsRev, err := server.MoveKanbanCard(ctx, wsID, op.boardID, op.cardID, baseRev,
			clientcore.KanbanCardStatus(op.status), beforePtr)
		cancel()
		d.onMain(func() {
			nextMore := false
			nextBoardID := ""
			d.mu.Lock()
			cur := d.kanbanByWS[wsID]
			if cur == nil || cur.serverID != serverID || len(cur.moveQueue) == 0 ||
				cur.moveQueue[0].cardID != op.cardID || cur.moveQueue[0].boardID != op.boardID {
				if cur != nil && cur.serverID == serverID && len(cur.moveQueue) == 0 {
					cur.moveWorker = false
				}
				d.mu.Unlock()
				return
			}
			// Remove the completed head op.
			cur.moveQueue = cur.moveQueue[1:]
			if cur.cardsRevByBoard == nil {
				cur.cardsRevByBoard = map[string]int64{}
			}
			if err != nil {
				// Restore the last server-confirmed snapshot IMMEDIATELY (even if
				// the canonical refetch fails offline), then force a refetch.
				cur.moveQueue = nil
				cur.moveWorker = false
				if cur.selectedBoardID == op.boardID && cur.confirmedCardsBoardID == op.boardID {
					cur.cards = append([]clientcore.KanbanCard(nil), cur.confirmedCards...)
				}
				delete(cur.cardsRevByBoard, op.boardID)
				if cur.selectedBoardID == op.boardID {
					cur.detailGate = cur.detailGate.Reset()
				}
				if clientcore.KanbanHTTPStatus(err) == 409 ||
					clientcore.KanbanErrorCode(err) == "kanban_order_conflict" ||
					clientcore.KanbanErrorCode(err) == "kanban_board_archived" {
					d.pendingToast = msgNow("kanban.moveConflictToast", nil)
				} else {
					d.pendingToast = msgNow("kanban.mutationFailed", nil)
				}
				d.mu.Unlock()
				return
			}
			cur.cardsRevByBoard[op.boardID] = cardsRev
			if op.boardID == cur.selectedBoardID {
				cur.knownCardsRev = cardsRev
			}
			if cur.board != nil && string(cur.board.ID) == op.boardID {
				b := *cur.board
				b.CardsRevision = cardsRev
				cur.board = &b
			}
			if card != nil && cur.confirmedCardsBoardID == op.boardID {
				cur.confirmedCards = kanbanReplaceCard(cur.confirmedCards, *card)
			}
			if card != nil && cur.selectedBoardID == op.boardID {
				merged := kanbanReplaceCard(cur.cards, *card)
				cur.cards = kanbanMergeServerCards(merged, cur.moveQueue)
			}
			// Invalidate pre-move detail GETs for the moved board; next build
			// fetches fresh canonical positions and overlays remaining moves.
			if cur.selectedBoardID == op.boardID {
				cur.detailGate = cur.detailGate.Reset()
			}
			nextMore = len(cur.moveQueue) > 0
			if nextMore {
				nextBoardID = cur.moveQueue[0].boardID
			}
			if !nextMore {
				cur.moveWorker = false
			}
			d.mu.Unlock()
			if nextMore && nextBoardID != "" {
				d.startNextKanbanMove(server, wsID)
			}
		})
	}()
}

// --- Board actions and card form openers ---

func (d *Desktop) openKanbanNewBoard(c *ui.Context, wsID string) {
	d.mu.Lock()
	st := d.kanbanStateLocked(wsID)
	d.closeKanbanDialogsLocked(st)
	d.claimKanbanDialogLocked(st, wsID)
	st.boardFormOpen = true
	st.boardFormDraft = &clientui.KanbanBoardFormDraft{Editing: false, Name: ""}
	st.boardFormTargetID = ""
	st.boardFormBaseRevision = 0
	st.boardFormWorkspaceID = wsID
	d.mu.Unlock()
	c.Invalidate()
}

func (d *Desktop) openKanbanRenameBoard(c *ui.Context, wsID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.kanbanStateLocked(wsID)
	if st.board == nil || string(st.board.ID) != st.selectedBoardID || st.board.ArchivedAt.Set {
		return
	}
	d.closeKanbanDialogsLocked(st)
	d.claimKanbanDialogLocked(st, wsID)
	st.boardFormOpen = true
	st.boardFormDraft = &clientui.KanbanBoardFormDraft{Editing: true, Name: st.board.Name}
	st.boardFormTargetID = string(st.board.ID)
	st.boardFormBaseRevision = st.board.Revision
	st.boardFormWorkspaceID = wsID
	c.Invalidate()
}

func (d *Desktop) setKanbanBoardArchived(server *clientcore.ServerCore, wsID, boardID string, archived bool) {
	if server == nil || boardID == "" {
		return
	}
	d.mu.Lock()
	st := d.kanbanByWS[wsID]
	baseRev := int64(0)
	if st != nil && st.board != nil && string(st.board.ID) == boardID {
		baseRev = st.board.Revision
	} else if st != nil {
		for _, b := range st.boards {
			if string(b.ID) == boardID {
				baseRev = b.Revision
			}
		}
	}
	serverID := ""
	if st != nil {
		serverID = st.serverID
	}
	d.mu.Unlock()
	if baseRev == 0 {
		return
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), kanbanRequestTimeout)
		defer cancel()
		updated, err := server.UpdateKanbanBoard(ctx, wsID, boardID, baseRev, nil, &archived)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			cur := d.kanbanByWS[wsID]
			if cur == nil || cur.serverID != serverID {
				return
			}
			cur.listGate = cur.listGate.Reset()
			if err != nil {
				cur.detailGate = cur.detailGate.Reset()
				if clientcore.KanbanHTTPStatus(err) == 409 {
					d.pendingToast = msgNow("kanban.updatedElsewhere", nil)
				} else {
					d.pendingToast = msgNow("kanban.mutationFailed", nil)
				}
				return
			}
			if updated == nil {
				return
			}
			b := *updated
			cur.boards = kanbanMergeBoardInList(cur.boards, b, cur.showArchived)
			if cur.board != nil && string(cur.board.ID) == boardID {
				boardCopy := b
				cur.board = &boardCopy
			}
			if cur.selectedBoardID == boardID {
				cur.explicitBoard = true
			}
		})
	}()
}

func (d *Desktop) openKanbanDeleteBoardConfirm(wsID, boardID string) {
	if boardID == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.kanbanByWS[wsID]
	if st == nil {
		return
	}
	title := ""
	for _, b := range st.boards {
		if string(b.ID) == boardID {
			title = b.Name
		}
	}
	if st.board != nil && string(st.board.ID) == boardID {
		title = st.board.Name
	}
	d.closeKanbanDialogsLocked(st)
	d.claimKanbanDialogLocked(st, wsID)
	st.confirmKind = "board"
	st.confirmBoardID = boardID
	st.confirmCardID = ""
	st.confirmTitle = title
	st.confirmBaseRevision = 0
	st.confirmBusy = false
	st.confirmReturnToCardForm = false
	st.confirmWorkspaceID = wsID
}

func (d *Desktop) openKanbanNewCard(c *ui.Context, wsID, boardID string, status clientui.KanbanStatus) {
	if boardID == "" {
		return
	}
	if status == "" {
		status = clientui.KanbanTodo
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.kanbanStateLocked(wsID)
	if st.board != nil && string(st.board.ID) == boardID && st.board.ArchivedAt.Set {
		return
	}
	d.closeKanbanDialogsLocked(st)
	d.claimKanbanDialogLocked(st, wsID)
	st.cardFormOpen = true
	st.cardFormDraft = &clientui.KanbanCardFormDraft{
		Editing: false, Title: "", Notes: "", Status: status,
	}
	st.cardFormBaseRevision = 0
	st.cardFormBoardID = boardID
	st.cardFormCardID = ""
	st.cardFormWorkspaceID = wsID
	c.Invalidate()
}

func (d *Desktop) openKanbanCardForm(c *ui.Context, wsID string, board clientui.KanbanBoardVM, card clientui.KanbanCardVM, readOnly bool) {
	if card.ID == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.kanbanStateLocked(wsID)
	d.closeKanbanDialogsLocked(st)
	d.claimKanbanDialogLocked(st, wsID)
	st.cardFormOpen = true
	st.cardFormDraft = &clientui.KanbanCardFormDraft{
		Editing: true, ReadOnly: readOnly, Title: card.Title, Notes: card.Notes,
		Status: card.Status,
	}
	st.cardFormBaseRevision = card.Revision
	st.cardFormBoardID = board.ID
	st.cardFormCardID = card.ID
	st.cardFormWorkspaceID = wsID
	c.Invalidate()
}

// --- Board/card form submission and delete confirmations ---

func (d *Desktop) submitKanbanBoardForm(server *clientcore.ServerCore, wsID string, st *desktopKanbanState) {
	draft := st.boardFormDraft
	if draft == nil || draft.Busy || draft.Conflict || server == nil {
		return
	}
	name := strings.TrimSpace(draft.Name)
	if name == "" {
		draft.ErrText = msgNow("kanban.nameRequired", nil)
		draft.FocusField = true
		return
	}
	draft.Busy = true
	draft.ErrText = ""
	editing := draft.Editing
	targetID := st.boardFormTargetID
	baseRev := st.boardFormBaseRevision
	serverID := st.serverID

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), kanbanRequestTimeout)
		defer cancel()
		if !editing {
			created, err := server.CreateKanbanBoard(ctx, wsID, name)
			d.onMain(func() {
				d.mu.Lock()
				defer d.mu.Unlock()
				cur := d.kanbanByWS[wsID]
				if cur == nil || cur.serverID != serverID || cur.boardFormDraft != draft {
					return
				}
				if err != nil || created == nil {
					draft.Busy = false
					draft.ErrText = msgNow("kanban.mutationFailed", nil)
					return
				}
				b := *created
				cur.boardFormOpen = false
				cur.boardFormDraft = nil
				cur.listGate = cur.listGate.Reset()
				cur.boards = kanbanMergeBoardInList(cur.boards, b, cur.showArchived)
				cur.selectedBoardID = string(b.ID)
				cur.explicitBoard = true
				boardCopy := b
				cur.board = &boardCopy
				cur.cards = []clientcore.KanbanCard{}
				cur.detailBoardKey = cur.selectedBoardID
				cur.detailGate = cur.detailGate.Reset()
				cur.knownCardsRev = b.CardsRevision
				kanbanNoteDesktopBoardCardsRev(cur, string(b.ID), b.CardsRevision)
				d.clearKanbanHighlightLocked(cur)
				cur.jumpSeq++
			})
			return
		}

		updated, err := server.UpdateKanbanBoard(ctx, wsID, targetID, baseRev, &name, nil)
		latestRev := baseRev
		latestName := ""
		conflict := err != nil && clientcore.KanbanErrorCode(err) == "kanban_board_conflict"
		if conflict {
			// Fetch the latest canonical name + CAS revision for Load latest;
			// keep the user's draft text untouched and disable Save until then.
			refreshCtx, refreshCancel := context.WithTimeout(context.Background(), kanbanRequestTimeout)
			b, _, refreshErr := server.GetKanbanBoard(refreshCtx, wsID, targetID)
			refreshCancel()
			if refreshErr == nil && b != nil {
				latestRev = b.Revision
				latestName = b.Name
			}
		}
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			cur := d.kanbanByWS[wsID]
			if cur == nil || cur.serverID != serverID || cur.boardFormDraft != draft {
				return
			}
			cur.listGate = cur.listGate.Reset()
			if err != nil {
				draft.Busy = false
				if conflict {
					cur.boardFormConflictRev = latestRev
					cur.boardFormConflictName = latestName
					draft.Conflict = true
					draft.ErrText = msgNow("kanban.updatedElsewhere", nil)
					cur.detailGate = cur.detailGate.Reset()
				} else if clientcore.KanbanErrorCode(err) == "kanban_board_archived" {
					draft.ErrText = msgNow("kanban.boardArchivedToast", nil)
					cur.detailGate = cur.detailGate.Reset()
				} else {
					draft.ErrText = msgNow("kanban.mutationFailed", nil)
				}
				return
			}
			cur.boardFormOpen = false
			cur.boardFormDraft = nil
			if updated != nil {
				b := *updated
				cur.boards = kanbanMergeBoardInList(cur.boards, b, cur.showArchived)
				if cur.board != nil && string(cur.board.ID) == targetID {
					boardCopy := b
					cur.board = &boardCopy
				}
			}
		})
	}()
}

func kanbanInsertCardAtColumnTop(cards []clientcore.KanbanCard, card clientcore.KanbanCard) []clientcore.KanbanCard {
	filtered := kanbanRemoveCard(cards, string(card.ID))
	idx := len(filtered)
	for i, c := range filtered {
		if c.Status == card.Status {
			idx = i
			break
		}
	}
	out := make([]clientcore.KanbanCard, 0, len(filtered)+1)
	out = append(out, filtered[:idx]...)
	out = append(out, card)
	out = append(out, filtered[idx:]...)
	return out
}

func kanbanInsertCardAtColumnEnd(cards []clientcore.KanbanCard, card clientcore.KanbanCard) []clientcore.KanbanCard {
	filtered := kanbanRemoveCard(cards, string(card.ID))
	idx := len(filtered)
	for i := len(filtered) - 1; i >= 0; i-- {
		if filtered[i].Status == card.Status {
			idx = i + 1
			break
		}
	}
	out := make([]clientcore.KanbanCard, 0, len(filtered)+1)
	out = append(out, filtered[:idx]...)
	out = append(out, card)
	out = append(out, filtered[idx:]...)
	return out
}

func (d *Desktop) submitKanbanCardForm(server *clientcore.ServerCore, wsID string, st *desktopKanbanState) {
	draft := st.cardFormDraft
	if draft == nil || draft.Busy || draft.ReadOnly || draft.Conflict || server == nil {
		return
	}
	title := strings.TrimSpace(draft.Title)
	if title == "" {
		draft.ErrText = msgNow("kanban.titleRequired", nil)
		draft.FocusField = true
		return
	}
	notes := strings.ReplaceAll(draft.Notes, "\r\n", "\n")
	status := draft.Status
	if status == "" {
		status = clientui.KanbanTodo
	}
	draft.Busy = true
	draft.ErrText = ""
	editing := draft.Editing
	wireStatus := clientcore.KanbanCardStatus(status)
	boardID := st.cardFormBoardID
	cardID := st.cardFormCardID
	baseRev := st.cardFormBaseRevision
	serverID := st.serverID

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), kanbanRequestTimeout)
		defer cancel()
		if !editing {
			card, cardsRev, err := server.CreateKanbanCard(ctx, wsID, boardID,
				clientcore.KanbanCardStatus(status), title, notes)
			d.onMain(func() {
				d.mu.Lock()
				defer d.mu.Unlock()
				cur := d.kanbanByWS[wsID]
				if cur == nil || cur.serverID != serverID || cur.board == nil || string(cur.board.ID) != boardID {
					return
				}
				cur.detailGate = cur.detailGate.Reset()
				if err != nil || card == nil {
					if cur.cardFormDraft != draft {
						return
					}
					draft.Busy = false
					if clientcore.KanbanErrorCode(err) == "kanban_board_archived" {
						draft.ErrText = msgNow("kanban.boardArchivedToast", nil)
					} else {
						draft.ErrText = msgNow("kanban.mutationFailed", nil)
					}
					return
				}
				cur.cards = kanbanInsertCardAtColumnTop(cur.cards, *card)
				if cur.confirmedCardsBoardID == boardID {
					cur.confirmedCards = kanbanInsertCardAtColumnTop(cur.confirmedCards, *card)
				}
				cur.knownCardsRev = cardsRev
				kanbanNoteDesktopBoardCardsRev(cur, boardID, cardsRev)
				b := *cur.board
				b.CardsRevision = cardsRev
				cur.board = &b
				if cur.cardFormDraft == draft {
					cur.cardFormOpen = false
					cur.cardFormDraft = nil
				}
			})
			return
		}

		card, cardsRev, err := server.UpdateKanbanCard(ctx, wsID, boardID, cardID, baseRev, &title, &notes, &wireStatus)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			cur := d.kanbanByWS[wsID]
			if cur == nil || cur.serverID != serverID {
				return
			}
			cur.detailGate = cur.detailGate.Reset()
			if err != nil {
				if cur.cardFormDraft != draft {
					return
				}
				draft.Busy = false
				switch clientcore.KanbanErrorCode(err) {
				case "kanban_card_conflict":
					draft.Conflict = true
					draft.ErrText = ""
				case "kanban_board_archived":
					draft.ErrText = msgNow("kanban.boardArchivedToast", nil)
				default:
					draft.ErrText = msgNow("kanban.mutationFailed", nil)
				}
				return
			}
			if card != nil && cur.board != nil && string(cur.board.ID) == boardID {
				oldStatus := clientcore.KanbanCardStatus("")
				if prev := kanbanFindCard(cur.cards, cardID); prev != nil {
					oldStatus = prev.Status
				}
				if oldStatus != card.Status {
					cur.cards = kanbanInsertCardAtColumnEnd(cur.cards, *card)
				} else {
					cur.cards = kanbanReplaceCard(cur.cards, *card)
				}
				cur.knownCardsRev = cardsRev
				kanbanNoteDesktopBoardCardsRev(cur, boardID, cardsRev)
				b := *cur.board
				b.CardsRevision = cardsRev
				cur.board = &b
			}
			if cur.cardFormDraft == draft {
				cur.cardFormOpen = false
				cur.cardFormDraft = nil
			}
		})
	}()
}

func (d *Desktop) loadLatestKanbanCard(server *clientcore.ServerCore, wsID string, st *desktopKanbanState) {
	draft := st.cardFormDraft
	if draft == nil || draft.Busy || server == nil || st.cardFormCardID == "" {
		return
	}
	draft.Busy = true
	boardID := st.cardFormBoardID
	cardID := st.cardFormCardID
	serverID := st.serverID
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), kanbanRequestTimeout)
		defer cancel()
		board, cards, err := server.GetKanbanBoard(ctx, wsID, boardID)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			cur := d.kanbanByWS[wsID]
			if cur == nil || cur.serverID != serverID || cur.cardFormDraft != draft {
				return
			}
			draft.Busy = false
			if err != nil || board == nil {
				draft.ErrText = msgNow("kanban.loadFailed", nil)
				return
			}
			found := kanbanFindCard(cards, cardID)
			if found == nil {
				draft.ErrText = msgNow("kanban.cardDeletedToast", nil)
				cur.detailGate = cur.detailGate.Reset()
				return
			}
			b := *board
			cur.board = &b
			cur.cards = kanbanMergeServerCards(cards, cur.moveQueue)
			cur.knownCardsRev = b.CardsRevision
			kanbanNoteDesktopBoardCardsRev(cur, boardID, b.CardsRevision)
			cur.confirmedCards = append([]clientcore.KanbanCard(nil), cards...)
			cur.confirmedCardsBoardID = boardID
			draft.Title = found.Title
			draft.Notes = found.Notes
			draft.Status = clientui.KanbanStatus(found.Status)
			cur.cardFormBaseRevision = found.Revision
			cur.detailGate = cur.detailGate.Reset()
			draft.Conflict = false
			draft.ErrText = ""
			if b.ArchivedAt.Set {
				draft.ReadOnly = true
			}
		})
	}()
}

func (d *Desktop) openKanbanDeleteCardConfirm(wsID, boardID, cardID, title string, baseRev int64, returnToForm bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.kanbanStateLocked(wsID)
	d.closeKanbanDialogsLocked(st)
	d.claimKanbanDialogLocked(st, wsID)
	st.confirmKind = "card"
	st.confirmBoardID = boardID
	st.confirmCardID = cardID
	st.confirmTitle = title
	st.confirmBaseRevision = baseRev
	st.confirmBusy = false
	st.confirmReturnToCardForm = returnToForm
	st.confirmWorkspaceID = wsID
}

func (d *Desktop) submitKanbanConfirmDelete(server *clientcore.ServerCore, wsID string, st *desktopKanbanState) {
	if server == nil || st.confirmBusy {
		return
	}
	kind := st.confirmKind
	boardID := st.confirmBoardID
	cardID := st.confirmCardID
	baseRev := st.confirmBaseRevision
	serverID := st.serverID
	st.confirmBusy = true

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), kanbanRequestTimeout)
		defer cancel()
		var err error
		if kind == "board" {
			err = server.DeleteKanbanBoard(ctx, wsID, boardID)
		} else {
			err = server.DeleteKanbanCard(ctx, wsID, boardID, cardID, baseRev)
		}
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			cur := d.kanbanByWS[wsID]
			if cur == nil || cur.serverID != serverID || cur.confirmKind != kind {
				return
			}
			cur.confirmBusy = false
			if err != nil && clientcore.KanbanHTTPStatus(err) != 404 {
				if clientcore.KanbanHTTPStatus(err) == 409 {
					cur.confirmKind = ""
					cur.confirmReturnToCardForm = false
					cur.detailGate = cur.detailGate.Reset()
					d.pendingToast = msgNow("kanban.updatedElsewhere", nil)
					return
				}
				d.pendingToast = msgNow("kanban.mutationFailed", nil)
				return
			}
			cur.confirmKind = ""
			cur.confirmReturnToCardForm = false
			if kind == "board" {
				kept := make([]clientcore.KanbanBoard, 0, len(cur.boards))
				for _, b := range cur.boards {
					if string(b.ID) != boardID {
						kept = append(kept, b)
					}
				}
				cur.boards = kept
				if cur.selectedBoardID == boardID {
					cur.selectedBoardID = ""
					cur.explicitBoard = false
					cur.board = nil
					cur.cards = nil
					cur.detailBoardKey = ""
					cur.detailGate = cur.detailGate.Reset()
					d.clearKanbanHighlightLocked(cur)
					cur.jumpSeq++
				}
				cur.listGate = cur.listGate.Reset()
				return
			}
			cur.cards = kanbanRemoveCard(cur.cards, cardID)
			if cur.cardFormCardID == cardID {
				cur.cardFormOpen = false
				cur.cardFormDraft = nil
			}
			cur.detailGate = cur.detailGate.Reset()
		})
	}()
}

// --- Window-root modal dialogs ---

// kanbanDialogsView mounts every Kanban dialog as a direct child overlay via
// clientui.Modal at the window root (never inside the pane's scroll/transition).
func (d *Desktop) kanbanDialogsView(c *ui.Context) {
	server, serverID, serverOK := d.activeServer()
	wsID := d.paneWorkspaceID()

	d.mu.Lock()
	st := d.kanbanByWS[d.kanbanModalWS]
	if st == nil && wsID != "" {
		st = d.kanbanByWS[wsID]
	}
	if st != nil {
		// Close cleanly if the active server or pane workspace changed while a
		// modal was open.
		if (st.modalWorkspaceID != "" && st.modalWorkspaceID != wsID) ||
			(st.modalServerID != "" && (!serverOK || st.modalServerID != serverID)) {
			d.closeKanbanDialogsLocked(st)
			d.mu.Unlock()
			return
		}
	}
	d.mu.Unlock()

	if st == nil || !serverOK || server == nil {
		return
	}
	d.kanbanBoardFormDialog(c, server, st, st.modalWorkspaceID)
	d.kanbanCardFormDialog(c, server, st, st.modalWorkspaceID)
	d.kanbanCardMenuDialog(c, server, st, st.modalWorkspaceID)
	d.kanbanConfirmDialog(c, server, st, st.modalWorkspaceID)
	d.kanbanSearchDialog(c, server, st, st.modalWorkspaceID)
}

func (d *Desktop) kanbanBoardFormDialog(c *ui.Context, server *clientcore.ServerCore, st *desktopKanbanState, wsID string) {
	if !st.boardFormOpen || st.boardFormDraft == nil {
		return
	}
	if st.boardFormWorkspaceID != "" && st.boardFormWorkspaceID != wsID {
		st.boardFormOpen = false
		return
	}
	draft := st.boardFormDraft
	title := msg(c, "kanban.newBoard", nil)
	if draft.Editing {
		title = msg(c, "kanban.renameBoard", nil)
	}
	panel, dismissed := clientui.Modal(c, "kanban-board-form", st.boardFormOpen, func() {
		clientui.KanbanBoardFormBody(c, clientui.KanbanBoardFormOptions{
			KeyPrefix: "kanban-board-form",
			Draft:     draft,
			Touch:     false,
		})
		switch clientui.KanbanBoardFormFooter(c, "kanban-board-form", draft) {
		case clientui.KanbanFormFooterCancel:
			st.boardFormOpen = false
		case clientui.KanbanFormFooterSave:
			d.submitKanbanBoardForm(server, wsID, st)
		case clientui.KanbanFormFooterLoadLatest:
			if draft.Conflict {
				if st.boardFormConflictRev != 0 {
					st.boardFormBaseRevision = st.boardFormConflictRev
				}
				draft.Name = st.boardFormConflictName
				draft.Conflict = false
				draft.ErrText = ""
			}
		}
	})
	panel.Width(kanbanDialogWidth).Label(title)
	if dismissed && !draft.Busy {
		st.boardFormOpen = false
	}
}

func (d *Desktop) kanbanCardFormDialog(c *ui.Context, server *clientcore.ServerCore, st *desktopKanbanState, wsID string) {
	if !st.cardFormOpen || st.cardFormDraft == nil {
		return
	}
	if st.cardFormWorkspaceID != "" && st.cardFormWorkspaceID != wsID {
		st.cardFormOpen = false
		return
	}
	draft := st.cardFormDraft
	title := msg(c, "kanban.addCard", nil)
	if draft.ReadOnly {
		title = msg(c, "kanban.viewCard", nil)
	} else if draft.Editing {
		title = msg(c, "kanban.editCard", nil)
	}

	cardID := st.cardFormCardID
	boardID := st.cardFormBoardID

	panel, dismissed := clientui.Modal(c, "kanban-card-form", st.cardFormOpen, func() {
		clientui.KanbanCardFormBody(c, clientui.KanbanCardFormOptions{
			KeyPrefix: "kanban-card-form",
			Draft:     draft,
			Touch:     false,
		})
		switch clientui.KanbanCardFormFooter(c, "kanban-card-form", draft) {
		case clientui.KanbanFormFooterCancel:
			st.cardFormOpen = false
		case clientui.KanbanFormFooterDelete:
			// Hide the edit modal behind the confirm modal but keep the exact
			// draft pointer so Cancel restores every unsaved keystroke.
			d.mu.Lock()
			st.confirmKind = "card"
			st.confirmBoardID = boardID
			st.confirmCardID = cardID
			st.confirmTitle = draft.Title
			st.confirmBaseRevision = st.cardFormBaseRevision
			st.confirmBusy = false
			st.confirmReturnToCardForm = true
			st.confirmWorkspaceID = wsID
			d.claimKanbanDialogLocked(st, wsID)
			st.cardFormOpen = false
			d.mu.Unlock()
		case clientui.KanbanFormFooterLoadLatest:
			d.loadLatestKanbanCard(server, wsID, st)
		case clientui.KanbanFormFooterSave:
			d.submitKanbanCardForm(server, wsID, st)
		}
	})
	panel.Width(kanbanDialogWidth).Label(title)
	if dismissed && !draft.Busy {
		st.cardFormOpen = false
	}
}

func (d *Desktop) kanbanCardMenuDialog(c *ui.Context, server *clientcore.ServerCore, st *desktopKanbanState, wsID string) {
	if !st.cardMenuOpen {
		return
	}
	if st.cardMenuWorkspaceID != "" && st.cardMenuWorkspaceID != wsID {
		st.cardMenuOpen = false
		return
	}
	card := st.cardMenuCard
	boardID := st.cardMenuBoardID
	boardArchived := false
	if st.board != nil && string(st.board.ID) == boardID {
		boardArchived = st.board.ArchivedAt.Set
	}

	panel, dismissed := clientui.Modal(c, "kanban-card-menu", st.cardMenuOpen, func() {
		ui.Column(c).FillWidth().Gap(4).Children(func() {
			ui.Text(c, card.Title).FontSize(14).FontWeight(500).TextColor(c.Theme().Text).FillWidth().MaxLines(2)
			for _, target := range clientui.KanbanStatuses() {
				if target == card.Status || boardArchived {
					continue
				}
				target := target
				label := msg(c, "kanban.moveTo", map[string]any{"status": clientui.KanbanStatusLabel(c, target)})
				btn := ui.Button(c.Key("kanban-card-menu-move-"+string(target)), label).FillWidth().Height(32)
				if btn.Clicked() {
					st.cardMenuOpen = false
					d.commitKanbanMove(server, wsID, boardID, card.ID, target, "")
				}
			}
			editBtn := ui.Button(c.Key("kanban-card-menu-edit"), msg(c, "kanban.editCard", nil)).FillWidth().Height(32)
			if editBtn.Clicked() {
				st.cardMenuOpen = false
				if cardVM := kanbanFindCard(st.cards, card.ID); cardVM != nil && st.board != nil {
					board := kanbanBoardVM(*st.board)
					d.openKanbanCardForm(c, wsID, board, kanbanCardVM(*cardVM), board.Archived)
				}
			}
			if !boardArchived {
				delBtn := ui.Button(c.Key("kanban-card-menu-delete"), msg(c, "kanban.deleteCard", nil)).
					FillWidth().Height(32).TextColor(c.Theme().Danger)
				if delBtn.Clicked() {
					baseRev := card.Revision
					if cur := kanbanFindCard(st.cards, card.ID); cur != nil {
						baseRev = cur.Revision
					}
					st.cardMenuOpen = false
					d.openKanbanDeleteCardConfirm(wsID, boardID, card.ID, card.Title, baseRev, false)
				}
			}
		})
	})
	panel.Width(kanbanDialogWidth).Label(card.Title)
	if dismissed {
		st.cardMenuOpen = false
	}
}

func (d *Desktop) kanbanConfirmDialog(c *ui.Context, server *clientcore.ServerCore, st *desktopKanbanState, wsID string) {
	kind := st.confirmKind
	if kind != "board" && kind != "card" {
		return
	}
	if st.confirmWorkspaceID != "" && st.confirmWorkspaceID != wsID {
		st.confirmKind = ""
		st.confirmReturnToCardForm = false
		return
	}
	t := c.Theme()
	title := ""
	body := msg(c, "kanban.deleteCardConfirmBody", nil)
	deleteLabel := msg(c, "kanban.deleteCard", nil)
	if kind == "board" {
		title = msg(c, "kanban.deleteBoardConfirmTitle", map[string]any{"name": st.confirmTitle})
		body = msg(c, "kanban.deleteBoardConfirmBody", nil)
		deleteLabel = msg(c, "kanban.deleteBoard", nil)
	} else {
		title = msg(c, "kanban.deleteCardConfirmTitle", map[string]any{"title": st.confirmTitle})
	}

	panel, dismissed := clientui.Modal(c, "kanban-delete-confirm", kind != "", func() {
		ui.Column(c).FillWidth().Gap(8).Children(func() {
			ui.Text(c, title).FontSize(16).FontWeight(600).TextColor(t.Text).FillWidth()
			ui.Text(c, body).FontSize(14).TextColor(t.TextMuted).FillWidth()
		})
		ui.Row(c.Key("kanban-confirm-actions")).FillWidth().Gap(8).Justify(ui.End).Children(func() {
			cancel := ui.Button(c.Key("kanban-confirm-cancel"), msg(c, "common.cancel", nil)).Height(32).Disabled(st.confirmBusy)
			del := ui.Button(c.Key("kanban-confirm-delete"), deleteLabel).Height(32).TextColor(t.Danger).Disabled(st.confirmBusy)
			if cancel.Clicked() && !st.confirmBusy {
				returnToForm := st.confirmReturnToCardForm
				st.confirmKind = ""
				st.confirmReturnToCardForm = false
				if returnToForm {
					st.cardFormOpen = true
				}
			}
			if del.Clicked() && !st.confirmBusy {
				d.submitKanbanConfirmDelete(server, wsID, st)
			}
		})
	})
	panel.Width(kanbanDialogWidth).Label(title)
	if dismissed && !st.confirmBusy {
		returnToForm := st.confirmReturnToCardForm
		st.confirmKind = ""
		st.confirmReturnToCardForm = false
		if returnToForm {
			st.cardFormOpen = true
		}
	}
}

// --- Search dialog and jump ---

func (d *Desktop) openKanbanSearch(c *ui.Context, wsID string) {
	d.mu.Lock()
	st := d.kanbanStateLocked(wsID)
	d.closeKanbanDialogsLocked(st)
	d.claimKanbanDialogLocked(st, wsID)
	st.searchOpen = true
	st.searchWorkspaceID = wsID
	st.searchFocus = true
	st.searchSelected = -1
	st.searchErr = ""
	st.searchLastQuery = st.searchQuery
	st.searchLastShowArchived = st.showArchived
	if strings.TrimSpace(st.searchQuery) != "" {
		st.searchDirty = true
		st.searchDirtyAt = c.Now()
	} else {
		st.searchDirty = false
	}
	d.mu.Unlock()
	c.Invalidate()
}

func (d *Desktop) closeKanbanSearch(st *desktopKanbanState) {
	if st.searchCancel != nil {
		st.searchCancel()
		st.searchCancel = nil
	}
	st.searchOpen = false
	st.searchInFlight = false
	st.searchLoadingMore = false
	st.searchDirty = false
	st.searchGen++
	st.focusToolbarSearch = true
}

// updateKanbanSearchInput detects query or shared Show archived changes on the
// UI thread. Both toolbar and Switch-row toggles flow through showArchived.
func (d *Desktop) updateKanbanSearchInput(c *ui.Context, server *clientcore.ServerCore, st *desktopKanbanState) {
	now := c.Now()
	if st.searchQuery != st.searchLastQuery || st.showArchived != st.searchLastShowArchived {
		st.searchLastQuery = st.searchQuery
		st.searchLastShowArchived = st.showArchived
		st.searchGen++
		if st.searchCancel != nil {
			st.searchCancel()
			st.searchCancel = nil
		}
		st.searchInFlight = false
		st.searchLoadingMore = false
		st.searchErr = ""
		st.searchSelected = -1
		st.searchCursor = ""
		st.searchHasMore = false
		if strings.TrimSpace(st.searchQuery) == "" {
			st.searchDirty = false
		} else {
			st.searchDirty = true
			st.searchDirtyAt = now
		}
	}
	if st.searchDirty {
		remaining := kanbanSearchDebounce - now.Sub(st.searchDirtyAt)
		if remaining > 0 {
			c.After(remaining)
		} else {
			st.searchDirty = false
			if strings.TrimSpace(st.searchQuery) != "" {
				d.startKanbanSearchFetch(server, st, false)
			}
		}
	}
}

func (d *Desktop) startKanbanSearchFetch(server *clientcore.ServerCore, st *desktopKanbanState, more bool) {
	wsID := st.searchWorkspaceID
	if server == nil || wsID == "" || !st.searchOpen {
		return
	}
	cursor := ""
	if more {
		if st.searchLoadingMore || !st.searchHasMore || st.searchCursor == "" {
			return
		}
		st.searchLoadingMore = true
		cursor = st.searchCursor
	} else {
		st.searchGen++
		if st.searchCancel != nil {
			st.searchCancel()
		}
		st.searchInFlight = true
		st.searchErr = ""
	}
	st.searchLastQuery = st.searchQuery
	st.searchLastShowArchived = st.showArchived
	query := strings.TrimSpace(st.searchQuery)
	includeArchived := st.showArchived
	gen := st.searchGen
	serverID := st.serverID

	ctx, cancel := context.WithTimeout(context.Background(), kanbanRequestTimeout)
	st.searchCancel = cancel
	go func() {
		hits, nextCursor, err := server.SearchKanbanCards(ctx, wsID, query, includeArchived, cursor, kanbanPageSize)
		cancel()
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			cur := d.kanbanByWS[wsID]
			if cur == nil || cur.serverID != serverID || cur.searchGen != gen || !cur.searchOpen {
				return
			}
			if more {
				cur.searchLoadingMore = false
			} else {
				cur.searchInFlight = false
			}
			cur.searchCancel = nil
			if err != nil {
				if more {
					// Keep loaded rows and the Load more button retryable.
					d.pendingToast = msgNow("kanban.loadFailed", nil)
				} else {
					cur.searchErr = msgNow("kanban.loadFailed", nil)
				}
				return
			}
			cur.searchErr = ""
			page := make([]clientui.KanbanSearchHitVM, 0, len(hits))
			for _, h := range hits {
				page = append(page, clientui.KanbanSearchHitVM{
					Card:          kanbanCardVM(h.Card),
					BoardID:       string(h.Card.BoardID),
					BoardName:     h.BoardName,
					BoardArchived: h.BoardArchivedAt.Set,
				})
			}
			if more {
				seen := make(map[string]bool, len(cur.searchItems)+len(page))
				for _, it := range cur.searchItems {
					seen[it.Card.ID] = true
				}
				merged := append([]clientui.KanbanSearchHitVM(nil), cur.searchItems...)
				for _, it := range page {
					if !seen[it.Card.ID] {
						merged = append(merged, it)
						seen[it.Card.ID] = true
					}
				}
				cur.searchItems = merged
			} else {
				cur.searchItems = page
			}
			cur.searchCursor = nextCursor
			cur.searchHasMore = nextCursor != ""
			if len(cur.searchItems) == 0 {
				cur.searchSelected = -1
			} else if cur.searchSelected < 0 || cur.searchSelected >= len(cur.searchItems) {
				cur.searchSelected = 0
			}
		})
	}()
}

func (d *Desktop) openKanbanSearchHit(c *ui.Context, hit clientui.KanbanSearchHitVM) {
	boardID := hit.BoardID
	cardID := hit.Card.ID
	if boardID == "" || cardID == "" {
		return
	}
	wsID := d.paneWorkspaceID()
	d.mu.Lock()
	st := d.kanbanByWS[wsID]
	if st == nil || (st.searchWorkspaceID != "" && st.searchWorkspaceID != wsID) {
		d.mu.Unlock()
		return
	}
	// Never modify st.showArchived: an archived hit explicitly opens the
	// archived board while the selector list keeps its current filter.
	if st.searchCancel != nil {
		st.searchCancel()
		st.searchCancel = nil
	}
	st.searchOpen = false
	st.searchInFlight = false
	st.searchLoadingMore = false
	st.searchDirty = false
	st.searchGen++

	st.selectedBoardID = boardID
	st.explicitBoard = true
	if st.board == nil || string(st.board.ID) != boardID {
		st.board = nil
		st.cards = nil
	}
	st.detailBoardKey = boardID
	st.detailGate = st.detailGate.Reset()
	st.detailErr = ""
	st.jumpSeq++
	st.revealSeq++
	st.revealCardID = cardID
	st.hlBoardID = boardID
	st.hlCardID = cardID
	st.hlStartSeq = 0
	st.hlReady = false
	d.mu.Unlock()
	c.Invalidate()
}

func (d *Desktop) kanbanSearchDialog(c *ui.Context, server *clientcore.ServerCore, st *desktopKanbanState, wsID string) {
	if !st.searchOpen {
		return
	}
	if wsID != st.searchWorkspaceID {
		d.closeKanbanSearch(st)
		return
	}
	d.updateKanbanSearchInput(c, server, st)

	_, height := c.Size()
	panel, dismissed := clientui.Modal(c, "kanban-search", st.searchOpen, func() {
		// Capture-phase ObserveInput sees keys before the inner search text
		// input's built-in Escape-clears-query shortcut and before caret moves,
		// so Esc closes on the first press and Up/Down/Enter drive the list.
		content := ui.Column(c.Key("kanban-search-content")).FillWidth().Gap(8)
		content.ObserveInput(func(ev ui.InputEvent) {
			if ev.Kind != ui.InputKeyDown || ev.Mods != 0 {
				return
			}
			switch ev.Key {
			case ui.KeyEscape:
				d.closeKanbanSearch(st)
				c.Invalidate()
			case ui.KeyDown:
				n := len(st.searchItems)
				if n == 0 {
					return
				}
				if st.searchSelected < 0 {
					st.searchSelected = 0
				} else if st.searchSelected+1 < n {
					st.searchSelected++
				}
				c.Invalidate()
			case ui.KeyUp:
				if len(st.searchItems) == 0 {
					return
				}
				if st.searchSelected <= 0 {
					st.searchSelected = 0
				} else {
					st.searchSelected--
				}
				c.Invalidate()
			case ui.KeyEnter:
				if st.searchSelected >= 0 && st.searchSelected < len(st.searchItems) {
					hit := st.searchItems[st.searchSelected]
					d.openKanbanSearchHit(c, hit)
				}
			}
		})
		content.Children(func() {
			field := clientui.SearchField(c, clientui.SearchFieldOptions{
				Key:         "kanban-search-query",
				Query:       &st.searchQuery,
				Label:       msg(c, "kanban.searchCards", nil),
				Placeholder: msg(c, "kanban.searchCards", nil),
			})
			if st.searchFocus {
				field.AutoFocus()
				st.searchFocus = false
			}
			clientui.KanbanArchivedFilterRow(c, "kanban-search-filter", &st.showArchived, false)
			ui.Scroll(c).MaxHeight(height * 55 / 100).Children(func() {
				clientui.KanbanSearchResultsBody(c, clientui.KanbanSearchResultsOptions{
					KeyPrefix:     "kanban-search-results",
					Items:         st.searchItems,
					Query:         st.searchQuery,
					SelectedIndex: st.searchSelected,
					Loading:       st.searchInFlight,
					ErrText:       st.searchErr,
					Touch:         false,
					ShowEmpty:     strings.TrimSpace(st.searchQuery) != "" && !st.searchDirty && !st.searchInFlight,
					HasMore:       st.searchHasMore,
					OnSelect: func(index int) {
						if index >= 0 && index < len(st.searchItems) {
							hit := st.searchItems[index]
							d.openKanbanSearchHit(c, hit)
						}
					},
					OnRetry: func() {
						st.searchErr = ""
						st.searchDirty = false
						d.startKanbanSearchFetch(server, st, false)
					},
					OnLoadMore: func() {
						d.startKanbanSearchFetch(server, st, true)
					},
				})
			})
		})
	})
	panel.Width(clientui.SettingsSearchDialogWidth).Label(msg(c, "kanban.searchCards", nil))
	// Catch the Switch row toggle in the same frame it flips showArchived.
	d.updateKanbanSearchInput(c, server, st)
	if dismissed {
		d.closeKanbanSearch(st)
	}
}

func kanbanNoteDesktopBoardCardsRev(st *desktopKanbanState, boardID string, rev int64) {
	if st.cardsRevByBoard == nil {
		st.cardsRevByBoard = map[string]int64{}
	}
	if boardID != "" && rev > 0 {
		st.cardsRevByBoard[boardID] = rev
	}
}
