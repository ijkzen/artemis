package clientui

import (
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"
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
		if !o.NoDismiss && (back.Clicked() || back.OverlayShortcut(0, ui.KeyEscape)) {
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

// MobileAction is a choice of a MobileActionSheet.
type MobileAction struct {
	Label       string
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
func MobileActionSheet(c *ui.Context, open *bool, o MobileActionSheetOptions, actions ...MobileAction) {
	if o.Cancel == "" {
		o.Cancel = "Cancel"
	}
	t := c.Theme()
	_, winH := c.Size()
	if mobile.Current() == mobile.Cupertino {
		bg := ui.RGBA(0, 0, 0, 0)
		rowH := float32(57)
		_, _, bottom, _ := c.SafeArea()
		need := rowH*float32(len(actions)+1) + 40 + bottom
		if o.Title != "" || o.Message != "" {
			need += 72
		}
		MobileSheet(c, open, MobileSheetOptions{Detents: []float32{min(need/max(winH, 1), 0.9)}, NoGrabber: true, Background: &bg, Label: o.Title}, func() {
			ui.Column(c).Padding(0, 8, 8, 8).Gap(8).Grow(1).Justify(ui.End).Children(func() {
				ui.Column(c).Background(t.Surface).Radius(14).Clip().Children(func() {
					if o.Title != "" || o.Message != "" {
						ui.Column(c).Padding(12, 16).AlignItems(ui.Center).Gap(2).Children(func() {
							if o.Title != "" {
								ui.Text(c, o.Title).FontSize(13).Bold().TextColor(t.TextMuted)
							}
							if o.Message != "" {
								ui.Text(c, o.Message).FontSize(13).TextColor(t.TextMuted).TextAlign(ui.Center)
							}
						})
						ui.Divider(c)
					}
					for i, a := range actions {
						if i > 0 {
							ui.Divider(c)
						}
						mobileActionRow(c, i, a, open, rowH, true)
					}
				})
				cancel := ui.Row(c).Height(rowH).AlignItems(ui.Center).Justify(ui.Center).Background(t.Surface).Radius(14).Role(ui.RoleButton).Label(o.Cancel)
				mobileSheetPress(cancel, t)
				cancel.Children(func() { ui.Text(c, o.Cancel).Bold().TextColor(t.Accent).FontSize(20) })
				if cancel.Clicked() {
					*open = false
				}
			})
		})
		return
	}
	rowH := float32(52)
	_, _, bottom, _ := c.SafeArea()
	need := rowH*float32(len(actions)) + 48 + bottom
	if o.Title != "" {
		need += 48
	}
	MobileSheet(c, open, MobileSheetOptions{Detents: []float32{min(need/max(winH, 1), 0.9)}, Label: o.Title}, func() {
		ui.Column(c).Grow(1).Children(func() {
			if o.Title != "" {
				ui.Text(c, o.Title).TextColor(t.TextMuted).Padding(12, 24)
			}
			for i, a := range actions {
				mobileActionRow(c, i, a, open, rowH, false)
			}
		})
	})
}

func mobileActionRow(c *ui.Context, i int, a MobileAction, open *bool, height float32, centered bool) {
	t := c.Theme()
	color := t.Accent
	if !centered {
		color = t.Text
	}
	if a.Destructive {
		color = t.Danger
	}
	row := ui.Row(c.Key(i)).Height(height).AlignItems(ui.Center).PaddingX(24).Role(ui.RoleButton).Label(a.Label).Disabled(a.Disabled)
	if centered {
		row.Justify(ui.Center)
	}
	mobileSheetPress(row, t)
	size := float32(16)
	if centered {
		size = 20
	}
	row.Children(func() { ui.Text(c, a.Label).TextColor(color).FontSize(size) })
	if row.Clicked() {
		*open = false
		if a.OnTap != nil {
			a.OnTap()
		}
	}
}
