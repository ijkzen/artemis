package clientui

import (
	"sort"
	"strings"
	"unicode"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The side pane's tab overview popover, measured from ZCode's
// SidePaneTabOverview.tsx, command.tsx, input-group.tsx and popover.tsx.

// PaneOverviewItem is one row in the tab overview's open or recently
// closed lists.
type PaneOverviewItem struct {
	// Key identifies the tab (or its kind) to the callbacks.
	Key string
	// Icon is the row's 16-DIP type icon inside its 20-DIP slot.
	Icon *ui.SVG
	// Title is the row's label and search text.
	Title string
	// Hint is extra search text such as a path (reference's search hint).
	Hint string
	// TypeLabel is extra search text for the tab's kind label.
	TypeLabel string
	// TimeLabel is the preformatted relative time (opened or closed).
	TimeLabel string
	// Active marks the currently selected open tab (open rows only).
	Active bool
}

// PaneOverviewOptions carries the overview popover's binding and lists.
type PaneOverviewOptions struct {
	// Open is the popover's open state. MyGo's PopoverBase writes false on
	// an outside press or Escape.
	Open *bool
	// Query is the search input's text binding.
	Query *string
	// FocusQuery asks the next build to focus the search input (set when
	// the trigger opens the popover, cleared once applied).
	FocusQuery *bool
	// Tabs are the currently open tabs in strip order.
	Tabs []PaneOverviewItem
	// RecentClosed are the restorable recently closed tabs, newest first.
	RecentClosed []PaneOverviewItem
	// OnActivate selects an open tab from its row.
	OnActivate func(key string)
	// OnClose closes an open tab from its row's close button without
	// dismissing the popover (SidePaneTabOverview.tsx:218-222).
	OnClose func(key string)
	// OnReopen restores a recently closed tab from its row.
	OnReopen func(key string)
}

// buildPaneOverview renders the 28-DIP overview trigger and its PopoverBase
// panel. The caller places it inside the 40-DIP left slot.
func buildPaneOverview(c *ui.Context, o *PaneOverviewOptions, touch bool) {
	t := c.Theme()
	// Callers that pass an Overview always get the left slot; a nil Open
	// pointer falls back to a local closed binding for the frame.
	localOpen := false
	openPtr := o.Open
	if openPtr == nil {
		openPtr = &localOpen
	}
	bound := *o
	bound.Open = openPtr
	o = &bound

	open := *openPtr
	if !open && o.Query != nil && *o.Query != "" {
		// SidePaneTabOverview.tsx:127-130: a closed popover resets its query.
		*o.Query = ""
	}

	label := msg(c, "sidepane.overview", nil)
	actionW := PaneActionSize
	idleBg := ui.Color{}
	if touch {
		actionW = PaneTouchTarget
	}
	if open {
		idleBg = HoverFill(t)
	}
	btn := paneIconAction(c, "pane-overview", label, icons.ChevronsDown, actionW,
		idleBg, HoverFill(t), t.Text)
	Tooltip(c, btn, label)
	if btn.Clicked() {
		*openPtr = !*openPtr
		// On touch, do not auto-summon the OS soft keyboard over the
		// popover: Android focus transfer to IME dismisses a PopoverBase
		// on open. The user can tap the search field once the list shows.
		if *openPtr && o.FocusQuery != nil && !touch {
			*o.FocusQuery = true
		}
	}

	openBefore := *openPtr
	ui.PopoverBase(c, btn, openPtr, func(panel ui.Element) {
		// PopoverContent: w-72 rounded-xl bg-menu p-0 gap-0 border border-border,
		// sideOffset=4, align="start" (SidePaneTabOverview.tsx:155-156).
		MenuPanel(t, panel)
		panel.Width(PaneOverviewPanelWidth).MarginTop(PaneOverviewSideOffset).
			Padding(0).Gap(0).Radius(PaneOverviewRadius).
			Background(sidebarMenuColor(t.Dark)).BorderWidth(Hairline).BorderColor(t.Border).Clip()
		panel.Children(func() {
			ui.Column(c.Key("pane-overview-body")).FillWidth().Gap(0).Children(func() {
				buildOverviewSearch(c, o)
				buildOverviewList(c, o, touch)
			})
		})
	})
	if openBefore && !*openPtr && o.Query != nil {
		*o.Query = ""
	}
}

// buildOverviewSearch renders CommandInput: a p-1 wrapper with a bottom
// hairline (outer height 41 including the line), a 32-tall borderless input
// group with its leading search icon addon (pl-2) and input pl-1.5 pr-3.
func buildOverviewSearch(c *ui.Context, o *PaneOverviewOptions) {
	t := c.Theme()
	search := ui.Row(c.Key("pane-overview-search")).FillWidth().
		Height(PaneOverviewSearchHeight).Shrink(0).Padding(Space4).
		BorderWidth(0, 0, Hairline, 0).BorderColor(t.Border).
		AlignItems(ui.Center).Clip()
	placeholder := msg(c, "sidepane.searchTabs", nil)
	var in ui.Element
	search.Children(func() {
		slot := ui.Row(c.Key("pane-overview-search-icon")).Width(PaneOverviewSearchIconSlot).
			Height(PaneOverviewRowHeight).Shrink(0).PaddingLeft(Space8).AlignItems(ui.Center)
		slot.Children(func() {
			ui.Icon(c, icons.Search).FontSize(PaneIconSize).TextColor(TextSubtlest(t)).Shrink(0)
		})
		if o.Query != nil {
			in = ui.TextInputBase(c.Key("pane-overview-query"), o.Query).
				Grow(1).MinWidth(0).Shrink(1).Height(PaneOverviewRowHeight).
				Padding(0, PaneOverviewInputInsetRight, 0, PaneOverviewInputInsetLeft).
				FontSize(PaneTabFontSize * textScale(c)).TextColor(t.Text).
				Placeholder(placeholder).PlaceholderColor(TextSubtlest(t)).
				Label(placeholder).
				OnTextKey(func(k ui.TextKey) bool {
					if k.Key != ui.KeyEscape {
						return false
					}
					// Escape closes the overview and resets its query even
					// while the text field holds keyboard focus.
					if o.Open != nil {
						*o.Open = false
					}
					if o.Query != nil {
						*o.Query = ""
					}
					return true
				})
		}
	})
	// TextInputBase is always built while o.Query is non-nil: focus follows
	// the reference's first-focusable auto-focus and the addon's
	// click-to-focus (input-group.tsx:55-60).
	if o.FocusQuery != nil && *o.FocusQuery {
		if o.Query != nil {
			in.Focus()
		}
		*o.FocusQuery = false
	}
	if search.Clicked() && o.Query != nil {
		in.Focus()
	}
}

// buildOverviewList renders CommandList with its branch matrix:
// empty-results group (heading "Open tabs", no border) when both filtered
// lists are empty; open group and recent-closed group independently when
// their filtered lists are non-empty, with bottom hairlines on every group
// except the last rendered one.
func buildOverviewList(c *ui.Context, o *PaneOverviewOptions, touch bool) {
	query := ""
	if o.Query != nil {
		query = *o.Query
	}
	openItems := filterPaneOverviewItems(o.Tabs, query)
	recentItems := filterPaneOverviewItems(o.RecentClosed, query)
	t := c.Theme()
	scale := textScale(c)

	ui.Scroll(c.Key("pane-overview-list")).FillWidth().
		MaxHeight(PaneOverviewListMaxHeight).Scrollbars(false).Children(func() {
		ui.Column(c.Key("pane-overview-list-column")).FillWidth().Gap(0).Children(func() {
			switch {
			case len(openItems) == 0 && len(recentItems) == 0:
				overviewGroup(c, "pane-overview-empty-group", msg(c, "sidepane.openTabs", nil), false, func() {
					ui.Row(c.Key("pane-overview-empty")).FillWidth().
						Padding(PaneOverviewEmptyInsetY, PaneOverviewEmptyInsetX).
						Justify(ui.Center).Children(func() {
						ui.Text(c, msg(c, "sidepane.noTabsFound", nil)).
							FontSize(PaneTabFontSize * scale).TextColor(t.TextMuted).TextAlign(ui.Center)
					})
				})
			default:
				if len(openItems) > 0 {
					last := len(recentItems) == 0
					overviewGroup(c, "pane-overview-open-group", msg(c, "sidepane.openTabs", nil), !last, func() {
						for i, item := range openItems {
							overviewRow(c, "pane-overview-open-"+item.Key, item, true, i == len(openItems)-1, o, touch)
						}
					})
				}
				if len(recentItems) > 0 {
					overviewGroup(c, "pane-overview-recent-group", msg(c, "sidepane.recentlyClosedTabs", nil), false, func() {
						for i, item := range recentItems {
							overviewRow(c, "pane-overview-recent-"+item.Key, item, false, i == len(recentItems)-1, o, touch)
						}
					})
				}
			}
		})
	})
}

// overviewGroup renders a CommandGroup: p-1 with a bottom hairline unless
// it is the last group, and the py-2 px-2 medium heading (py-2 inside px-2).
func overviewGroup(c *ui.Context, key, heading string, bottomBorder bool, body func()) {
	t := c.Theme()
	g := ui.Column(c.Key(key)).FillWidth().Padding(PaneOverviewGroupInset).Gap(0)
	if bottomBorder {
		g.BorderWidth(0, 0, Hairline, 0).BorderColor(t.Border)
	}
	g.Children(func() {
		ui.Row(c).FillWidth().
			Padding(PaneOverviewHeadingInsetY, PaneOverviewHeadingInsetX).
			AlignItems(ui.Center).Children(func() {
			ui.Text(c, heading).FontSize(PaneTabFontSize * textScale(c)).
				FontWeight(500).TextColor(t.TextMuted)
		})
		body()
	})
}

// overviewRow renders one CommandItem as overridden by
// SidePaneTabOverview: min-h-8, py-1.5 px-2 (effective 32 height with 20-DIP
// content), gap-2, mb-0.5 except the last row, rounded-lg. Open rows carry
// a close button; recent-closed rows do not.
func overviewRow(c *ui.Context, key string, item PaneOverviewItem, isOpen, last bool, o *PaneOverviewOptions, touch bool) {
	t := c.Theme()
	scale := textScale(c)
	mb := PaneOverviewItemMarginBottom
	if last {
		mb = 0
	}
	rowMinH := PaneOverviewRowHeight
	closeSide := PaneCloseSize
	if touch {
		rowMinH = PaneTouchTarget
		closeSide = PaneTouchTarget
	}
	row := ui.ButtonBase(c.Key(key)).FillWidth().MinHeight(rowMinH).
		MarginBottom(mb).Radius(8).Padding(PaneOverviewRowInsetY, PaneOverviewRowInsetX).
		Gap(PaneOverviewItemGap).Justify(ui.Start).AlignItems(ui.Center).Label(item.Title)
	if isOpen && item.Active {
		// isActive && "bg-selected data-selected:bg-selected".
		row.Background(paneSelectedFill(t))
	} else if row.Pressed() || row.Hovered() {
		row.Background(menuHoverFill(t))
	}

	closedHere := false
	row.Children(func() {
		if item.Icon != nil {
			ui.Box(c).Size(PaneOverviewItemIconSlot, PaneOverviewItemIconSlot).Shrink(0).Center().Children(func() {
				ui.Icon(c, item.Icon).FontSize(PaneIconSize).TextColor(t.TextMuted)
			})
		}
		ui.Text(c, item.Title).Grow(1).Shrink(1).Basis(0).MinWidth(0).
			FontSize(PaneTabFontSize * scale).FontWeight(500).TextColor(t.Text).SingleLine()
		if item.TimeLabel != "" {
			ui.Text(c, item.TimeLabel).Shrink(0).MarginRight(PaneOverviewTimeInsetRight).
				FontSize(PaneTabFontSize * scale).TextColor(t.TextMuted)
		}
		if isOpen && o.OnClose != nil {
			closeLabel := msg(c, "sidepane.closeTab", map[string]any{"title": item.Title})
			close := ui.ButtonBase(c.Key(key+"-close")).Size(closeSide, closeSide).
				Shrink(0).Radius(Space4).Center().Label(closeLabel)
			if close.Hovered() || close.Pressed() {
				close.Opacity(1).Background(HoverFill(t))
			} else {
				close.Opacity(0.7)
			}
			close.Children(func() {
				ui.Icon(c, icons.Close).FontSize(12 * scale).TextColor(t.Text)
			})
			if close.Clicked() {
				closedHere = true
				o.OnClose(item.Key)
			}
		}
	})
	if row.Clicked() && !closedHere {
		if isOpen {
			if o.OnActivate != nil {
				o.OnActivate(item.Key)
			}
		} else if o.OnReopen != nil {
			o.OnReopen(item.Key)
		}
		if o.Open != nil {
			*o.Open = false
		}
		if o.Query != nil {
			*o.Query = ""
		}
	}
}

// filterPaneOverviewItems ports sidePaneTabSearch.ts: multi-token AND over
// title/hint/typeLabel, scored prefix 120, word-prefix 90, title substring
// 70, hint 40, type 20, other-field 1, sorted stably by descending score.
func filterPaneOverviewItems(items []PaneOverviewItem, query string) []PaneOverviewItem {
	parts := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	if len(parts) == 0 {
		return items
	}
	type scored struct {
		item  PaneOverviewItem
		index int
		score int
	}
	scoredItems := make([]scored, 0, len(items))
	for i, item := range items {
		title := strings.ToLower(strings.TrimSpace(item.Title))
		hint := strings.ToLower(strings.TrimSpace(item.Hint))
		typeLabel := strings.ToLower(strings.TrimSpace(item.TypeLabel))
		all := title + " " + hint + " " + typeLabel
		matches := true
		score := 0
		for _, part := range parts {
			if !strings.Contains(all, part) {
				matches = false
				break
			}
			switch {
			case strings.HasPrefix(title, part):
				score += 120
			case paneSearchWordPrefix(title, part):
				score += 90
			case strings.Contains(title, part):
				score += 70
			case strings.Contains(hint, part):
				score += 40
			case strings.Contains(typeLabel, part):
				score += 20
			default:
				score += 1
			}
		}
		if matches && score > 0 {
			scoredItems = append(scoredItems, scored{item: item, index: i, score: score})
		}
	}
	sort.SliceStable(scoredItems, func(i, j int) bool {
		return scoredItems[i].score > scoredItems[j].score
	})
	out := make([]PaneOverviewItem, 0, len(scoredItems))
	for _, s := range scoredItems {
		out = append(out, s.item)
	}
	return out
}

func paneSearchWordPrefix(value, part string) bool {
	for _, word := range strings.FieldsFunc(value, func(r rune) bool {
		return unicode.IsSpace(r) || r == '/' || r == '_' || r == '.' || r == ':' || r == '-'
	}) {
		if strings.HasPrefix(word, part) {
			return true
		}
	}
	return false
}
