package clientui

import (
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"

	"github.com/ijkzen/artemis/internal/clienttext"
)

const (
	mobileSheetGrabberHeight    = 17 // 8 top margin + 5 height + 4 bottom margin
	defaultMobileSheetMaxDetent = 0.92
)

// MobileSheetOptions are what a MobileSheet rests at and shows, mirroring
// ui/mobile's SheetOptions.
type MobileSheetOptions struct {
	Detents    []float32
	NoGrabber  bool
	NoDismiss  bool
	Background *ui.Color
	Label      string
	// FitContent sizes the sheet to its content instead of a fixed fraction
	// of the window, up to MaxDetent (default 0.92). Its body keeps its
	// final height while the visible window clips to it (MOT-01).
	FitContent bool
	MaxDetent  float32
	// MaxWidth caps and centers a FitContent sheet on wide screens.
	MaxWidth float32
	// OnEscape, when non-nil, runs on Escape before the sheet closes; returning
	// true consumes the shortcut and keeps the sheet open (for example to step
	// back from a file preview to its directory tree).
	OnEscape func() bool
}

func maxDetentOrDefault(maxDetent float32) float32 {
	if maxDetent <= 0 || maxDetent > 1 {
		return defaultMobileSheetMaxDetent
	}
	return maxDetent
}

// MobileSheetMaxContentHeight is the room a FitContent sheet's content can
// take below its grabber and above the window's bottom inset (the keyboard
// included), capped at maxDetent of the window.
func MobileSheetMaxContentHeight(c *ui.Context, maxDetent float32) float32 {
	_, winH := c.Size()
	_, _, bottom, _ := c.SafeArea()
	return max(120, winH*maxDetentOrDefault(maxDetent)-bottom-mobileSheetGrabberHeight)
}

type mobileSheetState struct {
	offset        ui.Point
	shown, opened bool
	height        float32
	detent        int
	contentH      float32
}

type mobileSheetKey struct{ open *bool }

