package clientcore_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

const (
	kanbanCoreBoard = "kbd_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	kanbanCoreCard  = "kdc_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
)

// TestKanbanStampAdvancesOnSessionlessChangeAndReconnect proves the
// sessionless kanban.changed envelope (SessionID absent, WorkspaceID set)
// advances KanbanStamp and repaints the core without touching a session
// projection, message.delta does not advance it, and reconnect plus
// server.restarted invalidate it like the other settings stamps.
func TestKanbanStampAdvancesOnSessionlessChangeAndReconnect(t *testing.T) {
	t.Parallel()

	fake := newFakeServer()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	core, server := newCore(t, fake, nil)
	mustFocusAndConnect(t, server, protocol.ID(testSession))

	if got := server.KanbanStamp(); got != 0 {
		t.Fatalf("initial KanbanStamp = %d, want 0", got)
	}

	revBefore := core.Revision()
	changed := controlEvent(protocol.EventKanbanChanged,
		protocol.KanbanChangedData{BoardID: kanbanCoreBoard}, "")
	changed.SessionID = protocol.OptID{} // truly absent session, not just ""
	changed.WorkspaceID = protocol.NewOptID(protocol.ID(testWorkspace))
	fake.publish(changed)
	awaitCore(t, func() bool { return server.KanbanStamp() == 1 },
		"kanban stamp to advance on sessionless kanban.changed")
	if core.Revision() <= revBefore {
		t.Error("kanban.changed did not bump core revision so open views repaint")
	}

	// message.delta and unrelated sessionless noise must not advance it;
	// the second kanban.changed acts as an ordering barrier on the feed.
	fake.publish(controlEvent(protocol.EventMessageDelta,
		protocol.MessageDeltaData{MessageID: testMessage, Text: "token"}, protocol.ID(testSession)))
	other := controlEvent(protocol.EventKanbanChanged,
		protocol.KanbanChangedData{BoardID: kanbanCoreBoard}, "")
	other.SessionID = protocol.OptID{}
	other.WorkspaceID = protocol.NewOptID(protocol.ID(testWorkspace))
	fake.publish(other)
	awaitCore(t, func() bool { return server.KanbanStamp() == 2 },
		"kanban stamp to reach 2 after two kanban.changed events")
	if got := server.KanbanStamp(); got != 2 {
		t.Fatalf("KanbanStamp = %d, want 2 (message.delta must not bump)", got)
	}

	// Feed reconnect invalidates missed transient invalidations.
	reconnectBefore := server.KanbanStamp()
	fake.failEverything()
	awaitCore(t, func() bool {
		return hasKind(core.Attention(), clientcore.AttentionConnectionLost)
	}, "the outage to lose the connection")
	fake.recover()
	awaitCore(t, func() bool { return server.KanbanStamp() > reconnectBefore },
		"feed recovery to invalidate KanbanStamp")

	// server.restarted also invalidates via bumpAllSettingsStampsLocked.
	restartBefore := server.KanbanStamp()
	fake.publish(controlEvent(protocol.EventServerRestarted, protocol.ServerRestartedData{}, ""))
	awaitCore(t, func() bool { return server.KanbanStamp() > restartBefore },
		"server.restarted to invalidate KanbanStamp")
}

// TestSupportsKanbanReflectsConnectionCapability proves SupportsKanban is
// safe before connect and on a zero ServerCore, and mirrors meta capabilities.
func TestSupportsKanbanReflectsConnectionCapability(t *testing.T) {
	t.Parallel()

	var zero clientcore.ServerCore
	if zero.SupportsKanban() {
		t.Error("zero ServerCore reported kanban support")
	}

	withCap := newFakeServer()
	withCap.capabilities = append(withCap.capabilities, protocol.CapabilityKanban)
	withCap.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	_, serverWith := newCore(t, withCap, nil)
	if serverWith.SupportsKanban() {
		t.Error("SupportsKanban true before handshake stored meta")
	}
	mustFocusAndConnect(t, serverWith)
	if !serverWith.SupportsKanban() {
		t.Error("SupportsKanban false after handshake advertising kanban")
	}

	withoutCap := newFakeServer()
	withoutCap.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	_, serverWithout := newCore(t, withoutCap, nil)
	mustFocusAndConnect(t, serverWithout)
	if serverWithout.SupportsKanban() {
		t.Error("SupportsKanban true without kanban capability")
	}
}

