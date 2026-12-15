package clientkit

import (
	"context"
	"net/http"
	"net/url"

	"github.com/ijkzen/artemis/protocol"
)

// The queue-management commands the composer's queue panel posts. Every one
// is authoritative on the server; the durable events the log broadcasts are
// what the projection reads back.

func inboxItemPath(session, item protocol.ID) string {
	return "/api/v1/sessions/" + url.PathEscape(string(session)) +
		"/inbox/" + url.PathEscape(string(item))
}

// RemoveInboxItem removes a pending item from the queue. The message it
// would have delivered is withdrawn with it.
func (c *Connection) RemoveInboxItem(ctx context.Context, session, item protocol.ID) error {
	return c.sendJSON(ctx, http.MethodDelete, inboxItemPath(session, item), nil, nil)
}

// EditInboxItem replaces a pending item's content in place. The caller must
// hold the item's edit lock for the editor it names.
func (c *Connection) EditInboxItem(ctx context.Context, session, item protocol.ID, req *protocol.InboxEditRequest) error {
	return c.sendJSON(ctx, http.MethodPatch, inboxItemPath(session, item), req, nil)
}

// LockInboxItemEdit takes the item's edit lock for the editor.
func (c *Connection) LockInboxItemEdit(ctx context.Context, session, item protocol.ID, editor string) error {
	return c.postJSON(ctx, inboxItemPath(session, item)+"/lock", &protocol.InboxEditLock{Editor: editor}, nil)
}

// ReleaseInboxItemEdit releases the item's edit lock, whoever holds it.
func (c *Connection) ReleaseInboxItemEdit(ctx context.Context, session, item protocol.ID) error {
	return c.postJSON(ctx, inboxItemPath(session, item)+"/release", nil, nil)
}

// PromoteInboxItem runs the queued item now: the running execution, if any,
// is interrupted as superseded.
func (c *Connection) PromoteInboxItem(ctx context.Context, session, item protocol.ID) error {
	return c.postJSON(ctx, inboxItemPath(session, item)+"/promote", nil, nil)
}

// ReorderInbox applies the listed order to the session's pending items.
func (c *Connection) ReorderInbox(ctx context.Context, session protocol.ID, items []protocol.ID) error {
	path := "/api/v1/sessions/" + url.PathEscape(string(session)) + "/inbox/reorder"
	return c.postJSON(ctx, path, &protocol.InboxReorderRequest{Items: items}, nil)
}

// ResumeInbox clears the session's queue pause. The queue pauses itself when
// a response is stopped or a turn fails.
func (c *Connection) ResumeInbox(ctx context.Context, session protocol.ID) error {
	path := "/api/v1/sessions/" + url.PathEscape(string(session)) + "/inbox/resume"
	return c.postJSON(ctx, path, nil, nil)
}
