package mobileui

import (
	"context"
	"errors"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

const (
	mobileWorkspaceSheetMaxDetent  = 0.92
	mobileWorkspaceSheetMaxWidth   = 560
	mobileWorkspaceFolderListCap   = 264
	mobileWorkspaceFolderPageCap   = 440
	mobileWorkspaceFolderRowHeight = 48
)

// openWorkspaceEditor opens the project sheet in one mode and, for the two
// folder forms, starts the picker — at the server's home for an add, at the
// project's current folder for a relocation.
func (m *Mobile) openWorkspaceEditor(mode string, workspace clientcore.Workspace) {
	switch mode {
	case "register", "create":
		m.openMobileProjectEditorCreate()
		return
	case "rename", "relocate", "edit":
		m.openMobileProjectEditorEdit(workspace)
		return
	}
	m.projectEditor = nil
	m.workspaceMode = mode
	m.workspaceEditorOpen = true
	m.workspaceTarget = workspace.ID
	m.workspaceRootDraft = workspace.Root
	m.workspaceNameDraft = workspace.Name
	m.workspaceErr = ""
	m.workspaceOverview = nil
	m.resetMobileWorkspaceBrowser()
}

// openWorkspaceAddPage pushes the Projects settings page's add page and
// starts the picker at the server's home.
func (m *Mobile) openWorkspaceAddPage() {
	if _, _, ok := m.activeServer(); !ok {
		return
	}
	m.openMobileProjectEditorPage()
	m.pushSettingsPath(workspaceFormRoutePath)
}

// closeWorkspaceAddPage pops the add page without saving and drops its draft.
func (m *Mobile) closeWorkspaceAddPage() {
	m.closeMobileProjectEditorPage()
	m.closeSettingsFormRoute()
}

// workspacePickerOpen reports whether a surface showing the folder picker is
// up: the project sheet, or the settings add page.
func (m *Mobile) workspacePickerOpen() bool {
	return m.workspaceEditorOpen || m.settingsRouterPath() == workspaceFormRoutePath
}

func (m *Mobile) resetMobileWorkspaceBrowser() {
	m.workspaceBrowseGen++
	m.workspaceOpenAfterClick = ""
	m.workspaceOpenNext = ""
	m.workspaceShowHidden = false
	m.workspaceBrowse = nil
	m.workspaceBrowseTarget = ""
	m.workspaceBrowseBusy = false
	m.workspaceBrowseError = ""
	// ListState is read by layout outside the build pass: the view resets it
	// on the build thread when workspaceFolderListReset is set.
	m.workspaceFolderListReset = true
}

func (m *Mobile) closeWorkspaceEditor() {
	if m.workspaceBusy {
		m.workspaceEditorOpen = true
		return
	}
	m.workspaceEditorOpen = false
	m.workspaceMode = ""
	m.projectEditor = nil
	m.workspaceErr = ""
	m.workspaceRootDraft = ""
	m.resetMobileWorkspaceBrowser()
}

func (m *Mobile) workspaceAddView(c *ui.Context) {
	if m.projectEditor == nil {
		m.openMobileProjectEditorPage()
	}
	draft := m.projectEditor
	title := msg(c, "project.editor.create", nil)
	if draft.Browsing {
		title = msg(c, "project.editor.browse", nil)
	} else if draft.Editing {
		title = msg(c, "project.editor.edit", nil)
	}
	backLabel := msg(c, "common.back", nil)
	browseReq := false
	ui.Column(c.Key("workspace-add-page")).Fill().Background(c.Theme().Background).Children(func() {
		m.pageTitleBar(c, title, func() {
			if clientui.QuietIcon(c, "workspace-add-back", backLabel, backLabel, icons.ArrowLeft,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				if draft.Browsing {
					draft.Browsing = false
				} else {
					m.closeWorkspaceAddPage()
				}
			}
		}, nil)
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).Padding(4, 16, 24, 16).FillWidth().Children(func() {
				if draft.Browsing {
					m.mobileWorkspaceBrowser(c, mobileWorkspaceFolderPageCap)
				} else {
					browseReq = clientui.ProjectEditorFormBody(c, clientui.ProjectEditorFormOptions{
						KeyPrefix: "mobile-project-editor-page", Draft: draft, Touch: true,
					})
				}
			})
		})
		footer := ui.Column(c).FillWidth().Padding(8, 16, 16, 16).Shrink(0)
		footer.Children(func() {
			m.mobileProjectEditorFooter(c, "mobile-ws-page", draft, draft.Browsing, func(action string) {
				m.handleMobileProjectEditorAction(draft, action)
			})
		})
	})
	if browseReq {
		m.startMobileProjectEditorBrowse()
	}
}

