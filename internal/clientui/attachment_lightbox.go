package clientui

import (
	"math"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The attachment lightbox, both shells' fullscreen image viewer. The
// reference opens one for every image a composer or a prompt carries
// (image-preview-dialog.tsx): a near-opaque page backdrop, the picture
// contained and centered at its fit size, a zoom the wheel, a pinch and
// the buttons drive between half and three times, a drag that pans the
// zoomed picture, and — when more than one image is open — arrows that
// walk the set, wrapping at its ends.

// Lightbox zoom bounds and step (ImagePreviewSurface.tsx:125-126, the
// actions' button step in ImagePreviewActions.tsx).
const (
	lightboxMinScale  float32 = 0.5
	lightboxMaxScale  float32 = 3
	lightboxScaleStep float32 = 0.5
)

// The lightbox's measured chrome, from the reference's dialogs and action
// bar. The close button and each gallery arrow are a 28 circle
// (image-preview-dialog.tsx:151-190); the zoom bar is a 12-cornered
// popover strip inset 16 from the top — 48 under the macOS title band —
// and 64 from the right, its buttons 28 in 6 padding
// (ImagePreviewActions.tsx:237).
const (
	LightboxButtonSize    float32 = 28
	LightboxCloseInset    float32 = 16
	LightboxActionsRight  float32 = 64
	LightboxActionsInsetY float32 = 16
	// LightboxMacTopInset is the room the macOS title band takes above the
	// floating chrome; the reference raises its bar to 48 on the mac
	// desktop (ImagePreviewActions.tsx:237 platform-mac-desktop:top-12).
	LightboxMacTopInset float32 = 48
	// LightboxImageRadius is the picture's 12 corner
	// (ImagePreviewSurface.tsx:491-521 rounded-xl).
	LightboxImageRadius float32 = 12
)

// LightboxItem is one image an open lightbox shows.
type LightboxItem struct {
	// Name labels the picture for assistive technology.
	Name string
	// Image is the decoded picture — a bitmap or an SVG — nil while it
	// still loads.
	Image ui.ImageSource
	// Unavailable marks a picture whose bytes never arrived; the viewer
	// says so instead of an empty frame.
	Unavailable bool
}

// LightboxState is one open lightbox's zoom and pan, which a rebuild keeps;
// the shell resets it when a new viewer opens, and the view resets it when
// the shown image changes, as the reference re-fits per picture.
type LightboxState struct {
	// Scale is the zoom on top of the fit size, 1 for none.
	Scale float32
	// Offset pans the scaled picture from the viewport's center, DIPs.
	OffsetX, OffsetY float32

	// item is the index the zoom and pan belong to.
	item int
	// dragging holds the primary press the pan follows.
	dragging bool
	lastX    float32
	lastY    float32
}

// Reset returns the state to a fresh open: fit size, centered.
func (s *LightboxState) Reset() { *s = LightboxState{Scale: 1} }

// zoomBy multiplies the scale, clamped to the reference's bounds.
func (s *LightboxState) zoomBy(factor float32) {
	if factor <= 0 || math.IsNaN(float64(factor)) || math.IsInf(float64(factor), 0) {
		return
	}
	s.setScale(s.Scale * factor)
}

// setScale sets the zoom, clamped to the reference's bounds.
func (s *LightboxState) setScale(v float32) {
	if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
		return
	}
	s.Scale = min(max(v, lightboxMinScale), lightboxMaxScale)
}

// LightboxOptions carries the lightbox's callbacks and platform room.
type LightboxOptions struct {
	// TopInset is the room above the floating chrome: the macOS title
	// band's 48 on the desktop, 0 where nothing sits above.
	TopInset float32
	// OnClose closes the viewer.
	OnClose func()
	// OnNavigate walks the open set by delta images, wrapping.
	OnNavigate func(delta int)
}

// close runs OnClose, nil-safe.
func (o LightboxOptions) close() {
	if o.OnClose != nil {
		o.OnClose()
	}
}

// navigate runs OnNavigate, nil-safe.
func (o LightboxOptions) navigate(delta int) {
	if o.OnNavigate != nil {
		o.OnNavigate(delta)
	}
}

