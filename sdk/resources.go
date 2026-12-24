package sdk

import (
	"context"
	"errors"
	"fmt"
	"io"

	ht "github.com/ogen-go/ogen/http"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// ErrNotConnected reports a call made before a successful Connect.
var ErrNotConnected = errors.New("sdk: client is not connected; call Connect first")

// api returns the connected generated client.
func (c *Client) generated() (*protocol.Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, ErrClosed
	}
	if !c.connected {
		return nil, ErrNotConnected
	}
	return c.api, nil
}

// toAPIError copies clientkit's typed error into the SDK's public type.
func toAPIError(err *clientkit.APIError) *APIError {
	return &APIError{
		Status:     err.Status,
		Type:       err.Type,
		Code:       err.Code,
		Message:    err.Message,
		RetryAfter: err.RetryAfter,
		Details:    err.Details,
	}
}

// publicError converts a generated-client or stream failure. A typed server
// error becomes an *APIError; anything else is a transport or decoding failure
// and passes through with its cause intact.
func publicError(err error) error {
	if err == nil {
		return nil
	}
	var api *clientkit.APIError
	switch {
	case errors.Is(err, clientkit.ErrStalled):
		return fmt.Errorf("%w: %w", ErrStreamStalled, err)
	case errors.Is(err, clientkit.ErrMalformedEvent):
		return fmt.Errorf("%w: %w", ErrMalformedEvent, err)
	}
	if generated, ok := clientkit.APIErrorFromGenerated(err); ok {
		api = generated
	} else if !errors.As(err, &api) {
		return fmt.Errorf("sdk: %w", err)
	}
	return toAPIError(api)
}

// CreateWorkspace registers an existing directory as a workspace and returns
// it. The workspace keeps a stable ID across later root relocations. A root
// that is already registered fails with a 409 APIError.
func (c *Client) CreateWorkspace(ctx context.Context, root string) (*protocol.Workspace, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	workspace, err := api.CreateWorkspace(ctx, &protocol.CreateWorkspaceRequest{Root: root})
	return workspace, publicError(err)
}

// ListWorkspacesRequest pages a workspace listing. The zero value is the
// first page with the server's default size.
type ListWorkspacesRequest struct {
	// Cursor is the NextCursor of the previous page.
	Cursor string
	// Limit is the page size, from 1 to 200. Zero uses the server default of 50.
	Limit int
}

// ListWorkspaces returns one page of workspaces in registration order. Pass
// page.NextCursor back to continue.
func (c *Client) ListWorkspaces(ctx context.Context, req ListWorkspacesRequest) (*protocol.WorkspaceList, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	params := protocol.ListWorkspacesParams{}
	if req.Cursor != "" {
		params.Cursor = protocol.NewOptString(req.Cursor)
	}
	if req.Limit != 0 {
		params.Limit = protocol.NewOptInt(req.Limit)
	}
	list, err := api.ListWorkspaces(ctx, params)
	return list, publicError(err)
}

// GetWorkspace returns the workspace with the given ID.
func (c *Client) GetWorkspace(ctx context.Context, id protocol.ID) (*protocol.Workspace, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	workspace, err := api.GetWorkspace(ctx, protocol.GetWorkspaceParams{ID: id})
	return workspace, publicError(err)
}

// UpdateWorkspaceRequest describes an optimistic name or root update. Nil
// fields stay unchanged; an empty Name restores the root's base name.
type UpdateWorkspaceRequest struct {
	BaseRevision int64
	Name         *string
	Root         *string
}

// UpdateWorkspace renames or relocates a workspace while preserving its ID.
func (c *Client) UpdateWorkspace(ctx context.Context, id protocol.ID, req UpdateWorkspaceRequest) (*protocol.Workspace, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	wire := protocol.UpdateWorkspaceRequest{BaseRevision: req.BaseRevision}
	if req.Name != nil {
		wire.Name = protocol.NewOptString(*req.Name)
	}
	if req.Root != nil {
		wire.Root = protocol.NewOptString(*req.Root)
	}
	workspace, err := api.UpdateWorkspace(ctx, &wire, protocol.UpdateWorkspaceParams{ID: id})
	return workspace, publicError(err)
}

// WorkspaceOverview reads a workspace and its managed-work counts.
func (c *Client) WorkspaceOverview(ctx context.Context, id protocol.ID) (*protocol.WorkspaceOverview, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	overview, err := api.GetWorkspaceOverview(ctx, protocol.GetWorkspaceOverviewParams{ID: id})
	return overview, publicError(err)
}

// ServerDirectories lists server directories. An empty path starts at the
// server user's home directory; ordinary files are never returned.
func (c *Client) ServerDirectories(ctx context.Context, path string) (*protocol.ServerDirectoryList, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	params := protocol.ListServerDirectoriesParams{}
	if path != "" {
		params.Path = protocol.NewOptString(path)
	}
	listing, err := api.ListServerDirectories(ctx, params)
	return listing, publicError(err)
}