// workspaceManagementSheet is the project form's bottom sheet (DESIGN.md
// §2.3, P2, LAY-05): one task title, a scrollable body sized to its content,
// and a fixed footer holding the single primary action and Cancel.
func (m *Mobile) workspaceManagementSheet(c *ui.Context) {
	if m.workspaceEditorOpen {
		// A double-tap's open starts on the pass after the tap's click was
		// consumed, never mid-build: swapping the list mid-frame would skip
		// MyGo's end-of-pass click reset and hand the click to the new row.
		if path := m.workspaceOpenNext; path != "" {
			m.workspaceOpenNext = ""
			m.browseMobileWorkspaceDirectories(path)
		}
		m.lastOpenSheetMode = m.workspaceMode
		m.lastOpenSheetDraft = m.projectEditor
		m.lastOpenSheetTarget = m.workspaceTarget
	}
	// closeWorkspaceEditor clears mode/draft immediately so state resets are
	// observable at once; while FitContent slides out, keep rendering the last
	// open frame's snapshot so body height, label and detent never jump into an
	// empty dialog mid-transition.
	mode := m.workspaceMode
	draft := m.projectEditor
	target := m.workspaceTarget
	if !m.workspaceEditorOpen && m.lastOpenSheetMode != "" {
		mode = m.lastOpenSheetMode
		draft = m.lastOpenSheetDraft
		target = m.lastOpenSheetTarget
	}
	t := c.Theme()
	scale := clientui.TextScale(c)
	title, hint := m.mobileWorkspaceSheetCopy(c, mode, draft, target)
	browseSheetReq := false
	clientui.MobileSheet(c, &m.workspaceEditorOpen, clientui.MobileSheetOptions{
		FitContent: true,
		MaxDetent:  mobileWorkspaceSheetMaxDetent,
		MaxWidth:   mobileWorkspaceSheetMaxWidth,
		Label:      title,
	}, func() {
		ui.Column(c.Key("mobile-workspace-sheet")).FillWidth().Children(func() {
			header := ui.Column(c.Key("mobile-workspace-header")).FillWidth().Padding(4, 16, 12, 16).Gap(4).Shrink(0)
			header.Children(func() {
				ui.Text(c, title).FontSize(20 * scale).FontWeight(600).Role(ui.RoleHeading).Level(2)
				if hint != "" {
					ui.Text(c, hint).FontSize(13 * scale).TextColor(t.TextMuted).LineHeight(1.45)
				}
			})
			// MyGo clamps an ancestor's MaxHeight after its children's flex
			// layout, so the scroll body is bounded by the measured header and
			// footer rather than by flex shrink alone.
			headerH, footerH := m.workspaceHeaderH, m.workspaceFooterH
			if headerH <= 0 {
				headerH = 96 * scale
			}
			if footerH <= 0 {
				footerH = 124 * scale
			}
			bodyCap := max(64, clientui.MobileSheetMaxContentHeight(c, mobileWorkspaceSheetMaxDetent)-headerH-footerH)
			ui.Scroll(c.Key("mobile-workspace-body")).FillWidth().MaxHeight(bodyCap).Children(func() {
				ui.Column(c).FillWidth().Padding(0, 16).Gap(12).Children(func() {
					switch mode {
					case "create", "edit":
						if draft != nil && draft.Browsing {
							m.mobileWorkspaceBrowser(c, mobileWorkspaceFolderListCap)
						} else if draft != nil {
							if m.workspaceEditorOpen {
								browseSheetReq = clientui.ProjectEditorFormBody(c, clientui.ProjectEditorFormOptions{
									KeyPrefix: "mobile-project-editor-sheet", Draft: draft, Touch: true,
								})
							}
						}
					case "delete":
						m.mobileWorkspaceDeleteForm(c)
					case "overview":
						m.mobileWorkspaceOverviewView(c)
					}
				})
			})
			footer := ui.Column(c.Key("mobile-workspace-footer")).FillWidth().Padding(12, 16, 16, 16).Gap(8).Shrink(0)
			footer.Children(func() {
				m.mobileWorkspaceFooter(c, mode, draft)
			})
			if h := header.LayoutBounds().H; h > 0 && h != m.workspaceHeaderH {
				m.workspaceHeaderH = h
				c.AnimationFrame()
			}
			if h := footer.LayoutBounds().H; h > 0 && h != m.workspaceFooterH {
				m.workspaceFooterH = h
				c.AnimationFrame()
			}
		})
	})
	if browseSheetReq {
		m.startMobileProjectEditorBrowse()
	}
	// The sheet went away by a drag, a tap outside or back: the editor's
	// mode and any in-flight browse close with it.
	if !m.workspaceEditorOpen && m.workspaceMode != "" {
		m.closeWorkspaceEditor()
	}
}

