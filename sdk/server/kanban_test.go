package server_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
	"github.com/ijkzen/artemis/sdk/server"
)

// TestSDKKanbanEndToEndAgainstEmbeddedServer drives all ten SDK facade methods
// through the embedded server's real in-process HTTP transport, bearer
// middleware, ogen handlers, and SQLite store (not a hand-written fixture).
func TestSDKKanbanEndToEndAgainstEmbeddedServer(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	srv, err := server.Start(ctx, server.Options{
		StateDir:   t.TempDir(),
		ConfigHome: t.TempDir(),
		Home:       t.TempDir(),
		Logger:     quietLogger(),
	})
	if err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	client, err := srv.Client()
	if err != nil {
		t.Fatalf("srv.Client: %v", err)
	}

	hasCap := false
	for _, c := range client.Meta().Capabilities {
		if c == protocol.CapabilityKanban {
			hasCap = true
		}
	}
	if !hasCap {
		t.Fatalf("embedded server capabilities missing kanban: %v", client.Meta().Capabilities)
	}

	ws, err := client.CreateWorkspaceWith(ctx, sdk.CreateWorkspaceOptions{
		Roots: []string{}, Name: "SDK kanban project",
	})
	if err != nil {
		t.Fatalf("CreateWorkspaceWith: %v", err)
	}
	wsID := string(ws.ID)

	boards, err := client.ListKanbanBoards(ctx, wsID, false, "", 0)
	if err != nil || len(boards.Items) != 0 || boards.NextCursor.Set {
		t.Fatalf("initial list = %+v err=%v", boards, err)
	}

	b1, err := client.CreateKanbanBoard(ctx, wsID, "2026 十二月")
	if err != nil {
		t.Fatalf("CreateKanbanBoard b1: %v", err)
	}
	b2, err := client.CreateKanbanBoard(ctx, wsID, "2026 十二月")
	if err != nil {
		t.Fatalf("CreateKanbanBoard duplicate name must succeed: %v", err)
	}
	if b1.ID == b2.ID {
		t.Fatal("duplicate names returned identical board IDs")
	}

	c1, err := client.CreateKanbanCard(ctx, wsID, string(b1.ID), sdk.KanbanCardStatusTodo, "Write spec", "draft")
	if err != nil {
		t.Fatalf("CreateKanbanCard c1: %v", err)
	}
	c2, err := client.CreateKanbanCard(ctx, wsID, string(b1.ID), sdk.KanbanCardStatusTodo, "Build UI", "")
	if err != nil {
		t.Fatalf("CreateKanbanCard c2: %v", err)
	}

	detail, err := client.GetKanbanBoard(ctx, wsID, string(b1.ID))
	if err != nil || len(detail.Cards) != 2 || detail.Cards[0].ID != c2.Card.ID {
		t.Fatalf("GetKanbanBoard detail cards = %+v err=%v (want c2 first on top)", detail.Cards, err)
	}

	moved, err := client.MoveKanbanCard(ctx, wsID, string(b1.ID), string(c1.Card.ID), detail.Board.CardsRevision, sdk.KanbanCardStatusDoing, nil)
	if err != nil || moved.Card.Status != sdk.KanbanCardStatusDoing {
		t.Fatalf("MoveKanbanCard = %+v err=%v", moved, err)
	}
	if _, err := client.MoveKanbanCard(ctx, wsID, string(b1.ID), string(c1.Card.ID), detail.Board.CardsRevision, sdk.KanbanCardStatusDone, nil); err == nil {
		t.Fatal("stale baseCardsRevision move succeeded, want conflict")
	} else {
		var apiErr *sdk.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != 409 || apiErr.Code != "kanban_order_conflict" {
			t.Fatalf("stale move error = %#v, want *sdk.APIError 409 kanban_order_conflict", err)
		}
	}

	title := "Write approved spec"
	updated, err := client.UpdateKanbanCard(ctx, wsID, string(b1.ID), string(c1.Card.ID), moved.Card.Revision, &title, nil, nil)
	if err != nil || updated.Card.Title != title || updated.Card.Notes != "draft" {
		t.Fatalf("UpdateKanbanCard = %+v err=%v (notes must be preserved when nil)", updated, err)
	}

	archived := true
	archBoard, err := client.UpdateKanbanBoard(ctx, wsID, string(b1.ID), b1.Revision, nil, &archived)
	if err != nil || archBoard.ArchivedAt.Or(0) == 0 {
		t.Fatalf("archive board = %+v err=%v", archBoard, err)
	}
	defaultHits, err := client.SearchKanbanCards(ctx, wsID, "approved spec", false, "", 50)
	if err != nil || len(defaultHits.Items) != 0 {
		t.Fatalf("default search must exclude archived board: %+v err=%v", defaultHits, err)
	}
	allHits, err := client.SearchKanbanCards(ctx, wsID, "approved spec", true, "", 50)
	if err != nil || len(allHits.Items) != 1 || allHits.Items[0].BoardName != "2026 十二月" || !allHits.Items[0].BoardArchivedAt.Set {
		t.Fatalf("includeArchived search = %+v err=%v", allHits, err)
	}

	unarch := false
	if _, err := client.UpdateKanbanBoard(ctx, wsID, string(b1.ID), archBoard.Revision, nil, &unarch); err != nil {
		t.Fatalf("unarchive board: %v", err)
	}
	full, err := client.GetKanbanBoard(ctx, wsID, string(b1.ID))
	if err != nil {
		t.Fatalf("GetKanbanBoard detail before delete: %v", err)
	}
	var revOfC1 int64
	for _, card := range full.Cards {
		if card.ID == c1.Card.ID {
			revOfC1 = card.Revision
		}
	}
	if err := client.DeleteKanbanCard(ctx, wsID, string(b1.ID), string(c1.Card.ID), revOfC1); err != nil {
		t.Fatalf("DeleteKanbanCard: %v", err)
	}
	if err := client.DeleteKanbanBoard(ctx, wsID, string(b1.ID)); err != nil {
		t.Fatalf("DeleteKanbanBoard: %v", err)
	}
	if _, err := client.GetKanbanBoard(ctx, wsID, string(b1.ID)); err == nil {
		t.Fatal("deleted board still returned by GetKanbanBoard")
	}
}
