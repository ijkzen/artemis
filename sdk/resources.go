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

// CreateWorkspace registers an existing directory as a single-root project
// and returns it. Multiple projects may share the same directory root.
func (c *Client) CreateWorkspace(ctx context.Context, root string) (*protocol.Workspace, error) {
	return c.CreateWorkspaceWith(ctx, CreateWorkspaceOptions{Roots: []string{root}})
}

// CreateWorkspaceOptions describes a multi-directory project to create. An
// explicit empty (non-nil) Roots slice creates a 0-root project.
type CreateWorkspaceOptions struct {
	Roots       []string
	PrimaryRoot string
	Name        string
	DefaultName string
}

// CreateWorkspaceWith creates a project with 0..n directories.
func (c *Client) CreateWorkspaceWith(ctx context.Context, opts CreateWorkspaceOptions) (*protocol.Workspace, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	req := &protocol.CreateWorkspaceRequest{Roots: opts.Roots}
	if opts.PrimaryRoot != "" {
		req.PrimaryRoot = protocol.NewOptString(opts.PrimaryRoot)
	}
	if opts.Name != "" {
		req.Name = protocol.NewOptString(opts.Name)
	}
	if opts.DefaultName != "" {
		req.DefaultName = protocol.NewOptString(opts.DefaultName)
	}
	workspace, err := api.CreateWorkspace(ctx, req)
	return workspace, publicError(err)
}

// PrepareWorkspaceSession resolves and verifies the primary directory a new
// session in this project starts in (initializing a 0-root project's default
// directory). It does not create a session.
func (c *Client) PrepareWorkspaceSession(ctx context.Context, id protocol.ID) (*protocol.PrepareWorkspaceSessionResponse, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	res, err := api.PrepareWorkspaceSession(ctx, protocol.PrepareWorkspaceSessionParams{ID: id})
	return res, publicError(err)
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
	// Root relocates the primary root with ADR-0010 session rebasing.
	Root *string
	// Roots replaces the project's directory list without moving session
	// directories; nil leaves roots unchanged, pointer to empty slice clears.
	Roots *[]string
	// PrimaryRoot selects the primary root among roots (optional).
	PrimaryRoot string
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
	if req.Roots != nil {
		wire.Roots = *req.Roots
	}
	if req.PrimaryRoot != "" {
		wire.PrimaryRoot = protocol.NewOptString(req.PrimaryRoot)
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
	// HeldQueueDisposition optionally resolves a user-stopped held queue when
	// sending a new prompt while idle. Empty keeps ordinary admission into
	// the queue (staying paused until resumed); pass KeepQueueAndSend or
	// ClearQueueAndSend for ZCode's confirmed disposition behavior.
	HeldQueueDisposition protocol.HeldQueueDisposition
	// ExpectedHeldQueueItemIDs optionally pins the pending queue IDs a UI
	// confirmation dialog showed, so a concurrent queue change is rejected
	// with 409 held_queue_changed instead of clearing unseen items.
	ExpectedHeldQueueItemIDs []protocol.ID
}

// Prompt admits a prompt into the session's durable inbox. Admission always
// succeeds while the inbox is below its cap; execution limits only delay the
// item. On a queue left paused by a user stop with items still pending,
// HeldQueueDisposition keepQueueAndSend keeps those items held and runs the new
// prompt immediately, and clearQueueAndSend discards them and runs the new
// prompt; an omitted disposition simply enqueues behind the pause. A duplicate
// client-supplied ID returns the stored prompt; reusing an ID for another
// session or type fails with a 409 APIError.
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
	if req.HeldQueueDisposition != "" {
		body.HeldQueueDisposition = protocol.NewOptHeldQueueDisposition(req.HeldQueueDisposition)
	}
	if req.ExpectedHeldQueueItemIDs != nil {
		body.ExpectedHeldQueueItemIds = append([]protocol.ID{}, req.ExpectedHeldQueueItemIDs...)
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

// InterruptOption configures optional behavior of Client.Interrupt. Construct
// values with WithExpectedExecutionID; the zero option list preserves legacy
// session-wide interrupt semantics.
type InterruptOption func(*interruptOptions)

type interruptOptions struct {
	expectedID string
	expected   bool
}

// WithExpectedExecutionID makes Interrupt a generation-targeted stop: the
// server stops the session only when its currently open execution has this
// durable execution ID, and performs a 202 no-op (stopping nothing and leaving
// jobs and claims untouched) on mismatch or when the session is idle. Useful
// when a client showed execution A, clicked Stop, and the HTTP request arrives
// after A already completed and a newer execution B started.
func WithExpectedExecutionID(executionID protocol.ID) InterruptOption {
	return func(o *interruptOptions) {
		o.expectedID = string(executionID)
		o.expected = true
	}
}

// Interrupt asks the session's execution to stop. With no InterruptOption it
// preserves legacy session-wide behavior and sends no request body. The server
// acknowledges with 202 whether or not an execution is running (and also 202
// for a targeted no-op from WithExpectedExecutionID), so the call is safe to
// repeat. A matched or legacy user interrupt closes with execution.interrupted
// (reason user) and flushes partial output. A user interrupt releases the
// durable execution claim, so a later server restart never auto-resumes the
// turn; graceful shutdown interrupts (reason shutdown) keep the claim for
// restart recovery.
func (c *Client) Interrupt(ctx context.Context, sessionID protocol.ID, opts ...InterruptOption) error {
	api, err := c.generated()
	if err != nil {
		return err
	}
	var cfg interruptOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	var req protocol.OptInterruptRequest
	if cfg.expected {
		req = protocol.OptInterruptRequest{
			Value: protocol.InterruptRequest{ExpectedExecutionId: cfg.expectedID},
			Set:   true,
		}
	}
	return publicError(api.InterruptSession(ctx, req, protocol.InterruptSessionParams{ID: sessionID}))
}

// Compact admits a durable manual compaction control and waits for its
// completed compaction. Active sessions compact at a safe Step boundary rather
// than failing busy. Later model requests start with one user
// <conversation-checkpoint> message holding the summary and serialized recent
// context, followed only by messages admitted after the compaction started.
// A session with nothing to compact is `nothing_to_compact`; a failed summary
// is recorded with status `failed` and returns `compaction_failed`.
func (c *Client) Compact(ctx context.Context, sessionID protocol.ID) (*protocol.Compaction, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	compaction, err := api.CompactSession(ctx, protocol.CompactSessionParams{ID: sessionID})
	return compaction, publicError(err)
}

// Generate runs one transient text generation from the session's current
// agent, model, and active history preview without admitting prompt to the
// inbox or writing durable messages or execution events. The server runs the
// session.generate hook (whose result can short-circuit the model call) and
// session.model.request (kind "generate"), plus session http.request and
// http.response hooks on the model's HTTP traffic; experimental.ws.* and
// aisdk.* hooks are schema-only and never fire. Usage carries the normalized
// counts and advisory costUSD when the provider reported usage. A failed model
// call surfaces as an *APIError (502 with the provider code, or 429 for rate
// limits); a missing session is 404 session_not_found.
func (c *Client) Generate(ctx context.Context, sessionID protocol.ID, prompt string) (*protocol.GenerateResponse, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	out, err := api.GenerateSession(ctx, &protocol.GenerateRequest{Prompt: prompt}, protocol.GenerateSessionParams{ID: sessionID})
	return out, publicError(err)
}
