package mobileui

import (
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// The mobile shell's todo capsule: the shared clientui pill summarizes the
// session's todo list above the composer, and this shell owns its touch
// surface — the click opens the list in the shared bottom sheet, where the
// desktop floats the same rows above the capsule.

// todoSheet is the capsule's todo list on touch: the same rows the desktop
// floats above the capsule, in the shared bottom sheet — it sizes to its
// content, caps its width on wide screens, and closes by drag, a tap
// outside, or back, the platform sheet's own ways.
func (co *mobileComposer) todoSheet(c *ui.Context) {
	if !co.todoOpen {
		return
	}
	clientui.MobileSheet(c, &co.todoOpen, clientui.MobileSheetOptions{
		FitContent: true,
		MaxWidth:   480,
		Label:      msg(c, "shell.tab.todos", nil),
	}, func() {
		ui.Column(c).Padding(4, 16, 24, 16).Gap(8).FillWidth().Children(func() {
			ui.Text(c, msg(c, "shell.tab.todos", nil)).FontSize(20).FontWeight(600)
			clientui.TodoListRows(c, co.todos, co.todoReveal)
		})
	})
	co.todoReveal = false
}
