package mobileui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// Kanban mobile fixtures and behavior tests. All tests run with the default
// English catalog and never call t.Parallel because Tester locale and MyGo
// text settings are process-wide.

type kanbanFixtureCard struct {
	ID       string
	BoardID  string
	Status   string
	Title    string
	Notes    string
	Position string
	Revision int64
	Created  int64
	Updated  int64
}

type kanbanFixtureBoard struct {
	ID         string
	Name       string
	Archived   bool
	ArchivedAt int64
	Revision   int64
	CardsRev   int64
	Created    int64
	Updated    int64
	Cards      []kanbanFixtureCard
}

type kanbanRecordedRequest struct {
	Method string
	Path   string
	Query  url.Values
	Body   map[string]any
}

type kanbanFixture struct {
	mu         sync.Mutex
	wire       *wireServer
	wsID       string
	boards     map[string]*kanbanFixtureBoard
	boardOrder []string
	nextBoard  int
	nextCard   int
	requests   []kanbanRecordedRequest
	// moveGate, when non-nil, is closed or received from by /move to hold a
	// response open for optimistic tests.
	failMoveStatus int
	failMoveCode   string
}

func newKanbanFixture() *kanbanFixture {
	return &kanbanFixture{boards: map[string]*kanbanFixtureBoard{}}
}

func (f *kanbanFixture) boardIDPath(wsID, boardID string) string {
	return "/api/v1/workspaces/" + wsID + "/kanban/boards/" + boardID
}

func (f *kanbanFixture) cardIDPath(wsID, boardID, cardID string) string {
	return f.boardIDPath(wsID, boardID) + "/cards/" + cardID
}

func (f *kanbanFixture) boardJSON(b *kanbanFixtureBoard) map[string]any {
	m := map[string]any{
		"id":            b.ID,
		"workspaceID":   wireWorkspace,
		"name":          b.Name,
		"revision":      b.Revision,
		"cardsRevision": b.CardsRev,
		"created":       b.Created,
		"updated":       b.Updated,
	}
	if b.Archived {
		m["archivedAt"] = b.ArchivedAt
	}
	return m
}

func cardJSON(c kanbanFixtureCard) map[string]any {
	return map[string]any{
		"id":       c.ID,
		"boardID":  c.BoardID,
		"status":   c.Status,
		"title":    c.Title,
		"notes":    c.Notes,
		"position": c.Position,
		"revision": c.Revision,
		"created":  c.Created,
		"updated":  c.Updated,
	}
}

func (f *kanbanFixture) reindexBoardLocked(b *kanbanFixtureBoard) {
	// Order columns todo, doing, done and preserve relative slice order within
	// each status, assigning fresh ascending binary keys.
	statusOrder := map[string]int{"todo": 0, "doing": 1, "done": 2}
	sort.SliceStable(b.Cards, func(i, j int) bool {
		return statusOrder[b.Cards[i].Status] < statusOrder[b.Cards[j].Status]
	})
	counts := map[string]int{}
	for i := range b.Cards {
		s := b.Cards[i].Status
		counts[s]++
		b.Cards[i].Position = fmt.Sprintf("p%06d", counts[s])
	}
}

func (f *kanbanFixture) addBoard(name string, archived bool) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextBoard++
	id := fmt.Sprintf("kbd_0192f3a0-7b1c-7d2e-8f3a-%012x", f.nextBoard)
	now := time.Now().UnixMilli() + int64(f.nextBoard)
	b := &kanbanFixtureBoard{
		ID: id, Name: name, Archived: archived, Revision: 1, CardsRev: 1,
		Created: now, Updated: now, Cards: []kanbanFixtureCard{},
	}
	if archived {
		b.ArchivedAt = now
	}
	f.boards[id] = b
	f.boardOrder = append(f.boardOrder, id)
	if f.wire != nil {
		f.registerBoardRoutesLocked(f.wire, f.wsID, id)
	}
	return id
}

func (f *kanbanFixture) addCard(boardID, status, title, notes string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextCard++
	id := fmt.Sprintf("kdc_0192f3a0-7b1c-7d2e-8f3a-%012x", f.nextCard)
	b := f.boards[boardID]
	now := time.Now().UnixMilli()
	c := kanbanFixtureCard{
		ID: id, BoardID: boardID, Status: status, Title: title, Notes: notes,
		Revision: 1, Created: now, Updated: now,
	}
	insertAt := len(b.Cards)
	for i := range b.Cards {
		if b.Cards[i].Status == status {
			insertAt = i
			break
		}
	}
	b.Cards = append(b.Cards, kanbanFixtureCard{})
	copy(b.Cards[insertAt+1:], b.Cards[insertAt:])
	b.Cards[insertAt] = c
	f.reindexBoardLocked(b)
	if f.wire != nil {
		f.registerCardRoutesLocked(f.wire, f.wsID, boardID, id)
	}
	return id
}

func (f *kanbanFixture) installRoutes(ws *wireServer, wsID string) {
	f.mu.Lock()
	f.wire = ws
	f.wsID = wsID
	f.mu.Unlock()
	base := "/api/v1/workspaces/" + wsID + "/kanban"
	boardsPath := base + "/boards"
	searchPath := base + "/cards/search"

	ws.setRouteFunc("GET", boardsPath, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.recordLocked(r)
		includeArchived := r.URL.Query().Get("includeArchived") == "true"
		limit := mobileKanbanPageSize
		if v := r.URL.Query().Get("limit"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				limit = n
			}
		}
		start := 0
		if cur := r.URL.Query().Get("cursor"); cur != "" {
			start, _ = strconv.Atoi(cur)
		}
		items := make([]map[string]any, 0)
		index := 0
		for _, id := range f.boardOrder {
			b := f.boards[id]
			if b == nil || (b.Archived && !includeArchived) {
				continue
			}
			if index < start {
				index++
				continue
			}
			if len(items) >= limit {
				break
			}
			items = append(items, f.boardJSON(b))
			index++
		}
		next := index
		resp := map[string]any{"items": items}
		if next < lenVisibleBoards(f, includeArchived) {
			resp["nextCursor"] = strconv.Itoa(next)
		}
		writeRawJSON(w, http.StatusOK, mustJSONString(resp))
	})

	ws.setRouteFunc("POST", boardsPath, func(w http.ResponseWriter, r *http.Request) {
		body := fixtureRequestBody(ws, r.URL.Path)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.recordBodyLocked(r, body)
		name := strings.TrimSpace(jsonStringField(body, "name"))
		if name == "" {
			writeKanbanError(w, http.StatusBadRequest, "invalid_params")
			return
		}
		f.nextBoard++
		id := fmt.Sprintf("kbd_0192f3a0-7b1c-7d2e-8f3a-%012x", f.nextBoard)
		now := time.Now().UnixMilli()
		b := &kanbanFixtureBoard{
			ID: id, Name: name, Revision: 1, CardsRev: 1, Created: now, Updated: now,
			Cards: []kanbanFixtureCard{},
		}
		f.boards[id] = b
		f.boardOrder = append(f.boardOrder, id)
		f.registerBoardRoutesLocked(ws, wsID, id)
		writeRawJSON(w, http.StatusCreated, mustJSONString(f.boardJSON(b)))
	})

	ws.setRouteFunc("GET", searchPath, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.recordLocked(r)
		q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
		includeArchived := r.URL.Query().Get("includeArchived") == "true"
		limit := mobileKanbanPageSize
		if v := r.URL.Query().Get("limit"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				limit = n
			}
		}
		start := 0
		if cur := r.URL.Query().Get("cursor"); cur != "" {
			start, _ = strconv.Atoi(cur)
		}
		hits := make([]map[string]any, 0)
		total := 0
		for _, id := range f.boardOrder {
			b := f.boards[id]
			if b == nil || (b.Archived && !includeArchived) {
				continue
			}
			for _, c := range b.Cards {
				if q == "" || !strings.Contains(strings.ToLower(c.Title), q) && !strings.Contains(strings.ToLower(c.Notes), q) {
					continue
				}
				total++
				if total <= start || len(hits) >= limit {
					continue
				}
				hit := map[string]any{"card": cardJSON(c), "boardName": b.Name}
				if b.Archived {
					hit["boardArchivedAt"] = b.ArchivedAt
				}
				hits = append(hits, hit)
			}
		}
		resp := map[string]any{"items": hits}
		if next := start + len(hits); next < total {
			resp["nextCursor"] = strconv.Itoa(next)
		}
		writeRawJSON(w, http.StatusOK, mustJSONString(resp))
	})

	// Register per-board and per-card routes for boards/cards seeded before
	// installRoutes is called (tests seed before building the harness).
	f.mu.Lock()
	for _, id := range append([]string(nil), f.boardOrder...) {
		f.registerBoardRoutesLocked(ws, wsID, id)
	}
	f.mu.Unlock()
}

func lenVisibleBoards(f *kanbanFixture, includeArchived bool) int {
	n := 0
	for _, b := range f.boards {
		if includeArchived || !b.Archived {
			n++
		}
	}
	return n
}

