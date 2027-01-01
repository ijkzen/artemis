package clientkit

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/ijkzen/artemis/protocol"
)

// CreateWorkspace registers an existing server directory as a single-root
// project (a new project is always created even if the root is shared).
func (c *Connection) CreateWorkspace(ctx context.Context, root string) (*protocol.Workspace, error) {
	return c.CreateWorkspaceWith(ctx, &protocol.CreateWorkspaceRequest{Root: protocol.NewOptString(root)})
}

// CreateWorkspaceWith creates a project with 0..n roots and optional primary
// root and display name.
func (c *Connection) CreateWorkspaceWith(ctx context.Context, req *protocol.CreateWorkspaceRequest) (*protocol.Workspace, error) {
	var out protocol.Workspace
	if err := c.sendJSON(ctx, "POST", "/api/v1/workspaces", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PrepareWorkspaceSession resolves and verifies the primary directory for a
// new session in this project (initializing a 0-root project's default root).
func (c *Connection) PrepareWorkspaceSession(ctx context.Context, id protocol.ID) (*protocol.PrepareWorkspaceSessionResponse, error) {
	var out protocol.PrepareWorkspaceSessionResponse
	endpoint := "/api/v1/workspaces/" + url.PathEscape(string(id)) + "/prepare-session"
	if err := c.sendJSON(ctx, http.MethodPost, endpoint, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateWorkspace applies an optimistic display-name or root update.
func (c *Connection) UpdateWorkspace(ctx context.Context, id protocol.ID, req protocol.UpdateWorkspaceRequest) (*protocol.Workspace, error) {
	var out protocol.Workspace
	endpoint := "/api/v1/workspaces/" + url.PathEscape(string(id))
	if err := c.sendJSON(ctx, "PATCH", endpoint, &req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SetWorkspaceModel records the project's last manually chosen model +
// thought-level pair (`provider/model` or `provider/model#variant`) on the
// server for future sessions. Existing sessions are left unchanged. Last
// write wins, so it needs no baseRevision.
func (c *Connection) SetWorkspaceModel(ctx context.Context, id protocol.ID, model string) (*protocol.Workspace, error) {
	var out protocol.Workspace
	endpoint := "/api/v1/workspaces/" + url.PathEscape(string(id)) + "/model"
	if err := c.sendJSON(ctx, "PUT", endpoint, &protocol.SetWorkspaceModelRequest{Model: model}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ResolvedModel reads the server's effective model + thought-level pair for
// an existing session (`sessionID` non-empty) or a new draft (`sessionID`
// empty, `agent` naming the draft's profile or empty for the default agent).
// Plain strings in and out keep UI callers free of protocol imports.
func (c *Connection) ResolvedModel(ctx context.Context, workspaceID, sessionID, agent string) (string, error) {
	query := url.Values{}
	if sessionID != "" {
		query.Set("sessionID", sessionID)
	}
	if agent != "" {
		query.Set("agent", agent)
	}
	endpoint := "/api/v1/workspaces/" + url.PathEscape(workspaceID) + "/resolved-model"
	if encoded := query.Encode(); encoded != "" {
		endpoint += "?" + encoded
	}
	var out protocol.ResolvedModelResponse
	if err := c.sendJSON(ctx, http.MethodGet, endpoint, nil, &out); err != nil {
		return "", err
	}
	return out.Model, nil
}

// DeleteWorkspace deletes a workspace's managed state but not user files.
func (c *Connection) DeleteWorkspace(ctx context.Context, id protocol.ID) error {
	endpoint := "/api/v1/workspaces/" + url.PathEscape(string(id))
	return c.sendJSON(ctx, "DELETE", endpoint, nil, nil)
}

// WorkspaceOverview reads a workspace and its managed-work counts.
func (c *Connection) WorkspaceOverview(ctx context.Context, id protocol.ID) (*protocol.WorkspaceOverview, error) {
	var out protocol.WorkspaceOverview
	endpoint := "/api/v1/workspaces/" + url.PathEscape(string(id)) + "/overview"
	if err := c.sendJSON(ctx, "GET", endpoint, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ServerDirectories lists directories on the attached server. An empty path
// starts at the server user's home directory.
func (c *Connection) ServerDirectories(ctx context.Context, path string) (*protocol.ServerDirectoryList, error) {
	var out protocol.ServerDirectoryList
	endpoint := "/api/v1/server/directories"
	if path != "" {
		endpoint += "?path=" + url.QueryEscape(path)
	}
	if err := c.sendJSON(ctx, "GET", endpoint, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListWorkspaces reads one page of workspaces for management views.
func (c *Connection) ListWorkspaces(ctx context.Context, cursor string, limit int) (*protocol.WorkspaceList, error) {
	query := url.Values{}
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	if limit > 0 {
		query.Set("limit", strconv.Itoa(limit))
	}
	var out protocol.WorkspaceList
	endpoint := "/api/v1/workspaces"
	if encoded := query.Encode(); encoded != "" {
		endpoint += "?" + encoded
	}
	if err := c.sendJSON(ctx, "GET", endpoint, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
