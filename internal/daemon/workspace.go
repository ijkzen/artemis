package daemon

import (
	"context"
	"errors"
	"net/http"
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
		return toWorkspace(workspace), nil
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

// DeleteWorkspace implements DELETE /api/v1/workspaces/{id}. Active
// executions in the workspace are interrupted first, as the server-runtime
// decision requires.
func (h *Handler) DeleteWorkspace(ctx context.Context, params protocol.DeleteWorkspaceParams) error {
	workspaceID := string(params.ID)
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
		return notFound(err, "workspace_not_found", "workspace not found")
	}
	return nil
}

func toWorkspace(w *state.Workspace) *protocol.Workspace {
	return &protocol.Workspace{
		ID:      protocol.ID(w.ID),
		Root:    w.Root,
		Name:    w.Name,
		Created: w.CreatedMs,
	}
}