func (f *kanbanFixture) registerBoardRoutesLocked(ws *wireServer, wsID, boardID string) {
	bPath := f.boardIDPath(wsID, boardID)
	cardsPath := bPath + "/cards"

	ws.setRouteFunc("GET", bPath, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.recordLocked(r)
		b := f.boards[boardID]
		if b == nil {
			writeKanbanError(w, http.StatusNotFound, "kanban_board_not_found")
			return
		}
		cards := make([]map[string]any, 0, len(b.Cards))
		for _, c := range b.Cards {
			cards = append(cards, cardJSON(c))
		}
		writeRawJSON(w, http.StatusOK, mustJSONString(map[string]any{"board": f.boardJSON(b), "cards": cards}))
	})

	ws.setRouteFunc("PATCH", bPath, func(w http.ResponseWriter, r *http.Request) {
		body := fixtureRequestBody(ws, r.URL.Path)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.recordBodyLocked(r, body)
		b := f.boards[boardID]
		if b == nil {
			writeKanbanError(w, http.StatusNotFound, "kanban_board_not_found")
			return
		}
		baseRev := int64FromAny(body["baseRevision"])
		if baseRev != b.Revision {
			writeKanbanError(w, http.StatusConflict, "kanban_board_conflict")
			return
		}
		newName := b.Name
		if v, ok := body["name"].(string); ok {
			if b.Archived {
				if archVal, hasArch := body["archived"].(bool); !hasArch || !archVal {
					writeKanbanError(w, http.StatusConflict, "kanban_board_archived")
					return
				}
			}
			newName = strings.TrimSpace(v)
		}
		archVal := b.Archived
		archChanged := false
		if v, ok := body["archived"].(bool); ok {
			archChanged = v != b.Archived
			archVal = v
		}
		if newName != b.Name || archChanged {
			b.Name = newName
			b.Archived = archVal
			if archVal {
				if b.ArchivedAt == 0 {
					b.ArchivedAt = time.Now().UnixMilli()
				}
			} else {
				b.ArchivedAt = 0
			}
			b.Revision++
			b.Updated = time.Now().UnixMilli()
		}
		writeRawJSON(w, http.StatusOK, mustJSONString(f.boardJSON(b)))
	})

	ws.setRouteFunc("DELETE", bPath, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.recordLocked(r)
		b := f.boards[boardID]
		if b == nil {
			writeKanbanError(w, http.StatusNotFound, "kanban_board_not_found")
			return
		}
		delete(f.boards, boardID)
		kept := make([]string, 0, len(f.boardOrder))
		for _, id := range f.boardOrder {
			if id != boardID {
				kept = append(kept, id)
			}
		}
		f.boardOrder = kept
		w.WriteHeader(http.StatusNoContent)
	})

	ws.setRouteFunc("POST", cardsPath, func(w http.ResponseWriter, r *http.Request) {
		body := fixtureRequestBody(ws, r.URL.Path)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.recordBodyLocked(r, body)
		b := f.boards[boardID]
		if b == nil {
			writeKanbanError(w, http.StatusNotFound, "kanban_board_not_found")
			return
		}
		if b.Archived {
			writeKanbanError(w, http.StatusConflict, "kanban_board_archived")
			return
		}
		title := strings.TrimSpace(jsonStringField(body, "title"))
		if title == "" {
			writeKanbanError(w, http.StatusBadRequest, "invalid_params")
			return
		}
		f.nextCard++
		id := fmt.Sprintf("kdc_0192f3a0-7b1c-7d2e-8f3a-%012x", f.nextCard)
		now := time.Now().UnixMilli()
		c := kanbanFixtureCard{
			ID: id, BoardID: boardID, Status: jsonStringField(body, "status"),
			Title: title, Notes: jsonStringField(body, "notes"), Revision: 1, Created: now, Updated: now,
		}
		insertAt := len(b.Cards)
		for i := range b.Cards {
			if b.Cards[i].Status == c.Status {
				insertAt = i
				break
			}
		}
		b.Cards = append(b.Cards, kanbanFixtureCard{})
		copy(b.Cards[insertAt+1:], b.Cards[insertAt:])
		b.Cards[insertAt] = c
		f.reindexBoardLocked(b)
		b.CardsRev++
		b.Updated = now
		for i := range b.Cards {
			if b.Cards[i].ID == id {
				f.registerCardRoutesLocked(ws, wsID, boardID, id)
				writeRawJSON(w, http.StatusCreated, mustJSONString(map[string]any{
					"card": cardJSON(b.Cards[i]), "cardsRevision": b.CardsRev,
				}))
				return
			}
		}
	})
}

func (f *kanbanFixture) registerCardRoutesLocked(ws *wireServer, wsID, boardID, cardID string) {
	cPath := f.cardIDPath(wsID, boardID, cardID)
	movePath := cPath + "/move"

	ws.setRouteFunc("PATCH", cPath, func(w http.ResponseWriter, r *http.Request) {
		body := fixtureRequestBody(ws, r.URL.Path)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.recordBodyLocked(r, body)
		b := f.boards[boardID]
		if b == nil {
			writeKanbanError(w, http.StatusNotFound, "kanban_card_not_found")
			return
		}
		idx := f.findCardIndexLocked(b, cardID)
		if idx < 0 {
			writeKanbanError(w, http.StatusNotFound, "kanban_card_not_found")
			return
		}
		c := b.Cards[idx]
		if int64FromAny(body["baseRevision"]) != c.Revision {
			writeKanbanError(w, http.StatusConflict, "kanban_card_conflict")
			return
		}
		if b.Archived {
			writeKanbanError(w, http.StatusConflict, "kanban_board_archived")
			return
		}
		changed := false
		if v, ok := body["title"].(string); ok && v != c.Title {
			c.Title = strings.TrimSpace(v)
			changed = true
		}
		if v, ok := body["notes"].(string); ok && v != c.Notes {
			c.Notes = v
			changed = true
		}
		statusChanged := false
		if v, ok := body["status"].(string); ok && v != c.Status {
			c.Status = v
			changed = true
			statusChanged = true
		}
		if changed {
			c.Revision++
			c.Updated = time.Now().UnixMilli()
			b.Updated = c.Updated
			if statusChanged {
				b.CardsRev++
				// Move card to end of target column: remove then append after
				// last same-status card.
				b.Cards = append(append([]kanbanFixtureCard(nil), b.Cards[:idx]...), b.Cards[idx+1:]...)
				insertAt := len(b.Cards)
				for i := range b.Cards {
					if b.Cards[i].Status == c.Status {
						insertAt = i + 1
					}
				}
				b.Cards = append(b.Cards, kanbanFixtureCard{})
				copy(b.Cards[insertAt+1:], b.Cards[insertAt:])
				b.Cards[insertAt] = c
			} else {
				b.Cards[idx] = c
			}
			f.reindexBoardLocked(b)
		}
		for i := range b.Cards {
			if b.Cards[i].ID == cardID {
				writeRawJSON(w, http.StatusOK, mustJSONString(map[string]any{
					"card": cardJSON(b.Cards[i]), "cardsRevision": b.CardsRev,
				}))
				return
			}
		}
	})

	ws.setRouteFunc("DELETE", cPath, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.recordLocked(r)
		b := f.boards[boardID]
		if b == nil {
			writeKanbanError(w, http.StatusNotFound, "kanban_card_not_found")
			return
		}
		idx := f.findCardIndexLocked(b, cardID)
		if idx < 0 {
			writeKanbanError(w, http.StatusNotFound, "kanban_card_not_found")
			return
		}
		baseRev, _ := strconv.ParseInt(r.URL.Query().Get("baseRevision"), 10, 64)
		if baseRev != b.Cards[idx].Revision {
			writeKanbanError(w, http.StatusConflict, "kanban_card_conflict")
			return
		}
		if b.Archived {
			writeKanbanError(w, http.StatusConflict, "kanban_board_archived")
			return
		}
		b.Cards = append(append([]kanbanFixtureCard(nil), b.Cards[:idx]...), b.Cards[idx+1:]...)
		f.reindexBoardLocked(b)
		b.CardsRev++
		b.Updated = time.Now().UnixMilli()
		w.WriteHeader(http.StatusNoContent)
	})

	ws.setRouteFunc("POST", movePath, func(w http.ResponseWriter, r *http.Request) {
		body := fixtureRequestBody(ws, r.URL.Path)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.recordBodyLocked(r, body)
		b := f.boards[boardID]
		if b == nil {
			writeKanbanError(w, http.StatusNotFound, "kanban_card_not_found")
			return
		}
		if b.Archived {
			writeKanbanError(w, http.StatusConflict, "kanban_board_archived")
			return
		}
		if f.failMoveStatus != 0 {
			code := f.failMoveCode
			if code == "" {
				code = "kanban_order_conflict"
			}
			status := f.failMoveStatus
			f.failMoveStatus = 0
			writeKanbanError(w, status, code)
			return
		}
		if int64FromAny(body["baseCardsRevision"]) != b.CardsRev {
			writeKanbanError(w, http.StatusConflict, "kanban_order_conflict")
			return
		}
		idx := f.findCardIndexLocked(b, cardID)
		if idx < 0 {
			writeKanbanError(w, http.StatusNotFound, "kanban_card_not_found")
			return
		}
		targetStatus := jsonStringField(body, "status")
		beforeID := ""
		if raw, exists := body["beforeCardID"]; exists && raw != nil {
			beforeID, _ = raw.(string)
		}
		// Build new flat order: remove moved card, find anchor among target
		// column's remaining cards, insert there (end when beforeID == "").
		moved := b.Cards[idx]
		without := append(append([]kanbanFixtureCard(nil), b.Cards[:idx]...), b.Cards[idx+1:]...)
		anchorPos := -1
		if beforeID != "" {
			if beforeID == cardID {
				writeKanbanError(w, http.StatusConflict, "kanban_order_conflict")
				return
			}
			for i := range without {
				if without[i].Status == targetStatus && without[i].ID == beforeID {
					anchorPos = i
					break
				}
			}
			if anchorPos < 0 {
				writeKanbanError(w, http.StatusConflict, "kanban_order_conflict")
				return
			}
		} else {
			// After last remaining card of target column.
			lastColIdx := -1
			for i := range without {
				if without[i].Status == targetStatus {
					lastColIdx = i
				}
			}
			if lastColIdx >= 0 {
				anchorPos = lastColIdx + 1
			} else {
				anchorPos = len(without)
			}
		}
		moved.Status = targetStatus
		next := make([]kanbanFixtureCard, 0, len(b.Cards))
		next = append(next, without[:anchorPos]...)
		next = append(next, moved)
		next = append(next, without[anchorPos:]...)

		// Compare column relative order to detect no-op moves.
		colBefore := []string{}
		colAfter := []string{}
		for _, c := range b.Cards {
			if c.Status == targetStatus {
				colBefore = append(colBefore, c.ID)
			}
		}
		for _, c := range next {
			if c.Status == targetStatus {
				colAfter = append(colAfter, c.ID)
			}
		}
		oldIdx := idx
		if equalStrings(colBefore, colAfter) && b.Cards[oldIdx].Status == targetStatus {
			writeRawJSON(w, http.StatusOK, mustJSONString(map[string]any{
				"card": cardJSON(moved), "cardsRevision": b.CardsRev,
			}))
			return
		}
		moved.Revision++
		moved.Updated = time.Now().UnixMilli()
		// Replace moved entry in next with updated revision.
		for i := range next {
			if next[i].ID == cardID {
				next[i] = moved
				break
			}
		}
		b.Cards = next
		f.reindexBoardLocked(b)
		b.CardsRev++
		b.Updated = moved.Updated
		writeRawJSON(w, http.StatusOK, mustJSONString(map[string]any{
			"card": cardJSON(moved), "cardsRevision": b.CardsRev,
		}))
	})
}

func (f *kanbanFixture) findCardIndexLocked(b *kanbanFixtureBoard, cardID string) int {
	for i := range b.Cards {
		if b.Cards[i].ID == cardID {
			return i
		}
	}
	return -1
}

