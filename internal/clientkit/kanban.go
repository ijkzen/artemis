package clientkit

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/ijkzen/artemis/protocol"
)

// The kanban commands. Each mirrors one
// /api/v1/workspaces/{id}/kanban route; failures carry the server's typed
// *APIError so callers can branch on its code (kanban_board_conflict,
// kanban_card_conflict, kanban_order_conflict, kanban_board_archived).

func kanbanBoardsPath(workspaceID protocol.ID) string {
	return "/api/v1/workspaces/" + url.PathEscape(string(workspaceID)) + "/kanban/boards"
}

func kanbanBoardPath(workspaceID, boardID protocol.ID) string {
	return kanbanBoardsPath(workspaceID) + "/" + url.PathEscape(string(boardID))
}

func kanbanCardsPath(workspaceID, boardID protocol.ID) string {
	return kanbanBoardPath(workspaceID, boardID) + "/cards"
}

func kanbanCardPath(workspaceID, boardID, cardID protocol.ID) string {
	return kanbanCardsPath(workspaceID, boardID) + "/" + url.PathEscape(string(cardID))
}

func kanbanPageQuery(includeArchived bool, cursor string, limit int) url.Values {
	query := url.Values{}
	query.Set("includeArchived", strconv.FormatBool(includeArchived))
	if limit > 0 {
		query.Set("limit", strconv.Itoa(limit))
	} else {
		query.Set("limit", "50")
	}
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	return query
}

// ListKanbanBoards pages a workspace's boards, optionally including archived ones.
func (c *Connection) ListKanbanBoards(ctx context.Context, workspaceID protocol.ID, includeArchived bool, cursor string, limit int) (*protocol.KanbanBoardList, error) {
	var out protocol.KanbanBoardList
	path := kanbanBoardsPath(workspaceID) + "?" + kanbanPageQuery(includeArchived, cursor, limit).Encode()
	if err := c.sendJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateKanbanBoard creates one board in a workspace.
func (c *Connection) CreateKanbanBoard(ctx context.Context, workspaceID protocol.ID, name string) (*protocol.KanbanBoard, error) {
	var out protocol.KanbanBoard
	if err := c.sendJSON(ctx, http.MethodPost, kanbanBoardsPath(workspaceID), &protocol.CreateKanbanBoardRequest{Name: name}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetKanbanBoard reads one board and its cards.
func (c *Connection) GetKanbanBoard(ctx context.Context, workspaceID, boardID protocol.ID) (*protocol.KanbanBoardDetail, error) {
	var out protocol.KanbanBoardDetail
	if err := c.sendJSON(ctx, http.MethodGet, kanbanBoardPath(workspaceID, boardID), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateKanbanBoard renames, archives, or unarchives a board.
func (c *Connection) UpdateKanbanBoard(ctx context.Context, workspaceID, boardID protocol.ID, req *protocol.UpdateKanbanBoardRequest) (*protocol.KanbanBoard, error) {
	var out protocol.KanbanBoard
	if err := c.sendJSON(ctx, http.MethodPatch, kanbanBoardPath(workspaceID, boardID), req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteKanbanBoard permanently deletes a board and its cards.
func (c *Connection) DeleteKanbanBoard(ctx context.Context, workspaceID, boardID protocol.ID) error {
	return c.sendJSON(ctx, http.MethodDelete, kanbanBoardPath(workspaceID, boardID), nil, nil)
}

// CreateKanbanCard inserts one card at the top of a column on a board.
func (c *Connection) CreateKanbanCard(ctx context.Context, workspaceID, boardID protocol.ID, req *protocol.CreateKanbanCardRequest) (*protocol.KanbanCardMutationResponse, error) {
	var out protocol.KanbanCardMutationResponse
	if err := c.sendJSON(ctx, http.MethodPost, kanbanCardsPath(workspaceID, boardID), req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateKanbanCard edits a card's title, notes, or status.
func (c *Connection) UpdateKanbanCard(ctx context.Context, workspaceID, boardID, cardID protocol.ID, req *protocol.UpdateKanbanCardRequest) (*protocol.KanbanCardMutationResponse, error) {
	var out protocol.KanbanCardMutationResponse
	if err := c.sendJSON(ctx, http.MethodPatch, kanbanCardPath(workspaceID, boardID, cardID), req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MoveKanbanCard moves or reorders a card under optimistic card-list revision.
func (c *Connection) MoveKanbanCard(ctx context.Context, workspaceID, boardID, cardID protocol.ID, req *protocol.MoveKanbanCardRequest) (*protocol.KanbanCardMutationResponse, error) {
	var out protocol.KanbanCardMutationResponse
	if err := c.sendJSON(ctx, http.MethodPost, kanbanCardPath(workspaceID, boardID, cardID)+"/move", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteKanbanCard deletes one card guarded by its base revision.
func (c *Connection) DeleteKanbanCard(ctx context.Context, workspaceID, boardID, cardID protocol.ID, baseRevision int64) error {
	query := url.Values{}
	query.Set("baseRevision", strconv.FormatInt(baseRevision, 10))
	return c.sendJSON(ctx, http.MethodDelete, kanbanCardPath(workspaceID, boardID, cardID)+"?"+query.Encode(), nil, nil)
}

// SearchKanbanCards searches cards across a workspace's boards.
func (c *Connection) SearchKanbanCards(ctx context.Context, workspaceID protocol.ID, query string, includeArchived bool, cursor string, limit int) (*protocol.KanbanCardSearchResponse, error) {
	var out protocol.KanbanCardSearchResponse
	values := kanbanPageQuery(includeArchived, cursor, limit)
	values.Set("q", query)
	path := "/api/v1/workspaces/" + url.PathEscape(string(workspaceID)) + "/kanban/cards/search?" + values.Encode()
	if err := c.sendJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
