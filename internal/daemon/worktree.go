package daemon

import (
	"context"
	"errors"
	"net/http"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/worktree"
	"github.com/ijkzen/artemis/protocol"
)

// ListWorktrees implements GET /api/v1/worktrees.
func (h *Handler) ListWorktrees(ctx context.Context, params protocol.ListWorktreesParams) (*protocol.WorktreeList, error) {
	if h.worktrees == nil {
		return nil, worktreesUnavailable()
	}
	worktrees, err := h.worktrees.List(ctx, string(params.WorkspaceID.Or("")))
	if err != nil {
		return nil, err
	}
	list := &protocol.WorktreeList{Items: make([]protocol.Worktree, len(worktrees))}
	for i := range worktrees {
		list.Items[i] = *toWorktree(&worktrees[i])
	}
	return list, nil
}

// CreateWorktree implements POST /api/v1/worktrees.
func (h *Handler) CreateWorktree(ctx context.Context, req *protocol.CreateWorktreeRequest) (*protocol.Worktree, error) {
	if h.worktrees == nil {
		return nil, worktreesUnavailable()
	}
	created, err := h.worktrees.Create(ctx, string(req.WorkspaceID), req.Name, req.Base.Or(""))
	switch {
	case err == nil:
		return toWorktree(created), nil
	case errors.Is(err, state.ErrNotFound):
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	case errors.Is(err, worktree.ErrInvalidName):
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_name", "the worktree name is not valid")
	case errors.Is(err, worktree.ErrInvalidBase):
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_base", "the base is not a commit in this repository")
	case errors.Is(err, worktree.ErrNotGit):
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"unsupported", "the workspace is not a Git repository")
	case errors.Is(err, worktree.ErrRootInsideWorkspace):
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"worktree_root_inside_workspace", "the worktrees root is inside the workspace")
	case errors.Is(err, worktree.ErrNameExhausted):
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"name_exhausted", "no free name suffix remains")
	default:
		h.logger.ErrorContext(ctx, "daemon: create worktree", "workspace", req.WorkspaceID, "error", err)
		return nil, err
	}
}

// DeleteWorktree implements DELETE /api/v1/worktrees/{id}.
func (h *Handler) DeleteWorktree(ctx context.Context, params protocol.DeleteWorktreeParams) error {
	if h.worktrees == nil {
		return worktreesUnavailable()
	}
	err := h.worktrees.Delete(ctx, string(params.ID), params.Force.Or(false))
	switch {
	case err == nil:
		return nil
	case errors.Is(err, state.ErrNotFound):
		return notFound(err, "worktree_not_found", "worktree not found")
	case errors.Is(err, worktree.ErrDirty):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"worktree_dirty", "the worktree has uncommitted changes; pass force to remove it")
	case errors.Is(err, worktree.ErrInUse):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"worktree_in_use", "a session is using the worktree; move it out first")
	case errors.Is(err, worktree.ErrNotGit):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"unsupported", "the workspace is not a Git repository")
	default:
		h.logger.ErrorContext(ctx, "daemon: delete worktree", "worktree", params.ID, "error", err)
		return err
	}
}

// MoveSession implements POST /api/v1/sessions/{id}/move. Only an idle session
// moves, and only inside its own workspace.
func (h *Handler) MoveSession(ctx context.Context, req *protocol.MoveSessionRequest, params protocol.MoveSessionParams) (*protocol.Session, error) {
	sessionID := string(params.ID)
	if _, err := h.store.GetSession(ctx, sessionID); err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	worktreeID := string(req.WorktreeID.Or(""))
	if worktreeID != "" {
		if _, err := h.store.GetWorktree(ctx, worktreeID); err != nil {
			return nil, notFound(err, "worktree_not_found", "worktree not found")
		}
	}
	session, err := h.store.MoveSession(ctx, sessionID, worktreeID)
	switch {
	case err == nil:
		return toSession(session), nil
	case errors.Is(err, state.ErrSessionBusy):
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"busy", "session has an active execution; interrupt it first")
	case errors.Is(err, state.ErrRevertStaged):
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"revert_staged", "a revert is staged; commit or clear it first")
	case errors.Is(err, state.ErrWorkspaceMismatch):
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"workspace_mismatch", "the worktree belongs to another workspace")
	case errors.Is(err, state.ErrWorktreeInUse):
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"worktree_in_use", "the worktree belongs to another session")
	case errors.Is(err, state.ErrWorktreeNotReady):
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"worktree_not_ready", "the worktree is not ready")
	case errors.Is(err, state.ErrWorktreeUnavailable):
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"worktree_unavailable", "the worktree directory is missing")
	case errors.Is(err, state.ErrNotFound):
		return nil, notFound(err, "session_not_found", "session not found")
	default:
		h.logger.ErrorContext(ctx, "daemon: move session", "session", sessionID, "error", err)
		return nil, err
	}
}

// worktreesUnavailable reports a server built without a worktree manager.
func worktreesUnavailable() error {
	return apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
		"worktrees_unavailable", "worktrees are not available in this build")
}

func toWorktree(w *state.Worktree) *protocol.Worktree {
	out := &protocol.Worktree{
		ID:          protocol.ID(w.ID),
		WorkspaceID: protocol.ID(w.WorkspaceID),
		Name:        w.Name,
		Path:        w.Path,
		Branch:      w.Branch,
		State:       protocol.WorktreeState(w.State),
		Created:     w.CreatedMs,
	}
	if w.SessionID != "" {
		out.SessionID = protocol.NewOptID(protocol.ID(w.SessionID))
	}
	if w.BaseRef != "" {
		out.BaseRef = protocol.NewOptString(w.BaseRef)
	}
	if w.RemovedMs != 0 {
		out.Removed = protocol.NewOptInt64(w.RemovedMs)
	}
	return out
}
