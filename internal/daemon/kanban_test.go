package daemon_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// kanbanTestAPI bundles one full daemon.Start server with authenticated HTTP
// helpers so tests exercise the real auth, ogen schema, state store, and feed
// path rather than a hand-built router.
type kanbanTestAPI struct {
	srv    *daemon.Server
	client *http.Client
	base   string
	token  string
}

func newKanbanTestAPI(t *testing.T) *kanbanTestAPI {
	t.Helper()
	srv := startTestServer(t, daemon.Options{StateDir: t.TempDir(), Listen: "127.0.0.1:0"})
	return &kanbanTestAPI{
		srv:    srv,
		client: testClient(t),
		base:   srv.Endpoint(),
		token:  srv.LocalToken(),
	}
}

func (a *kanbanTestAPI) request(t *testing.T, method, path string, body any, origin string) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, a.base+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, raw
}

func (a *kanbanTestAPI) do(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	resp, raw := automationRequest(t, a.client, method, a.base+path, a.token, body)
	return resp.StatusCode, raw
}

func (a *kanbanTestAPI) createWorkspace(t *testing.T, name string) protocol.Workspace {
	t.Helper()
	status, raw := a.do(t, http.MethodPost, "/api/v1/workspaces", &protocol.CreateWorkspaceRequest{
		Name:  protocol.NewOptString(name),
		Roots: []string{},
	})
	if status != http.StatusCreated {
		t.Fatalf("create workspace %q = %d, %s", name, status, raw)
	}
	var ws protocol.Workspace
	if err := json.Unmarshal(raw, &ws); err != nil {
		t.Fatalf("decode workspace: %v", err)
	}
	return ws
}

func kanbanBoardsPath(wsID string) string {
	return "/api/v1/workspaces/" + wsID + "/kanban/boards"
}

func (a *kanbanTestAPI) createBoard(t *testing.T, wsID, name string) protocol.KanbanBoard {
	t.Helper()
	status, raw := a.do(t, http.MethodPost, kanbanBoardsPath(wsID), &protocol.CreateKanbanBoardRequest{Name: name})
	if status != http.StatusCreated {
		t.Fatalf("create board %q = %d, %s", name, status, raw)
	}
	var b protocol.KanbanBoard
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatalf("decode board: %v", err)
	}
	return b
}

func (a *kanbanTestAPI) boardDetail(t *testing.T, wsID, boardID string) protocol.KanbanBoardDetail {
	t.Helper()
	status, raw := a.do(t, http.MethodGet, kanbanBoardsPath(wsID)+"/"+boardID, nil)
	if status != http.StatusOK {
		t.Fatalf("get board %s = %d, %s", boardID, status, raw)
	}
	var d protocol.KanbanBoardDetail
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatalf("decode board detail: %v", err)
	}
	return d
}

func (a *kanbanTestAPI) createCard(t *testing.T, wsID, boardID string, status protocol.KanbanCardStatus, title, notes string) protocol.KanbanCardMutationResponse {
	t.Helper()
	req := &protocol.CreateKanbanCardRequest{Status: status, Title: title}
	if notes != "" {
		req.Notes = protocol.NewOptString(notes)
	}
	st, raw := a.do(t, http.MethodPost, kanbanBoardsPath(wsID)+"/"+boardID+"/cards", req)
	if st != http.StatusCreated {
		t.Fatalf("create card %q = %d, %s", title, st, raw)
	}
	var out protocol.KanbanCardMutationResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode card mutation: %v", err)
	}
	return out
}

func kanbanErrorCode(t *testing.T, raw []byte) string {
	t.Helper()
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode error envelope: %v (%s)", err, raw)
	}
	return env.Error.Code
}

func requireStatusCode(t *testing.T, gotStatus, wantStatus int, raw []byte, wantCode string) {
	t.Helper()
	if gotStatus != wantStatus {
		t.Fatalf("status = %d, want %d (body %s)", gotStatus, wantStatus, raw)
	}
	if wantCode != "" {
		if got := kanbanErrorCode(t, raw); got != wantCode {
			t.Fatalf("error code = %q, want %q (body %s)", got, wantCode, raw)
		}
	}
}

