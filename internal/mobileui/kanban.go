package mobileui

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// Mobile Kanban: the board view renders directly in the Kanban tab body on
// both the phone's context-panel sheet and the tablet's right pane. Forms,
// search, and delete confirmations render as in-tab sub-views of the same
// tab (never stacked MobileSheets), stepping back via a 44-DIP Back bar or
// Escape before the sheet itself dismisses.

const (
	mobileKanbanModeBoard              = "board"
	mobileKanbanModeBoardForm          = "boardForm"
	mobileKanbanModeCardForm           = "cardForm"
	mobileKanbanModeSearch             = "search"
	mobileKanbanModeConfirmDeleteBoard = "confirmDeleteBoard"
	mobileKanbanModeConfirmDeleteCard  = "confirmDeleteCard"

	mobileKanbanPageSize    = 50
	mobileKanbanMaxListRead = 200
	mobileKanbanDebounce    = 200 * time.Millisecond
	mobileKanbanHTTPTimeout = 15 * time.Second
)

type mobileKanbanMoveOp struct {
	boardID  string
	cardID   string
	status   clientcore.KanbanCardStatus
	beforeID string // "" = end of target column (nil beforeCardID on wire)
}

// mobileKanbanState is one workspace's Kanban tab controller. Every field is
// guarded by m.mu (and UI-build reads happen on the UI thread under viewMu),
// except pointers handed to clientui (showArchived, selectorOpen,
// actionsOpen, drafts, searchQuery) which only UI-thread builds and main-
// thread onMain completions mutate.
type mobileKanbanState struct {
	server *clientcore.ServerCore

	selectorOpen        bool
	actionsOpen         bool
	showArchived        bool
	appliedShowArchived bool

	boards            []clientcore.KanbanBoard
	boardsCursor      string
	boardsHasMore     bool
	boardsLoading     bool
	boardsLoadingMore bool
	boardsErr         string
	moreGen           uint64
	listGate          clientcore.FetchGate

	selectedBoardID    string
	explicitBoard      bool
	board              *clientcore.KanbanBoard
	cards              []clientcore.KanbanCard
	detailLoading      bool
	detailErr          string
	detailGate         clientcore.FetchGate
	detailBoardID      string
	detailLoadedFor    string
	knownCardsRevision int64
	cardsRevByBoard    map[string]int64

	confirmedCards        []clientcore.KanbanCard
	confirmedCardsBoardID string
	focusToolbarSearch    bool

	mode                      string
	prevMode                  string
	boardFormDraft            *clientui.KanbanBoardFormDraft
	boardFormBaseRevision     int64
	boardFormConflictRev      int64
	boardFormConflictName     string
	boardFormTargetID         string
	cardFormDraft             *clientui.KanbanCardFormDraft
	cardFormBoardID           string
	cardFormCardID            string
	cardFormBaseRevision      int64
	cardFormLoadLatestPending bool

	confirmBoardID      string
	confirmCardID       string
	confirmName         string
	confirmBaseRevision int64
	confirmBusy         bool
	confirmErr          string

	moveQueue    []mobileKanbanMoveOp
	pendingMoves []mobileKanbanMoveOp
	moveWorker   bool

	viewState    *clientui.KanbanViewState
	revealCardID string
	revealSeq    uint64
	jumpSeq      uint64
	hlBoardID    string
	hlCardID     string
	hlStartedSeq uint64
	hlStartedAt  time.Time

	searchQuery       string
	searchItems       []clientui.KanbanSearchHitVM
	searchCursor      string
	searchHasMore     bool
	searchInFlight    bool
	searchLoadingMore bool
	searchErr         string
	searchSelected    int
	searchGen         uint64
	searchCancel      context.CancelFunc
	searchDirty       bool
	searchDirtyAt     time.Time
	searchAppliedKey  string
}

func newMobileKanbanState(server *clientcore.ServerCore) *mobileKanbanState {
	return &mobileKanbanState{
		server:              server,
		appliedShowArchived: false,
		mode:                mobileKanbanModeBoard,
		searchSelected:      -1,
		viewState:           clientui.NewKanbanViewState(),
	}
}

// Caller holds m.mu.
func (m *Mobile) kanbanStateLocked(wsID string) *mobileKanbanState {
	if m.kanbanByWS == nil {
		m.kanbanByWS = make(map[string]*mobileKanbanState)
	}
	st := m.kanbanByWS[wsID]
	if st == nil {
		st = newMobileKanbanState(nil)
		m.kanbanByWS[wsID] = st
	}
	if st.mode == "" {
		st.mode = mobileKanbanModeBoard
	}
	if st.viewState == nil {
		st.viewState = clientui.NewKanbanViewState()
	}
	return st
}

func (m *Mobile) kanbanLauncherEnabled(server *clientcore.ServerCore, wsID string) bool {
	return server != nil && server.SupportsKanban() && wsID != "" &&
		!clientcore.IsLooseWorkspace(clientcore.ParseID(wsID))
}

// Caller holds m.mu.
func (m *Mobile) cancelKanbanSearchLocked(st *mobileKanbanState) {
	if st.searchCancel != nil {
		st.searchCancel()
		st.searchCancel = nil
	}
	st.searchGen++
	st.searchInFlight = false
	st.searchLoadingMore = false
}

// Caller holds m.mu.
func (m *Mobile) resetKanbanSubViewLocked(wsKey string) {
	st := m.kanbanByWS[wsKey]
	if st == nil {
		return
	}
	m.cancelKanbanSearchLocked(st)
	st.mode = mobileKanbanModeBoard
	st.boardFormDraft = nil
	st.cardFormDraft = nil
	st.confirmBusy = false
	st.confirmErr = ""
}

// Caller holds m.mu.
func (m *Mobile) kanbanStepBackLocked(st *mobileKanbanState) {
	switch st.mode {
	case mobileKanbanModeConfirmDeleteBoard, mobileKanbanModeConfirmDeleteCard:
		if st.confirmBusy {
			return
		}
		if st.prevMode == mobileKanbanModeCardForm && st.cardFormDraft != nil {
			st.mode = mobileKanbanModeCardForm
		} else {
			st.mode = mobileKanbanModeBoard
		}
		st.confirmErr = ""
	case mobileKanbanModeSearch:
		m.cancelKanbanSearchLocked(st)
		st.mode = mobileKanbanModeBoard
		st.focusToolbarSearch = true
	case mobileKanbanModeBoardForm, mobileKanbanModeCardForm:
		st.boardFormDraft = nil
		st.cardFormDraft = nil
		st.mode = mobileKanbanModeBoard
	default:
		st.mode = mobileKanbanModeBoard
	}
}

// kanbanStepBackForEscape runs from panelSheet.OnEscape before that closure
// takes m.mu, and reports true (consumed) only when a Kanban sub-view or
// delete confirm consumed the step. At the Kanban root board view (or any
// other tab) it returns false so Escape dismisses the sheet normally.
func (m *Mobile) kanbanStepBackForEscape() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.panelTab != mobilePanelTabKanban {
		return false
	}
	st := m.kanbanByWS[m.panelWorkspaceKey]
	if st == nil || st.mode == "" || st.mode == mobileKanbanModeBoard {
		return false
	}
	if (st.mode == mobileKanbanModeConfirmDeleteBoard || st.mode == mobileKanbanModeConfirmDeleteCard) && st.confirmBusy {
		return true
	}
	m.kanbanStepBackLocked(st)
	return true
}

func (m *Mobile) kanbanStepBack(wsID string) {
	m.mu.Lock()
	st := m.kanbanStateLocked(wsID)
	if st.mode != mobileKanbanModeBoard {
		m.kanbanStepBackLocked(st)
	}
	m.mu.Unlock()
}

// Caller holds m.mu.
func (m *Mobile) setKanbanSelectedBoardLocked(st *mobileKanbanState, boardID string, explicit bool) {
	if st.selectedBoardID != boardID {
		st.selectedBoardID = boardID
		st.board = nil
		st.cards = nil
		st.detailBoardID = ""
		st.detailLoadedFor = ""
		st.knownCardsRevision = 0
		st.detailErr = ""
		st.detailGate = st.detailGate.Reset()
	}
	st.explicitBoard = explicit
}

// Caller holds m.mu.
func (m *Mobile) clearKanbanHighlightLocked(st *mobileKanbanState) {
	st.hlBoardID = ""
	st.hlCardID = ""
	st.hlStartedSeq = 0
	st.revealCardID = ""
}

// Pure helpers over the wire card slice; unit-testable without a UI.

