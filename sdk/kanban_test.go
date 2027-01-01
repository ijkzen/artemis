package sdk_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"testing"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

const (
	sdkKanbanWS    = "ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	sdkKanbanBoard = "kbd_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	sdkKanbanCard  = "kdc_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
)

type sdkKanbanCall struct {
	method  string
	path    string
	query   url.Values
	body    map[string]any
	hasBody bool
}

type sdkKanbanHandler struct {
	calls    []sdkKanbanCall
	status   int
	response string
}

func (h *sdkKanbanHandler) reset(status int, body string) {
	h.status, h.response = status, body
	h.calls = nil
}

func (h *sdkKanbanHandler) last() sdkKanbanCall {
	if len(h.calls) == 0 {
		return sdkKanbanCall{}
	}
	return h.calls[len(h.calls)-1]
}

func (h *sdkKanbanHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/meta" {
		meta := defaultMeta()
		meta.Capabilities = append(meta.Capabilities, protocol.CapabilityKanban)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(meta)
		return
	}
	raw, _ := io.ReadAll(r.Body)
	call := sdkKanbanCall{
		method:  r.Method,
		path:    r.URL.Path,
		query:   r.URL.Query(),
		hasBody: len(raw) > 0,
	}
	if call.hasBody {
		_ = json.Unmarshal(raw, &call.body)
	}
	h.calls = append(h.calls, call)
	w.Header().Set("Content-Type", "application/json")
	status := h.status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	if h.response != "" {
		_, _ = io.WriteString(w, h.response)
	}
}

func newKanbanSDKClient(t *testing.T, handler http.Handler) *sdk.Client {
	t.Helper()
	transport := clientkit.NewHandlerTransport(handler)
	t.Cleanup(func() { _ = transport.Close() })
	client, err := sdk.NewClient(sdk.Config{Transport: transport, Token: sdk.StaticToken("sdk-kanban-token")})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	return client
}

