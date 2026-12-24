package daemon

import (
	"context"
	"net/http"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/protocol"
)

// BackgroundSession implements POST /api/v1/sessions/{id}/background. It moves
// blocking foreground shell and subagent tool calls to background without
// interrupting the session's execution, and is an idempotent no-op when the
// session has no blocking foreground work.
func (h *Handler) BackgroundSession(ctx context.Context, params protocol.BackgroundSessionParams) (*protocol.BackgroundSessionResult, error) {
	sessionID := string(params.ID)
	if _, err := h.store.GetSession(ctx, sessionID); err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	if h.runtime == nil || !h.runtime.Accepting() {
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"background_unavailable", "the session runtime is not accepting background controls")
	}
	items, err := h.runtime.BackgroundSession(ctx, sessionID)
	if err != nil {
		h.logger.ErrorContext(ctx, "daemon: background session", "session", sessionID, "error", err)
		return nil, err
	}
	if items == nil {
		items = []protocol.BackgroundWorkItem{}
	}
	return &protocol.BackgroundSessionResult{Items: items}, nil
}
