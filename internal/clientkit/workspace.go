package clientkit

import (
	"context"
	"net/url"
	"strconv"

	"github.com/ijkzen/artemis/protocol"
)

// CreateWorkspace registers an existing server directory.
func (c *Connection) CreateWorkspace(ctx context.Context, root string) (*protocol.Workspace, error) {
	var out protocol.Workspace
	if err := c.sendJSON(ctx, "POST", "/api/v1/workspaces", &protocol.CreateWorkspaceRequest{Root: root}, &out); err != nil {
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
