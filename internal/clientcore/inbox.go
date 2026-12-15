package clientcore

import (
	"context"

	"github.com/ijkzen/artemis/protocol"
)

// The queue-management commands. Each posts through the owner goroutine and
// reports the request's error; the durable events the log broadcasts are what
// reconcile the projection, so no reply carries state.

// RemoveInboxItem removes a pending queue item. The message it would have
// delivered is withdrawn with it.
func (s *ServerCore) RemoveInboxItem(ctx context.Context, session, item protocol.ID) <-chan error {
	result := make(chan error, 1)
	if !s.enqueue(func() {
		result <- s.conn.RemoveInboxItem(ctx, session, item)
	}) {
		result <- ErrUnknownServer
	}
	return result
}

// InboxEditInput is one queued item's replacement content.
type InboxEditInput struct {
	// Editor is the editor identity that holds the item's edit lock.
	Editor string
	Text   string
	// Attachments replace the message's with, in part order.
	Attachments []protocol.AttachmentRef
}

// EditInboxItem replaces a pending queue item's content in place. The caller
// must hold the item's edit lock for the editor it names.
func (s *ServerCore) EditInboxItem(ctx context.Context, session, item protocol.ID, in InboxEditInput) <-chan error {
	result := make(chan error, 1)
	if !s.enqueue(func() {
		result <- s.conn.EditInboxItem(ctx, session, item, &protocol.InboxEditRequest{
			Editor:      in.Editor,
			Text:        optString(in.Text),
			Attachments: in.Attachments,
		})
	}) {
		result <- ErrUnknownServer
	}
	return result
}

// LockInboxItemEdit takes a pending item's edit lock for the editor, so the
// composer can load it for a rewrite while every other client sees it held.
func (s *ServerCore) LockInboxItemEdit(ctx context.Context, session, item protocol.ID, editor string) <-chan error {
	result := make(chan error, 1)
	if !s.enqueue(func() {
		result <- s.conn.LockInboxItemEdit(ctx, session, item, editor)
	}) {
		result <- ErrUnknownServer
	}
	return result
}

// ReleaseInboxItemEdit releases the item's edit lock, whoever holds it.
func (s *ServerCore) ReleaseInboxItemEdit(ctx context.Context, session, item protocol.ID) <-chan error {
	result := make(chan error, 1)
	if !s.enqueue(func() {
		result <- s.conn.ReleaseInboxItemEdit(ctx, session, item)
	}) {
		result <- ErrUnknownServer
	}
	return result
}

// PromoteInboxItem runs the queued item now: the running execution, if any,
// is interrupted as superseded.
func (s *ServerCore) PromoteInboxItem(ctx context.Context, session, item protocol.ID) <-chan error {
	result := make(chan error, 1)
	if !s.enqueue(func() {
		result <- s.conn.PromoteInboxItem(ctx, session, item)
	}) {
		result <- ErrUnknownServer
	}
	return result
}

// ReorderInbox applies the listed order to the session's pending items.
func (s *ServerCore) ReorderInbox(ctx context.Context, session protocol.ID, items []protocol.ID) <-chan error {
	result := make(chan error, 1)
	if !s.enqueue(func() {
		result <- s.conn.ReorderInbox(ctx, session, items)
	}) {
		result <- ErrUnknownServer
	}
	return result
}

// ResumeInbox clears the session's queue pause.
func (s *ServerCore) ResumeInbox(ctx context.Context, session protocol.ID) <-chan error {
	result := make(chan error, 1)
	if !s.enqueue(func() {
		result <- s.conn.ResumeInbox(ctx, session)
	}) {
		result <- ErrUnknownServer
	}
	return result
}