func (m *Mobile) mobileWorkspaceSheetCopy(c *ui.Context, mode string, draft *clientui.ProjectEditorDraft, target clientcore.ID) (title, hint string) {
	workspace, hasWorkspace := m.mobileWorkspace(target)
	switch mode {
	case "create":
		if draft != nil && draft.Browsing {
			return msg(c, "project.editor.browse", nil), ""
		}
		return msg(c, "project.editor.create", nil), ""
	case "edit":
		if draft != nil && draft.Browsing {
			return msg(c, "project.editor.browse", nil), ""
		}
		return msg(c, "project.editor.edit", nil), ""
	case "delete":
		if hasWorkspace {
			return msg(c, "settings.workspaces.deleteTitle", map[string]any{"name": workspace.Name}),
				msg(c, "settings.workspaces.deleteBody", nil)
		}
		return msg(c, "common.delete", nil), ""
	case "overview":
		if hasWorkspace {
			return workspace.Name, msg(c, "settings.workspaces.details", nil)
		}
		return msg(c, "settings.workspaces.details", nil), ""
	}
	return "", ""
}

func (m *Mobile) mobileWorkspaceDeleteForm(c *ui.Context) {
	if m.workspaceErr != "" {
		ui.Text(c, m.workspaceErr).FontSize(13 * clientui.TextScale(c)).TextColor(c.Theme().Danger).Role(ui.RoleAlert)
	}
}

func (m *Mobile) mobileWorkspaceFooter(c *ui.Context, mode string, draft *clientui.ProjectEditorDraft) {
	t := c.Theme()
	scale := clientui.TextScale(c)
	switch mode {
	case "overview":
		if ui.Button(c.Key("mobile-workspace-close"), msg(c, "common.close", nil)).
			MinHeight(44).Padding(6, 16).Radius(8).FillWidth().FontSize(16 * scale).
			Background(t.Surface).TextColor(t.Text).Clicked() {
			m.closeWorkspaceEditor()
		}
	case "create", "edit":
		if draft != nil {
			if !m.workspaceEditorOpen {
				return
			}
			m.mobileProjectEditorFooter(c, "mobile-ws-sheet", draft, draft.Browsing, func(action string) {
				m.handleMobileProjectEditorAction(draft, action)
			})
		}
	case "delete":
		primary := ui.Button(c.Key("mobile-workspace-submit"), msg(c, "common.delete", nil)).
			MinHeight(44).Padding(6, 16).Radius(8).FillWidth().FontSize(16 * scale).
			Background(t.Surface).TextColor(t.Danger).Disabled(m.workspaceBusy)
		if primary.Clicked() {
			m.deleteMobileWorkspace()
		}
		if ui.Button(c.Key("mobile-workspace-cancel"), msg(c, "common.cancel", nil)).
			MinHeight(44).Padding(6, 16).Radius(8).FillWidth().FontSize(16 * scale).
			Background(t.Surface).TextColor(t.Text).Disabled(m.workspaceBusy).Clicked() {
			m.closeWorkspaceEditor()
		}
	}
}

