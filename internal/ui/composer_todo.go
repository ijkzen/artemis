package ui

import (
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// The composer's todo capsule is rendered by the shared clientui status row,
// so the desktop and mobile shells use the same measured pill and popover.
// The helper names below keep the desktop's state derivation next to the
// shell that owns the popover identity.

// Measured geometry, the reference ConversationStatusPanel's values.
const (
	todoCapsuleHeight = 32  // h-8, shared clientui.StatusCapsuleHeight
	todoPopoverWidth  = 320 // w-80, shared clientui.StatusPopoverWidth
	todoRowMinHeight  = 32  // min-h-8
	todoRowIconSize   = 14  // size-3.5
)

// todoCapsuleState names the capsule's state, the reference's derivation:
// any in-progress item runs, all completed items complete, anything else
// pends.
func todoCapsuleState(todos []clientcore.TodoItem) string {
	return clientui.TodoCapsuleState(todos)
}

// todoCapsuleCounts pairs the completed count with the list's length.
func todoCapsuleCounts(todos []clientcore.TodoItem) (done, total int) {
	return clientui.TodoCapsuleCounts(todos)
}

// escapeKey routes the composer's bare Esc: the open status popover closes
// first, a running execution stops.
func (co *composer) escapeKey() {
	if co.todoOpen {
		co.todoOpen = false
		return
	}
	if co.activityOpen {
		co.activityOpen = false
		return
	}
	if co.actions.Stop != nil {
		co.actions.Stop()
	}
}

// todoPopoverOverlay floats the item list above the capsule through the
// shared status panel.
func (co *composer) todoPopoverOverlay(c *ui.Context, capsule ui.Element) {
	clientui.TodoPopoverOverlay(c, capsule, clientui.TodoPopoverOptions{
		Todos: co.todos, RevealActive: co.todoReveal,
		OnDismiss: func() { co.todoOpen = false },
	})
	co.todoReveal = false
}