// Invariant: board names are plain non-unique labels, archive filters default
// list, archived boards refuse rename while archived but support unarchive+rename,
// and no-op archive writes do not bump revision.
func TestKanbanHTTPLifecycleAndArchiveFilter(t *testing.T) {
	t.Parallel()
	a := newKanbanTestAPI(t)

	_, metaRaw := a.do(t, http.MethodGet, "/meta", nil)
	var meta protocol.Meta
	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		t.Fatalf("decode meta: %v", err)
	}
	foundCap := false
	for _, cap := range meta.Capabilities {
		if cap == protocol.CapabilityKanban {
			foundCap = true
		}
	}
	if !foundCap {
		t.Fatalf("GET /meta capabilities missing %q: %v", protocol.CapabilityKanban, meta.Capabilities)
	}

	ws := a.createWorkspace(t, "Kanban lifecycle")

	// Built-in loose-task workspace refuses board creation with workspace_managed.
	looseSt, looseRaw := a.do(t, http.MethodPost, kanbanBoardsPath(protocol.LooseWorkspaceID),
		&protocol.CreateKanbanBoardRequest{Name: "Nope"})
	requireStatusCode(t, looseSt, http.StatusConflict, looseRaw, "workspace_managed")

	b1 := a.createBoard(t, string(ws.ID), "2026 十二月")
	b2 := a.createBoard(t, string(ws.ID), "2026 十二月")
	if b1.ID == b2.ID || string(b1.Name) == "" || !strings.HasPrefix(string(b1.ID), "kbd_") || !protocol.ValidID(string(b1.ID)) {
		t.Fatalf("expected distinct kbd_ IDs for duplicate names, got %s and %s", b1.ID, b2.ID)
	}
	if b1.Revision != 1 || b1.CardsRevision != 1 || b1.ArchivedAt.Set {
		t.Fatalf("new board CAS/archived fields = %+v", b1)
	}

	// Create and archive a third board.
	b3 := a.createBoard(t, string(ws.ID), "v2")
	st, raw := a.do(t, http.MethodPatch, kanbanBoardsPath(string(ws.ID))+"/"+string(b3.ID),
		map[string]any{"baseRevision": b3.Revision, "archived": true})
	if st != http.StatusOK {
		t.Fatalf("archive board = %d, %s", st, raw)
	}
	var arch protocol.KanbanBoard
	if err := json.Unmarshal(raw, &arch); err != nil {
		t.Fatal(err)
	}
	if !arch.ArchivedAt.Set || arch.Revision != b3.Revision+1 {
		t.Fatalf("archived board = %+v, want archivedAt and revision+1", arch)
	}

	// Repeating archive with the fresh baseRevision is a no-op (no revision bump).
	st, raw = a.do(t, http.MethodPatch, kanbanBoardsPath(string(ws.ID))+"/"+string(b3.ID),
		map[string]any{"baseRevision": arch.Revision, "archived": true})
	if st != http.StatusOK {
		t.Fatalf("re-archive = %d, %s", st, raw)
	}
	var archAgain protocol.KanbanBoard
	_ = json.Unmarshal(raw, &archAgain)
	if archAgain.Revision != arch.Revision || archAgain.ArchivedAt.Or(0) != arch.ArchivedAt.Or(0) {
		t.Fatalf("no-op re-archive changed revision/archivedAt: %+v vs %+v", archAgain, arch)
	}

	// Default list hides archived; includeArchived=true shows all three.
	st, raw = a.do(t, http.MethodGet, kanbanBoardsPath(string(ws.ID)), nil)
	if st != http.StatusOK {
		t.Fatalf("list boards = %d, %s", st, raw)
	}
	var defList protocol.KanbanBoardList
	_ = json.Unmarshal(raw, &defList)
	if len(defList.Items) != 2 {
		t.Fatalf("default list len = %d, want 2 active boards", len(defList.Items))
	}
	st, raw = a.do(t, http.MethodGet, kanbanBoardsPath(string(ws.ID))+"?includeArchived=true", nil)
	if st != http.StatusOK {
		t.Fatalf("GET failed = %d, %s", st, raw)
	}
	var allList protocol.KanbanBoardList
	_ = json.Unmarshal(raw, &allList)
	if len(allList.Items) != 3 {
		t.Fatalf("includeArchived list len = %d, want 3", len(allList.Items))
	}

	// Archived rename alone is refused; rename + unarchive together succeeds.
	st, raw = a.do(t, http.MethodPatch, kanbanBoardsPath(string(ws.ID))+"/"+string(b3.ID),
		map[string]any{"baseRevision": archAgain.Revision, "name": "should-fail"})
	requireStatusCode(t, st, http.StatusConflict, raw, "kanban_board_archived")
	st, raw = a.do(t, http.MethodPatch, kanbanBoardsPath(string(ws.ID))+"/"+string(b3.ID),
		map[string]any{"baseRevision": archAgain.Revision, "archived": false, "name": "v2-renamed"})
	if st != http.StatusOK {
		t.Fatalf("unarchive+rename = %d, %s", st, raw)
	}
	var revived protocol.KanbanBoard
	_ = json.Unmarshal(raw, &revived)
	if revived.ArchivedAt.Set || revived.Name != "v2-renamed" {
		t.Fatalf("revived board = %+v", revived)
	}
}

