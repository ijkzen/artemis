package ui

import (
	"context"

	"github.com/egoist/mygo/ui"
	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// heldQueueSendState is the pending ZCode held-queue confirmation dialog: the
// submitted draft is held here (already cleared out of the composer editor)
// until the user picks clear/keep or cancels back into the composer.
type heldQueueSendState struct {
	open      bool
	text      string
	delivery  clientcore.InboxDelivery
	files     []AttachedFile
	expected  []clientcore.ID
	sessionID clientcore.ID
}

// maybeConfirmHeldQueue intercepts an ordinary queue send that meets ZCode's
// `choice` routing (held paused queue + idle session) and opens the confirm
// dialog instead of silently queueing behind the pause. Returns true when the
// send was intercepted.
func (d *Desktop) maybeConfirmHeldQueue(text string, delivery clientcore.InboxDelivery, files []AttachedFile) bool {
	_, session, ok := d.activeSession()
	if !ok {
		return false
	}
	ids, choice := clientcore.HeldQueueSendChoice(&session, delivery)
	if !choice {
		return false
	}
	d.heldQueueSend = heldQueueSendState{
		open: true, text: text, delivery: delivery,
		files: files, expected: ids, sessionID: session.Session.ID,
	}
	d.composer.sending = false
	return true
}

// restoreHeldQueueDraft puts a cancelled or failed held-queue send back into
// the composer with its attachments so the user never loses the draft.
func (d *Desktop) restoreHeldQueueDraft(st heldQueueSendState) {
	d.composer.RestoreDraft(st.text, nil)
	d.composer.attachments = st.files
	d.composer.sending = false
	d.composer.focus()
}

func (d *Desktop) cancelHeldQueueSend() {
	st := d.heldQueueSend
	d.heldQueueSend = heldQueueSendState{}
	d.restoreHeldQueueDraft(st)
}

// runHeldQueueSend posts the confirmed disposition to the session bound when
// the dialog opened. The dialog closes optimistically; a concurrent queue
// change (409 held_queue_changed) reopens it with the fresh item set.
func (d *Desktop) runHeldQueueSend(st heldQueueSendState, disp clientcore.HeldQueueDisposition) {
	d.heldQueueSend = heldQueueSendState{}
	server, session, ok := d.activeSession()
	if !ok || session.Session.ID != st.sessionID {
		d.restoreHeldQueueDraft(st)
		return
	}
	refs := make([]clientcore.AttachmentRef, 0, len(st.files))
	for _, file := range st.files {
		refs = append(refs, file.Ref)
	}
	d.composer.sending = true
	result := server.SendPrompt(context.Background(), session.Session.ID, clientcore.PromptInput{
		Text:                     st.text,
		Delivery:                 st.delivery,
		Attachments:              refs,
		HeldQueueDisposition:     disp,
		ExpectedHeldQueueItemIDs: st.expected,
	})
	go func() {
		res := <-result
		d.onMain(func() {
			d.composer.sending = false
			if res.Err == nil {
				if workspace := d.composerWorkspace(); workspace != "" {
					d.recordPrompt(workspace, st.text)
				}
				return
			}
			if clientcore.HeldQueueSendStale(res.Err) {
				if _, proj, ok := d.activeSession(); ok {
					if ids, choice := clientcore.HeldQueueSendChoice(&proj, st.delivery); choice {
						st.expected = ids
						d.heldQueueSend = st
						d.heldQueueSend.open = true
						return
					}
				}
			}
			d.composer.noticeText = msgNow("composer.sendFailed", map[string]any{"error": res.Err.Error()})
			d.restoreHeldQueueDraft(st)
		})
	}()
}

// heldQueueDialogView mounts the confirmation at the window root, directly
// under the shell's overlay host.
func (d *Desktop) heldQueueDialogView(c *ui.Context) {
	if !d.heldQueueSend.open {
		return
	}
	st := d.heldQueueSend
	clientui.HeldQueueConfirmDialog(c, len(st.expected),
		func() { d.runHeldQueueSend(st, clientcore.HeldQueueClearAndSend) },
		func() { d.runHeldQueueSend(st, clientcore.HeldQueueKeepAndSend) },
		d.cancelHeldQueueSend)
}