func (f *kanbanFixture) recordLocked(r *http.Request) {
	f.requests = append(f.requests, kanbanRecordedRequest{
		Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Body: map[string]any{},
	})
}

func (f *kanbanFixture) recordBodyLocked(r *http.Request, body map[string]any) {
	f.requests = append(f.requests, kanbanRecordedRequest{
		Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Body: body,
	})
}

func (f *kanbanFixture) requestsMatching(method, pathSuffix string) []kanbanRecordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]kanbanRecordedRequest, 0)
	for _, req := range f.requests {
		if req.Method == method && strings.HasSuffix(req.Path, pathSuffix) {
			out = append(out, req)
		}
	}
	return out
}

func (f *kanbanFixture) cardTitle(boardID, cardID string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.boards[boardID]
	if b == nil {
		return ""
	}
	for _, c := range b.Cards {
		if c.ID == cardID {
			return c.Title
		}
	}
	return ""
}

func (f *kanbanFixture) setCardServerEdit(boardID, cardID, title string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.boards[boardID]
	idx := f.findCardIndexLocked(b, cardID)
	b.Cards[idx].Title = title
	b.Cards[idx].Revision++
}

func fixtureRequestBody(ws *wireServer, path string) map[string]any {
	ws.mu.Lock()
	posts := ws.posts[pathSuffix(path)]
	var raw string
	if len(posts) > 0 {
		raw = posts[len(posts)-1]
	}
	ws.mu.Unlock()
	var body map[string]any
	_ = json.Unmarshal([]byte(raw), &body)
	if body == nil {
		body = map[string]any{}
	}
	return body
}

func writeKanbanError(w http.ResponseWriter, status int, code string) {
	writeRawJSON(w, status, fmt.Sprintf(`{"error":{"type":"api","code":%q,"message":"fixture error","status":%d}}`, code, status))
}

func mustJSONString(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func jsonStringField(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

func int64FromAny(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case json.Number:
		i, _ := n.Int64()
		return i
	default:
		return 0
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// --- Harness and UI click helpers ---

func newKanbanMobileHarness(t *testing.T, capabilities []string) (*mobileHarness, *kanbanFixture) {
	t.Helper()
	fake := newWireServer()
	fake.setSync(wireSession, wireSessionSync())
	fake.setSummaries(wireSummaries())
	fake.setRoute("GET", "/meta", http.StatusOK, fmt.Sprintf(
		`{"protocolVersion":"1.0.0","minClientVersion":"0.1.0","eventSchemaVersion":1,`+
			`"capabilities":%s,"serverVersion":"wire","fingerprint":%q}`,
		mustJSONString(capabilities), wireFingerprint))
	h := newMobileHarnessWithFake(t, fake, MobileConfig{})
	fx := newKanbanFixture()
	fx.installRoutes(fake, wireWorkspace)
	return h, fx
}

func openKanbanMobileTab(t *testing.T, h *mobileHarness) {
	t.Helper()
	h.m.openMobilePanelTab(mobilePanelTabKanban)
	h.tt.Frame()
	overlaySettle(h.tt)
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := findMobileRolePrefix(tt, ui.RoleButton, "Board: ")
		return ok
	}, "Kanban board toolbar")
}

func findMobileRolePrefix(tt *ui.Tester, role ui.Role, prefix string) (ui.AccessInfo, bool) {
	all := tt.AccessAll()
	for _, info := range all {
		if info.Role == role && strings.HasPrefix(info.Name, prefix) &&
			!info.Offscreen && info.Bounds.W > 0 && info.Bounds.H > 0 {
			return info, true
		}
	}
	// Menu-button triggers use RoleMenuButton rather than RoleButton; prefix
	// labels like "Board: " are specific to one control.
	for _, info := range all {
		if strings.HasPrefix(info.Name, prefix) &&
			!info.Offscreen && info.Bounds.W > 0 && info.Bounds.H > 0 {
			return info, true
		}
	}
	return ui.AccessInfo{}, false
}

func clickMobileRole(t *testing.T, tt *ui.Tester, role ui.Role, name string) {
	t.Helper()
	info, ok := tt.AccessByRole(role, name)
	if ok && (info.Bounds.W <= 0 || info.Bounds.H <= 0 || info.Offscreen) {
		ok = false
	}
	if !ok {
		for _, cand := range tt.AccessAll() {
			if cand.Name == name && !cand.Offscreen && cand.Bounds.W > 0 && cand.Bounds.H > 0 {
				info, ok = cand, true
				break
			}
		}
	}
	if !ok {
		t.Fatalf("missing %v %q; texts: %q", role, name, tt.Texts())
	}
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	tt.Frame()
}

func clickMobileRolePrefix(t *testing.T, tt *ui.Tester, role ui.Role, prefix string) {
	t.Helper()
	info, ok := findMobileRolePrefix(tt, role, prefix)
	if !ok {
		t.Fatalf("missing %v with name prefix %q; texts: %q", role, prefix, tt.Texts())
	}
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	tt.Frame()
}

func chooseMobileKanbanStatus(t *testing.T, tt *ui.Tester, statusLabel string) {
	t.Helper()
	clickMobileRole(t, tt, ui.RoleMenuButton, "Status")
	tt.Advance(250 * time.Millisecond)
	tt.Frame()
	info, ok := tt.AccessByRole(ui.RoleMenuItem, statusLabel)
	if !ok || info.Bounds.W <= 0 || info.Bounds.H <= 0 {
		t.Fatalf("status option %q missing in dropdown: %+v texts=%q", statusLabel, info, tt.Texts())
	}
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	tt.Frame()
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
}

func chooseMobileMenuItem(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if err := tt.ChooseMenuItem(label); err != nil {
		info, ok := tt.AccessByRole(ui.RoleMenuItem, label)
		if !ok {
			t.Fatalf("choose menu item %q failed (%v) and menu item missing: labels=%q texts=%q", label, err, tt.Menu(), tt.Texts())
		}
		tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	}
	tt.Frame()
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
}

func replaceMobileTextField(t *testing.T, tt *ui.Tester, name, text string) {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleTextField, name)
	if !ok {
		t.Fatalf("missing text field %q; texts: %q", name, tt.Texts())
	}
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	tt.Frame()
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type(text)
	tt.Frame()
	after, ok := tt.AccessByRole(ui.RoleTextField, name)
	if !ok || after.Value != text {
		t.Fatalf("text field %q value = %q (ok=%v), want %q", name, after.Value, ok, text)
	}
}

func mobileKanbanModeOf(h *mobileHarness, wsID string) string {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	st := h.m.kanbanByWS[wsID]
	if st == nil {
		return ""
	}
	return st.mode
}

func mobileKanbanShowArchivedOf(h *mobileHarness, wsID string) bool {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	st := h.m.kanbanByWS[wsID]
	return st != nil && st.showArchived
}

func countMobileDialogs(tt *ui.Tester) int {
	n := 0
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleDialog && !info.Offscreen && info.Bounds.W > 0 {
			n++
		}
	}
	return n
}

func mobilePanelOpenNow(h *mobileHarness) bool {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	return h.m.panelOpen
}

// --- 1. Launcher entry, singleton tab, capability/loose gating ---

func TestMobileKanbanLauncherGateAndSingletonTab(t *testing.T) {
	t.Run("hidden without kanban capability", func(t *testing.T) {
		h, _ := newKanbanMobileHarness(t, []string{"worktrees"})
		h.m.mu.Lock()
		h.m.kanbanByWS = nil
		h.m.mu.Unlock()
		if err := h.tt.Click("Toggle side pane"); err != nil {
			t.Fatalf("open panel sheet: %v", err)
		}
		awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Files") }, "launcher rows")
		overlaySettle(h.tt)
		if _, ok := h.tt.AccessByRole(ui.RoleButton, "Kanban"); ok {
			t.Fatalf("launcher offered Kanban without capability")
		}
		h.m.mu.Lock()
		hasKanbanTab := false
		for _, k := range h.m.panelTabs {
			if k == mobilePanelTabKanban {
				hasKanbanTab = true
			}
		}
		h.m.mu.Unlock()
		if hasKanbanTab {
			t.Fatalf("Kanban tab opened on its own without capability")
		}
	})

	t.Run("launcher entry, singleton focus, close and reopen restore selection", func(t *testing.T) {
		h, fx := newKanbanMobileHarness(t, []string{"worktrees", "kanban"})
		b1 := fx.addBoard("Alpha Board", false)
		fx.addBoard("Beta Board", false)
		fx.installRoutes(h.fake, wireWorkspace)

		// Pure gating combinations on a real server object.
		if !h.m.kanbanLauncherEnabled(h.server, wireWorkspace) {
			t.Fatal("kanbanLauncherEnabled false for capable server + project workspace")
		}
		if h.m.kanbanLauncherEnabled(h.server, "ws_00000000-0000-7000-8000-000000000000") {
			t.Fatal("kanbanLauncherEnabled true for loose workspace")
		}
		if h.m.kanbanLauncherEnabled(h.server, "") {
			t.Fatal("kanbanLauncherEnabled true for empty workspace")
		}
		if h.m.kanbanLauncherEnabled(nil, wireWorkspace) {
			t.Fatal("kanbanLauncherEnabled true for nil server")
		}

		if err := h.tt.Click("Toggle side pane"); err != nil {
			t.Fatalf("open panel sheet: %v", err)
		}
		awaitApproval(t, h, func(tt *ui.Tester) bool {
			_, ok := tt.AccessByRole(ui.RoleButton, "Kanban")
			return ok
		}, "Kanban launcher row")
		overlaySettle(h.tt)

		if mobilePanelTabIcon(mobilePanelTabKanban) != icons.SquareKanban {
			t.Error("mobilePanelTabIcon(kanban) is not SquareKanban")
		}

		// Pick Beta Board first via launcher opening, then reopen restores it.
		clickMobileRole(t, h.tt, ui.RoleButton, "Kanban")
		awaitApproval(t, h, func(tt *ui.Tester) bool {
			_, ok := tt.AccessByRole(ui.RoleGroup, "Todo")
			return ok && tt.HasText("Alpha Board")
		}, "Kanban board view loaded")
		m := h.m
		m.mu.Lock()
		countKanbanTabs := func() int {
			n := 0
			for _, k := range m.panelTabs {
				if k == mobilePanelTabKanban {
					n++
				}
			}
			return n
		}
		if !m.panelOpen || m.panelTab != mobilePanelTabKanban || countKanbanTabs() != 1 {
			t.Fatalf("panelOpen=%v tab=%q kanban tabs=%d", m.panelOpen, m.panelTab, countKanbanTabs())
		}
		m.mu.Unlock()

		// Switch selection to Beta Board so we can verify close/reopen restores it.
		betaID := ""
		fx.mu.Lock()
		for _, id := range fx.boardOrder {
			if fx.boards[id].Name == "Beta Board" {
				betaID = id
			}
		}
		fx.mu.Unlock()
		m.kanbanPickBoard(wireWorkspace, betaID)
		awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Beta Board") }, "Beta board picked")

		// Switch to launcher and click Kanban again: must not duplicate tab.
		m.openMobilePanelTab(mobilePanelTabLauncher)
		awaitApproval(t, h, func(tt *ui.Tester) bool {
			_, ok := tt.AccessByRole(ui.RoleButton, "Kanban")
			return ok
		}, "launcher again")
		overlaySettle(h.tt)
		clickMobileRole(t, h.tt, ui.RoleButton, "Kanban")
		h.tt.Frame()
		m.mu.Lock()
		nTabs := countKanbanTabs()
		active := m.panelTab
		st := m.kanbanByWS[wireWorkspace]
		gotSelected := st.selectedBoardID
		m.mu.Unlock()
		if nTabs != 1 || active != mobilePanelTabKanban || gotSelected != betaID {
			t.Errorf("singleton/pick check: tabs=%d active=%q selected=%q want %q", nTabs, active, gotSelected, betaID)
		}
		if b1 == betaID {
			t.Fatal("test fixture ids collided")
		}

		// Close via strip close button; recent-closed reopen restores board.
		if err := h.tt.Click("Close Kanban"); err != nil {
			t.Fatalf("click Close Kanban: %v", err)
		}
		h.tt.Frame()
		m.mu.Lock()
		afterCloseTabs := countKanbanTabs()
		m.mu.Unlock()
		if afterCloseTabs != 0 {
			t.Fatalf("closed Kanban tab still present %d times", afterCloseTabs)
		}
		m.openMobilePanelTab(mobilePanelTabKanban)
		h.tt.Frame()
		awaitApproval(t, h, func(tt *ui.Tester) bool {
			b, ok := findMobileRolePrefix(tt, ui.RoleButton, "Board: ")
			return ok && b.Name == "Board: Beta Board" && b.Bounds.W > 0
		}, "reopened Kanban restoring Beta board")

		// Also verify recent-closed overview helper path keeps singleton.
		m.openMobilePanelTab(mobilePanelTabLauncher)
		h.tt.Frame()
		m.openMobilePanelTab(mobilePanelTabKanban)
		h.tt.Frame()
		m.mu.Lock()
		finalTabs := countKanbanTabs()
		m.mu.Unlock()
		if finalTabs != 1 {
			t.Fatalf("reopened Kanban duplicated tab: %d", finalTabs)
		}
	})
}

