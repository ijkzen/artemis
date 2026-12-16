package ui

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The composer's queue panel, aligned with the reference's
// ConversationQueuePanel: the pending prompts of a busy session list above
// the input, each one truncated to a line with its drag handle, a steer
// button, an edit and a remove action. The queue pauses itself when a
// response is stopped or a turn fails, and the banner offers the resume.

// The panel's measured geometry, from the reference: a 4px-padded sheet
// whose list rows sit 2px apart, each row 36px tall for one line of text.
const (
	queueRowMinHeight = 36
	queueRowRadius    = 12
	// queuePanelRadius is the composer shell's 16px: the sheet joins the
	// input surface with top corners only.
	queuePanelRadius = 16
)

// QueueAttachment is one file a queued item carries.
type QueueAttachment struct {
	// ID is the server attachment the edit submit re-references.
	ID string
	// Name is the file name the row shows.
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

// The edit lock's three owners a row can show.
const (
	queueLockNone  = ""
	queueLockSelf  = "self"
	queueLockOther = "other"
)

// QueuePanel is the queue panel's data and effects, wired by the app. Items
// nil hides the panel.
type QueuePanel struct {
	// Items lists the pending queue items in their send order.
	Items func() []QueueEntry
	// Paused reads the queue's pause and its reason: `stopped` after the
	// user stopped a response, `error` after a failed turn.
	Paused func() (paused bool, reason string)
	// Withdraw removes one item from the queue.
	Withdraw func(id string)
	// RunNow promotes one item: the running execution, if any, yields.
	RunNow func(id string)
	// Reorder applies the list's new send order.
	Reorder func(ids []string)
	// Resume releases the queue's pause.
	Resume func()
	// BeginEdit takes the item's edit lock. The item's text and attachment
	// names arrive through deliver once the lock lands; a non-empty notice
	// names why not, localized.
	BeginEdit func(id string, deliver func(notice, text string, names, ids []string))
	// SubmitEdit replaces the item's content in place and releases the lock.
	SubmitEdit func(id, text string, attachments []clientcore.AttachmentRef)
	// CancelEdit releases the item's edit lock without an edit.
	CancelEdit func(id string)
	// EditHeld reports whether the item is still a pending queue item; a
	// delivered or removed item invalidates the edit in progress.
	EditHeld func(id string) bool
}

// queueEditState is the composer's side of an edit in progress: the item's
// text sits in the draft, the displaced draft waits in the stash, and the
// panel row shows its placeholder.
type queueEditState struct {
	item     string
	stash    string
	files    []AttachedFile
	lockWait string
}

// queuePanelView renders the sheet above the input: the pause banner when
// the queue holds, then the items.
func (co *composer) queuePanelView(c *ui.Context) {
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
	// The sheet joins the input well: top corners round, the bottom edge
	// borderless so one straight seam meets the well's own hairline.
	sheet := ui.Column(c.Key("queue-sheet")).Padding(4).Gap(2).
		Radius(queuePanelRadius, queuePanelRadius, 0, 0).
		BorderWidth(0.5, 0.5, 0, 0.5).BorderColor(t.Border).
		Background(clientui.QueueSheetSurface(t))
	sheet.Children(func() {
		if paused {
			co.queuePauseBanner(c, reason)
		}
		// The row order is the send order, and a drag rewrites it.
		co.queueList.Key = func(i int) any { return entries[i].ID }
		co.queueList.Reorder = func(rows []int, to int) {
			ids := make([]string, 0, len(entries))
			for _, entry := range entries {
				ids = append(ids, entry.ID)
			}
			ids = spliceIDs(ids, rows, to)
			if q.Reorder != nil {
				q.Reorder(ids)
			}
		}
		ui.List(c, &co.queueList, len(entries), func(i int) {
			co.queueRowView(c, entries[i])
		}).Gap(2)
	})
}

// spliceIDs applies one drag's move to the ID order: the dragged indexes
// leave their places and insert before the target row.
func spliceIDs(ids []string, rows []int, to int) []string {
	if len(rows) == 0 {
		return ids
	}
	moving := make(map[int]bool, len(rows))
	for _, row := range rows {
		moving[row] = true
	}
	rest := make([]string, 0, len(ids))
	for i, id := range ids {
		if !moving[i] {
			rest = append(rest, id)
		}
	}
	// `to` names a row before which the drop lands, counted in the list's
	// own numbering; compact the target the same way the list compacted.
	insert := to
	for _, row := range rows {
		if to > row {
			insert--
		}
	}
	if insert < 0 {
		insert = 0
	}
	if insert > len(rest) {
		insert = len(rest)
	}
	out := make([]string, 0, len(ids))
	out = append(out, rest[:insert]...)
	for _, row := range rows {
		out = append(out, ids[row])
	}
	out = append(out, rest[insert:]...)
	return out
}

// queuePauseBanner is the paused queue's one-line banner with its resume.
func (co *composer) queuePauseBanner(c *ui.Context, reason string) {
	t := c.Theme()
	key := "composer.queue.paused.generic"
	switch reason {
	case "stopped":
		key = "composer.queue.paused.stopped"
	case "error":
		key = "composer.queue.paused.error"
	}
	ui.Row(c.Key("queue-paused")).MinHeight(40).Gap(12).Padding(8, 12).
		Radius(queueRowRadius).Border(1, t.Border).Background(t.Surface).
		AlignItems(ui.Center).Children(func() {
		ui.Text(c, msg(c, key, nil)).FontSize(14).Grow(1).SingleLine()
		resume := ui.Button(c.Key("queue-resume"), "").Label(msg(c, "composer.queue.resumeHint", nil)).
			Children(func() {
				ui.Text(c, msg(c, "composer.queue.resume", nil)).FontSize(14).TextColor(t.TextMuted)
			})
		if resume.Clicked() && co.actions.Queue.Resume != nil {
			co.actions.Queue.Resume()
		}
	})
}

// queueRowView is one queued item: the drag affordance, its one-line text
// with the attachment names below, and the steer, edit, and remove actions.
// An item another editor holds shows the held notice instead of the actions.
func (co *composer) queueRowView(c *ui.Context, entry QueueEntry) {
	t := c.Theme()
	key := "queue-row-" + entry.ID
	row := ui.Row(c.Key(key)).MinHeight(queueRowMinHeight).Gap(8).
		Padding(4, 4, 4, 8).Radius(queueRowRadius).AlignItems(ui.Center)
	if co.queueEdit.lockWait == entry.ID {
		row.Opacity(0.6)
	} else if row.Hovered() {
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		ui.Icon(c, icons.GripVertical).FontSize(14).TextColor(t.TextMuted)
		text := ui.Column(c.Key(key + "-body")).Grow(1).Gap(2).MinWidth(0)
		text.Children(func() {
			ui.Text(c, entry.Text).FontSize(14).TextColor(t.Text).SingleLine()
			if names := queueAttachmentNames(entry); names != "" {
				ui.Text(c, names).FontSize(12).TextColor(t.TextMuted).SingleLine()
			}
		})
		switch owner := co.queueLockOwner(entry); owner {
		case queueLockSelf:
			// The composer below holds this item's text.
			place := ui.Button(c.Key(key+"-editing"), "").Label(msg(c, "composer.queue.editingBelow", nil)).
				Children(func() {
					ui.Icon(c, icons.Pencil).FontSize(14).TextColor(t.TextMuted)
					ui.Text(c, msg(c, "composer.queue.editingBelow", nil)).FontSize(12).TextColor(t.TextMuted)
				})
			if place.Clicked() {
				co.focusPending = true
			}
		case queueLockOther:
			ui.Text(c, msg(c, "composer.queue.lockedByOther", nil)).FontSize(12).TextColor(t.TextMuted).SingleLine()
			release := ui.Button(c.Key(key+"-release"), "").Label(msg(c, "composer.queue.release", nil)).
				Children(func() {
					ui.Text(c, msg(c, "composer.queue.release", nil)).FontSize(12).TextColor(t.TextMuted)
				})
			if release.Clicked() && co.actions.Queue.CancelEdit != nil {
				co.actions.Queue.CancelEdit(entry.ID)
			}
		default:
			if entry.EditLock != "" {
				// Another window's lock is in flight to us; the row keeps
				// its actions this frame.
				break
			}
			steer := ui.Button(c.Key(key+"-steer"), "").Label(msg(c, "composer.queue.sendNow", nil)).
				Children(func() {
					ui.Icon(c, icons.ArrowUp).FontSize(14).TextColor(t.Text)
					ui.Text(c, msg(c, "composer.queue.sendNow", nil)).FontSize(14).TextColor(t.Text)
				})
			if steer.Clicked() && co.actions.Queue.RunNow != nil {
				co.actions.Queue.RunNow(entry.ID)
			}
			editLabel := msg(c, "composer.queue.edit", nil)
			edit := ui.Button(c.Key(key+"-edit"), "").Label(editLabel)
			clientui.Tooltip(c, edit, editLabel)
			edit.Children(func() {
				ui.Icon(c, icons.Pencil).FontSize(16).TextColor(t.TextMuted)
			})
			if edit.Clicked() {
				co.beginQueueEdit(entry)
			}
			removeLabel := msg(c, "composer.queue.remove", nil)
			remove := ui.Button(c.Key(key+"-remove"), "").Label(removeLabel)
			clientui.Tooltip(c, remove, removeLabel)
			remove.Children(func() {
				ui.Icon(c, icons.Trash).FontSize(16).TextColor(t.TextMuted)
			})
			if remove.Clicked() && co.actions.Queue.Withdraw != nil {
				co.actions.Queue.Withdraw(entry.ID)
			}
		}
	})
}

