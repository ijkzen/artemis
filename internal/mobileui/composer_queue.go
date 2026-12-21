package mobileui

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The mobile composer's queue panel: the desktop panel's compact form. The
// rows carry the same actions — steer now, edit under a lock, remove — and
// the same pause banner; the row order is the send order, and a drag
// rewrites it as the desktop's drag handle does.

// QueueAttachment is one file a queued item carries.
type QueueAttachment struct {
	ID   string
	Name string
}

// QueueEntry is one pending queue item the panel shows.
type QueueEntry struct {
	ID          string
	Text        string
	Attachments []QueueAttachment
	// EditLock names the editor holding the item's edit lock, empty when
	// none does.
	EditLock string
}

// QueuePanel is the queue panel's data and effects, wired by the app. Items
// nil hides the panel.
type QueuePanel struct {
	// Items lists the pending queue items in their send order.
	Items func() []QueueEntry
	// Paused reads the queue's pause and its reason.
	Paused func() (paused bool, reason string)
	// Withdraw removes one item from the queue.
	Withdraw func(id string)
	// RunNow promotes one item: the running execution, if any, yields.
	RunNow func(id string)
	// Reorder is unused on the touch surface: no drag reorder.
	Reorder func(ids []string)
	// Resume releases the queue's pause.
	Resume func()
	// BeginEdit takes the item's edit lock; the text arrives through
	// deliver once the lock lands, or notice names why not, localized.
	BeginEdit func(id string, deliver func(notice, text string, names, ids []string))
	// SubmitEdit replaces the item's content in place and releases the lock.
	SubmitEdit func(id, text string, attachments []clientcore.AttachmentRef)
	// CancelEdit releases the item's edit lock without an edit.
	CancelEdit func(id string)
	// EditHeld reports whether the item is still a pending queue item.
	EditHeld func(id string) bool
}

// queueEditState is the composer's side of an edit in progress.
type queueEditState struct {
	item     string
	stash    string
	files    []AttachedFile
	lockWait string
}

// The edit lock's owners a row can show.
const (
	queueLockNone  = ""
	queueLockSelf  = "self"
	queueLockOther = "other"
)

// beginQueueEdit asks for the item's lock and swaps the item into the
// composer when it lands; the draft in progress waits in the stash.
func (co *mobileComposer) beginQueueEdit(entry QueueEntry) {
	q := co.actions.Queue
	if q.BeginEdit == nil || co.queueEdit.item != "" || co.queueEdit.lockWait != "" {
		return
	}
	co.queueEdit.lockWait = entry.ID
	q.BeginEdit(entry.ID, func(notice, text string, names, ids []string) {
		co.queueEdit.lockWait = ""
		if notice != "" {
			co.notice = notice
			return
		}
		co.queueEdit = queueEditState{
			item:  entry.ID,
			stash: co.prompt(),
			files: append([]AttachedFile(nil), co.attachments...),
		}
		co.setPrompt(text)
		co.attachments = nil
		for i, name := range names {
			id := ""
			if i < len(ids) {
				id = ids[i]
			}
			ref := clientcore.AttachmentRef{}
			if id != "" {
				ref.AttachmentID = clientcore.ID(id)
			}
			co.attachments = append(co.attachments, AttachedFile{Name: name, Ref: ref})
		}
		co.focus()
	})
}

// submitQueueEdit posts the replacement and leaves edit mode at once.
func (co *mobileComposer) submitQueueEdit() {
	q := co.actions.Queue
	if q.SubmitEdit == nil || co.queueEdit.item == "" {
		return
	}
	text := strings.TrimSpace(co.prompt())
	refs := make([]clientcore.AttachmentRef, 0, len(co.attachments))
	for _, file := range co.attachments {
		if file.Ref.AttachmentID != "" {
			refs = append(refs, file.Ref)
		}
	}
	q.SubmitEdit(co.queueEdit.item, text, refs)
	co.endQueueEdit()
}

// cancelQueueEdit releases the item's lock and restores the displaced draft.
func (co *mobileComposer) cancelQueueEdit() {
	if co.queueEdit.item == "" {
		return
	}
	if co.actions.Queue.CancelEdit != nil {
		co.actions.Queue.CancelEdit(co.queueEdit.item)
	}
	co.endQueueEdit()
}

// endQueueEdit leaves edit mode and brings the stash back.
func (co *mobileComposer) endQueueEdit() {
	co.setPrompt(co.queueEdit.stash)
	co.attachments = co.queueEdit.files
	co.queueEdit = queueEditState{}
}