// MobileSheet is ui/mobile's bottom sheet with Artemis's measured motion
// (DESIGN.md §4.5, ZCode bottom-sheet.tsx): the panel slides over 200ms with
// CSS `ease` (cubic-bezier(.25,.1,.25,1)) — accelerating away from the bottom
// edge and decelerating into its detent, with no spring — while the backdrop
// dims in lockstep with the slide. MyGo's mobile.Sheet leaves Draggable's
// Animation at zero, which glides on a spring instead.
// designlint:allow raw-color: 黑 α 阴影/scrim 效果层，非调色板 token；2026-12-23 确认
func MobileSheet(c *ui.Context, open *bool, o MobileSheetOptions, content func()) {
	s := ui.Local(c.Root(), mobileSheetKey{open}, func() mobileSheetState { return mobileSheetState{} })
	if !*open && !s.shown {
		return
	}
	_, winH := c.Size()
	_, _, bottom, _ := c.SafeArea()
	grabberH := float32(0)
	if !o.NoGrabber {
		grabberH = mobileSheetGrabberHeight
	}
	detents := o.Detents
	if o.FitContent {
		if s.contentH > 0 {
			h := min(s.contentH+grabberH+bottom, winH*maxDetentOrDefault(o.MaxDetent))
			detents = []float32{h / winH}
		} else {
			detents = []float32{min(0.5, MobileSheetMaxContentHeight(c, o.MaxDetent)/winH)}
		}
	}
	if len(detents) == 0 {
		detents = []float32{0.5}
	}
	tall := float32(0)
	for _, d := range detents {
		tall = max(tall, d)
	}
	height := winH * tall
	rest := func(d float32) ui.Point { return ui.Point{Y: height - winH*d} }
	closedY := height
	born := !s.shown
	if born {
		s.shown, s.opened = true, false
		s.offset = ui.Point{Y: closedY}
	}
	if !s.opened {
		s.offset = ui.Point{Y: closedY}
	}
	if s.opened && s.height != height && s.height > 0 {
		s.offset = rest(detents[min(s.detent, len(detents)-1)])
	}
	s.height = height
	points := make([]ui.Point, 0, len(detents)+1)
	for i, d := range detents {
		points = append(points, rest(d))
		if s.opened && s.offset == points[i] {
			s.detent = i
		}
	}
	if !o.NoDismiss {
		points = append(points, ui.Point{Y: closedY})
	}
	t := c.Theme()
	ui.Overlay(c, func() {
		back := ui.Box(c).Absolute().Left(0).Top(0).Right(0).Bottom(0).Modal()
		if !o.NoDismiss && (back.Clicked() ||
			(back.OverlayShortcut(0, ui.KeyEscape) && (o.OnEscape == nil || !o.OnEscape()))) {
			*open = false
		}
		bg := t.Background
		if o.Background != nil {
			bg = *o.Background
		}
		radius := float32(28)
		if mobile.Current() == mobile.Cupertino {
			radius = 14
		}
		drag := ui.DraggableOptions{
			Axis:   ui.Vertical,
			Bounds: &ui.Rect{H: closedY},
			Snap:   ui.Nearest(points...),
			Animation: ui.Animation{
				Duration: sheetDuration,
				Ease:     overlayEase,
			},
		}
		var panel ui.Element
		back.Children(func() {
			if o.FitContent {
				// The outer column holds the final height so the surface never
				// reflows. The window translates up by the height difference so
				// its bottom stays on the window's bottom, and clips to shownH.
				clip := ui.Column(c).Absolute().Left(0).Right(0).Bottom(0).Height(height)
				if o.MaxWidth > 0 {
					clip.AlignItems(ui.Center)
				}
				shownH := height
				if s.opened {
					shownH = clip.AnimateTo("fit-height", height, ui.Animation{
						Duration: sheetDuration,
						Ease:     overlayEase,
					})
				}
				clip.Children(func() {
					window := ui.Column(c).FillWidth().Height(shownH).Translate(0, height-shownH).
						Radius(radius, radius, 0, 0).Shadow(0, -2, 16, 0, ui.RGBA(0, 0, 0, 0.18)).
						Clip().Role(ui.RoleDialog).Label(o.Label)
					if o.MaxWidth > 0 {
						window.MaxWidth(o.MaxWidth)
					}
					panel = window
					panel.Clicked()
					panel.Draggable(&s.offset, drag)
					window.Children(func() {
						buildFitSheetSurface(c, s, height, shownH, bottom, bg, radius, o, content)
					})
				})
				return
			}
			panel = ui.Column(c).Absolute().Left(0).Right(0).Bottom(0).Height(height).
				Background(bg).Radius(radius, radius, 0, 0).
				Shadow(0, -2, 16, 0, ui.RGBA(0, 0, 0, 0.18)).Role(ui.RoleDialog).Label(o.Label)
			// Clicks in it stay in it.
			panel.Clicked()
			panel.Draggable(&s.offset, drag)
			panel.Children(func() {
				if !o.NoGrabber {
					ui.Box(c).Width(36).Height(5).Radius(2.5).Background(t.TextMuted.Alpha(0.35)).AlignSelf(ui.Center).Margin(8, 0, 4, 0)
				}
				ui.Column(c).Grow(1).Basis(0).Padding(0, 0, bottom, 0).Children(content)
			})
		})
		switch {
		case born:
			c.AnimationFrame() // shows below the window, to go up from there
		case !*open:
			s.offset = ui.Point{Y: closedY}
			s.opened = false
		case !s.opened:
			s.opened, s.detent = true, 0
			s.offset = rest(detents[0])
		case !o.NoDismiss && s.offset.Y >= closedY && !panel.Dragging():
			*open = false // dragged away
			s.opened = false
		}
		shown := panel.DragOffset()
		back.Background(mobileSheetScrim(1 - shown.Y/max(closedY, 1)))
		if !*open && !born && shown.Y >= closedY-0.5 {
			s.shown = false
		}
	})
}

func buildFitSheetSurface(c *ui.Context, s *mobileSheetState, height, shownH, bottom float32, bg ui.Color, radius float32, o MobileSheetOptions, content func()) {
	// While growing, the counter-translation cancels the window's shift so
	// the footer and the field in use never move; the window's rising top
	// edge reveals the header. While shrinking, the surface rides the
	// window's top edge down.
	surface := ui.Column(c).FillWidth().Height(height).Translate(0, min(0, shownH-height)).
		Background(bg).Radius(radius, radius, 0, 0)
	surface.Children(func() {
		if !o.NoGrabber {
			ui.Box(c).Width(36).Height(5).Radius(2.5).Background(c.Theme().TextMuted.Alpha(0.35)).AlignSelf(ui.Center).Margin(8, 0, 4, 0)
		}
		body := ui.Column(c).FillWidth().MaxHeight(MobileSheetMaxContentHeight(c, o.MaxDetent))
		body.Children(content)
		if h := body.LayoutBounds().H; h > 0 && h != s.contentH {
			s.contentH = h
			c.AnimationFrame()
		}
		// Keeps the window's bottom covered while a shrink glides down.
		ui.Box(c).Absolute().Left(0).Right(0).Top(height).Height(512).Background(bg)
	})
}

