package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"image/color"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// kanbanFixture is a stateful wire fake mirroring the daemon's Kanban routes:
// fractional position strings, board cardsRevision CAS, card revision CAS,
// board-level archive read-only refusals, and includeArchived list/search
// filtering. Real fractional IDs and non-null arrays exercise client decoding.
type kanbanFixture struct {
	mu sync.Mutex

	boards    map[string]*kfBoard
	boardSeq  []string
	cards     map[string][]kfCard
	nextBoard int
	nextCard  int
	clockMS   int64

	listCalls        int
	listQueries      []string
	detailCalls      int
	searchCalls      int
	searchQueries    []string
	moveCalls        int
	moveArrivals     int
	moveBaseRevs     []int64
	moveGate         chan struct{}
	moveBodies       []string
	createCardBodies []string
	updateCardBodies []string
	deleteCardRaw    []string

	// failNextMove, when non-empty, rejects the next /move with this 409 code
	// and clears itself, simulating a concurrent reorder by another client.
	failNextMove string
	// failNextCardPatch, when non-empty, rejects the next card PATCH with this
	// 409 code without mutating the card.
	failNextCardPatch string
	// failBoardDetailStatus, when non-zero, makes GET board detail fail with
	// that status (used to prove snapshot rollback is not refetch-dependent).
	failBoardDetailStatus int
}

type kfBoard struct {
	ID            string `json:"id"`
	WorkspaceID   string `json:"workspaceID"`
	Name          string `json:"name"`
	ArchivedAt    *int64 `json:"archivedAt,omitempty"`
	Revision      int64  `json:"revision"`
	CardsRevision int64  `json:"cardsRevision"`
	Created       int64  `json:"created"`
	Updated       int64  `json:"updated"`
}

type kfCard struct {
	ID       string `json:"id"`
	BoardID  string `json:"boardID"`
	Status   string `json:"status"`
	Title    string `json:"title"`
	Notes    string `json:"notes"`
	Position string `json:"position"`
	Revision int64  `json:"revision"`
	Created  int64  `json:"created"`
	Updated  int64  `json:"updated"`
}

type kfHit struct {
	Card            kfCard `json:"card"`
	BoardName       string `json:"boardName"`
	BoardArchivedAt *int64 `json:"boardArchivedAt,omitempty"`
}

func newKanbanFixture() *kanbanFixture {
	return &kanbanFixture{
		boards:    map[string]*kfBoard{},
		cards:     map[string][]kfCard{},
		nextBoard: 1,
		nextCard:  1,
		clockMS:   1700000000000,
	}
}

func kfJSON(w http.ResponseWriter, status int, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	writeRawJSON(w, status, string(raw))
}

func kfError(w http.ResponseWriter, status int, code, msg string) {
	kfJSON(w, status, map[string]any{
		"error": map[string]any{
			"type": "conflict", "code": code, "message": msg, "status": status,
		},
	})
}

func (f *kanbanFixture) tickLocked() int64 {
	f.clockMS++
	return f.clockMS
}

func kfRank(status string) int {
	switch status {
	case "todo":
		return 0
	case "doing":
		return 1
	case "done":
		return 2
	default:
		return 3
	}
}

func (f *kanbanFixture) addBoardLocked(wsID, name string, archived bool) *kfBoard {
	n := f.nextBoard
	f.nextBoard++
	now := f.tickLocked()
	b := &kfBoard{
		ID:            fmt.Sprintf("kbd_0192f3a0-7b1c-7d2e-8f3a-%012d", n),
		WorkspaceID:   wsID,
		Name:          strings.TrimSpace(name),
		Revision:      1,
		CardsRevision: 1,
		Created:       now,
		Updated:       now,
	}
	if archived {
		ts := now
		b.ArchivedAt = &ts
	}
	f.boards[b.ID] = b
	f.boardSeq = append(f.boardSeq, b.ID)
	f.cards[b.ID] = []kfCard{}
	return b
}

// AddBoard seeds or creates a board and registers its dynamic card routes.
func (f *kanbanFixture) AddBoard(wsID, name string, archived bool) kfBoard {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.addBoardLocked(wsID, name, archived)
	return *b
}

func (f *kanbanFixture) addCardLocked(boardID, status, title, notes string) kfCard {
	b := f.boards[boardID]
	n := f.nextCard
	f.nextCard++
	now := f.tickLocked()
	c := kfCard{
		ID:       fmt.Sprintf("kdc_0192f3a0-7b1c-7d2e-8f3a-%012d", n),
		BoardID:  boardID,
		Status:   status,
		Title:    strings.TrimSpace(title),
		Notes:    notes,
		Revision: 1,
		Created:  now,
		Updated:  now,
	}
	list := f.cards[boardID]
	idx := f.insertIndexLocked(list, status, false)
	list = append(list, kfCard{})
	copy(list[idx+1:], list[idx:])
	list[idx] = c
	f.cards[boardID] = list
	f.repositionLocked(boardID)
	b.CardsRevision++
	b.Updated = now
	return list[idx]
}

func (f *kanbanFixture) AddCard(boardID, status, title, notes string) kfCard {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.addCardLocked(boardID, status, title, notes)
	return c
}

// insertIndexLocked finds the splice index in a slice grouped in fixed
// status order: top=false inserts before the first card of target status;
// top=true inserts before the first card of a later status (column end).
func (f *kanbanFixture) insertIndexLocked(list []kfCard, status string, atEnd bool) int {
	want := kfRank(status)
	for i, c := range list {
		r := kfRank(c.Status)
		if atEnd && r > want {
			return i
		}
		if !atEnd && r >= want {
			return i
		}
	}
	return len(list)
}

func (f *kanbanFixture) repositionLocked(boardID string) {
	list := f.cards[boardID]
	for i := range list {
		list[i].Position = fmt.Sprintf("p%08d", (i+1)*1000)
	}
}

func (f *kanbanFixture) boardJSONListLocked(wsID string, includeArchived bool) []kfBoard {
	out := make([]kfBoard, 0)
	for _, id := range f.boardSeq {
		b := f.boards[id]
		if b == nil || b.WorkspaceID != wsID {
			continue
		}
		if b.ArchivedAt != nil && !includeArchived {
			continue
		}
		out = append(out, *b)
	}
	return out
}

func (f *kanbanFixture) handleKanbanDispatch(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(r.URL.Path, "/")
	// ["", api, v1, workspaces, <ws>, kanban, boards|cards, ...]
	if len(parts) >= 7 && parts[6] == "cards" {
		f.handleSearch(w, r)
		return
	}
	switch {
	case len(parts) == 7:
		f.handleBoards(w, r)
	case len(parts) == 8:
		f.handleBoardDetail(w, r)
	case len(parts) == 9 && parts[8] == "cards":
		f.handleCreateCard(w, r)
	case len(parts) == 10 && r.Method == http.MethodPatch:
		f.handleCardPatch(w, r)
	case len(parts) == 10 && r.Method == http.MethodDelete:
		f.handleCardDelete(w, r)
	case len(parts) == 11 && r.Method == http.MethodPost:
		f.handleCardMove(w, r)
	default:
		kfError(w, 404, "kanban_board_not_found", "unknown kanban route")
	}
}

func (f *kanbanFixture) handleBoards(w http.ResponseWriter, r *http.Request) {
	wsID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/workspaces/"), "/kanban/boards")
	if r.Method == http.MethodPost {
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(raw, &req)
		f.mu.Lock()
		name := strings.TrimSpace(req.Name)
		if name == "" {
			f.mu.Unlock()
			kfError(w, 400, "invalid_params", "empty name")
			return
		}
		b := f.addBoardLocked(wsID, name, false)
		f.mu.Unlock()
		kfJSON(w, http.StatusCreated, *b)
		return
	}

	includeArchived := r.URL.Query().Get("includeArchived") == "true"
	cursor := r.URL.Query().Get("cursor")
	f.mu.Lock()
	f.listCalls++
	f.listQueries = append(f.listQueries, r.URL.RawQuery)
	all := f.boardJSONListLocked(wsID, includeArchived)
	f.mu.Unlock()
	start := 0
	if cursor != "" {
		start, _ = strconv.Atoi(cursor)
	}
	limit := kanbanPageSize
	if l, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && l > 0 {
		limit = l
	}
	if start > len(all) {
		start = len(all)
	}
	end := start + limit
	if end > len(all) {
		end = len(all)
	}
	next := ""
	if end < len(all) {
		next = strconv.Itoa(end)
	}
	items := append([]kfBoard{}, all[start:end]...)
	resp := map[string]any{"items": items}
	if next != "" {
		resp["nextCursor"] = next
	}
	kfJSON(w, 200, resp)
}

func (f *kanbanFixture) findBoardAndCardPath(r *http.Request) (boardID, cardID string, isMove bool) {
	parts := strings.Split(r.URL.Path, "/")
	// parts: ["", api, v1, workspaces, <ws>, kanban, boards, <bid>, ...]
	if len(parts) < 8 {
		return "", "", false
	}
	boardID = parts[7]
	if len(parts) >= 10 && parts[8] == "cards" {
		cardID = parts[9]
	}
	if len(parts) >= 11 && parts[10] == "move" {
		isMove = true
	}
	return boardID, cardID, isMove
}

func (f *kanbanFixture) handleBoardDetail(w http.ResponseWriter, r *http.Request) {
	boardID, _, _ := f.findBoardAndCardPath(r)
	switch r.Method {
	case http.MethodGet:
		f.mu.Lock()
		if f.failBoardDetailStatus != 0 {
			st := f.failBoardDetailStatus
			f.mu.Unlock()
			kfError(w, st, "internal_error", "injected detail failure")
			return
		}
		b := f.boards[boardID]
		if b == nil {
			f.mu.Unlock()
			kfError(w, 404, "kanban_board_not_found", "board not found")
			return
		}
		f.detailCalls++
		bcopy := *b
		cards := append([]kfCard{}, f.cards[boardID]...)
		f.mu.Unlock()
		kfJSON(w, 200, map[string]any{"board": bcopy, "cards": cards})
	case http.MethodPatch:
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			BaseRevision int64   `json:"baseRevision"`
			Name         *string `json:"name"`
			Archived     *bool   `json:"archived"`
		}
		_ = json.Unmarshal(raw, &req)
		f.mu.Lock()
		b := f.boards[boardID]
		if b == nil {
			f.mu.Unlock()
			kfError(w, 404, "kanban_board_not_found", "board not found")
			return
		}
		if b.Revision != req.BaseRevision {
			f.mu.Unlock()
			kfError(w, 409, "kanban_board_conflict", "board conflict")
			return
		}
		if req.Archived == nil || !*req.Archived {
			if req.Name != nil && b.ArchivedAt != nil {
				f.mu.Unlock()
				kfError(w, 409, "kanban_board_archived", "board archived")
				return
			}
		}
		now := f.tickLocked()
		if req.Archived != nil {
			if *req.Archived {
				if b.ArchivedAt == nil {
					ts := now
					b.ArchivedAt = &ts
				}
			} else {
				b.ArchivedAt = nil
			}
		}
		if req.Name != nil {
			b.Name = strings.TrimSpace(*req.Name)
		}
		b.Revision++
		b.Updated = now
		out := *b
		f.mu.Unlock()
		kfJSON(w, 200, out)
	case http.MethodDelete:
		f.mu.Lock()
		b := f.boards[boardID]
		if b == nil {
			f.mu.Unlock()
			kfError(w, 404, "kanban_board_not_found", "board not found")
			return
		}
		delete(f.boards, boardID)
		delete(f.cards, boardID)
		kept := f.boardSeq[:0]
		for _, id := range f.boardSeq {
			if id != boardID {
				kept = append(kept, id)
			}
		}
		f.boardSeq = kept
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}
}

func (f *kanbanFixture) handleCreateCard(w http.ResponseWriter, r *http.Request) {
	boardID, _, _ := f.findBoardAndCardPath(r)
	raw, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.createCardBodies = append(f.createCardBodies, string(raw))
	b := f.boards[boardID]
	if b == nil {
		f.mu.Unlock()
		kfError(w, 404, "kanban_board_not_found", "board not found")
		return
	}
	if b.ArchivedAt != nil {
		f.mu.Unlock()
		kfError(w, 409, "kanban_board_archived", "board archived")
		return
	}
	var req struct {
		Title  string `json:"title"`
		Notes  string `json:"notes"`
		Status string `json:"status"`
	}
	_ = json.Unmarshal(raw, &req)
	if strings.TrimSpace(req.Title) == "" {
		f.mu.Unlock()
		kfError(w, 400, "invalid_params", "empty title")
		return
	}
	c := f.addCardLocked(boardID, req.Status, req.Title, req.Notes)
	out := c
	rev := b.CardsRevision
	f.mu.Unlock()
	kfJSON(w, http.StatusCreated, map[string]any{"card": out, "cardsRevision": rev})
}

