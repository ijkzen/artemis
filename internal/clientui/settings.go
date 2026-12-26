package clientui

import (
	"github.com/ijkzen/artemis/internal/clientui/icons"

	"github.com/egoist/mygo/ui"
)

// The settings page's shared widgets, measured against the ZCode settings
// page (packages/ui/src/SettingsPage.tsx and settings/SettingsPageParts.tsx).
// The frame, the nav, the cards and the rows all read these numbers; the
// traceability table that pins every value lives beside the review shots.

// The settings page's measured metrics (the ZCode class is in the comment).
const (
	// SettingsSectionBarHeight is the panel's top band: a 48-DIP drag strip
	// that carries a breadcrumb on second-level pages (h-12,
	// SettingsPage.tsx:1779).
	SettingsSectionBarHeight float32 = 48
	// SettingsContentMaxWidth caps the reading column (max-w-4xl,
	// SettingsPageParts.tsx:22).
	SettingsContentMaxWidth float32 = 896
	// SettingsContentInsetX is the reading column's horizontal padding
	// (px-4) and SettingsContentInsetY its bottom one (pb-8); the reference
	// widens both past 1024px windows, a breakpoint MyGo doesn't have.
	SettingsContentInsetX float32 = 16
	SettingsContentInsetY float32 = 32
	// SettingsBlockGap spaces the page's blocks (space-y-8) and
	// SettingsTitleToIntro the title from its intro line (mt-2).
	SettingsBlockGap     float32 = 32
	SettingsTitleToIntro float32 = 8
	// SettingsTitleSize is the page title (text-ui-settings-title: the
	// 14px base plus 10; styles.css:263).
	SettingsTitleSize float32 = 24
	// SettingsIntroSize is the intro's and rows' 14px text (text-ui-base).
	SettingsIntroSize float32 = 14
	// SettingsPanelRadius frames the right pane (rounded-xl,
	// SettingsPage.tsx:1755) and SettingsPanelInset is the pr-1 pb-1 the
	// section leaves around it.
	SettingsPanelRadius float32 = 12
	SettingsPanelInset  float32 = 4
	// SettingsCardRadius rounds a card (rounded-xl,
	// SettingsPageParts.tsx:174), SettingsCardGap stacks the cards
	// (space-y-4, settingsPageHelpers.tsx:352).
	SettingsCardRadius float32 = 12
	SettingsCardGap    float32 = 16
	// SettingsRowInsetX/Y pad a row (px-4 py-3), SettingsRowGap splits its
	// text and control columns (gap-4), and SettingsRowControlWidth fixes
	// the control column; a wide control passes SettingsRowControlWide
	// (grid-cols-[minmax(0,1fr)_192px], SettingsPageParts.tsx:145).
	SettingsRowInsetX       float32 = 16
	SettingsRowInsetY       float32 = 12
	SettingsRowGap          float32 = 16
	SettingsRowControlWidth float32 = 192
	SettingsRowControlWide  float32 = 280
	// SettingsLabelToDescription is the label-to-description gap (mt-1) and
	// SettingsRowDetailGap the row's detail block (mt-3).
	SettingsLabelToDescription float32 = 4
	SettingsRowDetailGap       float32 = 12
	// SettingsSelectWidth is the settings select's width (w-[260px]) and
	// SettingsSelectRadius its corner (rounded-lg, select.tsx:34).
	SettingsSelectWidth  float32 = 260
	SettingsSelectRadius float32 = 8
	// The nav's metrics: items are 32 high with a 10-DIP inline inset and
	// 8 to their icon (h-8 px-2.5 gap-2, SettingsPage.tsx:293); group
	// titles take the same inline inset with 4 to the first row (px-2.5
	// pb-1, :1666), groups sit 16 apart (space-y-4, :1646), and the
	// group's rows 4 (space-y-1, :1659). The back and search rows leave
	// 16 to what follows (pb-3 plus the button's m-1, :1572,1619).
	SettingsNavItemHeight  float32 = 32
	SettingsNavItemInsetX  float32 = 10
	SettingsNavItemGap     float32 = 8
	SettingsNavGroupGap    float32 = 16
	SettingsNavRowGap      float32 = 4
	SettingsNavTitleInsetX float32 = 10
	SettingsNavTitleBottom float32 = 4
	SettingsNavRowToRow    float32 = 16
	// SettingsSearchDialogWidth caps the search dialog (max-w-xl,
	// settings-search/SettingsSearch.tsx:132).
	SettingsSearchDialogWidth float32 = 576
)

