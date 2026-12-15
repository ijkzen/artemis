package daemon

import (
	"context"
	"errors"
	"net/http"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/inboxlock"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// The queue-management endpoints behind the composer's queue panel. Every
// mutation is a durable event append except the edit lock, which is
// memory-only and transient like the asks the question broker holds.

// inboxOpError maps a store queue operation's failures to the API's typed
// shapes. A missing session is checked by the caller; here a missing item is
// the not-found shape.
func inboxOpError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, state.ErrInboxState):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"item_not_pending", "the inbox item is not pending")
	case errors.Is(err, state.ErrTooManyAttachments):
		return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"too_many_attachments", "a message may carry at most 8 attachments")
	case errors.Is(err, state.ErrMessageAttachmentsTooLarge):
		return apierr.New(http.StatusRequestEntityTooLarge, apierr.TypePayloadTooLarge,
			"payload_too_large", "a message may carry at most 40 MiB of attachments")
	case errors.Is(err, state.ErrInvalidAttachment):
		return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_attachment", "an attachment is missing or belongs to another session")
	case errors.Is(err, state.ErrNotFound):
		return notFound(err, "item_not_found", "inbox item not found")
	default:
		return err
	}
}

// RemoveInboxItem implements DELETE /api/v1/sessions/{id}/inbox/{itemID}.
func (h *Handler) RemoveInboxItem(ctx context.Context, params protocol.RemoveInboxItemParams) error {
	sessionID := string(params.ID)
	if _, err := h.store.GetSession(ctx, sessionID); err != nil {
		return notFound(err, "session_not_found", "session not found")
	}
	itemID := string(params.ItemID)
	if err := h.store.WithdrawItem(ctx, sessionID, itemID); err != nil {
		return inboxOpError(err)
	}
	// The withdrawn item's lock leaves with it, so an edit another window was
	// preparing does not wedge the queue.
	if h.inboxLocks != nil {
		h.inboxLocks.Release(sessionID, itemID)
	}
	return nil
}

// EditInboxItem implements PATCH /api/v1/sessions/{id}/inbox/{itemID}. The
// ownership check and the append run inside the lock broker's critical
// section, so a release cannot slip between them.
func (h *Handler) EditInboxItem(ctx context.Context, req *protocol.InboxEditRequest, params protocol.EditInboxItemParams) error {
	if h.runtime != nil && !h.runtime.Accepting() {
		return apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"shutting_down", "the server is shutting down")
	}
	sessionID := string(params.ID)
	if _, err := h.store.GetSession(ctx, sessionID); err != nil {
		return notFound(err, "session_not_found", "session not found")
	}
	if h.inboxLocks == nil {
		return apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"edit_locks_unavailable", "inbox edit locks are not available in this build")
	}
	itemID := string(params.ItemID)
	attachmentIDs := make([]string, len(req.Attachments))
	for i, ref := range req.Attachments {
		attachmentIDs[i] = string(ref.AttachmentID)
	}
	text := req.Text.Or("")
	if text == "" && len(attachmentIDs) == 0 {
		return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"empty_prompt", "a prompt needs text or at least one attachment")
	}
	held, err := h.inboxLocks.EditAndRelease(sessionID, itemID, req.Editor, func() error {
		_, err := h.store.EditItem(ctx, sessionID, itemID, text, attachmentIDs)
		return err
	})
	if err != nil {
		return inboxOpError(err)
	}
	if !held {
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"edit_not_held", "the caller does not hold the item's edit lock")
	}
	return nil
}