func (f *kanbanFixture) handleCardPatch(w http.ResponseWriter, r *http.Request) {
	_, cardID, _ := f.findBoardAndCardPath(r)
	raw, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.updateCardBodies = append(f.updateCardBodies, string(raw))
	if f.failNextCardPatch != "" {
		code := f.failNextCardPatch
		f.failNextCardPatch = ""
		f.mu.Unlock()
		kfError(w, 409, code, code)
		return
	}
	var req struct {
		BaseRevision int64   `json:"baseRevision"`
		Title        *string `json:"title"`
		Notes        *string `json:"notes"`
		Status       *string `json:"status"`
	}
	_ = json.Unmarshal(raw, &req)
	boardID := ""
	for id, list := range f.cards {
		for _, c := range list {
			if c.ID == cardID {
				boardID = id
			}
		}
	}
	b := f.boards[boardID]
	if b == nil {
		f.mu.Unlock()
		kfError(w, 404, "kanban_card_not_found", "card not found")
		return
	}
	if b.ArchivedAt != nil {
		f.mu.Unlock()
		kfError(w, 409, "kanban_board_archived", "board archived")
		return
	}
	list := f.cards[boardID]
	idx := -1
	for i, c := range list {
		if c.ID == cardID {
			idx = i
		}
	}
	if idx < 0 {
		f.mu.Unlock()
		kfError(w, 404, "kanban_card_not_found", "card not found")
		return
	}
	if list[idx].Revision != req.BaseRevision {
		f.mu.Unlock()
		kfError(w, 409, "kanban_card_conflict", "card conflict")
		return
	}
	now := f.tickLocked()
	statusChanged := false
	if req.Title != nil {
		list[idx].Title = strings.TrimSpace(*req.Title)
	}
	if req.Notes != nil {
		list[idx].Notes = strings.ReplaceAll(*req.Notes, "\r\n", "\n")
	}
	if req.Status != nil && list[idx].Status != *req.Status {
		card := list[idx]
		card.Status = *req.Status
		rest := append([]kfCard{}, list[:idx]...)
		rest = append(rest, list[idx+1:]...)
		insertAt := f.insertIndexLocked(rest, card.Status, true)
		rest = append(rest, kfCard{})
		copy(rest[insertAt+1:], rest[insertAt:])
		rest[insertAt] = card
		list = rest
		statusChanged = true
	}
	list[indexOfKfCard(list, cardID)].Revision++
	list[indexOfKfCard(list, cardID)].Updated = now
	f.cards[boardID] = list
	f.repositionLocked(boardID)
	if statusChanged {
		b.CardsRevision++
	}
	b.Updated = now
	out := list[indexOfKfCard(list, cardID)]
	rev := b.CardsRevision
	f.mu.Unlock()
	kfJSON(w, 200, map[string]any{"card": out, "cardsRevision": rev})
}

func indexOfKfCard(list []kfCard, id string) int {
	for i := range list {
		if list[i].ID == id {
			return i
		}
	}
	return 0
}

func (f *kanbanFixture) handleCardDelete(w http.ResponseWriter, r *http.Request) {
	_, cardID, _ := f.findBoardAndCardPath(r)
	baseRev, _ := strconv.ParseInt(r.URL.Query().Get("baseRevision"), 10, 64)
	f.mu.Lock()
	f.deleteCardRaw = append(f.deleteCardRaw, r.URL.RawQuery)
	boardID := ""
	for id, list := range f.cards {
		for _, c := range list {
			if c.ID == cardID {
				boardID = id
			}
		}
	}
	b := f.boards[boardID]
	if b == nil {
		f.mu.Unlock()
		kfError(w, 404, "kanban_card_not_found", "card not found")
		return
	}
	if b.ArchivedAt != nil {
		f.mu.Unlock()
		kfError(w, 409, "kanban_board_archived", "board archived")
		return
	}
	list := f.cards[boardID]
	idx := -1
	for i, c := range list {
		if c.ID == cardID {
			idx = i
		}
	}
	if idx < 0 {
		f.mu.Unlock()
		kfError(w, 404, "kanban_card_not_found", "card not found")
		return
	}
	if list[idx].Revision != baseRev {
		f.mu.Unlock()
		kfError(w, 409, "kanban_card_conflict", "card conflict")
		return
	}
	f.cards[boardID] = append(list[:idx], list[idx+1:]...)
	f.repositionLocked(boardID)
	b.CardsRevision++
	f.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (f *kanbanFixture) handleCardMove(w http.ResponseWriter, r *http.Request) {
	_, cardID, _ := f.findBoardAndCardPath(r)
	raw, _ := io.ReadAll(r.Body)
	var req struct {
		BaseCardsRevision int64   `json:"baseCardsRevision"`
		Status            string  `json:"status"`
		BeforeCardID      *string `json:"beforeCardID"`
	}
	_ = json.Unmarshal(raw, &req)
	f.mu.Lock()
	f.moveArrivals++
	gate := f.moveGate
	f.mu.Unlock()
	if gate != nil {
		<-gate
	}

	f.mu.Lock()
	f.moveBodies = append(f.moveBodies, string(raw))
	f.moveBaseRevs = append(f.moveBaseRevs, req.BaseCardsRevision)
	f.moveCalls++
	if f.failNextMove != "" {
		code := f.failNextMove
		f.failNextMove = ""
		f.mu.Unlock()
		kfError(w, 409, code, "order conflict")
		return
	}
	boardID := ""
	for id, list := range f.cards {
		for _, c := range list {
			if c.ID == cardID {
				boardID = id
			}
		}
	}
	b := f.boards[boardID]
	if b == nil {
		f.mu.Unlock()
		kfError(w, 404, "kanban_card_not_found", "card not found")
		return
	}
	if b.ArchivedAt != nil {
		f.mu.Unlock()
		kfError(w, 409, "kanban_board_archived", "board archived")
		return
	}
	if b.CardsRevision != req.BaseCardsRevision {
		f.mu.Unlock()
		kfError(w, 409, "kanban_order_conflict", "order conflict")
		return
	}
	list := f.cards[boardID]
	var moving kfCard
	found := false
	rest := make([]kfCard, 0, len(list))
	for _, c := range list {
		if c.ID == cardID {
			moving = c
			found = true
		} else {
			rest = append(rest, c)
		}
	}
	if !found {
		f.mu.Unlock()
		kfError(w, 404, "kanban_card_not_found", "card not found")
		return
	}
	insertAt := f.insertIndexLocked(rest, req.Status, true)
	if req.BeforeCardID != nil && *req.BeforeCardID != "" {
		anchorIdx := -1
		for i, c := range rest {
			if c.ID == *req.BeforeCardID {
				anchorIdx = i
			}
		}
		if anchorIdx < 0 || rest[anchorIdx].Status != req.Status {
			f.mu.Unlock()
			kfError(w, 409, "kanban_order_conflict", "bad anchor")
			return
		}
		insertAt = anchorIdx
	}
	moving.Status = req.Status
	now := f.tickLocked()
	moving.Updated = now
	moving.Revision++
	rest = append(rest, kfCard{})
	copy(rest[insertAt+1:], rest[insertAt:])
	rest[insertAt] = moving
	f.cards[boardID] = rest
	f.repositionLocked(boardID)
	b.CardsRevision++
	b.Updated = now
	out := rest[insertAt]
	rev := b.CardsRevision
	f.mu.Unlock()
	kfJSON(w, 200, map[string]any{"card": out, "cardsRevision": rev})
}

func (f *kanbanFixture) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	includeArchived := r.URL.Query().Get("includeArchived") == "true"
	wsID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/workspaces/"), "/kanban/cards/search")
	f.mu.Lock()
	f.searchCalls++
	f.searchQueries = append(f.searchQueries, strconv.FormatBool(includeArchived)+"|"+q+"|"+r.URL.Query().Get("cursor"))
	ql := strings.ToLower(q)
	hits := make([]kfHit, 0)
	// Deterministic board order, cards in stored order (rank simplified for fake).
	for _, id := range f.boardSeq {
		b := f.boards[id]
		if b == nil || b.WorkspaceID != wsID {
			continue
		}
		if b.ArchivedAt != nil && !includeArchived {
			continue
		}
		for _, c := range f.cards[id] {
			if strings.Contains(strings.ToLower(c.Title), ql) || strings.Contains(strings.ToLower(c.Notes), ql) {
				hits = append(hits, kfHit{Card: c, BoardName: b.Name, BoardArchivedAt: b.ArchivedAt})
			}
		}
	}
	f.mu.Unlock()
	start := 0
	if cur := r.URL.Query().Get("cursor"); cur != "" {
		start, _ = strconv.Atoi(cur)
	}
	limit := kanbanPageSize
	if l, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && l > 0 {
		limit = l
	}
	if start > len(hits) {
		start = len(hits)
	}
	end := start + limit
	if end > len(hits) {
		end = len(hits)
	}
	page := append([]kfHit{}, hits[start:end]...)
	resp := map[string]any{"items": page}
	if end < len(hits) {
		resp["nextCursor"] = strconv.Itoa(end)
	}
	kfJSON(w, 200, resp)
}

// External helpers for tests mutating fixture state safely.

func (f *kanbanFixture) boardByID(id string) (kfBoard, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.boards[id]
	if b == nil {
		return kfBoard{}, false
	}
	return *b, true
}

func (f *kanbanFixture) cardByID(boardID, cardID string) (kfCard, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.cards[boardID] {
		if c.ID == cardID {
			return c, true
		}
	}
	return kfCard{}, false
}

func (f *kanbanFixture) cardsFor(boardID string) []kfCard {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]kfCard(nil), f.cards[boardID]...)
}

func (f *kanbanFixture) counters() (list, detail, search, moves int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listCalls, f.detailCalls, f.searchCalls, f.moveCalls
}

func (f *kanbanFixture) searchQuerySnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.searchQueries...)
}

func (f *kanbanFixture) movePostBodies() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.moveBodies...)
}

// --- Harness ---

type kanbanHarness struct {
	d    *Desktop
	fake *wireServer
	fx   *kanbanFixture
	tt   *ui.Tester
	ws   string
	ctx  *ui.Context
}

func newKanbanDesktopHarness(t *testing.T, capabilities []string) *kanbanHarness {
	t.Helper()
	fake := newWireServer()
	caps, err := json.Marshal(capabilities)
	if err != nil {
		t.Fatal(err)
	}
	meta := fmt.Sprintf(
		`{"protocolVersion":"1.0.0","minClientVersion":"0.1.0","eventSchemaVersion":1,`+
			`"capabilities":%s,"serverVersion":"wire","fingerprint":%q}`,
		string(caps),
		"sha256:0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20")
	fake.setRoute(http.MethodGet, "/meta", http.StatusOK, meta)
	fake.setSync(wireSession, wireSessionSync())
	fake.setSummaries(`{"items":[{"id":"` + wireSession + `","workspaceID":"` + wireWorkspace +
		`","directory":"/repo","title":"Wire test","status":"idle","depth":0,"created":5,"updated":9}]}`)

	fx := newKanbanFixture()
	d, err := NewDesktop(DesktopConfig{
		RegistryPath:  t.TempDir() + "/registry.json",
		SaveStatePath: t.TempDir() + "/savestate.json",
		Secrets:       newMemorySecrets(),
		ConfirmQuit:   func() bool { return false },
	})
	if err != nil {
		t.Fatalf("NewDesktop: %v", err)
	}
	d.cfg.TerminalFactory = gridFactory
	if err := d.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	// Intercept Kanban HTTP routes BEFORE wireServer.ServeHTTP, which drains
	// r.Body for its own POST log and does not reset it for routeFuncs.
	rootHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/kanban/") {
			fx.handleKanbanDispatch(w, r)
			return
		}
		fake.ServeHTTP(w, r)
	})
	connCfg := wireConnection(fake)
	if old, ok := connCfg.Transport.(*clientkit.HandlerTransport); ok {
		_ = old.Close()
	}
	connCfg.Transport = clientkit.NewHandlerTransport(rootHandler)
	server, err := d.Core().Attach("wire", connCfg)
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	d.setServerName("wire", "Build box")
	if err := server.Connection().Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	awaitLive(t, server)
	d.selectServer("wire")
	d.selectSession(wireSession)
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, ok := server.Session(clientcore.ParseID(wireSession)); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("focused session never synced")
		}
		time.Sleep(5 * time.Millisecond)
	}

	h := &kanbanHarness{d: d, fake: fake, fx: fx, ws: wireWorkspace}
	h.tt = ui.NewTester(func(c *ui.Context) {
		h.ctx = c
		d.view(c)
	}, 1600, 900)
	t.Cleanup(func() {
		fx.mu.Lock()
		if fx.moveGate != nil {
			close(fx.moveGate)
			fx.moveGate = nil
		}
		fx.mu.Unlock()
		markQuitting(d)
		_ = d.Core().Close()
		d.navSaveWG.Wait()
	})
	return h
}

func awaitKanban(t *testing.T, tt *ui.Tester, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; texts=%q", what, tt.Texts())
		}
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
	tt.Frame()
}

func awaitKanbanClock(t *testing.T, tt *ui.Tester, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; texts=%q", what, tt.Texts())
		}
		tt.Advance(50 * time.Millisecond)
		tt.Frame()
		time.Sleep(2 * time.Millisecond)
	}
	tt.Frame()
}

func openKanbanPaneOnBoard(t *testing.T, h *kanbanHarness, boardID string) {
	t.Helper()
	h.d.mu.Lock()
	h.d.panePercent = 60
	h.d.mu.Unlock()
	h.d.openPaneWith(paneTabKanban)
	awaitKanbanClock(t, h.tt, func() bool {
		if h.d.paneActiveKind() != paneTabKanban {
			return false
		}
		if boardID == "" {
			return true
		}
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		st := h.d.kanbanByWS[h.ws]
		doing, dOK := h.tt.AccessByRole(ui.RoleGroup, "Doing")
		done, eOK := h.tt.AccessByRole(ui.RoleGroup, "Done")
		return st != nil && st.selectedBoardID == boardID && st.board != nil &&
			string(st.board.ID) == boardID && !st.detailGate.InFlight &&
			dOK && eOK && doing.Bounds.W >= 150 && done.Bounds.W >= 150
	}, "kanban pane and initial board detail")
}

func clickAccessNamed(t *testing.T, tt *ui.Tester, role ui.Role, name string) {
	t.Helper()
	info, ok := tt.AccessByRole(role, name)
	if !ok || info.Bounds.W <= 0 || info.Bounds.H <= 0 {
		t.Fatalf("missing %v %q in %q", role, name, tt.Texts())
	}
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	tt.Frame()
}