// SettingsTitle is the page's 24px semibold title (text-ui-settings-title,
// SettingsPage.tsx:1817).
func SettingsTitle(c *ui.Context, title string) ui.Element {
	return ui.Text(c, title).Bold().FontSize(SettingsTitleSize).
		Role(ui.RoleHeading).Level(2)
}

// SettingsIntro is the muted line under a page title (mt-2
// text-ui-base text-foreground-subtle, SettingsPage.tsx:1838).
func SettingsIntro(c *ui.Context, text string) ui.Element {
	return ui.Text(c, text).FontSize(SettingsIntroSize).
		TextColor(c.Theme().TextMuted).LineHeight(24.0 / 14.0)
}

// SettingsCard wraps one setting group: the reference's SettingsGroupCard, a
// 12px-cornered bordered box on the card surface
// (SettingsPageParts.tsx:172-177). The fill is the opaque input surface, per
// ui-fidelity's rule for every element with a face of its own. The optional
// highlight flashes the card: the search jump's two-second marker.
func SettingsCard(c *ui.Context, build func(), highlight ...bool) ui.Element {
	t := c.Theme()
	card := ui.Column(c).FillWidth().Radius(SettingsCardRadius).
		BorderWidth(1).BorderColor(t.Border).Background(InputSurface(t))
	if len(highlight) > 0 && highlight[0] {
		card.Background(t.SurfacePressed)
	}
	card.Children(build)
	return card
}

// SettingsRowOptions adjusts one row. Description may be empty; Detail, when
// set, draws under the row's grid (mt-3); ControlWidth overrides the default
// 192-DIP column; TopDivider draws the hairline above all but a card's first
// row; Highlight flashes the row, the search jump's two-second marker.
type SettingsRowOptions struct {
	Description  string
	Detail       func()
	ControlWidth float32
	TopDivider   bool
	Highlight    bool
	Control      func()
}

// SettingsRow is one setting: the label and its description on the left, the
// control right-aligned in a fixed column (SettingsRow, lines 110-170). The
// row pads itself; the divider spans the card's full width above all but the
// first row, so the wrapper owns it and the padding stays inside.
func SettingsRow(c *ui.Context, label string, o SettingsRowOptions) ui.Element {
	t := c.Theme()
	width := o.ControlWidth
	if width == 0 {
		width = SettingsRowControlWidth
	}
	row := ui.Column(c).FillWidth()
	row.Children(func() {
		if o.TopDivider {
			ui.Box(c).Height(Hairline).FillWidth().Background(t.Border)
		}
		inner := ui.Column(c).FillWidth().Padding(SettingsRowInsetY, SettingsRowInsetX)
		if o.Highlight {
			inner.Background(t.SurfacePressed)
		}
		inner.Children(func() {
			grid := ui.Row(c).FillWidth().Gap(SettingsRowGap).AlignItems(ui.Center)
			grid.Children(func() {
				text := ui.Column(c).Grow(1).Gap(SettingsLabelToDescription)
				text.Children(func() {
					ui.Text(c, label).Bold().FontSize(SettingsIntroSize)
					if o.Description != "" {
						ui.Text(c, o.Description).FontSize(SettingsIntroSize).
							TextColor(t.TextMuted).LineHeight(24.0 / 14.0)
					}
				})
				controls := ui.Row(c).Width(width).Gap(Space8).Justify(ui.End).AlignItems(ui.Center)
				controls.Children(o.Control)
			})
			if o.Detail != nil {
				detail := ui.Column(c).FillWidth().Margin(SettingsRowDetailGap, 0, 0, 0)
				detail.Children(o.Detail)
			}
		})
	})
	return row
}

// SettingsNavGroup renders a nav group's muted title over its rows: px-2.5
// pb-1 text-ui-sm font-medium text-remote-foreground-muted
// (SettingsPage.tsx:1664-1667); the rows follow four DIPs down.
func SettingsNavGroup(c *ui.Context, title string, build func()) ui.Element {
	group := ui.Column(c).FillWidth().Gap(SettingsNavRowGap)
	group.Children(func() {
		ui.Text(c, title).Bold().FontSize(12).
			Padding(0, SettingsNavTitleInsetX, SettingsNavTitleBottom, SettingsNavTitleInsetX)
		build()
	})
	return group
}

