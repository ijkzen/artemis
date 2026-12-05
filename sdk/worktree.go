package sdk

import (
	"context"

	"github.com/ijkzen/artemis/protocol"
)

// CreateWorktreeRequest describes one Artemis worktree.
type CreateWorktreeRequest struct {
	// WorkspaceID is the Git workspace the worktree belongs to. Required.
	WorkspaceID protocol.ID
	// Name is one path component; a taken name gets a numeric suffix.
	Name string
	// Base is a commit-ish the checkout starts from. Empty means HEAD.
	Base string
}

// CreateWorktree creates a Git checkout outside the workspace root on a
// private artemis/<name> branch. Only .worktreeinclude matches are copied. A
// non-Git workspace is a 409 APIError with code unsupported; an invalid name
// or base is 400.
func (c *Client) CreateWorktree(ctx context.Context, req CreateWorktreeRequest) (*protocol.Worktree, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	body := &protocol.CreateWorktreeRequest{
		WorkspaceID: req.WorkspaceID,
		Name:        req.Name,
	}
	if req.Base != "" {
		body.Base = protocol.NewOptString(req.Base)
	}
	worktree, err := api.CreateWorktree(ctx, body)
	return worktree, publicError(err)
}

// ListWorktrees returns the worktrees of one workspace, or of every workspace
// when workspaceID is empty, oldest first.
func (c *Client) ListWorktrees(ctx context.Context, workspaceID protocol.ID) (*protocol.WorktreeList, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	params := protocol.ListWorktreesParams{}
	if workspaceID != "" {
		params.WorkspaceID = protocol.NewOptID(workspaceID)
	}
	list, err := api.ListWorktrees(ctx, params)
	return list, publicError(err)
}

// DeleteWorktree removes an Artemis worktree. A dirty worktree requires force;
// a worktree a session still works in is always a 409 APIError.
func (c *Client) DeleteWorktree(ctx context.Context, id protocol.ID, force bool) error {
	api, err := c.generated()
	if err != nil {
		return err
	}
	params := protocol.DeleteWorktreeParams{ID: id}
	if force {
		params.Force = protocol.NewOptBool(true)
	}
	return publicError(api.DeleteWorktree(ctx, params))
}

// MoveSession moves an idle session into one of its workspace's worktrees, or
// back to the workspace root when worktreeID is empty. A busy session, a
// staged revert, or a mismatched worktree is a 409 APIError.
func (c *Client) MoveSession(ctx context.Context, sessionID, worktreeID protocol.ID) (*protocol.Session, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	body := &protocol.MoveSessionRequest{}
	if worktreeID != "" {
		body.WorktreeID = protocol.NewOptID(worktreeID)
	}
	session, err := api.MoveSession(ctx, body, protocol.MoveSessionParams{ID: sessionID})
	return session, publicError(err)
}
