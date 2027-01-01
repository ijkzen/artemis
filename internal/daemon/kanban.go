package daemon

import (
	"context"
	"errors"
	"net/http"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// Project kanban HTTP surface (docs/spec/kanban.md, ADR-0044).
// Boards and cards are project-owned rows in state.Store, never session event
// projections. Every successful real mutation publishes one transient
// kanban.changed event after the store transaction has committed, with the
// workspace ID on the envelope and no session ID; clients re-read through
// KanbanStamp + FetchGate.

func toProtocolKanbanBoard(b *state.KanbanBoard) protocol.KanbanBoard {
	out := protocol.KanbanBoard{
		ID:            protocol.ID(b.ID),
		WorkspaceID:   protocol.ID(b.WorkspaceID),
		Name:          b.Name,
		Revision:      b.Revision,
		CardsRevision: b.CardsRevision,
		Created:       b.CreatedMs,
		Updated:       b.UpdatedMs,
	}
	if b.ArchivedAt != nil {
		out.ArchivedAt = protocol.NewOptInt64(*b.ArchivedAt)
	}
	return out
}

func toProtocolKanbanCard(c *state.KanbanCard) protocol.KanbanCard {
	return protocol.KanbanCard{
		ID:       protocol.ID(c.ID),
		BoardID:  protocol.ID(c.BoardID),
		Status:   protocol.KanbanCardStatus(c.Status),
		Title:    c.Title,
		Notes:    c.Notes,
		Position: c.Position,
		Revision: c.Revision,
		Created:  c.CreatedMs,
		Updated:  c.UpdatedMs,
	}
}

func toProtocolKanbanMutation(res *state.KanbanCardMutation) *protocol.KanbanCardMutationResponse {
	card := toProtocolKanbanCard(&res.Card)
	return &protocol.KanbanCardMutationResponse{
		Card:          card,
		CardsRevision: res.CardsRevision,
	}
}

func kanbanStoreError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, state.ErrNotFound):
		return apierr.New(http.StatusNotFound, apierr.TypeNotFound,
			"workspace_not_found", "workspace not found")
	case errors.Is(err, state.ErrWorkspaceManaged):
		return managedWorkspaceError()
	case errors.Is(err, state.ErrKanbanBoardNotFound):
		return apierr.New(http.StatusNotFound, apierr.TypeNotFound,
			"kanban_board_not_found", "kanban board not found")
	case errors.Is(err, state.ErrKanbanCardNotFound):
		return apierr.New(http.StatusNotFound, apierr.TypeNotFound,
			"kanban_card_not_found", "kanban card not found")
	case errors.Is(err, state.ErrKanbanBoardConflict):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"kanban_board_conflict", "the kanban board changed since it was read")
	case errors.Is(err, state.ErrKanbanCardConflict):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"kanban_card_conflict", "the kanban card changed since it was read")
	case errors.Is(err, state.ErrKanbanOrderConflict):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"kanban_order_conflict", "the kanban card order changed since it was read")
	case errors.Is(err, state.ErrKanbanBoardArchived):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"kanban_board_archived", "the kanban board is archived")
	case errors.Is(err, state.ErrKanbanInvalidCursor):
		return invalidCursor()
	case errors.Is(err, state.ErrKanbanInvalidInput):
		return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_params", "invalid kanban parameters")
	default:
		// Store errors carry IDs or static field labels only, never card text.
		return err
	}
}

func (h *Handler) publishKanbanChanged(workspaceID, boardID string) {
	if h.publish != nil {
		h.publish(protocol.EventKanbanChanged, "", workspaceID,
			&protocol.KanbanChangedData{BoardID: boardID})
	}
}

func (h *Handler) ListKanbanBoards(ctx context.Context, params protocol.ListKanbanBoardsParams) (*protocol.KanbanBoardList, error) {
	workspaceID := string(params.ID)
	boards, next, err := h.store.ListKanbanBoards(ctx, workspaceID,
		params.IncludeArchived.Or(false), params.Cursor.Or(""), params.Limit.Or(defaultPageLimit))
	if err != nil {
		return nil, kanbanStoreError(err)
	}
	items := make([]protocol.KanbanBoard, 0, len(boards))
	for i := range boards {
		items = append(items, toProtocolKanbanBoard(&boards[i]))
	}
	out := &protocol.KanbanBoardList{Items: items}
	if next != "" {
		out.NextCursor = protocol.NewOptString(next)
	}
	return out, nil
}

func (h *Handler) CreateKanbanBoard(ctx context.Context, req *protocol.CreateKanbanBoardRequest, params protocol.CreateKanbanBoardParams) (*protocol.KanbanBoard, error) {
	workspaceID := string(params.ID)
	board, err := h.store.CreateKanbanBoard(ctx, workspaceID, state.KanbanBoardCreate{Name: req.Name})
	if err != nil {
		return nil, kanbanStoreError(err)
	}
	h.publishKanbanChanged(workspaceID, board.ID)
	out := toProtocolKanbanBoard(board)
	return &out, nil
}

func (h *Handler) GetKanbanBoard(ctx context.Context, params protocol.GetKanbanBoardParams) (*protocol.KanbanBoardDetail, error) {
	board, cards, err := h.store.GetKanbanBoard(ctx, string(params.ID), string(params.BoardID))
	if err != nil {
		return nil, kanbanStoreError(err)
	}
	items := make([]protocol.KanbanCard, 0, len(cards))
	for i := range cards {
		items = append(items, toProtocolKanbanCard(&cards[i]))
	}
	return &protocol.KanbanBoardDetail{
		Board: toProtocolKanbanBoard(board),
		Cards: items,
	}, nil
}