// mobileWorkspaceBrowser browses the server's folders: the current folder
// as read-only text between Up and Home on the left and the hidden-folder
// toggle on the right, above a virtualized touch list (PERF-02) capped at
// listCap DIPs.
func (m *Mobile) mobileWorkspaceBrowser(c *ui.Context, listCap float32) {
	t := c.Theme()
	scale := clientui.TextScale(c)
	listing := m.workspaceBrowse
	ui.Column(c.Key("mobile-workspace-browser")).FillWidth().Gap(4).
		Padding(4).Background(t.Surface).BorderWidth(1).BorderColor(t.Border).Radius(8).Children(func() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			if listing != nil {
				if parent, ok := listing.Parent.Get(); ok {
					upLabel := msg(c, "settings.workspaces.parentFolder", nil)
					if clientui.QuietIcon(c, "mobile-ws-up", upLabel, upLabel, icons.ArrowUp,
						clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
						m.browseMobileWorkspaceDirectories(parent)
					}
				}
				if listing.Home != "" && listing.Path != listing.Home {
					homeLabel := msg(c, "settings.workspaces.homeFolder", nil)
					if clientui.QuietIcon(c, "mobile-ws-home", homeLabel, homeLabel, icons.House,
						clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
						m.browseMobileWorkspaceDirectories(listing.Home)
					}
				}
			}
			if listing != nil && listing.Path != "" {
				current := listing.Path
				pathText := ui.Text(c, current).Font("monospace").FontSize(13 * scale).
					TextColor(t.TextMuted).Grow(1).SingleLine().TruncateMiddle()
				clientui.Tooltip(c, pathText, current)
			} else {
				ui.Spacer(c)
			}
			hiddenLabel := msg(c, "settings.workspaces.showHidden", nil)
			hiddenIcon := icons.EyeOff
			if m.workspaceShowHidden {
				hiddenLabel = msg(c, "settings.workspaces.hideHidden", nil)
				hiddenIcon = icons.Eye
			}
			if clientui.QuietIcon(c, "mobile-ws-hidden", hiddenLabel, hiddenLabel, hiddenIcon,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.workspaceShowHidden = !m.workspaceShowHidden
			}
		})
		m.mobileWorkspaceBrowserBody(c, listing, listCap)
		if listing != nil && listing.Truncated {
			ui.Text(c, msg(c, "settings.workspaces.truncated", nil)).FontSize(13*scale).
				TextColor(t.TextMuted).Padding(4, 8)
		}
	})
	// The choice under the list — the opened folder, or the row the user
	// tapped — named in text, the desktop form's line: with no path field,
	// this is where the folder about to be added reads from.
	ui.Text(c, msg(c, "settings.workspaces.selectedFolder", nil)).FontSize(13 * scale).TextColor(t.TextMuted)
	if chosen := m.workspaceRootDraft; chosen != "" {
		ui.Text(c, chosen).Font("monospace").FontSize(13 * scale).TextColor(t.Text)
	} else {
		ui.Text(c, msg(c, "settings.workspaces.noSelection", nil)).FontSize(13 * scale).TextColor(t.TextMuted)
	}
}

