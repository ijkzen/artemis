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
	Icon     *ui.SVG
	Label    string
	OnToggle func()
}

// PaneStripOptions carries the strip's actions.
type PaneStripOptions struct {
	// OnActivate activates the tab at an index.
	OnActivate func(index int)
	// OnClose closes the tab at an index.
	OnClose func(index int)
	// OnAdd opens the launcher; nil hides the "+" button.
	OnAdd func()
	// Toggle is the trailing panel toggle; nil hides it.
	Toggle *PaneToggle
}

// paneTabWidth divides one strip's tab room among the tabs and, unless it
// is pinned right, the inline "+": each tab grows from the 156-DIP basis,
// capped there and floored at 60, the reference's flex-[1_1_9.75rem]
// min-w-15 max-w-39.
func paneTabWidth(room float32, n int, plusPinned bool) float32 {
	if n == 0 {
		return PaneTabBasisWidth
	}
	gaps := float32(n - 1)
	if !plusPinned {
		// The "+" rides after the last tab at its own gap.
		room -= PaneActionSize + PaneTabGap
		gaps++
	}
	tab := (room - gaps*PaneTabGap) / float32(n)
	return min(max(tab, PaneTabMinWidth), PaneTabBasisWidth)
}

// PaneStrip renders the 48-DIP tab strip: the tabs sharing the room left
// of the trailing toggle from a 156-DIP basis down to a 60-DIP floor, the
// "+" inline after the last tab — pinned right beside the toggle only once
// the floors overflow, as the reference does. width is the pane's width.
// designlint:allow raw-color: 黑 α strip 阴影效果层，非调色板 token；2026-12-23 确认
func PaneStrip(c *ui.Context, width float32, tabs []PaneTab, active int, opts PaneStripOptions) {
	t := c.Theme()
	inner := width - 2*PaneStripInsetX
	toggleRoom := float32(0)
	if opts.Toggle != nil {
		toggleRoom = PaneActionSize + PaneTabGap
	}
	// The floors overflow when every tab at its minimum plus an inline
	// "+" would not fit the room left of the toggle.
	plusPinned := len(tabs) > 0 && float32(len(tabs))*PaneTabMinWidth+
		float32(len(tabs))*PaneTabGap+PaneActionSize > inner-toggleRoom
	tabWidth := paneTabWidth(inner-toggleRoom, len(tabs), plusPinned)
	strip := ui.Row(c.Key("pane-strip")).Height(PaneTabStripHeight).FillWidth().
		Padding(PaneStripInsetY, PaneStripInsetX).Gap(PaneTabGap).AlignItems(ui.Center).
		BorderWidth(0, 0, Hairline, 0).BorderColor(t.Border.Alpha(0.5))
	buildAdd := func() {
		add := ui.ButtonBase(c.Key("pane-add")).Width(PaneActionSize).Height(PaneActionSize).
			Radius(8).Center().Label(msg(c, "sidepane.addTab", nil))
		switch {
		case add.Pressed():
			add.Background(t.SurfacePressed)
		case add.Hovered():
			add.Background(t.SurfaceHover)
		}
		add.Children(func() {
			ui.Icon(c, icons.Plus).FontSize(PaneIconSize).TextColor(t.TextMuted)
		})
		if add.Clicked() {
			opts.OnAdd()
		}
	}
	strip.Children(func() {
		for i, tab := range tabs {
			i, tab := i, tab
			selected := i == active
			// The reference's tab: px-1.5 pr-2, gap-1 between icon and
			// title, and a subtle active shadow.
			el := ui.ButtonBase(c.Key("pane-tab-"+tab.Key)).
				Width(tabWidth).Height(PaneTabHeight).Radius(8).
				Padding(0, 8).PaddingLeft(PaneTabInsetX).Gap(PaneTabGap).Clip().
				Label(tab.Title)
			switch {
			case el.Pressed():
				el.Background(t.SurfacePressed)
			case selected:
				el.Background(t.SurfacePressed)
				el.Shadow(0, 1, 2, -1, ui.RGBA(0, 0, 0, 0.08))
			case el.Hovered():
				el.Background(t.SurfaceHover)
			}
			titleColor := t.TextMuted
			if selected || el.Hovered() {
				titleColor = t.Text
			}
			el.Children(func() {
				ui.Icon(c, tab.Icon).FontSize(PaneIconSize).TextColor(titleColor).Shrink(0)
				// The title hugs its text, the badge follows it, and the
				// rest of the tab stays empty under the absolute close; a
				// growing title would push the badge out of the clip.
				ui.Text(c, tab.Title).FontSize(13 * textScale(c)).FontWeight(500).
					TextColor(titleColor).SingleLine()
				if tab.Badge > 0 {
					ui.Text(c, strconv.Itoa(tab.Badge)).FontSize(10 * textScale(c)).
						TextColor(t.TextMuted).Shrink(0)
				}
				// The close pins at the tab's right edge, vertically
				// centered: the reference's absolute right-1, its icon-xs
				// 20-DIP box around the 12 glyph.
				if selected || el.Hovered() {
					if opts.OnClose != nil {
						close := ui.ButtonBase(c.Key("pane-tab-close-" + tab.Key)).
							Width(PaneCloseSize).Height(PaneCloseSize).Radius(2).Center().
							Absolute().Right(4).Top((PaneTabHeight - PaneCloseSize) / 2).
							Label(msg(c, "sidepane.closeTab", map[string]any{"title": tab.Title}))
						if close.Hovered() {
							close.Background(t.SurfacePressed)
						}
						close.Children(func() {
							ui.Icon(c, icons.Close).FontSize(12 * textScale(c)).TextColor(t.TextMuted)
						})
						if close.Clicked() {
							opts.OnClose(i)
						}
					}
				}
			})
			if el.Clicked() && opts.OnActivate != nil {
				opts.OnActivate(i)
			}
		}
		// The "+" rides after the last tab until the floors overflow; then
		// it pins right beside the toggle, as the reference does.
		if opts.OnAdd != nil && !plusPinned {
			buildAdd()
		}
		ui.Spacer(c)
		if opts.OnAdd != nil && plusPinned {
			buildAdd()
		}
		if toggle := opts.Toggle; toggle != nil {
			el := ui.ButtonBase(c.Key("pane-toggle")).Width(PaneActionSize).Height(PaneActionSize).
				Radius(8).Center().Label(toggle.Label)
			switch {
			case el.Pressed():
				el.Background(t.SurfacePressed)
			case el.Hovered():
				el.Background(t.SurfaceHover)
			}
			el.Children(func() {
				ui.Icon(c, toggle.Icon).FontSize(PaneIconSize).TextColor(t.Text)
			})
			if el.Clicked() && toggle.OnToggle != nil {
				toggle.OnToggle()
			}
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
