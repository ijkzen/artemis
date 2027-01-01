package clientui

import (
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// KanbanBoardOption is one row in the shared Kanban board selector.
type KanbanBoardOption struct {
	ID       string
	Name     string
	Archived bool
}

// KanbanToolbarOptions configures the shared Kanban toolbar. Shells own the
// persistent pointers (selectorOpen, actionsOpen, showArchived) and all data.
type KanbanToolbarOptions struct {
	KeyPrefix string
	Touch     bool

	SelectorOpen *bool
	ActionsOpen  *bool
	// ShowArchived is the shared archived filter state (also used by search).
	ShowArchived *bool

	// Boards are the selector rows for the current ShowArchived filter,
	// already limited to loaded pages. SelectedBoardName is rendered directly
	// on the trigger even when the selected board is filtered out of Boards
	// (e.g. an explicitly opened archived board), so a raw ID is never shown.
	Boards            []KanbanBoardOption
	HasMoreBoards     bool
	BoardsLoading     bool
	SelectedBoardID   string
	SelectedBoardName string
	// HasSelectedBoard says a board (including one with an empty name while
	// loading) is currently open in the tab.
	HasSelectedBoard      bool
	SelectedBoardArchived bool
	// FocusSearch focuses Search cards for one frame (after Esc close).
	FocusSearch bool

	OnPickBoard          func(boardID string)
	OnNewBoard           func()
	OnLoadMoreBoards     func()
	OnToggleShowArchived func(value bool)
	OnOpenSearch         func()
	OnRenameBoard        func()
	OnArchiveBoard       func()
	OnUnarchiveBoard     func()
	OnDeleteBoard        func()
}

// KanbanToolbar renders the 40-DIP (touch 44-DIP) Kanban toolbar: board
// selector popover menu, direct Show archived toggle button, Search cards
// button, and the current board's actions menu.
func KanbanToolbar(c *ui.Context, o KanbanToolbarOptions) {
	t := c.Theme()
	scale := textScale(c)
	prefix := o.KeyPrefix
	if prefix == "" {
		prefix = "kanban-toolbar"
	}
	density := DensityCompact
	height := float32(40)
	textSize := float32(14) * scale
	if o.Touch {
		density = DensityComfortable
		height = 44
		textSize = 16 * scale
	}

	localSelectorOpen := false
	selectorOpen := o.SelectorOpen
	if selectorOpen == nil {
		selectorOpen = &localSelectorOpen
	}
	localActionsOpen := false
	actionsOpen := o.ActionsOpen
	if actionsOpen == nil {
		actionsOpen = &localActionsOpen
	}
	localArchived := false
	showArchived := o.ShowArchived
	if showArchived == nil {
		showArchived = &localArchived
	}

	bar := ui.Row(c.Key(prefix)).FillWidth().Height(height).Padding(0, Space8).Gap(Space8).AlignItems(ui.Center)
	bar.Children(func() {
		// Board selector trigger + popover menu.
		displayName := o.SelectedBoardName
		if displayName == "" {
			displayName = msg(c, "kanban.selectBoard", nil)
		}
		a11y := msg(c, "kanban.boardA11y", map[string]any{"name": displayName})
		if o.SelectedBoardArchived {
			a11y = a11y + " · " + msg(c, "kanban.archivedBadge", nil)
		}
		triggerH := float32(32)
		if o.Touch {
			triggerH = 44
		}
		trigger := ui.ButtonBase(c.Key(prefix+"-board-picker")).Grow(1).Shrink(1).MinWidth(0).
			Height(triggerH).Radius(8).Padding(0, Space8).Gap(Space8).
			BorderWidth(1).BorderColor(t.Border).Background(InputSurface(t)).
			AlignItems(ui.Center).Justify(ui.Start)
		trigger.PopoverMenuButton(func(m *ui.Menu) {
			for _, item := range o.Boards {
				item := item
				label := item.Name
				if item.Archived {
					label = item.Name + " · " + msg(c, "kanban.archivedBadge", nil)
				}
				mi := m.Item(label).ID(prefix + "-opt-" + item.ID).Checked(item.ID == o.SelectedBoardID)
				if mi.Chosen() && o.OnPickBoard != nil {
					o.OnPickBoard(item.ID)
				}
			}
			m.Separator()
			if m.Item(msg(c, "kanban.newBoard", nil)).ID(prefix+"-new-board").Chosen() && o.OnNewBoard != nil {
				o.OnNewBoard()
			}
			if o.HasMoreBoards {
				if m.Item(msg(c, "kanban.loadMore", nil)).ID(prefix+"-load-more").Disabled(o.BoardsLoading).Chosen() && o.OnLoadMoreBoards != nil {
					o.OnLoadMoreBoards()
				}
			}
		}, kanbanMenuButtonOptions(t, selectorOpen, o.Touch))
		trigger.Label(a11y)
		trigger.Children(func() {
			ui.Row(c).Grow(1).Shrink(1).MinWidth(0).Gap(Space4).AlignItems(ui.Center).Children(func() {
				ui.Text(c, displayName).FontSize(textSize).TextColor(t.Text).Shrink(1).MinWidth(0).SingleLine()
				if o.SelectedBoardArchived {
					chip := ui.Row(c).Shrink(0).Height(20).Padding(0, Space4).Radius(4).
						Background(t.SurfaceHover).AlignItems(ui.Center)
					chip.Children(func() {
						ui.Text(c, msg(c, "kanban.archivedBadge", nil)).FontSize(12).TextColor(t.TextMuted).SingleLine()
					})
				}
			})
			ui.Icon(c, icons.ChevronDown).FontSize(16).TextColor(t.TextMuted).Shrink(0)
		})

		// Direct shared archived filter toggle (label and tooltip explain it).
		filterLabel := msg(c, "kanban.showArchived", nil)
		filterBtn := QuietIcon(c, prefix+"-filter", filterLabel, filterLabel, icons.ListFilter, QuietIconOptions{Density: density})
		if *showArchived {
			filterBtn.Background(t.SurfacePressed)
		}
		filterBtn.AccessSelected(*showArchived)
		if filterBtn.Clicked() {
			*showArchived = !*showArchived
			if o.OnToggleShowArchived != nil {
				o.OnToggleShowArchived(*showArchived)
			}
		}

		// Card search.
		searchLabel := msg(c, "kanban.searchCards", nil)
		searchBtn := QuietIcon(c, prefix+"-search", searchLabel, searchLabel, icons.Search, QuietIconOptions{Density: density})
		if o.FocusSearch {
			searchBtn.Focus()
		}
		if searchBtn.Clicked() && o.OnOpenSearch != nil {
			o.OnOpenSearch()
		}

		// Current board actions.
		if o.HasSelectedBoard {
			actionsLabel := msg(c, "kanban.boardActions", nil)
			actionsBtn := QuietIcon(c, prefix+"-actions", actionsLabel, actionsLabel, icons.Ellipsis, QuietIconOptions{Density: density})
			actionsBtn.PopoverMenuButton(func(m *ui.Menu) {
				if o.SelectedBoardArchived {
					if m.Item(msg(c, "kanban.unarchiveBoard", nil)).ID(prefix+"-unarchive").Chosen() && o.OnUnarchiveBoard != nil {
						o.OnUnarchiveBoard()
					}
				} else {
					if m.Item(msg(c, "kanban.renameBoard", nil)).ID(prefix+"-rename").Chosen() && o.OnRenameBoard != nil {
						o.OnRenameBoard()
					}
					if m.Item(msg(c, "kanban.archiveBoard", nil)).ID(prefix+"-archive").Chosen() && o.OnArchiveBoard != nil {
						o.OnArchiveBoard()
					}
				}
				m.Separator()
				if m.Item(msg(c, "kanban.deleteBoard", nil)).ID(prefix+"-delete").Chosen() && o.OnDeleteBoard != nil {
					o.OnDeleteBoard()
				}
			}, kanbanMenuButtonOptions(t, actionsOpen, o.Touch))
			actionsBtn.Label(actionsLabel)
		}
	})
}

func kanbanMenuButtonOptions(t *ui.Theme, open *bool, touch bool) ui.PopoverMenuButtonOptions {
	return ui.PopoverMenuButtonOptions{
		Open: open,
		Panel: func(panel ui.Element) {
			MenuPanel(t, panel)
		},
		Item: func(item ui.Element) {
			item.Padding(4, 8).Radius(6).FontSize(14)
			if touch {
				item.MinHeight(44).FontSize(16)
			}
		},
	}
}

// KanbanNoBoardsState renders the centered empty state when no board is
// visible under the current filter, with New board as primary action and an
// optional Show archived secondary button when hidden archived boards exist.
func KanbanNoBoardsState(c *ui.Context, touch bool, hasHiddenArchived bool, onNewBoard, onShowArchived func()) {
	t := c.Theme()
	box := ui.Column(c.Key("kanban-no-boards")).FillWidth().Grow(1).Padding(24, 16).Gap(12).AlignItems(ui.Center).Justify(ui.Center)
	box.Children(func() {
		titleSize := float32(18)
		if touch {
			titleSize = 20 * textScale(c)
		}
		ui.Row(c).FillWidth().Justify(ui.Center).Children(func() {
			ui.Text(c, msg(c, "kanban.noBoards", nil)).FontSize(titleSize).FontWeight(600).TextColor(t.Text)
		})
		btnH := float32(32)
		if touch {
			btnH = 44
		}
		primary := ui.PrimaryButton(c.Key("kanban-empty-new-board"), msg(c, "kanban.newBoard", nil)).Height(btnH)
		if primary.Clicked() && onNewBoard != nil {
			onNewBoard()
		}
		if hasHiddenArchived {
			secondary := ui.Button(c.Key("kanban-empty-show-archived"), msg(c, "kanban.showArchived", nil)).Height(btnH)
			if secondary.Clicked() && onShowArchived != nil {
				onShowArchived()
			}
		}
	})
}
