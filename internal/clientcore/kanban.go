package clientcore

import (
	"context"
	"errors"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// Kanban aliases let both shells read and mutate boards without importing
// protocol (ADR-0007). Note KanbanBoard.ID and KanbanCard.ID remain
// protocol.ID values, just like clientcore.Workspace.ID; convert with string().
type (
	// KanbanCardStatus is one board column status.
	KanbanCardStatus = protocol.KanbanCardStatus
	// KanbanBoard is one kanban board.
	KanbanBoard = protocol.KanbanBoard
	// KanbanCard is one card on a kanban board.
	KanbanCard = protocol.KanbanCard
	// KanbanCardSearchHit is one search result with its parent board facts.
	KanbanCardSearchHit = protocol.KanbanCardSearchHit
)

const (
	// KanbanCardStatusTodo is the todo column.
	KanbanCardStatusTodo = protocol.KanbanCardStatusTodo
	// KanbanCardStatusDoing is the doing column.
	KanbanCardStatusDoing = protocol.KanbanCardStatusDoing
	// KanbanCardStatusDone is the done column.
	KanbanCardStatusDone = protocol.KanbanCardStatusDone
)

// KanbanStamp advances on kanban.changed and on feed reconnect/server restart.
func (s *ServerCore) KanbanStamp() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.kanbanStamp
}

// SupportsKanban reports whether the connected server advertises the kanban
// capability.
func (s *ServerCore) SupportsKanban() bool {
	conn := s.Connection()
	return conn != nil && conn.Has(protocol.CapabilityKanban)
}

// ListKanbanBoards pages a workspace's boards and returns the next cursor.
func (s *ServerCore) ListKanbanBoards(ctx context.Context, workspaceID string, includeArchived bool, cursor string, limit int) ([]KanbanBoard, string, error) {
	list, err := s.Connection().ListKanbanBoards(ctx, protocol.ID(workspaceID), includeArchived, cursor, limit)
	if err != nil {
		return nil, "", err
	}
	return append([]KanbanBoard{}, list.Items...), list.NextCursor.Or(""), nil
}

// CreateKanbanBoard creates one board in a workspace.
func (s *ServerCore) CreateKanbanBoard(ctx context.Context, workspaceID, name string) (*KanbanBoard, error) {
	return s.Connection().CreateKanbanBoard(ctx, protocol.ID(workspaceID), name)
}

// GetKanbanBoard reads one board and its cards.
func (s *ServerCore) GetKanbanBoard(ctx context.Context, workspaceID, boardID string) (*KanbanBoard, []KanbanCard, error) {
	detail, err := s.Connection().GetKanbanBoard(ctx, protocol.ID(workspaceID), protocol.ID(boardID))
	if err != nil {
		return nil, nil, err
	}
	board := detail.Board
	return &board, append([]KanbanCard{}, detail.Cards...), nil
}

// UpdateKanbanBoard renames, archives, or unarchives a board under baseRevision.
func (s *ServerCore) UpdateKanbanBoard(ctx context.Context, workspaceID, boardID string, baseRevision int64, name *string, archived *bool) (*KanbanBoard, error) {
	req := &protocol.UpdateKanbanBoardRequest{BaseRevision: baseRevision}
	if name != nil {
		req.Name = protocol.NewOptString(*name)
	}
	if archived != nil {
		req.Archived = protocol.NewOptBool(*archived)
	}
	return s.Connection().UpdateKanbanBoard(ctx, protocol.ID(workspaceID), protocol.ID(boardID), req)
}

// DeleteKanbanBoard permanently deletes a board and its cards.
func (s *ServerCore) DeleteKanbanBoard(ctx context.Context, workspaceID, boardID string) error {
	return s.Connection().DeleteKanbanBoard(ctx, protocol.ID(workspaceID), protocol.ID(boardID))
}