func clickBoardSelector(t *testing.T, tt *ui.Tester) {
	t.Helper()
	for _, a := range tt.AccessAll() {
		if strings.HasPrefix(a.Name, "Board: ") && a.Bounds.W > 0 {
			tt.ClickAt(a.Bounds.X+a.Bounds.W/2, a.Bounds.Y+a.Bounds.H/2)
			tt.Frame()
			return
		}
	}
	t.Fatalf("Board selector trigger missing: %q", tt.Texts())
}

func chooseOpenMenu(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	labels := tt.Menu()
	for _, l := range labels {
		if l == label {
			if err := tt.ChooseMenuItem(label); err != nil {
				t.Fatalf("ChooseMenuItem %q: %v", label, err)
			}
			tt.Frame()
			return
		}
	}
	if err := tt.Click(label); err != nil {
		t.Fatalf("choose menu %q (menu=%q): %v", label, labels, err)
	}
	tt.Frame()
}

func fillFocusedOrLabelledText(t *testing.T, tt *ui.Tester, label, text string, replace bool) {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleTextField, label)
	if !ok {
		t.Fatalf("text field %q not found in %q", label, tt.Texts())
	}
	tt.ClickAt(info.Bounds.X+info.Bounds.W/3, info.Bounds.Y+info.Bounds.H/2)
	tt.Frame()
	if replace {
		tt.Key(ui.Cmd, ui.KeyA)
		tt.Frame()
	}
	tt.Type(text)
	tt.Frame()
}

func kanbanStateSnapshot(d *Desktop, wsID string) (selected string, explicit, showArchived bool, cards []clientcore.KanbanCard) {
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.kanbanByWS[wsID]
	if st == nil {
		return "", false, false, nil
	}
	return st.selectedBoardID, st.explicitBoard, st.showArchived, append([]clientcore.KanbanCard(nil), st.cards...)
}

func kanbanPaneTabCount(d *Desktop, kind string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, k := range d.paneTabs {
		if k == kind {
			n++
		}
	}
	return n
}

func cardStatusInLocal(d *Desktop, wsID, cardID string) (clientcore.KanbanCardStatus, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.kanbanByWS[wsID]
	if st == nil {
		return "", false
	}
	for _, c := range st.cards {
		if string(c.ID) == cardID {
			return c.Status, true
		}
	}
	return "", false
}

// TestKanbanLauncherEntryGatingAndOrder protects IA-08 and KANBAN-01: the
// Kanban launcher row sits after Files and Review, requires kanban capability
// and a non-loose workspace, and does NOT require an active session.
func TestKanbanLauncherEntryGatingAndOrder(t *testing.T) {
	t.Run("capability and loose and session gates", func(t *testing.T) {
		h := newKanbanDesktopHarness(t, []string{"kanban"})
		h.d.openPaneWith(paneTabLauncher)
		awaitKanbanClock(t, h.tt, func() bool { return h.tt.HasText("Files") }, "launcher rows")

		tools := h.d.paneTools(h.ctx)
		keys := make([]string, 0, len(tools))
		for _, tool := range tools {
			keys = append(keys, tool.Key)
		}
		if strings.Join(keys, ",") != "files,review,kanban" {
			t.Fatalf("launcher tool order = %v, want files,review,kanban", keys)
		}
		if tools[2].Label != "Kanban" || tools[2].Icon != icons.SquareKanban {
			t.Fatalf("kanban tool = %+v", tools[2])
		}
		if paneKindLabel(h.ctx, paneTabKanban) != "Kanban" {
			t.Fatalf("paneKindLabel kanban = %q", paneKindLabel(h.ctx, paneTabKanban))
		}
		if icon, title := h.d.closedPaneTabIconTitle(h.ctx, paneTabKanban); icon != icons.SquareKanban || title != "Kanban" {
			t.Fatalf("closedPaneTabIconTitle kanban = %v, %q", icon, title)
		}

		// No active session: Review disappears while Kanban stays.
		h.d.mu.Lock()
		h.d.activeSessionID = ""
		h.d.draftWorkspace = wireWorkspace
		h.d.mu.Unlock()
		noSession := h.d.paneTools(h.ctx)
		gotKeys := make([]string, 0, len(noSession))
		for _, tool := range noSession {
			gotKeys = append(gotKeys, tool.Key)
		}
		if strings.Join(gotKeys, ",") != "files,kanban" {
			t.Fatalf("draft workspace launcher tools = %v, want files,kanban", gotKeys)
		}

		// Loose workspace hides Kanban even with the capability.
		h.d.mu.Lock()
		h.d.panelWorkspace = string(clientcore.LooseWorkspaceID)
		h.d.mu.Unlock()
		for _, tool := range h.d.paneTools(h.ctx) {
			if tool.Key == paneTabKanban {
				t.Fatal("Kanban tool shown for loose workspace")
			}
		}
	})

	t.Run("without kanban capability entry hidden and no fetch", func(t *testing.T) {
		h := newKanbanDesktopHarness(t, []string{"worktrees"})
		h.d.openPaneWith(paneTabLauncher)
		awaitKanbanClock(t, h.tt, func() bool { return h.tt.HasText("Files") }, "launcher rows")
		for _, tool := range h.d.paneTools(h.ctx) {
			if tool.Key == paneTabKanban {
				t.Fatal("Kanban tool shown without server capability")
			}
		}
		for _, a := range h.tt.AccessAll() {
			if a.Name == "Kanban" {
				t.Fatalf("unexpected Kanban control on launcher without capability: %+v", a)
			}
		}
		// Even if the kind is reached programmatically, unsupported servers
		// must not issue Kanban HTTP requests.
		h.d.openPaneWith(paneTabKanban)
		for i := 0; i < 6; i++ {
			h.tt.Advance(50 * time.Millisecond)
			h.tt.Frame()
		}
		if listCalls, _, _, _ := h.fx.counters(); listCalls != 0 {
			t.Fatalf("unsupported pane issued %d list requests", listCalls)
		}
	})
}

// TestKanbanSingletonTabCloseReopenAndWorkspaceIsolation protects KANBAN-02:
// one kanban tab per workspace, launcher click focuses existing tab, closing
// records it in recent closed tabs, and tab sets swap per workspace.
func TestKanbanSingletonTabCloseReopenAndWorkspaceIsolation(t *testing.T) {
	h := newKanbanDesktopHarness(t, []string{"kanban"})
	h.fx.AddBoard(h.ws, "First board", false)
	b2 := h.fx.AddBoard(h.ws, "Second board", false)

	h.tt.Frame()
	if err := h.tt.Click("Toggle side pane"); err != nil {
		t.Fatalf("click toggle side pane: %v", err)
	}
	awaitKanbanClock(t, h.tt, func() bool { return h.tt.HasText("Files") }, "launcher open")
	// Click the real launcher Kanban row by its accessible label bounds.
	clickAccessNamed(t, h.tt, ui.RoleButton, "Kanban")
	awaitKanbanClock(t, h.tt, func() bool {
		return h.d.paneActiveKind() == paneTabKanban && h.d.paneOpenNow()
	}, "kanban tab active from launcher click")
	if got := kanbanPaneTabCount(h.d, paneTabKanban); got != 1 {
		t.Fatalf("kanban tabs after launcher click = %d, want 1", got)
	}

	// Switch back to the launcher tab and click Kanban again: dedupes/focuses.
	h.d.mu.Lock()
	for i, k := range h.d.paneTabs {
		if k == paneTabLauncher {
			h.d.paneActive = i
			break
		}
	}
	h.d.mu.Unlock()
	awaitKanbanClock(t, h.tt, func() bool { return h.d.paneActiveKind() == paneTabLauncher }, "launcher active")
	clickAccessNamed(t, h.tt, ui.RoleButton, "Kanban")
	awaitKanbanClock(t, h.tt, func() bool { return h.d.paneActiveKind() == paneTabKanban }, "existing kanban refocused")
	for i := 0; i < 3; i++ {
		h.d.openPaneWith(paneTabKanban)
	}
	if got := kanbanPaneTabCount(h.d, paneTabKanban); got != 1 {
		t.Fatalf("repeated openPaneWith created %d kanban tabs", got)
	}

	tabs := h.d.paneTabViews(h.ctx)
	foundTab := false
	for _, tab := range tabs {
		if tab.Key == paneTabKanban {
			foundTab = true
			if tab.Title != "Kanban" || tab.Icon != icons.SquareKanban || tab.Badge != 0 {
				t.Fatalf("kanban tab view = %+v", tab)
			}
		}
	}
	if !foundTab {
		t.Fatal("paneTabViews missing kanban tab")
	}

	// Pick the second board explicitly so reopening remembers it.
	clickBoardSelector(t, h.tt)
	chooseOpenMenu(t, h.tt, "Second board")
	awaitKanban(t, h.tt, func() bool {
		sel, _, _, _ := kanbanStateSnapshot(h.d, h.ws)
		return sel == b2.ID
	}, "second board selected")

	// Close the kanban tab; it must land in recent closed tabs and overview.
	h.d.mu.Lock()
	idx := -1
	for i, k := range h.d.paneTabs {
		if k == paneTabKanban {
			idx = i
		}
	}
	h.d.mu.Unlock()
	h.d.closePaneTab(idx)
	h.d.mu.Lock()
	recent := append([]paneClosedPaneTab(nil), h.d.recentClosedPaneTabs[h.d.paneWorkspace]...)
	origTabs := append([]string(nil), h.d.paneTabs...)
	h.d.mu.Unlock()
	if len(recent) == 0 || recent[0].kind != paneTabKanban {
		t.Fatalf("recent closed tabs = %+v, want kanban first", recent)
	}
	overview := h.d.paneOverviewOptions(h.ctx, h.d.paneTabViews(h.ctx), 0)
	foundRecent := false
	for _, item := range overview.RecentClosed {
		if item.Key == paneTabKanban {
			foundRecent = true
		}
	}
	if !foundRecent {
		t.Fatalf("overview RecentClosed missing kanban: %+v", overview.RecentClosed)
	}

	// Switch workspace away and back: per-workspace tab memory survives.
	ws2 := "ws_0192f3a0-7b1c-7d2e-8f3a-123456789abd"
	h.fx.mu.Lock()
	h.fx.addBoardLocked(ws2, "Other project board", false)
	h.fx.mu.Unlock()
	h.d.mu.Lock()
	h.d.panelWorkspace = ws2
	h.d.mu.Unlock()
	h.d.syncPane()
	h.d.openPaneWith(paneTabKanban)
	if got := kanbanPaneTabCount(h.d, paneTabKanban); got != 1 {
		t.Fatalf("ws2 kanban tabs = %d", got)
	}
	h.d.mu.Lock()
	h.d.panelWorkspace = ""
	h.d.mu.Unlock()
	h.d.syncPane()
	if got := strings.Join(h.d.paneTabs, ","); got != strings.Join(origTabs, ",") {
		t.Fatalf("original workspace tabs after round trip = %q, want %q", got, strings.Join(origTabs, ","))
	}

	// Reopen from recent closed restores the remembered board selection.
	overview.OnReopen(paneTabKanban)
	awaitKanban(t, h.tt, func() bool {
		sel, _, _, _ := kanbanStateSnapshot(h.d, h.ws)
		return sel == b2.ID
	}, "reopened kanban remembers selected board")
}

