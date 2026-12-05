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

// StageRevert implements POST /api/v1/sessions/{id}/revert/stage.
func (h *Handler) StageRevert(ctx context.Context, req *protocol.RevertRequest, params protocol.StageRevertParams) (*protocol.Revert, error) {
	sessionID := string(params.ID)
	if _, err := h.store.GetSession(ctx, sessionID); err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	if h.runtime == nil {
		return nil, snapshotsDisabled()
	}
	if !h.runtime.Accepting() {
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"shutting_down", "the server is shutting down")
	}
	staged, err := h.runtime.StageRevert(ctx, sessionID, string(req.SnapshotID))
	if err != nil {
		return nil, h.revertError(err)
	}
	return toRevert(staged), nil
}

// CommitRevert implements POST /api/v1/sessions/{id}/revert/commit.
func (h *Handler) CommitRevert(ctx context.Context, req *protocol.RevertRequest, params protocol.CommitRevertParams) error {
	sessionID := string(params.ID)
	if _, err := h.store.GetSession(ctx, sessionID); err != nil {
		return notFound(err, "session_not_found", "session not found")
	}
	if h.runtime == nil {
		return snapshotsDisabled()
	}
	if !h.runtime.Accepting() {
		return apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"shutting_down", "the server is shutting down")
	}
	if err := h.runtime.CommitRevert(ctx, sessionID, string(req.SnapshotID)); err != nil {
		return h.revertError(err)
	}
	return nil
}

// ClearRevert implements DELETE /api/v1/sessions/{id}/revert. It is safe to
// repeat: clearing with nothing staged succeeds.
func (h *Handler) ClearRevert(ctx context.Context, params protocol.ClearRevertParams) error {
	sessionID := string(params.ID)
	if _, err := h.store.GetSession(ctx, sessionID); err != nil {
		return notFound(err, "session_not_found", "session not found")
	}
	if h.runtime == nil {
		return snapshotsDisabled()
	}
	if err := h.runtime.ClearRevert(ctx, sessionID); err != nil {
		return h.revertError(err)
	}
	return nil
}

// revertError maps the runtime's revert sentinels to the documented conflict
// codes. Anything else is unexpected and reaches NewError as a redacted 500.
func (h *Handler) revertError(err error) error {
	switch {
	case errors.Is(err, agent.ErrSnapshotNotFound):
		return apierr.New(http.StatusNotFound, apierr.TypeNotFound,
			"snapshot_not_found", "snapshot not found")
	case errors.Is(err, agent.ErrSnapshotsDisabled):
		return snapshotsDisabled()
	case errors.Is(err, agent.ErrSessionBusy):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"busy", "session has an active execution or compaction; interrupt it first")
	case errors.Is(err, agent.ErrRevertCrossesCompaction):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"crossing_compaction", "the boundary reaches before the newest compaction")
	case errors.Is(err, agent.ErrActiveChildren):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"active_children", "a subagent created after the boundary is still working")
	case errors.Is(err, agent.ErrRevertStaged):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"revert_staged", "a different revert is already staged")
	case errors.Is(err, agent.ErrRevertNotStaged):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"revert_not_staged", "no matching revert is staged")
	case errors.Is(err, state.ErrNotFound):
		return apierr.New(http.StatusNotFound, apierr.TypeNotFound,
			"session_not_found", "session not found")
	default:
		return err
	}
}

// snapshotsDisabled is the conflict for a session directory that is not a Git
// work tree.
func snapshotsDisabled() error {
	return apierr.New(http.StatusConflict, apierr.TypeConflict,
		"snapshots_disabled", "snapshots and revert are unavailable for this session directory")
}

// toRevert converts one staged revert to the wire shape.
func toRevert(staged *state.StagedRevert) *protocol.Revert {
	out := &protocol.Revert{
		SnapshotID: protocol.ID(staged.SnapshotID),
		Step:       staged.Step,
		Diff:       staged.Diff,
		Created:    staged.CreatedMs,
		Files:      make([]protocol.RevertFile, len(staged.Files)),
	}
	for i, file := range staged.Files {
		out.Files[i] = protocol.RevertFile{
			Path:   file.Path,
			Status: protocol.RevertFileStatus(file.Status),
		}
	}
	return out
}