// Invariant: new cards land on top, text-only edits do not bump cardsRevision,
// moves validate baseCardsRevision and target-column anchors, and archived
// boards reject every card mutation while staying readable.
func TestKanbanHTTPCardsCRUDMoveCASAndArchiveReadOnly(t *testing.T) {
	t.Parallel()
	a := newKanbanTestAPI(t)
	ws := a.createWorkspace(t, "Cards project")
	wsID := string(ws.ID)
	b := a.createBoard(t, wsID, "Board A")
	bp := kanbanBoardsPath(wsID) + "/" + string(b.ID)

	c1 := a.createCard(t, wsID, string(b.ID), protocol.KanbanCardStatusTodo, "C1", "n1")
	c2 := a.createCard(t, wsID, string(b.ID), protocol.KanbanCardStatusTodo, "C2", "n2")
	c3 := a.createCard(t, wsID, string(b.ID), protocol.KanbanCardStatusTodo, "C3", "")
	// New board starts at cards_revision=1 (DDL default) and each insert bumps +1.
	if c1.CardsRevision != b.CardsRevision+1 || c2.CardsRevision != c1.CardsRevision+1 || c3.CardsRevision != c2.CardsRevision+1 {
		t.Fatalf("create cards cardsRevision = %d, %d, %d, want consecutive +1 from initial %d", c1.CardsRevision, c2.CardsRevision, c3.CardsRevision, b.CardsRevision)
	}
	after3CR := c3.CardsRevision
	det := a.boardDetail(t, wsID, string(b.ID))
	if len(det.Cards) != 3 || det.Cards[0].Title != "C3" || det.Cards[1].Title != "C2" || det.Cards[2].Title != "C1" {
		t.Fatalf("new cards must be prepended at top, got titles %s,%s,%s", det.Cards[0].Title, det.Cards[1].Title, det.Cards[2].Title)
	}
	if det.Cards[2].Notes != "n1" || det.Cards[0].Notes != "" {
		t.Fatalf("notes wire round-trip = %+v", det.Cards)
	}
	if !protocol.ValidID(string(c1.Card.ID)) || !strings.HasPrefix(string(c1.Card.ID), "kdc_") {
		t.Fatalf("card ID = %q, want kdc_ prefixed UUIDv7", c1.Card.ID)
	}

	// Pure title/notes PATCH changes card revision but leaves cardsRevision unchanged.
	c2id := string(c2.Card.ID)
	st, raw := a.do(t, http.MethodPatch, bp+"/cards/"+c2id, map[string]any{
		"baseRevision": c2.Card.Revision, "title": "C2 renamed", "notes": "updated note",
	})
	if st != http.StatusOK {
		t.Fatalf("PATCH card text = %d, %s", st, raw)
	}
	var m protocol.KanbanCardMutationResponse
	_ = json.Unmarshal(raw, &m)
	if m.CardsRevision != after3CR || m.Card.Revision != c2.Card.Revision+1 || m.Card.Notes != "updated note" {
		t.Fatalf("text-only PATCH response = %+v", m)
	}

	// Stale card PATCH -> kanban_card_conflict.
	st, raw = a.do(t, http.MethodPatch, bp+"/cards/"+c2id, map[string]any{
		"baseRevision": c2.Card.Revision, "title": "stale write",
	})
	requireStatusCode(t, st, http.StatusConflict, raw, "kanban_card_conflict")

	// Move C1 (index 2 in todo) into doing before nonexistent/stale anchor or
	// wrong-column anchor is rejected with kanban_order_conflict.
	c1id := string(c1.Card.ID)
	st, raw = a.do(t, http.MethodPost, bp+"/cards/"+c1id+"/move", map[string]any{
		"baseCardsRevision": after3CR, "status": "doing", "beforeCardID": string(c3.Card.ID),
	})
	requireStatusCode(t, st, http.StatusConflict, raw, "kanban_order_conflict")
	// c3 is in todo, moving C1 to doing with anchor c3 (todo) is invalid -> 409.
	st, raw = a.do(t, http.MethodPost, bp+"/cards/"+c1id+"/move", map[string]any{
		"baseCardsRevision": 99, "status": "todo",
	})
	requireStatusCode(t, st, http.StatusConflict, raw, "kanban_order_conflict")

	// Valid cross-column move of C1 to doing before nothing (end) -> cardsRevision 4.
	st, raw = a.do(t, http.MethodPost, bp+"/cards/"+c1id+"/move", map[string]any{
		"baseCardsRevision": after3CR, "status": "doing",
	})
	if st != http.StatusOK {
		t.Fatalf("move C1 to doing = %d, %s", st, raw)
	}
	_ = json.Unmarshal(raw, &m)
	afterMoveCR := after3CR + 1
	if m.Card.Status != protocol.KanbanCardStatusDoing || m.CardsRevision != afterMoveCR {
		t.Fatalf("moved card = %+v, cardsRevision %d", m.Card, m.CardsRevision)
	}

	// No-op move of C1 already at end of doing with status doing -> cardsRevision unchanged.
	c1revBefore := m.Card.Revision
	st, raw = a.do(t, http.MethodPost, bp+"/cards/"+c1id+"/move", map[string]any{
		"baseCardsRevision": afterMoveCR, "status": "doing",
	})
	if st != http.StatusOK {
		t.Fatalf("no-op move = %d, %s", st, raw)
	}
	_ = json.Unmarshal(raw, &m)
	if m.CardsRevision != afterMoveCR || m.Card.Revision != c1revBefore {
		t.Fatalf("no-op move bumped versions: %+v", m)
	}

	// PATCH card status to done moves to end of done and bumps cardsRevision.
	// C2 is currently at revision c2.Card.Revision+1 (3) after text edit, so
	// passing the old c2.Card.Revision (2) is deterministically stale.
	st, raw = a.do(t, http.MethodPatch, bp+"/cards/"+c2id, map[string]any{
		"baseRevision": c2.Card.Revision,
		"status":       "done",
	})
	requireStatusCode(t, st, http.StatusConflict, raw, "kanban_card_conflict")
	st, raw = a.do(t, http.MethodPatch, bp+"/cards/"+c2id, map[string]any{
		"baseRevision": c2.Card.Revision + 1, "status": "done",
	})
	if st != http.StatusOK {
		t.Fatalf("PATCH C2 status done = %d, %s", st, raw)
	}

	// Archive board: card create/update/move/delete all refuse 409 kanban_board_archived.
	det = a.boardDetail(t, wsID, string(b.ID))
	st, raw = a.do(t, http.MethodPatch, kanbanBoardsPath(wsID)+"/"+string(b.ID), map[string]any{
		"baseRevision": b.Revision, "archived": true,
	})
	if st != http.StatusOK {
		t.Fatalf("archive board = %d, %s", st, raw)
	}
	st, raw = a.do(t, http.MethodPost, bp+"/cards", &protocol.CreateKanbanCardRequest{Status: protocol.KanbanCardStatusTodo, Title: "X"})
	requireStatusCode(t, st, http.StatusConflict, raw, "kanban_board_archived")
	target := det.Cards[0]
	cpath := bp + "/cards/" + string(target.ID)
	st, raw = a.do(t, http.MethodPatch, cpath, map[string]any{"baseRevision": target.Revision, "title": "nope"})
	requireStatusCode(t, st, http.StatusConflict, raw, "kanban_board_archived")
	st, raw = a.do(t, http.MethodPost, cpath+"/move", map[string]any{"baseCardsRevision": det.Board.CardsRevision, "status": "done"})
	requireStatusCode(t, st, http.StatusConflict, raw, "kanban_board_archived")
	st, raw = a.do(t, http.MethodDelete, cpath+"?baseRevision="+strconv.FormatInt(target.Revision, 10), nil)
	requireStatusCode(t, st, http.StatusConflict, raw, "kanban_board_archived")

	// Reading an archived board by ID still returns 200.
	_ = a.boardDetail(t, wsID, string(b.ID))
}