func kanbanMobileCardVM(card clientcore.KanbanCard) clientui.KanbanCardVM {
	return clientui.KanbanCardVM{
		ID:       string(card.ID),
		Status:   clientui.KanbanStatus(card.Status),
		Title:    card.Title,
		Notes:    card.Notes,
		Position: card.Position,
		Revision: card.Revision,
	}
}

func kanbanMobileCardVMs(cards []clientcore.KanbanCard) []clientui.KanbanCardVM {
	out := make([]clientui.KanbanCardVM, len(cards))
	for i, card := range cards {
		out[i] = kanbanMobileCardVM(card)
	}
	return out
}

func kanbanMobileBoardVM(board clientcore.KanbanBoard) clientui.KanbanBoardVM {
	return clientui.KanbanBoardVM{
		ID:            string(board.ID),
		Name:          board.Name,
		Archived:      board.ArchivedAt.Set,
		ArchivedAt:    board.ArchivedAt.Or(0),
		Revision:      board.Revision,
		CardsRevision: board.CardsRevision,
	}
}

// applyMobileKanbanMove reorders/moves cardID locally using clientui's pure
// non-mutating list reducer, preserving canonical fields from cards.
func applyMobileKanbanMove(cards []clientcore.KanbanCard, cardID string, target clientcore.KanbanCardStatus, beforeID string) ([]clientcore.KanbanCard, bool) {
	vms := make([]clientui.KanbanCardVM, len(cards))
	byID := make(map[string]clientcore.KanbanCard, len(cards))
	for i, card := range cards {
		vms[i] = kanbanMobileCardVM(card)
		byID[string(card.ID)] = card
	}
	next, changed := clientui.MoveKanbanCardInList(vms, cardID, clientui.KanbanStatus(target), beforeID)
	if !changed {
		return cards, false
	}
	out := make([]clientcore.KanbanCard, len(next))
	for i, vm := range next {
		c := byID[vm.ID]
		c.Status = clientcore.KanbanCardStatus(vm.Status)
		out[i] = c
	}
	return out, true
}

func mergeMobileKanbanCard(cards []clientcore.KanbanCard, card clientcore.KanbanCard) []clientcore.KanbanCard {
	out := make([]clientcore.KanbanCard, 0, len(cards)+1)
	replaced := false
	oldStatus := card.Status
	for _, c := range cards {
		if string(c.ID) == string(card.ID) {
			oldStatus = c.Status
			out = append(out, card)
			replaced = true
		} else {
			out = append(out, c)
		}
	}
	if !replaced {
		out = append(out, card)
	}
	if replaced && oldStatus != card.Status {
		// Server PATCH moves a status-changed card to the end of its new column.
		if moved, ok := applyMobileKanbanMove(out, string(card.ID), card.Status, ""); ok {
			return moved
		}
	}
	return out
}

func insertMobileKanbanCardTop(cards []clientcore.KanbanCard, card clientcore.KanbanCard) []clientcore.KanbanCard {
	firstInCol := ""
	for _, c := range cards {
		if c.Status == card.Status {
			firstInCol = string(c.ID)
			break
		}
	}
	next := append(append([]clientcore.KanbanCard(nil), cards...), card)
	if moved, ok := applyMobileKanbanMove(next, string(card.ID), card.Status, firstInCol); ok {
		return moved
	}
	return next
}

func kanbanSearchKey(query string, showArchived bool) string {
	return strings.TrimSpace(query) + "\x00" + strconv.FormatBool(showArchived)
}

func (m *Mobile) queueKanbanToast(key string, typ string) {
	m.pendingToast = &ui.Toast{Title: msgNow(key, nil), Type: typ}
}

// --- Board list & detail fetching (ADR-0026 FetchGate + KanbanStamp) ---

func (m *Mobile) syncKanbanPanelFetches(c *ui.Context, st *mobileKanbanState, server *clientcore.ServerCore, wsID string) {
	stamp := int64(server.KanbanStamp())

	var listStart bool
	var listTok clientcore.FetchToken
	var listIncludeArchived bool
	var listLimit int

	var detailStart bool
	var detailTok clientcore.FetchToken
	var detailBoardID string

	m.mu.Lock()
	if st.showArchived != st.appliedShowArchived {
		st.appliedShowArchived = st.showArchived
		st.listGate = st.listGate.Reset()
		st.boardsCursor = ""
		st.boardsHasMore = false
		st.moreGen++
		// Cancel any in-flight search of the old filter scope; its key check
		// in the search view starts a fresh debounced query when visible.
		m.cancelKanbanSearchLocked(st)
		st.searchAppliedKey = ""
	}

	st.listGate, listTok, listStart = st.listGate.Begin(stamp)
	if listStart {
		st.boardsLoading = true
		st.boardsErr = ""
		listIncludeArchived = st.showArchived
		listLimit = len(st.boards)
		if listLimit < mobileKanbanPageSize {
			listLimit = mobileKanbanPageSize
		}
		if listLimit > mobileKanbanMaxListRead {
			listLimit = mobileKanbanMaxListRead
		}
	}

	if st.selectedBoardID != "" && st.detailBoardID != st.selectedBoardID {
		st.detailBoardID = st.selectedBoardID
		st.detailGate = st.detailGate.Reset()
		st.detailLoadedFor = ""
		st.knownCardsRevision = 0
	}
	if st.selectedBoardID != "" {
		st.detailGate, detailTok, detailStart = st.detailGate.Begin(stamp)
		if detailStart {
			st.detailLoading = true
			st.detailErr = ""
			detailBoardID = st.selectedBoardID
		}
	}
	m.mu.Unlock()

	if listStart {
		go m.fetchMobileKanbanBoards(server, st, wsID, listIncludeArchived, listLimit, listTok)
	}
	if detailStart {
		go m.fetchMobileKanbanBoardDetail(server, st, wsID, detailBoardID, detailTok)
	}
}

func (m *Mobile) fetchMobileKanbanBoards(server *clientcore.ServerCore, st *mobileKanbanState, wsID string, includeArchived bool, limit int, tok clientcore.FetchToken) {
	ctx, cancel := context.WithTimeout(context.Background(), mobileKanbanHTTPTimeout)
	defer cancel()
	boards, nextCursor, err := server.ListKanbanBoards(ctx, wsID, includeArchived, "", limit)
	m.onMain(func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.kanbanByWS[wsID] != st {
			return
		}
		nextGate, apply := st.listGate.Done(tok)
		st.listGate = nextGate
		if !apply {
			return
		}
		st.boardsLoading = false
		if err != nil {
			st.boardsErr = msgNow("kanban.loadFailed", nil)
			return
		}
		st.boardsErr = ""
		st.boards = boards
		st.boardsCursor = nextCursor
		st.boardsHasMore = nextCursor != ""

		if st.selectedBoardID == "" {
			if len(boards) > 0 {
				m.setKanbanSelectedBoardLocked(st, string(boards[0].ID), false)
			}
		} else {
			found := false
			for _, b := range boards {
				if string(b.ID) == st.selectedBoardID {
					found = true
					break
				}
			}
			if !found {
				// Keep the currently open board mounted even if archived on
				// another client while Show archived is off (§7.1). Detail
				// arbitrates: 200 archived keeps it read-only; 404 deleted
				// clears selection and falls back via the list.
				st.detailGate = st.detailGate.Reset()
			}
		}
	})
}

func (m *Mobile) loadMoreMobileKanbanBoards(server *clientcore.ServerCore, wsID string) {
	m.mu.Lock()
	st := m.kanbanStateLocked(wsID)
	if !st.boardsHasMore || st.boardsLoadingMore || st.boardsLoading {
		m.mu.Unlock()
		return
	}
	st.boardsLoadingMore = true
	cursor := st.boardsCursor
	includeArchived := st.showArchived
	moreGen := st.moreGen
	m.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), mobileKanbanHTTPTimeout)
		defer cancel()
		boards, nextCursor, err := server.ListKanbanBoards(ctx, wsID, includeArchived, cursor, mobileKanbanPageSize)
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			cur := m.kanbanByWS[wsID]
			if cur != st || st.moreGen != moreGen {
				return
			}
			st.boardsLoadingMore = false
			if err != nil {
				return
			}
			seen := make(map[string]bool, len(st.boards)+len(boards))
			for _, b := range st.boards {
				seen[string(b.ID)] = true
			}
			for _, b := range boards {
				if !seen[string(b.ID)] {
					seen[string(b.ID)] = true
					st.boards = append(st.boards, b)
				}
			}
			st.boardsCursor = nextCursor
			st.boardsHasMore = nextCursor != ""
		})
	}()
}

