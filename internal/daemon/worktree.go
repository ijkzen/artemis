package daemon

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"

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
	created, err := h.worktrees.Create(ctx, string(req.WorkspaceID), worktree.CreateOptions{
		Name: req.Name.Or(""),
		Base: req.Base.Or(""),
	})
	switch {
	case err == nil:
		return toWorktree(created.Worktree), nil
	case errors.Is(err, state.ErrNotFound):
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	case errors.Is(err, worktree.ErrUnbornHead):
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"unborn_head", "the repository HEAD has no commits; create an initial commit first")
	case errors.Is(err, worktree.ErrStartRefMissingSubdir):
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"start_ref_missing_subdir", "the selected base commit does not contain the workspace subdirectory")
	case errors.Is(err, worktree.ErrCopyFailed), errors.Is(err, worktree.ErrUnsafeInclude):
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"copy_failed", "copying .worktreeinclude files failed; nothing was kept")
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

// MoveSession implements POST /api/v1/sessions/{id}/move. Idle sessions move
// immediately (legacy worktreeID semantics preserved); sessions with a running
// execution register a durable move control that executes at the next safe Step
// boundary, announced by session.moved. Directory targets may live anywhere on
// the host as long as they canonicalize to an existing directory; subsequent
// tool calls reach them through the session's updated path jail trusted roots.
func (h *Handler) MoveSession(ctx context.Context, req *protocol.MoveSessionRequest, params protocol.MoveSessionParams) (*protocol.Session, error) {
	sessionID := string(params.ID)
	current, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	worktreeID := strings.TrimSpace(string(req.WorktreeID.Or("")))
	hasDirectory := req.Directory.Set
	directory := strings.TrimSpace(req.Directory.Or(""))
	if hasDirectory && directory == "" {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"destination_not_found", "directory must not be empty")
	}
	if worktreeID != "" && hasDirectory {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_move_target", "pass either worktreeID or directory, not both")
	}

	targetDir := ""
	var worktree *state.Worktree
	if worktreeID != "" {
		worktree, err = h.store.GetWorktree(ctx, worktreeID)
		if err != nil {
			return nil, notFound(err, "worktree_not_found", "worktree not found")
		}
		targetDir = worktree.Path
		if err := h.checkActiveWorktreeTarget(current, worktree); err != nil {
			return nil, h.mapMoveSessionError(ctx, sessionID, err)
		}
	} else if hasDirectory {
		targetDir, err = resolveMoveDirectory(current.Directory, directory)
		if err != nil {
			return nil, h.mapMoveSessionError(ctx, sessionID, err)
		}
	} else {
		workspace, wsErr := h.store.GetWorkspace(ctx, current.WorkspaceID)
		if wsErr != nil {
			return nil, h.mapMoveSessionError(ctx, sessionID, wsErr)
		}
		targetDir = workspace.Root
	}

	active := h.runtime != nil && h.runtime.Active(sessionID)
	if active {
		return h.registerMoveControl(ctx, sessionID, worktreeID, targetDir)
	}

	if !hasDirectory {
		// Legacy worktreeID (or bare {}) idle path keeps its exact store behavior,
		// including 409 busy for a projected busy session with no live actor.
		session, moveErr := h.store.MoveSession(ctx, sessionID, worktreeID)
		if moveErr == nil {
			h.closeMovedTransport(sessionID)
			return toSession(session), nil
		}
		if errors.Is(moveErr, state.ErrSessionBusy) && h.runtime != nil && h.runtime.Active(sessionID) {
			return h.registerMoveControl(ctx, sessionID, worktreeID, targetDir)
		}
		return nil, h.mapMoveSessionError(ctx, sessionID, moveErr)
	}

	session, moveErr := h.store.MoveSessionDirectory(ctx, sessionID, targetDir)
	if moveErr == nil {
		h.closeMovedTransport(sessionID)
		return toSession(session), nil
	}
	if errors.Is(moveErr, state.ErrSessionBusy) {
		if h.runtime != nil && h.runtime.Active(sessionID) {
			return h.registerMoveControl(ctx, sessionID, worktreeID, targetDir)
		}
	}
	return nil, h.mapMoveSessionError(ctx, sessionID, moveErr)
}

func (h *Handler) checkActiveWorktreeTarget(session *state.Session, worktree *state.Worktree) error {
	switch {
	case worktree.WorkspaceID != session.WorkspaceID:
		return state.ErrWorkspaceMismatch
	case worktree.State != state.WorktreeStateReady:
		return state.ErrWorktreeNotReady
	case worktree.SessionID != "" && worktree.SessionID != session.ID:
		return state.ErrWorktreeInUse
	}
	if info, err := os.Stat(worktree.Path); err != nil || !info.IsDir() {
		return state.ErrWorktreeUnavailable
	}
	return nil
}

func (h *Handler) registerMoveControl(ctx context.Context, sessionID, worktreeID, targetDir string) (*protocol.Session, error) {
	if _, err := h.store.PutSessionMoveControl(ctx, sessionID, targetDir, worktreeID); err != nil {
		return nil, h.mapMoveSessionError(ctx, sessionID, err)
	}
	workspaceID, err := h.store.SessionWorkspace(ctx, sessionID)
	if err == nil && h.runtime != nil {
		h.runtime.Wake(ctx, sessionID, workspaceID)
	}
	latest, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, h.mapMoveSessionError(ctx, sessionID, err)
	}
	return toSession(latest), nil
}

func (h *Handler) closeMovedTransport(sessionID string) {
	if h.runtime != nil {
		h.runtime.CloseSessionTransportForMove(sessionID)
	}
}

func resolveMoveDirectory(baseDir, raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if strings.HasPrefix(value, "~/") || value == "~" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", state.ErrDestinationNotFound
		}
		if value == "~" {
			value = home
		} else {
			value = filepath.Join(home, strings.TrimPrefix(value, "~/"))
		}
	}
	if !filepath.IsAbs(value) {
		value = filepath.Join(baseDir, value)
	}
	absolute, err := filepath.Abs(value)
	if err != nil {
		return "", state.ErrDestinationNotFound
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", state.ErrDestinationNotFound
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return "", state.ErrDestinationNotFound
	}
	if !info.IsDir() {
		return "", state.ErrDestinationNotDirectory
	}
	return canonical, nil
}

func (h *Handler) mapMoveSessionError(ctx context.Context, sessionID string, err error) error {
	switch {
	case errors.Is(err, state.ErrMoveControlConflict):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"move_conflict", "a move is already pending for this session")
	case errors.Is(err, state.ErrSessionBusy):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"busy", "session has an active execution; interrupt it first")
	case errors.Is(err, state.ErrWorkspaceMismatch):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"workspace_mismatch", "the worktree belongs to another workspace")
	case errors.Is(err, state.ErrWorktreeInUse):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"worktree_in_use", "the worktree belongs to another session")
	case errors.Is(err, state.ErrWorktreeNotReady):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"worktree_not_ready", "the worktree is not ready")
	case errors.Is(err, state.ErrWorktreeUnavailable):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"worktree_unavailable", "the worktree directory is missing")
	case errors.Is(err, state.ErrDestinationNotFound):
		return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"destination_not_found", "target directory does not exist")
	case errors.Is(err, state.ErrDestinationNotDirectory):
		return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"destination_not_directory", "target path is not a directory")
	case errors.Is(err, state.ErrNotFound):
		return notFound(err, "session_not_found", "session not found")
	default:
		h.logger.ErrorContext(ctx, "daemon: move session", "session", sessionID, "error", err)
		return err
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
