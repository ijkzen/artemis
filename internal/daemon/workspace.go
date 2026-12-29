package daemon

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// CreateWorkspace implements POST /api/v1/workspaces.
func (h *Handler) CreateWorkspace(ctx context.Context, req *protocol.CreateWorkspaceRequest) (*protocol.Workspace, error) {
	workspace, err := h.store.RegisterWorkspace(ctx, req.Root)
	switch {
	case err == nil:
		h.watchWorkspace(workspace.Root)
		// The workspace may declare MCP servers. Connecting them here would
		// delay registration behind a slow server, so the refresh runs in the
		// background and reports through the status event.
		if h.mcp != nil {
			go func() {
				refreshCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				defer cancel()
				if err := h.refreshMCP(refreshCtx, workspace); err != nil {
					h.logger.Warn("daemon: connect MCP servers for a new workspace",
						"workspace", workspace.ID, "error", err)
				}
			}()
		}
		wire := toWorkspace(workspace)
		h.publishWorkspace(protocol.EventWorkspaceCreated, "", workspace.ID, &protocol.WorkspaceCreatedData{Workspace: *wire})
		return wire, nil
	case errors.Is(err, state.ErrWorkspaceExists):
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"workspace_exists", "a workspace is already registered for this root")
	case errors.Is(err, state.ErrRootInvalid):
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_root", "root must be an existing directory")
	default:
		return nil, err
	}
}

// ListWorkspaces implements GET /api/v1/workspaces.
func (h *Handler) ListWorkspaces(ctx context.Context, params protocol.ListWorkspacesParams) (*protocol.WorkspaceList, error) {
	workspaces, next, err := h.store.ListWorkspaces(ctx, params.Cursor.Or(""), params.Limit.Or(defaultPageLimit))
	if errors.Is(err, state.ErrInvalidCursor) {
		return nil, invalidCursor()
	}
	if err != nil {
		return nil, err
	}
	list := &protocol.WorkspaceList{Items: make([]protocol.Workspace, len(workspaces))}
	for i := range workspaces {
		list.Items[i] = *toWorkspace(&workspaces[i])
	}
	if next != "" {
		list.NextCursor = protocol.NewOptString(next)
	}
	return list, nil
}

// GetWorkspace implements GET /api/v1/workspaces/{id}.
func (h *Handler) GetWorkspace(ctx context.Context, params protocol.GetWorkspaceParams) (*protocol.Workspace, error) {
	workspace, err := h.store.GetWorkspace(ctx, string(params.ID))
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	return toWorkspace(workspace), nil
}

// UpdateWorkspace implements PATCH /api/v1/workspaces/{id}.
func (h *Handler) UpdateWorkspace(ctx context.Context, req *protocol.UpdateWorkspaceRequest, params protocol.UpdateWorkspaceParams) (*protocol.Workspace, error) {
	workspaceID := string(params.ID)
	if protocol.IsLooseWorkspace(workspaceID) {
		return nil, managedWorkspaceError()
	}
	update := state.WorkspaceUpdate{BaseRevision: req.BaseRevision}
	if value, ok := req.Name.Get(); ok {
		update.Name = &value
	}
	if value, ok := req.Root.Get(); ok {
		update.Root = &value
		if h.workspaceActiveCount(ctx, workspaceID) > 0 {
			return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
				"workspace_active", "stop active executions, jobs, and terminals before relocating the workspace")
		}
	}
	previous, workspace, err := h.store.UpdateWorkspace(ctx, workspaceID, update)
	switch {
	case errors.Is(err, state.ErrNotFound):
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	case errors.Is(err, state.ErrWorkspaceConflict):
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"workspace_conflict", "the workspace changed since it was read")
	case errors.Is(err, state.ErrWorkspaceExists):
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"workspace_exists", "a workspace is already registered for this root")
	case errors.Is(err, state.ErrRootInvalid):
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_root", "root must be an existing directory")
	case errors.Is(err, state.ErrWorkspaceManaged):
		return nil, managedWorkspaceError()
	case err != nil:
		return nil, err
	}
	if previous.Root != workspace.Root {
		h.unwatchWorkspace(previous.Root)
		h.watchWorkspace(workspace.Root)
		if h.mcp != nil {
			go func() {
				refreshCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				defer cancel()
				if err := h.refreshMCP(refreshCtx, workspace); err != nil {
					h.logger.Warn("daemon: refresh MCP after workspace relocation", "workspace", workspace.ID, "error", err)
				}
			}()
		}
	}
	wire := toWorkspace(workspace)
	h.publishWorkspace(protocol.EventWorkspaceUpdated, "", workspace.ID, &protocol.WorkspaceUpdatedData{Workspace: *wire})
	return wire, nil
}