func (m *Mobile) fetchMobileKanbanBoardDetail(server *clientcore.ServerCore, st *mobileKanbanState, wsID, boardID string, tok clientcore.FetchToken) {
	ctx, cancel := context.WithTimeout(context.Background(), mobileKanbanHTTPTimeout)
	defer cancel()
	board, cards, err := server.GetKanbanBoard(ctx, wsID, boardID)
	m.onMain(func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.kanbanByWS[wsID] != st {
			return
		}
		nextGate, apply := st.detailGate.Done(tok)
		st.detailGate = nextGate
		if !apply {
			return
		}
		st.detailLoading = false
		if err != nil {
			if clientcore.KanbanHTTPStatus(err) == 404 {
				if st.selectedBoardID == boardID {
					m.clearKanbanHighlightLocked(st)
					m.setKanbanSelectedBoardLocked(st, "", false)
					st.explicitBoard = false
					st.listGate = st.listGate.Reset()
					if st.mode == mobileKanbanModeCardForm || st.mode == mobileKanbanModeBoardForm {
						st.mode = mobileKanbanModeBoard
						st.boardFormDraft = nil
						st.cardFormDraft = nil
					}
					m.queueKanbanToast("kanban.boardDeletedToast", "info")
				}
				return
			}
			st.detailErr = msgNow("kanban.loadFailed", nil)
			return
		}
		st.detailErr = ""
		st.detailLoadedFor = boardID
		if st.selectedBoardID != boardID {
			return
		}
		st.board = board
		if st.cardsRevByBoard == nil {
			st.cardsRevByBoard = map[string]int64{}
		}
		if !mobileKanbanHasPendingMoveForBoard(st.pendingMoves, boardID) {
			st.cardsRevByBoard[boardID] = board.CardsRevision
		}
		if st.selectedBoardID == boardID {
			st.knownCardsRevision = board.CardsRevision
		}
		st.confirmedCards = append([]clientcore.KanbanCard(nil), cards...)
		st.confirmedCardsBoardID = boardID
		nextCards := append([]clientcore.KanbanCard(nil), cards...)
		for _, p := range st.pendingMoves {
			if moved, ok := applyMobileKanbanMove(nextCards, p.cardID, p.status, p.beforeID); ok {
				nextCards = moved
			}
		}
		st.cards = nextCards

		if st.cardFormDraft != nil && st.cardFormDraft.Editing && !st.cardFormDraft.ReadOnly &&
			st.cardFormBoardID == boardID {
			for _, card := range cards {
				if string(card.ID) == st.cardFormCardID {
					if card.Revision != st.cardFormBaseRevision {
						st.cardFormDraft.Conflict = true
					}
					break
				}
			}
		}
	})
}

// --- Optimistic move serial queue ---

func (m *Mobile) commitMobileKanbanMove(wsID, cardID string, status clientcore.KanbanCardStatus, beforeID string) {
	server, _, ok := m.activeServer()
	if !ok || server == nil {
		return
	}
	start := false
	m.mu.Lock()
	st := m.kanbanStateLocked(wsID)
	if st.board != nil && st.board.ArchivedAt.Set {
		m.mu.Unlock()
		return
	}
	next, changed := applyMobileKanbanMove(st.cards, cardID, status, beforeID)
	if !changed {
		m.mu.Unlock()
		return
	}
	st.cards = next
	opBoardID := st.selectedBoardID
	boardRev := st.board.CardsRevision
	if st.board != nil {
		opBoardID = string(st.board.ID)
	}
	if st.cardsRevByBoard == nil {
		st.cardsRevByBoard = map[string]int64{}
	}
	if _, ok := st.cardsRevByBoard[opBoardID]; !ok {
		st.cardsRevByBoard[opBoardID] = boardRev
	}
	op := mobileKanbanMoveOp{boardID: opBoardID, cardID: cardID, status: status, beforeID: beforeID}
	upserted := false
	for i := range st.pendingMoves {
		if st.pendingMoves[i].cardID == cardID {
			st.pendingMoves[i] = op
			upserted = true
			break
		}
	}
	if !upserted {
		st.pendingMoves = append(st.pendingMoves, op)
	}
	queued := false
	for i := range st.moveQueue {
		if st.moveQueue[i].cardID == cardID {
			st.moveQueue[i] = op
			queued = true
			break
		}
	}
	if !queued {
		st.moveQueue = append(st.moveQueue, op)
	}
	if !st.moveWorker {
		st.moveWorker = true
		start = true
	}
	m.mu.Unlock()
	if start {
		go m.runMobileKanbanMoveQueue(server, st, wsID)
	}
}

func (m *Mobile) runMobileKanbanMoveQueue(server *clientcore.ServerCore, st *mobileKanbanState, wsID string) {
	for {
		m.mu.Lock()
		if m.kanbanByWS[wsID] != st || len(st.moveQueue) == 0 {
			st.moveWorker = false
			m.mu.Unlock()
			return
		}
		op := st.moveQueue[0]
		st.moveQueue = st.moveQueue[1:]
		baseRev := st.cardsRevByBoard[op.boardID]
		m.mu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), mobileKanbanHTTPTimeout)
		var beforePtr *string
		if op.beforeID != "" {
			b := op.beforeID
			beforePtr = &b
		}
		updated, cardsRev, err := server.MoveKanbanCard(ctx, wsID, op.boardID, op.cardID, baseRev, op.status, beforePtr)
		cancel()

		contCh := make(chan bool, 1)
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.kanbanByWS[wsID] != st {
				contCh <- false
				return
			}
			if st.cardsRevByBoard == nil {
				st.cardsRevByBoard = map[string]int64{}
			}
			if err != nil {
				st.moveQueue = nil
				st.pendingMoves = nil
				// Restore last server-confirmed cards immediately, before refetch.
				if st.selectedBoardID == op.boardID && st.confirmedCardsBoardID == op.boardID {
					st.cards = append([]clientcore.KanbanCard(nil), st.confirmedCards...)
				}
				delete(st.cardsRevByBoard, op.boardID)
				if st.selectedBoardID == op.boardID {
					st.detailGate = st.detailGate.Reset()
				}
				if clientcore.KanbanHTTPStatus(err) == 409 {
					m.queueKanbanToast("kanban.moveConflictToast", "error")
				} else {
					m.queueKanbanToast("kanban.mutationFailed", "error")
				}
				contCh <- false
				return
			}
			st.cardsRevByBoard[op.boardID] = cardsRev
			if op.boardID == st.selectedBoardID {
				st.knownCardsRevision = cardsRev
			}
			if updated != nil && st.confirmedCardsBoardID == op.boardID {
				st.confirmedCards = mergeMobileKanbanCard(st.confirmedCards, *updated)
			}
			if updated != nil && st.selectedBoardID == op.boardID {
				st.cards = mergeMobileKanbanCard(st.cards, *updated)
			}
			remainingForCard := false
			for _, q := range st.moveQueue {
				if q.cardID == op.cardID {
					remainingForCard = true
					break
				}
			}
			if !remainingForCard {
				kept := make([]mobileKanbanMoveOp, 0, len(st.pendingMoves))
				for _, p := range st.pendingMoves {
					if p.cardID != op.cardID {
						kept = append(kept, p)
					}
				}
				st.pendingMoves = kept
			}
			if st.selectedBoardID == op.boardID {
				nextCards := st.cards
				for _, p := range st.pendingMoves {
					if next, ok := applyMobileKanbanMove(nextCards, p.cardID, p.status, p.beforeID); ok {
						nextCards = next
					}
				}
				st.cards = nextCards
			}
			contCh <- true
		})
		if cont := <-contCh; !cont {
			m.mu.Lock()
			if m.kanbanByWS[wsID] == st {
				st.moveWorker = false
			}
			m.mu.Unlock()
			return
		}
	}
}

// --- Board mutations and form submissions ---

func (m *Mobile) kanbanPickBoard(wsID, boardID string) {
	m.mu.Lock()
	st := m.kanbanStateLocked(wsID)
	m.setKanbanSelectedBoardLocked(st, boardID, true)
	m.clearKanbanHighlightLocked(st)
	st.mode = mobileKanbanModeBoard
	st.boardFormDraft = nil
	st.cardFormDraft = nil
	m.mu.Unlock()
}

func (m *Mobile) kanbanOpenNewBoard(wsID string) {
	m.mu.Lock()
	st := m.kanbanStateLocked(wsID)
	st.mode = mobileKanbanModeBoardForm
	st.prevMode = mobileKanbanModeBoard
	st.boardFormDraft = &clientui.KanbanBoardFormDraft{Editing: false}
	st.boardFormTargetID = ""
	st.boardFormBaseRevision = 0
	m.mu.Unlock()
}

