package clientui

import (
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/icons"
)

const (
	kanbanFormInputHCompact float32 = 40
	kanbanFormInputHTouch   float32 = 44
	kanbanFormNotesH        float32 = 96
	kanbanFormBtnHCompact   float32 = 32
	kanbanFormBtnHTouch     float32 = 44
	kanbanFormRadius        float32 = 8
	kanbanChoiceRadius      float32 = 6
)

// KanbanBoardFormDraft is the unsaved draft of a create-board or
// rename-board form. Shells own submission and close behavior.
type KanbanBoardFormDraft struct {
	Editing    bool // false=create, true=rename
	Name       string
	Busy       bool
	ErrText    string
	Conflict   bool // disables Save and offers Load latest on rename conflict
	FocusField bool // one-frame focus request on Name input after validation

	touch bool
}

// KanbanBoardFormOptions configures KanbanBoardFormBody.
type KanbanBoardFormOptions struct {
	KeyPrefix string
	Draft     *KanbanBoardFormDraft
	Touch     bool
}

// KanbanBoardFormBody renders the labeled board name field and optional
// one-line error. Rename/create persistence belongs to the shell.
func KanbanBoardFormBody(c *ui.Context, o KanbanBoardFormOptions) {
	draft := o.Draft
	if draft == nil {
		return
	}
	draft.touch = o.Touch
	prefix := o.KeyPrefix
	if prefix == "" {
		prefix = "kanban-board-form"
	}
	t := c.Theme()
	scale := textScale(c)
	labelSize := float32(12) * scale
	bodySize := float32(14) * scale
	inputH := kanbanFormInputHCompact
	if o.Touch {
		bodySize = 16 * scale
		inputH = kanbanFormInputHTouch
	}
	errText := draft.ErrText

	ui.Column(c.Key(prefix)).FillWidth().Gap(Space8).Children(func() {
		ui.Text(c, msg(c, "kanban.boardNameLabel", nil)).FontSize(labelSize).TextColor(t.TextMuted)
		input := ui.TextInputBase(c.Key(prefix+"-name"), &draft.Name).
			Height(inputH).FillWidth().Padding(0, Space8).Radius(kanbanFormRadius).
			BorderWidth(1).Background(InputSurface(t)).BorderColor(t.Border).
			FontSize(bodySize).TextColor(t.Text).
			Placeholder(msg(c, "kanban.boardNamePlaceholder", nil)).
			Label(msg(c, "kanban.boardNameLabel", nil)).
			Disabled(draft.Busy)
		if !draft.Editing && !o.Touch {
			input.AutoFocus()
		}
		if draft.FocusField {
			input.Focus()
			draft.FocusField = false
		}
		if errText != "" {
			ui.Text(c, errText).FontSize(labelSize).TextColor(t.Danger).Role(ui.RoleAlert).FillWidth()
		}
	})
}

// KanbanFormFooterAction names the footer action clicked by the user.
type KanbanFormFooterAction string

const (
	KanbanFormFooterNone       KanbanFormFooterAction = ""
	KanbanFormFooterSave       KanbanFormFooterAction = "save"
	KanbanFormFooterCancel     KanbanFormFooterAction = "cancel"
	KanbanFormFooterDelete     KanbanFormFooterAction = "delete"
	KanbanFormFooterLoadLatest KanbanFormFooterAction = "loadLatest"
)

// KanbanBoardFormFooter builds Cancel + Create board / Save. Board
// deletion lives in the board actions menu, never in this footer.
func KanbanBoardFormFooter(c *ui.Context, keyPrefix string, draft *KanbanBoardFormDraft) KanbanFormFooterAction {
	if draft == nil {
		return KanbanFormFooterNone
	}
	prefix := keyPrefix
	if prefix == "" {
		prefix = "kanban-board-form"
	}
	touch := draft.touch
	action := KanbanFormFooterNone
	ui.Row(c.Key(prefix + "-footer")).FillWidth().Gap(Space8).AlignItems(ui.Center).Children(func() {
		ui.Spacer(c)
		minH := float32(32)
		if touch {
			minH = kanbanFormBtnHTouch
		}
		if draft.Conflict {
			loadLatest := ui.Button(c.Key(prefix+"-load-latest"), msg(c, "kanban.loadLatest", nil)).MinHeight(minH).Disabled(draft.Busy)
			if loadLatest.Clicked() {
				action = KanbanFormFooterLoadLatest
			}
		}
		cancel := ui.Button(c.Key(prefix+"-cancel"), msg(c, "common.cancel", nil)).MinHeight(minH).Disabled(draft.Busy)
		primaryLabel := msg(c, "kanban.createBoard", nil)
		if draft.Editing {
			primaryLabel = msg(c, "common.save", nil)
		}
		save := ui.PrimaryButton(c.Key(prefix+"-save"), primaryLabel).MinHeight(minH).Disabled(draft.Busy || draft.Conflict)
		if cancel.Clicked() {
			action = KanbanFormFooterCancel
		}
		if save.Clicked() {
			action = KanbanFormFooterSave
		}
	})
	return action
}