// wheelZoomFactor is one wheel notch's zoom, the reference's exponential
// step (ImagePreviewSurface.tsx:161-171): down rolls out, up rolls in.
func wheelZoomFactor(dy float32) float32 {
	clamped := min(max(dy, -300), 300)
	return float32(math.Exp(-float64(clamped) * 0.002))
}

// Lightbox shows items[index] in a fullscreen viewer. Call it while the
// viewer is open, from the shell's view: it builds its own overlay layer.
func Lightbox(c *ui.Context, state *LightboxState, items []LightboxItem, index int, opts LightboxOptions) {
	if index < 0 || index >= len(items) {
		return
	}
	t := c.Theme()
	item := items[index]
	if state.item != index {
		// A new picture re-fits: the reference's surface is per picture.
		state.item = index
		state.Scale = 1
		state.OffsetX, state.OffsetY = 0, 0
	}
	if state.Scale == 0 {
		state.Scale = 1
	}

	ui.Overlay(c, func() {
		// The page-colored backdrop is the viewer's only surface; there is
		// no panel and no border (image-preview-dialog.tsx:128-147). The
		// reference veils the page at 95% over a blur; MyGo has no blur
		// primitive, and a translucent veil without it leaves the page
		// sharp behind the viewer, so the backdrop reads opaque.
		back := ui.Box(c.Key("lightbox-backdrop")).Absolute().Left(0).Top(0).Right(0).Bottom(0).
			Center().Background(t.Background).Modal().Transition(BackdropTransition())
		if back.Clicked() || back.OverlayShortcut(0, ui.KeyEscape) {
			opts.close()
			return
		}
		// The arrows walk the set wherever the focus sits, the way the
		// reference listens on the window (image-preview-dialog.tsx:88-102).
		if back.OverlayShortcut(0, ui.KeyLeft) {
			opts.navigate(-1)
		}
		if back.OverlayShortcut(0, ui.KeyRight) {
			opts.navigate(1)
		}

		back.Children(func() {
			lightboxSurface(c, state, item, opts)
		})
		lightboxClose(c, opts, t)
		if len(items) > 1 {
			lightboxArrows(c, opts, t)
		}
		lightboxActions(c, state, t, opts.TopInset)
	})
}

// lightboxSurface lays the picture out: contained, centered, at its fit
// size times the zoom, pannable by drag and by the offsets the zoom keeps.
func lightboxSurface(c *ui.Context, state *LightboxState, item LightboxItem, opts LightboxOptions) {
	t := c.Theme()
	switch {
	case item.Unavailable:
		ui.Row(c.Key("lightbox-unavailable")).Fill().Justify(ui.Center).AlignItems(ui.Center).Children(func() {
			ui.Text(c, msg(c, "attachment.preview.unavailable", nil)).
				Role(ui.RoleAlert).TextColor(t.TextMuted).FontSize(14)
		})
		return
	case item.Image == nil:
		ui.Row(c.Key("lightbox-loading")).Fill().Justify(ui.Center).AlignItems(ui.Center).Children(func() {
			ui.Text(c, msg(c, "attachment.preview.loading", nil)).
				Role(ui.RoleStatus).TextColor(t.TextMuted).FontSize(14)
		})
		return
	}

	width, height := c.Size()
	naturalW, naturalH := ui.ImageSize(item.Image)
	fit := lightboxFit(naturalW, naturalH, width, height)
	displayW := naturalW * fit * state.Scale
	displayH := naturalH * fit * state.Scale

	surface := ui.Box(c.Key("lightbox-surface")).Absolute().Left(0).Top(0).Right(0).Bottom(0).Clip()
	surface.HandleInput(func(ev ui.InputEvent) bool {
		switch ev.Kind {
		case ui.InputPointerDown:
			if ev.Button == 0 {
				// The primary press captures: the moves that follow pan,
				// even past the surface, as the reference's pointer
				// capture does.
				state.dragging = true
				state.lastX, state.lastY = ev.X, ev.Y
			}
			// A secondary press swallows too: clicking the picture never
			// closes the viewer, as the reference's surface keeps its own
			// clicks.
			return true
		case ui.InputPointerMove:
			if !state.dragging {
				return false
			}
			state.OffsetX += ev.X - state.lastX
			state.OffsetY += ev.Y - state.lastY
			state.lastX, state.lastY = ev.X, ev.Y
			lightboxClampPan(state, displayW, displayH, width, height)
			return true
		case ui.InputPointerUp:
			state.dragging = false
			return true
		case ui.InputScroll:
			// A wheel notch zooms about the center, as the reference's
			// wheel does; the zoomed picture pans by drag.
			state.zoomBy(wheelZoomFactor(ev.DY))
			lightboxClampPan(state, displayW, displayH, width, height)
			return true
		case ui.InputZoom:
			// A pinch zooms about the center by its factor.
			state.zoomBy(ev.Scale)
			lightboxClampPan(state, displayW, displayH, width, height)
			return true
		}
		return false
	})
	surface.Children(func() {
		// The picture sits at the viewport's center plus the pan, sized
		// exactly by its fit and zoom (ImagePreviewSurface.tsx:491-521);
		// Contain fills the box the aspect math already matched.
		ui.Image(c, item.Image).Label(item.Name).
			Absolute().Left(width/2-displayW/2+state.OffsetX).Top(height/2-displayH/2+state.OffsetY).
			Size(displayW, displayH).Radius(LightboxImageRadius)
	})
}