// queueEditInvalidated ends an edit whose item left the queue; the text
// stays in the composer as an ordinary draft.
func (co *mobileComposer) queueEditInvalidated() {
	co.queueEdit = queueEditState{}
	co.notice = "composer.queue.gone"
}

// queuePanelView is the sheet above the input: the pause banner when the
// queue holds, then the items in their send order — a drag rewrites the
// order, as the desktop panel's drag handle does.
func (co *mobileComposer) queuePanelView(c *ui.Context) {
	q := co.actions.Queue
	if q.Items == nil {
		return
	}
	entries := q.Items()
	if len(entries) == 0 {
		return
	}
	paused, reason := false, ""
	if q.Paused != nil {
		paused, reason = q.Paused()
	}
	t := c.Theme()
	// The sheet joins the well below: its top corners round, its bottom
	// edge borderless so one straight seam meets the well's hairline.
	sheet := ui.Column(c.Key("queue-sheet")).Padding(4).Gap(4).
		Radius(16, 16, 0, 0).BorderWidth(0.5, 0.5, 0, 0.5).BorderColor(t.Border).
		Background(clientui.InputSurface(t))
	sheet.Children(func() {
		if paused {
			co.queuePauseBannerView(c, reason)
		}
		// The row order is the send order, and a drag rewrites it.
		co.queueList.Key = func(i int) any { return entries[i].ID }
		co.queueList.Reorder = func(rows []int, to int) {
			ids := make([]string, 0, len(entries))
			for _, entry := range entries {
				ids = append(ids, entry.ID)
			}
			ids = spliceQueueIDs(ids, rows, to)
			if q.Reorder != nil {
				q.Reorder(ids)
			}
		}
		ui.List(c.Key("queue-list"), &co.queueList, len(entries), func(i int) {
			co.queueRowView(c, entries[i])
		}).Gap(4)
	})
}

// spliceQueueIDs applies one drag's move to the ID order: the dragged
// indexes leave their places and insert before the target row.
func spliceQueueIDs(ids []string, rows []int, to int) []string {
	if len(rows) == 0 {
		return ids
	}
	moved := make([]string, 0, len(rows))
	for _, r := range rows {
		moved = append(moved, ids[r])
	}
	rest := make([]string, 0, len(ids))
	at := 0
	for i, id := range ids {
		if i == to {
			at = len(rest)
		}
		if !queueRowIn(rows, i) {
			rest = append(rest, id)
		}
	}
	if to == len(ids) {
		at = len(rest)
	}
	out := make([]string, 0, len(ids))
	out = append(out, rest[:at]...)
	out = append(out, moved...)
	out = append(out, rest[at:]...)
	return out
}

// queueRowIn reports whether rows holds i.
func queueRowIn(rows []int, i int) bool {
	for _, r := range rows {
		if r == i {
			return true
		}
	}
	return false
}

// queuePauseBannerView is the panel's pause banner: the queue holds after a
// stop or a failed turn, and the banner offers the resume.
func (co *mobileComposer) queuePauseBannerView(c *ui.Context, reason string) {
	q := co.actions.Queue
	t := c.Theme()
	key := "composer.queue.paused.generic"
	switch reason {
	case "stopped":
		key = "composer.queue.paused.stopped"
	case "error":
		key = "composer.queue.paused.error"
	}
	ui.Row(c.Key("queue-paused")).Gap(8).Padding(8, 12).
		Radius(8).BorderWidth(1).BorderColor(t.Border).Background(t.Surface).
		AlignItems(ui.Center).Children(func() {
		ui.Text(c, msg(c, key, nil)).FontSize(12).Grow(1)
		if ui.Button(c.Key("queue-resume"), "").Label(msg(c, "composer.queue.resumeHint", nil)).
			Height(44).Padding(0, 8).Children(func() {
			ui.Text(c, msg(c, "composer.queue.resume", nil)).FontSize(12).TextColor(t.TextMuted)
		}).Clicked() && q.Resume != nil {
			q.Resume()
		}
	})
}