// KanbanCardFormDraft is the unsaved draft of a create/edit/read-only card
// dialog or sheet.
type KanbanCardFormDraft struct {
	Editing  bool // false=create, true=existing edit
	ReadOnly bool // archived board view: plain wrapped text and Close only
	Title    string
	Notes    string
	Status   KanbanStatus // defaults to KanbanTodo when empty on create
	Busy     bool
	ErrText  string
	// Conflict marks a non-archived edit conflict: shows the short line and
	// Load latest action and disables Save.
	Conflict bool
	// FocusField requests one-frame focus on the Title input (validation).
	FocusField bool

	touch          bool
	statusMenuOpen bool
}

// KanbanCardFormOptions configures KanbanCardFormBody.
type KanbanCardFormOptions struct {
	KeyPrefix string
	Draft     *KanbanCardFormDraft
	Touch     bool
}

// KanbanCardFormBody renders title, notes, and the status dropdown, or
// full plain-text read-only content for archived boards.
func KanbanCardFormBody(c *ui.Context, o KanbanCardFormOptions) {
	draft := o.Draft
	if draft == nil {
		return
	}
	draft.touch = o.Touch
	prefix := o.KeyPrefix
	if prefix == "" {
		prefix = "kanban-card-form"
	}
	t := c.Theme()
	scale := textScale(c)
	labelSize := float32(12) * scale
	bodySize := float32(14) * scale
	inputH := kanbanFormInputHCompact
	choiceH := kanbanFormBtnHCompact
	if o.Touch {
		bodySize = 16 * scale
		inputH = kanbanFormInputHTouch
		choiceH = kanbanFormBtnHTouch
	}
	if draft.Status == "" {
		draft.Status = KanbanTodo
	}
	disabled := draft.Busy || draft.ReadOnly

	ui.Column(c.Key(prefix)).FillWidth().Gap(Space12).Children(func() {
		if draft.ReadOnly {
			ui.Column(c).FillWidth().Gap(Space4).Children(func() {
				ui.Text(c, msg(c, "kanban.cardTitleLabel", nil)).FontSize(labelSize).TextColor(t.TextMuted)
				ui.Text(c, draft.Title).FontSize(bodySize).TextColor(t.Text).FillWidth()
			})
			if draft.Notes != "" {
				ui.Column(c).FillWidth().Gap(Space4).Children(func() {
					ui.Text(c, msg(c, "kanban.cardNotesLabel", nil)).FontSize(labelSize).TextColor(t.TextMuted)
					ui.Text(c, draft.Notes).FontSize(bodySize).TextColor(t.Text).FillWidth()
				})
			}
			ui.Column(c).FillWidth().Gap(Space4).Children(func() {
				ui.Text(c, msg(c, "kanban.cardStatusLabel", nil)).FontSize(labelSize).TextColor(t.TextMuted)
				ui.Text(c, KanbanStatusLabel(c, draft.Status)).FontSize(bodySize).TextColor(t.Text)
			})
			return
		}

		ui.Column(c).FillWidth().Gap(Space4).Children(func() {
			ui.Text(c, msg(c, "kanban.cardTitleLabel", nil)).FontSize(labelSize).TextColor(t.TextMuted)
			titleInput := ui.TextInputBase(c.Key(prefix+"-title"), &draft.Title).
				Height(inputH).FillWidth().Padding(0, Space8).Radius(kanbanFormRadius).
				BorderWidth(1).Background(InputSurface(t)).BorderColor(t.Border).
				FontSize(bodySize).TextColor(t.Text).
				Placeholder(msg(c, "kanban.cardTitlePlaceholder", nil)).
				Label(msg(c, "kanban.cardTitleLabel", nil)).
				Disabled(disabled)
			if !draft.Editing && !o.Touch {
				titleInput.AutoFocus()
			}
			if draft.FocusField {
				titleInput.Focus()
				draft.FocusField = false
			}
		})

		ui.Column(c).FillWidth().Gap(Space4).Children(func() {
			ui.Text(c, msg(c, "kanban.cardNotesLabel", nil)).FontSize(labelSize).TextColor(t.TextMuted)
			ui.TextAreaBase(c.Key(prefix+"-notes"), &draft.Notes).
				Height(kanbanFormNotesH).FillWidth().Padding(Space8).Radius(kanbanFormRadius).
				BorderWidth(1).Background(InputSurface(t)).BorderColor(t.Border).
				FontSize(bodySize).TextColor(t.Text).
				Placeholder(msg(c, "kanban.cardNotesPlaceholder", nil)).
				Label(msg(c, "kanban.cardNotesLabel", nil)).
				Disabled(disabled)
		})

		ui.Column(c).FillWidth().Gap(Space4).Children(func() {
			ui.Text(c, msg(c, "kanban.cardStatusLabel", nil)).FontSize(labelSize).TextColor(t.TextMuted)
			menu := ui.MenuBase(c.Key(prefix+"-status-select"), &draft.statusMenuOpen)
			trigger := menu.Trigger
			trigger.FillWidth().Height(inputH).Padding(0, Space8).Radius(kanbanFormRadius).
				BorderWidth(1).Background(InputSurface(t)).BorderColor(t.Border).
				AlignItems(ui.Center).Justify(ui.Start).
				Label(msg(c, "kanban.cardStatusLabel", nil)).Disabled(disabled)
			switch {
			case trigger.Pressed() || draft.statusMenuOpen:
				trigger.Background(t.SurfacePressed)
			case trigger.Hovered():
				trigger.Background(t.SurfaceHover)
			}
			trigger.Children(func() {
				ui.Text(c, KanbanStatusLabel(c, draft.Status)).FontSize(bodySize).TextColor(t.Text).Grow(1).SingleLine()
				ui.Icon(c, icons.ChevronDown).FontSize(14).TextColor(t.TextMuted).Shrink(0)
			})
			menu.Popup(func(panel ui.Element) {
				MenuPanel(t, panel)
				DropdownPanelGap(panel)
				if w := trigger.Bounds().W; w > 0 {
					panel.Width(w)
				}
				panel.Padding(Space4)
				for _, s := range KanbanStatuses() {
					s := s
					label := KanbanStatusLabel(c, s)
					item := menu.Item().Height(choiceH).Padding(0, Space8).
						Radius(kanbanChoiceRadius).Gap(Space8).AlignItems(ui.Center).
						Label(label)
					if item.Highlighted() {
						item.Background(MenuHoverFill(t))
					}
					item.Children(func() {
						ui.Text(c, label).FontSize(bodySize).TextColor(t.Text).Grow(1).SingleLine()
						if draft.Status == s {
							ui.Icon(c, icons.Check).FontSize(14).TextColor(t.TextMuted).Shrink(0)
						}
					})
					if item.Clicked() {
						draft.Status = s
					}
				}
			})
		})

		if draft.ErrText != "" {
			ui.Text(c, draft.ErrText).FontSize(labelSize).TextColor(t.Danger).Role(ui.RoleAlert).FillWidth()
		}
		if draft.Conflict {
			ui.Text(c, msg(c, "kanban.updatedElsewhere", nil)).FontSize(labelSize).TextColor(t.Danger).Role(ui.RoleAlert).FillWidth()
		}
	})
}