// SettingsNavItem is one nav row: 32 high, 12px corners, a 16-DIP icon in
// the foreground and 14px text that idles muted and lights on hover or
// selection (SettingsSidebarButton, SettingsPage.tsx:272-310). No bar marks
// the selection — only the fill and the text color.
func SettingsNavItem(c *ui.Context, key, label string, selected bool, icon *ui.SVG) ui.Element {
	t := c.Theme()
	row := ui.ButtonBase(c.Key(key)).Justify(ui.Start).AlignItems(ui.Center).
		Gap(SettingsNavItemGap).Radius(SettingsCardRadius).FillWidth().
		Height(SettingsNavItemHeight).Padding(0, SettingsNavItemInsetX).
		Role(ui.RoleTab).Label(label)
	if selected {
		row.Background(t.SurfaceHover)
	} else if row.Hovered() {
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		textColor := t.TextMuted
		if selected || row.Hovered() {
			textColor = t.Text
		}
		if icon != nil {
			ui.Icon(c, icon).FontSize(16).TextColor(t.Text)
		}
		ui.Text(c, label).FontSize(SettingsIntroSize).TextColor(textColor).Grow(1).SingleLine()
	})
	return row
}

// SettingsBackRow is the nav's leading back row: a quiet, surface-filled
// button with the 16-DIP arrow (SettingsPage.tsx:1581-1614).
func SettingsBackRow(c *ui.Context, key, label string) ui.Element {
	t := c.Theme()
	row := ui.ButtonBase(c.Key(key)).Justify(ui.Start).AlignItems(ui.Center).
		Gap(SettingsNavItemGap).Radius(SettingsCardRadius).FillWidth().
		Height(SettingsNavItemHeight).Padding(0, SettingsNavItemInsetX-4).
		Role(ui.RoleButton).Label(label).Background(t.Surface)
	if row.Hovered() {
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		ui.Icon(c, icons.ArrowLeft).FontSize(16).TextColor(t.TextMuted)
		ui.Text(c, label).FontSize(SettingsIntroSize).TextColor(t.TextMuted).Grow(1).SingleLine()
	})
	return row
}

// SettingsSearchEntry is the nav's search entry: an outlined 32-high box with
// the 16-DIP magnifier and a subtle label (settings-search/SettingsSearch.tsx:
// 118-131).
func SettingsSearchEntry(c *ui.Context, key, label string) ui.Element {
	t := c.Theme()
	row := ui.ButtonBase(c.Key(key)).Justify(ui.Start).AlignItems(ui.Center).
		Gap(SettingsNavItemGap).Radius(SettingsCardRadius).FillWidth().
		Height(SettingsNavItemHeight).Padding(0, SettingsNavItemInsetX-4).
		BorderWidth(1).BorderColor(t.Border).Role(ui.RoleButton).Label(label)
	if row.Hovered() {
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		ui.Icon(c, icons.Search).FontSize(16).TextColor(t.TextMuted)
		ui.Text(c, label).FontSize(SettingsIntroSize).TextColor(t.TextMuted).Grow(1).SingleLine()
	})
	return row
}

// SettingsSelectItem is one choice of a settings select.
type SettingsSelectItem struct {
	Value string
	Label string
	Icon  *ui.SVG
}

// SettingsSelectOptions describes one settings select. Density selects
// compact desktop (zero value) or touch metrics.
type SettingsSelectOptions struct {
	Key     string
	Open    *bool
	Width   float32
	Value   string
	Items   []SettingsSelectItem
	OnPick  func(string)
	Density Density
	// TriggerLabel overrides only the trigger's accessible name when a
	// screen shows two selects with the same current value.
	TriggerLabel string
}