// queueLockOwner names who holds an item's edit: nobody, this composer, or
// another window.
func (co *composer) queueLockOwner(entry QueueEntry) string {
	switch {
	case co.queueEdit.item == entry.ID:
		return queueLockSelf
	case entry.EditLock != "" && co.queueEditor != "" && entry.EditLock != co.queueEditor:
		return queueLockOther
	default:
		return queueLockNone
	}
}

// beginQueueEdit asks for the item's lock and, when it lands, swaps the item
// into the composer: the draft in progress waits in the stash.
func (co *composer) beginQueueEdit(entry QueueEntry) {
	q := co.actions.Queue
	if q.BeginEdit == nil || co.queueEdit.item != "" || co.queueEdit.lockWait != "" {
		return
	}
	co.queueEdit.lockWait = entry.ID
	q.BeginEdit(entry.ID, func(notice, text string, names []string, ids []string) {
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
		co.focusPending = true
	})
}

// submitQueueEdit posts the replacement and leaves edit mode at once; the
// events reconcile the row, and the displaced draft comes back.
func (co *composer) submitQueueEdit() {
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
func (co *composer) cancelQueueEdit() {
	if co.queueEdit.item == "" {
		return
	}
	if co.actions.Queue.CancelEdit != nil {
		co.actions.Queue.CancelEdit(co.queueEdit.item)
	}
	co.endQueueEdit()
}

// endQueueEdit leaves edit mode and brings the stash back.
func (co *composer) endQueueEdit() {
	co.setPrompt(co.queueEdit.stash)
	co.attachments = co.queueEdit.files
	co.queueEdit = queueEditState{}
}

// queueEditInvalidated ends an edit whose item left the queue: the text
// stays in the composer as an ordinary draft, and the stash is dropped.
func (co *composer) queueEditInvalidated() {
	co.queueEdit = queueEditState{}
	co.notice = "composer.queue.gone"
}

// queueEditBar is the composer's editing notice above the input: what the
// row is, and the cancel that gives the text back.
func (co *composer) queueEditBar(c *ui.Context) {
	t := c.Theme()
	ui.Row(c.Key("queue-edit-bar")).Gap(8).Padding(4, 8).
		Background(t.Surface).Radius(8).AlignItems(ui.Center).Children(func() {
		ui.Icon(c, icons.Pencil).FontSize(14).TextColor(t.TextMuted)
		ui.Text(c, msg(c, "composer.queue.editing", nil)).FontSize(12).TextColor(t.TextMuted).Grow(1).SingleLine()
		cancel := ui.Button(c.Key("queue-edit-cancel"), "").Label(msg(c, "composer.queue.cancel", nil)).
			Children(func() {
				ui.Text(c, msg(c, "composer.queue.cancel", nil)).FontSize(12).TextColor(t.TextMuted)
			})
		if cancel.Clicked() {
			co.cancelQueueEdit()
		}
	})
}

// queueAttachmentNames is the row's attachment line: the names comma-joined,
// as the reference shows them.
func queueAttachmentNames(entry QueueEntry) string {
	names := make([]string, len(entry.Attachments))
	for i, attachment := range entry.Attachments {
		names[i] = attachment.Name
	}
	return strings.Join(names, ", ")
}