func (m *Mobile) kanbanOpenRenameBoard(wsID string) {
	m.mu.Lock()
	st := m.kanbanStateLocked(wsID)
	if st.board == nil || st.board.ArchivedAt.Set || st.selectedBoardID == "" {
		m.mu.Unlock()
		return
	}
	st.boardFormDraft = &clientui.KanbanBoardFormDraft{Editing: true, Name: st.board.Name}
	st.boardFormTargetID = st.selectedBoardID
	st.boardFormBaseRevision = st.board.Revision
	st.prevMode = mobileKanbanModeBoard
	st.mode = mobileKanbanModeBoardForm
	m.mu.Unlock()
}

func (m *Mobile) kanbanOpenArchiveToggleBoard(wsID string, archive bool) {
	server, _, ok := m.activeServer()
	if !ok || server == nil {
		return
	}
	m.mu.Lock()
	st := m.kanbanStateLocked(wsID)
	if st.board == nil || string(st.board.ID) != st.selectedBoardID {
		m.mu.Unlock()
		return
	}
	boardID := st.selectedBoardID
	baseRev := st.board.Revision
	m.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), mobileKanbanHTTPTimeout)
		defer cancel()
		updated, err := server.UpdateKanbanBoard(ctx, wsID, boardID, baseRev, nil, &archive)
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			cur := m.kanbanByWS[wsID]
			if cur == nil {
				return
			}
			if err != nil {
				m.queueKanbanToast("kanban.mutationFailed", "error")
				cur.detailGate = cur.detailGate.Reset()
				cur.listGate = cur.listGate.Reset()
				return
			}
			if updated != nil && cur.selectedBoardID == boardID {
				b := *updated
				cur.board = &b
				cur.explicitBoard = true
			}
			cur.listGate = cur.listGate.Reset()
		})
	}()
}

func (m *Mobile) kanbanOpenDeleteBoardConfirm(wsID string) {
	m.mu.Lock()
	st := m.kanbanStateLocked(wsID)
	if st.board == nil || string(st.board.ID) != st.selectedBoardID {
		m.mu.Unlock()
		return
	}
	st.confirmBoardID = st.selectedBoardID
	st.confirmName = st.board.Name
	st.confirmBaseRevision = st.board.Revision
	st.confirmBusy = false
	st.confirmErr = ""
	st.prevMode = mobileKanbanModeBoard
	st.mode = mobileKanbanModeConfirmDeleteBoard
	m.mu.Unlock()
}

func (m *Mobile) kanbanConfirmDeleteBoard(wsID string) {
	server, _, ok := m.activeServer()
	if !ok || server == nil {
		return
	}
	m.mu.Lock()
	st := m.kanbanStateLocked(wsID)
	if st.mode != mobileKanbanModeConfirmDeleteBoard || st.confirmBusy {
		m.mu.Unlock()
		return
	}
	st.confirmBusy = true
	st.confirmErr = ""
	boardID := st.confirmBoardID
	m.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), mobileKanbanHTTPTimeout)
		defer cancel()
		err := server.DeleteKanbanBoard(ctx, wsID, boardID)
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			cur := m.kanbanByWS[wsID]
			if cur == nil {
				return
			}
			cur.confirmBusy = false
			if err != nil && clientcore.KanbanHTTPStatus(err) != 404 {
				cur.confirmErr = msgNow("kanban.mutationFailed", nil)
				return
			}
			if cur.selectedBoardID == boardID {
				m.clearKanbanHighlightLocked(cur)
				m.setKanbanSelectedBoardLocked(cur, "", false)
				cur.explicitBoard = false
			}
			cur.listGate = cur.listGate.Reset()
			cur.mode = mobileKanbanModeBoard
		})
	}()
}

func (m *Mobile) submitMobileKanbanBoardForm(c *ui.Context, wsID string) {
	server, _, ok := m.activeServer()
	if !ok || server == nil {
		return
	}
	m.mu.Lock()
	st := m.kanbanStateLocked(wsID)
	draft := st.boardFormDraft
	if draft == nil || draft.Busy || draft.Conflict {
		m.mu.Unlock()
		return
	}
	name := strings.TrimSpace(draft.Name)
	if name == "" {
		draft.ErrText = msg(c, "kanban.nameRequired", nil)
		draft.FocusField = true
		m.mu.Unlock()
		return
	}
	draft.Busy = true
	draft.ErrText = ""
	editing := draft.Editing
	targetID := st.boardFormTargetID
	baseRev := st.boardFormBaseRevision
	m.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), mobileKanbanHTTPTimeout)
		defer cancel()
		var updated *clientcore.KanbanBoard
		var err error
		if editing {
			updated, err = server.UpdateKanbanBoard(ctx, wsID, targetID, baseRev, &name, nil)
		} else {
			updated, err = server.CreateKanbanBoard(ctx, wsID, name)
		}
		var conflictRev int64
		var conflictName string
		if err != nil && editing && clientcore.KanbanErrorCode(err) == "kanban_board_conflict" {
			rctx, rcancel := context.WithTimeout(context.Background(), mobileKanbanHTTPTimeout)
			fresh, _, ferr := server.GetKanbanBoard(rctx, wsID, targetID)
			rcancel()
			if ferr == nil && fresh != nil {
				conflictRev = fresh.Revision
				conflictName = fresh.Name
			}
		}
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			cur := m.kanbanByWS[wsID]
			if cur == nil {
				return
			}
			cur.listGate = cur.listGate.Reset()
			if err != nil {
				if cur.boardFormDraft != draft {
					return
				}
				draft.Busy = false
				switch clientcore.KanbanErrorCode(err) {
				case "kanban_board_conflict":
					cur.boardFormConflictRev = conflictRev
					cur.boardFormConflictName = conflictName
					draft.Conflict = true
					draft.ErrText = msgNow("kanban.updatedElsewhere", nil)
					cur.detailGate = cur.detailGate.Reset()
				case "kanban_board_archived":
					draft.ErrText = msgNow("kanban.boardArchivedToast", nil)
				default:
					draft.ErrText = msgNow("kanban.mutationFailed", nil)
				}
				return
			}
			if cur.boardFormDraft == draft {
				cur.boardFormDraft = nil
			}
			if editing {
				if updated != nil && cur.selectedBoardID == targetID {
					b := *updated
					cur.board = &b
				}
				cur.detailGate = cur.detailGate.Reset()
			} else if updated != nil {
				m.setKanbanSelectedBoardLocked(cur, string(updated.ID), true)
			}
			cur.mode = mobileKanbanModeBoard
		})
	}()
}

func (m *Mobile) kanbanOpenAddCard(wsID string, status clientui.KanbanStatus) {
	m.mu.Lock()
	st := m.kanbanStateLocked(wsID)
	if st.board == nil || string(st.board.ID) != st.selectedBoardID || st.board.ArchivedAt.Set {
		m.mu.Unlock()
		return
	}
	st.cardFormDraft = &clientui.KanbanCardFormDraft{Editing: false, Status: status}
	st.cardFormBoardID = st.selectedBoardID
	st.cardFormCardID = ""
	st.cardFormBaseRevision = 0
	st.cardFormLoadLatestPending = false
	st.prevMode = mobileKanbanModeBoard
	st.mode = mobileKanbanModeCardForm
	m.mu.Unlock()
}

func (m *Mobile) kanbanOpenCard(wsID string, card clientui.KanbanCardVM) {
	m.mu.Lock()
	st := m.kanbanStateLocked(wsID)
	if st.board == nil || string(st.board.ID) != st.selectedBoardID {
		m.mu.Unlock()
		return
	}
	readOnly := st.board.ArchivedAt.Set
	st.cardFormDraft = &clientui.KanbanCardFormDraft{
		Editing:  true,
		ReadOnly: readOnly,
		Title:    card.Title,
		Notes:    card.Notes,
		Status:   card.Status,
	}
	st.cardFormBoardID = st.selectedBoardID
	st.cardFormCardID = card.ID
	st.cardFormBaseRevision = card.Revision
	st.cardFormLoadLatestPending = false
	st.prevMode = mobileKanbanModeBoard
	st.mode = mobileKanbanModeCardForm
	m.mu.Unlock()
}

func (m *Mobile) kanbanLoadLatestCardLocked(st *mobileKanbanState) bool {
	draft := st.cardFormDraft
	if draft == nil || !draft.Editing {
		return false
	}
	for _, card := range st.cards {
		if string(card.ID) == st.cardFormCardID {
			draft.Title = card.Title
			draft.Notes = card.Notes
			draft.Status = clientui.KanbanStatus(card.Status)
			draft.Conflict = false
			draft.ErrText = ""
			st.cardFormBaseRevision = card.Revision
			st.cardFormLoadLatestPending = false
			return true
		}
	}
	st.detailGate = st.detailGate.Reset()
	st.cardFormLoadLatestPending = true
	return false
}