// DeleteWorkspace deletes a workspace with everything Artemis manages for it.
// The registered root, worktree directories, and user files are never removed.
func (c *Client) DeleteWorkspace(ctx context.Context, id protocol.ID) error {
	api, err := c.generated()
	if err != nil {
		return err
	}
	return publicError(api.DeleteWorkspace(ctx, protocol.DeleteWorkspaceParams{ID: id}))
}

// CreateSessionRequest describes a new session.
type CreateSessionRequest struct {
	// WorkspaceID is the workspace the session belongs to. Required.
	WorkspaceID protocol.ID
	// Title is an optional initial title, at most 256 characters.
	Title string
}

// CreateSession creates a session in a workspace and returns it. Its first
// durable event is session.created.
func (c *Client) CreateSession(ctx context.Context, req CreateSessionRequest) (*protocol.Session, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	session, err := api.CreateSession(ctx, &protocol.CreateSessionRequest{
		WorkspaceID: req.WorkspaceID,
		Title:       protocol.NewOptString(req.Title),
	})
	return session, publicError(err)
}

// ListSessionsRequest selects and pages a session listing. The zero value is
// the first page of every workspace's sessions.
type ListSessionsRequest struct {
	// WorkspaceID restricts the listing to one workspace. Empty lists all.
	WorkspaceID protocol.ID
	// Cursor is the NextCursor of the previous page.
	Cursor string
	// Limit is the page size, from 1 to 200. Zero uses the server default of 50.
	Limit int
}

// ListSessions returns one page of sessions, most recently active first.
func (c *Client) ListSessions(ctx context.Context, req ListSessionsRequest) (*protocol.SessionList, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	params := protocol.ListSessionsParams{}
	if req.WorkspaceID != "" {
		params.WorkspaceID = protocol.NewOptID(req.WorkspaceID)
	}
	if req.Cursor != "" {
		params.Cursor = protocol.NewOptString(req.Cursor)
	}
	if req.Limit != 0 {
		params.Limit = protocol.NewOptInt(req.Limit)
	}
	list, err := api.ListSessions(ctx, params)
	return list, publicError(err)
}

// GetSession returns the session with the given ID.
func (c *Client) GetSession(ctx context.Context, id protocol.ID) (*protocol.Session, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	session, err := api.GetSession(ctx, protocol.GetSessionParams{ID: id})
	return session, publicError(err)
}

// RenameSession appends session.renamed and returns the renamed session. An
// empty title clears it.
func (c *Client) RenameSession(ctx context.Context, id protocol.ID, title string) (*protocol.Session, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	session, err := api.UpdateSession(ctx, &protocol.UpdateSessionRequest{Title: protocol.NewOptString(title)},
		protocol.UpdateSessionParams{ID: id})
	return session, publicError(err)
}

// DeleteSession deletes a session with its event log and projections.
func (c *Client) DeleteSession(ctx context.Context, id protocol.ID) error {
	api, err := c.generated()
	if err != nil {
		return err
	}
	return publicError(api.DeleteSession(ctx, protocol.DeleteSessionParams{ID: id}))
}

// MarkSessionRead clears a session's unread marker and returns the session.
// A positive expectedUnreadAt is a compare-and-clear: the clear lands only
// while the stored marker still equals it.
func (c *Client) MarkSessionRead(ctx context.Context, id protocol.ID, expectedUnreadAt int64) (*protocol.Session, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	req := &protocol.SessionReadRequest{}
	if expectedUnreadAt > 0 {
		req.ExpectedUnreadAt = protocol.NewOptInt64(expectedUnreadAt)
	}
	session, err := api.MarkSessionRead(ctx, req, protocol.MarkSessionReadParams{ID: id})
	return session, publicError(err)
}

// MarkSessionUnread writes a session's unread marker and returns the session.
// The marker never moves backward; an at of zero uses the server's current
// time.
func (c *Client) MarkSessionUnread(ctx context.Context, id protocol.ID, at int64) (*protocol.Session, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	req := &protocol.SessionUnreadRequest{}
	if at > 0 {
		req.At = protocol.NewOptInt64(at)
	}
	session, err := api.MarkSessionUnread(ctx, req, protocol.MarkSessionUnreadParams{ID: id})
	return session, publicError(err)
}

// ForkSession copies a session's durable history into a new, independent root
// session. The fork's first event is session.forked, stamped at the copy and
// naming the source; message, todo, inbox, compaction, snapshot, attachment,
// and tool-result metadata IDs are remapped, and the fork inherits no
// memory-only state. Text the user wrote and a shell command's output are copied
// verbatim; in server-authored text a subagent or shell block's id and a shell
// start-up notice's job ID become "detached". A busy session or a session with a
// staged revert is a 409 APIError.
func (c *Client) ForkSession(ctx context.Context, id protocol.ID) (*protocol.Session, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	session, err := api.ForkSession(ctx, protocol.ForkSessionParams{ID: id})
	return session, publicError(err)
}

// SessionSync performs the session's sync read: its state and the watermark
// that state is valid to. Attach to the log after the watermark to continue
// without a gap.
func (c *Client) SessionSync(ctx context.Context, id protocol.ID) (*protocol.SessionSync, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	sync, err := api.GetSessionSync(ctx, protocol.GetSessionSyncParams{ID: id})
	return sync, publicError(err)
}

