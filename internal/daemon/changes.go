package daemon

import (
	"context"
	"errors"
	"net/http"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// ListSessionChanges implements GET /api/v1/sessions/{id}/changes. It is a
// read-only diff against a snapshot baseline and appends no event.
func (h *Handler) ListSessionChanges(ctx context.Context, params protocol.ListSessionChangesParams) (*protocol.SessionChanges, error) {
	sessionID := string(params.ID)
	if _, err := h.store.GetSession(ctx, sessionID); err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	if h.runtime == nil {
		return nil, snapshotsDisabled()
	}
	scope := agent.ChangeScopeTurn
	if params.Scope.Set {
		switch params.Scope.Value {
		case protocol.ListSessionChangesScopeSession:
			scope = agent.ChangeScopeSession
		default:
			scope = agent.ChangeScopeTurn
		}
	}
	details, baselineID, err := h.runtime.SessionChanges(ctx, sessionID, scope)
	if err != nil {
		return nil, h.changesError(err)
	}
	out := &protocol.SessionChanges{
		Files: make([]protocol.SessionChangesFile, len(details)),
	}
	if baselineID != "" {
		out.BaseSnapshotID = protocol.NewOptID(protocol.ID(baselineID))
	}
	for i, detail := range details {
		out.Files[i] = protocol.SessionChangesFile{
			Path:    detail.Path,
			Status:  protocol.SessionChangesFileStatus(detail.Status),
			Added:   int64(detail.Added),
			Removed: int64(detail.Removed),
			Binary:  detail.Binary,
			Diff:    detail.Diff,
		}
	}
	return out, nil
}

// snapshotsDisabled is the conflict for a session directory that is not a Git
// work tree, or a server without a snapshot manager.
func snapshotsDisabled() error {
	return apierr.New(http.StatusConflict, apierr.TypeConflict,
		"snapshots_disabled", "snapshots are unavailable for this session directory")
}

// changesError maps the runtime's changes sentinels to the documented
// conflict and not-found codes. Anything else is unexpected and reaches
// NewError as a redacted 500.
func (h *Handler) changesError(err error) error {
	switch {
	case errors.Is(err, agent.ErrSnapshotsDisabled):
		return snapshotsDisabled()
	case errors.Is(err, state.ErrNotFound):
		return apierr.New(http.StatusNotFound, apierr.TypeNotFound,
			"session_not_found", "session not found")
	default:
		return err
	}
}