func (m *Mobile) kanbanOpenCardDeleteConfirm(wsID string) {
	m.mu.Lock()
	st := m.kanbanStateLocked(wsID)
	draft := st.cardFormDraft
	if draft == nil || draft.ReadOnly {
		m.mu.Unlock()
		return
	}
	st.confirmCardID = st.cardFormCardID
	st.confirmName = draft.Title
	st.confirmBaseRevision = st.cardFormBaseRevision
	st.confirmBusy = false
	st.confirmErr = ""
	st.prevMode = mobileKanbanModeCardForm
	st.mode = mobileKanbanModeConfirmDeleteCard
	m.mu.Unlock()
}

func (m *Mobile) submitMobileKanbanCardForm(c *ui.Context, wsID string) {
	server, _, ok := m.activeServer()
	if !ok || server == nil {
		return
	}
	m.mu.Lock()
	st := m.kanbanStateLocked(wsID)
	draft := st.cardFormDraft
	if draft == nil || draft.Busy || draft.ReadOnly || draft.Conflict {
		m.mu.Unlock()
		return
	}
	title := strings.TrimSpace(draft.Title)
	if title == "" {
		draft.ErrText = msg(c, "kanban.titleRequired", nil)
		draft.FocusField = true
		m.mu.Unlock()
		return
	}
	draft.Busy = true
	draft.ErrText = ""
	editing := draft.Editing
	boardID := st.cardFormBoardID
	cardID := st.cardFormCardID
	baseRev := st.cardFormBaseRevision
	notes := draft.Notes
	status := clientcore.KanbanCardStatus(draft.Status)
	if status == "" {
		status = clientcore.KanbanCardStatusTodo
	}
	m.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), mobileKanbanHTTPTimeout)
		defer cancel()
		var saved *clientcore.KanbanCard
		var cardsRev int64
		var err error
		if editing {
			saved, cardsRev, err = server.UpdateKanbanCard(ctx, wsID, boardID, cardID, baseRev, &title, &notes, &status)
		} else {
			saved, cardsRev, err = server.CreateKanbanCard(ctx, wsID, boardID, status, title, notes)
		}
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			cur := m.kanbanByWS[wsID]
			if cur == nil {
				return
			}
			if err != nil {
				if cur.cardFormDraft != draft {
					return
				}
				draft.Busy = false
				switch clientcore.KanbanErrorCode(err) {
				case "kanban_card_conflict":
					draft.Conflict = true
					cur.detailGate = cur.detailGate.Reset()
				case "kanban_board_archived":
					draft.ErrText = msgNow("kanban.boardArchivedToast", nil)
					cur.detailGate = cur.detailGate.Reset()
				default:
					draft.ErrText = msgNow("kanban.mutationFailed", nil)
				}
				return
			}
			if cur.cardsRevByBoard == nil {
				cur.cardsRevByBoard = map[string]int64{}
			}
			cur.cardsRevByBoard[boardID] = cardsRev
			if cardsRev > cur.knownCardsRevision {
				cur.knownCardsRevision = cardsRev
			}
			if saved != nil {
				if cur.confirmedCardsBoardID == boardID {
					if editing {
						cur.confirmedCards = mergeMobileKanbanCard(cur.confirmedCards, *saved)
					} else {
						cur.confirmedCards = insertMobileKanbanCardTop(cur.confirmedCards, *saved)
					}
				}
				if cur.selectedBoardID == boardID {
					if editing {
						cur.cards = mergeMobileKanbanCard(cur.cards, *saved)
					} else {
						cur.cards = insertMobileKanbanCardTop(cur.cards, *saved)
					}
				}
			}
			if cur.cardFormDraft == draft {
				cur.cardFormDraft = nil
			}
			cur.mode = mobileKanbanModeBoard
		})
	}()
}

func (m *Mobile) kanbanConfirmDeleteCard(wsID string) {
	server, _, ok := m.activeServer()
	if !ok || server == nil {
		return
	}
	m.mu.Lock()
	st := m.kanbanStateLocked(wsID)
	if st.mode != mobileKanbanModeConfirmDeleteCard || st.confirmBusy {
		m.mu.Unlock()
		return
	}
	st.confirmBusy = true
	st.confirmErr = ""
	boardID := st.cardFormBoardID
	if boardID == "" {
		boardID = st.selectedBoardID
	}
	cardID := st.confirmCardID
	baseRev := st.confirmBaseRevision
	m.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), mobileKanbanHTTPTimeout)
		defer cancel()
		err := server.DeleteKanbanCard(ctx, wsID, boardID, cardID, baseRev)
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			cur := m.kanbanByWS[wsID]
			if cur == nil {
				return
			}
			cur.confirmBusy = false
			if err != nil && clientcore.KanbanHTTPStatus(err) != 404 {
				if clientcore.KanbanHTTPStatus(err) == 409 {
					cur.mode = mobileKanbanModeBoard
					cur.cardFormDraft = nil
					cur.detailGate = cur.detailGate.Reset()
					if clientcore.KanbanErrorCode(err) == "kanban_card_conflict" {
						m.queueKanbanToast("kanban.updatedElsewhere", "info")
					} else if clientcore.KanbanErrorCode(err) == "kanban_board_archived" {
						m.queueKanbanToast("kanban.boardArchivedToast", "info")
					} else {
						m.queueKanbanToast("kanban.mutationFailed", "error")
					}
					return
				}
				cur.confirmErr = msgNow("kanban.mutationFailed", nil)
				return
			}
			kept := make([]clientcore.KanbanCard, 0, len(cur.cards))
			for _, c := range cur.cards {
				if string(c.ID) != cardID {
					kept = append(kept, c)
				}
			}
			cur.cards = kept
			cur.cardFormDraft = nil
			cur.mode = mobileKanbanModeBoard
			cur.detailGate = cur.detailGate.Reset()
		})
	}()
}

// --- Search ---

func (m *Mobile) kanbanOpenSearch(wsID string) {
	m.mu.Lock()
	st := m.kanbanStateLocked(wsID)
	if st.searchAppliedKey == "" && strings.TrimSpace(st.searchQuery) == "" {
		st.searchAppliedKey = kanbanSearchKey("", st.showArchived)
	}
	st.searchSelected = -1
	st.mode = mobileKanbanModeSearch
	m.mu.Unlock()
}

// Caller holds m.mu. Must be called outside m.mu after launch decision or
// directly while holding m.mu (spawning a goroutine never blocks).
func (m *Mobile) launchMobileKanbanSearchLocked(server *clientcore.ServerCore, st *mobileKanbanState, wsID, query string, appendPage bool) {
	key := kanbanSearchKey(query, st.showArchived)
	cursor := ""
	if appendPage {
		if !st.searchHasMore || st.searchLoadingMore {
			return
		}
		cursor = st.searchCursor
		st.searchLoadingMore = true
	} else {
		if query == "" {
			st.searchInFlight = false
			st.searchItems = nil
			st.searchCursor = ""
			st.searchHasMore = false
			st.searchErr = ""
			st.searchDirty = false
			st.searchAppliedKey = key
			return
		}
		if st.searchCancel != nil {
			st.searchCancel()
		}
		st.searchGen++
		st.searchInFlight = true
		st.searchErr = ""
		st.searchDirty = false
		st.searchAppliedKey = key
	}
	st.searchCancel = nil

	gen := st.searchGen
	ctx, cancel := context.WithTimeout(context.Background(), mobileKanbanHTTPTimeout)
	st.searchCancel = cancel
	limit := mobileKanbanPageSize
	showArchived := st.showArchived
	if !appendPage {
		st.searchLoadingMore = false
	}
	go func() {
		defer cancel()
		hits, nextCursor, err := server.SearchKanbanCards(ctx, wsID, query, showArchived, cursor, limit)
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			cur := m.kanbanByWS[wsID]
			if cur != st || gen != st.searchGen {
				return
			}
			if appendPage {
				st.searchLoadingMore = false
			} else {
				st.searchInFlight = false
			}
			if err != nil {
				if appendPage {
					return
				}
				st.searchErr = msgNow("kanban.loadFailed", nil)
				return
			}
			items := make([]clientui.KanbanSearchHitVM, 0, len(hits))
			for _, h := range hits {
				boardID := ""
				if len(h.Card.BoardID) > 0 {
					boardID = string(h.Card.BoardID)
				}
				items = append(items, clientui.KanbanSearchHitVM{
					Card:          kanbanMobileCardVM(h.Card),
					BoardID:       boardID,
					BoardName:     h.BoardName,
					BoardArchived: h.BoardArchivedAt.Set,
				})
			}
			if appendPage {
				seen := make(map[string]bool, len(st.searchItems)+len(items))
				for _, it := range st.searchItems {
					seen[it.Card.ID] = true
				}
				for _, it := range items {
					if !seen[it.Card.ID] {
						seen[it.Card.ID] = true
						st.searchItems = append(st.searchItems, it)
					}
				}
			} else {
				st.searchItems = items
			}
			st.searchCursor = nextCursor
			st.searchHasMore = nextCursor != ""
		})
	}()
}