// lightboxFit is the size the picture starts at: as large as the viewport
// fits it, never larger than its own pixels (ImagePreviewSurface.tsx:86-91).
func lightboxFit(naturalW, naturalH, viewW, viewH float32) float32 {
	if naturalW <= 0 || naturalH <= 0 {
		return 1
	}
	return min(1, viewW/naturalW, viewH/naturalH)
}

// lightboxClampPan keeps the picture reachable: a picture smaller than the
// viewport stays centered, a larger one pans only far enough to keep an
// edge in view, as the reference's clampOffset does.
func lightboxClampPan(state *LightboxState, displayW, displayH, viewW, viewH float32) {
	maxX := max(0, (displayW-viewW)/2)
	maxY := max(0, (displayH-viewH)/2)
	state.OffsetX = min(max(state.OffsetX, -maxX), maxX)
	state.OffsetY = min(max(state.OffsetY, -maxY), maxY)
}

// lightboxClose is the viewer's 28 corner round button at the window's top
// right (image-preview-dialog.tsx:151-163).
func lightboxClose(c *ui.Context, opts LightboxOptions, t *ui.Theme) {
	top := LightboxCloseInset + opts.TopInset
	close := ui.ButtonBase(c.Key("lightbox-close")).Label(msg(c, "common.close", nil)).
		Absolute().Top(top).Right(LightboxCloseInset).Size(LightboxButtonSize, LightboxButtonSize).
		Radius(LightboxButtonSize / 2).Center().
		BorderWidth(1).BorderColor(t.Border).Background(menuSurface(t)).
		Transition(DialogTransition())
	switch {
	case close.Pressed():
		close.Background(t.SurfacePressed)
	case close.Hovered():
		close.Background(hoverOnMenu(t))
	}
	close.Children(func() {
		ui.Icon(c, icons.Close).FontSize(14).TextColor(t.Text)
	})
	if close.Clicked() {
		opts.close()
	}
}