// SettingsSelect renders the shared settings select: a 32-high trigger with
// 8px corners, the value at 14px and a 14-DIP chevron (SelectTrigger size lg,
// select.tsx:34), and a panel of 32-high rows with the chosen one checked.
// It returns whether the choice changed.
func SettingsSelect(c *ui.Context, key string, open *bool, width float32, value string,
	items []SettingsSelectItem, onPick func(string)) bool {
	return settingsSelect(c, SettingsSelectOptions{
		Key: key, Open: open, Width: width, Value: value, Items: items, OnPick: onPick,
	})
}

// SettingsSelectLabeled is SettingsSelect with its full options, for a
// compact trigger whose accessible name differs from its value — a setting
// whose name should travel with the choice a screen reader announces.
func SettingsSelectLabeled(c *ui.Context, o SettingsSelectOptions) bool {
	return settingsSelect(c, o)
}

// SettingsSelectTouch is the touch select: a 44-DIP trigger at 16px text
// over 44-DIP popup rows, the same anatomy as the desktop's with the touch
// metrics (A11Y-03).
func SettingsSelectTouch(c *ui.Context, o SettingsSelectOptions) bool {
	o.Density = DensityComfortable
	return settingsSelect(c, o)
}

func settingsSelect(c *ui.Context, o SettingsSelectOptions) bool {
	t := c.Theme()
	key, open, width, value, items, onPick := o.Key, o.Open, o.Width, o.Value, o.Items, o.OnPick
	comfortable := o.Density == DensityComfortable
	scale := textScale(c)
	triggerHeight, itemHeight, textSize := ControlHeight, ControlHeight, SettingsIntroSize
	if comfortable {
		triggerHeight, itemHeight, textSize = 44, 44, 16*scale
	}
	labelOf := func(item SettingsSelectItem) string {
		if item.Label != "" {
			return item.Label
		}
		return item.Value
	}
	label := value
	for _, item := range items {
		if item.Value == value {
			label = labelOf(item)
			break
		}
	}
	menu := ui.MenuBase(c.Key(key), open)
	trigger := menu.Trigger
	if width > 0 {
		trigger.Width(width)
	} else {
		trigger.FillWidth()
	}
	trigger.Height(triggerHeight).Radius(SettingsSelectRadius).
		Padding(0, Space8, 0, Space12).
		BorderWidth(1).BorderColor(t.Border).Background(InputSurface(t)).
		AlignItems(ui.Center).Justify(ui.Start)
	switch {
	case trigger.Pressed():
		trigger.Background(t.SurfacePressed)
	case trigger.Hovered():
		trigger.Background(t.SurfaceHover)
	}
	triggerName := label
	if o.TriggerLabel != "" {
		triggerName = o.TriggerLabel
	}
	trigger.Label(triggerName)
	trigger.Children(func() {
		ui.Text(c, label).FontSize(textSize).Grow(1).SingleLine()
		ui.Icon(c, icons.ChevronDown).FontSize(14).TextColor(t.TextMuted)
	})
	changed := false
	menu.Popup(func(panel ui.Element) {
		MenuPanel(t, panel)
		DropdownPanelGap(panel)
		panel.Padding(Space4)
		if width > 0 {
			panel.Width(width)
		}
		for _, item := range items {
			item := item
			entry := menu.Item().Height(itemHeight).Padding(0, Space8).
				Radius(6).Gap(Space8).AlignItems(ui.Center).
				Label(labelOf(item))
			text := t.Text
			if entry.Highlighted() {
				entry.Background(MenuHoverFill(t))
			}
			entry.Children(func() {
				if item.Icon != nil {
					ui.Icon(c, item.Icon).FontSize(16).TextColor(text)
				}
				ui.Text(c, labelOf(item)).FontSize(textSize).Grow(1).SingleLine().TextColor(text)
				if item.Value == value {
					ui.Icon(c, icons.Check).FontSize(16).TextColor(t.TextMuted)
				}
			})
			if entry.Clicked() {
				changed = item.Value != value
				if changed && onPick != nil {
					onPick(item.Value)
				}
			}
		}
	})
	return changed
}

// SettingsBreadcrumb renders the panel bar's crumbs: the label at 14px, the
// separator at 14 in the subtlest color; the last crumb reads as the
// current page and earlier ones as its muted parents, clickable when they
// carry a press (SettingsHeaderBreadcrumb.tsx:95-145).
type SettingsCrumb struct {
	Label   string
	OnPress func()
}