func (m *Mobile) mobileWorkspaceBrowserBody(c *ui.Context, listing *clientcore.ServerDirectoryList, listCap float32) {
	t := c.Theme()
	scale := clientui.TextScale(c)
	if m.workspaceFolderListReset {
		m.workspaceFolderListReset = false
		m.workspaceFolderList = ui.ListState{}
		m.workspaceFolderSelected = -1
	}
	visible := visibleMobileWorkspaceEntries(listing, m.workspaceShowHidden)
	switch {
	case m.workspaceBrowseBusy:
		ui.Text(c, msg(c, "settings.workspaces.loading", nil)).FontSize(13*scale).
			TextColor(t.TextMuted).Padding(12, 8).Role(ui.RoleStatus)
	case m.workspaceBrowseError != "":
		target := m.workspaceBrowseTarget
		if target == "" {
			target = msg(c, "settings.workspaces.serverHome", nil)
		}
		ui.Column(c).FillWidth().Padding(8).Gap(8).Children(func() {
			ui.Text(c, msg(c, "settings.workspaces.loadFailed", map[string]any{"path": target})).
				FontSize(13 * scale).TextColor(t.Danger).Role(ui.RoleAlert)
			ui.Text(c, m.workspaceBrowseError).FontSize(13 * scale).TextColor(t.TextMuted)
			if ui.Button(c.Key("mobile-ws-retry"), msg(c, "settings.workspaces.retry", nil)).
				MinHeight(44).Padding(6, 12).Radius(8).FontSize(16 * scale).Clicked() {
				m.browseMobileWorkspaceDirectories(m.workspaceBrowseTarget)
			}
		})
	case listing != nil && len(visible) == 0:
		hiddenOnly := false
		for _, entry := range listing.Items {
			if strings.HasPrefix(entry.Name, ".") {
				hiddenOnly = true
				break
			}
		}
		if hiddenOnly && !m.workspaceShowHidden {
			ui.Column(c).FillWidth().Padding(8).Gap(8).AlignItems(ui.Start).Children(func() {
				ui.Text(c, msg(c, "settings.workspaces.hiddenOnly", nil)).FontSize(13 * scale).TextColor(t.TextMuted)
				if ui.Button(c.Key("mobile-ws-show-hidden"), msg(c, "settings.workspaces.showHidden", nil)).
					MinHeight(44).Padding(6, 12).Radius(8).FontSize(16 * scale).Clicked() {
					m.workspaceShowHidden = true
				}
			})
			return
		}
		ui.Text(c, msg(c, "settings.workspaces.emptyFolder", nil)).FontSize(13*scale).
			TextColor(t.TextMuted).Padding(12, 8)
	case listing != nil:
		m.workspaceFolderList.Key = func(i int) any { return visible[i].Path }
		m.workspaceFolderList.Label = func(i int) string { return visible[i].Name }
		m.workspaceFolderList.Selected = &m.workspaceFolderSelected
		m.workspaceFolderList.SelectionColor = t.SurfacePressed
		height := min(float32(len(visible))*mobileWorkspaceFolderRowHeight+float32(len(visible)-1)*4, listCap)
		folders := ui.List(c.Key("mobile-workspace-folders"), &m.workspaceFolderList, len(visible)).
			FillWidth().Height(height).Gap(4).
			Label(msg(c, "settings.workspaces.folders", nil))
		folders.Rows(func(row ui.ListRow) {
			m.mobileWorkspaceFolderRow(row.Context, visible[row.Index])
		})
		if folders.Changed() && m.workspaceFolderSelected >= 0 && m.workspaceFolderSelected < len(visible) {
			m.workspaceRootDraft = visible[m.workspaceFolderSelected].Path
			m.workspaceErr = ""
		}
		if folders.Submitted() && m.workspaceFolderSelected >= 0 && m.workspaceFolderSelected < len(visible) {
			m.browseMobileWorkspaceDirectories(visible[m.workspaceFolderSelected].Path)
		}
	}
}

// mobileWorkspaceFolderRow takes a folder on a single tap (it becomes the
// sheet's choice) and enters it on a double tap or from its trailing chevron.
func (m *Mobile) mobileWorkspaceFolderRow(c *ui.Context, entry clientcore.ServerDirectoryEntry) {
	t := c.Theme()
	scale := clientui.TextScale(c)
	selected := entry.Path == m.workspaceRootDraft
	// Height, not MinHeight: the list's viewport is sized from the fixed
	// mobileWorkspaceFolderRowHeight per row, so a font whose line box needs
	// a hair more must not grow the row past the viewport and clip the
	// trailing open action below the 44-DIP touch target.
	row := ui.Row(c.Key("mobile-dir-"+entry.Path)).FillWidth().Height(mobileWorkspaceFolderRowHeight).
		AlignItems(ui.Center).Gap(8).Padding(0, 8, 0, 4).Radius(8)
	if selected {
		row.Background(t.SurfacePressed)
	}
	row.Children(func() {
		pick := ui.ButtonBase(c.Key("mobile-dir-pick-" + entry.Path)).Grow(1).Height(44).
			AlignItems(ui.Center).Gap(8).Padding(4).Radius(8).Label(entry.Name)
		if pick.Pressed() {
			pick.Background(t.SurfacePressed)
		} else if pick.Hovered() && !selected {
			pick.Background(t.SurfaceHover)
		}
		pick.Children(func() {
			ui.Icon(c, icons.Folder).FontSize(20).TextColor(t.TextMuted)
			ui.Text(c, entry.Name).FontSize(16 * scale).Grow(1).SingleLine()
		})
		// DoubleClicked fires on pointer-down, and PointerUp's click is only
		// delivered to Clicked on the frame after the release. Note the double
		// tap on pointer-up and open once Clicked has consumed that release,
		// so the swapped-in rows never inherit the second tap's click.
		pick.HandleInput(func(ev ui.InputEvent) bool {
			if ev.Kind == ui.InputPointerUp && ev.Clicks >= 2 && !ev.Canceled {
				m.workspaceOpenAfterClick = entry.Path
			}
			return false
		})
		if pick.Clicked() {
			m.workspaceRootDraft = entry.Path
			m.workspaceFolderSelected = -1
			m.workspaceErr = ""
			if m.workspaceOpenAfterClick == entry.Path {
				m.workspaceOpenAfterClick = ""
				m.workspaceOpenNext = entry.Path
				c.AnimationFrame()
			}
		}
		openLabel := msg(c, "settings.workspaces.openFolderNamed", map[string]any{"name": entry.Name})
		if clientui.QuietIcon(c, "mobile-dir-open-"+entry.Path, openLabel, openLabel, icons.ChevronRight,
			clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
			m.browseMobileWorkspaceDirectories(entry.Path)
		}
	})
}

