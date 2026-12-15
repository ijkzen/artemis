package ui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
)

// The queue panel's wiring: the composer reads the projection, and the
// effects post through the active server's core. Errors the user should see
// come back as a one-shot toast through the composer's notice.

// randomToken is the editor identity's random body.
func randomToken() string {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

// queueEntries reads the open session's pending queue items, in their send
// order, joined with the previews the projection keeps for them.
func (d *Desktop) queueEntries() []QueueEntry {
	_, proj, ok := d.activeSession()
	if !ok || proj.Stale {
		// A stale projection is untrusted: the transcript withholds its rows
		// and the queue panel withholds its own.
		return nil
	}
	var out []QueueEntry
	for _, item := range proj.Inbox {
		if string(item.State) != "pending" || string(item.Delivery) != "queue" {
			continue
		}
		entry := QueueEntry{ID: string(item.ID)}
		if preview, ok := proj.InboxPreviews[item.ID]; ok {
			entry.Text = preview.Text
			for _, attachment := range preview.Attachments {
				entry.Attachments = append(entry.Attachments, QueueAttachment{
					ID:   string(attachment.ID),
					Name: attachment.Filename,
				})
			}
		}
		if lock, ok := item.EditLock.Get(); ok {
			entry.EditLock = lock.Editor
		}
		out = append(out, entry)
	}
	return out
}

// queuePaused reads the open session's queue pause and its reason.
func (d *Desktop) queuePaused() (bool, string) {
	_, proj, ok := d.activeSession()
	if !ok {
		return false, ""
	}
	paused, _ := proj.Session.InboxPaused.Get()
	reason, _ := proj.Session.InboxPauseReason.Get()
	return paused, string(reason)
}

// queueWithdraw removes one queued item.
func (d *Desktop) queueWithdraw(id string) {
	server, session, ok := d.activeSession()
	if !ok {
		return
	}
	go func() {
		_ = server.RemoveInboxItem(context.Background(), session.Session.ID, clientcore.ID(id))
	}()
}

// queueRunNow promotes one queued item: the running execution yields.
func (d *Desktop) queueRunNow(id string) {
	server, session, ok := d.activeSession()
	if !ok {
		return
	}
	go func() {
		_ = server.PromoteInboxItem(context.Background(), session.Session.ID, clientcore.ID(id))
	}()
}

// queueReorder applies the dragged send order.
func (d *Desktop) queueReorder(ids []string) {
	server, session, ok := d.activeSession()
	if !ok {
		return
	}
	items := make([]clientcore.ID, len(ids))
	for i, id := range ids {
		items[i] = clientcore.ID(id)
	}
	go func() {
		_ = server.ReorderInbox(context.Background(), session.Session.ID, items)
	}()
}

// queueResume releases the queue's pause.
func (d *Desktop) queueResume() {
	server, session, ok := d.activeSession()
	if !ok {
		return
	}
	go func() {
		_ = server.ResumeInbox(context.Background(), session.Session.ID)
	}()
}

// queueBeginEdit takes the item's edit lock and delivers its content into
// the composer when the lock lands; a refusal delivers the reason instead.
func (d *Desktop) queueBeginEdit(id string, deliver func(notice, text string, names, ids []string)) {
	server, session, ok := d.activeSession()
	if !ok {
		deliver("composer.queue.gone", "", nil, nil)
		return
	}
	go func() {
		err := <-server.LockInboxItemEdit(context.Background(), session.Session.ID, clientcore.ID(id), d.editorID)
		if err != nil {
			d.onMain(func() {
				deliver(queueEditNotice(err), "", nil, nil)
			})
			return
		}
		text, names, ids := d.queueItemContent(id)
		d.onMain(func() {
			deliver("", text, names, ids)
		})
	}()
}

// queueItemContent reads the queued item's text and attachment names from
// the projection, through its preview or its message.
func (d *Desktop) queueItemContent(id string) (text string, names, ids []string) {
	_, proj, ok := d.activeSession()
	if !ok {
		return "", nil, nil
	}
	if preview, ok := proj.InboxPreviews[clientcore.ID(id)]; ok {
		text = preview.Text
		for _, attachment := range preview.Attachments {
			names = append(names, attachment.Filename)
			ids = append(ids, string(attachment.ID))
		}
	}
	return text, names, ids
}

// queueSubmitEdit posts the replacement in place and releases the lock.
func (d *Desktop) queueSubmitEdit(id, text string, attachments []clientcore.AttachmentRef) {
	server, session, ok := d.activeSession()
	if !ok {
		return
	}
	go func() {
		err := <-server.EditInboxItem(context.Background(), session.Session.ID, clientcore.ID(id), clientcore.InboxEditInput{
			Editor:      d.editorID,
			Text:        text,
			Attachments: attachments,
		})
		if err != nil {
			d.onMain(func() {
				d.composer.notice = queueEditNotice(err)
			})
		}
	}()
}

// queueReleaseEdit releases the item's edit lock, whoever holds it.
func (d *Desktop) queueReleaseEdit(id string) {
	server, session, ok := d.activeSession()
	if !ok {
		return
	}
	go func() {
		_ = server.ReleaseInboxItemEdit(context.Background(), session.Session.ID, clientcore.ID(id))
	}()
}

// queueEditHeld reports whether the item is still a pending queue item; a
// delivered or removed one invalidates the edit in progress. A lock the
// transient event has not delivered yet reads as held, so the edit survives
// the event's arrival gap.
func (d *Desktop) queueEditHeld(id string) bool {
	_, proj, ok := d.activeSession()
	if !ok {
		return false
	}
	for _, item := range proj.Inbox {
		if string(item.ID) != id {
			continue
		}
		if string(item.State) != "pending" || string(item.Delivery) != "queue" {
			return false
		}
		lock, _ := item.EditLock.Get()
		return lock.Editor == "" || lock.Editor == d.editorID
	}
	return false
}

// queueEditNotice maps a refused edit's API failure to the localized toast.
func queueEditNotice(err error) string {
	var api *clientkit.APIError
	if !errors.As(err, &api) {
		return "composer.queue.editFailed"
	}
	switch {
	case api.Status == http.StatusConflict && api.Code == "edit_locked":
		return "composer.queue.lockedByOther"
	case api.Status == http.StatusConflict && api.Code == "item_not_pending":
		return "composer.queue.notEditable"
	case api.Status == http.StatusTooManyRequests:
		return "composer.queue.editBusy"
	case api.Status == http.StatusConflict && api.Code == "edit_not_held":
		return "composer.queue.lockedByOther"
	default:
		return "composer.queue.editFailed"
	}
}
