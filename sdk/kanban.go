package sdk

import (
	"context"

	"github.com/ijkzen/artemis/protocol"
)

// Kanban types are aliases of the wire types so callers can use either the
// sdk or protocol spelling interchangeably.
type (
	// KanbanCardStatus is one board column status.
	KanbanCardStatus = protocol.KanbanCardStatus
	// KanbanBoard is one kanban board.
	KanbanBoard = protocol.KanbanBoard
	// KanbanCard is one card on a kanban board.
	KanbanCard = protocol.KanbanCard
)

const (
	// KanbanCardStatusTodo is the todo column.
	KanbanCardStatusTodo = protocol.KanbanCardStatusTodo
	// KanbanCardStatusDoing is the doing column.
	KanbanCardStatusDoing = protocol.KanbanCardStatusDoing
	// KanbanCardStatusDone is the done column.
	KanbanCardStatusDone = protocol.KanbanCardStatusDone
)

// ListKanbanBoards pages a workspace's boards. A non-positive limit uses the
// server's default page size.
func (c *Client) ListKanbanBoards(ctx context.Context, workspaceID string, includeArchived bool, cursor string, limit int) (*protocol.KanbanBoardList, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	params := protocol.ListKanbanBoardsParams{
		ID:              protocol.ID(workspaceID),
		IncludeArchived: protocol.NewOptBool(includeArchived),
	}
	if cursor != "" {
		params.Cursor = protocol.NewOptString(cursor)
	}
	if limit > 0 {
		params.Limit = protocol.NewOptInt(limit)
	}
	res, err := api.ListKanbanBoards(ctx, params)
	return res, publicError(err)
}

// CreateKanbanBoard creates one board in a workspace.
func (c *Client) CreateKanbanBoard(ctx context.Context, workspaceID, name string) (*protocol.KanbanBoard, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	res, err := api.CreateKanbanBoard(ctx, &protocol.CreateKanbanBoardRequest{Name: name}, protocol.CreateKanbanBoardParams{ID: protocol.ID(workspaceID)})
	return res, publicError(err)
}

// GetKanbanBoard reads one board and its cards.
func (c *Client) GetKanbanBoard(ctx context.Context, workspaceID, boardID string) (*protocol.KanbanBoardDetail, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	res, err := api.GetKanbanBoard(ctx, protocol.GetKanbanBoardParams{ID: protocol.ID(workspaceID), BoardID: protocol.ID(boardID)})
	return res, publicError(err)
}

// UpdateKanbanBoard renames, archives, or unarchives a board under baseRevision.
func (c *Client) UpdateKanbanBoard(ctx context.Context, workspaceID, boardID string, baseRevision int64, name *string, archived *bool) (*protocol.KanbanBoard, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	req := &protocol.UpdateKanbanBoardRequest{BaseRevision: baseRevision}
	if name != nil {
		req.Name = protocol.NewOptString(*name)
	}
	if archived != nil {
		req.Archived = protocol.NewOptBool(*archived)
	}
	res, err := api.UpdateKanbanBoard(ctx, req, protocol.UpdateKanbanBoardParams{ID: protocol.ID(workspaceID), BoardID: protocol.ID(boardID)})
	return res, publicError(err)
}

// DeleteKanbanBoard permanently deletes a board and its cards.
func (c *Client) DeleteKanbanBoard(ctx context.Context, workspaceID, boardID string) error {
	api, err := c.generated()
	if err != nil {
		return err
	}
	return publicError(api.DeleteKanbanBoard(ctx, protocol.DeleteKanbanBoardParams{ID: protocol.ID(workspaceID), BoardID: protocol.ID(boardID)}))
}

// CreateKanbanCard inserts one card at the top of a column on a board.
func (c *Client) CreateKanbanCard(ctx context.Context, workspaceID, boardID string, status KanbanCardStatus, title, notes string) (*protocol.KanbanCardMutationResponse, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	req := &protocol.CreateKanbanCardRequest{
		Status: status,
		Title:  title,
		Notes:  protocol.NewOptString(notes),
	}
	res, err := api.CreateKanbanCard(ctx, req, protocol.CreateKanbanCardParams{ID: protocol.ID(workspaceID), BoardID: protocol.ID(boardID)})
	return res, publicError(err)
}

// UpdateKanbanCard edits a card under baseRevision; nil pointers leave that
// field unchanged.
func (c *Client) UpdateKanbanCard(ctx context.Context, workspaceID, boardID, cardID string, baseRevision int64, title, notes *string, status *KanbanCardStatus) (*protocol.KanbanCardMutationResponse, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	req := &protocol.UpdateKanbanCardRequest{BaseRevision: baseRevision}
	if title != nil {
		req.Title = protocol.NewOptString(*title)
	}
	if notes != nil {
		req.Notes = protocol.NewOptString(*notes)
	}
	if status != nil {
		req.Status = protocol.NewOptKanbanCardStatus(*status)
	}
	res, err := api.UpdateKanbanCard(ctx, req, protocol.UpdateKanbanCardParams{
		ID: protocol.ID(workspaceID), BoardID: protocol.ID(boardID), CardID: protocol.ID(cardID),
	})
	return res, publicError(err)
}

// MoveKanbanCard moves or reorders a card under baseCardsRevision. A nil
// beforeCardID moves the card to the end of its column.
func (c *Client) MoveKanbanCard(ctx context.Context, workspaceID, boardID, cardID string, baseCardsRevision int64, status KanbanCardStatus, beforeCardID *string) (*protocol.KanbanCardMutationResponse, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	req := &protocol.MoveKanbanCardRequest{
		BaseCardsRevision: baseCardsRevision,
		Status:            status,
	}
	if beforeCardID != nil {
		req.BeforeCardID = protocol.NewOptID(protocol.ID(*beforeCardID))
	}
	res, err := api.MoveKanbanCard(ctx, req, protocol.MoveKanbanCardParams{
		ID: protocol.ID(workspaceID), BoardID: protocol.ID(boardID), CardID: protocol.ID(cardID),
	})
	return res, publicError(err)
}

// DeleteKanbanCard deletes one card guarded by its base revision.
func (c *Client) DeleteKanbanCard(ctx context.Context, workspaceID, boardID, cardID string, baseRevision int64) error {
	api, err := c.generated()
	if err != nil {
		return err
	}
	return publicError(api.DeleteKanbanCard(ctx, protocol.DeleteKanbanCardParams{
		ID: protocol.ID(workspaceID), BoardID: protocol.ID(boardID), CardID: protocol.ID(cardID),
		BaseRevision: baseRevision,
	}))
}

// SearchKanbanCards searches cards across a workspace's boards. A
// non-positive limit uses the server's default page size.
func (c *Client) SearchKanbanCards(ctx context.Context, workspaceID, query string, includeArchived bool, cursor string, limit int) (*protocol.KanbanCardSearchResponse, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	params := protocol.SearchKanbanCardsParams{
		ID:              protocol.ID(workspaceID),
		Q:               query,
		IncludeArchived: protocol.NewOptBool(includeArchived),
	}
	if cursor != "" {
		params.Cursor = protocol.NewOptString(cursor)
	}
	if limit > 0 {
		params.Limit = protocol.NewOptInt(limit)
	}
	res, err := api.SearchKanbanCards(ctx, params)
	return res, publicError(err)
}