// KanbanCardFormFooter builds the card form's bottom actions. ReadOnly
// shows Close only (returning KanbanFormFooterCancel); otherwise Delete
// (when Editing) on the left and Cancel, optional Load latest, and Save on
// the right. Board deletion is never offered here.
func KanbanCardFormFooter(c *ui.Context, keyPrefix string, draft *KanbanCardFormDraft) KanbanFormFooterAction {
	if draft == nil {
		return KanbanFormFooterNone
	}
	prefix := keyPrefix
	if prefix == "" {
		prefix = "kanban-card-form"
	}
	t := c.Theme()
	touch := draft.touch
	action := KanbanFormFooterNone
	ui.Row(c.Key(prefix + "-footer")).FillWidth().Gap(Space8).AlignItems(ui.Center).Children(func() {
		minH := float32(32)
		if touch {
			minH = kanbanFormBtnHTouch
		}
		fitTouch := func(b ui.Element) ui.Element {
			b.MinHeight(minH)
			return b
		}
		if draft.ReadOnly {
			ui.Spacer(c)
			if fitTouch(ui.Button(c.Key(prefix+"-cancel"), msg(c, "common.close", nil))).Clicked() {
				action = KanbanFormFooterCancel
			}
			return
		}
		if draft.Editing {
			del := ui.Button(c.Key(prefix+"-delete"), msg(c, "kanban.deleteCard", nil)).
				TextColor(t.Danger).Disabled(draft.Busy)
			if fitTouch(del).Clicked() {
				action = KanbanFormFooterDelete
			}
		}
		ui.Spacer(c)
		if draft.Conflict {
			loadLatest := ui.Button(c.Key(prefix+"-load-latest"), msg(c, "kanban.loadLatest", nil)).Disabled(draft.Busy)
			if fitTouch(loadLatest).Clicked() {
				action = KanbanFormFooterLoadLatest
			}
		}
		cancel := ui.Button(c.Key(prefix+"-cancel"), msg(c, "common.cancel", nil)).Disabled(draft.Busy)
		primaryLabel := msg(c, "kanban.addCard", nil)
		if draft.Editing {
			primaryLabel = msg(c, "common.save", nil)
		}
		save := ui.PrimaryButton(c.Key(prefix+"-save"), primaryLabel).Disabled(draft.Busy || draft.Conflict)
		if fitTouch(cancel).Clicked() {
			action = KanbanFormFooterCancel
		}
		if fitTouch(save).Clicked() {
			action = KanbanFormFooterSave
		}
	})
	return action
}
