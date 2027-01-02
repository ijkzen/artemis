package mobileui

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
// dialog instead of silently queueing behind the pause.
func (m *Mobile) maybeConfirmHeldQueue(text string, delivery clientcore.InboxDelivery, files []AttachedFile) bool {
	_, session, ok := m.activeSession()
	if !ok {
		return false
	}
	ids, choice := clientcore.HeldQueueSendChoice(&session, delivery)
	if !choice {
		return false
	}
	m.heldQueueSend = heldQueueSendState{
		open: true, text: text, delivery: delivery,
		files: files, expected: ids, sessionID: session.Session.ID,
	}
	m.composer.sending = false
	return true
}

func (m *Mobile) restoreHeldQueueDraft(st heldQueueSendState) {
	m.composer.RestoreDraft(st.text, nil)
	m.composer.attachments = st.files
	m.composer.sending = false
	m.composer.focus()
}

func (m *Mobile) cancelHeldQueueSend() {
	st := m.heldQueueSend
	m.heldQueueSend = heldQueueSendState{}
	m.restoreHeldQueueDraft(st)
}

func (m *Mobile) runHeldQueueSend(st heldQueueSendState, disp clientcore.HeldQueueDisposition) {
	m.heldQueueSend = heldQueueSendState{}
	server, session, ok := m.activeSession()
	if !ok || session.Session.ID != st.sessionID {
		m.restoreHeldQueueDraft(st)
		return
	}
	refs := make([]clientcore.AttachmentRef, 0, len(st.files))
	for _, file := range st.files {
		refs = append(refs, file.Ref)
	}
	m.composer.sending = true
	result := server.SendPrompt(context.Background(), session.Session.ID, clientcore.PromptInput{
		Text:                     st.text,
		Delivery:                 st.delivery,
		Attachments:              refs,
		HeldQueueDisposition:     disp,
		ExpectedHeldQueueItemIDs: st.expected,
	})
	go func() {
		res := <-result
		m.onMain(func() {
			m.composer.sending = false
			if res.Err == nil {
				m.recordPrompt(m.composerWorkspace(), st.text)
				return
			}
			if clientcore.HeldQueueSendStale(res.Err) {
				if _, proj, ok := m.activeSession(); ok {
					if ids, choice := clientcore.HeldQueueSendChoice(&proj, st.delivery); choice {
						st.expected = ids
						st.open = true
						m.heldQueueSend = st
						return
					}
				}
			}
			m.composerError(msgNow("composer.sendFailed", map[string]any{"error": res.Err.Error()}))
			m.restoreHeldQueueDraft(st)
		})
	}()
}

func (m *Mobile) heldQueueDialogView(c *ui.Context) {
	if !m.heldQueueSend.open {
		return
	}
	st := m.heldQueueSend
	clientui.HeldQueueConfirmDialog(c, len(st.expected),
		func() { m.runHeldQueueSend(st, clientcore.HeldQueueClearAndSend) },
		func() { m.runHeldQueueSend(st, clientcore.HeldQueueKeepAndSend) },
		m.cancelHeldQueueSend)
}
