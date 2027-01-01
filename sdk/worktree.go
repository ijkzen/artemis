package sdk

import (
	"context"

	"github.com/ijkzen/artemis/protocol"
)

// CreateWorktreeRequest describes one detached Artemis worktree.
type CreateWorktreeRequest struct {
	// WorkspaceID is the Git workspace the worktree belongs to. Required.
	WorkspaceID protocol.ID
	// Name is an optional path slug. Empty lets the server pick a 4-hex slug.
	Name string
	// Base is a commit-ish the checkout starts from. Empty means HEAD.
	Base string
}

// CreateWorktree creates a detached Git worktree outside the workspace root.
// It never creates a branch (branch is empty). Only git-ignored files matching
// `.worktreeinclude` are copied. A non-Git workspace is a 409 APIError with
// code `unsupported`; an invalid name or base is 400.
func (c *Client) CreateWorktree(ctx context.Context, req CreateWorktreeRequest) (*protocol.Worktree, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	body := &protocol.CreateWorktreeRequest{
		WorkspaceID: req.WorkspaceID,
	}
	if req.Name != "" {
		body.Name = protocol.NewOptString(req.Name)
	}
	if req.Base != "" {
		body.Base = protocol.NewOptString(req.Base)
	}
	created, err := api.CreateWorktree(ctx, body)
	return created, publicError(err)
}

// ListWorktrees returns the worktrees of one workspace, or of every workspace
// when workspaceID is empty, oldest first. Clients do not render a worktree
// management list from this; it is a low-level inspection helper.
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

// WorktreeRefs lists HEAD, local branches, remote-tracking branches (without
// `<remote>/HEAD`), and `.worktreeinclude` pattern lines for a workspace.
func (c *Client) WorktreeRefs(ctx context.Context, workspaceID protocol.ID) (*protocol.WorktreeRefs, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	refs, err := api.ListWorktreeRefs(ctx, protocol.ListWorktreeRefsParams{ID: workspaceID})
	return refs, publicError(err)
}

// WorktreeSessionStartRequest describes one "session in a new worktree" start.
type WorktreeSessionStartRequest struct {
	// ClientRequestID is the idempotency key for this user send gesture.
	ClientRequestID string
	WorkspaceID     protocol.ID
	// Base is the starting branch or commit-ish; empty means current HEAD.
	Base string
	// Name is an optional checkout slug; empty generates a random 4-hex slug.
	Name string
	// Model is an optional manual provider/model#variant pick for the session.
	Model string
	// PromptText is the first message text. Slash commands are supported.
	PromptText string
	// DeferPrompt stops at awaiting-attachments once session and marker exist
	// so the caller can upload local attachments before submit-prompt.
	DeferPrompt bool
}

// StartWorktreeSession creates a detached worktree and starts a session in it,
// returning the final creation record (phase done on success, or failed with
// errorCode/errorDetail/output to drive retry / without-worktree / dismiss).
func (c *Client) StartWorktreeSession(ctx context.Context, req WorktreeSessionStartRequest) (*protocol.WorktreeCreation, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	body := &protocol.StartWorktreeCreationRequest{
		ClientRequestID: req.ClientRequestID,
		WorkspaceID:     req.WorkspaceID,
	}
	if req.Base != "" {
		body.Base = protocol.NewOptString(req.Base)
	}
	if req.Name != "" {
		body.Name = protocol.NewOptString(req.Name)
	}
	if req.Model != "" {
		body.Model = protocol.NewOptString(req.Model)
	}
	if req.PromptText != "" {
		body.PromptText = protocol.NewOptString(req.PromptText)
	}
	if req.DeferPrompt {
		body.DeferPrompt = protocol.NewOptBool(true)
	}
	created, err := api.StartWorktreeCreation(ctx, body)
	return created, publicError(err)
}

// ListWorktreeCreations returns the server's active or failed worktree creation records.
func (c *Client) ListWorktreeCreations(ctx context.Context, workspaceID protocol.ID) (*protocol.WorktreeCreationList, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	params := protocol.ListWorktreeCreationsParams{}
	if workspaceID != "" {
		params.WorkspaceID = protocol.NewOptID(workspaceID)
	}
	list, err := api.ListWorktreeCreations(ctx, params)
	return list, publicError(err)
}

// WorktreeCreationAction describes a retry / without-worktree / dismiss / submit-prompt call.
type WorktreeCreationAction struct {
	Action           string
	InitializeBranch string
	Attachments      []protocol.AttachmentRef
}

// ActOnWorktreeCreation runs one lifecycle action on a worktree creation record.
func (c *Client) ActOnWorktreeCreation(ctx context.Context, id string, action WorktreeCreationAction) (*protocol.WorktreeCreation, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	body := &protocol.WorktreeCreationActionRequest{
		Action:      protocol.WorktreeCreationActionRequestAction(action.Action),
		Attachments: action.Attachments,
	}
	if action.InitializeBranch != "" {
		body.InitializeBranch = protocol.NewOptString(action.InitializeBranch)
	}
	updated, err := api.ActOnWorktreeCreation(ctx, body, protocol.ActOnWorktreeCreationParams{ID: id})
	return updated, publicError(err)
}

// MoveSessionTo moves a session to either a managed worktree (WorktreeID) or
// any existing directory (`Directory`). At most one may be set; an empty
// request moves the session back to its workspace root. Idle sessions move at
// once; active sessions apply a durable move control at the next safe Step
// boundary. Plain directory moves clear any administrative worktree binding.
type MoveSessionRequest struct {
	WorktreeID protocol.ID
	Directory  string
}

// MoveSessionTo moves one session to a worktree or directory target.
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