// openKanbanSearchHit jumps from a search hit into the current singleton
// Kanban tab without touching the workspace's shared showArchived filter.
func (m *Mobile) openKanbanSearchHit(wsID string, hit clientui.KanbanSearchHitVM) {
	m.mu.Lock()
	st := m.kanbanStateLocked(wsID)
	m.cancelKanbanSearchLocked(st)
	st.searchDirty = false
	st.searchAppliedKey = kanbanSearchKey(st.searchQuery, st.showArchived)
	st.boardFormDraft = nil
	st.cardFormDraft = nil
	st.mode = mobileKanbanModeBoard
	m.setKanbanSelectedBoardLocked(st, hit.BoardID, true)
	// Even when jumping within the already-selected board, force one fresh
	// detail read so a card deleted since the search hit is caught.
	st.detailGate = st.detailGate.Reset()
	st.detailLoadedFor = ""
	st.revealCardID = hit.Card.ID
	st.revealSeq++
	st.jumpSeq++
	st.hlBoardID = hit.BoardID
	st.hlCardID = hit.Card.ID
	st.hlStartedSeq = 0
	st.hlStartedAt = time.Time{}
	m.mu.Unlock()
}

// --- Rendering ---

type mobileKanbanRenderSnapshot struct {
	mode           string
	showArchived   *bool
	selectorOpen   *bool
	actionsOpen    *bool
	boardOptions   []clientui.KanbanBoardOption
	boardsHasMore  bool
	boardsLoading  bool
	boardsErr      string
	detailErr      string
	selectedID     string
	selectedName   string
	boardVM        clientui.KanbanBoardVM
	hasBoard       bool
	cardsVM        []clientui.KanbanCardVM
	highlightID    string
	revealCardID   string
	revealSeq      uint64
	boardDraft     *clientui.KanbanBoardFormDraft
	cardDraft      *clientui.KanbanCardFormDraft
	confirmName    string
	confirmBusy    bool
	confirmErr     string
	searchItems    []clientui.KanbanSearchHitVM
	searchInFlight bool
	searchErr      string
	searchHasMore  bool
	searchSelected int
}

func (m *Mobile) kanbanPanelBody(c *ui.Context, width float32) {
	root := ui.Column(c.Key("mobile-kanban")).FillWidth().Grow(1).MinHeight(0)
	root.Children(func() {
		server, _, ok := m.activeServer()
		wsID := m.panelWorkspace()
		if !ok || !m.kanbanLauncherEnabled(server, wsID) {
			ui.Column(c.Key("mobile-kanban-gated")).Grow(1).MinHeight(0).FillWidth()
			return
		}

		// Workspace switch: leave any previous workspace's Kanban in board mode
		// and cancel its in-flight search.
		m.mu.Lock()
		if m.kanbanLastWS != wsID {
			if prev := m.kanbanByWS[m.kanbanLastWS]; prev != nil {
				m.cancelKanbanSearchLocked(prev)
				prev.mode = mobileKanbanModeBoard
				prev.boardFormDraft = nil
				prev.cardFormDraft = nil
			}
			m.kanbanLastWS = wsID
		}
		st := m.kanbanStateLocked(wsID)
		if st.server != nil && st.server != server {
			st = newMobileKanbanState(server)
			m.kanbanByWS[wsID] = st
		}
		st.server = server
		m.mu.Unlock()

		m.syncKanbanPanelFetches(c, st, server, wsID)

		var s mobileKanbanRenderSnapshot
		m.mu.Lock()
		if st.cardFormLoadLatestPending && st.mode == mobileKanbanModeCardForm {
			m.kanbanLoadLatestCardLocked(st)
		}

		// Highlight bookkeeping on the frame clock (no wall-clock timers).
		now := c.Now()
		highlightID := ""
		if st.hlCardID != "" && st.board != nil && string(st.board.ID) == st.hlBoardID &&
			st.detailLoadedFor == st.hlBoardID {
			found := false
			for _, card := range st.cards {
				if string(card.ID) == st.hlCardID {
					found = true
					break
				}
			}
			if !found {
				st.hlCardID = ""
				st.hlBoardID = ""
				st.revealCardID = ""
				m.queueKanbanToast("kanban.cardDeletedToast", "info")
			} else {
				if st.hlStartedSeq != st.jumpSeq || st.hlStartedAt.IsZero() {
					st.hlStartedSeq = st.jumpSeq
					st.hlStartedAt = now
				}
				remaining := clientui.KanbanHighlightWindow - now.Sub(st.hlStartedAt)
				if remaining > 0 {
					highlightID = st.hlCardID
					c.After(remaining)
				} else {
					st.hlCardID = ""
					st.hlBoardID = ""
				}
			}
		}

		s.mode = st.mode
		s.showArchived = &st.showArchived
		s.selectorOpen = &st.selectorOpen
		s.actionsOpen = &st.actionsOpen
		for _, b := range st.boards {
			archived := b.ArchivedAt.Set
			if archived && !st.showArchived {
				continue
			}
			s.boardOptions = append(s.boardOptions, clientui.KanbanBoardOption{
				ID: string(b.ID), Name: b.Name, Archived: archived,
			})
		}
		s.boardsHasMore = st.boardsHasMore
		s.boardsLoading = st.boardsLoading || st.boardsLoadingMore
		s.boardsErr = st.boardsErr
		s.detailErr = st.detailErr
		s.selectedID = st.selectedBoardID
		for _, b := range st.boards {
			if string(b.ID) == st.selectedBoardID {
				s.selectedName = b.Name
				break
			}
		}
		if st.board != nil && string(st.board.ID) == st.selectedBoardID {
			s.boardVM = kanbanMobileBoardVM(*st.board)
			s.hasBoard = true
			if s.selectedName == "" {
				s.selectedName = st.board.Name
			}
		} else if s.selectedID != "" {
			// Hide add-card actions and stale cards until this board's detail lands.
			s.boardVM = clientui.KanbanBoardVM{ID: s.selectedID, Name: s.selectedName, Archived: true}
		}
		s.cardsVM = kanbanMobileCardVMs(st.cards)
		s.highlightID = highlightID
		s.revealCardID = st.revealCardID
		s.revealSeq = st.revealSeq
		s.boardDraft = st.boardFormDraft
		s.cardDraft = st.cardFormDraft
		s.confirmName = st.confirmName
		s.confirmBusy = st.confirmBusy
		s.confirmErr = st.confirmErr
		s.searchItems = append([]clientui.KanbanSearchHitVM(nil), st.searchItems...)
		s.searchInFlight = st.searchInFlight
		s.searchErr = st.searchErr
		s.searchHasMore = st.searchHasMore
		s.searchSelected = st.searchSelected
		m.mu.Unlock()

		switch s.mode {
		case mobileKanbanModeBoardForm:
			m.kanbanBoardFormView(c, wsID, s.boardDraft)
		case mobileKanbanModeCardForm:
			m.kanbanCardFormView(c, wsID, s)
		case mobileKanbanModeSearch:
			m.kanbanSearchView(c, st, server, wsID, s.searchSelected)
		case mobileKanbanModeConfirmDeleteBoard, mobileKanbanModeConfirmDeleteCard:
			m.kanbanConfirmView(c, wsID, s.mode, s.confirmName, s.confirmBusy, s.confirmErr)
		default:
			m.kanbanBoardView(c, server, st, wsID, width, s)
		}
	})
}

func (m *Mobile) kanbanContentWidth(c *ui.Context, width float32) float32 {
	if width > 0 {
		return width
	}
	winW, _ := c.Size()
	return winW - 16
}

func (m *Mobile) kanbanSubBar(c *ui.Context, wsID, title string) {
	scale := clientui.TextScale(c)
	t := c.Theme()
	bar := ui.Row(c.Key("mobile-kanban-subbar")).FillWidth().Height(44).Shrink(0).
		Padding(0, 8).Gap(8).AlignItems(ui.Center)
	bar.Children(func() {
		back := clientui.TouchButton(c, clientui.TouchButtonOptions{
			Key:   "mobile-kanban-back",
			Label: msg(c, "common.back", nil),
			Icon:  icons.ChevronLeft,
		})
		if back.Clicked() {
			m.kanbanStepBack(wsID)
		}
		ui.Text(c, title).FontSize(16 * scale).FontWeight(600).TextColor(t.Text).
			Grow(1).MinWidth(0).SingleLine()
	})
}

