package clientui

import (
	"time"

	"github.com/egoist/mygo/ui"
)

// Overlay motion measured from ZCode's Radix components and tw-animate-css
// classes: dialogs and popovers run 100ms (duration-100) with
// fade-in-0/zoom-in-95 and the same animated out; a bottom sheet's backdrop
// fades over 150ms and its panel slides over 200ms. None of those classes
// sets an ease utility, so tw-animate's default `ease`
// (cubic-bezier(.25,.1,.25,1)) applies (packages/ui/src/components/ui/*.tsx,
// components/mobile-ui/bottom-sheet.tsx).
// Transitions below set Shadows alone among the animated properties:
// MyGo treats all-false as "animate everything", and left unset the enter
// and exit transitions would also lag the panel's own layout and hover
// color changes, which ZCode's popover/dialog classes do not transition.
const (
	overlayDuration       = 100 * time.Millisecond
	sheetBackdropDuration = 150 * time.Millisecond
	sheetDuration         = 200 * time.Millisecond
)

// overlayEase is CSS's `ease`, the timing function tw-animate-css uses when
// a class sets no ease-* utility.
var overlayEase = ui.CubicBezier(0.25, 0.1, 0.25, 1)

// DialogTransition is a dialog panel's motion: fade-in-0 with zoom-in-95 in,
// fade-out-0 with zoom-out-95 out, over 100ms around its center (ZCode
// dialog.tsx and alert-dialog.tsx duration-100 data-open:zoom-in-95).
func DialogTransition() ui.ElementTransition {
	return ui.ElementTransition{
		Duration: overlayDuration,
		Ease:     overlayEase,
		Shadows:  true,
		Enter:    &ui.Motion{Scale: 0.95},
		Exit:     &ui.Motion{Scale: 0.95},
	}
}

// BackdropTransition is a dialog backdrop's fade: fade-in-0 and fade-out-0
// over 100ms (ZCode dialog.tsx overlay duration-100).
func BackdropTransition() ui.ElementTransition {
	return ui.ElementTransition{
		Duration: overlayDuration,
		Ease:     overlayEase,
		Shadows:  true,
		Enter:    &ui.Motion{},
		Exit:     &ui.Motion{},
	}
}

// SheetBackdropTransition is a bottom sheet backdrop's fade over 150ms
// (ZCode bottom-sheet.tsx overlay duration-150).
func SheetBackdropTransition() ui.ElementTransition {
	return ui.ElementTransition{
		Duration: sheetBackdropDuration,
		Ease:     overlayEase,
		Shadows:  true,
		Enter:    &ui.Motion{},
		Exit:     &ui.Motion{},
	}
}

// SheetTransition is a bottom sheet panel's slide: slide-in-from-bottom
// and slide-out-to-bottom over its own height, 200ms, with no fade (ZCode
// bottom-sheet.tsx content duration-200).
func SheetTransition() ui.ElementTransition {
	return ui.ElementTransition{
		Duration: sheetDuration,
		Ease:     overlayEase,
		Shadows:  true,
		Enter:    &ui.Motion{Opacity: 1, YPercent: 100},
		Exit:     &ui.Motion{Opacity: 1, YPercent: 100},
	}
}

// MenuTransition is the enter and exit of a popover, dropdown or menu panel
// opening below its trigger: fade-in-0, zoom-in-95 and an 8-DIP slide from
// the trigger side (ZCode popover/dropdown-menu/context-menu/select
// duration-100, data-[side=bottom]:slide-in-from-top-2), with Flip mirroring
// the slide when the layout opens the panel above or beside its trigger.
func MenuTransition() ui.ElementTransition {
	return ui.ElementTransition{
		Duration: overlayDuration,
		Ease:     overlayEase,
		Shadows:  true,
		Enter:    &ui.Motion{Scale: 0.95, Y: -8, Flip: true},
		Exit:     &ui.Motion{Scale: 0.95, Y: -8, Flip: true},
	}
}

// MenuAboveTransition is MenuTransition for a panel whose trigger sits below
// it, as the composer's pickers do: the 8-DIP slide comes from below
// (ZCode data-[side=top]:slide-in-from-bottom-2).
func MenuAboveTransition() ui.ElementTransition {
	return ui.ElementTransition{
		Duration: overlayDuration,
		Ease:     overlayEase,
		Shadows:  true,
		Enter:    &ui.Motion{Scale: 0.95, Y: 8, Flip: true},
		Exit:     &ui.Motion{Scale: 0.95, Y: 8, Flip: true},
	}
}

// SubmenuTransition is MenuTransition for a submenu opening to the right of
// its item: the slide comes from the item's side (ZCode
// data-[side=right]:slide-in-from-left-2).
func SubmenuTransition() ui.ElementTransition {
	return ui.ElementTransition{
		Duration: overlayDuration,
		Ease:     overlayEase,
		Shadows:  true,
		Enter:    &ui.Motion{Scale: 0.95, X: -8, Flip: true},
		Exit:     &ui.Motion{Scale: 0.95, X: -8, Flip: true},
	}
}