// Invariant: cross-project and cross-board IDs never leak or mutate, roots edits
// never touch boards, and body/domain/cursor validation codes match the contract.
func TestKanbanHTTPCrossScopeValidationAndRootsDecoupled(t *testing.T) {
	t.Parallel()
	a := newKanbanTestAPI(t)
	ws1 := a.createWorkspace(t, "WS1")
	ws2 := a.createWorkspace(t, "WS2")
	b1 := a.createBoard(t, string(ws1.ID), "B1")
	c1 := a.createCard(t, string(ws1.ID), string(b1.ID), protocol.KanbanCardStatusTodo, "K1", "")
	b2 := a.createBoard(t, string(ws2.ID), "B2")

	b1InWS2 := kanbanBoardsPath(string(ws2.ID)) + "/" + string(b1.ID)
	st, raw := a.do(t, http.MethodGet, b1InWS2, nil)
	requireStatusCode(t, st, http.StatusNotFound, raw, "kanban_board_not_found")
	st, raw = a.do(t, http.MethodPatch, b1InWS2, map[string]any{"baseRevision": 1, "archived": true})
	requireStatusCode(t, st, http.StatusNotFound, raw, "kanban_board_not_found")
	st, raw = a.do(t, http.MethodDelete, b1InWS2, nil)
	requireStatusCode(t, st, http.StatusNotFound, raw, "kanban_board_not_found")
	_ = a.boardDetail(t, string(ws1.ID), string(b1.ID)) // still alive

	// Card from B1 accessed under B2 -> 404 kanban_card_not_found.
	wrongBoardCard := kanbanBoardsPath(string(ws2.ID)) + "/" + string(b2.ID) + "/cards/" + string(c1.Card.ID)
	st, raw = a.do(t, http.MethodPatch, wrongBoardCard, map[string]any{"baseRevision": c1.Card.Revision, "title": "hack"})
	requireStatusCode(t, st, http.StatusNotFound, raw, "kanban_card_not_found")
	st, raw = a.do(t, http.MethodPost, wrongBoardCard+"/move", map[string]any{"baseCardsRevision": 1, "status": "done"})
	requireStatusCode(t, st, http.StatusNotFound, raw, "kanban_card_not_found")

	// Validation codes: schema failures 400 invalid_body, trimmed-blank/domain 400 invalid_params.
	pbp := kanbanBoardsPath(string(ws1.ID))
	st, raw = a.do(t, http.MethodPost, pbp, map[string]any{"name": "   "})
	requireStatusCode(t, st, http.StatusBadRequest, raw, "invalid_params")
	st, raw = a.do(t, http.MethodPost, pbp, map[string]any{"name": strings.Repeat("界", 121)})
	requireStatusCode(t, st, http.StatusBadRequest, raw, "invalid_body")
	st, raw = a.do(t, http.MethodPost, pbp+"/"+string(b1.ID)+"/cards", map[string]any{"status": "todo", "title": ""})
	requireStatusCode(t, st, http.StatusBadRequest, raw, "invalid_body")
	st, raw = a.do(t, http.MethodPost, pbp+"/"+string(b1.ID)+"/cards", map[string]any{"status": "backlog", "title": "x"})
	requireStatusCode(t, st, http.StatusBadRequest, raw, "invalid_body")
	st, raw = a.do(t, http.MethodPatch, pbp+"/"+string(b1.ID), map[string]any{"baseRevision": 1})
	requireStatusCode(t, st, http.StatusBadRequest, raw, "invalid_params")
	st, raw = a.do(t, http.MethodPatch, pbp+"/"+string(b1.ID)+"/cards/"+string(c1.Card.ID), map[string]any{"baseRevision": c1.Card.Revision})
	requireStatusCode(t, st, http.StatusBadRequest, raw, "invalid_params")
	st, raw = a.do(t, http.MethodDelete, pbp+"/"+string(b1.ID)+"/cards/"+string(c1.Card.ID), nil)
	requireStatusCode(t, st, http.StatusBadRequest, raw, "invalid_params")
	st, raw = a.do(t, http.MethodGet, kanbanBoardsPath(string(ws1.ID))+"?cursor=not-base64!!!", nil)
	requireStatusCode(t, st, http.StatusBadRequest, raw, "invalid_params")

	// Project roots removal (even to 0 roots) leaves boards/cards untouched.
	det := a.boardDetail(t, string(ws1.ID), string(b1.ID))
	_ = det
	ws1st, ws1raw := a.do(t, http.MethodGet, "/api/v1/workspaces/"+string(ws1.ID), nil)
	if ws1st != http.StatusOK {
		t.Fatalf("get ws1: %d", ws1st)
	}
	var fullWS protocol.Workspace
	_ = json.Unmarshal(ws1raw, &fullWS)
	// Update name without touching roots; board list still intact.
	st, raw = a.do(t, http.MethodPatch, "/api/v1/workspaces/"+string(ws1.ID), map[string]any{
		"baseRevision": fullWS.Revision, "roots": []string{},
	})
	if st != http.StatusOK {
		t.Fatalf("patch workspace roots to [] = %d, %s", st, raw)
	}
	after := a.boardDetail(t, string(ws1.ID), string(b1.ID))
	if len(after.Cards) != 1 || after.Cards[0].Title != "K1" {
		t.Fatalf("cards lost after roots removal: %+v", after.Cards)
	}
}