func (h *Handler) UpdateKanbanBoard(ctx context.Context, req *protocol.UpdateKanbanBoardRequest, params protocol.UpdateKanbanBoardParams) (*protocol.KanbanBoard, error) {
	workspaceID := string(params.ID)
	update := state.KanbanBoardUpdate{BaseRevision: req.BaseRevision}
	if v, ok := req.Name.Get(); ok {
		update.Name = &v
	}
	if v, ok := req.Archived.Get(); ok {
		update.Archived = &v
	}
	board, err := h.store.UpdateKanbanBoard(ctx, workspaceID, string(params.BoardID), update)
	if err != nil {
		return nil, kanbanStoreError(err)
	}
	// A real change increments revision by exactly one from baseRevision; a
	// no-op returns baseRevision unchanged and must not emit an event.
	if board.Revision != req.BaseRevision {
		h.publishKanbanChanged(workspaceID, board.ID)
	}
	out := toProtocolKanbanBoard(board)
	return &out, nil
}

func (h *Handler) DeleteKanbanBoard(ctx context.Context, params protocol.DeleteKanbanBoardParams) error {
	workspaceID := string(params.ID)
	boardID := string(params.BoardID)
	if err := h.store.DeleteKanbanBoard(ctx, workspaceID, boardID); err != nil {
		return kanbanStoreError(err)
	}
	h.publishKanbanChanged(workspaceID, boardID)
	return nil
}

func (h *Handler) CreateKanbanCard(ctx context.Context, req *protocol.CreateKanbanCardRequest, params protocol.CreateKanbanCardParams) (*protocol.KanbanCardMutationResponse, error) {
	workspaceID := string(params.ID)
	boardID := string(params.BoardID)
	notes := ""
	if v, ok := req.Notes.Get(); ok {
		notes = v
	}
	res, err := h.store.CreateKanbanCard(ctx, workspaceID, boardID, state.KanbanCardCreate{
		Status: state.KanbanStatus(req.Status),
		Title:  req.Title,
		Notes:  notes,
	})
	if err != nil {
		return nil, kanbanStoreError(err)
	}
	h.publishKanbanChanged(workspaceID, boardID)
	return toProtocolKanbanMutation(res), nil
}

func (h *Handler) UpdateKanbanCard(ctx context.Context, req *protocol.UpdateKanbanCardRequest, params protocol.UpdateKanbanCardParams) (*protocol.KanbanCardMutationResponse, error) {
	workspaceID := string(params.ID)
	boardID := string(params.BoardID)
	update := state.KanbanCardUpdate{BaseRevision: req.BaseRevision}
	if v, ok := req.Title.Get(); ok {
		update.Title = &v
	}
	if v, ok := req.Notes.Get(); ok {
		update.Notes = &v
	}
	if v, ok := req.Status.Get(); ok {
		s := state.KanbanStatus(v)
		update.Status = &s
	}
	res, err := h.store.UpdateKanbanCard(ctx, workspaceID, boardID, string(params.CardID), update)
	if err != nil {
		return nil, kanbanStoreError(err)
	}
	if res.Card.Revision != req.BaseRevision {
		h.publishKanbanChanged(workspaceID, boardID)
	}
	return toProtocolKanbanMutation(res), nil
}

func (h *Handler) DeleteKanbanCard(ctx context.Context, params protocol.DeleteKanbanCardParams) error {
	workspaceID := string(params.ID)
	boardID := string(params.BoardID)
	if err := h.store.DeleteKanbanCard(ctx, workspaceID, boardID, string(params.CardID), params.BaseRevision); err != nil {
		return kanbanStoreError(err)
	}
	h.publishKanbanChanged(workspaceID, boardID)
	return nil
}

func (h *Handler) MoveKanbanCard(ctx context.Context, req *protocol.MoveKanbanCardRequest, params protocol.MoveKanbanCardParams) (*protocol.KanbanCardMutationResponse, error) {
	workspaceID := string(params.ID)
	boardID := string(params.BoardID)
	move := state.KanbanCardMove{
		BaseCardsRevision: req.BaseCardsRevision,
		Status:            state.KanbanStatus(req.Status),
	}
	if id, ok := req.BeforeCardID.Get(); ok {
		s := string(id)
		move.BeforeCardID = &s
	}
	res, err := h.store.MoveKanbanCard(ctx, workspaceID, boardID, string(params.CardID), move)
	if err != nil {
		return nil, kanbanStoreError(err)
	}
	// No-op moves leave cardsRevision unchanged.
	if res.CardsRevision != req.BaseCardsRevision {
		h.publishKanbanChanged(workspaceID, boardID)
	}
	return toProtocolKanbanMutation(res), nil
}

func (h *Handler) SearchKanbanCards(ctx context.Context, params protocol.SearchKanbanCardsParams) (*protocol.KanbanCardSearchResponse, error) {
	hits, next, err := h.store.SearchKanbanCards(ctx, string(params.ID), params.Q,
		params.IncludeArchived.Or(false), params.Cursor.Or(""), params.Limit.Or(defaultPageLimit))
	if err != nil {
		return nil, kanbanStoreError(err)
	}
	items := make([]protocol.KanbanCardSearchHit, 0, len(hits))
	for i := range hits {
		hit := protocol.KanbanCardSearchHit{
			Card:      toProtocolKanbanCard(&hits[i].Card),
			BoardName: hits[i].BoardName,
		}
		if hits[i].BoardArchivedAt != nil {
			hit.BoardArchivedAt = protocol.NewOptInt64(*hits[i].BoardArchivedAt)
		}
		items = append(items, hit)
	}
	out := &protocol.KanbanCardSearchResponse{Items: items}
	if next != "" {
		out.NextCursor = protocol.NewOptString(next)
	}
	return out, nil
}