// --- Pure local move/merge helpers ---

func TestMobileKanbanLocalMoveHelpersPreserveCanonicalFields(t *testing.T) {
	cards := []clientcore.KanbanCard{
		{ID: "c1", Status: clientcore.KanbanCardStatusTodo, Title: "one", Revision: 3, Position: "p1"},
		{ID: "c2", Status: clientcore.KanbanCardStatusTodo, Title: "two", Revision: 4, Position: "p2"},
		{ID: "c3", Status: clientcore.KanbanCardStatusDoing, Title: "three", Revision: 1, Position: "p1"},
	}
	next, changed := applyMobileKanbanMove(cards, "c1", clientcore.KanbanCardStatusTodo, "")
	if !changed || next[0].ID != "c2" || next[1].ID != "c1" {
		t.Fatalf("move to end order wrong: %+v changed=%v", next, changed)
	}
	if cards[0].ID != "c1" || next[1].Title != "one" || next[1].Revision != 3 {
		t.Fatal("applyMobileKanbanMove mutated input or lost canonical fields")
	}
	merged := mergeMobileKanbanCard(next, clientcore.KanbanCard{
		ID: "c2", BoardID: "b", Status: clientcore.KanbanCardStatusDone, Title: "two edited", Revision: 5,
	})
	// Status-changed edit appends c2 to end of done column.
	foundDoingOrDone := 0
	for _, c := range merged {
		if c.ID == "c2" {
			if c.Status != clientcore.KanbanCardStatusDone || c.Title != "two edited" {
				t.Errorf("merged card wrong: %+v", c)
			}
		}
		if c.Status == clientcore.KanbanCardStatusDone {
			foundDoingOrDone++
		}
	}
	if foundDoingOrDone != 1 {
		t.Fatalf("expected 1 done card, got %d", foundDoingOrDone)
	}
	inserted := insertMobileKanbanCardTop(cards, clientcore.KanbanCard{
		ID: "c4", Status: clientcore.KanbanCardStatusTodo, Title: "fresh", Revision: 1,
	})
	firstTodo := ""
	for _, c := range inserted {
		if c.Status == clientcore.KanbanCardStatusTodo {
			firstTodo = string(c.ID)
			break
		}
	}
	if firstTodo != "c4" {
		t.Fatalf("new card not at top of column: %q", firstTodo)
	}
}

// --- 2. Board CRUD, shared archived filter, read-only archived board ---

func TestMobileKanbanBoardCRUDAndSharedArchivedFilter(t *testing.T) {
	h, fx := newKanbanMobileHarness(t, []string{"worktrees", "kanban"})
	alphaID := fx.addBoard("Alpha Board", false)
	archID := fx.addBoard("Old Archived", true)
	fx.addCard(alphaID, "todo", "Alpha seed card", "")
	fx.addCard(archID, "todo", "Old archived card", "")
	fx.installRoutes(h.fake, wireWorkspace)

	openKanbanMobileTab(t, h)
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		return tt.HasText("Alpha seed card")
	}, "Alpha board cards")

	// Selector default excludes archived boards.
	clickMobileRolePrefix(t, h.tt, ui.RoleButton, "Board: ")
	labels := h.tt.Menu()
	if !containsExact(labels, "Alpha Board") || containsExact(labels, "Old Archived") || containsExact(labels, "Old Archived · Archived") {
		t.Fatalf("selector items wrong for default filter: %q", labels)
	}
	chooseMobileMenuItem(t, h.tt, "New board")

	if mode := mobileKanbanModeOf(h, wireWorkspace); mode != mobileKanbanModeBoardForm {
		t.Fatalf("New board did not open boardForm sub-view: mode=%q", mode)
	}
	if !mobilePanelOpenNow(h) || countMobileDialogs(h.tt) != 1 {
		t.Fatalf("board form stacked a modal instead of in-tab view: open=%v dialogs=%d",
			mobilePanelOpenNow(h), countMobileDialogs(h.tt))
	}
	// Create a Unicode name, then a duplicate name (allowed by spec).
	for round := 0; round < 2; round++ {
		replaceMobileTextField(t, h.tt, "Name", "2026 十二月")
		clickMobileRole(t, h.tt, ui.RoleButton, "Create board")
		awaitApproval(t, h, func(tt *ui.Tester) bool {
			b, ok := findMobileRolePrefix(tt, ui.RoleButton, "Board: ")
			return ok && b.Name == "Board: 2026 十二月"
		}, "created board selected in toolbar")
		if round == 0 {
			clickMobileRolePrefix(t, h.tt, ui.RoleButton, "Board: ")
			chooseMobileMenuItem(t, h.tt, "New board")
		}
	}
	fx.mu.Lock()
	sameNameCount := 0
	newIDs := []string{}
	for _, b := range fx.boards {
		if b.Name == "2026 十二月" {
			sameNameCount++
			newIDs = append(newIDs, b.ID)
		}
	}
	fx.mu.Unlock()
	if sameNameCount != 2 {
		t.Fatalf("duplicate board names allowed failed: count=%d", sameNameCount)
	}
	if len(newIDs) != 2 || newIDs[0] == "" || newIDs[0] == newIDs[1] {
		t.Fatalf("duplicate-name boards must have two distinct non-empty IDs: %v", newIDs)
	}
	creates := fx.requestsMatching("POST", "/kanban/boards")
	if len(creates) != 2 || jsonStringField(creates[0].Body, "name") != "2026 十二月" {
		t.Fatalf("create board POSTs wrong: %+v", creates)
	}
	// Tab title on the strip stays fixed Kanban (never board name).
	if !h.tt.HasText("Kanban") {
		t.Error("Kanban tab strip title missing")
	}

	// Back to Alpha Board and archive it via Board actions.
	m := h.m
	m.kanbanPickBoard(wireWorkspace, alphaID)
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Alpha seed card") }, "Alpha board reopened")

	clickMobileRole(t, h.tt, ui.RoleButton, "Board actions")
	chooseMobileMenuItem(t, h.tt, "Archive board")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, addOk := tt.AccessByRole(ui.RoleButton, "Add card: Todo")
		return tt.HasText("Archived") && !addOk
	}, "Alpha board archived in place with badge and no add-card buttons")
	if mobileKanbanShowArchivedOf(h, wireWorkspace) {
		t.Error("archiving current board flipped includeArchived")
	}
	if _, ok := h.tt.AccessByRole(ui.RoleButton, "Unarchive board"); ok {
		t.Fatal("mobile archived page body must not render a standalone Unarchive button")
	}
	if _, ok := h.tt.AccessByRole(ui.RoleMenuButton, "Board: Alpha Board · Archived"); !ok {
		t.Fatalf("mobile selector trigger missing inline archived chip label: %q", h.tt.Texts())
	}

	// Selector with filter off still excludes Alpha, even though Alpha stays open.
	clickMobileRolePrefix(t, h.tt, ui.RoleButton, "Board: ")
	menuLabels := h.tt.Menu()
	if containsExact(menuLabels, "Alpha Board") || containsExact(menuLabels, "Alpha Board · Archived") {
		t.Errorf("archived explicitly-open Alpha still in filtered selector: %q", menuLabels)
	}
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()
	overlaySettle(h.tt)
	if !h.tt.HasText("Alpha Board") || !h.tt.HasText("Archived") {
		t.Error("explicitly opened archived board was yanked away or badge missing")
	}

	// Tapping toolbar Show archived flips shared filter once and updates selector.
	clickMobileRole(t, h.tt, ui.RoleButton, "Show archived")
	if !mobileKanbanShowArchivedOf(h, wireWorkspace) {
		t.Fatal("toolbar Show archived did not set st.showArchived=true")
	}
	clickMobileRolePrefix(t, h.tt, ui.RoleButton, "Board: ")
	menuLabels = h.tt.Menu()
	if !containsExact(menuLabels, "Alpha Board · Archived") {
		t.Errorf("Show archived=true selector missing Alpha Board · Archived: %q", menuLabels)
	}
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()
	overlaySettle(h.tt)

	// Unarchive restores edit controls without flipping filter state.
	clickMobileRole(t, h.tt, ui.RoleButton, "Board actions")
	chooseMobileMenuItem(t, h.tt, "Unarchive board")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, addOk := tt.AccessByRole(ui.RoleButton, "Add card: Todo")
		return addOk
	}, "unarchived Alpha board editable again")
	if !mobileKanbanShowArchivedOf(h, wireWorkspace) {
		t.Error("unarchive modified includeArchived")
	}

	// Rename board via Board actions -> Name prefilled -> Save -> PATCH.
	clickMobileRole(t, h.tt, ui.RoleButton, "Board actions")
	chooseMobileMenuItem(t, h.tt, "Rename board")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		info, ok := tt.AccessByRole(ui.RoleTextField, "Name")
		return ok && info.Value == "Alpha Board"
	}, "rename board form prefilled with Alpha Board")
	replaceMobileTextField(t, h.tt, "Name", "Alpha Board Renamed")
	clickMobileRole(t, h.tt, ui.RoleButton, "Save")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		b, ok := findMobileRolePrefix(tt, ui.RoleButton, "Board: ")
		return ok && b.Name == "Board: Alpha Board Renamed"
	}, "renamed board shown in selector trigger")
	renames := fx.requestsMatching("PATCH", "/kanban/boards/"+alphaID)
	lastRenameFound := false
	for _, r := range renames {
		if jsonStringField(r.Body, "name") == "Alpha Board Renamed" && int64FromAny(r.Body["baseRevision"]) >= 1 {
			lastRenameFound = true
		}
	}
	if !lastRenameFound {
		t.Errorf("rename board PATCH with baseRevision not recorded: %+v", renames)
	}

	// Explicit open of archived board via direct helper keeps filter off and shows badge.
	m.kanbanPickBoard(wireWorkspace, archID)
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Old archived card") }, "archived board explicitly opened")
	clickMobileRole(t, h.tt, ui.RoleButton, "Show archived")
	if mobileKanbanShowArchivedOf(h, wireWorkspace) {
		t.Fatal("expected showArchived toggled false")
	}
	// Filter toggle refetch completes while board stays open read-only.
	for i := 0; i < 10; i++ {
		h.tt.Frame()
		time.Sleep(10 * time.Millisecond)
	}
	if !h.tt.HasText("Archived") || !h.tt.HasText("Old archived card") {
		t.Error("toggling filter off closed explicitly-open archived board")
	}
	if _, ok := h.tt.AccessByRole(ui.RoleButton, "Add card: Todo"); ok {
		t.Error("archived board showed Add card button")
	}
	// Read-only archived card opens read-only detail with only Close.
	clickMobileRole(t, h.tt, ui.RoleButton, "Old archived card")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleButton, "Close")
		return ok
	}, "read-only card detail")
	if _, ok := h.tt.AccessByRole(ui.RoleButton, "Save"); ok {
		t.Error("read-only archived card detail rendered Save button")
	}
	clickMobileRole(t, h.tt, ui.RoleButton, "Close")

	// Delete board confirmation flow.
	clickMobileRole(t, h.tt, ui.RoleButton, "Board actions")
	chooseMobileMenuItem(t, h.tt, "Delete board")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		return tt.HasText("This cannot be undone.") == false && tt.HasText("All of its cards will be permanently deleted and cannot be recovered.")
	}, "delete board confirm body")
	clickMobileRole(t, h.tt, ui.RoleButton, "Cancel")
	h.tt.Frame()
	if mobileKanbanModeOf(h, wireWorkspace) != mobileKanbanModeBoard {
		h.m.mu.Lock()
		stDbg := h.m.kanbanByWS[wireWorkspace]
		prevDbg := ""
		if stDbg != nil {
			prevDbg = stDbg.prevMode
		}
		h.m.mu.Unlock()
		t.Fatalf("cancel delete board confirm did not return to board: mode=%q prev=%q texts=%q", mobileKanbanModeOf(h, wireWorkspace), prevDbg, h.tt.Texts())
	}
	clickMobileRole(t, h.tt, ui.RoleButton, "Board actions")
	chooseMobileMenuItem(t, h.tt, "Delete board")
	clickMobileRole(t, h.tt, ui.RoleButton, "Delete board")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		fx.mu.Lock()
		_, exists := fx.boards[archID]
		fx.mu.Unlock()
		return !exists && mobileKanbanModeOf(h, wireWorkspace) == mobileKanbanModeBoard
	}, "delete board confirmed and removed on server")
}