// TestKanbanBoardCRUDArchiveFilterAndDelete drives real toolbar, selector,
// form modal, and confirmation flows against the stateful fake server.
func TestKanbanBoardCRUDArchiveFilterAndDelete(t *testing.T) {
	h := newKanbanDesktopHarness(t, []string{"kanban"})
	b1 := h.fx.AddBoard(h.ws, "Alpha board", false)
	arch := h.fx.AddBoard(h.ws, "Old archived", true)
	h.fx.AddCard(b1.ID, "todo", "Seed card", "seed note")

	openKanbanPaneOnBoard(t, h, b1.ID)
	tt := h.tt
	for _, col := range []string{"Todo", "Doing", "Done"} {
		if _, ok := tt.AccessByRole(ui.RoleGroup, col); !ok {
			t.Fatalf("missing %s column group", col)
		}
	}

	// Create via selector New board, checking required-name validation.
	clickBoardSelector(t, tt)
	chooseOpenMenu(t, tt, "New board")
	awaitKanban(t, tt, func() bool {
		_, ok := tt.AccessByRole(ui.RoleTextField, "Name")
		return ok
	}, "new board modal name field")
	clickAccessNamed(t, tt, ui.RoleButton, "Create board")
	awaitKanban(t, tt, func() bool { return tt.HasText("Enter a name") }, "required name error")

	fillFocusedOrLabelledText(t, tt, "Name", "  2026 十二月  ", true)
	clickAccessNamed(t, tt, ui.RoleButton, "Create board")
	awaitKanban(t, tt, func() bool {
		sel, _, _, _ := kanbanStateSnapshot(h.d, h.ws)
		return sel != b1.ID && sel != arch.ID && sel != "" && tt.HasText("2026 十二月")
	}, "created board auto-selected")

	// Duplicate board names are allowed and get distinct stable IDs.
	firstCreated, _, _, _ := kanbanStateSnapshot(h.d, h.ws)
	clickBoardSelector(t, tt)
	chooseOpenMenu(t, tt, "New board")
	awaitKanban(t, tt, func() bool { _, ok := tt.AccessByRole(ui.RoleTextField, "Name"); return ok }, "second create modal")
	fillFocusedOrLabelledText(t, tt, "Name", "2026 十二月", true)
	clickAccessNamed(t, tt, ui.RoleButton, "Create board")
	awaitKanban(t, tt, func() bool {
		sel, _, _, _ := kanbanStateSnapshot(h.d, h.ws)
		return sel != firstCreated && sel != b1.ID && sel != ""
	}, "duplicate-named board created with distinct ID")
	createdID, _, _, _ := kanbanStateSnapshot(h.d, h.ws)
	h.d.mu.Lock()
	countSame := 0
	for _, b := range h.d.kanbanByWS[h.ws].boards {
		if b.Name == "2026 十二月" {
			countSame++
		}
	}
	h.d.mu.Unlock()
	if countSame != 2 {
		t.Fatalf("boards named 2026 十二月 = %d, want 2", countSame)
	}
	if tt.HasText("Version") || tt.HasText("版本") {
		t.Fatal("board view shows a version badge/attribute")
	}

	// Rename via Board actions -> Rename board -> Save.
	clickAccessNamed(t, tt, ui.RoleMenuButton, "Board actions")
	chooseOpenMenu(t, tt, "Rename board")
	awaitKanban(t, tt, func() bool { _, ok := tt.AccessByRole(ui.RoleTextField, "Name"); return ok }, "rename modal")
	fillFocusedOrLabelledText(t, tt, "Name", "Renamed December", true)
	clickAccessNamed(t, tt, ui.RoleButton, "Save")
	awaitKanban(t, tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		st := h.d.kanbanByWS[h.ws]
		return st != nil && st.board != nil && st.board.Name == "Renamed December" && !st.boardFormOpen
	}, "board rename persisted and modal closed")

	// Archive current board: stays open in place, shows Archived badge, hides +.
	clickAccessNamed(t, tt, ui.RoleMenuButton, "Board actions")
	chooseOpenMenu(t, tt, "Archive board")
	awaitKanban(t, tt, func() bool {
		b, ok := h.fx.boardByID(createdID)
		sel, _, showArchived, _ := kanbanStateSnapshot(h.d, h.ws)
		return ok && b.ArchivedAt != nil && sel == createdID && !showArchived && tt.HasText("Archived")
	}, "archived board stays open read-only")
	if _, ok := tt.AccessByRole(ui.RoleButton, "Add card: Todo"); ok {
		t.Fatal("archived board still shows column Add card button")
	}
	// No standalone banner or Unarchive button on the page body: archived chip
	// lives in the selector trigger and Unarchive lives only in Board actions.
	if _, ok := tt.AccessByRole(ui.RoleButton, "Unarchive board"); ok {
		t.Fatal("archived board page body must not render a standalone Unarchive board button")
	}
	if _, okTrig := tt.AccessByRole(ui.RoleMenuButton, "Board: Renamed December · Archived"); !okTrig {
		t.Fatalf("selector trigger missing inline archived state: %q", tt.Texts())
	}
	// Selector filter still excludes it by default even while explicitly open.
	clickBoardSelector(t, tt)
	for _, l := range tt.Menu() {
		if strings.Contains(l, "Renamed December") {
			t.Fatalf("explicitly open archived board leaked into filtered selector: %q", tt.Menu())
		}
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// Unarchive via Board actions restores editability without changing filter.
	clickAccessNamed(t, tt, ui.RoleMenuButton, "Board actions")
	chooseOpenMenu(t, tt, "Unarchive board")
	awaitKanban(t, tt, func() bool {
		_, ok := tt.AccessByRole(ui.RoleButton, "Add card: Todo")
		_, _, showArchived, _ := kanbanStateSnapshot(h.d, h.ws)
		return ok && !showArchived && !tt.HasText("Archived")
	}, "unarchived board editable again")

	// Filter toggle off hides archived boards in the selector menu.
	clickBoardSelector(t, tt)
	for _, l := range tt.Menu() {
		if strings.Contains(l, "Old archived") {
			t.Fatalf("archived board in selector while filter off: %q", tt.Menu())
		}
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	clickAccessNamed(t, tt, ui.RoleButton, "Show archived")
	awaitKanban(t, tt, func() bool {
		_, _, showArchived, _ := kanbanStateSnapshot(h.d, h.ws)
		return showArchived
	}, "toolbar filter switched on")
	h.fx.mu.Lock()
	sawFalse, sawTrue := false, false
	for _, q := range h.fx.listQueries {
		if strings.Contains(q, "includeArchived=false") {
			sawFalse = true
		}
		if strings.Contains(q, "includeArchived=true") {
			sawTrue = true
		}
	}
	h.fx.mu.Unlock()
	if !sawFalse || !sawTrue {
		t.Fatalf("board list did not issue includeArchived=false and true queries: false=%v true=%v", sawFalse, sawTrue)
	}
	// List refetch completes asynchronously after the toggle.
	awaitKanban(t, tt, func() bool {
		clickBoardSelectorSafe(tt)
		found := false
		for _, l := range tt.Menu() {
			if strings.Contains(l, "Old archived") && strings.Contains(l, "Archived") {
				found = true
			}
		}
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		return found
	}, "archived board visible in selector when filter on")

	// Explicitly open archived board with filter OFF via search-jump semantics:
	// turn filter off after opening Old archived explicitly.
	clickBoardSelector(t, tt)
	chooseOpenMenu(t, tt, "Old archived · Archived")
	awaitKanban(t, tt, func() bool {
		sel, _, _, _ := kanbanStateSnapshot(h.d, h.ws)
		return sel == arch.ID && tt.HasText("Archived")
	}, "archived board explicitly opened from selector")
	clickAccessNamed(t, tt, ui.RoleButton, "Show archived")
	awaitKanban(t, tt, func() bool {
		sel, _, showArchived, _ := kanbanStateSnapshot(h.d, h.ws)
		return sel == arch.ID && !showArchived
	}, "archived board stays open after filter turned back off")

	// Delete confirmation on a throwaway board: confirm actually deletes.
	clickBoardSelector(t, tt)
	chooseOpenMenu(t, tt, "New board")
	awaitKanban(t, tt, func() bool { _, ok := tt.AccessByRole(ui.RoleTextField, "Name"); return ok }, "throwaway board modal")
	fillFocusedOrLabelledText(t, tt, "Name", "Trash me", true)
	clickAccessNamed(t, tt, ui.RoleButton, "Create board")
	var trashID string
	awaitKanban(t, tt, func() bool {
		sel, _, _, _ := kanbanStateSnapshot(h.d, h.ws)
		trashID = sel
		return sel != "" && sel != arch.ID && tt.HasText("Trash me")
	}, "throwaway board selected")
	clickAccessNamed(t, tt, ui.RoleMenuButton, "Board actions")
	chooseOpenMenu(t, tt, "Delete board")
	awaitKanban(t, tt, func() bool {
		return tt.HasText("All of its cards will be permanently deleted and cannot be recovered.")
	}, "board delete confirm body")
	clickAccessNamed(t, tt, ui.RoleButton, "Delete board")
	awaitKanban(t, tt, func() bool {
		_, exists := h.fx.boardByID(trashID)
		sel, _, _, _ := kanbanStateSnapshot(h.d, h.ws)
		return !exists && sel != trashID
	}, "board deleted and selection fell back")
}

// clickBoardSelectorSafe clicks the selector only when no popover is already open.
func clickBoardSelectorSafe(tt *ui.Tester) {
	if len(tt.Menu()) > 0 {
		return
	}
	for _, a := range tt.AccessAll() {
		if strings.HasPrefix(a.Name, "Board: ") && a.Bounds.W > 0 {
			tt.ClickAt(a.Bounds.X+a.Bounds.W/2, a.Bounds.Y+a.Bounds.H/2)
			tt.Frame()
			return
		}
	}
}

// TestKanbanCardCreateDragEditMenuAndDelete exercises real card gestures,
// optimistic cross-column moves, 409 rollback with short toast, edit PATCH
// body, context-menu moves, and draft-preserving delete confirmation.
func TestKanbanCardCreateDragEditMenuAndDelete(t *testing.T) {
	h := newKanbanDesktopHarness(t, []string{"kanban"})
	b := h.fx.AddBoard(h.ws, "Cards board", false)
	c1 := h.fx.AddCard(b.ID, "todo", "First todo card", "notes one")
	c2 := h.fx.AddCard(b.ID, "todo", "Second todo card", "notes two")

	openKanbanPaneOnBoard(t, h, b.ID)
	tt := h.tt

	// 2 DIP press-release is a click opening Edit, never a /move.
	srcInfo, ok := tt.AccessByRole(ui.RoleListItem, c1.Title)
	if !ok {
		t.Fatalf("card %q missing as RoleListItem", c1.Title)
	}
	sx, sy := srcInfo.Bounds.X+srcInfo.Bounds.W/2, srcInfo.Bounds.Y+srcInfo.Bounds.H/2
	tt.Press(sx, sy)
	tt.Move(sx+2, sy+1)
	tt.Release(sx+2, sy+1)
	tt.Frame()
	awaitKanban(t, tt, func() bool { _, ok := tt.AccessByRole(ui.RoleTextField, "Title"); return ok }, "2px click opens card edit")
	_, _, _, movesAfterClick := 0, 0, 0, 0
	_, _, _, movesAfterClick = h.fx.counters()
	if movesAfterClick != 0 {
		t.Fatalf("2 DIP press produced %d moves", movesAfterClick)
	}
	clickAccessNamed(t, tt, ui.RoleButton, "Cancel")
	awaitKanban(t, tt, func() bool { _, ok := tt.AccessByRole(ui.RoleTextField, "Title"); return !ok }, "edit modal closed")

	// Create a card through the Todo + button and Add card modal.
	clickAccessNamed(t, tt, ui.RoleButton, "Add card: Todo")
	awaitKanban(t, tt, func() bool { _, ok := tt.AccessByRole(ui.RoleTextField, "Title"); return ok }, "add card modal")
	fillFocusedOrLabelledText(t, tt, "Title", "Brand new card", true)
	fillFocusedOrLabelledText(t, tt, "Notes", "multi line note", true)
	clickAccessNamed(t, tt, ui.RoleButton, "Add card")
	awaitKanban(t, tt, func() bool {
		if _, ok := tt.AccessByRole(ui.RoleListItem, "Brand new card"); !ok {
			return false
		}
		_, found := cardStatusInLocal(h.d, h.ws, c1.ID)
		return found
	}, "new card visible on board")
	// Server inserts new cards at column top; verify local model did too.
	h.d.mu.Lock()
	st := h.d.kanbanByWS[h.ws]
	topTodo := ""
	for _, card := range st.cards {
		if card.Status == clientcore.KanbanCardStatusTodo {
			topTodo = card.Title
			break
		}
	}
	h.d.mu.Unlock()
	if topTodo != "Brand new card" {
		t.Fatalf("new card not at top of Todo: top=%q", topTodo)
	}
	h.fx.mu.Lock()
	createBodies := append([]string(nil), h.fx.createCardBodies...)
	h.fx.mu.Unlock()
	if len(createBodies) == 0 || !strings.Contains(createBodies[len(createBodies)-1], `"title":"Brand new card"`) {
		t.Fatalf("create card POST body missing title: %q", createBodies)
	}

	// Real cross-column drag: Todo -> empty Doing column body.
	srcInfo, _ = tt.AccessByRole(ui.RoleListItem, c1.Title)
	doingGroup, ok := tt.AccessByRole(ui.RoleGroup, "Doing")
	if !ok {
		t.Fatal("Doing group missing")
	}
	fromX, fromY := srcInfo.Bounds.X+srcInfo.Bounds.W/2, srcInfo.Bounds.Y+srcInfo.Bounds.H/2
	toX, toY := doingGroup.Bounds.X+doingGroup.Bounds.W/2, doingGroup.Bounds.Y+doingGroup.Bounds.H*2/3
	tt.Press(fromX, fromY)
	tt.Move(fromX+20, fromY+8)
	tt.Move((fromX+toX)/2, (fromY+toY)/2)
	tt.Frame()
	tt.Move(toX, toY)
	tt.Release(toX, toY)
	tt.Frame()
	// First check local state immediately (optimistic <100ms invariant).
	if status, ok := cardStatusInLocal(h.d, h.ws, c1.ID); !ok || status != clientcore.KanbanCardStatusDoing {
		t.Fatalf("optimistic move not applied immediately: status=%s ok=%v moves=%d src=%+v doing=%+v to=(%v,%v)", status, ok, h.fx.moveCount(), srcInfo.Bounds, doingGroup.Bounds, toX, toY)
	}
	awaitKanban(t, tt, func() bool {
		c, ok := h.fx.cardByID(b.ID, c1.ID)
		return ok && c.Status == "doing"
	}, "server confirmed cross-column move")
	moveBodies := h.fx.movePostBodies()
	if len(moveBodies) != 1 || !strings.Contains(moveBodies[0], `"status":"doing"`) {
		t.Fatalf("unexpected /move bodies: %q", moveBodies)
	}
	// Modal did NOT open on a real drag release.
	if _, editingOpen := tt.AccessByRole(ui.RoleTextField, "Title"); editingOpen {
		t.Fatal("drag release also opened card edit modal")
	}

	// 409 kanban_order_conflict rolls optimistic state back to canonical and toasts.
	fxConflict := "kanban_order_conflict"
	h.fx.mu.Lock()
	h.fx.failNextMove = fxConflict
	h.fx.mu.Unlock()
	srcInfo, _ = tt.AccessByRole(ui.RoleListItem, c1.Title)
	todoGroup, _ := tt.AccessByRole(ui.RoleGroup, "Todo")
	dragToX := todoGroup.Bounds.X + todoGroup.Bounds.W/2
	dragToY := todoGroup.Bounds.Y + todoGroup.Bounds.H*2/3
	startX, startY := srcInfo.Bounds.X+srcInfo.Bounds.W/2, srcInfo.Bounds.Y+srcInfo.Bounds.H/2
	tt.Press(startX, startY)
	tt.Move(startX+15, startY+10)
	tt.Move((startX+dragToX)/2, (startY+dragToY)/2)
	tt.Frame()
	tt.Move(dragToX, dragToY)
	tt.Release(dragToX, dragToY)
	tt.Frame()
	awaitKanban(t, tt, func() bool {
		st, ok := cardStatusInLocal(h.d, h.ws, c1.ID)
		return ok && st == clientcore.KanbanCardStatusDoing && h.fx.moveCount() >= 2
	}, "409 conflict rolls card back to Doing")
	awaitKanban(t, tt, func() bool {
		return tt.HasText("Card position changed") || h.d.hasPendingToast("Card position changed")
	}, "short move conflict toast")

	// Card edit Save sends title, notes, status, and baseRevision in one PATCH.
	clickAccessNamed(t, tt, ui.RoleListItem, "Second todo card")
	awaitKanban(t, tt, func() bool { _, ok := tt.AccessByRole(ui.RoleTextField, "Title"); return ok }, "second card edit open")
	fillFocusedOrLabelledText(t, tt, "Title", "Edited todo title", true)
	clickAccessNamed(t, tt, ui.RoleButton, "Save")
	awaitKanban(t, tt, func() bool {
		c, ok := h.fx.cardByID(b.ID, c2.ID)
		return ok && c.Title == "Edited todo title"
	}, "card title persisted by PATCH")
	h.fx.mu.Lock()
	lastPatch := h.fx.updateCardBodies[len(h.fx.updateCardBodies)-1]
	h.fx.mu.Unlock()
	for _, want := range []string{`"baseRevision":1`, `"title":"Edited todo title"`, `"notes":"notes two"`, `"status":"todo"`} {
		if !strings.Contains(lastPatch, want) {
			t.Fatalf("card PATCH body %s missing %s", lastPatch, want)
		}
	}

	// Right-click context menu offers cross-column and step moves.
	if err := tt.RightClick("Edited todo title"); err != nil {
		t.Fatalf("right click card: %v", err)
	}
	tt.Frame()
	awaitKanban(t, tt, func() bool {
		_, ok := tt.AccessByRole(ui.RoleButton, "Move to Done")
		return ok
	}, "card context menu open")
	clickAccessNamed(t, tt, ui.RoleButton, "Move to Done")
	awaitKanban(t, tt, func() bool {
		st, ok := cardStatusInLocal(h.d, h.ws, c2.ID)
		return ok && st == clientcore.KanbanCardStatusDone
	}, "Move to Done via context menu")

	// Delete from edit form -> Cancel preserves unsaved draft -> Delete removes.
	clickAccessNamed(t, tt, ui.RoleListItem, "Edited todo title")
	awaitKanban(t, tt, func() bool { _, ok := tt.AccessByRole(ui.RoleTextField, "Title"); return ok }, "edit card for delete")
	fillFocusedOrLabelledText(t, tt, "Title", "Unsaved draft title", true)
	fillFocusedOrLabelledText(t, tt, "Notes", "unsaved notes kept", true)
	clickAccessNamed(t, tt, ui.RoleButton, "Delete card")
	awaitKanban(t, tt, func() bool { return tt.HasText("This cannot be undone.") }, "card delete confirmation open")
	clickAccessNamed(t, tt, ui.RoleButton, "Cancel")
	awaitKanban(t, tt, func() bool {
		info, ok := tt.AccessByRole(ui.RoleTextField, "Title")
		return ok && info.Value == "Unsaved draft title"
	}, "cancel delete restores edit form with unsaved title")
	if notesInfo, ok := tt.AccessByRole(ui.RoleTextField, "Notes"); !ok || notesInfo.Value != "unsaved notes kept" {
		t.Fatalf("notes draft lost on cancel: %+v ok=%v", notesInfo, ok)
	}
	clickAccessNamed(t, tt, ui.RoleButton, "Delete card")
	awaitKanban(t, tt, func() bool { return tt.HasText("This cannot be undone.") }, "second card delete confirm")
	clickAccessNamed(t, tt, ui.RoleButton, "Delete card")
	awaitKanban(t, tt, func() bool {
		_, exists := h.fx.cardByID(b.ID, c2.ID)
		return !exists
	}, "card deleted on server")
	awaitKanban(t, tt, func() bool {
		_, existsLocal := cardStatusInLocal(h.d, h.ws, c2.ID)
		return !existsLocal
	}, "card removed from local board")
	h.fx.mu.Lock()
	lastDelQuery := ""
	if len(h.fx.deleteCardRaw) > 0 {
		lastDelQuery = h.fx.deleteCardRaw[len(h.fx.deleteCardRaw)-1]
	}
	h.fx.mu.Unlock()
	if !strings.Contains(lastDelQuery, "baseRevision=") {
		t.Fatalf("card DELETE missing baseRevision query: %q", lastDelQuery)
	}
}

func (f *kanbanFixture) moveCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.moveCalls
}

