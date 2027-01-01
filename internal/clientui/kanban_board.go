package clientui

import (
	"strconv"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// KanbanBoardViewOptions configures the shared three-column board body.
type KanbanBoardViewOptions struct {
	KeyPrefix string
	// State carries reveal-once bookkeeping across frames. Nil uses an
	// ephemeral local state without panicking.
	State *KanbanViewState
	// Width is the available width for board content; sizes desktop
	// columns and touch peek columns and bounds reveal viewports.
	Width float32
	// Touch selects DensityComfortable sizing: 44 touch targets and
	// mobile type sizes; false selects compact desktop metrics.
	Touch bool
	Board KanbanBoardVM
	Cards []KanbanCardVM
	// HighlightCardID paints t.SurfacePressed (highest background
	// priority, never animated) while non-empty and matching.
	HighlightCardID string
	// RevealCardID scrolls into view and focuses its card once per
	// RevealSeq once the card is present in Cards.
	RevealCardID string
	RevealSeq    uint64

	OnAddCard  func(status KanbanStatus)
	OnOpenCard func(card KanbanCardVM)
	// OnMoveCard reports a drop on an active board to target status before
	// beforeCardID ("" = column end). Never fired on archived boards or for
	// self / no-op drops.
	OnMoveCard func(cardID string, target KanbanStatus, beforeCardID string)
	// OnCardMenu is optional: right-click or context-menu key on a card.
	OnCardMenu func(card KanbanCardVM)
}

// KanbanBoardBody renders the fixed Todo / Doing / Done columns, their card
// lists, and window-local card drag-and-drop for active boards. Shells own
// the toolbar, optimistic list state, persistence, and highlight timers.
func KanbanBoardBody(c *ui.Context, o KanbanBoardViewOptions) {
	t := c.Theme()
	scale := textScale(c)
	prefix := o.KeyPrefix
	if prefix == "" {
		prefix = "kanban"
	}
	state := o.State
	if state == nil {
		state = NewKanbanViewState()
	}
	viewportW := o.Width
	if viewportW <= 0 {
		if w, _ := c.Size(); w > 0 {
			viewportW = w
		} else {
			viewportW = 3*kanbanColMinWidth + 2*kanbanColGap + 2*kanbanOuterInset
		}
	}
	innerW := viewportW - 2*kanbanOuterInset

	colW := float32(0)
	contentW := float32(0)
	if o.Touch {
		// Leave an 8-DIP peek of the next column's non-interactive surface
		// container: with 8 outer inset + colW + 8 gap + colW start, the next
		// column's padded interactive content begins exactly at the right
		// clip edge, so no horizontally clipped card/button sliver enters the
		// accessibility/hit-test set.
		colW = innerW - Space8
		if colW < kanbanColMinWidth {
			colW = kanbanColMinWidth
		}
		contentW = 3*colW + 2*kanbanColGap
	} else {
		minContentW := 3*kanbanColMinWidth + 2*kanbanColGap
		contentW = innerW
		if contentW < minContentW {
			contentW = minContentW
		}
	}

	grouped := GroupKanbanCards(o.Cards)
	wantReveal := o.RevealCardID != "" && (!state.revealed || o.RevealSeq != state.lastRevealSeq)
	titleSize := float32(13) * scale
	headerSize := float32(14) * scale
	listGap := float32(Space6)
	headerH := kanbanHeaderHCompact
	addActionW := kanbanAddActionCompact
	if o.Touch {
		titleSize = 16 * scale
		headerSize = 16 * scale
		listGap = kanbanCardListGap
		headerH = kanbanHeaderHTouch
		addActionW = kanbanAddActionTouch
	}
	metaSize := float32(12) * scale

	root := ui.Column(c.Key(prefix)).FillWidth().Grow(1).Shrink(1).MinHeight(0)
	root.Children(func() {
		// One board-level pointer probe tracks the pointer without putting
		// flagTrackPointer on individual cards: on touch, flagTrackPointer on
		// cards makes overScroller() hand finger swipes to card drag instead of
		// column scrolling (MyGo touch.go). IgnoreInput keeps the probe out of
		// hitChain; PointerPosition still reads the live global pointer.
		probe := ui.Box(c.Key(prefix+"-pointer-probe")).Absolute().Left(0).Top(0).Size(1, 1).
			IgnoreInput(true).AccessHidden(true)
		_, probeLocalY, _ := probe.PointerPosition()
		pointerWinY := probe.Bounds().Y + probeLocalY

		viewport := ui.ScrollHorizontal(c.Key(prefix + "-columns-scroll")).
			Grow(1).FillWidth().Shrink(1).Padding(kanbanOuterInset).AlignItems(ui.Stretch)
		viewport.Children(func() {
			row := ui.Row(c.Key(prefix + "-columns-row")).Width(contentW).FillHeight().AlignItems(ui.Stretch).Gap(kanbanColGap)
			row.Children(func() {
				for _, status := range KanbanStatuses() {
					status := status
					columnCards := grouped[status]
					col := ui.Column(c.Key(prefix + "-column-" + string(status))).
						Role(ui.RoleGroup).Label(KanbanStatusLabel(c, status)).
						FillHeight().Shrink(0).Radius(kanbanColRadius).Background(t.Surface).
						Padding(kanbanColPadding).Gap(kanbanColGap)
					if o.Touch {
						col.Width(colW)
					} else {
						col.MinWidth(kanbanColMinWidth).Grow(1).Shrink(1).Basis(0)
					}
					col.Children(func() {
						kanbanColumnHeader(c, prefix, status, len(columnCards), o.Board.Archived, headerH, addActionW, headerSize, metaSize, o.OnAddCard)

						dropBox := ui.Column(c.Key(prefix + "-column-body-" + string(status))).Grow(1).FillWidth().MinHeight(0)
						if !o.Board.Archived {
							dropVal, droppedOnCol := ui.Drop[kanbanDragValue](dropBox)
							overVal, isOverCol := ui.DragOver[kanbanDragValue](dropBox)
							colHighlight := false
							if isOverCol && overVal.boardID == o.Board.ID {
								if _, changed := MoveKanbanCardInList(o.Cards, overVal.cardID, status, ""); changed {
									colHighlight = true
								}
							}
							if colHighlight {
								dropBox.Background(t.SurfaceHover)
							}
							if droppedOnCol && dropVal.boardID == o.Board.ID {
								if _, changed := MoveKanbanCardInList(o.Cards, dropVal.cardID, status, ""); changed && o.OnMoveCard != nil {
									o.OnMoveCard(dropVal.cardID, status, "")
								}
							}
						}
						dropBox.Children(func() {
							if len(columnCards) == 0 {
								ui.Row(c).FillWidth().Justify(ui.Center).Children(func() {
									ui.Text(c, msg(c, "kanban.noCards", nil)).FontSize(metaSize).TextColor(t.TextMuted)
								})
							}
							scroll := ui.Scroll(c.Key(prefix + "-cards-scroll-" + string(status))).Grow(1).FillWidth().Shrink(1).MinHeight(0).TrackScroll(state.columnScroll(status))
							scroll.Children(func() {
								list := ui.Column(c.Key(prefix + "-cards-" + string(status))).FillWidth().Gap(listGap)
								list.Children(func() {
									for _, card := range columnCards {
										card := card
										kanbanCardView(c, cardViewArgs{
											prefix: prefix, card: card, colCards: columnCards, allCards: o.Cards,
											board: o.Board, highlightID: o.HighlightCardID,
											titleSize: titleSize, notesSize: metaSize,
											onOpen: o.OnOpenCard, onMove: o.OnMoveCard, onMenu: o.OnCardMenu,
											reveal: wantReveal && card.ID == o.RevealCardID,
											touch:  o.Touch, pointerWinY: pointerWinY,
										})
										if wantReveal && card.ID == o.RevealCardID {
											state.lastRevealSeq = o.RevealSeq
											state.revealed = true
										}
									}
								})
							})
						})
					})
				}
			})
		})
	})
}

func kanbanColumnHeader(c *ui.Context, prefix string, status KanbanStatus, count int, archived bool, headerH, addActionW, headerSize, metaSize float32, onAdd func(KanbanStatus)) {
	t := c.Theme()
	head := ui.Row(c.Key(prefix + "-head-" + string(status))).FillWidth().Height(headerH).Gap(Space8).AlignItems(ui.Center)
	head.Children(func() {
		ui.Text(c, KanbanStatusLabel(c, status)).FontSize(headerSize).FontWeight(500).TextColor(t.Text).
			Grow(1).MinWidth(0).SingleLine()
		ui.Text(c, strconv.Itoa(count)).FontSize(metaSize).TextColor(t.TextMuted).Shrink(0)
		if !archived {
			addLabel := msg(c, "kanban.addCard", nil)
			btn := paneIconAction(c, prefix+"-add-"+string(status), addLabel+": "+KanbanStatusLabel(c, status),
				icons.Plus, addActionW, ui.Transparent, t.SurfaceHover, t.TextMuted)
			btn = Tooltip(c, btn, addLabel)
			if btn.Clicked() && onAdd != nil {
				onAdd(status)
			}
		}
	})
}

type cardViewArgs struct {
	prefix      string
	card        KanbanCardVM
	colCards    []KanbanCardVM
	allCards    []KanbanCardVM
	board       KanbanBoardVM
	highlightID string
	titleSize   float32
	notesSize   float32
	onOpen      func(KanbanCardVM)
	onMove      func(cardID string, target KanbanStatus, beforeCardID string)
	onMenu      func(KanbanCardVM)
	reveal      bool
	touch       bool
	pointerWinY float32
}

func kanbanCardView(c *ui.Context, a cardViewArgs) {
	t := c.Theme()
	card := a.card
	isRow := a.touch
	el := ui.ButtonBase(c.Key(a.prefix + "-card-" + card.ID)).
		FillWidth().Shrink(0).Radius(kanbanCardRadius).
		BorderWidth(1).BorderColor(t.Border).
		Role(ui.RoleListItem).Label(card.Title)
	if isRow {
		el.Padding(kanbanCardPadding).Gap(kanbanCardGap).Row().AlignItems(ui.Start)
	} else {
		el.Padding(Space6, Space8).Gap(Space4).Column().AlignItems(ui.Start)
	}

	var droppedVal kanbanDragValue
	dropped := false
	moveCardID := ""
	moveTarget := KanbanStatus("")
	moveBefore := ""
	showLine := false
	lineBefore := true
	var lineColor ui.Color

	if !a.board.Archived {
		// On touch only the grip handle drags: swiping anywhere else on the card
		// scrolls the column. Desktop keeps whole-card drag.
		if !a.touch {
			el.Drag(kanbanDragValue{boardID: a.board.ID, cardID: card.ID})
		}
		droppedVal, dropped = ui.Drop[kanbanDragValue](el)
		overVal, isOver := ui.DragOver[kanbanDragValue](el)
		b := el.Bounds()
		localY := a.pointerWinY - b.Y
		beforeOver := b.H <= 0 || localY < b.H/2

		if isOver && overVal.boardID == a.board.ID && overVal.cardID != card.ID {
			beforeID := KanbanBeforeIDForInsert(a.colCards, overVal.cardID, card.ID, beforeOver)
			if _, changed := MoveKanbanCardInList(a.allCards, overVal.cardID, card.Status, beforeID); changed {
				showLine = true
				lineBefore = beforeOver
				lineColor = t.Accent
			}
		}
		if dropped && droppedVal.boardID == a.board.ID && droppedVal.cardID != card.ID {
			beforeID := KanbanBeforeIDForInsert(a.colCards, droppedVal.cardID, card.ID, beforeOver)
			if _, changed := MoveKanbanCardInList(a.allCards, droppedVal.cardID, card.Status, beforeID); changed {
				moveCardID = droppedVal.cardID
				moveTarget = card.Status
				moveBefore = beforeID
			}
		}
	}

	switch {
	case card.ID == a.highlightID && a.highlightID != "":
		el.Background(t.SurfacePressed)
	case el.Pressed():
		el.Background(t.SurfacePressed)
	case el.Hovered():
		el.Background(t.SurfaceHover)
	default:
		el.Background(InputSurface(t))
	}

	if showLine {
		// Precomputed build-time color and rect offsets only inside DrawOver.
		h := kanbanIndicatorHeight
		el.DrawOver(func(p *ui.Painter, r ui.Rect) {
			y := r.Y
			if !lineBefore {
				y = r.Y + r.H - h
			}
			p.Fill(ui.Rect{X: r.X, Y: y, W: r.W, H: h}, lineColor, 0)
		})
	}

	buildTexts := func() {
		titleEl := ui.Text(c, card.Title).FontSize(a.titleSize).FontWeight(500).TextColor(t.Text).FillWidth()
		if a.touch {
			titleEl.MaxLines(2)
		} else {
			titleEl.SingleLine()
		}
		if card.Notes != "" {
			notesEl := ui.Text(c, card.Notes).FontSize(a.notesSize).TextColor(t.TextMuted).FillWidth()
			if a.touch {
				notesEl.MaxLines(2)
			} else {
				notesEl.SingleLine()
			}
		}
	}
	el.Children(func() {
		if a.touch {
			if !a.board.Archived {
				// Decorative pointer drag grip, hidden from a11y because keyboard
				// and screen-reader users move cards via form/menu actions.
				handle := ui.Box(c.Key(a.prefix + "-handle-" + card.ID)).Width(44).Height(44).
					Shrink(0).Center().AccessHidden(true).
					Drag(kanbanDragValue{boardID: a.board.ID, cardID: card.ID})
				handle.Children(func() {
					ui.Icon(c, icons.GripVertical).FontSize(20).TextColor(t.TextMuted)
				})
			}
			ui.Column(c.Key(a.prefix + "-texts-" + card.ID)).Grow(1).MinWidth(0).Gap(kanbanCardGap).Children(buildTexts)
			return
		}
		buildTexts()
	})
	Tooltip(c, el, card.Title)

	if a.reveal {
		el.ScrollIntoView(ui.ScrollIntoViewOptions{Block: ui.ScrollNearest, Inline: ui.ScrollNearest})
		el.Focus(ui.FocusOptions{PreventScroll: true})
	}

	if moveCardID != "" {
		if a.onMove != nil {
			a.onMove(moveCardID, moveTarget, moveBefore)
		}
	}
	if el.Clicked() && a.onOpen != nil {
		a.onOpen(card)
	}
	if a.onMenu != nil {
		if el.RightClicked() {
			a.onMenu(card)
		}
		el.OnShortcut(ui.Shift, ui.KeyF10, func() { a.onMenu(card) })
		el.OnShortcut(0, ui.KeyContextMenu, func() { a.onMenu(card) })
	}
}