func containsExact(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// --- 3. Card create/edit/status/move step/delete, 44 touch, Escape back ---

// openCardFormUntilReady clicks the named card on the board until its edit form
// opens. A single ClickAt can miss when PointerDown's settle step advances a
// still-moving sheet or list under CI load, so the idempotent open tap is
// retried against fresh bounds within a bounded window.
func openCardFormUntilReady(t *testing.T, h *mobileHarness, cardTitle, describe string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		h.tt.Frame()
		if _, ok := h.tt.AccessByRole(ui.RoleTextField, "Title"); ok {
			overlaySettle(h.tt)
			return
		}
		clickMobileRole(t, h.tt, ui.RoleListItem, cardTitle)
		h.tt.Advance(100 * time.Millisecond)
		time.Sleep(5 * time.Millisecond)
	}
	if _, ok := h.tt.AccessByRole(ui.RoleTextField, "Title"); !ok {
		t.Fatalf("never %s: %q", describe, h.tt.Texts())
	}
}

func TestMobileKanbanCardCRUDReorderAndDraftPreservingDelete(t *testing.T) {
	h, fx := newKanbanMobileHarness(t, []string{"worktrees", "kanban"})
	bid := fx.addBoard("Alpha Board", false)
	cardA := fx.addCard(bid, "todo", "Card A", "first notes")
	fx.addCard(bid, "todo", "Card B", "")
	// addCard inserts at top: ensure Card A is first in todo by swapping slice order.
	fx.mu.Lock()
	b := fx.boards[bid]
	if b.Cards[0].ID != cardA {
		b.Cards[0], b.Cards[1] = b.Cards[1], b.Cards[0]
	}
	fx.reindexBoardLocked(b)
	fx.mu.Unlock()

	openKanbanMobileTab(t, h)
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Card A") && tt.HasText("Card B") }, "seed cards on board")

	// Verify touch grip handle boxes and Add card 44 metrics on board.
	addBtn, _ := h.tt.AccessByRole(ui.RoleButton, "Add card: Todo")
	if addBtn.Bounds.W < 44 || addBtn.Bounds.H < 44 {
		t.Fatalf("touch add-card button smaller than 44: %+v", addBtn.Bounds)
	}

	// Create a card in Todo via column +.
	clickMobileRole(t, h.tt, ui.RoleButton, "Add card: Todo")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleTextField, "Title")
		return ok
	}, "create card form")
	if countMobileDialogs(h.tt) != 1 {
		t.Fatalf("card form stacked a dialog (count=%d)", countMobileDialogs(h.tt))
	}
	replaceMobileTextField(t, h.tt, "Title", "New touch card")
	replaceMobileTextField(t, h.tt, "Notes", "note body")
	clickMobileRole(t, h.tt, ui.RoleButton, "Add card")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleListItem, "New touch card")
		return ok
	}, "newly created card visible on board")
	patchOrPost := fx.requestsMatching("POST", "/cards")
	if len(patchOrPost) != 1 || jsonStringField(patchOrPost[0].Body, "title") != "New touch card" ||
		jsonStringField(patchOrPost[0].Body, "notes") != "note body" {
		t.Fatalf("create card request wrong: %+v", patchOrPost)
	}

	// Edit card A: change status to Doing via dropdown + title in ONE atomic PATCH.
	clickMobileRole(t, h.tt, ui.RoleListItem, "Card A")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleTextField, "Title")
		return ok
	}, "card A edit form")
	chooseMobileKanbanStatus(t, h.tt, "Doing")
	replaceMobileTextField(t, h.tt, "Title", "Card A renamed")
	clickMobileRole(t, h.tt, ui.RoleButton, "Save")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleListItem, "Card A renamed")
		return ok
	}, "renamed moved card back on board")

	fx.mu.Lock()
	var cardAPatches []kanbanRecordedRequest
	for _, r := range fx.requests {
		if r.Method == "PATCH" && strings.HasSuffix(r.Path, "/cards/"+cardA) {
			cardAPatches = append(cardAPatches, r)
		}
	}
	cardARevAfterFirst := bCardRev(fx, bid, cardA)
	fx.mu.Unlock()
	if len(cardAPatches) != 1 {
		t.Fatalf("expected exactly 1 PATCH for status+title edit, got %d", len(cardAPatches))
	}
	pbody := cardAPatches[0].Body
	if jsonStringField(pbody, "status") != "doing" || jsonStringField(pbody, "title") != "Card A renamed" {
		t.Errorf("PATCH body missing status/title: %v", pbody)
	}
	if int64FromAny(pbody["baseRevision"]) != cardARevAfterFirst-1 && int64FromAny(pbody["baseRevision"]) != 1 {
		t.Errorf("PATCH baseRevision=%v", pbody["baseRevision"])
	}
	// Card A's model status and server canonical status are now Doing.
	h.m.mu.Lock()
	localStatus := ""
	for _, c := range h.m.kanbanByWS[wireWorkspace].cards {
		if string(c.ID) == cardA {
			localStatus = string(c.Status)
		}
	}
	h.m.mu.Unlock()
	fx.mu.Lock()
	serverStatus := ""
	for _, c := range fx.boards[bid].Cards {
		if c.ID == cardA {
			serverStatus = c.Status
		}
	}
	fx.mu.Unlock()
	if localStatus != "doing" || serverStatus != "doing" {
		t.Errorf("card A status local=%q server=%q, want doing", localStatus, serverStatus)
	}

	// Second text edit with unchanged status: open card A via OnOpenCard handler
	// (Doing column sits to the right of the phone's peek viewport).
	h.m.mu.Lock()
	cardAVM := clientui.KanbanCardVM{ID: cardA, Status: clientui.KanbanDoing, Title: "Card A renamed"}
	for _, c := range h.m.kanbanByWS[wireWorkspace].cards {
		if string(c.ID) == cardA {
			cardAVM = kanbanMobileCardVM(c)
		}
	}
	h.m.mu.Unlock()
	h.m.kanbanOpenCard(wireWorkspace, cardAVM)
	awaitApproval(t, h, func(tt *ui.Tester) bool { _, ok := tt.AccessByRole(ui.RoleTextField, "Title"); return ok }, "edit again")
	replaceMobileTextField(t, h.tt, "Title", "Card A final")
	clickMobileRole(t, h.tt, ui.RoleButton, "Save")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleListItem, "Card A final")
		return ok
	}, "second edit saved")

	// No Move up/Move down buttons; status dropdown is a single 44-DIP trigger.
	clickMobileRole(t, h.tt, ui.RoleListItem, "New touch card")
	awaitApproval(t, h, func(tt *ui.Tester) bool { _, ok := tt.AccessByRole(ui.RoleTextField, "Title"); return ok }, "edit New touch card form")
	for _, gone := range []string{"Move up", "Move down"} {
		if _, ok := h.tt.AccessByRole(ui.RoleButton, gone); ok {
			t.Fatalf("mobile card form must not render %q button", gone)
		}
	}
	if trig, ok := h.tt.AccessByRole(ui.RoleMenuButton, "Status"); !ok || trig.Bounds.H < 44 {
		t.Fatalf("mobile status dropdown trigger missing or under 44: %+v ok=%v", trig, ok)
	}
	clickMobileRole(t, h.tt, ui.RoleButton, "Cancel")
	awaitApproval(t, h, func(tt *ui.Tester) bool { return mobileKanbanModeOf(h, wireWorkspace) == mobileKanbanModeBoard }, "cancel returns to board")
	if moves := fx.requestsMatching("POST", "/move"); len(moves) != 0 {
		t.Fatalf("no move requests expected from opening/cancelling form, got %d", len(moves))
	}

	// Delete flow preserves unsaved draft across Cancel and Escape.
	clickMobileRole(t, h.tt, ui.RoleButton, "New touch card")
	awaitApproval(t, h, func(tt *ui.Tester) bool { _, ok := tt.AccessByRole(ui.RoleTextField, "Title"); return ok }, "reopen edit form")
	replaceMobileTextField(t, h.tt, "Title", "Unsaved draft")
	clickMobileRole(t, h.tt, ui.RoleButton, "Delete card")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		return tt.HasText("This cannot be undone.")
	}, "delete card confirmation body")
	clickMobileRole(t, h.tt, ui.RoleButton, "Cancel")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		info, ok := tt.AccessByRole(ui.RoleTextField, "Title")
		return ok && info.Value == "Unsaved draft"
	}, "Cancel from delete confirm restores exact draft title")

	// Also verify Escape from confirm behaves like Cancel (draft preserved).
	clickMobileRole(t, h.tt, ui.RoleButton, "Delete card")
	ttWaitText(t, h.tt, "This cannot be undone.")
	pressOverlayEscape(h.tt)
	if mobileKanbanModeOf(h, wireWorkspace) != mobileKanbanModeCardForm {
		t.Fatalf("Escape on delete confirm should return to cardForm, got %q", mobileKanbanModeOf(h, wireWorkspace))
	}
	if info, _ := h.tt.AccessByRole(ui.RoleTextField, "Title"); info.Value != "Unsaved draft" {
		t.Fatalf("Escape from confirm lost draft: %q", info.Value)
	}

	// Escape from cardForm steps back to board WITHOUT dismissing sheet.
	pressOverlayEscape(h.tt)
	if mobileKanbanModeOf(h, wireWorkspace) != mobileKanbanModeBoard {
		t.Fatalf("Escape from cardForm did not return to board: mode=%q", mobileKanbanModeOf(h, wireWorkspace))
	}
	if !mobilePanelOpenNow(h) {
		t.Fatal("Escape from cardForm closed the panel sheet")
	}
	// Second Escape at board root dismisses the sheet.
	pressOverlayEscape(h.tt)
	if mobilePanelOpenNow(h) {
		t.Fatal("second Escape at Kanban board root did not dismiss panel sheet")
	}

	// Reopen and complete confirmed delete -> server DELETE with baseRevision.
	h.m.openMobilePanelTab(mobilePanelTabKanban)
	overlaySettle(h.tt)
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleListItem, "New touch card")
		return ok
	}, "board view after reopen")
	// Card title on server is still "New touch card" (unsaved draft discarded on Escape).
	openCardFormUntilReady(t, h, "New touch card", "card form for delete")
	clickMobileRole(t, h.tt, ui.RoleButton, "Delete card")
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("This cannot be undone.") }, "confirm shown again")
	clickMobileRole(t, h.tt, ui.RoleButton, "Delete card")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleListItem, "New touch card")
		return !ok && mobileKanbanModeOf(h, wireWorkspace) == mobileKanbanModeBoard
	}, "card removed from board after confirm")
	deletes := fx.requestsMatching("DELETE", "")
	if len(deletes) != 1 || !strings.Contains(deletes[0].Path, "/cards/kdc_") ||
		deletes[0].Query.Get("baseRevision") == "" {
		t.Errorf("DELETE card requests wrong: %+v", deletes)
	}
}