func (m *Mobile) kanbanBoardView(c *ui.Context, server *clientcore.ServerCore, st *mobileKanbanState, wsID string, width float32, s mobileKanbanRenderSnapshot) {
	m.mu.Lock()
	focusSearchBtn := st.focusToolbarSearch
	st.focusToolbarSearch = false
	m.mu.Unlock()
	scale := clientui.TextScale(c)
	t := c.Theme()
	col := ui.Column(c.Key("mobile-kanban-board-view")).FillWidth().Grow(1).MinHeight(0)
	col.Children(func() {
		clientui.KanbanToolbar(c, clientui.KanbanToolbarOptions{
			KeyPrefix:             "mobile-kanban-toolbar",
			Touch:                 true,
			FocusSearch:           focusSearchBtn,
			SelectorOpen:          s.selectorOpen,
			ActionsOpen:           s.actionsOpen,
			ShowArchived:          s.showArchived,
			Boards:                s.boardOptions,
			HasMoreBoards:         s.boardsHasMore,
			BoardsLoading:         s.boardsLoading,
			SelectedBoardID:       s.selectedID,
			SelectedBoardName:     s.selectedName,
			HasSelectedBoard:      s.selectedID != "",
			SelectedBoardArchived: s.hasBoard && s.boardVM.Archived,
			OnPickBoard:           func(id string) { m.kanbanPickBoard(wsID, id) },
			OnNewBoard:            func() { m.kanbanOpenNewBoard(wsID) },
			OnLoadMoreBoards:      func() { m.loadMoreMobileKanbanBoards(server, wsID) },
			OnOpenSearch:          func() { m.kanbanOpenSearch(wsID) },
			OnRenameBoard:         func() { m.kanbanOpenRenameBoard(wsID) },
			OnArchiveBoard:        func() { m.kanbanOpenArchiveToggleBoard(wsID, true) },
			OnUnarchiveBoard:      func() { m.kanbanOpenArchiveToggleBoard(wsID, false) },
			OnDeleteBoard:         func() { m.kanbanOpenDeleteBoardConfirm(wsID) },
		})

		content := ui.Column(c.Key("mobile-kanban-board-content")).FillWidth().Grow(1).MinHeight(0)
		content.Children(func() {
			contentW := m.kanbanContentWidth(c, width)
			if s.selectedID == "" {
				if s.boardsLoading && len(s.boardOptions) == 0 {
					// Initial load: three quiet columns immediately, no actions until ready.
					clientui.KanbanBoardBody(c, clientui.KanbanBoardViewOptions{
						KeyPrefix: "mobile-kanban-board",
						State:     st.viewState,
						Width:     contentW,
						Touch:     true,
						Board:     clientui.KanbanBoardVM{Archived: true},
					})
					return
				}
				if s.boardsErr != "" {
					box := ui.Column(c).FillWidth().Grow(1).Padding(16).Gap(8).AlignItems(ui.Center).Justify(ui.Center)
					box.Children(func() {
						ui.Text(c, s.boardsErr).FontSize(14 * scale).TextColor(t.TextMuted)
						retry := clientui.TouchButton(c, clientui.TouchButtonOptions{
							Key:   "mobile-kanban-list-retry",
							Label: msg(c, "kanban.retry", nil),
						})
						if retry.Clicked() {
							m.mu.Lock()
							if cur := m.kanbanStateLocked(wsID); cur != nil {
								cur.listGate = cur.listGate.Reset()
							}
							m.mu.Unlock()
						}
					})
					return
				}
				m.mu.Lock()
				showArchivedVal := st.showArchived
				m.mu.Unlock()
				clientui.KanbanNoBoardsState(c, true, !showArchivedVal,
					func() { m.kanbanOpenNewBoard(wsID) },
					func() {
						m.mu.Lock()
						st.showArchived = true
						st.appliedShowArchived = true
						st.listGate = st.listGate.Reset()
						m.mu.Unlock()
					})
				return
			}

			boardVM := s.boardVM
			cards := s.cardsVM
			if !s.hasBoard {
				boardVM = clientui.KanbanBoardVM{ID: s.selectedID, Archived: true}
				cards = nil
			}
			if s.detailErr != "" {
				errRow := ui.Row(c.Key("mobile-kanban-detail-err-row")).FillWidth().Height(44).Shrink(0).
					Padding(0, 8).Gap(8).AlignItems(ui.Center)
				var detailRetry bool
				errRow.Children(func() {
					ui.Text(c, s.detailErr).FontSize(12 * scale).TextColor(t.Danger).Role(ui.RoleAlert).
						Grow(1).MinWidth(0).SingleLine()
					retry := clientui.TouchButton(c, clientui.TouchButtonOptions{
						Key:   "mobile-kanban-detail-retry",
						Label: msg(c, "kanban.retry", nil),
					})
					if retry.Clicked() {
						detailRetry = true
					}
				})
				if detailRetry {
					m.mu.Lock()
					if cur := m.kanbanStateLocked(wsID); cur != nil {
						cur.detailGate = cur.detailGate.Reset()
					}
					m.mu.Unlock()
				}
			}
			clientui.KanbanBoardBody(c, clientui.KanbanBoardViewOptions{
				KeyPrefix:       "mobile-kanban-board",
				State:           st.viewState,
				Width:           contentW,
				Touch:           true,
				Board:           boardVM,
				Cards:           cards,
				HighlightCardID: s.highlightID,
				RevealCardID:    s.revealCardID,
				RevealSeq:       s.revealSeq,
				OnAddCard: func(status clientui.KanbanStatus) {
					m.kanbanOpenAddCard(wsID, status)
				},
				OnOpenCard: func(card clientui.KanbanCardVM) {
					m.kanbanOpenCard(wsID, card)
				},
				OnMoveCard: func(cardID string, target clientui.KanbanStatus, beforeID string) {
					m.commitMobileKanbanMove(wsID, cardID, clientcore.KanbanCardStatus(target), beforeID)
				},
				OnCardMenu: func(card clientui.KanbanCardVM) {
					m.kanbanOpenCard(wsID, card)
				},
			})
		})
	})
}

func (m *Mobile) kanbanBoardFormView(c *ui.Context, wsID string, draft *clientui.KanbanBoardFormDraft) {
	if draft == nil {
		ui.Column(c.Key("mobile-kanban-board-form-missing")).Grow(1).MinHeight(0).FillWidth()
		return
	}
	title := msg(c, "kanban.newBoard", nil)
	if draft.Editing {
		title = msg(c, "kanban.renameBoard", nil)
	}
	action := clientui.KanbanFormFooterNone
	root := ui.Column(c.Key("mobile-kanban-board-form-view")).FillWidth().Grow(1).MinHeight(0)
	root.Children(func() {
		m.kanbanSubBar(c, wsID, title)
		scrollBox := ui.Column(c).FillWidth().Grow(1).MinHeight(0)
		scrollBox.Children(func() {
			ui.Scroll(c.Key("mobile-kanban-board-form-scroll")).Grow(1).MinHeight(0).FillWidth().Children(func() {
				ui.Column(c).FillWidth().Padding(8, 16).Children(func() {
					clientui.KanbanBoardFormBody(c, clientui.KanbanBoardFormOptions{
						KeyPrefix: "mobile-kanban-board-form",
						Draft:     draft,
						Touch:     true,
					})
				})
			})
		})
		footer := ui.Row(c.Key("mobile-kanban-board-form-footer-wrap")).FillWidth().Shrink(0).Padding(8, 16)
		footer.Children(func() {
			action = clientui.KanbanBoardFormFooter(c, "mobile-kanban-board-form", draft)
		})
	})
	switch action {
	case clientui.KanbanFormFooterSave:
		m.submitMobileKanbanBoardForm(c, wsID)
	case clientui.KanbanFormFooterCancel:
		m.kanbanStepBack(wsID)
	case clientui.KanbanFormFooterLoadLatest:
		m.mu.Lock()
		if st := m.kanbanStateLocked(wsID); st != nil && draft.Conflict {
			if st.boardFormConflictRev != 0 {
				st.boardFormBaseRevision = st.boardFormConflictRev
			}
			draft.Name = st.boardFormConflictName
			draft.Conflict = false
			draft.ErrText = ""
		}
		m.mu.Unlock()
	}
}