// kanbanStubHandler answers kanban routes on top of fakeServer and records
// the last request for wire assertions.
type kanbanStubHandler struct {
	mu       sync.Mutex
	method   string
	path     string
	query    url.Values
	body     map[string]any
	hasBody  bool
	status   int
	response string
}

func (h *kanbanStubHandler) reset(status int, body string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.status, h.response = status, body
	h.method, h.path = "", ""
	h.query, h.body, h.hasBody = nil, nil, false
}

func (h *kanbanStubHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	h.mu.Lock()
	h.method, h.path, h.query = r.Method, r.URL.Path, r.URL.Query()
	h.body, h.hasBody = nil, len(raw) > 0
	if h.hasBody {
		_ = json.Unmarshal(raw, &h.body)
	}
	status, resp := h.status, h.response
	h.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, resp)
}

func attachKanbanCore(t *testing.T, fake *fakeServer, kanban http.Handler) *clientcore.ServerCore {
	t.Helper()
	fake.setSync(protocol.ID(testSession), emptySync(protocol.ID(testSession)))
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/kanban") {
			kanban.ServeHTTP(w, r)
			return
		}
		fake.ServeHTTP(w, r)
	})
	transport := clientkit.NewHandlerTransport(handler)
	t.Cleanup(func() { _ = transport.Close() })
	core := clientcore.NewCore(clientcore.CoreConfig{})
	t.Cleanup(func() { _ = core.Close() })
	server, err := core.Attach("kanban-test", clientkit.ConnectionConfig{
		Endpoint:    "http://artemis.invalid",
		Pin:         testPin,
		Tokens:      clientkit.StaticToken("test-token"),
		Transport:   transport,
		BackoffBase: 20 * time.Millisecond,
		BackoffMax:  100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	mustFocusAndConnect(t, server)
	return server
}

// TestKanbanCoreDelegationAndErrors proves the clientcore wrappers translate
// string IDs, optional pointers, and empty slice normalization to the exact
// clientkit wire calls and surface typed error codes.
func TestKanbanCoreDelegationAndErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	fake := newFakeServer()
	fake.capabilities = append(fake.capabilities, protocol.CapabilityKanban)
	stub := &kanbanStubHandler{}
	server := attachKanbanCore(t, fake, stub)
	if !server.SupportsKanban() {
		t.Error("SupportsKanban false with kanban capability")
	}

	boardJSON := `{"id":"` + kanbanCoreBoard + `","workspaceID":"` + testWorkspace + `","name":"B","revision":4,"cardsRevision":6,"created":1,"updated":2}`
	cardJSON := `{"id":"` + kanbanCoreCard + `","boardID":"` + kanbanCoreBoard + `","status":"todo","title":"T","notes":"N","position":"p","revision":2,"created":1,"updated":2}`

	t.Run("ListKanbanBoards normalizes nil items and returns cursor", func(t *testing.T) {
		stub.reset(http.StatusOK, `{"items":[]}`)
		items, cursor, err := server.ListKanbanBoards(ctx, testWorkspace, true, "", 0)
		if err != nil || items == nil || len(items) != 0 || cursor != "" {
			t.Fatalf("items=%v cursor=%q err=%v, want non-nil empty slice", items, cursor, err)
		}
		if stub.method != http.MethodGet || stub.query.Get("includeArchived") != "true" || stub.query.Get("limit") != "50" {
			t.Errorf("request = %s query=%v", stub.method, stub.query)
		}

		stub.reset(http.StatusOK, `{"items":[`+boardJSON+`],"nextCursor":"c2"}`)
		items, cursor, err = server.ListKanbanBoards(ctx, testWorkspace, false, "c1", 10)
		if err != nil || len(items) != 1 || string(items[0].ID) != kanbanCoreBoard || cursor != "c2" {
			t.Fatalf("items=%+v cursor=%q err=%v", items, cursor, err)
		}
	})

	t.Run("Create and Get and Delete board", func(t *testing.T) {
		stub.reset(http.StatusCreated, boardJSON)
		b, err := server.CreateKanbanBoard(ctx, testWorkspace, "B")
		if err != nil || string(b.ID) != kanbanCoreBoard {
			t.Fatalf("CreateKanbanBoard = %+v, %v", b, err)
		}
		if stub.path != "/api/v1/workspaces/"+testWorkspace+"/kanban/boards" || !reflect.DeepEqual(stub.body, map[string]any{"name": "B"}) {
			t.Errorf("create wire = %s %v", stub.path, stub.body)
		}

		stub.reset(http.StatusOK, `{"board":`+boardJSON+`,"cards":[]}`)
		gotBoard, cards, err := server.GetKanbanBoard(ctx, testWorkspace, kanbanCoreBoard)
		if err != nil || gotBoard == nil || string(gotBoard.ID) != kanbanCoreBoard || cards == nil || len(cards) != 0 {
			t.Fatalf("GetKanbanBoard = %+v, %v, %v", gotBoard, cards, err)
		}

		stub.reset(http.StatusNoContent, "")
		if err := server.DeleteKanbanBoard(ctx, testWorkspace, kanbanCoreBoard); err != nil {
			t.Fatal(err)
		}
		if stub.method != http.MethodDelete || stub.path != "/api/v1/workspaces/"+testWorkspace+"/kanban/boards/"+kanbanCoreBoard {
			t.Errorf("delete board = %s %s", stub.method, stub.path)
		}
	})

	t.Run("UpdateKanbanBoard optional pointers", func(t *testing.T) {
		stub.reset(http.StatusOK, boardJSON)
		name := "New name"
		archived := true
		_, err := server.UpdateKanbanBoard(ctx, testWorkspace, kanbanCoreBoard, 4, &name, &archived)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]any{"baseRevision": float64(4), "name": "New name", "archived": true}
		if !reflect.DeepEqual(stub.body, want) {
			t.Errorf("all-set body = %v, want %v", stub.body, want)
		}

		stub.reset(http.StatusOK, boardJSON)
		if _, err := server.UpdateKanbanBoard(ctx, testWorkspace, kanbanCoreBoard, 5, nil, nil); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(stub.body, map[string]any{"baseRevision": float64(5)}) {
			t.Errorf("nil-pointer body = %v (must omit name and archived)", stub.body)
		}
	})

	t.Run("Card CRUD and Move pointer handling", func(t *testing.T) {
		stub.reset(http.StatusCreated, `{"card":`+cardJSON+`,"cardsRevision":7}`)
		card, rev, err := server.CreateKanbanCard(ctx, testWorkspace, kanbanCoreBoard, clientcore.KanbanCardStatusTodo, "T", "")
		if err != nil || string(card.ID) != kanbanCoreCard || rev != 7 {
			t.Fatalf("CreateKanbanCard = %+v %d %v", card, rev, err)
		}
		if stub.path != "/api/v1/workspaces/"+testWorkspace+"/kanban/boards/"+kanbanCoreBoard+"/cards" ||
			!reflect.DeepEqual(stub.body, map[string]any{"status": "todo", "title": "T", "notes": ""}) {
			t.Errorf("create card wire = %s %v", stub.path, stub.body)
		}

		stub.reset(http.StatusOK, `{"card":`+cardJSON+`,"cardsRevision":8}`)
		title, notes, status := "T2", "N2", clientcore.KanbanCardStatusDoing
		_, rev, err = server.UpdateKanbanCard(ctx, testWorkspace, kanbanCoreBoard, kanbanCoreCard, 2, &title, &notes, &status)
		if err != nil || rev != 8 {
			t.Fatalf("UpdateKanbanCard = %d %v", rev, err)
		}
		wantUpdate := map[string]any{"baseRevision": float64(2), "title": "T2", "notes": "N2", "status": "doing"}
		if !reflect.DeepEqual(stub.body, wantUpdate) {
			t.Errorf("update card body = %v, want %v", stub.body, wantUpdate)
		}

		stub.reset(http.StatusOK, `{"card":`+cardJSON+`,"cardsRevision":9}`)
		_, _, err = server.UpdateKanbanCard(ctx, testWorkspace, kanbanCoreBoard, kanbanCoreCard, 3, nil, nil, nil)
		if err != nil || !reflect.DeepEqual(stub.body, map[string]any{"baseRevision": float64(3)}) {
			t.Errorf("nil update card body = %v (err %v)", stub.body, err)
		}

		stub.reset(http.StatusOK, `{"card":`+cardJSON+`,"cardsRevision":10}`)
		if _, _, err := server.MoveKanbanCard(ctx, testWorkspace, kanbanCoreBoard, kanbanCoreCard, 10, clientcore.KanbanCardStatusDone, nil); err != nil {
			t.Fatal(err)
		}
		wantMoveNil := map[string]any{"baseCardsRevision": float64(10), "status": "done"}
		if !reflect.DeepEqual(stub.body, wantMoveNil) || stub.path != "/api/v1/workspaces/"+testWorkspace+"/kanban/boards/"+kanbanCoreBoard+"/cards/"+kanbanCoreCard+"/move" {
			t.Errorf("nil move = %s %v", stub.path, stub.body)
		}

		stub.reset(http.StatusOK, `{"card":`+cardJSON+`,"cardsRevision":11}`)
		before := kanbanCoreCard
		if _, _, err := server.MoveKanbanCard(ctx, testWorkspace, kanbanCoreBoard, kanbanCoreCard, 11, clientcore.KanbanCardStatusDoing, &before); err != nil {
			t.Fatal(err)
		}
		wantMoveSet := map[string]any{"baseCardsRevision": float64(11), "status": "doing", "beforeCardID": kanbanCoreCard}
		if !reflect.DeepEqual(stub.body, wantMoveSet) {
			t.Errorf("set move body = %v, want %v", stub.body, wantMoveSet)
		}

		stub.reset(http.StatusNoContent, "")
		if err := server.DeleteKanbanCard(ctx, testWorkspace, kanbanCoreBoard, kanbanCoreCard, 12); err != nil {
			t.Fatal(err)
		}
		if stub.method != http.MethodDelete || stub.path != "/api/v1/workspaces/"+testWorkspace+"/kanban/boards/"+kanbanCoreBoard+"/cards/"+kanbanCoreCard || stub.query.Get("baseRevision") != "12" {
			t.Errorf("delete card = %s %s query=%v", stub.method, stub.path, stub.query)
		}
	})

	t.Run("SearchKanbanCards normalizes empty items", func(t *testing.T) {
		stub.reset(http.StatusOK, `{"items":[],"nextCursor":"sc2"}`)
		hits, cursor, err := server.SearchKanbanCards(ctx, testWorkspace, "q", false, "cur", 0)
		if err != nil || hits == nil || len(hits) != 0 || cursor != "sc2" {
			t.Fatalf("hits=%v cursor=%q err=%v", hits, cursor, err)
		}
		if stub.query.Get("q") != "q" || stub.path != "/api/v1/workspaces/"+testWorkspace+"/kanban/cards/search" {
			t.Errorf("search = %s query=%v", stub.path, stub.query)
		}
	})

	t.Run("KanbanErrorCode and KanbanHTTPStatus", func(t *testing.T) {
		stub.reset(http.StatusConflict, `{"error":{"type":"conflict","code":"kanban_card_conflict","message":"card changed","status":409}}`)
		_, _, err := server.UpdateKanbanCard(ctx, testWorkspace, kanbanCoreBoard, kanbanCoreCard, 99, nil, nil, nil)
		if err == nil {
			t.Fatal("expected 409 error")
		}
		if got := clientcore.KanbanErrorCode(err); got != "kanban_card_conflict" {
			t.Errorf("KanbanErrorCode = %q, want kanban_card_conflict", got)
		}
		if got := server.KanbanErrorCode(err); got != "kanban_card_conflict" {
			t.Errorf("method KanbanErrorCode = %q", got)
		}
		if got := clientcore.KanbanHTTPStatus(err); got != http.StatusConflict {
			t.Errorf("KanbanHTTPStatus = %d, want 409", got)
		}
		var apiErr *clientkit.APIError
		if !errors.As(err, &apiErr) {
			t.Errorf("wrapped err %v does not contain *clientkit.APIError", err)
		}
		if clientcore.KanbanErrorCode(errors.New("plain failure")) != "" || clientcore.KanbanErrorCode(nil) != "" {
			t.Error("non-API errors must return empty code")
		}
		if clientcore.KanbanHTTPStatus(errors.New("plain")) != 0 {
			t.Error("non-API errors must return status 0")
		}
	})
}