func bCardRev(fx *kanbanFixture, bid, cid string) int64 {
	b := fx.boards[bid]
	for _, c := range b.Cards {
		if string(c.ID) == cid {
			return c.Revision
		}
	}
	return 0
}

func ttWaitText(t *testing.T, tt *ui.Tester, text string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !tt.HasText(text) {
		if time.Now().After(deadline) {
			t.Fatalf("never saw text %q: %q", text, tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
		tt.Frame()
	}
}

// --- 3b. Move conflict rolls back optimistic order and toasts ---

func TestMobileKanbanOptimisticMoveConflictRollsBack(t *testing.T) {
	h, fx := newKanbanMobileHarness(t, []string{"worktrees", "kanban"})
	bid := fx.addBoard("Alpha Board", false)
	c1 := fx.addCard(bid, "todo", "Order First", "")
	fx.addCard(bid, "todo", "Order Second", "")
	fx.mu.Lock()
	b := fx.boards[bid]
	for i, c := range b.Cards {
		if c.ID == c1 && i != 0 {
			b.Cards[i], b.Cards[0] = b.Cards[0], b.Cards[i]
		}
	}
	fx.reindexBoardLocked(b)
	fx.mu.Unlock()

	openKanbanMobileTab(t, h)
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		f, a := tt.AccessByRole(ui.RoleListItem, "Order First")
		s, bok := tt.AccessByRole(ui.RoleListItem, "Order Second")
		return a && bok && f.Bounds.Y < s.Bounds.Y
	}, "initial order First above Second")

	// Script the next /move to fail 409 kanban_order_conflict, and change
	// server canonical order so rollback target is visibly distinct.
	fx.mu.Lock()
	fx.failMoveStatus = http.StatusConflict
	fx.failMoveCode = "kanban_order_conflict"
	fx.mu.Unlock()

	clickMobileRole(t, h.tt, ui.RoleListItem, "Order First")
	awaitApproval(t, h, func(tt *ui.Tester) bool { _, ok := tt.AccessByRole(ui.RoleTextField, "Title"); return ok }, "edit Order First")
	h.m.commitMobileKanbanMove(wireWorkspace, c1, clientcore.KanbanCardStatusDoing, "")
	h.m.kanbanStepBack(wireWorkspace)
	h.tt.Frame()
	// Optimistic move happened; on 409 client refetches canonical and rolls back.
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		f, a := tt.AccessByRole(ui.RoleListItem, "Order First")
		s, bok := tt.AccessByRole(ui.RoleListItem, "Order Second")
		return a && bok && f.Bounds.Y < s.Bounds.Y && len(fx.requestsMatching("POST", "/move")) == 1
	}, "order rolled back to canonical after 409")
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Card position changed") }, "move conflict toast")
}

// --- 4. Live kanban.changed refetch via KanbanStamp + FetchGate, draft protection ---

func TestMobileKanbanLiveChangedRefetchProtectsDraftAndLoadLatest(t *testing.T) {
	h, fx := newKanbanMobileHarness(t, []string{"worktrees", "kanban"})
	bid := fx.addBoard("Alpha Board", false)
	cid := fx.addCard(bid, "todo", "Original live title", "original notes")
	fx.installRoutes(h.fake, wireWorkspace)

	openKanbanMobileTab(t, h)
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleListItem, "Original live title")
		return ok
	}, "live card rendered")

	clickMobileRole(t, h.tt, ui.RoleButton, "Original live title")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleTextField, "Title")
		return ok
	}, "card edit form opened")
	replaceMobileTextField(t, h.tt, "Title", "Unsaved draft")

	detailPath := fx.boardIDPath(wireWorkspace, bid)
	beforeHits := h.fake.getHits(detailPath)
	stampBefore := h.server.KanbanStamp()

	fx.setCardServerEdit(bid, cid, "Server side title")
	env := fmt.Sprintf(`{"id":"evt_kanban_%d","created":11,"type":"kanban.changed","data":{"boardID":%q},"workspaceID":%q}`,
		time.Now().UnixNano(), bid, wireWorkspace)
	h.fake.publish(env)

	// Drain the feed delivery + silent refetch without advancing highlight timers.
	deadline := time.Now().Add(8 * time.Second)
	for {
		h.tt.Frame()
		h.m.mu.Lock()
		st := h.m.kanbanByWS[wireWorkspace]
		serverUpdated, conflict := false, false
		if st != nil {
			for _, c := range st.cards {
				if string(c.ID) == cid && c.Title == "Server side title" {
					serverUpdated = true
				}
			}
			conflict = st.cardFormDraft != nil && st.cardFormDraft.Conflict
		}
		h.m.mu.Unlock()
		if serverUpdated && conflict && h.fake.getHits(detailPath) > beforeHits {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("live refetch never landed (detail hits %d -> %d, stamp %d -> %d)",
				beforeHits, h.fake.getHits(detailPath), stampBefore, h.server.KanbanStamp())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if h.server.KanbanStamp() <= stampBefore {
		t.Fatalf("KanbanStamp did not advance: %d -> %d", stampBefore, h.server.KanbanStamp())
	}
	titleInfo, ok := h.tt.AccessByRole(ui.RoleTextField, "Title")
	if !ok || titleInfo.Value != "Unsaved draft" {
		t.Fatalf("live refetch overwrote unsaved draft: %q", titleInfo.Value)
	}
	if !h.tt.HasText("Updated on another client") {
		t.Fatalf("conflict status line missing: %q", h.tt.Texts())
	}
	saveBtn, sok := h.tt.AccessByRole(ui.RoleButton, "Save")
	if !sok || !saveBtn.Disabled {
		t.Fatalf("Save must be disabled during conflict: %+v ok=%v", saveBtn, sok)
	}

	clickMobileRole(t, h.tt, ui.RoleButton, "Load latest")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		info, ok := tt.AccessByRole(ui.RoleTextField, "Title")
		return ok && info.Value == "Server side title"
	}, "Load latest refilled draft title")
	h.m.mu.Lock()
	stillConflict := h.m.kanbanByWS[wireWorkspace].cardFormDraft.Conflict
	h.m.mu.Unlock()
	if stillConflict {
		t.Error("Load latest left Conflict=true")
	}
	if got := fx.cardTitle(bid, cid); got != "Server side title" {
		t.Errorf("fixture canonical card title = %q", got)
	}
	saveAfter, _ := h.tt.AccessByRole(ui.RoleButton, "Save")
	if saveAfter.Disabled {
		t.Error("Save still disabled after Load latest")
	}
}