// TestSDKKanbanMethodsRouteThroughGeneratedClient proves all ten SDK facade
// methods call the generated client on the exact REST routes with the
// documented query/body shapes and decode typed responses.
func TestSDKKanbanMethodsRouteThroughGeneratedClient(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	h := &sdkKanbanHandler{}
	client := newKanbanSDKClient(t, h)
	boardJSON := `{"id":"` + sdkKanbanBoard + `","workspaceID":"` + sdkKanbanWS + `","name":"Sprint","revision":3,"cardsRevision":5,"created":1,"updated":2}`
	cardJSON := `{"id":"` + sdkKanbanCard + `","boardID":"` + sdkKanbanBoard + `","status":"doing","title":"T","notes":"","position":"p","revision":1,"created":1,"updated":2}`
	base := "/api/v1/workspaces/" + sdkKanbanWS + "/kanban"

	t.Run("ListKanbanBoards default limit omits limit param", func(t *testing.T) {
		h.reset(http.StatusOK, `{"items":[`+boardJSON+`],"nextCursor":"n1"}`)
		res, err := client.ListKanbanBoards(ctx, sdkKanbanWS, false, "", 0)
		if err != nil || len(res.Items) != 1 || res.NextCursor.Or("") != "n1" {
			t.Fatalf("ListKanbanBoards = %+v, %v", res, err)
		}
		call := h.last()
		if call.method != http.MethodGet || call.path != base+"/boards" {
			t.Fatalf("call = %s %s", call.method, call.path)
		}
		if call.query.Get("includeArchived") != "false" || call.query.Has("limit") || call.query.Has("cursor") {
			t.Errorf("query = %v (want explicit includeArchived=false, omitted limit/cursor)", call.query)
		}
	})

	t.Run("ListKanbanBoards explicit limit and cursor", func(t *testing.T) {
		h.reset(http.StatusOK, `{"items":[]}`)
		if _, err := client.ListKanbanBoards(ctx, sdkKanbanWS, true, "abc", 25); err != nil {
			t.Fatal(err)
		}
		if q := h.last().query; q.Get("limit") != "25" || q.Get("cursor") != "abc" || q.Get("includeArchived") != "true" {
			t.Errorf("query = %v", q)
		}
	})

	t.Run("Create and Get board", func(t *testing.T) {
		h.reset(http.StatusCreated, boardJSON)
		b, err := client.CreateKanbanBoard(ctx, sdkKanbanWS, "Sprint")
		if err != nil || b.ID != protocol.ID(sdkKanbanBoard) {
			t.Fatalf("CreateKanbanBoard = %+v, %v", b, err)
		}
		if c := h.last(); c.method != http.MethodPost || c.path != base+"/boards" || !reflect.DeepEqual(c.body, map[string]any{"name": "Sprint"}) {
			t.Errorf("create board = %s %s %v", c.method, c.path, c.body)
		}

		h.reset(http.StatusOK, `{"board":`+boardJSON+`,"cards":[`+cardJSON+`]}`)
		d, err := client.GetKanbanBoard(ctx, sdkKanbanWS, sdkKanbanBoard)
		if err != nil || len(d.Cards) != 1 || d.Cards[0].ID != protocol.ID(sdkKanbanCard) {
			t.Fatalf("GetKanbanBoard = %+v, %v", d, err)
		}
		if c := h.last(); c.method != http.MethodGet || c.path != base+"/boards/"+sdkKanbanBoard {
			t.Errorf("get board = %s %s", c.method, c.path)
		}
	})

	t.Run("Update and Delete board", func(t *testing.T) {
		h.reset(http.StatusOK, boardJSON)
		name := "Renamed"
		archived := true
		if _, err := client.UpdateKanbanBoard(ctx, sdkKanbanWS, sdkKanbanBoard, 3, &name, &archived); err != nil {
			t.Fatal(err)
		}
		if c := h.last(); c.method != http.MethodPatch || c.path != base+"/boards/"+sdkKanbanBoard ||
			!reflect.DeepEqual(c.body, map[string]any{"baseRevision": float64(3), "name": "Renamed", "archived": true}) {
			t.Errorf("update board = %s %s %v", c.method, c.path, c.body)
		}

		h.reset(http.StatusOK, boardJSON)
		if _, err := client.UpdateKanbanBoard(ctx, sdkKanbanWS, sdkKanbanBoard, 4, nil, nil); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(h.last().body, map[string]any{"baseRevision": float64(4)}) {
			t.Errorf("nil update board body = %v", h.last().body)
		}

		h.reset(http.StatusNoContent, "")
		if err := client.DeleteKanbanBoard(ctx, sdkKanbanWS, sdkKanbanBoard); err != nil {
			t.Fatal(err)
		}
		if c := h.last(); c.method != http.MethodDelete || c.path != base+"/boards/"+sdkKanbanBoard || c.hasBody {
			t.Errorf("delete board = %s %s hasBody=%v", c.method, c.path, c.hasBody)
		}
	})

	t.Run("Card create update move delete", func(t *testing.T) {
		h.reset(http.StatusCreated, `{"card":`+cardJSON+`,"cardsRevision":6}`)
		res, err := client.CreateKanbanCard(ctx, sdkKanbanWS, sdkKanbanBoard, sdk.KanbanCardStatusDoing, "T", "")
		if err != nil || res.CardsRevision != 6 || res.Card.ID != protocol.ID(sdkKanbanCard) {
			t.Fatalf("CreateKanbanCard = %+v, %v", res, err)
		}
		if c := h.last(); c.method != http.MethodPost || c.path != base+"/boards/"+sdkKanbanBoard+"/cards" ||
			!reflect.DeepEqual(c.body, map[string]any{"status": "doing", "title": "T", "notes": ""}) {
			t.Errorf("create card = %s %s %v", c.method, c.path, c.body)
		}

		h.reset(http.StatusOK, `{"card":`+cardJSON+`,"cardsRevision":7}`)
		status := sdk.KanbanCardStatusDone
		if _, err := client.UpdateKanbanCard(ctx, sdkKanbanWS, sdkKanbanBoard, sdkKanbanCard, 1, nil, nil, &status); err != nil {
			t.Fatal(err)
		}
		if c := h.last(); c.method != http.MethodPatch || c.path != base+"/boards/"+sdkKanbanBoard+"/cards/"+sdkKanbanCard ||
			!reflect.DeepEqual(c.body, map[string]any{"baseRevision": float64(1), "status": "done"}) {
			t.Errorf("update card = %s %s %v", c.method, c.path, c.body)
		}

		h.reset(http.StatusOK, `{"card":`+cardJSON+`,"cardsRevision":8}`)
		if _, err := client.MoveKanbanCard(ctx, sdkKanbanWS, sdkKanbanBoard, sdkKanbanCard, 8, sdk.KanbanCardStatusTodo, nil); err != nil {
			t.Fatal(err)
		}
		if c := h.last(); c.path != base+"/boards/"+sdkKanbanBoard+"/cards/"+sdkKanbanCard+"/move" ||
			!reflect.DeepEqual(c.body, map[string]any{"baseCardsRevision": float64(8), "status": "todo"}) {
			t.Errorf("move nil = %s %v", c.path, c.body)
		}

		h.reset(http.StatusOK, `{"card":`+cardJSON+`,"cardsRevision":9}`)
		before := sdkKanbanCard
		if _, err := client.MoveKanbanCard(ctx, sdkKanbanWS, sdkKanbanBoard, sdkKanbanCard, 9, sdk.KanbanCardStatusDoing, &before); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(h.last().body, map[string]any{"baseCardsRevision": float64(9), "status": "doing", "beforeCardID": before}) {
			t.Errorf("move set body = %v", h.last().body)
		}

		h.reset(http.StatusNoContent, "")
		if err := client.DeleteKanbanCard(ctx, sdkKanbanWS, sdkKanbanBoard, sdkKanbanCard, 44); err != nil {
			t.Fatal(err)
		}
		if c := h.last(); c.method != http.MethodDelete || c.path != base+"/boards/"+sdkKanbanBoard+"/cards/"+sdkKanbanCard || c.query.Get("baseRevision") != "44" {
			t.Errorf("delete card = %s %s query=%v", c.method, c.path, c.query)
		}
	})

	t.Run("SearchKanbanCards encodes q and defaults", func(t *testing.T) {
		h.reset(http.StatusOK, `{"items":[{"card":`+cardJSON+`,"boardName":"Sprint"}]}`)
		res, err := client.SearchKanbanCards(ctx, sdkKanbanWS, "a b%中文", false, "", 0)
		if err != nil || len(res.Items) != 1 || res.Items[0].BoardName != "Sprint" {
			t.Fatalf("SearchKanbanCards = %+v, %v", res, err)
		}
		call := h.last()
		if call.method != http.MethodGet || call.path != base+"/cards/search" {
			t.Fatalf("search call = %s %s", call.method, call.path)
		}
		if call.query.Get("q") != "a b%中文" || call.query.Get("includeArchived") != "false" || call.query.Has("limit") {
			t.Errorf("search query = %v", call.query)
		}
	})
}

