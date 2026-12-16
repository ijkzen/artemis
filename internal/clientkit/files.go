package clientkit

import (
	"context"
	"net/url"
	"strconv"

	"github.com/ijkzen/artemis/protocol"
)

// The workspace files API backs the desktop's read-only file tree and
// viewer. Both reads ride the connection's pinned client like every other
// command.

// ListWorkspaceFiles lists one directory inside a workspace root,
// directories first then files, name-sorted, with symlinks listed but never
// followed. An empty path lists the root. A non-empty cursor continues a
// page; limit is the page size, 0 the server default.
func (c *Connection) ListWorkspaceFiles(ctx context.Context, workspace protocol.ID, path, cursor string, limit int) (*protocol.WorkspaceFileList, error) {
	query := url.Values{}
	if path != "" {
		query.Set("path", path)
	}
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	if limit > 0 {
		query.Set("limit", strconv.Itoa(limit))
	}
	var out protocol.WorkspaceFileList
	endpoint := "/api/v1/workspaces/" + url.PathEscape(string(workspace)) + "/files?" + query.Encode()
	if err := c.sendJSON(ctx, "GET", endpoint, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WorkspaceFileContent reads one file's text as UTF-8, byte-paged: an empty
// cursor reads the first page, the returned cursor continues where it
// ended, and an absent cursor ends the file.
func (c *Connection) WorkspaceFileContent(ctx context.Context, workspace protocol.ID, path, cursor string, limit int) (*protocol.WorkspaceFileContent, error) {
	query := url.Values{}
	query.Set("path", path)
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	if limit > 0 {
		query.Set("limit", strconv.Itoa(limit))
	}
	var out protocol.WorkspaceFileContent
	endpoint := "/api/v1/workspaces/" + url.PathEscape(string(workspace)) + "/files/content?" + query.Encode()
	if err := c.sendJSON(ctx, "GET", endpoint, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