func visibleMobileWorkspaceEntries(listing *clientcore.ServerDirectoryList, showHidden bool) []clientcore.ServerDirectoryEntry {
	if listing == nil {
		return nil
	}
	out := make([]clientcore.ServerDirectoryEntry, 0, len(listing.Items))
	for _, entry := range listing.Items {
		if !showHidden && strings.HasPrefix(entry.Name, ".") {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func (m *Mobile) mobileWorkspaceOverviewView(c *ui.Context) {
	t := c.Theme()
	workspace, ok := m.mobileWorkspace(m.workspaceTarget)
	if !ok {
		m.closeWorkspaceEditor()
		return
	}
	m.mu.Lock()
	overviewFetching := m.workspaceOverviewGate.InFlight
	m.mu.Unlock()
	if !m.workspaceBusy {
		m.refreshMobileWorkspaceOverview()
	}
	scale := clientui.TextScale(c)
	ui.Column(c).FillWidth().Gap(12).Children(func() {
		if overview := m.workspaceOverview; overview != nil {
			ui.Text(c, msg(c, "settings.workspaces.summary", map[string]any{
				"sessions": overview.Sessions, "active": overview.ActiveExecutions,
				"jobs": overview.Jobs, "ptys": overview.Ptys, "worktrees": overview.Worktrees,
			})).FontSize(13 * scale).TextColor(t.TextMuted)
		} else if m.workspaceBusy || overviewFetching {
			ui.Text(c, msg(c, "settings.workspaces.loading", nil)).FontSize(13 * scale).
				TextColor(t.TextMuted).Role(ui.RoleStatus)
		}
		if m.workspaceErr != "" {
			ui.Text(c, m.workspaceErr).FontSize(13 * scale).TextColor(t.Danger).Role(ui.RoleAlert)
		}
		ui.Column(c).FillWidth().Gap(4).Children(func() {
			mobileWorkspaceOverviewAction(c, "mobile-ws-open-sessions", msg(c, "mobile.ws.openSessions", nil), icons.ChevronRight, false, func() {
				m.closeWorkspaceEditor()
				m.pushRoute(route{kind: routeSessions, workspace: workspace.ID})
			})
			mobileWorkspaceOverviewAction(c, "mobile-ws-edit", msg(c, "project.editor.edit", nil), icons.Pencil, false, func() {
				m.openMobileProjectEditorEdit(workspace)
			})
			mobileWorkspaceOverviewAction(c, "mobile-ws-delete", msg(c, "common.delete", nil), icons.Trash, true, func() {
				m.openWorkspaceEditor("delete", workspace)
			})
		})
	})
}

func mobileWorkspaceOverviewAction(c *ui.Context, key, label string, icon *ui.SVG, danger bool, onTap func()) {
	t := c.Theme()
	color := t.Text
	if danger {
		color = t.Danger
	}
	row := ui.ButtonBase(c.Key(key)).FillWidth().MinHeight(44).Padding(6, 12).Gap(8).
		AlignItems(ui.Center).Radius(8).Label(label)
	if row.Pressed() {
		row.Background(t.SurfacePressed)
	} else if row.Hovered() {
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		ui.Icon(c, icon).FontSize(20).TextColor(t.TextMuted)
		ui.Text(c, label).FontSize(16 * clientui.TextScale(c)).TextColor(color).Grow(1).SingleLine()
	})
	if row.Clicked() {
		onTap()
	}
}

func (m *Mobile) deleteMobileWorkspace() {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	workspaceID := m.workspaceTarget
	m.workspaceBusy = true
	m.workspaceErr = ""
	go func() {
		err := server.Connection().DeleteWorkspace(context.Background(), workspaceID)
		m.onMain(func() {
			m.workspaceBusy = false
			if err != nil {
				m.workspaceErr = msgNow("settings.workspaces.deleteFailed", map[string]any{"error": mobileWorkspaceErrorText(err)})
				return
			}
			m.workspaceMode = ""
			m.workspaceOverview = nil
			m.mu.Lock()
			m.activeSessionID = ""
			m.mu.Unlock()
			delete(m.drafts, string(workspaceID))
			for _, summary := range server.Summaries() {
				if summary.WorkspaceID == workspaceID {
					delete(m.titleHints, string(summary.ID))
				}
			}
			m.composer.Reset()
			m.closeWorkspaceEditor()
			m.queueSessionsNav("reset", sessionsRootPath)
			m.saveNavigation()
		})
	}()
}

func (m *Mobile) refreshMobileWorkspaceOverview() {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	m.mu.Lock()
	workspaceID := m.workspaceTarget
	gate, tok, start := m.workspaceOverviewGate.Begin(server.WorkspaceStamp())
	if !start {
		m.mu.Unlock()
		return
	}
	m.workspaceOverviewGate = gate
	m.mu.Unlock()
	go func() {
		overview, err := server.Connection().WorkspaceOverview(context.Background(), workspaceID)
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			g, apply := m.workspaceOverviewGate.Done(tok)
			m.workspaceOverviewGate = g
			if !apply || m.workspaceTarget != workspaceID {
				return
			}
			if err != nil {
				if m.workspaceOverview == nil {
					m.workspaceErr = msgNow("settings.workspaces.overviewFailed", map[string]any{"error": mobileWorkspaceErrorText(err)})
				}
			} else {
				m.workspaceErr = ""
				m.workspaceOverview = overview
			}
		})
	}()
}