func SettingsBreadcrumb(c *ui.Context, crumbs []SettingsCrumb) {
	t := c.Theme()
	ui.Row(c).FillWidth().AlignItems(ui.Center).
		Padding(0, 10).Children(func() {
		for i, crumb := range crumbs {
			crumb, last := crumb, i == len(crumbs)-1
			if i > 0 {
				ui.Icon(c, icons.ChevronRight).FontSize(14).TextColor(TextSubtlest(t))
			}
			if crumb.OnPress == nil {
				color := t.TextMuted
				if last {
					color = t.Text
				}
				ui.Text(c, crumb.Label).FontSize(SettingsIntroSize).TextColor(color).SingleLine()
				continue
			}
			button := ui.ButtonBase(c.Key("crumb-"+crumb.Label)).Justify(ui.Start).
				AlignItems(ui.Center).Height(28).Radius(6).Padding(0, Space8)
			if button.Hovered() {
				button.Background(t.SurfaceHover)
			}
			button.Children(func() {
				text := t.TextMuted
				if button.Hovered() || last {
					text = t.Text
				}
				ui.Text(c, crumb.Label).FontSize(SettingsIntroSize).TextColor(text).SingleLine()
			})
			if button.Clicked() && crumb.OnPress != nil {
				crumb.OnPress()
			}
		}
	})
}

// SettingsListCard wraps a resource list: the 12px-cornered surface the
// reference's SettingsResourceGroup draws (rounded-xl bg-surface,
// SettingsResourceGroup.tsx:39). Rows divider themselves through
// SettingsListRow.
func SettingsListCard(c *ui.Context, build func()) ui.Element {
	card := ui.Column(c).FillWidth().Radius(SettingsCardRadius).Background(c.Theme().Surface)
	card.Children(build)
	return card
}

// SettingsListRowOptions adjusts a list row.
type SettingsListRowOptions struct {
	TopDivider bool
}

// SettingsListRow is one row of a SettingsListCard: px-4 py-3 with a
// half-strength hairline above all but the first row
// (SettingsResourceGroup.tsx:42). The wrapper owns the divider so it spans
// the card's full width.
func SettingsListRow(c *ui.Context, o SettingsListRowOptions, build func()) ui.Element {
	t := c.Theme()
	row := ui.Column(c).FillWidth()
	row.Children(func() {
		if o.TopDivider {
			ui.Box(c).Height(Hairline).FillWidth().Background(t.Border.Alpha(0.5))
		}
		inner := ui.Column(c).FillWidth().Padding(SettingsRowInsetY, SettingsRowInsetX)
		inner.Children(build)
	})
	return row
}

// SettingsListHoverRow pads the hover fill inside a SettingsListRow's 12/16
// row padding so the fill never touches text or dividers. The negative
// margins cancel the padding in the flow, keeping every child's position and
// the row pitch unchanged and leaving Space8 (8 DIP) between the fill and the
// card's side edges and dividers on every side (16-8 and 12-4).
const (
	SettingsListHoverPadY float32 = 4
	SettingsListHoverPadX float32 = 8
)

// SettingsListHoverRow renders one SettingsListRow's content inside a single
// row-wide rounded hover surface inset 8 DIP from the card's side edges and
// dividers, with 8 DIP horizontal and 4 DIP vertical breathing room between
// the fill and the content. Hovering any cell of the row (icon, text or
// trailing controls) lights the one surface; build reports whether the row's
// main button is pressed, which paints SurfacePressed instead. AlignSelf
// (Stretch) rather than FillWidth lets the negative side margins widen the
// fill symmetrically (MyGo's percentage FillWidth ignores margins).
func SettingsListHoverRow(c *ui.Context, interactive bool, build func() (pressed bool)) ui.Element {
	t := c.Theme()
	row := ui.Row(c).AlignSelf(ui.Stretch).AlignItems(ui.Center).Gap(Space12).
		Padding(SettingsListHoverPadY, SettingsListHoverPadX).
		Margin(-SettingsListHoverPadY, -SettingsListHoverPadX).
		Radius(Space8)
	pressed := false
	row.Children(func() { pressed = build() })
	switch {
	case interactive && pressed:
		row.Background(t.SurfacePressed)
	case interactive && row.Hovered():
		row.Background(t.SurfaceHover)
	}
	return row
}