func (d *Desktop) hasPendingToast(want string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.pendingToast == want
}

func (f *kanbanFixture) moveArrivalCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.moveArrivals
}

func (f *kanbanFixture) moveBaseRevisionList() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int64(nil), f.moveBaseRevs...)
}

func (f *kanbanFixture) setMoveGate(gate chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moveGate = gate
}

// TestKanbanSerialMoveQueueCoalescesAndChainsRevisions proves spec §6.3 /
// STA-03: a second card drag while the first /move is in flight stays local
// immediately, does not issue a parallel HTTP request, and is coalesced into
// one follow-up /move carrying the first response's cardsRevision.
func TestKanbanSerialMoveQueueCoalescesAndChainsRevisions(t *testing.T) {
	h := newKanbanDesktopHarness(t, []string{"kanban"})
	b := h.fx.AddBoard(h.ws, "Move queue board", false)
	c1 := h.fx.AddCard(b.ID, "todo", "Queue card one", "")
	c2 := h.fx.AddCard(b.ID, "todo", "Queue card two", "")
	openKanbanPaneOnBoard(t, h, b.ID)
	server, _, ok := h.d.activeServer()
	if !ok {
		t.Fatal("no active server")
	}

	gate := make(chan struct{})
	h.fx.setMoveGate(gate)
	h.d.commitKanbanMove(server, h.ws, b.ID, c1.ID, clientui.KanbanTodo, c2.ID) // moves after c2? before c2 -> start
	// First move to doing (column end).
	h.d.commitKanbanMove(server, h.ws, b.ID, c1.ID, clientui.KanbanDoing, "")
	// While first request is parked, coalesce two more targets on the same card.
	h.d.commitKanbanMove(server, h.ws, b.ID, c1.ID, clientui.KanbanDone, "")
	h.d.commitKanbanMove(server, h.ws, b.ID, c1.ID, clientui.KanbanTodo, "")
	h.tt.Frame()

	deadline := time.Now().Add(5 * time.Second)
	for h.fx.moveArrivalCount() < 1 {
		if time.Now().After(deadline) {
			t.Fatal("first /move never arrived at fake server")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Give any (incorrect) parallel second request time to arrive.
	time.Sleep(50 * time.Millisecond)
	if got := h.fx.moveArrivalCount(); got != 1 {
		t.Fatalf("parallel /move requests while first in flight: arrivals=%d, want 1", got)
	}
	if status, ok := cardStatusInLocal(h.d, h.ws, c1.ID); !ok || status != clientcore.KanbanCardStatusTodo {
		t.Fatalf("coalesced local optimistic position lost: status=%s", status)
	}

	close(gate)
	h.fx.setMoveGate(nil)
	awaitKanban(t, h.tt, func() bool {
		fxCard, ok := h.fx.cardByID(b.ID, c1.ID)
		return ok && fxCard.Status == "todo"
	}, "server converges to final coalesced target")
	awaitKanban(t, h.tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		return !h.d.kanbanByWS[h.ws].moveWorker && len(h.d.kanbanByWS[h.ws].moveQueue) == 0
	}, "move worker drained")

	// Initial before-c2 move was coalesced by the immediately following doing
	// move before the worker popped (all called synchronously on UI thread):
	// so at most one initial request + one coalesced follow-up may be sent.
	revs := h.fx.moveBaseRevisionList()
	if len(revs) < 2 || len(revs) > 2 {
		t.Fatalf("expected coalesced 2 move requests, got baseRevisions=%v bodies=%q", revs, h.fx.movePostBodies())
	}
	if revs[1] <= revs[0] {
		t.Fatalf("second /move did not use chained cardsRevision: %v", revs)
	}
}

// --- External fixture mutations for live stamp tests ---

func (f *kanbanFixture) editCardExternally(boardID, cardID, newTitle string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	list := f.cards[boardID]
	for i := range list {
		if list[i].ID == cardID {
			list[i].Title = newTitle
			list[i].Revision++
			list[i].Updated = f.tickLocked()
		}
	}
	f.cards[boardID] = list
}

func (f *kanbanFixture) renameBoardExternally(boardID, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b := f.boards[boardID]; b != nil {
		b.Name = name
		b.Revision++
		b.Updated = f.tickLocked()
	}
}

func (f *kanbanFixture) archiveBoardExternally(boardID string, archived bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b := f.boards[boardID]; b != nil {
		if archived {
			ts := f.tickLocked()
			b.ArchivedAt = &ts
		} else {
			b.ArchivedAt = nil
		}
		b.Revision++
	}
}

// TestKanbanLiveStampRefetchAndDraftProtection proves ADR-0026 / KANBAN-08:
// kanban.changed events on the global feed silently refresh an open list and
// detail view without clicks or polling, and an open card edit draft is never
// overwritten by canonical refetches (it flags Conflict + Load latest).
func TestKanbanLiveStampRefetchAndDraftProtection(t *testing.T) {
	h := newKanbanDesktopHarness(t, []string{"kanban"})
	b := h.fx.AddBoard(h.ws, "Live board", false)
	card := h.fx.AddCard(b.ID, "todo", "Original live title", "original notes")
	openKanbanPaneOnBoard(t, h, b.ID)
	tt := h.tt

	// Open card edit form and type unsaved local changes before external update.
	clickAccessNamed(t, tt, ui.RoleListItem, "Original live title")
	awaitKanban(t, tt, func() bool { _, ok := tt.AccessByRole(ui.RoleTextField, "Title"); return ok }, "edit form open")
	fillFocusedOrLabelledText(t, tt, "Title", "My unsaved local title", true)

	beforeList, beforeDetail, _, _ := h.fx.counters()
	h.fx.editCardExternally(b.ID, card.ID, "Externally changed title")
	h.fx.renameBoardExternally(b.ID, "Live board renamed elsewhere")
	h.fake.publish(wireEnvelope("kanban.changed", "", `{"boardID":"`+b.ID+`"}`))

	awaitKanban(t, tt, func() bool {
		_, detailChanged := func() (string, bool) {
			h.d.mu.Lock()
			defer h.d.mu.Unlock()
			st := h.d.kanbanByWS[h.ws]
			if st == nil {
				return "", false
			}
			for _, c := range st.cards {
				if string(c.ID) == card.ID && c.Title == "Externally changed title" {
					name := st.board != nil && st.board.Name == "Live board renamed elsewhere"
					return st.board.Name, name
				}
			}
			return "", false
		}()
		listNow, detailNow, _, _ := h.fx.counters()
		return detailChanged && listNow > beforeList && detailNow > beforeDetail
	}, "open kanban view silently refetches list and detail on kanban.changed")

	h.d.mu.Lock()
	st := h.d.kanbanByWS[h.ws]
	draftTitle := st.cardFormDraft.Title
	conflict := st.cardFormDraft.Conflict
	h.d.mu.Unlock()
	if draftTitle != "My unsaved local title" {
		t.Fatalf("refetch overwrote unsaved card draft title: %q", draftTitle)
	}
	if !conflict {
		t.Fatal("external card revision change did not flag draft Conflict")
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Load latest"); !ok {
		t.Fatal("Conflict footer missing Load latest button")
	}
	saveInfo, ok := tt.AccessByRole(ui.RoleButton, "Save")
	if !ok || !saveInfo.Disabled {
		t.Fatal("Conflict card form must disable Save until Load latest")
	}

	// Load latest intentionally reloads canonical fields and clears Conflict.
	clickAccessNamed(t, tt, ui.RoleButton, "Load latest")
	awaitKanban(t, tt, func() bool {
		info, ok := tt.AccessByRole(ui.RoleTextField, "Title")
		return ok && info.Value == "Externally changed title"
	}, "Load latest fills canonical card title")
	h.d.mu.Lock()
	st = h.d.kanbanByWS[h.ws]
	cleared := !st.cardFormDraft.Conflict && st.cardFormBaseRevision > card.Revision
	h.d.mu.Unlock()
	if !cleared {
		t.Fatal("Load latest did not clear Conflict and advance baseRevision")
	}

	// Save now succeeds with the reloaded baseRevision.
	clickAccessNamed(t, tt, ui.RoleButton, "Save")
	awaitKanban(t, tt, func() bool {
		fc, ok := h.fx.cardByID(b.ID, card.ID)
		return ok && fc.Title == "Externally changed title" && fc.Revision >= card.Revision+1
	}, "card save after Load latest succeeds")
}

// TestKanbanBoardArchiveConflictAndArchivedCardDetail covers external archive
// while editing (draft preserved + Board is archived on save), 409
// kanban_card_conflict Load latest flow, and archived card read-only detail.
func TestKanbanBoardArchiveConflictAndArchivedCardDetail(t *testing.T) {
	h := newKanbanDesktopHarness(t, []string{"kanban"})
	b := h.fx.AddBoard(h.ws, "Conflict board", false)
	card := h.fx.AddCard(b.ID, "todo", "Conflict card", "notes body full")
	arch := h.fx.AddBoard(h.ws, "Readonly board", true)
	h.fx.AddCard(arch.ID, "doing", "Archived detail card", "archived notes body")
	openKanbanPaneOnBoard(t, h, b.ID)
	tt := h.tt

	// Direct 409 kanban_card_conflict on Save keeps draft and offers Load latest.
	clickAccessNamed(t, tt, ui.RoleListItem, "Conflict card")
	awaitKanban(t, tt, func() bool { _, ok := tt.AccessByRole(ui.RoleTextField, "Title"); return ok }, "edit conflict card")
	fillFocusedOrLabelledText(t, tt, "Title", "Draft survives 409", true)
	h.fx.mu.Lock()
	h.fx.failNextCardPatch = "kanban_card_conflict"
	h.fx.mu.Unlock()
	// Also make canonical title differ on refetch after 409.
	h.fx.editCardExternally(b.ID, card.ID, "Canonical title after conflict")
	clickAccessNamed(t, tt, ui.RoleButton, "Save")
	awaitKanban(t, tt, func() bool {
		_, ok := tt.AccessByRole(ui.RoleButton, "Load latest")
		return ok && tt.HasText("Updated on another client")
	}, "409 card conflict shows Load latest and updated-elsewhere line")
	if titleInfo, ok := tt.AccessByRole(ui.RoleTextField, "Title"); !ok || titleInfo.Value != "Draft survives 409" {
		t.Fatalf("409 conflict lost typed draft: %+v", titleInfo)
	}

	// External archive while editing: draft still untouched; Save refused.
	// First clear conflict via Load latest so Save is enabled.
	clickAccessNamed(t, tt, ui.RoleButton, "Load latest")
	awaitKanban(t, tt, func() bool {
		info, ok := tt.AccessByRole(ui.RoleTextField, "Title")
		return ok && info.Value == "Canonical title after conflict"
	}, "load latest clears conflict before archive test")
	fillFocusedOrLabelledText(t, tt, "Title", "Draft during external archive", true)
	h.fx.archiveBoardExternally(b.ID, true)
	h.fake.publish(wireEnvelope("kanban.changed", "", `{"boardID":"`+b.ID+`"}`))
	awaitKanban(t, tt, func() bool { return tt.HasText("Archived") }, "open board switches to archived banner after external archive")
	h.d.mu.Lock()
	draftStill := h.d.kanbanByWS[h.ws].cardFormDraft.Title
	h.d.mu.Unlock()
	if draftStill != "Draft during external archive" {
		t.Fatalf("external archive destroyed open draft: %q", draftStill)
	}
	clickAccessNamed(t, tt, ui.RoleButton, "Save")
	awaitKanban(t, tt, func() bool { return tt.HasText("Board is archived") }, "save on archived board refused with short phrase")
	if titleInfo, ok := tt.AccessByRole(ui.RoleTextField, "Title"); !ok || titleInfo.Value != "Draft during external archive" {
		t.Fatal("archived-board save failure lost draft text")
	}
	clickAccessNamed(t, tt, ui.RoleButton, "Cancel")
	awaitKanban(t, tt, func() bool { _, ok := tt.AccessByRole(ui.RoleTextField, "Title"); return !ok }, "close archived draft modal")

	// Explicitly open archived board and click card: read-only detail only.
	h.d.openPaneWith(paneTabKanban)
	dSelectBoard(h.d, h.ws, arch.ID)
	openKanbanPaneOnBoard(t, h, arch.ID)
	awaitKanban(t, tt, func() bool {
		_, ok := tt.AccessByRole(ui.RoleListItem, "Archived detail card")
		return ok
	}, "archived board card rendered")
	clickAccessNamed(t, tt, ui.RoleListItem, "Archived detail card")
	awaitKanban(t, tt, func() bool { return tt.HasText("archived notes body") }, "read-only detail shows full notes")
	if _, ok := tt.AccessByRole(ui.RoleButton, "Save"); ok {
		t.Fatal("read-only archived card detail shows Save button")
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Delete card"); ok {
		t.Fatal("read-only archived card detail shows Delete card button")
	}
	clickAccessNamed(t, tt, ui.RoleButton, "Close")
}

func dSelectBoard(d *Desktop, wsID, boardID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.kanbanStateLocked(wsID)
	if st.serverID == "" {
		st.serverID = d.activeServerID
	}
	st.selectedBoardID = boardID
	st.explicitBoard = true
	st.detailBoardKey = boardID
	st.detailGate = st.detailGate.Reset()
	st.board = nil
	st.cards = nil
	d.clearKanbanHighlightLocked(st)
}

func (f *kanbanFixture) deleteBoardExternally(boardID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.boards, boardID)
	delete(f.cards, boardID)
	kept := f.boardSeq[:0]
	for _, id := range f.boardSeq {
		if id != boardID {
			kept = append(kept, id)
		}
	}
	f.boardSeq = kept
}

