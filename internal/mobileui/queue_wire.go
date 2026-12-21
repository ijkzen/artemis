package mobileui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
)

// The queue panel's wiring for the touch shell: the composer reads the
// projection, and the effects post through the active server's core. The
// editor identity is generated per process — the touch shell keeps no
// preference file, so a lock its own earlier launch took reads as another
// editor's and stays releasable.

// queueEditorToken generates the lock identity.
func queueEditorToken() string {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	return "ed_" + hex.EncodeToString(buf)
}

// queueEntries reads the open session's pending queue items, joined with the
// previews the projection keeps for them.
func (m *Mobile) queueEntries() []QueueEntry {
	_, proj, ok := m.activeSession()
	if !ok || proj.Stale {
		// A stale projection is untrusted: the panel withholds its rows.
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
func (m *Mobile) queuePaused() (bool, string) {
	_, proj, ok := m.activeSession()
	if !ok {
		return false, ""
	}
	paused, _ := proj.Session.InboxPaused.Get()
	reason, _ := proj.Session.InboxPauseReason.Get()
	return paused, string(reason)
}

// queueWithdraw removes one queued item.
func (m *Mobile) queueWithdraw(id string) {
	server, session, ok := m.activeSession()
	if !ok {
		return
	}
	go func() {
		_ = server.RemoveInboxItem(context.Background(), session.Session.ID, clientcore.ID(id))
	}()
}

// queueRunNow promotes one queued item.
func (m *Mobile) queueRunNow(id string) {
	server, session, ok := m.activeSession()
	if !ok {
		return
	}
	go func() {
		_ = server.PromoteInboxItem(context.Background(), session.Session.ID, clientcore.ID(id))
	}()
}

// queueReorder applies the panel's new send order.
func (m *Mobile) queueReorder(ids []string) {
	server, session, ok := m.activeSession()
	if !ok {
		return
	}
	items := make([]clientcore.ID, 0, len(ids))
	for _, id := range ids {
		items = append(items, clientcore.ID(id))
	}
	go func() {
		_ = server.ReorderInbox(context.Background(), session.Session.ID, items)
	}()
}

// queueResume releases the queue's pause.
func (m *Mobile) queueResume() {
	server, session, ok := m.activeSession()
	if !ok {
		return
	}
	go func() {
		_ = server.ResumeInbox(context.Background(), session.Session.ID)
	}()
}

// queueBeginEdit takes the item's edit lock and delivers its content into
// the composer when the lock lands.
func (m *Mobile) queueBeginEdit(id string, deliver func(notice, text string, names, ids []string)) {
	server, session, ok := m.activeSession()
	if !ok {
		deliver("composer.queue.gone", "", nil, nil)
		return
	}
	go func() {
		err := <-server.LockInboxItemEdit(context.Background(), session.Session.ID, clientcore.ID(id), m.editorID)
		if err != nil {
			m.onMain(func() {
				deliver(queueEditNotice(err), "", nil, nil)
			})
			return
		}
		var text string
		var names, ids []string
		if _, proj, ok := m.activeSession(); ok {
			if preview, ok := proj.InboxPreviews[clientcore.ID(id)]; ok {
				text = preview.Text
				for _, attachment := range preview.Attachments {
					names = append(names, attachment.Filename)
					ids = append(ids, string(attachment.ID))
				}
			}
		}
		m.onMain(func() {
			deliver("", text, names, ids)
		})
	}()
}

// queueSubmitEdit posts the replacement in place and releases the lock.
func (m *Mobile) queueSubmitEdit(id, text string, attachments []clientcore.AttachmentRef) {
	server, session, ok := m.activeSession()
	if !ok {
		return
	}
	go func() {
		err := <-server.EditInboxItem(context.Background(), session.Session.ID, clientcore.ID(id), clientcore.InboxEditInput{
			Editor:      m.editorID,
			Text:        text,
			Attachments: attachments,
		})
		if err != nil {
			m.onMain(func() {
				m.composer.notice = queueEditNotice(err)
			})
		}
	}()
}

// queueReleaseEdit releases the item's edit lock, whoever holds it.
func (m *Mobile) queueReleaseEdit(id string) {
	server, session, ok := m.activeSession()
	if !ok {
		return
	}
	go func() {
		_ = server.ReleaseInboxItemEdit(context.Background(), session.Session.ID, clientcore.ID(id))
	}()
}

// queueEditHeld reports whether the item is still a pending queue item; the
// lock event's arrival gap reads as held.
func (m *Mobile) queueEditHeld(id string) bool {
	_, proj, ok := m.activeSession()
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
		return lock.Editor == "" || lock.Editor == m.editorID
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