// lightboxArrows walk the open set, wrapping: a pair of 28 round buttons
// at the window's bottom corners (image-preview-dialog.tsx:164-190).
// designlint:allow raw-color: 黑 α 箭头底托效果层，非调色板 token；2026-12-23 确认
func lightboxArrows(c *ui.Context, opts LightboxOptions, t *ui.Theme) {
	arrow := func(key, label string, icon *ui.SVG, end bool, delta int) {
		button := ui.ButtonBase(c.Key(key)).Label(label).
			Size(LightboxButtonSize, LightboxButtonSize).
			Radius(LightboxButtonSize/2).Center().
			BorderWidth(1).BorderColor(t.Border).Background(t.Background).
			Shadow(0, 4, 6, 0, ui.RGBA(0, 0, 0, 0.1)).
			Transition(DialogTransition())
		if end {
			button.Absolute().Bottom(LightboxCloseInset).Right(LightboxCloseInset)
		} else {
			button.Absolute().Bottom(LightboxCloseInset).Left(LightboxCloseInset)
		}
		switch {
		case button.Pressed():
			button.Background(t.SurfacePressed)
		case button.Hovered():
			button.Background(t.SurfaceHover)
		}
		button.Children(func() {
			ui.Icon(c, icon).FontSize(14).TextColor(t.Text)
		})
		if button.Clicked() {
			opts.navigate(delta)
		}
	}
	arrow("lightbox-prev", msg(c, "attachment.lightbox.previous", nil), icons.ChevronLeft, false, -1)
	arrow("lightbox-next", msg(c, "attachment.lightbox.next", nil), icons.ChevronRight, true, 1)
}

// lightboxActions is the zoom strip at the window's top right: out, the
// current percentage that resets, and in (ImagePreviewActions.tsx:237).
// designlint:allow raw-color: 黑 α 操作条效果层，非调色板 token；2026-12-23 确认
func lightboxActions(c *ui.Context, state *LightboxState, t *ui.Theme, topInset float32) {
	top := LightboxActionsInsetY + topInset
	// The reference's bar pads 6 (p-1.5, ImagePreviewActions.tsx:237); the
	// 4/8 spacing scale is Artemis's own rule (DESIGN.md SPC-01), and 4
	// keeps the strip's height within a step of it.
	bar := ui.Row(c.Key("lightbox-actions")).Absolute().Top(top).Right(LightboxActionsRight).
		Gap(4).Padding(Space4).Radius(12).AlignItems(ui.Center).
		Background(menuSurface(t)).BorderWidth(1).BorderColor(t.Border).
		Shadow(0, 1, 2, 0, ui.RGBA(0, 0, 0, 0.05)).
		Transition(DialogTransition())
	bar.Children(func() {
		zoom := func(key, label string, icon *ui.SVG, factor float32) {
			button := ui.ButtonBase(c.Key(key)).Label(label).
				Size(LightboxButtonSize, LightboxButtonSize).Radius(6).Center()
			switch {
			case button.Pressed():
				button.Background(t.SurfacePressed)
			case button.Hovered():
				button.Background(hoverOnMenu(t))
			}
			button.Children(func() {
				ui.Icon(c, icon).FontSize(14).TextColor(t.Text)
			})
			if button.Clicked() {
				state.zoomBy(factor)
			}
		}
		zoom("lightbox-zoom-out", msg(c, "attachment.lightbox.zoomOut", nil),
			icons.ZoomOut, 1/lightboxScaleStep)
		// The percentage reads the zoom and resets it, as the reference's
		// percent button does.
		percentText := msg(c, "attachment.lightbox.percent",
			map[string]any{"percent": int(math.Round(float64(state.Scale * 100)))})
		percent := ui.ButtonBase(c.Key("lightbox-zoom-reset")).Label(percentText).
			MinWidth(40).Height(LightboxButtonSize).Radius(6).Center()
		percent.Children(func() {
			// Label names the button; the text child shows it.
			ui.Text(c, percentText).FontSize(12).TextColor(t.Text)
		})
		switch {
		case percent.Pressed():
			percent.Background(t.SurfacePressed)
		case percent.Hovered():
			percent.Background(hoverOnMenu(t))
		}
		if percent.Clicked() {
			state.setScale(1)
		}
		zoom("lightbox-zoom-in", msg(c, "attachment.lightbox.zoomIn", nil),
			icons.ZoomIn, lightboxScaleStep)
	})
}

// menuSurface is the popover color the reference's floating chrome sits on.
func menuSurface(t *ui.Theme) ui.Color {
	return sidebarMenuColor(t.Dark)
}

// hoverOnMenu is the menu-hover step on that surface, the one the
// composer's menus highlight rows with: the shared menu-hover token.
func hoverOnMenu(t *ui.Theme) ui.Color {
	return MenuHoverFill(t)
}