// Invariant: search ranks title exact/prefix/substring/notes and shares
// includeArchived, escaping SQL wildcards and binding cursors to the query.
func TestKanbanHTTPSearchRankingPaginationAndFilter(t *testing.T) {
	t.Parallel()
	a := newKanbanTestAPI(t)
	ws := a.createWorkspace(t, "Search WS")
	wsID := string(ws.ID)
	ba := a.createBoard(t, wsID, "Active Board")
	bb := a.createBoard(t, wsID, "Archived Board")
	exact := a.createCard(t, wsID, string(ba.ID), protocol.KanbanCardStatusDoing, "Fix Bug", "")
	prefix := a.createCard(t, wsID, string(ba.ID), protocol.KanbanCardStatusTodo, "Fix Bug in parser", "")
	substr := a.createCard(t, wsID, string(ba.ID), protocol.KanbanCardStatusDone, "Please fix bug today", "")
	notesOnly := a.createCard(t, wsID, string(ba.ID), protocol.KanbanCardStatusTodo, "Unrelated card title", "a note mentioning fix bug inside")
	literalPct := a.createCard(t, wsID, string(ba.ID), protocol.KanbanCardStatusTodo, "100%_done literal", "")
	a.createCard(t, wsID, string(ba.ID), protocol.KanbanCardStatusTodo, "100XXYYdone decoy", "")
	archHit := a.createCard(t, wsID, string(bb.ID), protocol.KanbanCardStatusTodo, "Fix Bug", "archived note")
	// Archive bb AFTER inserting its card (archived boards reject card creates).
	_, ar := a.do(t, http.MethodPatch, kanbanBoardsPath(wsID)+"/"+string(bb.ID), map[string]any{"baseRevision": 1, "archived": true})
	if len(ar) == 0 {
		t.Fatal("archive bb returned empty")
	}

	searchURL := func(q string, includeArchived bool, cursor string, limit int) string {
		v := url.Values{}
		v.Set("q", q)
		v.Set("includeArchived", strconv.FormatBool(includeArchived))
		if cursor != "" {
			v.Set("cursor", cursor)
		}
		if limit > 0 {
			v.Set("limit", strconv.Itoa(limit))
		}
		return "/api/v1/workspaces/" + wsID + "/kanban/cards/search?" + v.Encode()
	}

	st, raw := a.do(t, http.MethodGet, searchURL("fix bug", false, "", 50), nil)
	if st != http.StatusOK {
		t.Fatalf("search = %d, %s", st, raw)
	}
	var activeRes protocol.KanbanCardSearchResponse
	_ = json.Unmarshal(raw, &activeRes)
	wantIDs := []string{string(exact.Card.ID), string(prefix.Card.ID), string(substr.Card.ID), string(notesOnly.Card.ID)}
	if len(activeRes.Items) != len(wantIDs) {
		t.Fatalf("active search hits = %d (%+v), want %d", len(activeRes.Items), activeRes.Items, len(wantIDs))
	}
	for i, id := range wantIDs {
		if string(activeRes.Items[i].Card.ID) != id {
			t.Fatalf("rank %d hit = %s, want %s", i, activeRes.Items[i].Card.ID, id)
		}
		if activeRes.Items[i].BoardName != "Active Board" || activeRes.Items[i].BoardArchivedAt.Set {
			t.Fatalf("hit board metadata wrong: %+v", activeRes.Items[i])
		}
	}

	// Shared filter includes archived when true.
	st, raw = a.do(t, http.MethodGet, searchURL("fix bug", true, "", 50), nil)
	if st != http.StatusOK {
		t.Fatalf("GET failed = %d, %s", st, raw)
	}
	var allRes protocol.KanbanCardSearchResponse
	_ = json.Unmarshal(raw, &allRes)
	foundArchived := false
	for _, h := range allRes.Items {
		if string(h.Card.ID) == string(archHit.Card.ID) {
			foundArchived = true
			if !h.BoardArchivedAt.Set || h.BoardName != "Archived Board" {
				t.Fatalf("archived hit missing badge metadata: %+v", h)
			}
		}
	}
	if !foundArchived {
		t.Fatal("includeArchived=true search omitted archived board card")
	}

	// Literal % and _ are not SQL wildcards.
	st, raw = a.do(t, http.MethodGet, searchURL("100%_done", true, "", 50), nil)
	if st != http.StatusOK {
		t.Fatalf("GET failed = %d, %s", st, raw)
	}
	var litRes protocol.KanbanCardSearchResponse
	_ = json.Unmarshal(raw, &litRes)
	if len(litRes.Items) != 1 || string(litRes.Items[0].Card.ID) != string(literalPct.Card.ID) {
		t.Fatalf("literal wildcard search returned %d items, want only literal card", len(litRes.Items))
	}

	// Paginate all 5 "fix bug" hits with limit=2 and compare exact order to unpaged.
	_, raw = a.do(t, http.MethodGet, searchURL("fix bug", true, "", 50), nil)
	var unpaged protocol.KanbanCardSearchResponse
	_ = json.Unmarshal(raw, &unpaged)
	var gotPaged []string
	cursor := ""
	pages := 0
	for {
		u := searchURL("fix bug", true, cursor, 2)
		st, raw = a.do(t, http.MethodGet, u, nil)
		if st != http.StatusOK {
			t.Fatalf("search page = %d, %s", st, raw)
		}
		var page protocol.KanbanCardSearchResponse
		_ = json.Unmarshal(raw, &page)
		for _, h := range page.Items {
			gotPaged = append(gotPaged, string(h.Card.ID))
		}
		pages++
		if !page.NextCursor.Set || page.NextCursor.Value == "" {
			break
		}
		cursor = page.NextCursor.Value
		if pages > 10 {
			t.Fatal("cursor pagination did not terminate")
		}
	}
	if len(unpaged.Items) != 5 || len(gotPaged) != len(unpaged.Items) {
		t.Fatalf("paged count %d != unpaged %d", len(gotPaged), len(unpaged.Items))
	}
	for i := range gotPaged {
		if gotPaged[i] != string(unpaged.Items[i].Card.ID) {
			t.Fatalf("page %d order mismatch: %v vs unpaged %v", i, gotPaged, unpaged.Items)
		}
	}

	// Cursor bound to query and includeArchived: changing either fails 400 invalid_params.
	_, raw = a.do(t, http.MethodGet, searchURL("fix bug", true, "", 2), nil)
	var firstPage protocol.KanbanCardSearchResponse
	_ = json.Unmarshal(raw, &firstPage)
	if !firstPage.NextCursor.Set {
		t.Fatal("expected nextCursor for limit=2 over 5 hits")
	}
	st, raw = a.do(t, http.MethodGet, searchURL("fix bug", false, firstPage.NextCursor.Value, 2), nil)
	requireStatusCode(t, st, http.StatusBadRequest, raw, "invalid_params")
	st, raw = a.do(t, http.MethodGet, searchURL("other query", true, firstPage.NextCursor.Value, 2), nil)
	requireStatusCode(t, st, http.StatusBadRequest, raw, "invalid_params")

	st, raw = a.do(t, http.MethodGet, searchURL("   ", true, "", 50), nil)
	requireStatusCode(t, st, http.StatusBadRequest, raw, "invalid_params")
	st, raw = a.do(t, http.MethodGet, "/api/v1/workspaces/"+wsID+"/kanban/cards/search", nil)
	requireStatusCode(t, st, http.StatusBadRequest, raw, "invalid_params")
}