// --- 5. Search debounce, shared filter, archived jump, pixel highlight ---

func TestMobileKanbanSearchSharedFilterDebounceAndJump(t *testing.T) {
	h, fx := newKanbanMobileHarness(t, []string{"worktrees", "kanban"})
	b1 := fx.addBoard("Alpha Board", false)
	b2 := fx.addBoard("Archive Board", true)
	fx.addCard(b1, "todo", "Ordinary card", "")
	for i := 0; i < 20; i++ {
		fx.addCard(b2, "doing", fmt.Sprintf("Filler card %02d", i), "")
	}
	targetCardID := fx.addCard(b2, "doing", "Target Deep Card", "")
	// Deterministic order: fillers sorted by title, then target last in doing.
	fx.mu.Lock()
	board2 := fx.boards[b2]
	var targetCopy kanbanFixtureCard
	rest := make([]kanbanFixtureCard, 0, len(board2.Cards))
	for _, c := range board2.Cards {
		if c.Title == "Target Deep Card" {
			targetCopy = c
		} else if c.Status == "doing" {
			rest = append(rest, c)
		}
	}
	sort.Slice(rest, func(i, j int) bool { return rest[i].Title < rest[j].Title })
	board2.Cards = append(rest, targetCopy)
	fx.reindexBoardLocked(board2)
	fx.mu.Unlock()
	fx.installRoutes(h.fake, wireWorkspace)

	openKanbanMobileTab(t, h)
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Ordinary card") }, "Alpha board initial card")

	searchPath := "/api/v1/workspaces/" + wireWorkspace + "/kanban/cards/search"
	clickMobileRole(t, h.tt, ui.RoleButton, "Search cards")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleTextField, "Search cards")
		return ok
	}, "in-tab search sub-view")
	if countMobileDialogs(h.tt) != 1 || mobileKanbanModeOf(h, wireWorkspace) != mobileKanbanModeSearch {
		t.Fatalf("search must be in-tab without extra dialog: dialogs=%d mode=%q",
			countMobileDialogs(h.tt), mobileKanbanModeOf(h, wireWorkspace))
	}

	// Two chunks typed 60ms apart must not fire search before 200ms debounce.
	clickMobileRole(t, h.tt, ui.RoleTextField, "Search cards")
	h.tt.Type("Tar")
	h.tt.Frame()
	h.tt.Advance(60 * time.Millisecond)
	h.tt.Frame()
	h.tt.Type("get")
	h.tt.Frame()
	h.tt.Advance(120 * time.Millisecond)
	h.tt.Frame()
	if got := h.fake.getHits(searchPath); got != 0 {
		t.Fatalf("search fired before 200ms debounce window: %d GETs", got)
	}
	h.tt.Advance(120 * time.Millisecond)
	h.tt.Frame()

	awaitApproval(t, h, func(tt *ui.Tester) bool {
		h.m.mu.Lock()
		inFlight := h.m.kanbanByWS[wireWorkspace].searchInFlight
		h.m.mu.Unlock()
		return h.fake.getHits(searchPath) >= 1 && !inFlight
	}, "debounced search for Target completes")
	searchReqs := fx.requestsMatching("GET", "/kanban/cards/search")
	if len(searchReqs) != 1 || searchReqs[0].Query.Get("q") != "Target" ||
		searchReqs[0].Query.Get("includeArchived") != "false" {
		t.Fatalf("first search request params wrong: %+v", searchReqs)
	}
	if h.tt.HasText("Target Deep Card") {
		t.Fatal("includeArchived=false search showed archived board card")
	}
	if !h.tt.HasText("No matching cards") {
		t.Fatalf("empty search result line missing: %q", h.tt.Texts())
	}

	// Toggle Show archived switch in search: shared state flips and results include archived hit.
	clickMobileRole(t, h.tt, ui.RoleSwitch, "Show archived")
	h.tt.Frame()
	if !mobileKanbanShowArchivedOf(h, wireWorkspace) {
		t.Fatal("search Show archived switch did not update shared filter")
	}
	h.tt.Advance(250 * time.Millisecond)
	h.tt.Frame()
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleListItem, "Target Deep Card")
		return ok && tt.HasText("Archived") && tt.HasText("Doing")
	}, "archived search hit with Archived badge and Doing status chip")

	// Tap hit row -> closes search to board sub-view, switches to B2, reveals & focuses target.
	clickMobileRole(t, h.tt, ui.RoleButton, "Target Deep Card")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		info, ok := tt.AccessByRole(ui.RoleListItem, "Target Deep Card")
		if !ok || mobileKanbanModeOf(h, wireWorkspace) != mobileKanbanModeBoard {
			return false
		}
		b := info.Bounds
		return b.W > 0 && b.H > 0 && b.Y >= 0 && b.Y+b.H <= 844 && b.X < 390 && b.X+b.W > 0
	}, "jumped target card visible inside phone sheet viewport")

	h.m.mu.Lock()
	st := h.m.kanbanByWS[wireWorkspace]
	gotBoard, gotFilter := st.selectedBoardID, st.showArchived
	h.m.mu.Unlock()
	if gotBoard != b2 {
		t.Errorf("jump selected board = %q, want archived board B2 %q", gotBoard, b2)
	}
	if !gotFilter {
		t.Error("jump changed shared showArchived filter from true to false")
	}
	if !h.tt.HasText("Archived") {
		t.Error("archived board badge missing after jump")
	}
	// Focus moved onto target card (clientui focuses on reveal).
	if focused, ok := h.tt.AccessByRole(ui.RoleListItem, "Target Deep Card"); !ok || !focused.Focused {
		t.Errorf("revealed target card should receive keyboard focus: ok=%v", ok)
	}

	// Now explicitly test showArchived=false + direct hit open: B2 opens read-only,
	// showArchived stays false, and selector list excludes B2.
	h.m.mu.Lock()
	st.showArchived = false
	h.m.mu.Unlock()
	hitVM := clientui.KanbanSearchHitVM{
		Card:          clientui.KanbanCardVM{ID: targetCardID, Status: clientui.KanbanDoing, Title: "Target Deep Card"},
		BoardID:       b2,
		BoardName:     "Archive Board",
		BoardArchived: true,
	}
	h.m.openKanbanSearchHit(wireWorkspace, hitVM)
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		return tt.HasText("Target Deep Card") && tt.HasText("Archived") && mobileKanbanModeOf(h, wireWorkspace) == mobileKanbanModeBoard
	}, "direct archived hit opened while filter false")
	if mobileKanbanShowArchivedOf(h, wireWorkspace) {
		t.Error("direct hit open modified showArchived=false")
	}
	clickMobileRolePrefix(t, h.tt, ui.RoleButton, "Board: ")
	for _, item := range h.tt.Menu() {
		if item == "Archive Board" || item == "Archive Board · Archived" {
			t.Errorf("selector contained archived board while showArchived=false: %q", h.tt.Menu())
		}
	}
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()
	overlaySettle(h.tt)
	if !mobilePanelOpenNow(h) {
		t.Error("closing selector menu with Escape closed panel sheet")
	}
}