// LockInboxItemEdit implements POST /api/v1/sessions/{id}/inbox/{itemID}/lock.
func (h *Handler) LockInboxItemEdit(ctx context.Context, req *protocol.InboxEditLock, params protocol.LockInboxItemEditParams) error {
	sessionID := string(params.ID)
	if _, err := h.store.GetSession(ctx, sessionID); err != nil {
		return notFound(err, "session_not_found", "session not found")
	}
	if h.inboxLocks == nil {
		return apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"edit_locks_unavailable", "inbox edit locks are not available in this build")
	}
	itemID := string(params.ItemID)
	item, err := h.store.GetInboxItem(ctx, itemID)
	switch {
	case err == nil && item.SessionID == sessionID &&
		item.State == protocol.InboxStatePending && item.Delivery == protocol.InboxDeliveryQueue:
	case errors.Is(err, state.ErrNotFound):
		return notFound(err, "item_not_found", "inbox item not found")
	case err != nil:
		return err
	default:
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"item_not_pending", "the inbox item is not pending")
	}
	switch err := h.inboxLocks.Lock(sessionID, itemID, req.Editor); {
	case err == nil:
		return nil
	case errors.Is(err, inboxlock.ErrLocked):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"edit_locked", "the item is being edited in another window or device")
	case errors.Is(err, inboxlock.ErrHeld):
		return apierr.New(http.StatusTooManyRequests, apierr.TypeTooManyRequests,
			"edit_lock_busy", "the editor already holds a lock")
	default:
		return err
	}
}

// ReleaseInboxItemEdit implements POST
// /api/v1/sessions/{id}/inbox/{itemID}/release. Releasing an unlocked item
// succeeds, so an orphaned lock is always recoverable.
func (h *Handler) ReleaseInboxItemEdit(ctx context.Context, params protocol.ReleaseInboxItemEditParams) error {
	sessionID := string(params.ID)
	if _, err := h.store.GetSession(ctx, sessionID); err != nil {
		return notFound(err, "session_not_found", "session not found")
	}
	itemID := string(params.ItemID)
	if _, err := h.store.GetInboxItem(ctx, itemID); err != nil {
		return inboxOpError(err)
	}
	if h.inboxLocks != nil {
		h.inboxLocks.Release(sessionID, itemID)
	}
	return nil
}

// PromoteInboxItem implements POST
// /api/v1/sessions/{id}/inbox/{itemID}/promote: run the queued item now. The
// running execution, if any, is interrupted as superseded.
func (h *Handler) PromoteInboxItem(ctx context.Context, params protocol.PromoteInboxItemParams) error {
	if h.runtime != nil && !h.runtime.Accepting() {
		return apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"shutting_down", "the server is shutting down")
	}
	sessionID := string(params.ID)
	session, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		return notFound(err, "session_not_found", "session not found")
	}
	if err := h.store.PromoteItem(ctx, sessionID, string(params.ItemID)); err != nil {
		return inboxOpError(err)
	}
	if h.runtime != nil {
		h.runtime.PromoteInbox(sessionID)
		h.runtime.Wake(ctx, sessionID, session.WorkspaceID)
	}
	return nil
}

// ReorderInbox implements POST /api/v1/sessions/{id}/inbox/reorder.
func (h *Handler) ReorderInbox(ctx context.Context, req *protocol.InboxReorderRequest, params protocol.ReorderInboxParams) error {
	sessionID := string(params.ID)
	if _, err := h.store.GetSession(ctx, sessionID); err != nil {
		return notFound(err, "session_not_found", "session not found")
	}
	itemIDs := make([]string, len(req.Items))
	for i, id := range req.Items {
		itemIDs[i] = string(id)
	}
	return inboxOpError(h.store.ReorderInbox(ctx, sessionID, itemIDs))
}

// ResumeInbox implements POST /api/v1/sessions/{id}/inbox/resume. The queue
// pauses itself on a stop or a failure; there is no endpoint to pause by
// hand.
func (h *Handler) ResumeInbox(ctx context.Context, params protocol.ResumeInboxParams) error {
	sessionID := string(params.ID)
	session, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		return notFound(err, "session_not_found", "session not found")
	}
	if err := h.store.ResumeInbox(ctx, sessionID); err != nil {
		return inboxOpError(err)
	}
	if h.runtime != nil {
		h.runtime.Wake(ctx, sessionID, session.WorkspaceID)
	}
	return nil
}