// designlint:allow raw-color: 黑 α scrim 效果层，非调色板 token；2026-12-23 确认
func mobileSheetScrim(fraction float32) ui.Color {
	return ui.RGBA(0, 0, 0, 0.4*max(0, min(fraction, 1)))
}

func mobileSheetPress(e ui.Element, t *ui.Theme) {
	if mobile.Current() == mobile.Material {
		mobile.Ink(e)
		return
	}
	if e.Pressed() {
		e.Background(t.SurfacePressed)
	}
}

// MobileAction is a choice of a MobileActionSheet. Hint is an optional
// second line naming the target or why the choice is disabled (STA-05).
type MobileAction struct {
	Label       string
	Hint        string
	Destructive bool
	Disabled    bool
	OnTap       func()
}

// MobileActionSheetOptions are what a MobileActionSheet says.
type MobileActionSheetOptions struct {
	Title, Message string
	Cancel         string
}

// MobileActionSheet shows a MobileSheet of choices coming up from the bottom
// edge with the 200ms ease curve: iOS's action sheet on Cupertino, a bottom
// sheet's list on Material. Choosing one, or going back, sets *open to false.
//
// The sheet's detent is measured from the wrapped header (title capped at two
// lines, with the full title kept on the dialog's accessible label) plus the
// action rows and bottom safe-area inset. The header yields space first when
// the sheet hits its 0.9 cap, so the actions and Cancel never shrink off the
// bottom (LIST-05, A11Y-06, CPY-07).
// designlint:allow raw-color: 黑 α 透明重置效果层，非调色板 token；2026-12-23 确认
func MobileActionSheet(c *ui.Context, open *bool, o MobileActionSheetOptions, actions ...MobileAction) {
	if o.Cancel == "" {
		o.Cancel = clienttext.Msg(c, "common.cancel", nil)
	}
	t := c.Theme()
	scale := TextScale(c)
	winW, winH := c.Size()
	_, _, bottom, _ := c.SafeArea()
	if mobile.Current() == mobile.Cupertino {
		bg := ui.RGBA(0, 0, 0, 0)
		// Floating sheets must use an opaque menu/popover surface, never the
		// 3–5% translucent Surface layer (DESIGN.md §2.2, TR-15): on a
		// transparent sheet background t.Surface lets bars behind it bleed
		// through Cancel and the action rows.
		surface := InputSurface(t)
		rowH := max(57, 44*scale)
		headerH := mobileActionHeaderHeight(c, winW-48, o.Title, o.Message, 13*scale, 13*scale, 600, 2, 12, 12)
		actionsH := mobileActionsHeight(c, actions, winW-48, rowH, 20, scale)
		// Group box (header + actions + hairlines), 8 gap, Cancel, 8 bottom
		// padding, 16 top margin, and the bottom safe-area inset.
		need := headerH + actionsH + rowH + float32(len(actions)) + 32 + bottom
		MobileSheet(c, open, MobileSheetOptions{Detents: []float32{min(need/max(winH, 1), 0.9)}, NoGrabber: true, Background: &bg, Label: o.Title}, func() {
			ui.Column(c).Padding(0, 8, 8, 8).Gap(8).Grow(1).Basis(0).MinHeight(0).Justify(ui.End).Children(func() {
				ui.Column(c).FillWidth().Shrink(1).MinHeight(0).Background(surface).Radius(14).Clip().Children(func() {
					if o.Title != "" || o.Message != "" {
						ui.Column(c).FillWidth().Shrink(1).MinHeight(0).Clip().Children(func() {
							ui.Scroll(c.Key("action-sheet-header")).FillWidth().Children(func() {
								ui.Column(c).FillWidth().Padding(12, 16).AlignItems(ui.Center).Gap(2).Children(func() {
									if o.Title != "" {
										ui.Text(c, o.Title).FontSize(13 * scale).FontWeight(600).
											TextColor(t.TextMuted).TextAlign(ui.Center).MaxLines(2)
									}
									if o.Message != "" {
										ui.Text(c, o.Message).FontSize(13 * scale).TextColor(t.TextMuted).TextAlign(ui.Center)
									}
								})
							})
						})
						ui.Divider(c)
					}
					ui.Column(c).FillWidth().Shrink(0).Children(func() {
						for i, a := range actions {
							if i > 0 {
								ui.Divider(c)
							}
							mobileActionRow(c, i, a, open, rowH, true, scale)
						}
					})
				})
				cancel := ui.Row(c).Height(rowH).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).
					Background(surface).Radius(14).Role(ui.RoleButton).Label(o.Cancel)
				mobileSheetPress(cancel, t)
				cancel.Children(func() { ui.Text(c, o.Cancel).FontWeight(600).TextColor(t.Accent).FontSize(20 * scale) })
				if cancel.Clicked() {
					*open = false
				}
			})
		})
		return
	}
	rowH := max(52, 44*scale)
	headerH := mobileActionHeaderHeight(c, winW-48, o.Title, o.Message, 16*scale, 13*scale, 500, 8, 12, 8)
	actionsH := mobileActionsHeight(c, actions, winW-48, rowH, 16, scale)
	// Grabber (17), measured header, action rows, and the bottom safe area.
	need := mobileSheetGrabberHeight + headerH + actionsH + bottom
	MobileSheet(c, open, MobileSheetOptions{Detents: []float32{min(need/max(winH, 1), 0.9)}, Label: o.Title}, func() {
		ui.Column(c).FillWidth().Grow(1).Basis(0).MinHeight(0).Justify(ui.End).Children(func() {
			if o.Title != "" || o.Message != "" {
				ui.Column(c).FillWidth().Shrink(1).MinHeight(0).Clip().Children(func() {
					ui.Scroll(c.Key("action-sheet-header")).FillWidth().Children(func() {
						ui.Column(c).FillWidth().Padding(12, 24, 8, 24).Gap(8).Children(func() {
							if o.Title != "" {
								ui.Text(c, o.Title).FontSize(16 * scale).FontWeight(500).TextColor(t.TextMuted).MaxLines(2)
							}
							if o.Message != "" {
								ui.Text(c, o.Message).FontSize(13 * scale).TextColor(t.TextMuted)
							}
						})
					})
				})
			}
			ui.Column(c).FillWidth().Shrink(0).Children(func() {
				for i, a := range actions {
					mobileActionRow(c, i, a, open, rowH, false, scale)
				}
			})
		})
	})
}