func (m *Mobile) kanbanCardFormView(c *ui.Context, wsID string, s mobileKanbanRenderSnapshot) {
	draft := s.cardDraft
	if draft == nil {
		ui.Column(c.Key("mobile-kanban-card-form-missing")).Grow(1).MinHeight(0).FillWidth()
		return
	}
	title := msg(c, "kanban.addCard", nil)
	switch {
	case draft.ReadOnly:
		title = msg(c, "kanban.viewCard", nil)
	case draft.Editing:
		title = msg(c, "kanban.editCard", nil)
	}
	action := clientui.KanbanFormFooterNone
	root := ui.Column(c.Key("mobile-kanban-card-form-view")).FillWidth().Grow(1).MinHeight(0)
	root.Children(func() {
		m.kanbanSubBar(c, wsID, title)
		scrollBox := ui.Column(c).FillWidth().Grow(1).MinHeight(0)
		scrollBox.Children(func() {
			ui.Scroll(c.Key("mobile-kanban-card-form-scroll")).Grow(1).MinHeight(0).FillWidth().Children(func() {
				ui.Column(c).FillWidth().Padding(8, 16).Gap(8).Children(func() {
					clientui.KanbanCardFormBody(c, clientui.KanbanCardFormOptions{
						KeyPrefix: "mobile-kanban-card-form",
						Draft:     draft,
						Touch:     true,
					})
				})
			})
		})
		footer := ui.Row(c.Key("mobile-kanban-card-form-footer-wrap")).FillWidth().Shrink(0).Padding(8, 16)
		footer.Children(func() {
			action = clientui.KanbanCardFormFooter(c, "mobile-kanban-card-form", draft)
		})
	})

	switch action {
	case clientui.KanbanFormFooterSave:
		m.submitMobileKanbanCardForm(c, wsID)
	case clientui.KanbanFormFooterCancel:
		m.kanbanStepBack(wsID)
	case clientui.KanbanFormFooterDelete:
		m.kanbanOpenCardDeleteConfirm(wsID)
	case clientui.KanbanFormFooterLoadLatest:
		m.mu.Lock()
		if st := m.kanbanStateLocked(wsID); st != nil {
			m.kanbanLoadLatestCardLocked(st)
		}
		m.mu.Unlock()
	}
}

func (m *Mobile) kanbanSearchView(c *ui.Context, st *mobileKanbanState, server *clientcore.ServerCore, wsID string, selected int) {
	m.mu.Lock()
	key := kanbanSearchKey(st.searchQuery, st.showArchived)
	if !st.searchDirty && key != st.searchAppliedKey {
		st.searchDirty = true
		st.searchDirtyAt = c.Now()
		if st.searchCancel != nil {
			st.searchCancel()
			st.searchCancel = nil
		}
		st.searchGen++
		st.searchInFlight = false
		st.searchLoadingMore = false
	}
	afterDur := time.Duration(-1)
	if st.searchDirty {
		rem := mobileKanbanDebounce - c.Now().Sub(st.searchDirtyAt)
		if rem > 0 {
			afterDur = rem
		} else {
			m.launchMobileKanbanSearchLocked(server, st, wsID, strings.TrimSpace(st.searchQuery), false)
		}
	}
	queryPtr := &st.searchQuery
	showArchivedPtr := &st.showArchived
	items := append([]clientui.KanbanSearchHitVM(nil), st.searchItems...)
	inFlight := st.searchInFlight
	errText := st.searchErr
	hasMore := st.searchHasMore
	searchDirty := st.searchDirty
	if selected < 0 {
		selected = -1
	}
	m.mu.Unlock()
	if afterDur >= 0 {
		c.After(afterDur)
	}

	searchLabel := msg(c, "kanban.searchCards", nil)
	root := ui.Column(c.Key("mobile-kanban-search-view")).FillWidth().Grow(1).MinHeight(0)
	root.Children(func() {
		m.kanbanSubBar(c, wsID, searchLabel)
		ui.Column(c.Key("mobile-kanban-search-input-wrap")).FillWidth().Shrink(0).Padding(4, 8).Children(func() {
			clientui.SearchField(c, clientui.SearchFieldOptions{
				Key:         "mobile-kanban-search-query",
				Query:       queryPtr,
				Label:       searchLabel,
				Placeholder: searchLabel,
				Density:     clientui.DensityComfortable,
			})
		})
		ui.Column(c.Key("mobile-kanban-search-filter-wrap")).FillWidth().Shrink(0).Padding(0, 8).Children(func() {
			clientui.KanbanArchivedFilterRow(c, "mobile-kanban-search-filter", showArchivedPtr, true)
		})
		ui.Column(c.Key("mobile-kanban-search-results-box")).Grow(1).MinHeight(0).FillWidth().Children(func() {
			ui.Scroll(c.Key("mobile-kanban-search-results-scroll")).Grow(1).MinHeight(0).FillWidth().Children(func() {
				ui.Column(c).FillWidth().Padding(4, 8).Children(func() {
					clientui.KanbanSearchResultsBody(c, clientui.KanbanSearchResultsOptions{
						KeyPrefix:     "mobile-kanban-search",
						Items:         items,
						Query:         strings.TrimSpace(*queryPtr),
						SelectedIndex: selected,
						Loading:       inFlight,
						ErrText:       errText,
						Touch:         true,
						ShowEmpty:     strings.TrimSpace(*queryPtr) != "" && !searchDirty && !inFlight,
						HasMore:       hasMore,
						OnSelect: func(index int) {
							if index >= 0 && index < len(items) {
								m.openKanbanSearchHit(wsID, items[index])
							}
						},
						OnRetry: func() {
							m.mu.Lock()
							m.launchMobileKanbanSearchLocked(server, st, wsID, strings.TrimSpace(st.searchQuery), false)
							m.mu.Unlock()
						},
						OnLoadMore: func() {
							m.mu.Lock()
							m.launchMobileKanbanSearchLocked(server, st, wsID, strings.TrimSpace(st.searchQuery), true)
							m.mu.Unlock()
						},
					})
				})
			})
		})
	})
}

func (m *Mobile) kanbanConfirmView(c *ui.Context, wsID, mode, name string, busy bool, errText string) {
	scale := clientui.TextScale(c)
	t := c.Theme()
	isBoard := mode == mobileKanbanModeConfirmDeleteBoard

	confirmLabel := msg(c, "kanban.deleteCard", nil)
	var titleText string
	if isBoard {
		titleText = msg(c, "kanban.deleteBoardConfirmTitle", map[string]any{"name": name})
		confirmLabel = msg(c, "kanban.deleteBoard", nil)
	} else {
		titleText = msg(c, "kanban.deleteCardConfirmTitle", map[string]any{"title": name})
	}
	barTitle := confirmLabel

	cancelClick, confirmClick := false, false
	root := ui.Column(c.Key("mobile-kanban-confirm-view")).FillWidth().Grow(1).MinHeight(0)
	root.Children(func() {
		m.kanbanSubBar(c, wsID, barTitle)
		body := ui.Column(c).Grow(1).MinHeight(0).FillWidth().Padding(16).Gap(8)
		body.Children(func() {
			ui.Text(c, titleText).FontSize(16 * scale).FontWeight(600).TextColor(t.Text).FillWidth()
			var bodyText string
			if isBoard {
				bodyText = msg(c, "kanban.deleteBoardConfirmBody", nil)
			} else {
				bodyText = msg(c, "kanban.deleteCardConfirmBody", nil)
			}
			ui.Text(c, bodyText).FontSize(16 * scale).TextColor(t.TextMuted).FillWidth()
			if errText != "" {
				ui.Text(c, errText).FontSize(12 * scale).TextColor(t.Danger).Role(ui.RoleAlert).FillWidth()
			}
		})
		footer := ui.Row(c.Key("mobile-kanban-confirm-footer")).FillWidth().Shrink(0).Gap(8).Justify(ui.End).Padding(8, 16)
		footer.Children(func() {
			cancel := clientui.TouchButton(c, clientui.TouchButtonOptions{
				Key:      "mobile-kanban-confirm-cancel",
				Label:    msg(c, "common.cancel", nil),
				Disabled: busy,
			})
			if cancel.Clicked() {
				cancelClick = true
			}
			del := clientui.TouchButton(c, clientui.TouchButtonOptions{
				Key:         "mobile-kanban-confirm-delete",
				Label:       confirmLabel,
				Destructive: true,
				Disabled:    busy,
			})
			if del.Clicked() {
				confirmClick = true
			}
		})
	})

	if cancelClick {
		m.kanbanStepBack(wsID)
	}
	if confirmClick {
		if isBoard {
			m.kanbanConfirmDeleteBoard(wsID)
		} else {
			m.kanbanConfirmDeleteCard(wsID)
		}
	}
}

// mobileKanbanHasPendingMoveForBoard reports whether queue contains any op
// (queued or currently on the wire) for boardID.
func mobileKanbanHasPendingMoveForBoard(queue []mobileKanbanMoveOp, boardID string) bool {
	for _, op := range queue {
		if op.boardID == boardID {
			return true
		}
	}
	return false
}
