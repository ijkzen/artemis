package ui

import (
	"fmt"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The composer's todo capsule, aligned with the reference's
// ConversationStatusPanel: one pill above the composer card names the
// session's todo state with the completed count, and the popover it opens
// lists every item, the completed ones struck through. The tool's stream
// cards stay hidden behind it, as the reference leaves them behind its
// messageStreamShowTodos setting, which this client does not carry.

// The capsule's measured geometry, from the reference
// (ConversationStatusPanel.tsx:251-358, 564-609): a 32-high pill no wider
// than 256, padded 8 left and 10 right around 6-wide slots; the popover is
// a 320-wide panel padded 8 around rows at least 32 high with 8/6 padding
// of their own.
const (
	todoCapsuleHeight   = 32  // h-8
	todoCapsuleMaxWidth = 256 // max-w-64
	todoPopoverWidth    = 320 // w-80
	// todoPopoverMaxHeight caps the list the way the reference's
	// max-h-[min(60dvh,…)] does; MyGo cannot read the viewport, so the
	// 360 is a fixed stand-in and small windows rely on AttachTo's flip.
	todoPopoverMaxHeight = 360
	todoRowMinHeight     = 32 // min-h-8
	todoRowIconSize      = 14 // size-3.5
)

// todoCapsuleState names the capsule's state, the reference's derivation
// (:1471-1475): any in-progress item runs, all completed items complete,
// anything else pends.
func todoCapsuleState(todos []clientcore.TodoItem) string {
	done, running := 0, false
	for _, item := range todos {
		switch item.Status {
		case "completed":
			done++
		case "in_progress":
			running = true
		}
	}
	switch {
	case len(todos) == 0:
		// An empty list never reaches a capsule; pending keeps a cleared
		// list from reading as completed.
		return "pending"
	case running:
		return "inProgress"
	case done == len(todos):
		return "completed"
	default:
		return "pending"
	}
}

// escapeKey routes the composer's bare Esc: the open todo popover closes
// first, a running execution stops.
func (co *composer) escapeKey() {
	if co.todoOpen {
		co.todoOpen = false
		return
	}
	if co.actions.Stop != nil {
		co.actions.Stop()
	}
}

// todoCapsuleCounts pairs the completed count with the list's length, the
// reference's completedCount/totalCount (:1515).
func todoCapsuleCounts(todos []clientcore.TodoItem) (done, total int) {
	for _, item := range todos {
		if item.Status == "completed" {
			done++
		}
	}
	return done, len(todos)
}

// todoCapsuleRow builds the status row above the composer card and reports
// the capsule it opened from. An empty list renders nothing at all — the
// reference's empty:hidden — and a vanished list closes the popover, as the
// reference clears its open identity when the capsule unmounts (:240-246).
// A visible failure banner suppresses the row, the reference's
// !visibleError gate (ConversationComposer.tsx:3094).
func (co *composer) todoCapsuleRow(c *ui.Context) (capsule ui.Element, shown bool) {
	if co.todoSuppressed || len(co.todos) == 0 {
		co.todoOpen = false
		return ui.Element{}, false
	}
	t := c.Theme()
	// The fonts follow the user's text scale (A11Y-06); the icons and the
	// paddings stay put, as the approval card's rows do.
	font := 14 * clientui.TextScale(c)
	small := 12 * clientui.TextScale(c)
	state := todoCapsuleState(co.todos)
	done, total := todoCapsuleCounts(co.todos)
	label := msg(c, "composer.todo."+state, nil)
	count := fmt.Sprintf("%s/%s", itoa(done), itoa(total))
	// The accessible name keeps a stable "Todos: " prefix the tests click
	// by; the reference's bare state word gives a click target nothing to
	// hold on to.
	aria := msg(c, "composer.todo", map[string]any{"state": label})
	row := ui.Row(c.Key("todo-capsule-row")).FillWidth().Justify(ui.Center).
		Gap(8).Padding(0, 12).PaddingBottom(16)
	row.Children(func() {
		capsule = ui.ButtonBase(c.Key("todo-capsule")).Label(aria).
			MinHeight(todoCapsuleHeight).Radius(16).
			MaxWidth(todoCapsuleMaxWidth*clientui.TextScale(c)).
			Padding(0, clientui.Space10, 0, clientui.Space8). // pl-2 pr-2.5
			Background(clientui.InputSurface(t)).BorderWidth(0.5).BorderColor(t.Border)
		if !t.Dark {
			// The reference's shadow-composer-soft, empty in the dark
			// theme as the composer well's is.
			capsule.Shadow(0, 1, 3, 0, ui.RGBA(0, 0, 0, 0.04)).
				Shadow(0, 6, 18, 0, ui.RGBA(0, 0, 0, 0.04))
		}
		switch {
		case co.todoOpen, capsule.Hovered():
			// Hover and open step the fill to bg-input/50 and the
			// hairline to border-hover (button.tsx:34).
			capsule.Background(clientui.InputSurface(t).Alpha(0.5)).
				BorderColor(clientui.InputBorderHover(t))
		}
		capsule.Children(func() {
			ui.Row(c).Gap(clientui.Space6).AlignItems(ui.Center).Children(func() {
				// The 16×16 icon slot (:279-286): the checklist until
				// every item completed, then the filled success circle.
				if state == "completed" {
					ui.Icon(c, icons.CheckCircle).FontSize(16).TextColor(t.Success)
				} else {
					ui.Icon(c, icons.ListChecks).FontSize(16).TextColor(t.Text)
				}
				ui.Text(c, label).FontSize(font).SingleLine().TextColor(t.Text)
				ui.Text(c, count).FontSize(small).SingleLine().Shrink(0).
					TextColor(t.TextMuted)
			})
		})
		if capsule.Clicked() {
			co.todoOpen = !co.todoOpen
			co.todoReveal = co.todoOpen
		}
	})
	return capsule, true
}

// todoPopoverOverlay floats the item list above the capsule: a 320 panel
// padded 8, the reference's w-80 p-2 popover (:342-351) with the status
// panel's shadow, anchored above with the reference's 4px side offset.
func (co *composer) todoPopoverOverlay(c *ui.Context, capsule ui.Element) {
	t := c.Theme()
	ui.Overlay(c, func() {
		panel := ui.Column(c.Key("todo-popover")).Width(todoPopoverWidth).Padding(8).Radius(12).
			Background(clientui.InputSurface(t)).BorderWidth(1).BorderColor(t.Border).
			Shadow(0, 4, 20, 0, ui.RGBA(0, 0, 0, 0.08)) // --shadow-status-panel
		clientui.AnimateMenuAbovePanel(panel)
		panel.Children(func() {
			// The reference's overflow-y-auto with its max-height cap,
			// scaled with the text as the approval card's caps are.
			ui.Column(c).Children(func() {
				list := ui.Scroll(c).MaxHeight(todoPopoverMaxHeight * clientui.TextScale(c))
				list.Children(func() {
					for _, item := range co.todos {
						co.todoPopoverRow(c, t, item)
					}
				})
			})
		})
		panel.AttachTo(capsule, ui.AnchorTop, ui.AnchorBottom).Margin(0, 0, 4, 0)
		if panel.PressedOutside() {
			co.todoOpen = false
		}
	})
	co.todoReveal = false
}

// todoPopoverRow is one item: the 14 status icon 2 down from the row's top,
// the 14px text wrapping, completed ones struck through in the subtlest
// text (:564-592). A cancelled item has no branch of its own in the
// reference, whose parser folds unknown statuses into pending, so it takes
// the pending look.
func (co *composer) todoPopoverRow(c *ui.Context, t *ui.Theme, item clientcore.TodoItem) {
	font := 14 * clientui.TextScale(c)
	row := ui.Row(c.Key("todo-row-"+string(item.ID))).MinHeight(todoRowMinHeight).
		Gap(8).Padding(clientui.Space6, 8).Radius(8).AlignItems(ui.Start).
		Role(ui.RoleListItem).Label(item.Content)
	if row.Hovered() {
		// The reference's hover:bg-hover, the 5% hover layer.
		row.Background(clientui.HoverFill(t))
	}
	row.Children(func() {
		status := string(item.Status)
		textColor := t.Text
		var icon *ui.SVG
		var iconColor ui.Color
		switch status {
		case "completed":
			icon, iconColor = icons.CheckCircle, t.Success
		case "in_progress":
			icon, iconColor = icons.ArrowRight, t.Text
		default:
			// Pending, and cancelled with it: the subtlest circle.
			icon, iconColor, textColor = icons.Circle, clientui.TextSubtlest(t), t.Text
		}
		ui.Icon(c, icon).FontSize(todoRowIconSize).TextColor(iconColor).Shrink(0).
			Margin(2, 0, 0, 0) // mt-0.5
		text := ui.Text(c, item.Content).FontSize(font).
			FixedLineHeight(20 * clientui.TextScale(c)).Grow(1).
			TextColor(textColor)
		clientui.Tooltip(c, text, item.Content)
		if status == "completed" {
			text.Strikethrough().TextColor(clientui.TextSubtlest(t))
		}
		if status == "in_progress" && co.todoReveal {
			// The reference scrolls the active row into view on mount
			// (:596-598).
			row.ScrollIntoView()
		}
	})
}