// HoverCardTransition is the turn navigator's hover preview card motion:
// ZCode hover-card.tsx duration-100 fade-in-0 zoom-in-95 with
// data-[side=right]:slide-in-from-left-2, the card riding right of its mark.
func HoverCardTransition() ui.ElementTransition {
	return ui.ElementTransition{
		Duration: overlayDuration,
		Ease:     overlayEase,
		Shadows:  true,
		Enter:    &ui.Motion{Scale: 0.95, X: -8, Flip: true},
		Exit:     &ui.Motion{Scale: 0.95, X: -8, Flip: true},
	}
}

// DropdownSideOffset is the gap in DIPs between a MenuBase or SelectBase
// dropdown panel and its trigger (ZCode dropdown-menu.tsx sideOffset = 2).
const DropdownSideOffset float32 = Space2

// DropdownPanelGap gives a MenuBase or SelectBase root popup panel the
// shared DropdownSideOffset trigger gap. MyGo's MenuBase and SelectBase both
// attach root panels with AnchorBottomStart on the trigger and AnchorTopStart
// on the panel and no offset of their own (unlike PopoverMenu's menuGap),
// which leaves the panel's border touching the trigger's border. Setting only
// a top margin puts the gap below the trigger and, because MyGo's AttachTo
// negates the margin offset when it flips a panel above its trigger, keeps the
// same gap above it too. Apply it only to root panels using those default
// anchors, and do not override the panel's Margin afterwards.
func DropdownPanelGap(panel ui.Element) {
	panel.MarginTop(DropdownSideOffset)
}

// AnimateMenuPanel adds the menu transition and the trigger-side transform
// origin to an attached panel in the window. The panel must be placed with
// AttachTo (MyGo's MenuBase, SelectBase and drawn menus all place theirs so).
func AnimateMenuPanel(panel ui.Element) ui.Element {
	return panel.AttachedOrigin().Transition(MenuTransition())
}

// AnimateMenuAbovePanel animates a panel that opens above its trigger, as
// the composer's command panels do.
func AnimateMenuAbovePanel(panel ui.Element) ui.Element {
	return panel.AttachedOrigin().Transition(MenuAboveTransition())
}

// AnimateSubmenuPanel animates a submenu flyout opening beside its item.
func AnimateSubmenuPanel(panel ui.Element) ui.Element {
	return panel.AttachedOrigin().Transition(SubmenuTransition())
}

// AnimateHoverCard animates a hover preview card beside its anchor.
func AnimateHoverCard(panel ui.Element) ui.Element {
	return panel.AttachedOrigin().Transition(HoverCardTransition())
}

// Modal shows build's dialog over the dimmed window while open is true,
// with ZCode's dialog motion: the backdrop fades and the panel fades and
// zooms from 95% over 100ms, in and out. Clicking the backdrop or pressing
// Escape reports dismissed (and never writes to caller memory), matching
// ui.Modal's look and dismissal.
//
// Both the backdrop and the panel are built inside ui.Overlay as siblings,
// never nested in the page tree or in each other: MyGo only treats a Modal()
// backdrop that sits directly under the overlay layer as modal (scoping Tab
// and window shortcuts, and pruning the page behind it from accessibility),
// and Enter/Exit transitions need siblings whose parent stays from frame to
// frame. The panel is attached to the backdrop for centering and anchored
// focus scope; the caller labels it and sets its outer Width before the pass
// ends and never keeps the Element across frames.
//
// open is passed by value (never dereferenced through a caller pointer), and
// backdrop-click or Escape dismissal is reported via dismissed so the caller
// applies it to its own state under its own lock or on the UI thread.
//
// Width contract: the panel carries 20 DIP of padding on each side and
// MaxWidth(w-40), and wraps build in a FillWidth column. The Width set on the
// returned panel is therefore the dialog's OUTER width, and build's content
// must fill or flex that content box (FillWidth, Grow), never declare a fixed
// width equal to the outer Width — a child that wide starts at the content
// edge and paints past the card's right border. Leave the panel unclipped so
// such an overflow stays visible and audit's containment rules catch it.
//
// designlint:allow raw-color: 黑 α modal scrim 效果层，非调色板 token；2026-12-23 确认
func Modal(c *ui.Context, key string, open bool, build func()) (panel ui.Element, dismissed bool) {
	if !open {
		return ui.Element{}, false
	}
	t := c.Theme()
	w, h := c.Size()
	ui.Overlay(c, func() {
		back := ui.Box(c.Key(key + "-backdrop")).Absolute().Left(0).Top(0).Right(0).Bottom(0).
			Background(ui.RGBA(0, 0, 0, 0.4)).Modal().Transition(BackdropTransition())
		dismissed = back.Clicked() || back.OverlayShortcut(0, ui.KeyEscape)
		panel = ui.Column(c.Key(key+"-panel")).Role(ui.RoleDialog).
			Padding(t.Space(5)).Radius(t.Space(2.5)).
			Background(t.Background).MaxWidth(w-t.Space(10)).MaxHeight(h-t.Space(10)).
			Shadow(0, 10, 30, 0, ui.RGBA(0, 0, 0, 0.3)).
			Transition(DialogTransition())
		// Clicks in the panel stay in it.
		panel.Clicked()
		panel.Children(func() {
			// One wrapper between the panel and build's children: MyGo's exit
			// copy crashes when a Scroll is a direct child of the exiting element.
			ui.Column(c).FillWidth().Gap(t.Space(3)).Children(build)
		})
		panel.AttachTo(back, ui.AnchorCenter, ui.AnchorCenter)
	})
	return panel, dismissed
}