// PromptRequest admits one prompt. The zero Delivery means queue, the
// server's default.
type PromptRequest struct {
	// ID is an optional client-supplied msg_ ID. Reusing it within the
	// session makes a retried admission idempotent.
	ID protocol.ID
	// Text is the prompt.
	Text string
	// Delivery steers a running execution or queues for the next one.
	Delivery protocol.InboxDelivery
	// Attachments are uploaded attachment IDs to attach in order. At most
	// eight, 40 MiB total, all uploaded for the same session.
	Attachments []protocol.ID
}

// Prompt admits a prompt into the session's durable inbox. Admission always
// succeeds while the inbox is below its cap; execution limits only delay the
// item. A duplicate client-supplied ID returns the stored prompt; reusing an
// ID for another session or type fails with a 409 APIError.
func (c *Client) Prompt(ctx context.Context, sessionID protocol.ID, req PromptRequest) (*protocol.Prompt, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	body := &protocol.PromptRequest{Text: protocol.NewOptString(req.Text)}
	if req.ID != "" {
		body.ID = protocol.NewOptID(req.ID)
	}
	if req.Delivery != "" {
		body.Delivery = protocol.NewOptInboxDelivery(req.Delivery)
	}
	for _, attachmentID := range req.Attachments {
		body.Attachments = append(body.Attachments, protocol.AttachmentRef{AttachmentID: attachmentID})
	}
	prompt, err := api.CreatePrompt(ctx, body, protocol.CreatePromptParams{ID: sessionID})
	return prompt, publicError(err)
}

// UploadAttachment stores content as an attachment of sessionID. The server
// classifies the bytes; the filename is display metadata only. size may be
// zero when it is not known in advance.
func (c *Client) UploadAttachment(ctx context.Context, sessionID protocol.ID, filename string, content io.Reader, size int64) (*protocol.Attachment, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	attachment, err := api.CreateAttachment(ctx, &protocol.CreateAttachmentReq{
		File:      []ht.MultipartFile{{Name: filename, File: content, Size: size}},
		SessionID: sessionID,
	})
	return attachment, publicError(err)
}

// DeleteAttachment removes an unreferenced attachment. An attachment still
// referenced by a message or tool result fails with a 409 APIError.
func (c *Client) DeleteAttachment(ctx context.Context, id protocol.ID) error {
	api, err := c.generated()
	if err != nil {
		return err
	}
	return publicError(api.DeleteAttachment(ctx, protocol.DeleteAttachmentParams{ID: id}))
}

// Interrupt asks the session's execution to stop. The server acknowledges
// with 202 whether or not an execution is running, so the call is safe to
// repeat. An interrupted execution closes with execution.interrupted (reason
// user) and flushes its partial output. A user interrupt releases the durable
// execution claim, so a later server restart never auto-resumes the turn;
// graceful shutdown interrupts (reason shutdown) keep the claim for restart
// recovery.
func (c *Client) Interrupt(ctx context.Context, sessionID protocol.ID) error {
	api, err := c.generated()
	if err != nil {
		return err
	}
	return publicError(api.InterruptSession(ctx, protocol.InterruptSessionParams{ID: sessionID}))
}

// Compact replaces the earlier conversation with a durable summary so later
// model requests start from it. Generation is blocking. An idle session is
// required: a running execution is a 409 APIError with code `busy`, which the
// caller clears with Interrupt first. A session with no earlier exchange to
// replace is `nothing_to_compact`; a summary that never carries the fixed
// headings is `compaction_failed`.
func (c *Client) Compact(ctx context.Context, sessionID protocol.ID) (*protocol.Compaction, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	compaction, err := api.CompactSession(ctx, protocol.CompactSessionParams{ID: sessionID})
	return compaction, publicError(err)
}

// StageRevert returns the session's files to a step snapshot and records the
// plan. Nothing is truncated until CommitRevert. A busy session, a boundary
// before the newest compaction, or an active child created after the boundary
// is a 409 APIError.
func (c *Client) StageRevert(ctx context.Context, sessionID, snapshotID protocol.ID) (*protocol.Revert, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	revert, err := api.StageRevert(ctx, &protocol.RevertRequest{SnapshotID: snapshotID},
		protocol.StageRevertParams{ID: sessionID})
	return revert, publicError(err)
}

// CommitRevert truncates messages, inbox items, and todos at the staged
// boundary. The event log keeps the pre-revert history.
func (c *Client) CommitRevert(ctx context.Context, sessionID, snapshotID protocol.ID) error {
	api, err := c.generated()
	if err != nil {
		return err
	}
	return publicError(api.CommitRevert(ctx, &protocol.RevertRequest{SnapshotID: snapshotID},
		protocol.CommitRevertParams{ID: sessionID}))
}

// ClearRevert restores the files captured before the stage and discards the
// plan. It is safe to call with no staged revert.
func (c *Client) ClearRevert(ctx context.Context, sessionID protocol.ID) error {
	api, err := c.generated()
	if err != nil {
		return err
	}
	return publicError(api.ClearRevert(ctx, protocol.ClearRevertParams{ID: sessionID}))
}