// queueRowView is one queued item: its truncated text, the attachment names,
// and the steer, edit, and remove actions.
func (co *mobileComposer) queueRowView(c *ui.Context, entry QueueEntry) {
	t := c.Theme()
	key := "queue-row-" + entry.ID
	row := ui.Row(c.Key(key)).Gap(8).Padding(8).Radius(8).
		Background(t.Surface).AlignItems(ui.Center)
	if co.queueEdit.lockWait == entry.ID {
		row.Opacity(0.6)
	}
	row.Children(func() {
		// The drag affordance, as the desktop row's grip: the row drags
		// to another place in the send order.
		ui.Icon(c, icons.GripVertical).FontSize(14).TextColor(t.TextMuted).Shrink(0)
		body := ui.Column(c.Key(key + "-body")).Grow(1).Gap(2).MinWidth(0)
		body.Children(func() {
			ui.Text(c, entry.Text).FontSize(13).TextColor(t.Text).MaxLines(2)
			if len(entry.Attachments) > 0 {
				names := make([]string, len(entry.Attachments))
				for i, attachment := range entry.Attachments {
					names[i] = attachment.Name
				}
				ui.Text(c, strings.Join(names, ", ")).FontSize(11).TextColor(t.TextMuted).SingleLine()
			}
		})
		switch owner := co.queueLockOwner(entry); owner {
		case queueLockSelf:
			ui.Text(c, msg(c, "composer.queue.editingBelow", nil)).FontSize(11).TextColor(t.TextMuted)
		case queueLockOther:
			ui.Text(c, msg(c, "composer.queue.lockedByOther", nil)).FontSize(11).TextColor(t.TextMuted)
			if ui.Button(c.Key(key+"-release"), "").Label(msg(c, "composer.queue.release", nil)).
				Height(44).Padding(0, 8).Children(func() {
				ui.Text(c, msg(c, "composer.queue.release", nil)).FontSize(11).TextColor(t.TextMuted)
			}).Clicked() && co.actions.Queue.CancelEdit != nil {
				co.actions.Queue.CancelEdit(entry.ID)
			}
		default:
			if entry.EditLock != "" {
				// Another window's lock is in flight to us.
				break
			}
			if ui.Button(c.Key(key+"-steer"), "").Label(msg(c, "composer.queue.sendNow", nil)).
				Height(44).Padding(0, 8).Children(func() {
				ui.Icon(c, icons.ArrowUp).FontSize(13)
				ui.Text(c, msg(c, "composer.queue.sendNow", nil)).FontSize(12)
			}).Clicked() && co.actions.Queue.RunNow != nil {
				co.actions.Queue.RunNow(entry.ID)
			}
			editLabel := msg(c, "composer.queue.edit", nil)
			edit := ui.Button(c.Key(key+"-edit"), "").Label(editLabel).Height(44).Width(44)
			clientui.Tooltip(c, edit, editLabel)
			if edit.Children(func() {
				ui.Icon(c, icons.Pencil).FontSize(14)
			}).Clicked() {
				co.beginQueueEdit(entry)
			}
			removeLabel := msg(c, "composer.queue.remove", nil)
			remove := ui.Button(c.Key(key+"-remove"), "").Label(removeLabel).Height(44).Width(44)
			clientui.Tooltip(c, remove, removeLabel)
			if remove.Children(func() {
				ui.Icon(c, icons.Trash).FontSize(14)
			}).Clicked() && co.actions.Queue.Withdraw != nil {
				co.actions.Queue.Withdraw(entry.ID)
			}
		}
	})
}

// queueLockOwner names who holds an item's edit.
func (co *mobileComposer) queueLockOwner(entry QueueEntry) string {
	switch {
	case co.queueEdit.item == entry.ID:
		return queueLockSelf
	case entry.EditLock != "" && co.queueEditor != "" && entry.EditLock != co.queueEditor:
		return queueLockOther
	default:
		return queueLockNone
	}
}

// queueEditBar is the editing notice above the input with its cancel.
func (co *mobileComposer) queueEditBar(c *ui.Context) {
	t := c.Theme()
	ui.Row(c.Key("queue-edit-bar")).Gap(8).Padding(4, 8).
		Background(t.Surface).Radius(6).AlignItems(ui.Center).Children(func() {
		ui.Icon(c, icons.Pencil).FontSize(12).TextColor(t.TextMuted)
		ui.Text(c, msg(c, "composer.queue.editing", nil)).FontSize(11).TextColor(t.TextMuted).Grow(1).SingleLine()
		if ui.Button(c.Key("queue-edit-cancel"), "").Label(msg(c, "composer.queue.cancel", nil)).
			Height(44).Padding(0, 8).Children(func() {
			ui.Text(c, msg(c, "composer.queue.cancel", nil)).FontSize(11).TextColor(t.TextMuted)
		}).Clicked() {
			co.cancelQueueEdit()
		}
	})
}