// browseMobileWorkspaceDirectories asks the server for one folder's
// subfolders; an empty path is the server's home. The opened folder becomes
// the chosen one, and a reply is dropped when a newer browse superseded it
// or no surface showing the picker is up.
func (m *Mobile) browseMobileWorkspaceDirectories(path string) {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	m.workspaceBrowseGen++
	gen := m.workspaceBrowseGen
	m.workspaceBrowseBusy = true
	m.workspaceBrowseError = ""
	m.workspaceBrowseTarget = path
	go func() {
		listing, err := server.Connection().ServerDirectories(context.Background(), path)
		m.onMain(func() {
			if gen != m.workspaceBrowseGen || !m.workspacePickerOpen() {
				return
			}
			m.workspaceBrowseBusy = false
			if err != nil {
				m.workspaceBrowseError = mobileWorkspaceErrorText(err)
				return
			}
			m.workspaceBrowseError = ""
			m.workspaceBrowse = listing
			m.workspaceBrowseTarget = listing.Path
			m.workspaceRootDraft = listing.Path
			m.workspaceFolderListReset = true
		})
	}()
}

// mobileWorkspaceErrorText keeps the server's reason without the transport's
// prefix, so the form's inline error says what actually failed (CPY-04).
func mobileWorkspaceErrorText(err error) string {
	var apiErr *clientkit.APIError
	if errors.As(err, &apiErr) && apiErr.Message != "" {
		return apiErr.Message
	}
	return err.Error()
}

func (m *Mobile) mobileWorkspace(id clientcore.ID) (clientcore.Workspace, bool) {
	server, _, ok := m.activeServer()
	if !ok {
		return clientcore.Workspace{}, false
	}
	for _, workspace := range server.Workspaces() {
		if workspace.ID == id {
			return workspace, true
		}
	}
	return clientcore.Workspace{}, false
}