// GetWorkspaceOverview implements GET /api/v1/workspaces/{id}/overview.
func (h *Handler) GetWorkspaceOverview(ctx context.Context, params protocol.GetWorkspaceOverviewParams) (*protocol.WorkspaceOverview, error) {
	workspaceID := string(params.ID)
	workspace, err := h.store.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	stats, err := h.store.WorkspaceStats(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	active := stats.ActiveExecutions
	if h.runtime != nil {
		active = int64(h.runtime.ActiveWorkspaceCount(workspaceID))
	}
	jobsCount := int64(0)
	if h.jobs != nil {
		jobsCount = int64(h.jobs.WorkspaceCount(workspaceID))
	}
	ptyCount := int64(0)
	if h.ptys != nil {
		for _, item := range h.ptys.List(workspaceID, "") {
			if item.Status == "running" {
				ptyCount++
			}
		}
	}
	return &protocol.WorkspaceOverview{
		Workspace:        *toWorkspace(workspace),
		Sessions:         stats.Sessions,
		ActiveExecutions: active,
		Jobs:             jobsCount,
		Ptys:             ptyCount,
		Worktrees:        stats.Worktrees,
	}, nil
}

func (h *Handler) workspaceActiveCount(ctx context.Context, workspaceID string) int64 {
	overview, err := h.GetWorkspaceOverview(ctx, protocol.GetWorkspaceOverviewParams{ID: protocol.ID(workspaceID)})
	if err != nil {
		return 1
	}
	return overview.ActiveExecutions + overview.Jobs + overview.Ptys
}

// DeleteWorkspace implements DELETE /api/v1/workspaces/{id}. Active
// executions in the workspace are interrupted first, as the server-runtime
// decision requires.
func (h *Handler) DeleteWorkspace(ctx context.Context, params protocol.DeleteWorkspaceParams) error {
	workspaceID := string(params.ID)
	if protocol.IsLooseWorkspace(workspaceID) {
		return managedWorkspaceError()
	}
	if h.runtime != nil {
		h.runtime.InterruptWorkspace(workspaceID)
	}
	if h.jobs != nil {
		h.jobs.DeleteWorkspace(workspaceID)
	}
	if h.ptys != nil {
		h.ptys.DeleteWorkspace(workspaceID)
	}
	workspace, err := h.store.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return notFound(err, "workspace_not_found", "workspace not found")
	}
	h.unwatchWorkspace(workspace.Root)
	if h.mcp != nil {
		// Dropping the workspace's servers closes their connections and
		// clears the cached set; the state rows cascade with the workspace.
		if err := h.mcp.Configure(ctx, workspaceID, nil, nil); err != nil {
			h.logger.Warn("daemon: drop MCP servers of a deleted workspace", "workspace", workspaceID, "error", err)
		}
	}
	if err := h.store.DeleteWorkspace(ctx, workspaceID); err != nil {
		if errors.Is(err, state.ErrWorkspaceManaged) {
			return managedWorkspaceError()
		}
		return notFound(err, "workspace_not_found", "workspace not found")
	}
	if h.runtime != nil {
		h.runtime.CleanupWorkspaceCaches(workspaceID)
	}
	h.publishWorkspace(protocol.EventWorkspaceDeleted, "", workspaceID, &protocol.WorkspaceDeletedData{WorkspaceID: workspaceID})
	return nil
}

// managedWorkspaceError is the refusal for mutating the server-managed
// loose-task workspace, which is not one of the user's projects.
func managedWorkspaceError() error {
	return apierr.New(http.StatusConflict, apierr.TypeConflict,
		"workspace_managed", "the built-in tasks workspace cannot be changed or deleted")
}

func (h *Handler) publishWorkspace(eventType, sessionID, workspaceID string, data protocol.EventData) {
	if h.publish != nil {
		h.publish(eventType, sessionID, workspaceID, data)
	}
}

func toWorkspace(w *state.Workspace) *protocol.Workspace {
	return &protocol.Workspace{
		ID:       protocol.ID(w.ID),
		Root:     w.Root,
		Name:     w.Name,
		Revision: w.Revision,
		Created:  w.CreatedMs,
		Model:    protocol.NewOptString(w.Model),
	}
}

// SetWorkspaceModel implements PUT /api/v1/workspaces/{id}/model. It records
// the project's last manual model + thought-level pair (validated as one
// catalog variant selection) for future sessions without touching any
// existing session. Last write wins; no baseRevision is required.
func (h *Handler) SetWorkspaceModel(ctx context.Context, req *protocol.SetWorkspaceModelRequest, params protocol.SetWorkspaceModelParams) (*protocol.Workspace, error) {
	workspaceID := string(params.ID)
	if _, err := h.store.GetWorkspace(ctx, workspaceID); err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	if req == nil {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_body", "model is required")
	}
	model := strings.TrimSpace(req.Model)
	if err := h.validateModelSelection(ctx, workspaceID, model); err != nil {
		return nil, err
	}
	workspace, err := h.store.SetWorkspaceModel(ctx, workspaceID, model)
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	wire := toWorkspace(workspace)
	h.publishWorkspace(protocol.EventWorkspaceUpdated, "", workspace.ID, &protocol.WorkspaceUpdatedData{Workspace: *wire})
	return wire, nil
}
