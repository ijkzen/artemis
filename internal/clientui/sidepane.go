package clientui

import (
	"path/filepath"
	"strconv"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The side pane's shared widgets, measured from ZCode's
// AnimatedSidePanePanel, SidePaneTabTrigger, NewTabLauncher, and
// GitPaneChangeCard. Each shell owns the pane's placement, state, and the
// content views it mounts under the strip; this file owns the strip, the
// launcher, and the review list both shells show.

// PaneTab is one tab in a side pane's strip.
type PaneTab struct {
	// Key is the tab's stable identity for element keys.
	Key string
	// ButtonKey optionally overrides the select button's element key
	// (default "pane-tab-"+Key) so shells keep their automation contract.
	ButtonKey string
	// Icon marks the tab's kind.
	Icon *ui.SVG
	// Title is the tab's text.
	Title string
	// Badge is an optional count, the review tab's changed-file count.
	Badge int
}

// PaneToggle is the strip's trailing panel toggle, which lives here while
// the pane is open and in the header while it is closed.
type PaneToggle struct {
	// ButtonKey optionally overrides the toggle's element key (default
	// "pane-toggle").
	ButtonKey string
	Icon      *ui.SVG
	Label     string
	OnToggle  func()
}

// PaneStripOptions carries the strip's actions and tab-bar state.
type PaneStripOptions struct {
	// OnActivate activates the tab at an index.
	OnActivate func(index int)
	// OnClose closes the tab at an index.
	OnClose func(index int)
	// OnAdd opens the launcher; nil hides the "+" button.
	OnAdd func()
	// Toggle is the trailing panel toggle; nil hides it.
	Toggle *PaneToggle
	// PlusPinned carries the "+" pin hysteresis across frames; UI-thread
	// state owned by the caller. Nil treats each strip as inline first.
	PlusPinned *bool
	// Overview is the leading tab-overview button and popover; nil omits
	// the left slot.
	Overview *PaneOverviewOptions
	// Density selects the hit-box geometry. Zero (DensityCompact) is the
	// desktop 28-box spec; DensityComfortable keeps the same 28 visual pills
	// and 48 band but puts 44 outer touch boxes around them (44 left slot,
	// 44 action boxes, 44 tab hit height) for the mobile 44-DIP audit floor.
	Density Density
}

// resolvePaneTabsOverflow is ZCode's resolveSidePaneTabsOverflow
// (sidePaneLayout.ts:9-30), tolerance and hysteresis included: it compares
// the hypothetical minimum content width with an inline "+" against the
// viewport width normalized for an inline "+". addW is 0 when no "+" is
// offered.
func resolvePaneTabsOverflow(addInside bool, tabCount int, viewportWidth, addW float32) bool {
	if addW <= 0 {
		return false
	}
	gaps := float32(max(tabCount-1, 0)) * PaneTabGap
	tabsWidth := float32(tabCount)*PaneTabMinWidth + gaps
	addGap := float32(0)
	if tabCount > 0 {
		addGap = PaneTabGap
	}
	contentWithAddInside := tabsWidth + addGap + addW
	viewportWithAddInside := viewportWidth
	if !addInside {
		viewportWithAddInside += addW
	}
	return contentWithAddInside > viewportWithAddInside+PaneTabOverflowTolerance
}

// paneTabLayout resolves each tab's border-box width and the scrolling
// content row's width inside a viewport of viewportW. Every tab shares
// flex: 1 1 156px with min 60 and max 156 (SidePaneTabTrigger.tsx:51-53,154)
// while the inline "+" (28 wide, shrink-0) sits after the last tab when
// !pinned. Identical bases and grow/shrink factors make every tab equal:
// clamp the fair share to [60, 156], and spill to horizontal scroll when
// the 60 floor is reached. contentW never falls below viewportW, so the
// inline "+" has its full trailing room when tabs cap at 156.
func paneTabLayout(viewportW float32, n int, pinned, hasAdd bool, actionW float32) (tabW, contentW float32) {
	if n <= 0 {
		return 0, viewportW
	}
	itemCount := n
	addW := float32(0)
	if hasAdd && !pinned {
		itemCount++
		addW = actionW
	}
	gaps := float32(itemCount-1) * PaneTabGap
	fair := (viewportW - addW - gaps) / float32(n)
	tabW = min(max(fair, PaneTabMinWidth), PaneTabBasisWidth)
	childrenW := float32(n)*tabW + addW + gaps
	return tabW, max(viewportW, childrenW)
}

// paneRightGroupWidth measures the trailing action slot's border-box width:
// pl-1 pr-2 (4 + 8) around its action-box children with gap-1 (4), or 0 when
// empty (AnimatedSidePanePanel.tsx:1153). actionW is 28 on compact and 44 on
// touch so sibling 44 hit boxes never overlap.
func paneRightGroupWidth(opts PaneStripOptions, pinned bool, actionW float32) float32 {
	count := 0
	childrenW := float32(0)
	if pinned && opts.OnAdd != nil {
		count++
		childrenW += actionW
	}
	if opts.Toggle != nil {
		count++
		childrenW += actionW
	}
	if count == 0 {
		return 0
	}
	return PaneStripRightInsetLeft + PaneStripRightInsetRight +
		childrenW + float32(count-1)*PaneTabGap
}

// paneIconAction renders one 28-visual icon action with a transparent outer
// hit box of actionW. When actionBox == PaneActionSize the background paints
// directly on the 28 outer box (compact desktop); on touch the inner 28 box
// carries the background so the 44 hit box stays invisible.
func paneIconAction(c *ui.Context, key, label string, icon *ui.SVG, actionW float32, idleBg, hoverBg ui.Color, iconColor ui.Color) ui.Element {
	outer := ui.ButtonBase(c.Key(key)).Width(actionW).Height(actionW).
		Shrink(0).Radius(8).Center().Label(label)
	hot := outer.Pressed() || outer.Hovered()
	bg := idleBg
	if hot {
		bg = hoverBg
	}
	if actionW == PaneActionSize {
		outer.Background(bg)
		outer.Children(func() {
			ui.Icon(c, icon).FontSize(PaneIconSize).TextColor(iconColor)
		})
		return outer
	}
	outer.Children(func() {
		ui.Box(c).Size(PaneActionSize, PaneActionSize).Radius(8).Background(bg).Center().Children(func() {
			ui.Icon(c, icon).FontSize(PaneIconSize).TextColor(iconColor)
		})
	})
	return outer
}

// paneTabBodyChildren renders a tab's icon, hugging title and optional
// badge inside its content row, reserving close space on the right when
// showClose is set.
func paneTabBodyChildren(c *ui.Context, t *ui.Theme, tab PaneTab, titleColor ui.Color, showClose bool) {
	body := ui.Row(c.Key("pane-tab-body-" + tab.Key)).
		Grow(1).Shrink(1).Basis(0).MinWidth(0).FillHeight().
		Gap(PaneTabGap).AlignItems(ui.Center).Clip()
	if showClose {
		body.MarginRight(PaneTabCloseReserve)
	}
	body.Children(func() {
		if tab.Icon != nil {
			ui.Icon(c, tab.Icon).FontSize(PaneIconSize).TextColor(titleColor).Shrink(0)
		}
		ui.Text(c, tab.Title).FontSize(PaneTabFontSize * textScale(c)).FontWeight(500).
			TextColor(titleColor).SingleLine().Shrink(0)
		if tab.Badge > 0 {
			ui.Text(c, strconv.Itoa(tab.Badge)).FontSize(10 * textScale(c)).
				TextColor(t.TextMuted).Shrink(0)
		}
	})
}

// PaneStrip renders the 48-DIP tab strip from ZCode's TabsList: an optional
// left overview slot, the flex-1 middle viewport where tabs share room from
// 156 down to 60 before scrolling sideways and the inline "+" moves into
// the trailing group, and the trailing action group with the selected fill
// on the open pane's toggle. With DensityComfortable the same visuals sit
// inside 44-DIP outer touch boxes so every strip control clears the mobile
// 44-DIP audit floor without overlapping a sibling's hit box.
// width is the strip's rendered border-box width (it carries p-0 and only a
// bottom hairline, so its content width is width).
func PaneStrip(c *ui.Context, width float32, tabs []PaneTab, active int, opts PaneStripOptions) {
	t := c.Theme()
	touch := opts.Density == DensityComfortable
	actionW := PaneActionSize
	if touch {
		actionW = PaneTouchTarget
	}
	hasOverview := opts.Overview != nil
	leftW := float32(0)
	if hasOverview {
		leftW = PaneOverviewSlotWidth
		if touch {
			leftW = PaneTouchTarget
		}
	}
	prevPinned := false
	if opts.PlusPinned != nil {
		prevPinned = *opts.PlusPinned
	}
	vpPrev := width - leftW - paneRightGroupWidth(opts, prevPinned, actionW)
	pinned := false
	if opts.OnAdd != nil {
		pinned = resolvePaneTabsOverflow(!prevPinned, len(tabs), vpPrev, actionW)
	}
	if opts.PlusPinned != nil {
		*opts.PlusPinned = pinned
	}
	rightW := paneRightGroupWidth(opts, pinned, actionW)
	viewportW := width - leftW - rightW
	tabW, contentW := paneTabLayout(viewportW, len(tabs), pinned, opts.OnAdd != nil, actionW)

	strip := ui.Row(c.Key("pane-strip")).Height(PaneTabStripHeight).FillWidth().
		Padding(0).Gap(0).AlignItems(ui.Center).
		BorderWidth(0, 0, Hairline, 0).BorderColor(t.Border.Alpha(0.5))
	buildAdd := func() {
		add := paneIconAction(c, "pane-add", msg(c, "sidepane.addTab", nil), icons.Plus,
			actionW, ui.Transparent, HoverFill(t), t.Text)
		if add.Clicked() && opts.OnAdd != nil {
			opts.OnAdd()
		}
	}
	buildToggle := func(toggle *PaneToggle) {
		key := toggle.ButtonKey
		if key == "" {
			key = "pane-toggle"
		}
		// WorkspaceSidePaneToggleButton: isSidePaneOpen && "!bg-selected
		// text-foreground", the selected fill is !important over hover.
		el := paneIconAction(c, key, toggle.Label, toggle.Icon, actionW,
			paneSelectedFill(t), paneSelectedFill(t), t.Text)
		if el.Clicked() && toggle.OnToggle != nil {
			toggle.OnToggle()
		}
	}

	strip.Children(func() {
		if hasOverview {
			slotW := PaneOverviewSlotWidth
			if touch {
				slotW = PaneTouchTarget
			}
			slot := ui.Row(c.Key("pane-overview-slot")).Width(slotW).
				Height(PaneTabStripHeight).Shrink(0).AlignItems(ui.Center)
			if !touch {
				slot.Padding(0, PaneOverviewInsetRight, 0, PaneOverviewInsetLeft)
			}
			slot.Children(func() {
				buildPaneOverview(c, opts.Overview, touch)
			})
		}

		viewport := ui.ScrollHorizontal(c.Key("pane-tabs-viewport")).
			Grow(1).Shrink(1).Basis(0).MinWidth(0).
			Height(PaneTabStripHeight).AlignItems(ui.Center).Scrollbars(false)
		viewport.Children(func() {
			content := ui.Row(c.Key("pane-tabs-content")).Width(contentW).
				Height(PaneTabStripHeight).Shrink(0).Padding(0).Gap(PaneTabGap).AlignItems(ui.Center)
			content.Children(func() {
				for i, tab := range tabs {
					i, tab := i, tab
					selected := i == active
					btnKey := tab.ButtonKey
					if btnKey == "" {
						btnKey = "pane-tab-" + tab.Key
					}
					if touch {
						// Touch adaptation: transparent 44-tall outer select
						// box (>=44 audit floor, no sibling overlap) carrying
						// the 28-tall visual pill centered inside. The close
						// button is a child of outer (44 hit box, clipped to
						// its own tab) and only shows on the active tab or
						// pointer hover, just like desktop without touch hover.
						outer := ui.ButtonBase(c.Key(btnKey)).Width(tabW).Height(PaneTouchTarget).
							Shrink(0).Padding(0).Justify(ui.Center).AlignItems(ui.Center).Label(tab.Title)
						showClose := selected || outer.Hovered()
						hot := outer.Pressed() || outer.Hovered()
						outer.Children(func() {
							pill := ui.Row(c.Key("pane-tab-pill-"+tab.Key)).
								Width(tabW).Height(PaneTabHeight).Shrink(0).Radius(8).
								BorderWidth(1).BorderColor(ui.Transparent).
								Padding(0, PaneTabInsetRight).PaddingLeft(PaneTabInsetX).
								Justify(ui.Start).AlignItems(ui.Center).Clip()
							switch {
							case selected:
								pill.Background(paneSelectedFill(t))
								pill.Shadow(0, 1, 2, -1, paneActiveShadowColor())
							case hot:
								pill.Background(HoverFill(t))
							}
							titleColor := t.TextMuted
							if selected || hot {
								titleColor = t.Text
							}
							pill.Children(func() {
								paneTabBodyChildren(c, t, tab, titleColor, showClose && opts.OnClose != nil)
							})
							if showClose && opts.OnClose != nil {
								// 28x44 right-anchored close hit box stays inside
								// this tab without covering its center (a 44-wide
								// box on a 60-75 DIP tab swallows center taps).
								// The right 5 inner padding centers the 20 icon
								// box at tab right - 15, the desktop icon offset.
								close := ui.ButtonBase(c.Key("pane-tab-close-" + tab.Key)).
									Width(paneTouchCloseHitWidth).Height(PaneTouchTarget).
									Justify(ui.End).AlignItems(ui.Center).PaddingRight(paneTouchCloseIconRightPad).
									Absolute().Right(0).Top(0).
									Label(msg(c, "sidepane.closeTab", map[string]any{"title": tab.Title}))
								close.Children(func() {
									ui.Box(c).Size(PaneCloseSize, PaneCloseSize).Center().Children(func() {
										ui.Icon(c, icons.Close).FontSize(12 * textScale(c)).TextColor(t.Text)
									})
								})
								if close.Clicked() {
									opts.OnClose(i)
								}
							}
						})
						if outer.Clicked() && opts.OnActivate != nil {
							opts.OnActivate(i)
						}
						continue
					}

					// Compact desktop path: 28 border-box ButtonBase.
					el := ui.ButtonBase(c.Key(btnKey)).
						Width(tabW).Height(PaneTabHeight).Shrink(0).Radius(8).
						BorderWidth(1).BorderColor(ui.Transparent).
						Padding(0, PaneTabInsetRight).PaddingLeft(PaneTabInsetX).
						Justify(ui.Start).AlignItems(ui.Center).Clip().Label(tab.Title)
					switch {
					case selected:
						el.Background(paneSelectedFill(t))
						el.Shadow(0, 1, 2, -1, paneActiveShadowColor())
					case el.Pressed(), el.Hovered():
						el.Background(HoverFill(t))
					}
					titleColor := t.TextMuted
					if selected || el.Hovered() {
						titleColor = t.Text
					}
					showClose := selected || el.Hovered()
					el.Children(func() {
						paneTabBodyChildren(c, t, tab, titleColor, showClose && opts.OnClose != nil)
						if showClose && opts.OnClose != nil {
							close := ui.ButtonBase(c.Key("pane-tab-close-" + tab.Key)).
								Width(PaneCloseSize).Height(PaneCloseSize).Radius(PaneCloseRadius).Center().
								Absolute().Right(PaneCloseInsetRight).
								Top((PaneTabHeight - 2*Hairline - PaneCloseSize) / 2).
								Label(msg(c, "sidepane.closeTab", map[string]any{"title": tab.Title}))
							if close.Pressed() || close.Hovered() {
								close.Background(HoverFill(t))
							}
							close.Children(func() {
								ui.Icon(c, icons.Close).FontSize(12 * textScale(c)).TextColor(t.Text)
							})
							if close.Clicked() {
								opts.OnClose(i)
							}
						}
					})
					if el.Clicked() && opts.OnActivate != nil {
						opts.OnActivate(i)
					}
				}
				if opts.OnAdd != nil && !pinned {
					buildAdd()
				}
			})
		})

		if rightW > 0 {
			group := ui.Row(c.Key("pane-strip-right")).Width(rightW).
				Height(PaneTabStripHeight).Shrink(0).
				Padding(0, PaneStripRightInsetRight, 0, PaneStripRightInsetLeft).
				Gap(PaneTabGap).AlignItems(ui.Center)
			group.Children(func() {
				if opts.OnAdd != nil && pinned {
					buildAdd()
				}
				if opts.Toggle != nil {
					buildToggle(opts.Toggle)
				}
			})
		}
	})
}

// PaneTool is one launcher row: an icon block, a label, and its action.
type PaneTool struct {
	Key    string
	Icon   *ui.SVG
	Label  string
	OnOpen func()
}

// PaneLauncher renders the new-tab launcher: an Open section over the tool
// rows, one or two columns by width. The search box, the recent sites, and
// the recommendation rows the reference shows stay out: this app carries
// no data for them yet.
func PaneLauncher(c *ui.Context, width float32, tools []PaneTool) {
	t := c.Theme()
	body := ui.Column(c.Key("pane-launcher")).FillWidth().Grow(1).
		Padding(PaneLauncherInsetY, PaneLauncherInsetX).Gap(PaneLauncherGap)
	body.Children(func() {
		grid := ui.Column(c).FillWidth().MaxWidth(PaneToolMaxWidth).Gap(Space8)
		grid.Children(func() {
			ui.Text(c, msg(c, "sidepane.open", nil)).FontSize(12 * textScale(c)).TextColor(t.TextMuted)
			columns := 1
			if width >= PaneToolColumnsMin {
				columns = 2
			}
			for start := 0; start < len(tools); start += columns {
				end := min(start+columns, len(tools))
				row := ui.Row(c).Gap(32).FillWidth().AlignItems(ui.Start)
				row.Children(func() {
					for _, tool := range tools[start:end] {
						tool := tool
						el := ui.ButtonBase(c.Key("pane-tool-"+tool.Key)).
							Grow(1).Height(PaneToolIconSize+2*PaneToolRowInsetY).
							Radius(8).Padding(PaneToolRowInsetY, Space8).
							Gap(PaneToolRowGap).AlignItems(ui.Center).Label(tool.Label)
						switch {
						case el.Pressed():
							el.Background(t.SurfacePressed)
						case el.Hovered():
							el.Background(t.SurfaceHover)
						}
						el.Children(func() {
							ui.Box(c).Size(PaneToolIconSize, PaneToolIconSize).Radius(12).
								Background(t.Surface).Center().Children(func() {
								ui.Icon(c, tool.Icon).FontSize(22).TextColor(t.Text)
							})
							ui.Text(c, tool.Label).FontSize(14 * textScale(c)).FontWeight(500).
								TextColor(t.Text).SingleLine()
						})
						if el.Clicked() && tool.OnOpen != nil {
							tool.OnOpen()
						}
					}
				})
			}
		})
	})
}

// SessionChangeFile is one changed file the review list renders.
type SessionChangeFile struct {
	Path    string
	Status  string
	Added   int
	Removed int
	Binary  bool
	Diff    string
}

// StagedRevertView is the staged revert riding above the review list while
// one is staged: its banner text and its two actions.
type StagedRevertView struct {
	Text        string
	CommitLabel string
	CancelLabel string
	OnCommit    func()
	OnCancel    func()
}

// ReviewViewData is one build's face of the review pane: the fetch state,
// the changed files, and which are expanded.
type ReviewViewData struct {
	// Loading says a fetch is in flight.
	Loading bool
	// Failure is the failure copy; empty when the fetch is fine.
	Failure string
	// NotGit says the session directory is not a Git work tree.
	NotGit bool
	// Scope is the diff's baseline: "turn" or "session".
	Scope string
	// Files are the changed files, in tree order.
	Files []SessionChangeFile
	// Expanded says which file's diff is open, by path.
	Expanded map[string]bool
	// Staged rides above the list while a revert is staged; nil otherwise.
	Staged *StagedRevertView
}

// ReviewPaneOptions carries the review pane's actions.
type ReviewPaneOptions struct {
	// Scope is the shell-owned scope value the select chooses.
	Scope *string
	// OnScope refetches when the scope changed.
	OnScope func()
	// OnRefresh refetches on demand.
	OnRefresh func()
	// OnRetry refetches after a failure.
	OnRetry func()
	// OnToggle expands or collapses one file's diff.
	OnToggle func(path string, expand bool)
	// Density adapts controls to touch targets on mobile. Zero keeps compact.
	Density Density
}

// reviewScopeLabel names one scope value in the user's language.
func reviewScopeLabel(c *ui.Context, scope string) string {
	if scope == "session" {
		return msg(c, "review.scope.session", nil)
	}
	return msg(c, "review.scope.turn", nil)
}

// ReviewPane renders the review tab: the staged revert's banner when one
// is staged, a source select and refresh over the changed-file list, and
// each state the fetch can be in. The shell owns the fetch and the data;
// this renders one snapshot of it.
func ReviewPane(c *ui.Context, data ReviewViewData, opts ReviewPaneOptions) {
	t := c.Theme()
	if staged := data.Staged; staged != nil {
		ui.Column(c.Key("review-staged")).FillWidth().Gap(Space8).Padding(Space8).
			Background(t.Warning).Radius(8).Role(ui.RoleStatus).Label(staged.Text).
			Children(func() {
				ui.Row(c).Gap(Space8).AlignItems(ui.Center).Children(func() {
					ui.Icon(c, icons.GitBranch).FontSize(14)
					ui.Text(c, staged.Text).FontSize(12 * textScale(c)).Grow(1).SingleLine()
				})
				ui.Row(c).Gap(Space8).AlignItems(ui.Center).Children(func() {
					ui.Spacer(c)
					if ui.Button(c.Key("review-staged-commit"), staged.CommitLabel).Clicked() {
						staged.OnCommit()
					}
					if ui.Button(c.Key("review-staged-cancel"), staged.CancelLabel).Clicked() {
						staged.OnCancel()
					}
				})
			})
	}
	touch := opts.Density == DensityComfortable
	controlSide := IconControlSize
	rowHeight := ReviewRowHeight
	emptyActionTouch := false
	if touch {
		controlSide = 44
		rowHeight = 44
		emptyActionTouch = true
	}
	head := ui.Row(c.Key("review-head")).FillWidth().Gap(Space8).AlignItems(ui.Center)
	head.Children(func() {
		sel := ui.SelectBase[string](c, opts.Scope)
		sel.Trigger.Height(controlSide).Radius(8).Padding(0, Space8).Gap(Space4).
			AlignItems(ui.Center).Label(msg(c, "review.scope", nil)).Children(func() {
			ui.Text(c, reviewScopeLabel(c, *opts.Scope)).FontSize(12 * textScale(c)).SingleLine()
			ui.Icon(c, icons.ChevronDown).FontSize(12 * textScale(c)).TextColor(t.TextMuted)
		})
		sel.Popup(func(panel ui.Element) {
			MenuPanel(t, panel)
			panel.Width(180).Children(func() {
				for _, scope := range []string{"turn", "session"} {
					item := sel.Item(scope).Padding(4, 8).Radius(6)
					if item.Highlighted() {
						item.Background(t.SurfaceHover)
					}
					item.Children(func() {
						ui.Text(c, reviewScopeLabel(c, scope)).FontSize(13 * textScale(c))
					})
				}
			})
		})
		if sel.Trigger.Changed() && opts.OnScope != nil {
			opts.OnScope()
		}
		ui.Spacer(c)
		refresh := ui.ButtonBase(c.Key("review-refresh")).Size(controlSide, controlSide).
			Radius(8).Center().Label(msg(c, "review.refresh", nil))
		switch {
		case refresh.Pressed():
			refresh.Background(t.SurfacePressed)
		case refresh.Hovered():
			refresh.Background(t.SurfaceHover)
		}
		refresh.Children(func() {
			ui.Icon(c, icons.RefreshCw).FontSize(16).TextColor(t.Text)
		})
		if refresh.Clicked() && opts.OnRefresh != nil {
			opts.OnRefresh()
		}
	})

	body := ui.Scroll(c.Key("review-body")).Grow(1).Shrink(1)
	body.Children(func() {
		ui.Column(c).FillWidth().Gap(Space2).Children(func() {
			switch {
			case data.NotGit:
				reviewEmptyState(c, icons.CircleSlash,
					msg(c, "review.notGit.title", nil), msg(c, "review.notGit.detail", nil), "", nil, emptyActionTouch)
			case data.Failure != "":
				reviewEmptyState(c, icons.CircleAlert,
					msg(c, "review.error.title", nil), data.Failure, msg(c, "review.retry", nil), opts.OnRetry, emptyActionTouch)
			case data.Loading:
				ui.Column(c).FillWidth().Justify(ui.Center).AlignItems(ui.Center).
					Padding(Space24, 0).Gap(Space8).Children(func() {
					runningRing(c, 24, msg(c, "review.loading", nil))
					ui.Text(c, msg(c, "review.loading", nil)).FontSize(12 * textScale(c)).TextColor(t.TextMuted)
				})
			case len(data.Files) == 0:
				reviewEmptyState(c, icons.FileDiff,
					msg(c, "review.empty.title", nil), msg(c, "review.empty.detail", nil), "", nil, emptyActionTouch)
			default:
				for _, file := range data.Files {
					file := file
					expanded := data.Expanded[file.Path]
					reviewFileRow(c, file, expanded, opts.OnToggle, rowHeight)
					if expanded {
						reviewFileDiff(c, file)
					}
				}
			}
		})
	})
}

// reviewFileRow is one changed-file row: the chevron, the file's icon and
// path, its counts, and the row's hover and expanded fills.
func reviewFileRow(c *ui.Context, file SessionChangeFile, expanded bool, onToggle func(path string, expand bool), rowHeight float32) {
	t := c.Theme()
	name, dir := filepath.Base(file.Path), filepath.Dir(file.Path)
	if dir == "." {
		dir = ""
	}
	el := ui.ButtonBase(c.Key("review-row-"+file.Path)).FillWidth().
		Height(rowHeight).Radius(8).Padding(0, ReviewRowInset).Gap(Space8).
		AlignItems(ui.Center).Label(file.Path)
	switch {
	case el.Pressed(), expanded:
		el.Background(t.SurfaceHover)
	case el.Hovered():
		el.Background(t.SurfaceHover)
	}
	el.Children(func() {
		chevron := icons.ChevronRight
		if expanded {
			chevron = icons.ChevronDown
		}
		ui.Icon(c, chevron).FontSize(12 * textScale(c)).TextColor(t.TextMuted).Shrink(0)
		ui.Icon(c, icons.File).FontSize(14 * textScale(c)).TextColor(t.TextMuted).Shrink(0)
		ui.Row(c).Gap(Space4).AlignItems(ui.Center).Grow(1).Children(func() {
			ui.Text(c, name).FontSize(13 * textScale(c)).FontWeight(500).TextColor(t.Text).SingleLine()
			if dir != "" {
				ui.Text(c, dir).FontSize(11 * textScale(c)).TextColor(t.TextMuted).SingleLine().Shrink(1)
			}
		})
		if file.Binary {
			ui.Text(c, msg(c, "review.binary", nil)).FontSize(11 * textScale(c)).TextColor(t.TextMuted).Shrink(0)
		} else {
			if file.Added > 0 {
				ui.Text(c, "+"+strconv.Itoa(file.Added)).FontSize(11 * textScale(c)).
					TextColor(t.Success).Shrink(0)
			}
			if file.Removed > 0 {
				ui.Text(c, "−"+strconv.Itoa(file.Removed)).FontSize(11 * textScale(c)).
					TextColor(t.Danger).Shrink(0)
			}
		}
	})
	if el.Clicked() && onToggle != nil {
		onToggle(file.Path, !expanded)
	}
}

// reviewFileDiff is one expanded file's inline diff under its row.
func reviewFileDiff(c *ui.Context, file SessionChangeFile) {
	t := c.Theme()
	ui.Column(c.Key("review-diff-"+file.Path)).FillWidth().Padding(Space4, ReviewRowInset, Space8).
		Children(func() {
			box := ui.Column(c).FillWidth().Background(t.Surface).Radius(8).
				BorderWidth(1).BorderColor(t.Border).Padding(Space8, 0)
			box.Children(func() {
				PatchView(c, file.Diff)
			})
		})
}

// reviewEmptyState is one centered state: an icon, a title, a detail, and
// an optional action with its callback.
func reviewEmptyState(c *ui.Context, icon *ui.SVG, title, detail, action string, onAction func(), touch bool) {
	t := c.Theme()
	ui.Column(c.Key("review-empty")).FillWidth().Justify(ui.Center).AlignItems(ui.Center).
		Padding(Space48, 0).Gap(Space8).Children(func() {
		ui.Icon(c, icon).FontSize(32).TextColor(t.TextMuted)
		ui.Text(c, title).FontSize(14 * textScale(c)).FontWeight(500).TextColor(t.Text)
		if detail != "" {
			ui.Text(c, detail).FontSize(12 * textScale(c)).TextColor(t.TextMuted).TextAlign(ui.Center)
		}
		if action != "" && onAction != nil {
			btn := ui.Button(c.Key("review-empty-action"), action)
			if touch {
				btn = btn.Height(44)
			}
			if btn.Clicked() {
				onAction()
			}
		}
	})
}
