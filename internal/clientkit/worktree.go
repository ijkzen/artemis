package clientkit

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/ijkzen/artemis/protocol"
)

// worktreeCreationHTTPTimeout bounds worktree session creation/action calls.
// Checkout and include copies can exceed the default interactive request
// timeout; the server itself detaches execution from HTTP disconnect.
const worktreeCreationHTTPTimeout = 20 * time.Minute

// CreateWorktree creates a detached Artemis worktree via POST /api/v1/worktrees.
func (c *Connection) CreateWorktree(ctx context.Context, req *protocol.CreateWorktreeRequest) (*protocol.Worktree, error) {
	var out protocol.Worktree
	if err := c.postJSON(ctx, "/api/v1/worktrees", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteWorktree deletes one Artemis worktree via DELETE /api/v1/worktrees/{id}.
func (c *Connection) DeleteWorktree(ctx context.Context, id protocol.ID, force bool) error {
	path := "/api/v1/worktrees/" + url.PathEscape(string(id))
	if force {
		path += "?force=true"
	}
	return c.sendJSON(ctx, http.MethodDelete, path, nil, nil)
}

// WorktreeRefs reads starting-point branches and include patterns for a workspace.
func (c *Connection) WorktreeRefs(ctx context.Context, workspaceID protocol.ID) (*protocol.WorktreeRefs, error) {
	var out protocol.WorktreeRefs
	path := "/api/v1/workspaces/" + url.PathEscape(string(workspaceID)) + "/worktree-refs"
	if err := c.getJSON(ctx, path, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// StartWorktreeCreation runs server-side worktree session orchestration.
func (c *Connection) StartWorktreeCreation(ctx context.Context, req *protocol.StartWorktreeCreationRequest) (*protocol.WorktreeCreation, error) {
	var out protocol.WorktreeCreation
	if err := c.sendJSONWithTimeout(ctx, http.MethodPost, "/api/v1/worktree-creations", req, &out, worktreeCreationHTTPTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListWorktreeCreations lists active or failed worktree creation records.
func (c *Connection) ListWorktreeCreations(ctx context.Context, workspaceID protocol.ID) (*protocol.WorktreeCreationList, error) {
	var out protocol.WorktreeCreationList
	path := "/api/v1/worktree-creations"
	if workspaceID != "" {
		path += "?workspaceID=" + url.QueryEscape(string(workspaceID))
	}
	if err := c.getJSON(ctx, path, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ActOnWorktreeCreation runs retry / without-worktree / dismiss / submit-prompt.
func (c *Connection) ActOnWorktreeCreation(ctx context.Context, id string, req *protocol.WorktreeCreationActionRequest) (*protocol.WorktreeCreation, error) {
	var out protocol.WorktreeCreation
	path := "/api/v1/worktree-creations/" + url.PathEscape(id) + "/action"
	if err := c.sendJSONWithTimeout(ctx, http.MethodPost, path, req, &out, worktreeCreationHTTPTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}
