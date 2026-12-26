package clientui

import (
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"

	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The Files panel's shared view, measured from ZCode's FileManagerPane,
// WorkspaceFileTree and PreviewPane. The shell owns the tree, search, and
// viewer fetch state; this file renders one frame of it. The directory
// pane is a 28-DIP-row lazy tree with a search box, workspace heading,
// refresh action, hierarchy rules, and the reference's loading, error,
// retry, and empty notices; the preview pane shows the selected file's
// breadcrumb, line-numbered code, and the reference's preview states.

// FileTreeRow is one visible tree row: a directory, a file, or a symlink.
// Directories whose loaded child chain is a single directory compact into
// one row whose Name joins the chain with "/" (ZCode's compacted rows).
type FileTreeRow struct {
	Path      string
	Name      string
	Kind      string
	Depth     int
	Expanded  bool
	Loading   bool
	Error     string
	Compacted []string
}

// FileViewerData is one open file's preview state.
type FileViewerData struct {
	Path    string
	Name    string
	Text    string
	Loading bool
	Error   string
	Binary  bool
	Partial bool
	// Wrap wraps long code lines instead of scrolling sideways, and
	// MarkdownSource shows Markdown files as source rather than rendered
	// (ZCode's view menu toggles).
	Wrap           bool
	MarkdownSource bool
	// Editor, when non-nil for a text body, renders the code with the
	// virtualized read-only syntax-highlighting editor instead of the plain
	// monochrome line-number text (standalone file preview tabs).
	Editor *editor.State
}

// FilesPaneData is one build's face of the Files tab.
type FilesPaneData struct {
	WorkspaceTitle string
	WorkspaceRoot  string
	// Rows is the whole flattened tree before the search filter; the pane
	// applies the filter after building the search field, so the text just
	// typed shows without a one-frame lag.
	Rows        []FileTreeRow
	RootLoading bool
	RootError   string
	Refreshing  bool
	Selected    string
	Viewer      *FileViewerData
	NavOpen     bool
	Narrow      bool
	TreeWidth   *float32
}

// FilesPaneOptions carries the Files tab's bindings and actions.
type FilesPaneOptions struct {
	// Density selects the desktop 28-DIP spec (DensityCompact, the zero
	// value) or the 44-DIP touch adaptation (DensityComfortable).
	Density             Density
	Query               *string
	MenuOpen            *bool
	ViewMenuOpen        *bool
	OnToggleNav         func()
	OnRefresh           func()
	OnToggleDirectory   func(row FileTreeRow)
	OnOpenFile          func(row FileTreeRow)
	OnToggleWrap        func()
	OnSetMarkdownSource func(source bool)
}

// FilesPane renders the Files tab at the pane width: the 40-DIP header bar
// and, below it, the directory tree beside the file preview. Narrow panes
// (< 384 DIP) show one of the two, the way the reference collapses the
// navigation panel.
func FilesPane(c *ui.Context, width float32, data FilesPaneData, opts FilesPaneOptions) {
	t := c.Theme()
	root := ui.Column(c.Key("files-pane")).FillHeight().FillWidth()
	root.Children(func() {
		filesHeader(c, t, data, opts)
		body := ui.Row(c.Key("files-pane-body")).Grow(1).Shrink(1).FillWidth().Clip()
		body.Children(func() {
			tree := func() {
				filesTreePane(c, t, data, opts)
			}
			preview := func() {
				filesPreviewPane(c, t, data)
			}
			switch {
			case data.Narrow && data.NavOpen:
				tree()
			case data.Narrow:
				preview()
			case data.NavOpen && data.TreeWidth != nil:
				firstMax := max(FilesTreeMinWidth, width*FilesTreeMaxPercent/100)
				ui.Split(c, data.TreeWidth, tree, preview).
					Grow(1).FillHeight().
					SplitLimits(ui.SplitLimits{FirstMin: FilesTreeMinWidth, FirstMax: firstMax, SecondMin: FilesTreeMinWidth}).
					SplitReset(FilesTreeDefaultWidth)
			default:
				preview()
			}
		})
	})
}

// filesHeader is the panel toolbar (40-DIP on desktop, 48 on touch): the
// navigation toggle (a back-to-tree arrow in narrow preview mode on touch),
// then either the "Files" title or the open file's breadcrumb, with the
// partial-preview hint on desktop and the wrap/menu actions on touch.
func filesHeader(c *ui.Context, t *ui.Theme, data FilesPaneData, opts FilesPaneOptions) {
	touch := opts.Density == DensityComfortable
	barHeight := float32(FilesHeaderHeight)
	toggleSize := float32(FilesNavToggleSize)
	sideInset := float32(FilesNavInsetX)
	iconSize := float32(FilesTreeFileIconSize)
	if touch {
		barHeight = Space48
		toggleSize = PaneTouchTarget
		sideInset = Space4
		iconSize = Space16
	}
	bar := ui.Row(c.Key("files-header")).Height(barHeight).FillWidth().AlignItems(ui.Center).
		Background(t.Surface.Alpha(0.3)).
		BorderWidth(0, 0, Hairline, 0).BorderColor(t.Border.Alpha(0.5))
	bar.Children(func() {
		ui.Box(c).Width(sideInset).Height(barHeight)
		label := msg(c, "files.showNavigation", nil)
		if data.NavOpen {
			label = msg(c, "files.hideNavigation", nil)
		} else if data.Narrow && touch {
			label = msg(c, "files.backToTree", nil)
		}
		toggle := ui.ButtonBase(c.Key("files-nav-toggle")).
			Size(toggleSize, toggleSize).Radius(FilesActionRadius).Center().
			Label(label).Expanded(data.NavOpen)
		Tooltip(c, toggle, label)
		switch {
		case toggle.Pressed():
			toggle.Background(t.SurfacePressed)
		case toggle.Hovered():
			toggle.Background(t.SurfaceHover)
		}
		glyph := icons.Folders
		if data.Narrow && !data.NavOpen && touch {
			glyph = icons.ArrowLeft
		}
		toggle.Children(func() {
			ui.Icon(c, glyph).FontSize(iconSize).TextColor(t.Text)
		})
		if toggle.Clicked() && opts.OnToggleNav != nil {
			opts.OnToggleNav()
		}
		ui.Box(c).Width(sideInset).Height(barHeight)
		ui.Box(c).Width(Hairline).Height(FilesNavDividerHeight).Background(t.Border.Alpha(0.5))

		content := ui.Row(c.Key("files-header-content")).Grow(1).Shrink(1).Height(barHeight).
			AlignItems(ui.Center).Gap(FilesHeaderGap).
			Padding(0, FilesHeaderActionInset, 0, FilesHeaderInsetX).Clip()
		content.Children(func() {
			if data.Viewer == nil {
				ui.Text(c, msg(c, "sidepane.files", nil)).
					FontSize(14 * textScale(c)).TextColor(t.TextMuted).SingleLine()
				return
			}
			if touch {
				filesCompactBreadcrumb(c, t, data.Viewer)
			} else {
				filesBreadcrumb(c, t, data)
			}
			// On touch the preview body already ends with the partial banner;
			// repeating the long hint in the toolbar crowds the file name out.
			if data.Viewer.Partial && !touch {
				ui.Text(c, msg(c, "files.partialPreview", nil)).
					FontSize(12 * textScale(c)).TextColor(t.Warning).SingleLine().Shrink(0)
			}
			if !filesViewMenuAvailable(data.Viewer) {
				return
			}
			if !touch {
				filesViewMenu(c, t, data.Viewer, opts)
				return
			}
			// Plain code gets a one-tap wrap chip instead of hiding its only
			// view option behind an overflow menu; Markdown keeps the menu for
			// the rendered/source switch.
			if filesWrapAvailable(data.Viewer) {
				filesWrapButton(c, t, data.Viewer, opts)
			}
			if isMarkdownPath(data.Viewer.Path) {
				filesViewMenu(c, t, data.Viewer, opts)
			}
		})
	})
}

// filesCompactBreadcrumb is the touch header's file identity: only the icon
// and leaf name, so long workspace or parent paths never push the file name
// off a phone screen. The full path stays available in the tooltip.
func filesCompactBreadcrumb(c *ui.Context, t *ui.Theme, v *FileViewerData) {
	leaf := v.Name
	if leaf == "" {
		norm := strings.ReplaceAll(v.Path, "\\", "/")
		leaf = norm[strings.LastIndexByte(norm, '/')+1:]
	}
	crumb := ui.Row(c.Key("files-breadcrumb")).Grow(1).Shrink(1).MinWidth(0).
		AlignItems(ui.Center).Gap(Space6).Clip()
	Tooltip(c, crumb, v.Path)
	crumb.Children(func() {
		ui.Icon(c, fileTreeIcon(leaf)).FontSize(16 * textScale(c)).
			TextColor(t.TextMuted).Shrink(0)
		ui.Text(c, leaf).FontSize(14 * textScale(c)).TextColor(t.Text).
			SingleLine().Grow(1).Shrink(1).MinWidth(0)
	})
}

func filesWrapAvailable(v *FileViewerData) bool {
	return filesViewMenuAvailable(v) && (!isMarkdownPath(v.Path) || v.MarkdownSource)
}

func filesWrapButton(c *ui.Context, t *ui.Theme, v *FileViewerData, opts FilesPaneOptions) {
	label := msg(c, "files.wrapLines", nil)
	btn := ui.ButtonBase(c.Key("files-wrap-toggle")).Height(PaneTouchTarget).
		Padding(0, Space8).Radius(FilesActionRadius).AlignItems(ui.Center).
		Label(label).AccessSelected(v.Wrap)
	Tooltip(c, btn, label)
	switch {
	case v.Wrap, btn.Pressed():
		btn.Background(t.SurfacePressed)
	case btn.Hovered():
		btn.Background(t.SurfaceHover)
	}
	btn.Children(func() {
		color := t.TextMuted
		if v.Wrap {
			color = t.Text
		}
		ui.Text(c, msg(c, "files.wrapShort", nil)).
			FontSize(13 * textScale(c)).FontWeight(500).TextColor(color).SingleLine()
	})
	if btn.Clicked() && opts.OnToggleWrap != nil {
		opts.OnToggleWrap()
	}
}

// filesBreadcrumb names the open file from the workspace root: the root
// label, each parent directory, and the file with its icon, two DIPs apart.
func filesBreadcrumb(c *ui.Context, t *ui.Theme, data FilesPaneData) {
	segments := strings.Split(strings.ReplaceAll(data.Viewer.Path, "\\", "/"), "/")
	leaf := segments[len(segments)-1]
	if data.Viewer.Name != "" {
		leaf = data.Viewer.Name
	}
	parents := segments[:len(segments)-1]
	row := ui.Row(c.Key("files-breadcrumb")).Grow(1).Shrink(1).AlignItems(ui.Center).
		Gap(FilesBreadcrumbGap).Clip()
	row.Children(func() {
		root := data.WorkspaceTitle
		if root != "" {
			ui.Text(c, root).FontSize(14 * textScale(c)).TextColor(t.TextMuted).
				SingleLine().Shrink(0)
			ui.Icon(c, icons.ChevronRight).FontSize(FilesTreeFileIconSize).
				TextColor(TextSubtlest(t)).Shrink(0)
		}
		for _, segment := range parents {
			ui.Text(c, segment).FontSize(14 * textScale(c)).TextColor(t.TextMuted).
				SingleLine().Shrink(0)
			ui.Icon(c, icons.ChevronRight).FontSize(FilesTreeFileIconSize).
				TextColor(TextSubtlest(t)).Shrink(0)
		}
		leafRow := ui.Row(c).Gap(Space4).AlignItems(ui.Center).Shrink(1).Children(func() {
			ui.Icon(c, fileTreeIcon(leaf)).FontSize(14 * textScale(c)).
				TextColor(t.TextMuted).Shrink(0)
			ui.Text(c, leaf).FontSize(14 * textScale(c)).TextColor(t.Text).SingleLine()
		})
		_ = leafRow
	})
}

// isMarkdownPath reports whether the file is one of the reference's
// Markdown preview paths (.md or .markdown).
func isMarkdownPath(path string) bool {
	lower := strings.ToLower(path)
	return strings.HasSuffix(lower, ".md") || strings.HasSuffix(lower, ".markdown")
}

// filesViewMenuAvailable reports whether the view menu has anything to
// offer: plain text files can wrap, Markdown files can also switch preview
// and source; the states with no content keep the header bare.
func filesViewMenuAvailable(v *FileViewerData) bool {
	return v != nil && v.Error == "" && !v.Loading && !v.Binary && v.Text != ""
}

// filesViewMenu is the preview's view menu, the reference's Open-split
// view items exposed on their own because this client has no external open
// action: Markdown preview/source and the code wrap toggle.
func filesViewMenu(c *ui.Context, t *ui.Theme, v *FileViewerData, opts FilesPaneOptions) {
	touch := opts.Density == DensityComfortable
	markdownFile := isMarkdownPath(v.Path)
	menu := ui.MenuBase(c.Key("files-view-menu"), opts.ViewMenuOpen)
	trigger := menu.Trigger
	triggerSize := float32(FilesNavToggleSize)
	if touch {
		triggerSize = PaneTouchTarget
	}
	trigger.Size(triggerSize, triggerSize).Radius(FilesActionRadius).Center().
		Label(msg(c, "files.viewOptions", nil))
	Tooltip(c, trigger, msg(c, "files.viewOptions", nil))
	switch {
	case opts.ViewMenuOpen != nil && *opts.ViewMenuOpen:
		trigger.Background(t.SurfaceHover)
	case trigger.Pressed():
		trigger.Background(t.SurfacePressed)
	case trigger.Hovered():
		trigger.Background(t.SurfaceHover)
	}
	trigger.Children(func() {
		color := t.TextMuted
		if trigger.Hovered() || (opts.ViewMenuOpen != nil && *opts.ViewMenuOpen) {
			color = t.Text
		}
		ui.Icon(c, icons.Ellipsis).FontSize(FilesActionIconSize).TextColor(color)
	})
	menu.Popup(func(panel ui.Element) {
		MenuPanel(t, panel)
		DropdownPanelGap(panel)
		panel.Width(256).Padding(Space4)
		row := func(label string, icon *ui.SVG, chosen bool) ui.Element {
			item := menu.Item().Gap(FilesTreeRowGap).AlignItems(ui.Center).
				Padding(Space4, Space8).Radius(Space6).Label(label)
			if touch {
				item.Height(PaneTouchTarget)
			}
			if item.Highlighted() {
				item.Background(t.SurfaceHover)
			}
			item.Children(func() {
				if icon != nil {
					ui.Icon(c, icon).FontSize(16).TextColor(t.TextMuted).Shrink(0)
				}
				ui.Text(c, label).FontSize(14 * textScale(c)).TextColor(t.Text).
					Grow(1).SingleLine()
				if chosen {
					ui.Icon(c, icons.Check).FontSize(14).TextColor(t.Text).Shrink(0)
				}
			})
			return item
		}
		if markdownFile {
			ui.Row(c).Padding(Space4, Space8).Children(func() {
				ui.Text(c, msg(c, "files.markdownMode", nil)).
					FontSize(12 * textScale(c)).TextColor(t.TextMuted)
			})
			preview := row(msg(c, "files.markdownPreview", nil), icons.Eye, !v.MarkdownSource)
			if preview.Clicked() && opts.OnSetMarkdownSource != nil {
				opts.OnSetMarkdownSource(false)
			}
			source := row(msg(c, "files.markdownSource", nil), icons.FileText, v.MarkdownSource)
			if source.Clicked() && opts.OnSetMarkdownSource != nil {
				opts.OnSetMarkdownSource(true)
			}
			ui.Box(c).FillWidth().Height(Hairline).Background(t.Border).
				Margin(Space4, 0, Space4, 0)
		}
		if !markdownFile || v.MarkdownSource {
			wrap := row(msg(c, "files.wrapLines", nil), icons.FileText, v.Wrap)
			if wrap.Clicked() && opts.OnToggleWrap != nil {
				opts.OnToggleWrap()
			}
		}
	})
}

// filesTreePane builds the directory panel: search field, workspace heading
// with its actions, and the scrollable tree.
func filesTreePane(c *ui.Context, t *ui.Theme, data FilesPaneData, opts FilesPaneOptions) {
	pane := ui.Column(c.Key("files-tree-pane")).FillHeight().FillWidth()
	pane.Children(func() {
		filesSearchRow(c, t, opts)
		filesTreeTitleRow(c, t, data, opts)
		ui.Scroll(c.Key("files-tree-scroll")).Grow(1).Shrink(1).FillWidth().Children(func() {
			ui.Column(c).FillWidth().Padding(0, FilesTreeListInsetX, 0, FilesTreeListInsetX).Children(func() {
				query := ""
				if opts.Query != nil {
					query = strings.TrimSpace(*opts.Query)
				}
				rows := data.Rows
				if query != "" {
					rows = filterFileTreeRows(rows, query)
				}
				switch {
				case data.RootError != "":
					filesNotice(c, t, icons.CircleAlert, false, ui.RoleAlert,
						msg(c, "files.readFailed", nil), data.RootError)
				case data.RootLoading:
					filesNotice(c, t, nil, true, ui.RoleStatus,
						msg(c, "panel.loading", nil), "")
				case len(data.Rows) == 0:
					filesNotice(c, t, icons.Files, false, ui.RoleStatus,
						msg(c, "files.empty", nil), "")
				case len(rows) == 0:
					filesNotice(c, t, icons.Files, false, ui.RoleStatus,
						msg(c, "files.noResults", nil), "")
				default:
					for _, row := range rows {
						row := row
						wrapper := ui.Column(c.Key("files-row-wrap-"+row.Path)).
							FillWidth().Padding(0, FilesTreeRowInsetX, 0, FilesTreeRowInsetX)
						wrapper.Children(func() {
							filesTreeRow(c, t, row, row.Path == data.Selected, opts)
						})
					}
				}
			})
		})
	})
}

// filesSearchRow is the h-7 search field with its leading magnifier and
// trailing clear action while it holds text. The reference's standalone h-2
// spacer above the row is the row's top padding (FilesSearchInsetTop).
func filesSearchRow(c *ui.Context, t *ui.Theme, opts FilesPaneOptions) {
	touch := opts.Density == DensityComfortable
	searchHeight := float32(FilesSearchHeight)
	boxHeight := searchHeight
	clearSize := float32(FilesSearchClearSize)
	clearInset := float32(FilesSearchClearRight)
	clearMargin := float32(Space4)
	if touch {
		searchHeight = PaneTouchTarget
		// The hairline border takes 1 DIP from top and bottom inside the box.
		boxHeight = searchHeight + 2*Hairline
		clearSize = PaneTouchTarget
		clearMargin = 0
	}
	row := ui.Row(c.Key("files-search-row")).FillWidth().AlignItems(ui.Center).
		Padding(FilesSearchInsetTop, FilesTreeListInsetX, FilesTreeListInsetX, FilesTreeListInsetX)
	row.Children(func() {
		box := ui.Row(c.Key("files-search")).Grow(1).Height(boxHeight).
			Radius(FilesSearchRadius).BorderWidth(Hairline).Padding(0, clearInset, 0, FilesTreeRowPaddingLeft).
			AlignItems(ui.Center).Clip()
		box.Children(func() {
			ui.Icon(c, icons.Search).FontSize(FilesSearchIconSize).
				TextColor(TextSubtlest(t)).Shrink(0).MarginRight(Space6)
			input := ui.TextInputBase(c.Key("files-search-input"), opts.Query).
				Grow(1).Padding(0)
			if touch {
				input.Height(searchHeight)
			}
			input.
				Label(msg(c, "files.searchLabel", nil)).
				Placeholder(msg(c, "files.searchPlaceholder", nil))
			slot := ui.Row(c.Key("files-search-slot")).Size(clearSize, clearSize).
				Shrink(0).MarginLeft(clearMargin).Center()
			slot.Children(func() {
				query := ""
				if opts.Query != nil {
					query = *opts.Query
				}
				if query != "" {
					label := msg(c, "files.clearSearch", nil)
					clear := ui.ButtonBase(c.Key("files-search-clear")).
						Size(clearSize, clearSize).Radius(Space4).Center().
						Label(label)
					Tooltip(c, clear, label)
					switch {
					case clear.Pressed():
						clear.Background(t.SurfacePressed)
					case clear.Hovered():
						clear.Background(t.SurfaceHover)
					}
					clear.Children(func() {
						iconColor := TextSubtlest(t)
						if clear.Hovered() {
							iconColor = t.Text
						}
						ui.Icon(c, icons.Close).FontSize(12 * textScale(c)).TextColor(iconColor)
					})
					if clear.Clicked() {
						*opts.Query = ""
						c.Invalidate()
					}
				} else {
					ui.Box(c).Size(clearSize, clearSize)
				}
			})
			switch {
			case input.Focused():
				box.Background(InputSurface(t)).BorderColor(InputBorderFocused(t))
			case box.Hovered():
				box.Background(ui.Transparent).BorderColor(InputBorderHover(t))
			default:
				box.Background(ui.Transparent).BorderColor(t.Border)
			}
		})
	})
}

// filesTreeTitleRow names the workspace and carries the actions the panel
// can actually perform: copy the workspace path, and refresh the tree.
func filesTreeTitleRow(c *ui.Context, t *ui.Theme, data FilesPaneData, opts FilesPaneOptions) {
	touch := opts.Density == DensityComfortable
	actionSize := float32(FilesActionSize)
	titleSize := float32(14)
	if touch {
		actionSize = PaneTouchTarget
		titleSize = 16
	}
	row := ui.Row(c.Key("files-tree-head")).FillWidth().AlignItems(ui.Center).
		Padding(0, FilesTreeListInsetX, FilesTreeListInsetX, FilesTreeListInsetX)
	row.Children(func() {
		title := ui.Row(c.Key("files-tree-title")).Grow(1).Shrink(1).Clip().
			Padding(FilesToolbarTitleInsetY, FilesToolbarTitleInsetRight,
				FilesToolbarTitleInsetY, FilesToolbarTitleInsetLeft)
		title.Children(func() {
			ui.Text(c, data.WorkspaceTitle).
				FontSize(titleSize * textScale(c)).FontWeight(500).TextColor(TextSubtlest(t)).
				LineHeight(20.0 / 14.0).SingleLine().Grow(1)
		})

		actions := ui.Row(c.Key("files-tree-actions")).Shrink(0).AlignItems(ui.Center)
		actions.Children(func() {
			menu := ui.MenuBase(c.Key("files-more-menu"), opts.MenuOpen)
			trigger := menu.Trigger
			trigger.Size(actionSize, actionSize).Radius(FilesActionRadius).Center().
				Label(msg(c, "files.more", nil))
			Tooltip(c, trigger, msg(c, "files.more", nil))
			switch {
			case opts.MenuOpen != nil && *opts.MenuOpen:
				trigger.Background(t.SurfaceHover)
			case trigger.Pressed():
				trigger.Background(t.SurfacePressed)
			case trigger.Hovered():
				trigger.Background(t.SurfaceHover)
			}
			trigger.Children(func() {
				color := t.TextMuted
				if trigger.Hovered() || (opts.MenuOpen != nil && *opts.MenuOpen) {
					color = t.Text
				}
				ui.Icon(c, icons.Ellipsis).FontSize(FilesActionIconSize).TextColor(color)
			})
			menu.Popup(func(panel ui.Element) {
				MenuPanel(t, panel)
				DropdownPanelGap(panel)
				panel.Width(192).Padding(Space4)
				item := menu.Item().Gap(Space8).AlignItems(ui.Center).
					Padding(Space4, Space8).Radius(Space6).Label(msg(c, "files.copyPath", nil))
				if touch {
					item.Height(PaneTouchTarget)
				}
				if item.Highlighted() {
					item.Background(t.SurfaceHover)
				}
				item.Children(func() {
					ui.Icon(c, icons.Copy).FontSize(16).TextColor(t.TextMuted)
					ui.Text(c, msg(c, "files.copyPath", nil)).
						FontSize(14 * textScale(c)).TextColor(t.Text)
				})
				if item.Clicked() && data.WorkspaceRoot != "" {
					c.WriteClipboardThen(data.WorkspaceRoot, nil)
				}
			})

			refresh := ui.ButtonBase(c.Key("files-refresh")).
				Size(actionSize, actionSize).Radius(FilesActionRadius).Center().
				Label(msg(c, "files.refresh", nil)).
				Disabled(data.Refreshing)
			Tooltip(c, refresh, msg(c, "files.refresh", nil))
			switch {
			case refresh.Pressed():
				refresh.Background(t.SurfacePressed)
			case refresh.Hovered():
				refresh.Background(t.SurfaceHover)
			}
			refresh.Children(func() {
				color := t.TextMuted
				if refresh.Hovered() {
					color = t.Text
				}
				if data.Refreshing {
					filesSpinner(c, FilesActionIconSize, TextSubtlest(t), msg(c, "panel.loading", nil))
					return
				}
				ui.Icon(c, icons.RefreshCw).FontSize(FilesActionIconSize).TextColor(color)
			})
			if refresh.Clicked() && !data.Refreshing && opts.OnRefresh != nil {
				opts.OnRefresh()
			}
		})
	})
}

// filesTreeRow is one directory row (28-DIP on desktop, 44-DIP on touch):
// hierarchy rules behind it, the chevron or file icon, the name, and the
// loading or error mark at the trailing edge.
func filesTreeRow(c *ui.Context, t *ui.Theme, row FileTreeRow, selected bool, opts FilesPaneOptions) {
	touch := opts.Density == DensityComfortable
	rowHeight := float32(FilesTreeRowHeight)
	nameSize := float32(14)
	if touch {
		rowHeight = PaneTouchTarget
		nameSize = 16
	}
	if row.Kind == "link" {
		// The workspace files API lists symlinks but never follows them, so
		// the row is informational only.
		link := ui.Row(c.Key("file-link-"+row.Path)).FillWidth().Height(rowHeight).
			Radius(FilesTreeRowRadius).BorderWidth(Hairline).BorderColor(ui.Transparent).
			AlignItems(ui.Center).Gap(FilesTreeRowGap).
			Padding(0, FilesTreeRowPaddingRight, 0,
				float32(row.Depth)*FilesTreeIndent+FilesTreeRowPaddingLeft).
			Label(row.Path)
		Tooltip(c, link, row.Path)
		filesTreeGuides(link, row.Depth, t)
		link.Children(func() {
			ui.Icon(c, fileTreeIcon(row.Name)).FontSize(FilesTreeFileIconSize).
				TextColor(t.TextMuted).Shrink(0)
			nameRow := ui.Row(c).Gap(Space4).AlignItems(ui.Center).
				Grow(1).Shrink(1).Clip()
			nameRow.Children(func() {
				ui.Text(c, row.Name).FontSize(nameSize * textScale(c)).
					TextColor(t.TextMuted).SingleLine()
				ui.Text(c, "↝").FontSize(12 * textScale(c)).
					TextColor(TextSubtlest(t)).Shrink(0)
			})
		})
		return
	}
	el := ui.ButtonBase(c.Key("file-row-"+row.Path)).Role(ui.RoleTreeItem).
		FillWidth().Height(rowHeight).
		Radius(FilesTreeRowRadius).
		AlignItems(ui.Center).Gap(FilesTreeRowGap).
		Label(row.Path).AccessSelected(selected).
		Padding(0, FilesTreeRowPaddingRight, 0,
			float32(row.Depth)*FilesTreeIndent+FilesTreeRowPaddingLeft)
	Tooltip(c, el, row.Path)
	// Selection is a SurfacePressed fill, the session row's single-signal
	// state (COL-07): no outline box, so no hierarchy rule can cross it and
	// the fill reads uninterrupted.
	switch {
	case selected, el.Pressed():
		el.Background(t.SurfacePressed)
	case el.Hovered():
		el.Background(t.SurfaceHover)
	}
	if !selected {
		filesTreeGuides(el, row.Depth, t)
	}
	el.Children(func() {
		if row.Kind == "directory" {
			chevron := icons.ChevronRight
			if row.Expanded {
				chevron = icons.ChevronDown
			}
			box := ui.Row(c).Size(FilesTreeIconBox, FilesTreeIconBox).Shrink(0).Center()
			box.Children(func() {
				ui.Icon(c, chevron).FontSize(FilesTreeChevronSize).TextColor(TextSubtlest(t))
			})
		} else {
			ui.Icon(c, fileTreeIcon(row.Name)).FontSize(FilesTreeFileIconSize).
				TextColor(t.TextMuted).Shrink(0)
		}
		filesTreeName(c, t, row.Name, t.Text, nameSize)
		if row.Loading {
			filesSpinner(c, FilesTreeStatusSize, TextSubtlest(t), msg(c, "panel.loading", nil)).
				MarginLeft(FilesTreeStatusMargin)
		} else if row.Error != "" {
			mark := ui.Icon(c, icons.CircleAlert).FontSize(FilesTreeStatusSize).
				TextColor(t.Warning).Shrink(0).MarginLeft(FilesTreeStatusMargin)
			Tooltip(c, mark, row.Error)
		}
	})
	if el.Clicked() {
		if row.Kind == "directory" {
			if opts.OnToggleDirectory != nil {
				opts.OnToggleDirectory(row)
			}
		} else if opts.OnOpenFile != nil {
			opts.OnOpenFile(row)
		}
	}
}

// filesTreeGuides draws the reference's vertical hierarchy rules behind a
// row: one DIP wide at 16 + 12*level from the row's outer edge, extending a
// DIP above and below so adjacent rows join them.
func filesTreeGuides(el ui.Element, depth int, t *ui.Theme) {
	if depth <= 0 {
		return
	}
	el.Draw(func(p *ui.Painter, r ui.Rect) {
		for level := 0; level < depth; level++ {
			x := r.X + FilesGuideOffset + float32(level)*FilesGuidePitch
			p.Fill(ui.Rect{X: x, Y: r.Y - 1, W: 1, H: r.H + 2}, t.Border, 0)
		}
	})
}

// filesTreeName renders a row name, splitting compacted or search paths on
// "/" so the separators take the quieter foreground-subtlest tone.
func filesTreeName(c *ui.Context, t *ui.Theme, name string, color ui.Color, fontSize float32) {
	segments := strings.Split(name, "/")
	if len(segments) <= 1 {
		ui.Text(c, name).FontSize(fontSize * textScale(c)).TextColor(color).SingleLine().Grow(1)
		return
	}
	ui.Row(c).Gap(Space4).AlignItems(ui.Center).Grow(1).Shrink(1).Clip().Children(func() {
		for i, segment := range segments {
			if i > 0 {
				ui.Text(c, "/").FontSize(fontSize * textScale(c)).
					TextColor(TextSubtlest(t)).Shrink(0)
			}
			ui.Text(c, segment).FontSize(fontSize * textScale(c)).TextColor(color).SingleLine()
		}
	})
}

// filesNotice is the centered loading, empty, no-results, or root-error
// block: min-h-32, 8-DIP gaps, a 16-DIP mark, a medium title, and an
// optional description.
func filesNotice(c *ui.Context, t *ui.Theme, icon *ui.SVG, spinner bool, role ui.Role, title, description string) {
	notice := ui.Column(c.Key("files-notice")).FillWidth().
		MinHeight(FilesNoticeMinHeight).Justify(ui.Center).AlignItems(ui.Center).
		Gap(FilesNoticeGap).Padding(0, FilesNoticeInsetX, 0, FilesNoticeInsetX).
		Role(role).Label(title)
	notice.Children(func() {
		if spinner {
			filesSpinner(c, FilesNoticeIconSize, TextSubtlest(t), title)
		} else {
			ui.Icon(c, icon).FontSize(FilesNoticeIconSize).TextColor(TextSubtlest(t))
		}
		ui.Text(c, title).FontSize(14 * textScale(c)).FontWeight(500).
			TextColor(t.TextMuted).TextAlign(ui.Center)
		if description != "" {
			ui.Text(c, description).FontSize(14 * textScale(c)).
				TextColor(TextSubtlest(t)).TextAlign(ui.Center).Wrap()
		}
	})
}

// FilePreviewView renders one workspace file preview's body (loading, error,
// binary, and empty notices, line-numbered code, or rendered Markdown) without
// the Files tab's directory tree, for standalone file preview tabs.
func FilePreviewView(c *ui.Context, v FileViewerData) {
	filesPreviewPane(c, c.Theme(), FilesPaneData{Viewer: &v})
}

// WorkspaceFileTabPrefix marks a side pane tab kind for one workspace file
// preview; the remainder of the kind is the workspace-relative path.
const WorkspaceFileTabPrefix = "wfile:"

// WorkspaceFileTabKind names the file preview tab for one workspace-relative path.
func WorkspaceFileTabKind(relPath string) string {
	return WorkspaceFileTabPrefix + relPath
}

// WorkspaceFileTabPath reports the workspace-relative path a tab kind previews.
func WorkspaceFileTabPath(kind string) (string, bool) {
	if !strings.HasPrefix(kind, WorkspaceFileTabPrefix) {
		return "", false
	}
	p := strings.TrimPrefix(kind, WorkspaceFileTabPrefix)
	return p, p != ""
}

// filesPreviewPane renders the right-hand side: the reference's picker
// empty state, the preview states, or the open file's line-numbered text.
func filesPreviewPane(c *ui.Context, t *ui.Theme, data FilesPaneData) {
	if data.Viewer == nil {
		empty := ui.Column(c.Key("files-preview-empty")).FillWidth().FillHeight().
			Justify(ui.Center).AlignItems(ui.Center).
			Gap(FilesEmptyPreviewGap).Padding(FilesEmptyPreviewInset)
		empty.Children(func() {
			ui.Icon(c, icons.FolderOpen).FontSize(FilesEmptyPreviewIconSize).TextColor(t.TextMuted)
			ui.Text(c, msg(c, "files.emptyPreview", nil)).
				FontSize(14 * textScale(c)).TextColor(t.TextMuted).TextAlign(ui.Center)
		})
		return
	}
	v := data.Viewer
	state := func(text string, color ui.Color) {
		ui.Column(c.Key("files-preview-state")).Grow(1).FillWidth().
			Padding(FilesPreviewInset).Children(func() {
			ui.Text(c, text).FontSize(14 * textScale(c)).TextColor(color).Wrap()
		})
	}
	switch {
	case v.Error != "":
		state(v.Error, t.Danger)
		return
	case v.Loading && v.Text == "":
		state(msg(c, "files.loadingFile", nil), t.TextMuted)
		return
	case v.Binary:
		state(msg(c, "files.binary", nil), t.TextMuted)
		return
	case v.Text == "":
		state(msg(c, "files.emptyFile", nil), t.TextMuted)
		return
	}
	if v.Editor != nil {
		if v.Editor.FitContent {
			// FitContent hands scrolling to the enclosing native ui.Scroll,
			// so touch pans and flings run on the real scroll container.
			col := ui.Column(c.Key("files-editor-preview")).Grow(1).Shrink(1).FillWidth().FillHeight()
			col.Children(func() {
				scroll := ui.Scroll(c.Key("files-editor-native-scroll")).Grow(1).Shrink(1).FillWidth().FillHeight()
				scroll.Children(func() {
					editor.View(c, v.Editor).FillWidth()
				})
				if v.Partial {
					filesPartialBanner(c, t)
				}
			})
			return
		}
		col := ui.Column(c.Key("files-editor-preview")).Grow(1).Shrink(1).FillWidth().FillHeight()
		col.Children(func() {
			editor.View(c, v.Editor).Grow(1).Shrink(1).FillWidth().FillHeight()
			if v.Partial {
				filesPartialBanner(c, t)
			}
		})
		return
	}
	if isMarkdownPath(v.Path) && !v.MarkdownSource {
		filesMarkdownView(c, t, *v)
		return
	}
	filesCodeView(c, t, *v, v.Wrap)
}

// filesMarkdownView renders a Markdown file the way the reference's
// MarkdownPreviewContent does: a vertically scrolling, p-4 prose column,
// with the partial banner under it.
func filesMarkdownView(c *ui.Context, t *ui.Theme, v FileViewerData) {
	scroll := ui.Scroll(c.Key("files-markdown-scroll")).Grow(1).Shrink(1).FillWidth().FillHeight()
	scroll.Children(func() {
		ui.Column(c).FillWidth().Children(func() {
			pad := ui.Column(c.Key("files-markdown-body")).FillWidth().
				Padding(FilesEmptyPreviewInset)
			pad.Children(func() {
				opts := TranscriptMarkdown(c)
				markdown.View(c, v.Text, &opts)
			})
			if v.Partial {
				filesPartialBanner(c, t)
			}
		})
	})
}

// filesPartialBanner is the warning appended to a file cut at the 512 KB
// preview cap.
func filesPartialBanner(c *ui.Context, t *ui.Theme) {
	bannerRow := ui.Row(c.Key("files-partial-banner-wrap")).Shrink(0).
		Padding(FilesPreviewPartialMargin)
	bannerRow.Children(func() {
		banner := ui.Row(c.Key("files-partial-banner")).
			Gap(FilesPreviewPartialGap).AlignItems(ui.Center).
			Padding(FilesPreviewPaddingBlock, FilesPreviewPartialInset).
			Radius(FilesPreviewPartialRadius).
			Background(t.Warning.Alpha(0.3)).
			Role(ui.RoleStatus).Label(msg(c, "files.partialBanner", nil))
		banner.Children(func() {
			ui.Icon(c, icons.TriangleAlert).FontSize(FilesPreviewPartialIcon).
				TextColor(t.Warning).Shrink(0)
			ui.Text(c, msg(c, "files.partialBanner", nil)).
				FontSize(12 * textScale(c)).TextColor(t.Text).Wrap()
		})
	})
}

// filesCodeView renders the file as monospace lines with a right-aligned
// line-number gutter. Without wrapping the text is one layout per column
// over a two-way scroller; with wrapping each line is a row whose code
// column wraps inside the remaining width.
func filesCodeView(c *ui.Context, t *ui.Theme, v FileViewerData, wrap bool) {
	text := strings.ReplaceAll(v.Text, "\r\n", "\n")
	text = strings.TrimSuffix(text, "\n")
	lines := strings.Split(text, "\n")
	if len(lines) == 1 && lines[0] == "" {
		return
	}
	fs := float32(FilesPreviewFontSize) * textScale(c)
	lineHeight := float32(FilesPreviewLineHeight) / float32(FilesPreviewFontSize)
	charWidth := 0.6 * fs
	digits := len(strconv.Itoa(len(lines)))
	gutterWidth := float32(max(3, digits)+3) * charWidth
	if wrap {
		filesWrappedCodeView(c, t, v, lines, fs, lineHeight, charWidth, gutterWidth)
		return
	}
	numbers := make([]string, len(lines))
	for i := range lines {
		numbers[i] = strconv.Itoa(i + 1)
	}
	scroll := ui.ScrollBoth(c.Key("files-code-scroll")).Grow(1).Shrink(1).FillWidth().FillHeight()
	scroll.Children(func() {
		ui.Column(c).Padding(FilesPreviewPaddingBlock, 0, FilesPreviewPaddingBlock, 0).Children(func() {
			row := ui.Row(c.Key("files-code-row")).AlignItems(ui.Start).Shrink(0)
			row.Children(func() {
				ui.Text(c, strings.Join(numbers, "\n")).
					Font("monospace").FontSize(fs).LineHeight(lineHeight).
					TextColor(TextSubtlest(t)).NoWrap().TextAlign(ui.End).
					Width(gutterWidth).Shrink(0)
				codeWrap := ui.Row(c.Key("files-code-indent")).Shrink(0).
					Padding(0, charWidth, 0, 2*charWidth)
				codeWrap.Children(func() {
					ui.Text(c, text).
						Font("monospace").FontSize(fs).LineHeight(lineHeight).
						TextColor(t.Text).NoWrap().Selectable()
				})
			})
			if v.Partial {
				filesPartialBanner(c, t)
			}
		})
	})
}

// filesWrappedCodeView is the wrap-lines rendering: one row per line, the
// gutter number paired with its wrapped code column.
func filesWrappedCodeView(c *ui.Context, t *ui.Theme, v FileViewerData, lines []string,
	fs, lineHeight, charWidth, gutterWidth float32) {
	scroll := ui.Scroll(c.Key("files-code-scroll")).Grow(1).Shrink(1).FillWidth().FillHeight()
	scroll.Children(func() {
		ui.Column(c).FillWidth().Padding(FilesPreviewPaddingBlock, 0, FilesPreviewPaddingBlock, 0).Children(func() {
			for i, line := range lines {
				line := line
				row := ui.Row(c.Key("files-code-line-" + strconv.Itoa(i))).FillWidth().
					AlignItems(ui.Start).Shrink(0).MinHeight(fs * lineHeight)
				row.Children(func() {
					ui.Text(c, strconv.Itoa(i+1)).
						Font("monospace").FontSize(fs).LineHeight(lineHeight).
						TextColor(TextSubtlest(t)).NoWrap().TextAlign(ui.End).
						Width(gutterWidth).Shrink(0)
					codeWrap := ui.Row(c).Grow(1).Shrink(1).
						Padding(0, charWidth, 0, 2*charWidth)
					codeWrap.Children(func() {
						ui.Text(c, line).
							Font("monospace").FontSize(fs).LineHeight(lineHeight).
							TextColor(t.Text).Wrap().Selectable()
					})
				})
			}
			if v.Partial {
				filesPartialBanner(c, t)
			}
		})
	})
}

// filterFileTreeRows ports the reference's tree filter: matched rows survive
// with their ancestor directories and the descendants of matched
// directories, so a search never loses the row's place in the tree.
func filterFileTreeRows(rows []FileTreeRow, query string) []FileTreeRow {
	needle := strings.ToLower(strings.TrimSpace(query))
	if needle == "" {
		return rows
	}
	var matched []FileTreeRow
	for _, row := range rows {
		if strings.Contains(strings.ToLower(row.Name), needle) {
			matched = append(matched, row)
		}
	}
	if len(matched) == 0 {
		return nil
	}
	matchedPaths := make(map[string]bool, len(matched))
	for _, row := range matched {
		matchedPaths[row.Path] = true
	}
	out := make([]FileTreeRow, 0, len(rows))
	for _, row := range rows {
		if matchedPaths[row.Path] {
			out = append(out, row)
			continue
		}
		if row.Kind == "directory" && hasMatchedDescendant(row.Path, matched) {
			out = append(out, row)
			continue
		}
		if isBelowMatchedDirectory(row.Path, matched) {
			out = append(out, row)
		}
	}
	return out
}

func hasMatchedDescendant(dir string, matched []FileTreeRow) bool {
	prefix := dir + "/"
	for _, row := range matched {
		if strings.HasPrefix(row.Path, prefix) {
			return true
		}
	}
	return false
}

func isBelowMatchedDirectory(path string, matched []FileTreeRow) bool {
	for _, row := range matched {
		if row.Kind != "directory" {
			continue
		}
		if path == row.Path || strings.HasPrefix(path, row.Path+"/") {
			return true
		}
	}
	return false
}

// fileTreeIcon picks the vendored Lucide glyph for a file name. ZCode uses
// per-extension material icons; this client's icon system is Lucide only, so
// the semantic families map onto the closest Lucide file glyphs.
func fileTreeIcon(name string) *ui.SVG {
	lower := strings.ToLower(name)
	dot := strings.LastIndexByte(lower, '.')
	if dot < 0 {
		return icons.File
	}
	switch lower[dot:] {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".ico", ".svg":
		return icons.Image
	case ".mp4", ".mov", ".webm", ".mkv", ".avi":
		return icons.Video
	case ".mp3", ".wav", ".ogg", ".flac", ".m4a":
		return icons.AudioLines
	case ".md", ".markdown", ".txt", ".pdf", ".doc", ".docx", ".xls", ".xlsx",
		".ppt", ".pptx", ".json", ".jsonc", ".yaml", ".yml", ".toml", ".xml",
		".html", ".htm", ".css", ".scss", ".csv", ".log", ".env":
		return icons.FileText
	}
	return icons.File
}

// filesSpinner draws the reference's LoaderCircle mark: a 3/4 arc turning
// once per second over the row's quiet foreground, static when the desktop
// asks for reduced motion.
func filesSpinner(c *ui.Context, size float32, color ui.Color, label string) ui.Element {
	reduced := c.Preferences().ReduceMotion
	el := ui.Box(c).Size(size, size).Shrink(0).Role(ui.RoleProgress).
		Range(0, 1, -1).Label(label)
	el.Draw(func(p *ui.Painter, r ui.Rect) {
		stroke := max(1, size/12)
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		radius := (min(r.W, r.H) - stroke) / 2
		if radius <= 0 {
			return
		}
		const turn = 1000 * time.Millisecond
		phase := float32(0)
		if !reduced {
			phase = float32(p.Now().UnixMilli()%turn.Milliseconds()) / float32(turn.Milliseconds())
			p.AnimationFrameRate(30)
		}
		circumference := 2 * math.Pi * radius
		sweep := circumference * 0.75
		var arc ui.Path
		arc.Circle(cx, cy, radius).
			Cap(ui.RoundCap).
			Dash(phase*circumference, sweep, circumference-sweep)
		p.StrokePath(&arc, stroke, color)
	})
	return el
}
