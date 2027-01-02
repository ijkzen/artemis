package clientui

import (
	"strconv"

	"github.com/egoist/mygo/ui"
)

// HeldQueueConfirmDialog is ZCode's held-queue send confirmation
// (ConversationComposer.tsx TID_V4_PAUSED_QUEUE_SEND_DIALOG): shown when the
// queue is paused with items still pending and the user submits a new message
// while idle. Clear discards the queued items and sends; Keep leaves the old
// queue held and sends the new message now. Backdrop click and Esc dismiss
// through onClose. Buttons close through the action callbacks the caller owns.
func HeldQueueConfirmDialog(c *ui.Context, count int, onClear, onKeep, onClose func()) {
	t := c.Theme()
	title := msg(c, "composer.queue.sendConfirm.title", nil)
	description := msg(c, "composer.queue.sendConfirm.description", map[string]any{
		"count": strconv.Itoa(max(count, 0)),
	})
	panel, dismissed := Modal(c, "held-queue-send", true, func() {
		ui.Text(c, title).Bold().FontSize(16)
		ui.Text(c, description).FontSize(14).TextColor(t.TextMuted)
		ui.Row(c).Gap(Space8).Justify(ui.End).Children(func() {
			clearBtn := ui.Button(c.Key("held-queue-clear"),
				msg(c, "composer.queue.sendConfirm.clear", nil)).TextColor(t.Danger)
			if clearBtn.Clicked() && onClear != nil {
				onClear()
			}
			keepBtn := ui.PrimaryButton(c.Key("held-queue-keep"),
				msg(c, "composer.queue.sendConfirm.keep", nil))
			if keepBtn.Clicked() && onKeep != nil {
				onKeep()
			}
		})
	})
	panel.Width(420).Label(title)
	if dismissed && onClose != nil {
		onClose()
	}
}