// Invariant: all kanban routes require bearer auth, refuse Origin requests,
// and answer 404 for missing workspaces or IDs with valid UUIDv7 shape.
func TestKanbanHTTPAuthOriginAndMissingIDs(t *testing.T) {
	t.Parallel()
	a := newKanbanTestAPI(t)
	ws := a.createWorkspace(t, "Auth WS")
	wsID := string(ws.ID)

	// No Authorization header -> 401.
	req, err := http.NewRequest(http.MethodGet, a.base+kanbanBoardsPath(wsID), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", resp.StatusCode)
	}

	// Origin header present -> 403 forbidden_origin even with valid token.
	st, raw := a.request(t, http.MethodPost, kanbanBoardsPath(wsID), map[string]any{"name": "x"}, "https://evil.example")
	requireStatusCode(t, st, http.StatusForbidden, raw, "forbidden_origin")

	missingWS := string(protocol.NewID(protocol.PrefixWorkspace))
	st, raw = a.do(t, http.MethodGet, kanbanBoardsPath(missingWS), nil)
	requireStatusCode(t, st, http.StatusNotFound, raw, "workspace_not_found")
	st, raw = a.do(t, http.MethodPost, kanbanBoardsPath(missingWS), map[string]any{"name": "x"})
	requireStatusCode(t, st, http.StatusNotFound, raw, "workspace_not_found")
	st, raw = a.do(t, http.MethodGet, "/api/v1/workspaces/"+missingWS+"/kanban/cards/search?q=x", nil)
	requireStatusCode(t, st, http.StatusNotFound, raw, "workspace_not_found")

	missingBoard := string(protocol.NewID(protocol.PrefixKanbanBoard))
	st, raw = a.do(t, http.MethodGet, kanbanBoardsPath(wsID)+"/"+missingBoard, nil)
	requireStatusCode(t, st, http.StatusNotFound, raw, "kanban_board_not_found")
	missingCard := string(protocol.NewID(protocol.PrefixKanbanCard))
	st, raw = a.do(t, http.MethodPatch, kanbanBoardsPath(wsID)+"/"+missingBoard+"/cards/"+missingCard, map[string]any{"baseRevision": 1, "title": "x"})
	requireStatusCode(t, st, http.StatusNotFound, raw, "kanban_board_not_found")

	// Invalid ID syntax is rejected by OpenAPI schema validation -> 400 invalid_params.
	st, raw = a.do(t, http.MethodGet, kanbanBoardsPath(wsID)+"/not-a-valid-id", nil)
	requireStatusCode(t, st, http.StatusBadRequest, raw, "invalid_params")
}