// TestSDKKanbanErrorsMapToPublicAPIError proves a 409 Error envelope from a
// kanban route becomes *sdk.APIError with its typed Code, and that unconnected
// calls refuse before touching the network.
func TestSDKKanbanErrorsMapToPublicAPIError(t *testing.T) {
	t.Parallel()

	h := &sdkKanbanHandler{}
	transport := clientkit.NewHandlerTransport(h)
	t.Cleanup(func() { _ = transport.Close() })
	unconnected, err := sdk.NewClient(sdk.Config{Transport: transport, Token: sdk.StaticToken("t")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unconnected.Close() }()
	if _, err := unconnected.ListKanbanBoards(context.Background(), sdkKanbanWS, false, "", 0); !errors.Is(err, sdk.ErrNotConnected) {
		t.Errorf("unconnected ListKanbanBoards err = %v, want ErrNotConnected", err)
	}

	client := newKanbanSDKClient(t, h)
	h.reset(http.StatusConflict, `{"error":{"type":"conflict","code":"kanban_card_conflict","message":"card revision mismatch","status":409}}`)
	_, err = client.UpdateKanbanCard(context.Background(), sdkKanbanWS, sdkKanbanBoard, sdkKanbanCard, 99, nil, nil, nil)
	var apiErr *sdk.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v, want *sdk.APIError", err)
	}
	if apiErr.Status != http.StatusConflict || apiErr.Code != "kanban_card_conflict" {
		t.Errorf("apiErr = %+v", apiErr)
	}

	h.reset(http.StatusConflict, `{"error":{"type":"conflict","code":"kanban_card_conflict","message":"delete conflict","status":409}}`)
	err = client.DeleteKanbanCard(context.Background(), sdkKanbanWS, sdkKanbanBoard, sdkKanbanCard, 99)
	apiErr = nil
	if !errors.As(err, &apiErr) || apiErr.Code != "kanban_card_conflict" {
		t.Errorf("DeleteKanbanCard err = %v (apiErr=%+v), want kanban_card_conflict", err, apiErr)
	}
}
