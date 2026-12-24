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
// back to the workspace root when worktreeID is empty. A busy session keeps
// the legacy 409 busy refusal unless its live actor is active at registration.
// For a plain directory target use MoveSessionTo.
func (c *Client) MoveSession(ctx context.Context, sessionID, worktreeID protocol.ID) (*protocol.Session, error) {
	return c.MoveSessionTo(ctx, sessionID, MoveSessionRequest{WorktreeID: worktreeID})
}

// MoveSessionRequest targets either a workspace worktree or an arbitrary
// directory. At most one of WorktreeID or Directory may be set: passing both
// is a 400 APIError with code invalid_move_target. Directory is canonicalized
// on the server and must exist and be a directory. An empty request (both
// fields empty) moves back to the workspace root.
type MoveSessionRequest struct {
	// WorktreeID is a ready Artemis worktree of the session's workspace.
	WorktreeID protocol.ID
	// Directory is an absolute or session-relative directory path (`~` allowed).
	Directory string
}

// MoveSessionTo moves a session into a worktree or directory. Idle sessions
// move immediately and return with the new Directory. A session with a running
// execution registers a durable move control (also waking the scheduler) and
// returns immediately with the old Directory; the move commits at the next
// safe Step boundary after the current provider stream and all started tools
// finish, writes session.moved and a location notice, and uses the new
// directory for subsequent system prompts, tool jails, shell cwd, and
// snapshots. A second move while one control is pending is a 409 APIError
// with code move_conflict. Move controls survive server restarts.
func (c *Client) MoveSessionTo(ctx context.Context, sessionID protocol.ID, req MoveSessionRequest) (*protocol.Session, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	body := &protocol.MoveSessionRequest{}
	if req.WorktreeID != "" {
		body.WorktreeID = protocol.NewOptID(req.WorktreeID)
	}
	if req.Directory != "" {
		body.Directory = protocol.NewOptString(req.Directory)
	}
	session, err := api.MoveSession(ctx, body, protocol.MoveSessionParams{ID: sessionID})
	return session, publicError(err)
}