// mobileActionHeaderHeight measures the wrapped header height at the sheet's
// text width, matching the two-line title cap and padding of the header built
// inside the sheet.
func mobileActionHeaderHeight(c *ui.Context, width float32, title, message string, titleSize, msgSize float32, titleWeight int, gap, padTop, padBottom float32) float32 {
	if title == "" && message == "" {
		return 0
	}
	h := padTop + padBottom
	if title != "" {
		span := ui.Span{Text: title, Size: titleSize, Weight: titleWeight}
		_, lineH := c.MeasureText(0, span)
		_, wrappedH := c.MeasureText(width, span)
		h += min(wrappedH, 2*lineH)
	}
	if title != "" && message != "" {
		h += gap
	}
	if message != "" {
		_, msgH := c.MeasureText(width, ui.Span{Text: message, Size: msgSize, Weight: 400})
		h += msgH
	}
	return h
}

// mobileActionsHeight sums the action rows' heights so a row carrying a Hint
// is budgeted at its wrapped two-line height rather than the single-line rowH.
func mobileActionsHeight(c *ui.Context, actions []MobileAction, width, rowH, labelSize, scale float32) float32 {
	h := float32(0)
	for _, a := range actions {
		if a.Hint == "" {
			h += rowH
			continue
		}
		_, labelH := c.MeasureText(width, ui.Span{Text: a.Label, Size: labelSize * scale, Weight: 400})
		_, hintH := c.MeasureText(width, ui.Span{Text: a.Hint, Size: 13 * scale, Weight: 400})
		h += max(rowH, labelH+hintH+Space2+Space16)
	}
	return h
}

func mobileActionRow(c *ui.Context, i int, a MobileAction, open *bool, height float32, centered bool, scale float32) {
	t := c.Theme()
	color := t.Accent
	if !centered {
		color = t.Text
	}
	if a.Destructive {
		color = t.Danger
	}
	size := float32(16)
	if centered {
		size = 20
	}
	row := ui.Row(c.Key(i)).MinHeight(height).Shrink(0).AlignItems(ui.Center).PaddingX(24).
		Role(ui.RoleButton).Label(a.Label).Disabled(a.Disabled)
	if centered {
		row.Justify(ui.Center)
	}
	mobileSheetPress(row, t)
	if a.Hint == "" {
		row.Height(height)
		row.Children(func() { ui.Text(c, a.Label).TextColor(color).FontSize(size * scale).SingleLine() })
	} else {
		row.PaddingY(Space8).Children(func() {
			ui.Column(c).FillWidth().Gap(Space2).Children(func() {
				ui.Text(c, a.Label).TextColor(color).FontSize(size * scale)
				ui.Text(c, a.Hint).TextColor(t.TextMuted).FontSize(13 * scale)
			})
		})
	}
	if row.Clicked() {
		*open = false
		if a.OnTap != nil {
			a.OnTap()
		}
	}
}