// CreateKanbanCard inserts one card at the top of a column and returns the new card and
// board cardsRevision.
func (s *ServerCore) CreateKanbanCard(ctx context.Context, workspaceID, boardID string, status KanbanCardStatus, title, notes string) (*KanbanCard, int64, error) {
	res, err := s.Connection().CreateKanbanCard(ctx, protocol.ID(workspaceID), protocol.ID(boardID), &protocol.CreateKanbanCardRequest{
		Status: status,
		Title:  title,
		Notes:  protocol.NewOptString(notes),
	})
	if err != nil {
		return nil, 0, err
	}
	card := res.Card
	return &card, res.CardsRevision, nil
}

// UpdateKanbanCard edits a card under baseRevision; nil pointers leave that
// field unchanged on the server.
func (s *ServerCore) UpdateKanbanCard(ctx context.Context, workspaceID, boardID, cardID string, baseRevision int64, title, notes *string, status *KanbanCardStatus) (*KanbanCard, int64, error) {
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
	res, err := s.Connection().UpdateKanbanCard(ctx, protocol.ID(workspaceID), protocol.ID(boardID), protocol.ID(cardID), req)
	if err != nil {
		return nil, 0, err
	}
	card := res.Card
	return &card, res.CardsRevision, nil
}

// MoveKanbanCard moves or reorders a card under baseCardsRevision. A nil
// beforeCardID moves the card to the end of its column.
func (s *ServerCore) MoveKanbanCard(ctx context.Context, workspaceID, boardID, cardID string, baseCardsRevision int64, status KanbanCardStatus, beforeCardID *string) (*KanbanCard, int64, error) {
	req := &protocol.MoveKanbanCardRequest{
		BaseCardsRevision: baseCardsRevision,
		Status:            status,
	}
	if beforeCardID != nil {
		req.BeforeCardID = protocol.NewOptID(protocol.ID(*beforeCardID))
	}
	res, err := s.Connection().MoveKanbanCard(ctx, protocol.ID(workspaceID), protocol.ID(boardID), protocol.ID(cardID), req)
	if err != nil {
		return nil, 0, err
	}
	card := res.Card
	return &card, res.CardsRevision, nil
}

// DeleteKanbanCard deletes one card guarded by its base revision.
func (s *ServerCore) DeleteKanbanCard(ctx context.Context, workspaceID, boardID, cardID string, baseRevision int64) error {
	return s.Connection().DeleteKanbanCard(ctx, protocol.ID(workspaceID), protocol.ID(boardID), protocol.ID(cardID), baseRevision)
}

// SearchKanbanCards searches cards across a workspace's boards and returns
// the next cursor.
func (s *ServerCore) SearchKanbanCards(ctx context.Context, workspaceID, query string, includeArchived bool, cursor string, limit int) ([]KanbanCardSearchHit, string, error) {
	res, err := s.Connection().SearchKanbanCards(ctx, protocol.ID(workspaceID), query, includeArchived, cursor, limit)
	if err != nil {
		return nil, "", err
	}
	return append([]KanbanCardSearchHit{}, res.Items...), res.NextCursor.Or(""), nil
}

// KanbanErrorCode extracts the typed server error code from a kanban call
// error, or "" when err is not a typed server error.
func KanbanErrorCode(err error) string {
	if err == nil {
		return ""
	}
	var apiErr *clientkit.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Code
	}
	if genErr, ok := clientkit.APIErrorFromGenerated(err); ok {
		return genErr.Code
	}
	return ""
}

// KanbanErrorCode extracts the typed server error code for this server.
func (s *ServerCore) KanbanErrorCode(err error) string {
	return KanbanErrorCode(err)
}

// KanbanHTTPStatus extracts the HTTP status from a typed server error, or 0.
func KanbanHTTPStatus(err error) int {
	if err == nil {
		return 0
	}
	var apiErr *clientkit.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Status
	}
	if genErr, ok := clientkit.APIErrorFromGenerated(err); ok {
		return genErr.Status
	}
	return 0
}