func focusKanbanSearchInput(t *testing.T, tt *ui.Tester) {
	t.Helper()
	// Find the inner text field inside the open search dialog.
	for _, a := range tt.AccessAll() {
		if a.Role == ui.RoleTextField && a.Name == "Search cards" && a.Bounds.W > 40 {
			tt.ClickAt(a.Bounds.X+a.Bounds.W/3, a.Bounds.Y+a.Bounds.H/2)
			tt.Frame()
			return
		}
	}
	// Fallback: RoleSearch landmark center.
	info, ok := tt.AccessByRole(ui.RoleSearch, "Search cards")
	if !ok {
		t.Fatalf("search input not found: %q", tt.Texts())
	}
	tt.ClickAt(info.Bounds.X+info.Bounds.W/3, info.Bounds.Y+info.Bounds.H/2)
	tt.Frame()
}

func searchInputSnapshot(d *Desktop, wsID string) (open bool, query string, items []clientui.KanbanSearchHitVM, selected int, showArchived bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.kanbanByWS[wsID]
	if st == nil {
		return false, "", nil, -1, false
	}
	return st.searchOpen, st.searchQuery, append([]clientui.KanbanSearchHitVM(nil), st.searchItems...), st.searchSelected, st.showArchived
}

// TestKanbanSearchDebounceSharedFilterAndKeyboard covers spec §7.2 and
// acceptance 25: 200ms debounce (3 keystroke bursts -> one request for the
// last query), includeArchived=false default, shared Show archived Switch
// syncing list and search both ways, Up/Down/Enter keyboard navigation, and
// first-press Esc closing the dialog even with a non-empty query.
func TestKanbanSearchDebounceSharedFilterAndKeyboard(t *testing.T) {
	h := newKanbanDesktopHarness(t, []string{"kanban"})
	b1 := h.fx.AddBoard(h.ws, "Active project", false)
	h.fx.AddCard(b1.ID, "todo", "Needle one", "alpha")
	h.fx.AddCard(b1.ID, "doing", "Needle two", "beta")
	b2 := h.fx.AddBoard(h.ws, "Archived project", true)
	h.fx.AddCard(b2.ID, "doing", "Needle archived target", "gamma")
	openKanbanPaneOnBoard(t, h, b1.ID)
	tt := h.tt

	clickAccessNamed(t, tt, ui.RoleButton, "Search cards")
	awaitKanban(t, tt, func() bool {
		open, _, _, _, _ := searchInputSnapshot(h.d, h.ws)
		return open
	}, "search dialog open")
	focusKanbanSearchInput(t, tt)

	// Three typing bursts less than 200ms apart -> zero requests until quiet.
	tt.Type("Nee")
	tt.Frame()
	tt.Advance(80 * time.Millisecond)
	tt.Type("dle")
	tt.Frame()
	tt.Advance(80 * time.Millisecond)
	tt.Type(" one")
	tt.Frame()
	if _, _, searchCalls, _ := h.fx.counters(); searchCalls != 0 {
		t.Fatalf("debounced search fired before 200ms quiet period: %d", searchCalls)
	}
	if _, q, _, _, _ := searchInputSnapshot(h.d, h.ws); q != "Needle one" {
		t.Fatalf("search field query = %q, want typed 'Needle one'", q)
	}
	tt.Advance(210 * time.Millisecond)
	awaitKanban(t, tt, func() bool {
		_, _, searchCalls, _ := h.fx.counters()
		return searchCalls == 1
	}, "single debounced search request after quiet period")
	if _, q, items, sel, _ := searchInputSnapshot(h.d, h.ws); q != "Needle one" || len(items) != 1 || items[0].Card.Title != "Needle one" || sel != 0 {
		t.Fatalf("last query result state = q=%q items=%d sel=%d", q, len(items), sel)
	}
	queries := h.fx.searchQuerySnapshot()
	if len(queries) != 1 || queries[0] != "false|Needle one|" {
		t.Fatalf("search queries = %q, want one false|Needle one|", queries)
	}

	// Empty/whitespace query sends no request and clears items.
	h.d.mu.Lock()
	h.d.kanbanByWS[h.ws].searchQuery = ""
	h.d.mu.Unlock()
	tt.Frame()
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	if _, _, searchCalls, _ := h.fx.counters(); searchCalls != 1 {
		t.Fatalf("empty query triggered a search request (calls=%d)", searchCalls)
	}

	// Set a matching query and toggle shared Show archived inside search.
	focusKanbanSearchInput(t, tt)
	tt.Type("Needle")
	tt.Frame()
	tt.Advance(220 * time.Millisecond)
	awaitKanban(t, tt, func() bool {
		_, _, items, _, _ := searchInputSnapshot(h.d, h.ws)
		return len(items) == 2
	}, "default includeArchived=false results exclude archived board")
	if _, q, _, _, _ := searchInputSnapshot(h.d, h.ws); q != "Needle" {
		t.Fatalf("search query after typing = %q", q)
	}
	// Ensure inner text field really holds Needle (in case click placed caret).
	if _, q, _, _, _ := searchInputSnapshot(h.d, h.ws); q != "Needle" {
		t.Fatalf("typed search text did not land in bound query: %q", q)
	}

	// Switch row toggle: click RoleSwitch Show archived center.
	switchInfo, ok := tt.AccessByRole(ui.RoleSwitch, "Show archived")
	if !ok {
		t.Fatal("search Show archived switch missing")
	}
	tt.ClickAt(switchInfo.Bounds.X+switchInfo.Bounds.W/2, switchInfo.Bounds.Y+switchInfo.Bounds.H/2)
	tt.Frame()
	tt.Advance(230 * time.Millisecond)
	awaitKanban(t, tt, func() bool {
		_, _, items, _, showArchived := searchInputSnapshot(h.d, h.ws)
		return showArchived && len(items) == 3
	}, "search refetches with includeArchived=true on shared switch")
	foundArchivedBadge := false
	for _, item := range searchItemsMust(h.d, h.ws) {
		if item.BoardID == b2.ID && item.BoardArchived {
			foundArchivedBadge = true
		}
	}
	if !foundArchivedBadge || !tt.HasText("Archived") {
		t.Fatalf("archived hit missing its Archived badge: items=%+v", searchItemsMust(h.d, h.ws))
	}

	// Close with FIRST Esc press while query is non-empty: dialog closes and
	// query is not merely cleared.
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	open, q, _, _, showArchived := searchInputSnapshot(h.d, h.ws)
	if open || q != "Needle" || !showArchived {
		t.Fatalf("first Esc should close dialog and preserve query/filter: open=%v q=%q showArchived=%v", open, q, showArchived)
	}

	// Selector list filter shares the same state after closing search.
	awaitKanban(t, tt, func() bool {
		clickBoardSelectorSafe(tt)
		found := false
		for _, l := range tt.Menu() {
			if strings.Contains(l, "Archived project") {
				found = true
			}
		}
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		return found
	}, "selector list reflects Show archived enabled in search")

	// Reopen search: query Needle still present, 3 results load after debounce.
	clickAccessNamed(t, tt, ui.RoleButton, "Search cards")
	awaitKanban(t, tt, func() bool {
		open, _, _, _, _ := searchInputSnapshot(h.d, h.ws)
		return open
	}, "reopened search dialog")
	// Do NOT click switch; click into text field to focus keyboard target, but
	// preserve query (click only, no typing).
	focusKanbanSearchInput(t, tt)
	tt.Advance(230 * time.Millisecond)
	awaitKanban(t, tt, func() bool {
		_, _, items, _, _ := searchInputSnapshot(h.d, h.ws)
		return len(items) == 3
	}, "reopened search loads three results")

	// Keyboard Up/Down/Enter navigation moves selection and opens a hit.
	startSel := searchSelectedNow(h.d, h.ws)
	tt.Key(0, ui.KeyDown)
	tt.Frame()
	if got := searchSelectedNow(h.d, h.ws); got != startSel+1 {
		t.Fatalf("ArrowDown selection = %d, want %d", got, startSel+1)
	}
	tt.Key(0, ui.KeyUp)
	tt.Frame()
	if got := searchSelectedNow(h.d, h.ws); got != startSel {
		t.Fatalf("ArrowUp selection = %d, want %d", got, startSel)
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	awaitKanban(t, tt, func() bool {
		open, _, _, _, _ := searchInputSnapshot(h.d, h.ws)
		return !open
	}, "Enter on selected result closes search")
	// Click a specific archived hit via real mouse on its RoleListItem row while
	// includeArchived=true -> opens archived board and keeps filter true.
	reopenAndClickArchivedHit(t, h, b2, "Needle archived target", true)

	// Active hit mouse click with includeArchived=false returns board to B1.
	// First turn filter back off via toolbar filter button.
	clickAccessNamed(t, tt, ui.RoleButton, "Show archived")
	awaitKanban(t, tt, func() bool {
		_, _, _, _, showArchived := searchInputSnapshot(h.d, h.ws)
		return !showArchived
	}, "filter turned off after archived search jump")
	reopenSearchWithText(t, h, "Needle")
	tt.Advance(230 * time.Millisecond)
	awaitKanban(t, tt, func() bool {
		_, _, items, _, _ := searchInputSnapshot(h.d, h.ws)
		return len(items) == 2
	}, "active-only search results restored")
	clickAccessNamed(t, tt, ui.RoleListItem, "Needle two")
	awaitKanban(t, tt, func() bool {
		open, _, _, _, showArchived := searchInputSnapshot(h.d, h.ws)
		sel, _, _, _ := kanbanStateSnapshot(h.d, h.ws)
		return !open && sel == b1.ID && !showArchived
	}, "clicking active hit switches to its board and closes dialog")
	if got := kanbanPaneTabCount(h.d, paneTabKanban); got != 1 {
		t.Fatalf("search jumps opened %d kanban tabs, want singleton 1", got)
	}
}

func searchItemsMust(d *Desktop, wsID string) []clientui.KanbanSearchHitVM {
	_, _, items, _, _ := searchInputSnapshot(d, wsID)
	return items
}

func searchSelectedNow(d *Desktop, wsID string) int {
	_, _, _, sel, _ := searchInputSnapshot(d, wsID)
	return sel
}

func reopenAndClickArchivedHit(t *testing.T, h *kanbanHarness, b kfBoard, title string, wantFilter bool) {
	t.Helper()
	reopenSearchWithText(t, h, "Needle archived")
	h.tt.Advance(230 * time.Millisecond)
	awaitKanban(t, h.tt, func() bool {
		_, _, items, _, _ := searchInputSnapshot(h.d, h.ws)
		return len(items) == 1 && items[0].BoardID == b.ID
	}, "archived-only search result row present")
	clickAccessNamed(t, h.tt, ui.RoleListItem, title)
	awaitKanban(t, h.tt, func() bool {
		open, _, _, _, showArchived := searchInputSnapshot(h.d, h.ws)
		sel, _, _, _ := kanbanStateSnapshot(h.d, h.ws)
		return !open && sel == b.ID && showArchived == wantFilter
	}, "clicking archived result row opens archived board with filter true")
}

func reopenSearchWithText(t *testing.T, h *kanbanHarness, text string) {
	t.Helper()
	h.d.mu.Lock()
	st := h.d.kanbanByWS[h.ws]
	st.searchQuery = ""
	st.searchLastQuery = ""
	st.searchItems = nil
	h.d.mu.Unlock()
	h.tt.Frame()
	clickAccessNamed(t, h.tt, ui.RoleButton, "Search cards")
	awaitKanban(t, h.tt, func() bool {
		open, _, _, _, _ := searchInputSnapshot(h.d, h.ws)
		return open
	}, "search reopened for helper")
	focusKanbanSearchInput(t, h.tt)
	h.tt.Type(text)
	h.tt.Frame()
	awaitKanban(t, h.tt, func() bool {
		_, q, _, _, _ := searchInputSnapshot(h.d, h.ws)
		return q == text
	}, "typed helper search text applied")
}

// TestKanbanBoardAndSearchLoadMorePagination verifies cursor pagination and
// ID dedupe for selector Load more and search Load more.
func TestKanbanBoardAndSearchLoadMorePagination(t *testing.T) {
	h := newKanbanDesktopHarness(t, []string{"kanban"})
	b0 := h.fx.AddBoard(h.ws, "Board 0", false)
	for i := 1; i < 55; i++ {
		h.fx.AddBoard(h.ws, fmt.Sprintf("Board %d", i), false)
	}
	for i := 0; i < 55; i++ {
		h.fx.AddCard(b0.ID, "todo", fmt.Sprintf("Page needle %d", i), "")
	}
	openKanbanPaneOnBoard(t, h, b0.ID)
	tt := h.tt

	clickBoardSelector(t, tt)
	awaitKanban(t, tt, func() bool {
		for _, l := range tt.Menu() {
			if l == "Load more" {
				return true
			}
		}
		return false
	}, "selector Load more item shown")
	chooseOpenMenu(t, tt, "Load more")
	awaitKanban(t, tt, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		st := h.d.kanbanByWS[h.ws]
		return len(st.boards) == 55 && st.boardsCursor == ""
	}, "board selector loaded all 55 boards")

	// Search Load more pages 50 + 5 and dedupes by card ID.
	clickAccessNamed(t, tt, ui.RoleButton, "Search cards")
	awaitKanban(t, tt, func() bool {
		open, _, _, _, _ := searchInputSnapshot(h.d, h.ws)
		return open
	}, "search open for pagination")
	focusKanbanSearchInput(t, tt)
	tt.Type("Page needle")
	tt.Frame()
	tt.Advance(220 * time.Millisecond)
	awaitKanban(t, tt, func() bool {
		_, _, items, _, _ := searchInputSnapshot(h.d, h.ws)
		return len(items) == 50
	}, "first search page of 50 loaded")
	h.d.mu.Lock()
	hasMoreFirst := h.d.kanbanByWS[h.ws].searchHasMore
	h.d.mu.Unlock()
	if !hasMoreFirst {
		t.Fatal("searchHasMore false after first 50 of 55")
	}
	var rowX, rowY float32
	dlgInfo, _ := tt.AccessByRole(ui.RoleDialog, "Search cards")
	for _, a := range tt.AccessAll() {
		if a.Role == ui.RoleListItem && a.Bounds.W > 100 && a.Bounds.X >= dlgInfo.Bounds.X && a.Bounds.Y > dlgInfo.Bounds.Y {
			rowX, rowY = a.Bounds.X+a.Bounds.W/2, a.Bounds.Y+a.Bounds.H/2
			break
		}
	}
	if rowX == 0 {
		rowX, rowY = dlgInfo.Bounds.X+dlgInfo.Bounds.W/2, dlgInfo.Bounds.Y+dlgInfo.Bounds.H/2
	}
	for i := 0; i < 40; i++ {
		if info, ok := tt.AccessByRole(ui.RoleButton, "Load more"); ok && info.Bounds.W > 0 && info.Bounds.H > 0 {
			break
		}
		tt.Scroll(rowX, rowY, 0, 600)
		tt.Frame()
	}
	if info, ok := tt.AccessByRole(ui.RoleButton, "Load more"); !ok || info.Bounds.W == 0 {
		dlg, _ := tt.AccessByRole(ui.RoleDialog, "Search cards")
		t.Fatalf("Load more still offscreen: anchor=(%v,%v) dialog=%+v info=%+v ok=%v", rowX, rowY, dlg.Bounds, info, ok)
	}
	clickAccessNamed(t, tt, ui.RoleButton, "Load more")
	awaitKanban(t, tt, func() bool {
		_, _, items, _, _ := searchInputSnapshot(h.d, h.ws)
		return len(items) == 55
	}, "Load more appended remaining 5 hits")
	seen := map[string]bool{}
	for _, it := range searchItemsMust(h.d, h.ws) {
		if seen[it.Card.ID] {
			t.Fatalf("duplicate card %s across search pages", it.Card.ID)
		}
		seen[it.Card.ID] = true
	}
	h.d.mu.Lock()
	hasMoreAfter := h.d.kanbanByWS[h.ws].searchHasMore
	h.d.mu.Unlock()
	if hasMoreAfter {
		t.Fatal("searchHasMore still true after all 55 loaded")
	}
}