func TestMobileKanbanSearchJumpHighlightPixelsTimingAndReduceMotion(t *testing.T) {
	h, fx := newKanbanMobileHarness(t, []string{"worktrees", "kanban"})
	b1 := fx.addBoard("Base Board", false)
	b2 := fx.addBoard("Archive Board", true)
	fx.addCard(b1, "todo", "Base card", "")
	// Place 22 fillers, then target A and target B adjacent at bottom of Doing
	// so both fit in the Doing column's viewport after reveal.
	for i := 0; i < 22; i++ {
		fx.addCard(b2, "doing", fmt.Sprintf("Filler %02d", i), "")
	}
	// addCard prepends; reverse doing fillers into known order, then append A and B.
	cardA := fx.addCard(b2, "doing", "Target Card A", "")
	cardB := fx.addCard(b2, "doing", "Target Card B", "")
	fx.mu.Lock()
	board := fx.boards[b2]
	var aCopy, bCopy kanbanFixtureCard
	fillers := make([]kanbanFixtureCard, 0, 22)
	for _, c := range board.Cards {
		switch c.ID {
		case cardA:
			aCopy = c
		case cardB:
			bCopy = c
		default:
			fillers = append(fillers, c)
		}
	}
	sort.Slice(fillers, func(i, j int) bool { return fillers[i].Title < fillers[j].Title })
	board.Cards = append(fillers, aCopy, bCopy)
	fx.reindexBoardLocked(board)
	fx.mu.Unlock()
	fx.installRoutes(h.fake, wireWorkspace)

	openKanbanMobileTab(t, h)
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Base card") }, "base board loaded")

	hitA := clientui.KanbanSearchHitVM{
		Card:    clientui.KanbanCardVM{ID: cardA, Status: clientui.KanbanDoing, Title: "Target Card A"},
		BoardID: b2, BoardName: "Archive Board", BoardArchived: true,
	}
	hitB := clientui.KanbanSearchHitVM{
		Card:    clientui.KanbanCardVM{ID: cardB, Status: clientui.KanbanDoing, Title: "Target Card B"},
		BoardID: b2, BoardName: "Archive Board", BoardArchived: true,
	}

	// Frame pump that never advances virtual clock on its own.
	pumpUntil := func(cond func() bool, what string) {
		t.Helper()
		deadline := time.Now().Add(8 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("never %s (texts %q)", what, h.tt.Texts())
			}
			time.Sleep(3 * time.Millisecond)
			h.tt.Frame()
		}
	}

	// --- Exact single-target pixel baseline -> highlight -> restore ---
	// Reveal bottom-most card B first so both B and the adjacent card A above
	// it sit inside the Doing column's visible viewport.
	h.m.openKanbanSearchHit(wireWorkspace, hitB)
	pumpUntil(func() bool {
		bb, okb := h.tt.AccessByRole(ui.RoleListItem, "Target Card B")
		ba, oka := h.tt.AccessByRole(ui.RoleListItem, "Target Card A")
		return okb && oka && bb.Bounds.W > 0 && bb.Bounds.H > 0 && ba.Bounds.W > 0 && ba.Bounds.H > 0
	}, "targets A and B both visible in Doing viewport after reveal of B")
	h.tt.Advance(300 * time.Millisecond)
	h.tt.Frame()
	bA, ok := h.tt.AccessByRole(ui.RoleListItem, "Target Card A")
	if !ok || bA.Bounds.W == 0 {
		t.Fatalf("target A missing after reveal: %+v", bA)
	}
	bB, okB := h.tt.AccessByRole(ui.RoleListItem, "Target Card B")
	if !okB || bB.Bounds.W <= 0 || bB.Bounds.H <= 0 {
		t.Fatalf("target B expected visible beside target A: %+v ok=%v", bB, okB)
	}
	pxA, pyA := bA.Bounds.X+bA.Bounds.W-12, bA.Bounds.Y+bA.Bounds.H/2
	pxB, pyB := bB.Bounds.X+bB.Bounds.W-12, bB.Bounds.Y+bB.Bounds.H/2

	// Move pointer away from cards so hover never confuses baseline sampling.
	h.tt.Move(2, 2)
	h.tt.Frame()
	hiBFirst := h.tt.Image().At(int(pxB), int(pyB))
	h.tt.Advance(clientui.KanbanHighlightWindow + 60*time.Millisecond)
	h.tt.Frame()
	plainA := h.tt.Image().At(int(pxA), int(pyA))
	plainB := h.tt.Image().At(int(pxB), int(pyB))
	if hiBFirst == plainB {
		t.Fatalf("B highlight pixel %v did not differ from plain pixel %v at (%v,%v)", hiBFirst, plainB, pxB, pyB)
	}

	// Re-jump B then A -> highlight returns on the exact same point -> restores exactly.
	h.m.openKanbanSearchHit(wireWorkspace, hitB)
	pumpUntil(func() bool { return h.tt.Image().At(int(pxB), int(pyB)) != plainB }, "B highlight re-applied")
	h.tt.Advance(clientui.KanbanHighlightWindow + 60*time.Millisecond)
	h.tt.Frame()
	if got := h.tt.Image().At(int(pxB), int(pyB)); got != plainB {
		t.Fatalf("B pixel after expiry %v != plain baseline %v", got, plainB)
	}

	h.m.openKanbanSearchHit(wireWorkspace, hitA)
	pumpUntil(func() bool { return h.tt.Image().At(int(pxA), int(pyA)) != plainA }, "A highlight re-applied")
	h.tt.Advance(clientui.KanbanHighlightWindow + 60*time.Millisecond)
	h.tt.Frame()
	if got := h.tt.Image().At(int(pxA), int(pyA)); got != plainA {
		t.Fatalf("A pixel after expiry %v != plain baseline %v", got, plainA)
	}

	// --- Back-to-back A then B inside window: A restores immediately, B survives A's deadline ---
	// t0: jump A
	h.m.openKanbanSearchHit(wireWorkspace, hitA)
	pumpUntil(func() bool { return h.tt.Image().At(int(pxA), int(pyA)) != plainA }, "back-to-back A highlight")
	// t0+1.0s: jump B (A is still highlighted at 1.0s by its own window until B replaces it).
	h.tt.Advance(1 * time.Second)
	h.tt.Frame()
	if h.tt.Image().At(int(pxA), int(pyA)) == plainA {
		t.Fatal("A should still be highlighted at t=1.0s before B replaces it")
	}
	h.m.openKanbanSearchHit(wireWorkspace, hitB)
	pumpUntil(func() bool { return h.tt.Image().At(int(pxB), int(pyB)) != plainB }, "B highlight applied")
	h.tt.Frame()
	if got := h.tt.Image().At(int(pxA), int(pyA)); got != plainA {
		t.Errorf("A pixel not restored immediately after B jump: %v want %v", got, plainA)
	}
	// Advance 1.3s more -> B elapsed 1.3s (<2.2s), A elapsed 2.3s (>2.2s).
	h.tt.Advance(1300 * time.Millisecond)
	h.tt.Frame()
	if got := h.tt.Image().At(int(pxA), int(pyA)); got != plainA {
		t.Errorf("A pixel wrong at t=2.3s: %v want %v", got, plainA)
	}
	if got := h.tt.Image().At(int(pxB), int(pyB)); got == plainB {
		t.Errorf("B highlight expired early at B elapsed 1.3s (pixel == plain %v)", got)
	}
	// Advance 1.0s more -> B elapsed 2.3s (>2.2s) -> B restored.
	h.tt.Advance(1 * time.Second)
	h.tt.Frame()
	if got := h.tt.Image().At(int(pxB), int(pyB)); got != plainB {
		t.Errorf("B pixel not restored after its own 2.2s window: %v want %v", got, plainB)
	}

	// --- Manual board switch clears highlight so switching back has no residue ---
	h.m.openKanbanSearchHit(wireWorkspace, hitA)
	pumpUntil(func() bool { return h.tt.Image().At(int(pxA), int(pyA)) != plainA }, "highlight before manual switch")
	m := h.m
	m.kanbanPickBoard(wireWorkspace, b1)
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Base card") }, "switched to B1 manually")
	m.kanbanPickBoard(wireWorkspace, b2)
	pumpUntil(func() bool {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		st := h.m.kanbanByWS[wireWorkspace]
		return st != nil && st.detailLoadedFor == b2 && !st.detailLoading
	}, "switched back to B2 detail loaded")
	h.tt.Frame()
	h.m.mu.Lock()
	leftoverHL := h.m.kanbanByWS[wireWorkspace].hlCardID
	h.m.mu.Unlock()
	if leftoverHL != "" {
		t.Fatalf("highlight target left behind after manual switch: %q", leftoverHL)
	}
	// Top of Doing shows Filler 00 unhighlighted (same plain card fill).
	fb, fok := h.tt.AccessByRole(ui.RoleListItem, "Filler 00")
	if fok && fb.Bounds.W > 0 && h.tt.Image().At(int(fb.Bounds.X+fb.Bounds.W-12), int(fb.Bounds.Y+fb.Bounds.H/2)) != plainA {
		t.Errorf("visible card highlighted after manual switch back: got %v want plain %v",
			h.tt.Image().At(int(fb.Bounds.X+fb.Bounds.W-12), int(fb.Bounds.Y+fb.Bounds.H/2)), plainA)
	}

	// --- ReduceMotion: identical static behavior ---
	h.tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	defer h.tt.SetPreferences(ui.Preferences{})
	m.openKanbanSearchHit(wireWorkspace, hitA)
	pumpUntil(func() bool {
		b, ok := h.tt.AccessByRole(ui.RoleListItem, "Target Card A")
		return ok && b.Bounds.W > 0 && h.tt.Image().At(int(b.Bounds.X+b.Bounds.W-12), int(b.Bounds.Y+b.Bounds.H/2)) != plainA
	}, "ReduceMotion highlight shown")
	h.tt.Advance(clientui.KanbanHighlightWindow + 60*time.Millisecond)
	h.tt.Frame()
	bEnd, _ := h.tt.AccessByRole(ui.RoleListItem, "Target Card A")
	if got := h.tt.Image().At(int(bEnd.Bounds.X+bEnd.Bounds.W-12), int(bEnd.Bounds.Y+bEnd.Bounds.H/2)); got != plainA {
		t.Errorf("ReduceMotion highlight did not restore after 2.2s: %v want %v", got, plainA)
	}
}

// TestMobileKanbanChineseLabelsAndBackButtonTouch verifies the zh-Hans entry,
// selector a11y prefix, and the visible 44-DIP Back button touch path in a
// sub-view (serial: mutates Tester locale).
func TestMobileKanbanChineseLabelsAndBackButtonTouch(t *testing.T) {
	h, fx := newKanbanMobileHarness(t, []string{"worktrees", "kanban"})
	bid := fx.addBoard("Alpha Board", false)
	fx.addCard(bid, "todo", "Chinese board seed card", "")
	fx.installRoutes(h.fake, wireWorkspace)

	h.tt.SetLocale("zh-Hans")
	defer h.tt.SetLocale("en")
	h.tt.Frame()

	h.m.openMobilePanelTab(mobilePanelTabLauncher)
	h.tt.Frame()
	overlaySettle(h.tt)
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleButton, "看板")
		return ok
	}, "zh-Hans Kanban launcher item")
	clickMobileRole(t, h.tt, ui.RoleButton, "看板")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := findMobileRolePrefix(tt, ui.RoleMenuButton, "看板：")
		return ok && tt.HasText("Chinese board seed card")
	}, "zh-Hans board toolbar selector")

	// Open add-card form via Todo + and step back using the visible Back button.
	clickMobileRolePrefix(t, h.tt, ui.RoleButton, "添加卡片:")
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleTextField, "标题")
		return ok
	}, "zh-Hans card form sub-view")
	backBtn, ok := h.tt.AccessByRole(ui.RoleButton, "返回")
	if !ok || backBtn.Bounds.W < 44 || backBtn.Bounds.H < 44 {
		t.Fatalf("zh-Hans Back button missing or under 44 touch floor: %+v ok=%v", backBtn.Bounds, ok)
	}
	h.tt.ClickAt(backBtn.Bounds.X+backBtn.Bounds.W/2, backBtn.Bounds.Y+backBtn.Bounds.H/2)
	h.tt.Frame()
	if mobileKanbanModeOf(h, wireWorkspace) != mobileKanbanModeBoard {
		t.Errorf("Back button did not step back to board view: mode=%q", mobileKanbanModeOf(h, wireWorkspace))
	}
	if !mobilePanelOpenNow(h) {
		t.Error("Back button closed the panel sheet instead of stepping back")
	}
	if _, ok := findMobileRolePrefix(h.tt, ui.RoleMenuButton, "看板："); !ok {
		t.Error("zh-Hans toolbar missing after Back")
	}
}
