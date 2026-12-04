package daemon

import (
	"context"
	"errors"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// CreateSession implements POST /api/v1/sessions.
func (h *Handler) CreateSession(ctx context.Context, req *protocol.CreateSessionRequest) (*protocol.Session, error) {
	session, err := h.store.CreateSession(ctx, string(req.WorkspaceID), req.Title.Or(""))
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	return toSession(session), nil
}

// ListSessions implements GET /api/v1/sessions.
func (h *Handler) ListSessions(ctx context.Context, params protocol.ListSessionsParams) (*protocol.SessionList, error) {
	sessions, next, err := h.store.ListSessions(ctx,
		string(params.WorkspaceID.Or("")), params.Cursor.Or(""), params.Limit.Or(defaultPageLimit))
	if errors.Is(err, state.ErrInvalidCursor) {
		return nil, invalidCursor()
	}
	if err != nil {
		return nil, err
	}
	list := &protocol.SessionList{Items: make([]protocol.Session, len(sessions))}
	for i := range sessions {
		list.Items[i] = *toSession(&sessions[i])
	}
	if next != "" {
		list.NextCursor = protocol.NewOptString(next)
	}
	return list, nil
}

// GetSession implements GET /api/v1/sessions/{id}.
func (h *Handler) GetSession(ctx context.Context, params protocol.GetSessionParams) (*protocol.Session, error) {
	session, err := h.store.GetSession(ctx, string(params.ID))
	if err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	return toSession(session), nil
}

// UpdateSession implements PATCH /api/v1/sessions/{id}.
func (h *Handler) UpdateSession(ctx context.Context, req *protocol.UpdateSessionRequest, params protocol.UpdateSessionParams) (*protocol.Session, error) {
	session, err := h.store.RenameSession(ctx, string(params.ID), req.Title)
	if err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	return toSession(session), nil
}

// DeleteSession implements DELETE /api/v1/sessions/{id}.
func (h *Handler) DeleteSession(ctx context.Context, params protocol.DeleteSessionParams) error {
	if err := h.store.DeleteSession(ctx, string(params.ID)); err != nil {
		return notFound(err, "session_not_found", "session not found")
	}
	return nil
}

// GetSessionSync implements GET /api/v1/sessions/{id}/sync.
func (h *Handler) GetSessionSync(ctx context.Context, params protocol.GetSessionSyncParams) (*protocol.SessionSync, error) {
	session, watermark, err := h.store.SessionSync(ctx, string(params.ID))
	if err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	return &protocol.SessionSync{Session: *toSession(session), Watermark: watermark}, nil
}

func toSession(s *state.Session) *protocol.Session {
	return &protocol.Session{
		ID:          protocol.ID(s.ID),
		WorkspaceID: protocol.ID(s.WorkspaceID),
		Directory:   s.Directory,
		Title:       s.Title,
		Status:      protocol.SessionStatus(s.Status),
		Created:     s.CreatedMs,
		Updated:     s.UpdatedMs,
	}
}