func samplePixelInCard(tt *ui.Tester, title string, px, py int) (color.RGBA, ui.Rect, bool) {
	info, ok := tt.AccessByRole(ui.RoleListItem, title)
	if !ok {
		return color.RGBA{}, ui.Rect{}, false
	}
	img := tt.Image()
	r := img.Bounds()
	if px < r.Min.X || px >= r.Max.X || py < r.Min.Y || py >= r.Max.Y {
		return color.RGBA{}, info.Bounds, false
	}
	return img.RGBAAt(px, py), info.Bounds, true
}

// TestKanbanSearchJumpHighlightPixelsAndClock proves spec §7.3 and acceptance
// 26 with rendered pixels and tester clock only: archived target board opens
// without changing includeArchived, target card deep below fold scrolls into
// view and gains focus, static SurfacePressed highlight restores the exact
// plain pixel after 2.2s, back-to-back jumps A->B replace the target/window,
// manual board switch clears highlight, and ReduceMotion behaves identically.
func TestKanbanSearchJumpHighlightPixelsAndClock(t *testing.T) {
	h := newKanbanDesktopHarness(t, []string{"kanban"})
	b1 := h.fx.AddBoard(h.ws, "Active board B1", false)
	h.fx.AddCard(b1.ID, "todo", "B1 filler", "")
	b2 := h.fx.AddBoard(h.ws, "Archived target B2", true)
	for i := 0; i < 19; i++ {
		h.fx.AddCard(b2.ID, "doing", fmt.Sprintf("Filler doing %d", i), "")
	}
	// Added via top-insert API -> reverse slice order; construct explicit order
	// directly so B sits immediately before deep target A in Doing.
	cardB := h.fx.AddCard(b2.ID, "doing", "Sibling target B", "near target A")
	cardA := h.fx.AddCard(b2.ID, "doing", "Deep target A", "bottom of doing")
	// Reorder fake doing so order is Filler..., cardB, cardA and positions ascend.
	h.fx.mu.Lock()
	{
		list := h.fx.cards[b2.ID]
		var bC, aC kfCard
		for _, c := range list {
			switch c.ID {
			case cardB.ID:
				bC = c
			case cardA.ID:
				aC = c
			default:
			}
		}

		var ordered []kfCard
		for i := 18; i >= 0; i-- {
			title := fmt.Sprintf("Filler doing %d", i)
			for _, c := range list {
				if c.Title == title {
					ordered = append(ordered, c)
				}
			}
		}
		ordered = append(ordered, bC, aC)
		h.fx.cards[b2.ID] = ordered
		h.fx.repositionLocked(b2.ID)
	}
	h.fx.mu.Unlock()

	openKanbanPaneOnBoard(t, h, b1.ID)
	tt := h.tt
	hitA := clientui.KanbanSearchHitVM{
		Card:    clientui.KanbanCardVM{ID: cardA.ID, Title: cardA.Title, Status: clientui.KanbanDoing},
		BoardID: b2.ID, BoardName: b2.Name, BoardArchived: true,
	}
	hitB := clientui.KanbanSearchHitVM{
		Card:    clientui.KanbanCardVM{ID: cardB.ID, Title: cardB.Title, Status: clientui.KanbanDoing},
		BoardID: b2.ID, BoardName: b2.Name, BoardArchived: true,
	}

	// First jump positions B2's Doing scroll so A and B are in view; let its
	// highlight expire to capture the plain baseline on exact coordinates.
	dOpenJump := func(hit clientui.KanbanSearchHitVM) {
		h.d.openKanbanSearchHit(h.ctx, hit)
		h.tt.Frame()
	}
	dOpenJump(hitA)
	awaitKanban(t, tt, func() bool {
		aInfo, aOK := tt.AccessByRole(ui.RoleListItem, cardA.Title)
		bInfo, bOK := tt.AccessByRole(ui.RoleListItem, cardB.Title)
		if !aOK || !bOK || aInfo.Bounds.W <= 0 || bInfo.Bounds.W <= 0 {
			return false
		}
		h.d.mu.Lock()
		hlReady := h.d.kanbanByWS[h.ws].hlReady
		h.d.mu.Unlock()
		return hlReady
	}, "deep target card A revealed into viewport")

	// Spec assertions on jump navigation and filter preservation.
	sel, explicit, showArchived, _ := kanbanStateSnapshot(h.d, h.ws)
	if sel != b2.ID || !explicit || showArchived {
		t.Fatalf("archived jump changed filter or failed selection: sel=%q explicit=%v showArchived=%v", sel, explicit, showArchived)
	}
	if got := kanbanPaneTabCount(h.d, paneTabKanban); got != 1 {
		t.Fatalf("jump opened extra tabs: %d", got)
	}
	if !tt.HasText("Archived") {
		t.Fatal("archived board badge text missing after jump")
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Add card: Todo"); ok {
		t.Fatal("archived jumped-to board shows Add card buttons")
	}
	doingGroup, _ := tt.AccessByRole(ui.RoleGroup, "Doing")
	aInfo, _ := tt.AccessByRole(ui.RoleListItem, cardA.Title)
	intersectW := min(aInfo.Bounds.X+aInfo.Bounds.W, doingGroup.Bounds.X+doingGroup.Bounds.W) - max(aInfo.Bounds.X, doingGroup.Bounds.X)
	intersectH := min(aInfo.Bounds.Y+aInfo.Bounds.H, doingGroup.Bounds.Y+doingGroup.Bounds.H) - max(aInfo.Bounds.Y, doingGroup.Bounds.Y)
	if aInfo.Bounds.W <= 0 || intersectW <= 0 || intersectH <= 0 {
		t.Fatalf("target card not intersecting Doing viewport: card=%+v group=%+v", aInfo.Bounds, doingGroup.Bounds)
	}
	if !aInfo.Focused && !tt.Focused(cardA.Title) {
		t.Fatalf("keyboard focus not moved to target card: %+v", aInfo)
	}
	// Selector list still excludes archived B2 while showArchived=false.
	clickBoardSelector(t, tt)
	for _, l := range tt.Menu() {
		if strings.Contains(l, b2.Name) {
			t.Fatalf("selector list included archived B2 despite includeArchived=false: %q", tt.Menu())
		}
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// Advance past first jump's highlight to obtain plain baseline pixels.
	tt.Move(2, 2)
	tt.Advance(clientui.KanbanHighlightWindow + 100*time.Millisecond)
	tt.Frame()
	tt.Frame()

	a0, okA := tt.AccessByRole(ui.RoleListItem, cardA.Title)
	b0, okB := tt.AccessByRole(ui.RoleListItem, cardB.Title)
	if !okA || !okB {
		t.Fatal("A or B bounds missing after reveal")
	}
	ax, ay := int(a0.Bounds.X+4), int(a0.Bounds.Y+a0.Bounds.H/2)
	bx, by := int(b0.Bounds.X+4), int(b0.Bounds.Y+b0.Bounds.H/2)
	plainA, _, _ := samplePixelInCard(tt, cardA.Title, ax, ay)
	plainB, _, _ := samplePixelInCard(tt, cardB.Title, bx, by)
	rgbaOf := func(c ui.Color) color.RGBA { return color.RGBA{R: c.R, G: c.G, B: c.B, A: 255} }
	thLight, thDark := clientui.ThemeFor(false), clientui.ThemeFor(true)
	var activeTheme *ui.Theme
	switch plainA {
	case rgbaOf(clientui.InputSurface(thLight)):
		activeTheme = thLight
	case rgbaOf(clientui.InputSurface(thDark)):
		activeTheme = thDark
	default:
		t.Fatalf("baseline pixel %+v is not card InputSurface token (light=%+v dark=%+v)", plainA, rgbaOf(clientui.InputSurface(thLight)), rgbaOf(clientui.InputSurface(thDark)))
	}
	columnBase := blendTestColor(color.RGBA{R: activeTheme.Background.R, G: activeTheme.Background.G, B: activeTheme.Background.B, A: 255}, activeTheme.Surface)
	expectedPressed := blendTestColor(columnBase, activeTheme.SurfacePressed)

	// Jump A again from plain baseline -> highlighted pixel differs and equals
	// SurfacePressed; after 2.2s advances exact same coordinate restores plainA.
	dOpenJump(hitA)
	var themePressed color.RGBA
	awaitKanban(t, tt, func() bool {
		p, _, ok := samplePixelInCard(tt, cardA.Title, ax, ay)
		if ok && closeTestColor(p, expectedPressed, 3) {
			themePressed = p
			return true
		}
		return false
	}, fmt.Sprintf("A pixel equals blended SurfacePressed (%+v); plain was %+v", expectedPressed, plainA))

	hlAtA := func() time.Time {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		return h.d.kanbanByWS[h.ws].hlAt
	}()
	if dt := tt.Now().Sub(hlAtA); dt != 0 {
		t.Logf("hlAt relative to tester now: %v", dt)
	}
	tt.Advance(clientui.KanbanHighlightWindow + 50*time.Millisecond)
	tt.Frame()
	restoredA, _, ok := samplePixelInCard(tt, cardA.Title, ax, ay)
	if !ok || restoredA != plainA {
		t.Fatalf("A pixel did not restore exactly after window: got=%+v want=%+v", restoredA, plainA)
	}

	// Back-to-back A then B: t=0 jump A, t=1.0s jump B -> A plain immediately,
	// t=2.3s B still highlighted, t=3.3s B restored to its plain pixel.
	dOpenJump(hitA)
	awaitKanban(t, tt, func() bool {
		p, _, ok := samplePixelInCard(tt, cardA.Title, ax, ay)
		return ok && p == themePressed
	}, "A highlighted before back-to-back B")
	tt.Advance(1 * time.Second)
	dOpenJump(hitB)
	awaitKanban(t, tt, func() bool {
		p, _, ok := samplePixelInCard(tt, cardB.Title, bx, by)
		return ok && p == themePressed
	}, "B highlighted immediately after replacing A")
	aAfterSwitch, _, _ := samplePixelInCard(tt, cardA.Title, ax, ay)
	if aAfterSwitch != plainA {
		t.Fatalf("A not restored immediately when B replaced it: got=%+v want=%+v", aAfterSwitch, plainA)
	}
	tt.Advance(1300 * time.Millisecond)
	tt.Frame()
	bAt23, _, _ := samplePixelInCard(tt, cardB.Title, bx, by)
	if bAt23 != themePressed {
		t.Fatalf("B should still be highlighted at t=2.3s from A (1.3s from B): got=%+v", bAt23)
	}
	tt.Advance(1000 * time.Millisecond)
	tt.Frame()
	bAt33, _, _ := samplePixelInCard(tt, cardB.Title, bx, by)
	if bAt33 != plainB {
		t.Fatalf("B should be restored at t=3.3s: got=%+v want=%+v", bAt33, plainB)
	}

	// Manual board switch during highlight clears target; switching back shows none.
	dOpenJump(hitA)
	awaitKanban(t, tt, func() bool {
		p, _, ok := samplePixelInCard(tt, cardA.Title, ax, ay)
		return ok && p == themePressed
	}, "A highlighted before manual switch")
	clickBoardSelector(t, tt)
	chooseOpenMenu(t, tt, b1.Name)
	awaitKanban(t, tt, func() bool {
		sel, _, _, _ := kanbanStateSnapshot(h.d, h.ws)
		return sel == b1.ID
	}, "manual switch to B1 via selector")
	h.d.mu.Lock()
	st := h.d.kanbanByWS[h.ws]
	leftover := st.hlBoardID != "" || st.hlCardID != ""
	h.d.mu.Unlock()
	if leftover {
		t.Fatal("manual board switch left stale highlight target")
	}
	dSelectBoard(h.d, h.ws, b2.ID)
	openKanbanPaneOnBoard(t, h, b2.ID)
	h.d.mu.Lock()
	backHL := h.d.kanbanByWS[h.ws].hlBoardID != ""
	h.d.mu.Unlock()
	if backHL {
		t.Fatal("switching back to B2 resurrected old highlight")
	}

	// ReduceMotion preference still shows static highlight and restores it.
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	dOpenJump(hitA)
	awaitKanban(t, tt, func() bool {
		h.d.mu.Lock()
		active := h.d.kanbanByWS[h.ws].hlBoardID == b2.ID && h.d.kanbanByWS[h.ws].hlCardID == cardA.ID
		h.d.mu.Unlock()
		p, _, ok := samplePixelInCard(tt, cardA.Title, ax, ay)
		return active && ok && p != plainA
	}, "ReduceMotion static highlight visible")
	tt.Advance(clientui.KanbanHighlightWindow + 50*time.Millisecond)
	tt.Frame()
	if p, _, _ := samplePixelInCard(tt, cardA.Title, ax, ay); p != plainA {
		t.Fatalf("ReduceMotion highlight did not restore: got=%+v want=%+v", p, plainA)
	}
	tt.SetPreferences(ui.Preferences{})

	// Jump to a card deleted since indexing: no highlight, short Card deleted toast.
	deadCard := h.fx.AddCard(b2.ID, "todo", "Soon deleted target", "")
	dSelectBoard(h.d, h.ws, b1.ID)
	openKanbanPaneOnBoard(t, h, b1.ID)
	h.fx.deleteCardForTest(b2.ID, deadCard.ID)
	h.d.openKanbanSearchHit(h.ctx, clientui.KanbanSearchHitVM{
		Card:    clientui.KanbanCardVM{ID: deadCard.ID, Title: deadCard.Title},
		BoardID: b2.ID, BoardName: b2.Name, BoardArchived: true,
	})
	tt.Frame()
	awaitKanban(t, tt, func() bool { return tt.HasText("Card deleted") || h.d.hasPendingToast("Card deleted") }, "Card deleted toast shown")
	if !kanbanHasNoHighlight(h.d, h.ws) {
		t.Fatal("deleted jump card left an active highlight target")
	}

	// Deleting the currently open board externally -> detail 404 falls back and toasts.
	dSelectBoard(h.d, h.ws, b1.ID)
	openKanbanPaneOnBoard(t, h, b1.ID)
	otherActive := h.fx.AddBoard(h.ws, "Fallback active board", false)
	h.fx.deleteBoardExternally(b1.ID)
	h.fake.publish(wireEnvelope("kanban.changed", "", `{"boardID":"`+b1.ID+`"}`))
	awaitKanban(t, tt, func() bool {
		sel, _, _, _ := kanbanStateSnapshot(h.d, h.ws)
		return sel == otherActive.ID
	}, "404 on deleted current board falls back to first remaining active board")
	awaitKanban(t, tt, func() bool { return tt.HasText("Board deleted") || h.d.hasPendingToast("Board deleted") }, "Board deleted toast shown")
}

func kanbanHasNoHighlight(d *Desktop, wsID string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.kanbanByWS[wsID]
	return st != nil && st.hlBoardID == "" && st.hlCardID == ""
}

func (f *kanbanFixture) deleteCardForTest(boardID, cardID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	list := f.cards[boardID]
	out := make([]kfCard, 0, len(list))
	for _, c := range list {
		if c.ID != cardID {
			out = append(out, c)
		}
	}
	f.cards[boardID] = out
	f.repositionLocked(boardID)
}

func blendTestColor(bg color.RGBA, fg ui.Color) color.RGBA {
	a := float32(fg.A) / 255.0
	mix := func(b, f uint8) uint8 {
		v := float32(f)*a + float32(b)*(1-a)
		n := int(v + 0.5)
		if n > 255 {
			n = 255
		}
		return uint8(n)
	}
	return color.RGBA{R: mix(bg.R, fg.R), G: mix(bg.G, fg.G), B: mix(bg.B, fg.B), A: 255}
}

func closeTestColor(got, want color.RGBA, tol int) bool {
	d := func(a, b uint8) int {
		if a > b {
			return int(a - b)
		}
		return int(b - a)
	}
	return d(got.R, want.R) <= tol && d(got.G, want.G) <= tol && d(got.B, want.B) <= tol
}

// TestKanbanStatusDropdownAndDragEscape proves status changes go through
// the single dropdown (with no Move up/Move down buttons anywhere in the
// form) and Escape-cancels-drag without /move or click.
func TestKanbanStatusDropdownAndDragEscape(t *testing.T) {
	h := newKanbanDesktopHarness(t, []string{"kanban"})
	b := h.fx.AddBoard(h.ws, "Status dropdown board", false)
	h.fx.AddCard(b.ID, "todo", "Step card A", "")
	h.fx.AddCard(b.ID, "todo", "Step card B", "")
	h.fx.AddCard(b.ID, "todo", "Step card C", "")
	fxOrder := h.fx.cardsFor(b.ID)
	topCard, lastCard := fxOrder[0], fxOrder[2]

	openKanbanPaneOnBoard(t, h, b.ID)
	tt := h.tt

	clickAccessNamed(t, tt, ui.RoleListItem, topCard.Title)
	awaitKanban(t, tt, func() bool { _, ok := tt.AccessByRole(ui.RoleTextField, "Title"); return ok }, "card edit form opened")
	for _, gone := range []string{"Move up", "Move down"} {
		if _, ok := tt.AccessByRole(ui.RoleButton, gone); ok {
			t.Fatalf("form must not render %q button", gone)
		}
	}
	chooseDesktopKanbanStatus(t, tt, "Doing")

	clickAccessNamed(t, tt, ui.RoleButton, "Save")
	awaitKanban(t, tt, func() bool {
		_, open := tt.AccessByRole(ui.RoleTextField, "Title")
		c, found := h.fx.cardByID(b.ID, topCard.ID)
		return !open && found && c.Status == "doing"
	}, "dropdown status change saved via PATCH and closed form")
	movesAfterSave := h.fx.moveCount()
	if movesAfterSave != 0 {
		t.Fatalf("dropdown + Save should use PATCH, not /move (got %d /move)", movesAfterSave)
	}

	// Escape mid-drag cancels: card stays in original column, no /move, no edit.
	cInfo, _ := tt.AccessByRole(ui.RoleListItem, lastCard.Title)
	doingGroup, _ := tt.AccessByRole(ui.RoleGroup, "Doing")
	fromX, fromY := cInfo.Bounds.X+cInfo.Bounds.W/2, cInfo.Bounds.Y+cInfo.Bounds.H/2
	toX, toY := doingGroup.Bounds.X+doingGroup.Bounds.W/2, doingGroup.Bounds.Y+doingGroup.Bounds.H*2/3
	tt.Press(fromX, fromY)
	tt.Move(fromX+20, fromY+6)
	tt.Move(toX, toY)
	tt.Frame()
	tt.Image() // paint drag ghost frame
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	tt.Release(toX, toY)
	tt.Frame()
	tt.Frame()
	if afterMoves := h.fx.moveCount(); afterMoves != movesAfterSave {
		t.Fatalf("Escape-cancelled drag issued /move: %d -> %d", movesAfterSave, afterMoves)
	}
	if st, ok := cardStatusInLocal(h.d, h.ws, lastCard.ID); !ok || st != clientcore.KanbanCardStatusTodo {
		t.Fatalf("Escape-cancelled drag changed card status: %s", st)
	}
	if _, open := tt.AccessByRole(ui.RoleTextField, "Title"); open {
		t.Fatal("Escape-cancelled drag opened card edit modal")
	}
}

func chooseDesktopKanbanStatus(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	clickAccessNamed(t, tt, ui.RoleMenuButton, "Status")
	tt.Advance(250 * time.Millisecond)
	tt.Frame()
	item, ok := tt.AccessByRole(ui.RoleMenuItem, label)
	if !ok || item.Bounds.W <= 0 {
		t.Fatalf("status option %q missing in dropdown: ok=%v texts=%q", label, ok, tt.Texts())
	}
	tt.ClickAt(item.Bounds.X+item.Bounds.W/2, item.Bounds.Y+item.Bounds.H/2)
	tt.Frame()
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
}

// TestKanbanSearchAutoFocusOnOpenWithoutClick proves keyboard-first open:
// after clicking the toolbar Search cards button, the search field itself
// has focus on its first frame and Esc closes on first press with text typed.
func TestKanbanSearchAutoFocusOnOpenWithoutClick(t *testing.T) {
	h := newKanbanDesktopHarness(t, []string{"kanban"})
	b := h.fx.AddBoard(h.ws, "AutoFocus board", false)
	h.fx.AddCard(b.ID, "todo", "AutoFocus card", "")
	openKanbanPaneOnBoard(t, h, b.ID)
	tt := h.tt

	clickAccessNamed(t, tt, ui.RoleButton, "Search cards")
	tt.Frame()
	tt.Type("AutoFocus")
	tt.Frame()
	_, q, _, _, _ := searchInputSnapshot(h.d, h.ws)
	if q != "AutoFocus" {
		t.Fatalf("search input was not auto-focused on open: query=%q", q)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	open, _, _, _, _ := searchInputSnapshot(h.d, h.ws)
	if open {
		t.Fatal("first Esc did not close auto-focused search dialog")
	}
}