// Invariant: kanban.changed is transient on the global feed with envelope
// WorkspaceID (no SessionID), publishes ONLY after commit and ONLY on real
// mutations, and never emits message.created session events.
func TestKanbanHTTPFeedEmitsTransientEventsOnlyOnRealChanges(t *testing.T) {
	t.Parallel()
	a := newKanbanTestAPI(t)
	ws := a.createWorkspace(t, "Feed WS")
	wsID := string(ws.ID)
	markerWS := a.createWorkspace(t, "Feed Marker WS")
	markerWSID := string(markerWS.ID)

	// Open global feed AFTER workspaces exist, BEFORE any kanban board is
	// created. GetEvents subscribes before response headers flush, so all
	// subsequent kanban.changed events are guaranteed to be queued.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.base+"/api/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	resp, err := a.client.Do(req)
	if err != nil {
		t.Fatalf("open SSE feed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	type feedItem struct {
		typ       string
		wsID      string
		hasSessID bool
		data      []byte
	}
	eventsCh := make(chan feedItem, 256)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var env struct {
				Type        string          `json:"type"`
				WorkspaceID *string         `json:"workspaceID"`
				SessionID   *string         `json:"sessionID"`
				Data        json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &env); err != nil {
				continue
			}
			item := feedItem{typ: env.Type, hasSessID: env.SessionID != nil && *env.SessionID != "", data: env.Data}
			if env.WorkspaceID != nil {
				item.wsID = *env.WorkspaceID
			}
			select {
			case eventsCh <- item:
			case <-ctx.Done():
				return
			}
		}
	}()

	var expected []string // expected boardIDs for wsID in exact order
	b1 := a.createBoard(t, wsID, "B1")
	expected = append(expected, string(b1.ID))

	// No-op rename emits nothing.
	st, _ := a.do(t, http.MethodPatch, kanbanBoardsPath(wsID)+"/"+string(b1.ID), map[string]any{"baseRevision": 1, "name": "B1"})
	if st != http.StatusOK {
		t.Fatalf("no-op rename = %d", st)
	}
	// Real rename emits once for B1.
	st, raw := a.do(t, http.MethodPatch, kanbanBoardsPath(wsID)+"/"+string(b1.ID), map[string]any{"baseRevision": 1, "name": "B1 renamed"})
	if st != http.StatusOK {
		t.Fatalf("rename = %d, %s", st, raw)
	}
	expected = append(expected, string(b1.ID))

	// Card create emits once.
	card := a.createCard(t, wsID, string(b1.ID), protocol.KanbanCardStatusTodo, "Feed card title", "notes")
	expected = append(expected, string(b1.ID))

	// No-op card PATCH emits nothing.
	cpath := kanbanBoardsPath(wsID) + "/" + string(b1.ID) + "/cards/" + string(card.Card.ID)
	st, raw = a.do(t, http.MethodPatch, cpath, map[string]any{"baseRevision": card.Card.Revision, "title": "Feed card title"})
	if st != http.StatusOK {
		t.Fatalf("no-op card patch = %d, %s", st, raw)
	}
	// Real text card PATCH emits (card revision changed).
	st, raw = a.do(t, http.MethodPatch, cpath, map[string]any{"baseRevision": card.Card.Revision, "title": "Feed card title 2"})
	if st != http.StatusOK {
		t.Fatalf("real card patch = %d, %s", st, raw)
	}
	expected = append(expected, string(b1.ID))

	// Failed move (stale cardsRevision) emits nothing.
	st, raw = a.do(t, http.MethodPost, cpath+"/move", map[string]any{"baseCardsRevision": 999, "status": "done"})
	if st != http.StatusConflict {
		t.Fatalf("stale move = %d, want 409 (%s)", st, raw)
	}

	// Now issue marker board creation on another workspace; its event is last
	// in the same FIFO broker stream, so once observed all preceding events
	// have been delivered and we can assert the exact list with zero sleeps.
	marker := a.createBoard(t, markerWSID, "Marker board")
	expectedMarkerID := string(marker.ID)

	var got []string
	deadline := time.NewTimer(6 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case item := <-eventsCh:
			if item.typ == "message.created" {
				t.Fatalf("kanban mutation emitted forbidden message.created event: %s", item.data)
			}
			if item.typ != protocol.EventKanbanChanged {
				// Other startup/lifecycle control events (e.g. server.restarted)
				// may appear; they are never kanban payloads.
				continue
			}
			if item.hasSessID {
				t.Fatalf("kanban.changed carried a sessionID: %+v", item)
			}
			var kd protocol.KanbanChangedData
			if err := json.Unmarshal(item.data, &kd); err != nil {
				t.Fatalf("decode kanban.changed payload: %v (%s)", err, item.data)
			}
			if item.wsID == markerWSID && kd.BoardID == expectedMarkerID {
				goto doneReading
			}
			if item.wsID != wsID {
				t.Fatalf("kanban.changed carried wrong envelope workspaceID %q, want %q", item.wsID, wsID)
			}
			got = append(got, kd.BoardID)
		case <-deadline.C:
			t.Fatalf("timed out waiting for marker kanban.changed event; got %v want %v", got, expected)
		case <-ctx.Done():
			t.Fatalf("feed context ended before marker event: %v", ctx.Err())
		}
	}
doneReading:
	if fmt.Sprint(got) != fmt.Sprint(expected) {
		t.Fatalf("received kanban.changed boardIDs %v, want exact %v", got, expected)
	}
}

// Invariant (§13.2 item 14): the Kanban feature never registers model-facing
// built-in tools — board/card mutations are human-client HTTP/SDK actions only.
func TestKanbanNoModelBuiltinToolsRegistered(t *testing.T) {
	t.Parallel()
	for _, tl := range tool.Builtins() {
		name := strings.ToLower(tl.Name())
		if strings.Contains(name, "kanban") || strings.Contains(name, "board") {
			t.Fatalf("unexpected model built-in tool %q leaks Kanban surface", tl.Name())
		}
	}
}
