package clientkit_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

const (
	kanbanTestWorkspace = "ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	kanbanTestBoard     = "kbd_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	kanbanTestCard      = "kdc_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	kanbanTestCard2     = "kdc_0192f3a0-7b1c-7d2e-8f3a-123456789abd"
)

type capturedKanbanRequest struct {
	method      string
	escapedPath string
	query       url.Values
	rawQuery    string
	body        map[string]any
	hasBody     bool
}

// kanbanWireServer records raw HTTP requests and answers with one scripted
// status and JSON body. It stands alone from daemon handlers.
type kanbanWireServer struct {
	mu       sync.Mutex
	requests []capturedKanbanRequest
	status   int
	response string
}

func (s *kanbanWireServer) script(status int, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = status
	s.response = body
}

func (s *kanbanWireServer) last() capturedKanbanRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.requests) == 0 {
		return capturedKanbanRequest{}
	}
	return s.requests[len(s.requests)-1]
}

func (s *kanbanWireServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	hasBody := len(raw) > 0
	if hasBody {
		_ = json.Unmarshal(raw, &body)
	}
	s.mu.Lock()
	s.requests = append(s.requests, capturedKanbanRequest{
		method:      r.Method,
		escapedPath: r.URL.EscapedPath(),
		query:       r.URL.Query(),
		rawQuery:    r.URL.RawQuery,
		body:        body,
		hasBody:     hasBody,
	})
	status, resp := s.status, s.response
	s.mu.Unlock()
	if status == 0 {
		status = http.StatusOK
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if resp != "" {
		_, _ = io.WriteString(w, resp)
	}
}

func newKanbanTestConn(t *testing.T, handler http.Handler) *clientkit.Connection {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	conn, err := clientkit.NewConnection(clientkit.ConnectionConfig{
		Endpoint:  srv.URL,
		Tokens:    clientkit.StaticToken("kanban-test-token"),
		Transport: srv.Client().Transport,
	})
	if err != nil {
		t.Fatalf("NewConnection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

const kanbanBoardFixture = `{"id":"` + kanbanTestBoard + `","workspaceID":"` + kanbanTestWorkspace + `","name":"Sprint","revision":3,"cardsRevision":7,"created":10,"updated":12}`

const kanbanCardFixture = `{"id":"` + kanbanTestCard + `","boardID":"` + kanbanTestBoard + `","status":"doing","title":"Wire transport","notes":"n","position":"0001","revision":2,"created":11,"updated":13}`

// TestKanbanBoardTransportRequestsProveWireShape proves all board-level
// clientkit methods hit the exact escaped routes, send explicit query
// defaults, encode only set optional body fields, and decode responses.
func TestKanbanBoardTransportRequestsProveWireShape(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("ListKanbanBoards explicit false and default limit", func(t *testing.T) {
		wire := &kanbanWireServer{}
		wire.script(http.StatusOK, `{"items":[`+kanbanBoardFixture+`],"nextCursor":"page 2&x"}`)
		conn := newKanbanTestConn(t, wire)

		got, err := conn.ListKanbanBoards(ctx, kanbanTestWorkspace, false, "cur/1 中", 0)
		if err != nil {
			t.Fatalf("ListKanbanBoards: %v", err)
		}
		req := wire.last()
		if req.method != http.MethodGet || req.escapedPath != "/api/v1/workspaces/"+kanbanTestWorkspace+"/kanban/boards" {
			t.Fatalf("request = %s %s", req.method, req.escapedPath)
		}
		wantQuery := url.Values{"includeArchived": {"false"}, "limit": {"50"}, "cursor": {"cur/1 中"}}
		if !reflect.DeepEqual(req.query, wantQuery) {
			t.Errorf("query = %v, want %v", req.query, wantQuery)
		}
		if len(got.Items) != 1 || got.Items[0].Name != "Sprint" || got.Items[0].CardsRevision != 7 || got.NextCursor.Or("") != "page 2&x" {
			t.Errorf("decoded board list = %+v", got)
		}
	})

	t.Run("ListKanbanBoards custom limit omits empty cursor", func(t *testing.T) {
		wire := &kanbanWireServer{}
		wire.script(http.StatusOK, `{"items":[]}`)
		conn := newKanbanTestConn(t, wire)
		if _, err := conn.ListKanbanBoards(ctx, kanbanTestWorkspace, true, "", 25); err != nil {
			t.Fatal(err)
		}
		req := wire.last()
		if req.query.Get("includeArchived") != "true" || req.query.Get("limit") != "25" || req.query.Has("cursor") {
			t.Errorf("query = %v", req.query)
		}
	})

	t.Run("CreateKanbanBoard", func(t *testing.T) {
		wire := &kanbanWireServer{}
		wire.script(http.StatusCreated, kanbanBoardFixture)
		conn := newKanbanTestConn(t, wire)
		b, err := conn.CreateKanbanBoard(ctx, kanbanTestWorkspace, "Sprint")
		if err != nil {
			t.Fatal(err)
		}
		req := wire.last()
		if req.method != http.MethodPost || req.escapedPath != "/api/v1/workspaces/"+kanbanTestWorkspace+"/kanban/boards" {
			t.Fatalf("request = %s %s", req.method, req.escapedPath)
		}
		if !reflect.DeepEqual(req.body, map[string]any{"name": "Sprint"}) {
			t.Errorf("body = %v", req.body)
		}
		if b.ID != protocol.ID(kanbanTestBoard) || b.Revision != 3 {
			t.Errorf("board = %+v", b)
		}
	})

	t.Run("GetKanbanBoard", func(t *testing.T) {
		wire := &kanbanWireServer{}
		wire.script(http.StatusOK, `{"board":`+kanbanBoardFixture+`,"cards":[`+kanbanCardFixture+`]}`)
		conn := newKanbanTestConn(t, wire)
		d, err := conn.GetKanbanBoard(ctx, kanbanTestWorkspace, kanbanTestBoard)
		if err != nil {
			t.Fatal(err)
		}
		req := wire.last()
		wantPath := "/api/v1/workspaces/" + kanbanTestWorkspace + "/kanban/boards/" + kanbanTestBoard
		if req.method != http.MethodGet || req.escapedPath != wantPath {
			t.Fatalf("request = %s %s, want %s", req.method, req.escapedPath, wantPath)
		}
		if d.Board.ID != protocol.ID(kanbanTestBoard) || len(d.Cards) != 1 || d.Cards[0].Status != protocol.KanbanCardStatusDoing {
			t.Errorf("detail = %+v", d)
		}
	})

	t.Run("UpdateKanbanBoard only set fields", func(t *testing.T) {
		wire := &kanbanWireServer{}
		wire.script(http.StatusOK, kanbanBoardFixture)
		conn := newKanbanTestConn(t, wire)
		archived := true
		_, err := conn.UpdateKanbanBoard(ctx, kanbanTestWorkspace, kanbanTestBoard, &protocol.UpdateKanbanBoardRequest{
			BaseRevision: 3,
			Archived:     protocol.NewOptBool(archived),
		})
		if err != nil {
			t.Fatal(err)
		}
		req := wire.last()
		wantPath := "/api/v1/workspaces/" + kanbanTestWorkspace + "/kanban/boards/" + kanbanTestBoard
		if req.method != http.MethodPatch || req.escapedPath != wantPath {
			t.Fatalf("request = %s %s", req.method, req.escapedPath)
		}
		if !reflect.DeepEqual(req.body, map[string]any{"baseRevision": float64(3), "archived": true}) {
			t.Errorf("body = %v (name must be omitted when unset)", req.body)
		}
	})

	t.Run("DeleteKanbanBoard handles 204 empty body", func(t *testing.T) {
		wire := &kanbanWireServer{}
		wire.script(http.StatusNoContent, "")
		conn := newKanbanTestConn(t, wire)
		if err := conn.DeleteKanbanBoard(ctx, kanbanTestWorkspace, kanbanTestBoard); err != nil {
			t.Fatal(err)
		}
		req := wire.last()
		wantPath := "/api/v1/workspaces/" + kanbanTestWorkspace + "/kanban/boards/" + kanbanTestBoard
		if req.method != http.MethodDelete || req.escapedPath != wantPath || req.hasBody {
			t.Errorf("request = %s %s body=%v", req.method, req.escapedPath, req.hasBody)
		}
	})

	t.Run("Path segments are URL escaped", func(t *testing.T) {
		wire := &kanbanWireServer{}
		wire.script(http.StatusOK, `{"board":`+kanbanBoardFixture+`,"cards":[]}`)
		conn := newKanbanTestConn(t, wire)
		ws := protocol.ID("ws a/b")
		bd := protocol.ID("kbd x/y")
		_, err := conn.GetKanbanBoard(ctx, ws, bd)
		if err != nil {
			t.Fatal(err)
		}
		req := wire.last()
		wantEscaped := "/api/v1/workspaces/" + url.PathEscape(string(ws)) + "/kanban/boards/" + url.PathEscape(string(bd))
		if req.escapedPath != wantEscaped {
			t.Errorf("escaped path = %q, want %q", req.escapedPath, wantEscaped)
		}
	})
}

// TestKanbanCardTransportRequestsProveWireShape proves every card-level
// route (including DELETE with baseRevision and search query encoding).
func TestKanbanCardTransportRequestsProveWireShape(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("CreateKanbanCard", func(t *testing.T) {
		wire := &kanbanWireServer{}
		wire.script(http.StatusCreated, `{"card":`+kanbanCardFixture+`,"cardsRevision":8}`)
		conn := newKanbanTestConn(t, wire)
		res, err := conn.CreateKanbanCard(ctx, kanbanTestWorkspace, kanbanTestBoard, &protocol.CreateKanbanCardRequest{
			Status: protocol.KanbanCardStatusDoing,
			Title:  "Wire transport",
			Notes:  protocol.NewOptString(""),
		})
		if err != nil {
			t.Fatal(err)
		}
		req := wire.last()
		wantPath := "/api/v1/workspaces/" + kanbanTestWorkspace + "/kanban/boards/" + kanbanTestBoard + "/cards"
		if req.method != http.MethodPost || req.escapedPath != wantPath {
			t.Fatalf("request = %s %s", req.method, req.escapedPath)
		}
		if !reflect.DeepEqual(req.body, map[string]any{"status": "doing", "title": "Wire transport", "notes": ""}) {
			t.Errorf("body = %v", req.body)
		}
		if res.CardsRevision != 8 || res.Card.ID != protocol.ID(kanbanTestCard) {
			t.Errorf("res = %+v", res)
		}
	})

	t.Run("UpdateKanbanCard", func(t *testing.T) {
		wire := &kanbanWireServer{}
		wire.script(http.StatusOK, `{"card":`+kanbanCardFixture+`,"cardsRevision":9}`)
		conn := newKanbanTestConn(t, wire)
		_, err := conn.UpdateKanbanCard(ctx, kanbanTestWorkspace, kanbanTestBoard, kanbanTestCard, &protocol.UpdateKanbanCardRequest{
			BaseRevision: 2,
			Title:        protocol.NewOptString("Renamed"),
			Status:       protocol.NewOptKanbanCardStatus(protocol.KanbanCardStatusDone),
		})
		if err != nil {
			t.Fatal(err)
		}
		req := wire.last()
		wantPath := "/api/v1/workspaces/" + kanbanTestWorkspace + "/kanban/boards/" + kanbanTestBoard + "/cards/" + kanbanTestCard
		if req.method != http.MethodPatch || req.escapedPath != wantPath {
			t.Fatalf("request = %s %s", req.method, req.escapedPath)
		}
		wantBody := map[string]any{"baseRevision": float64(2), "title": "Renamed", "status": "done"}
		if !reflect.DeepEqual(req.body, wantBody) {
			t.Errorf("body = %v, want %v", req.body, wantBody)
		}
	})

	t.Run("MoveKanbanCard", func(t *testing.T) {
		wire := &kanbanWireServer{}
		wire.script(http.StatusOK, `{"card":`+kanbanCardFixture+`,"cardsRevision":10}`)
		conn := newKanbanTestConn(t, wire)
		_, err := conn.MoveKanbanCard(ctx, kanbanTestWorkspace, kanbanTestBoard, kanbanTestCard, &protocol.MoveKanbanCardRequest{
			BaseCardsRevision: 9,
			Status:            protocol.KanbanCardStatusTodo,
			BeforeCardID:      protocol.NewOptID(protocol.ID(kanbanTestCard2)),
		})
		if err != nil {
			t.Fatal(err)
		}
		req := wire.last()
		wantPath := "/api/v1/workspaces/" + kanbanTestWorkspace + "/kanban/boards/" + kanbanTestBoard + "/cards/" + kanbanTestCard + "/move"
		if req.method != http.MethodPost || req.escapedPath != wantPath {
			t.Fatalf("request = %s %s", req.method, req.escapedPath)
		}
		wantBody := map[string]any{"baseCardsRevision": float64(9), "status": "todo", "beforeCardID": kanbanTestCard2}
		if !reflect.DeepEqual(req.body, wantBody) {
			t.Errorf("body = %v, want %v", req.body, wantBody)
		}
	})

	t.Run("DeleteKanbanCard includes boardID and baseRevision", func(t *testing.T) {
		wire := &kanbanWireServer{}
		wire.script(http.StatusNoContent, "")
		conn := newKanbanTestConn(t, wire)
		if err := conn.DeleteKanbanCard(ctx, kanbanTestWorkspace, kanbanTestBoard, kanbanTestCard, 42); err != nil {
			t.Fatal(err)
		}
		req := wire.last()
		wantPath := "/api/v1/workspaces/" + kanbanTestWorkspace + "/kanban/boards/" + kanbanTestBoard + "/cards/" + kanbanTestCard
		if req.method != http.MethodDelete || req.escapedPath != wantPath {
			t.Fatalf("request = %s %s, want %s", req.method, req.escapedPath, wantPath)
		}
		if got := req.query.Get("baseRevision"); got != "42" || len(req.query) != 1 {
			t.Errorf("query = %v, want only baseRevision=42", req.query)
		}
	})

	t.Run("SearchKanbanCards URL-encodes q", func(t *testing.T) {
		wire := &kanbanWireServer{}
		wire.script(http.StatusOK, `{"items":[{"card":`+kanbanCardFixture+`,"boardName":"Sprint"}],"nextCursor":"next"}`)
		conn := newKanbanTestConn(t, wire)
		q := "bug & fix 50% 中文"
		res, err := conn.SearchKanbanCards(ctx, kanbanTestWorkspace, q, false, "c1", 0)
		if err != nil {
			t.Fatal(err)
		}
		req := wire.last()
		wantPath := "/api/v1/workspaces/" + kanbanTestWorkspace + "/kanban/cards/search"
		if req.method != http.MethodGet || req.escapedPath != wantPath {
			t.Fatalf("request = %s %s", req.method, req.escapedPath)
		}
		wantQuery := url.Values{"q": {q}, "includeArchived": {"false"}, "limit": {"50"}, "cursor": {"c1"}}
		if !reflect.DeepEqual(req.query, wantQuery) {
			t.Errorf("query = %v, want %v", req.query, wantQuery)
		}
		if strings.Contains(req.rawQuery, "中文") || strings.Contains(req.rawQuery, "% 中文") || !strings.Contains(req.rawQuery, "q=") {
			t.Errorf("raw query is not URL-encoded: %s", req.rawQuery)
		}
		if len(res.Items) != 1 || res.Items[0].BoardName != "Sprint" || res.NextCursor.Or("") != "next" {
			t.Errorf("search response = %+v", res)
		}
	})
}

// TestKanbanTransportSurfacesTypedAPIError proves non-2xx responses decode
// the server Error envelope into *clientkit.APIError with its code.
func TestKanbanTransportSurfacesTypedAPIError(t *testing.T) {
	t.Parallel()
	wire := &kanbanWireServer{}
	wire.script(http.StatusConflict, `{"error":{"type":"conflict","code":"kanban_order_conflict","message":"order race","status":409}}`)
	conn := newKanbanTestConn(t, wire)

	_, err := conn.MoveKanbanCard(context.Background(), kanbanTestWorkspace, kanbanTestBoard, kanbanTestCard, &protocol.MoveKanbanCardRequest{
		BaseCardsRevision: 1,
		Status:            protocol.KanbanCardStatusDone,
	})
	var apiErr *clientkit.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v, want *clientkit.APIError", err)
	}
	if apiErr.Status != http.StatusConflict || apiErr.Code != "kanban_order_conflict" {
		t.Errorf("apiErr = %+v", apiErr)
	}
}
