package mobileui

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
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
	mobileWorkspaceFolderRowHeight = 48
)

func (m *Mobile) openWorkspaceEditor(mode string, workspace clientcore.Workspace) {
	m.workspaceMode = mode
	m.workspaceEditorOpen = true
	m.workspaceTarget = workspace.ID
	m.workspaceRootDraft = workspace.Root
	m.workspaceNameDraft = workspace.Name
	m.workspaceErr = ""
	m.workspaceOverview = nil
	m.resetMobileWorkspaceBrowser()
}

func (m *Mobile) resetMobileWorkspaceBrowser() {
	m.workspaceBrowseGen++
	m.workspaceOpenAfterClick = ""
	m.workspaceOpenNext = ""
	m.workspaceBrowseOpen = false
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
		// A mutation in flight keeps the sheet up so its outcome is seen.
		m.workspaceEditorOpen = true
		return
	}
	m.workspaceEditorOpen = false
	m.workspaceMode = ""
	m.workspaceErr = ""
	m.resetMobileWorkspaceBrowser()
}

func (m *Mobile) cancelMobileWorkspaceEditor() {
	if m.workspaceMode != "register" && m.workspaceTarget != "" {
		if workspace, ok := m.mobileWorkspace(m.workspaceTarget); ok {
			m.openWorkspaceEditor("overview", workspace)
			return
		}
	}
	m.closeWorkspaceEditor()
}

// workspaceManagementSheet is the project form's bottom sheet (DESIGN.md
// §2.3, P2, LAY-05): one task title, a scrollable body sized to its content,
// and a fixed footer holding the single primary action and Cancel.
func (m *Mobile) workspaceManagementSheet(c *ui.Context) {
	// A double-tap's open starts on the pass after the tap's click was
	// consumed, never mid-build: swapping the list mid-frame would skip
	// MyGo's end-of-pass click reset and hand the click to the new row.
	if path := m.workspaceOpenNext; path != "" {
		m.workspaceOpenNext = ""
		m.browseMobileWorkspaceDirectories(path)
	}
	t := c.Theme()
	scale := clientui.TextScale(c)
	title, hint := m.mobileWorkspaceSheetCopy(c)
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
					switch m.workspaceMode {
					case "register", "relocate":
						m.mobileWorkspaceFolderForm(c)
					case "rename":
						m.mobileWorkspaceRenameForm(c)
					case "delete":
						m.mobileWorkspaceDeleteForm(c)
					case "overview":
						m.mobileWorkspaceOverviewView(c)
					}
				})
			})
			footer := ui.Column(c.Key("mobile-workspace-footer")).FillWidth().Padding(12, 16, 16, 16).Gap(8).Shrink(0)
			footer.Children(func() {
				m.mobileWorkspaceFooter(c)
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
	// The sheet went away by a drag, a tap outside or back: the editor's
	// mode and any in-flight browse close with it.
	if !m.workspaceEditorOpen && m.workspaceMode != "" {
		m.closeWorkspaceEditor()
	}
}

func (m *Mobile) mobileWorkspaceSheetCopy(c *ui.Context) (title, hint string) {
	workspace, hasWorkspace := m.mobileWorkspace(m.workspaceTarget)
	switch m.workspaceMode {
	case "register":
		_, serverID, ok := m.activeServer()
		if ok {
			return msg(c, "shell.addProject", nil), msg(c, "settings.workspaces.dialogHint", map[string]any{
				"server": m.serverDisplayName(serverID),
			})
		}
		return msg(c, "shell.addProject", nil), ""
	case "relocate":
		if hasWorkspace {
			return msg(c, "settings.workspaces.relocate", nil), msg(c, "settings.workspaces.relocateHint", map[string]any{
				"name": workspace.Name,
			})
		}
		return msg(c, "settings.workspaces.relocate", nil), ""
	case "rename":
		if hasWorkspace {
			return msg(c, "mobile.ws.rename", nil), msg(c, "settings.workspaces.renameHint", map[string]any{
				"name": workspace.Name,
			})
		}
		return msg(c, "mobile.ws.rename", nil), ""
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

// mobileWorkspaceFolderForm pairs a visible folder-path label and input with
// the inline server-folder browser (SET-02, CPY-01).
func (m *Mobile) mobileWorkspaceFolderForm(c *ui.Context) {
	t := c.Theme()
	scale := clientui.TextScale(c)
	ui.Column(c).FillWidth().Gap(12).Children(func() {
		ui.Column(c).FillWidth().Gap(4).Children(func() {
			label := ui.Text(c, msg(c, "settings.workspaces.folderPath", nil)).
				FontSize(13 * scale).TextColor(t.TextMuted)
			buildInput := func() ui.Element {
				input := ui.TextInput(c.Key("mobile-workspace-root"), &m.workspaceRootDraft).
					Label(msg(c, "settings.workspaces.folderPath", nil)).
					Placeholder(msg(c, "mobile.ws.pathPlaceholder", nil)).
					LabelledBy(label).Invalid(m.workspaceErr != "").
					FontSize(16*scale).MinHeight(44).Padding(6, 12).Radius(8).
					Disabled(m.workspaceBusy)
				if input.Submitted() {
					m.submitMobileWorkspaceFolder()
				}
				return input
			}
			buildBrowse := func() ui.Element {
				browseLabel := msg(c, "settings.workspaces.browse", nil)
				browse := ui.Button(c.Key("mobile-workspace-browse"), "").Label(browseLabel).
					MinHeight(44).Padding(6, 12).Radius(8).Gap(6).Disabled(m.workspaceBusy)
				clientui.Tooltip(c, browse, browseLabel)
				if m.workspaceBrowseOpen {
					browse.Background(t.SurfacePressed)
				}
				browse.Children(func() {
					ui.Icon(c, icons.FolderOpen).FontSize(16).TextColor(t.TextMuted)
					ui.Text(c, browseLabel).FontSize(16 * scale).TextColor(t.Text).SingleLine()
				})
				if browse.Clicked() {
					m.toggleMobileWorkspaceBrowser()
				}
				return browse
			}
			if scale > 1.25 {
				ui.Column(c).FillWidth().Gap(8).AlignItems(ui.Start).Children(func() {
					buildInput().FillWidth()
					buildBrowse()
				})
			} else {
				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					buildInput().Grow(1)
					buildBrowse().Shrink(0)
				})
			}
			if m.workspaceErr != "" {
				ui.Text(c, m.workspaceErr).FontSize(13 * scale).TextColor(t.Danger).Role(ui.RoleAlert)
			}
		})
		if m.workspaceBrowseOpen {
			m.mobileWorkspaceBrowser(c)
		}
	})
}

func (m *Mobile) mobileWorkspaceRenameForm(c *ui.Context) {
	t := c.Theme()
	scale := clientui.TextScale(c)
	ui.Column(c).FillWidth().Gap(4).Children(func() {
		label := ui.Text(c, msg(c, "settings.workspaces.name", nil)).FontSize(13 * scale).TextColor(t.TextMuted)
		input := ui.TextInput(c.Key("mobile-workspace-name"), &m.workspaceNameDraft).
			Label(msg(c, "settings.workspaces.name", nil)).LabelledBy(label).
			Invalid(m.workspaceErr != "").FontSize(16*scale).MinHeight(44).Padding(6, 12).Radius(8).
			FillWidth().Disabled(m.workspaceBusy)
		if input.Submitted() && !m.workspaceBusy {
			m.updateMobileWorkspace(false)
		}
		if m.workspaceErr != "" {
			ui.Text(c, m.workspaceErr).FontSize(13 * scale).TextColor(t.Danger).Role(ui.RoleAlert)
		}
	})
}

func (m *Mobile) mobileWorkspaceDeleteForm(c *ui.Context) {
	if m.workspaceErr != "" {
		ui.Text(c, m.workspaceErr).FontSize(13 * clientui.TextScale(c)).TextColor(c.Theme().Danger).Role(ui.RoleAlert)
	}
}

func (m *Mobile) mobileWorkspaceFooter(c *ui.Context) {
	t := c.Theme()
	scale := clientui.TextScale(c)
	if m.workspaceMode == "overview" {
		if ui.Button(c.Key("mobile-workspace-close"), msg(c, "common.close", nil)).
			MinHeight(44).Padding(6, 16).Radius(8).FillWidth().FontSize(16 * scale).
			Background(t.Surface).TextColor(t.Text).Clicked() {
			m.closeWorkspaceEditor()
		}
		return
	}
	primaryLabel, busyLabel := "", ""
	primaryDisabled := m.workspaceBusy
	switch m.workspaceMode {
	case "register":
		primaryLabel = msg(c, "shell.addProject", nil)
		busyLabel = msg(c, "settings.workspaces.adding", nil)
		primaryDisabled = primaryDisabled || m.workspaceBrowseBusy || strings.TrimSpace(m.workspaceRootDraft) == ""
	case "relocate":
		primaryLabel = msg(c, "settings.workspaces.relocate", nil)
		busyLabel = msg(c, "settings.workspaces.updating", nil)
		primaryDisabled = primaryDisabled || m.workspaceBrowseBusy || strings.TrimSpace(m.workspaceRootDraft) == ""
	case "rename":
		primaryLabel = msg(c, "settings.workspaces.save", nil)
		busyLabel = msg(c, "settings.workspaces.updating", nil)
	case "delete":
		primaryLabel = msg(c, "common.delete", nil)
		busyLabel = msg(c, "settings.workspaces.updating", nil)
	}
	label := primaryLabel
	if m.workspaceBusy && busyLabel != "" {
		label = busyLabel
	}
	primary := ui.PrimaryButton(c.Key("mobile-workspace-submit"), label).
		MinHeight(44).Padding(6, 16).Radius(8).FillWidth().FontSize(16 * scale).
		Disabled(primaryDisabled)
	if m.workspaceMode == "delete" {
		// PERM-02: a destructive confirmation never wears the primary accent.
		primary = ui.Button(c.Key("mobile-workspace-submit"), label).
			MinHeight(44).Padding(6, 16).Radius(8).FillWidth().FontSize(16 * scale).
			Background(t.Surface).TextColor(t.Danger).Disabled(primaryDisabled)
	}
	if primary.Clicked() {
		switch m.workspaceMode {
		case "register":
			m.registerMobileWorkspace()
		case "relocate":
			m.updateMobileWorkspace(true)
		case "rename":
			m.updateMobileWorkspace(false)
		case "delete":
			m.deleteMobileWorkspace()
		}
	}
	if ui.Button(c.Key("mobile-workspace-cancel"), msg(c, "common.cancel", nil)).
		MinHeight(44).Padding(6, 16).Radius(8).FillWidth().FontSize(16 * scale).
		Background(t.Surface).TextColor(t.Text).Disabled(m.workspaceBusy).Clicked() {
		m.cancelMobileWorkspaceEditor()
	}
}

func (m *Mobile) submitMobileWorkspaceFolder() {
	if m.workspaceBusy || m.workspaceBrowseBusy || strings.TrimSpace(m.workspaceRootDraft) == "" {
		return
	}
	if m.workspaceMode == "register" {
		m.registerMobileWorkspace()
	} else {
		m.updateMobileWorkspace(true)
	}
}

func (m *Mobile) toggleMobileWorkspaceBrowser() {
	m.workspaceBrowseOpen = !m.workspaceBrowseOpen
	if m.workspaceBrowseOpen && m.workspaceBrowse == nil && !m.workspaceBrowseBusy {
		m.browseMobileWorkspaceDirectories(strings.TrimSpace(m.workspaceRootDraft))
	}
}

// mobileWorkspaceBrowser browses the server's folders inside the sheet: Up,
// Home, and hidden-folder toggles above a virtualized touch list (PERF-02).
func (m *Mobile) mobileWorkspaceBrowser(c *ui.Context) {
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
		m.mobileWorkspaceBrowserBody(c, listing)
		if listing != nil && listing.Truncated {
			ui.Text(c, msg(c, "settings.workspaces.truncated", nil)).FontSize(13*scale).
				TextColor(t.TextMuted).Padding(4, 8)
		}
	})
}

func (m *Mobile) mobileWorkspaceBrowserBody(c *ui.Context, listing *clientcore.ServerDirectoryList) {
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
		height := min(float32(len(visible))*mobileWorkspaceFolderRowHeight+float32(len(visible)-1)*4, mobileWorkspaceFolderListCap)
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

// mobileWorkspaceFolderRow selects a folder on a single tap (filling the
// path field) and enters it on a double tap or from its trailing chevron.
func (m *Mobile) mobileWorkspaceFolderRow(c *ui.Context, entry clientcore.ServerDirectoryEntry) {
	t := c.Theme()
	scale := clientui.TextScale(c)
	selected := entry.Path == m.workspaceRootDraft
	row := ui.Row(c.Key("mobile-dir-"+entry.Path)).FillWidth().MinHeight(mobileWorkspaceFolderRowHeight).
		AlignItems(ui.Center).Gap(8).Padding(0, 8, 0, 4).Radius(8)
	if selected {
		row.Background(t.SurfacePressed)
	}
	row.Children(func() {
		pick := ui.ButtonBase(c.Key("mobile-dir-pick-" + entry.Path)).Grow(1).MinHeight(44).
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
		m.workspaceMode = "register"
		return
	}
	if m.workspaceOverview == nil && !m.workspaceBusy {
		m.refreshMobileWorkspaceOverview()
	}
	scale := clientui.TextScale(c)
	ui.Column(c).FillWidth().Gap(12).Children(func() {
		if overview := m.workspaceOverview; overview != nil {
			ui.Text(c, msg(c, "settings.workspaces.summary", map[string]any{
				"sessions": overview.Sessions, "active": overview.ActiveExecutions,
				"jobs": overview.Jobs, "ptys": overview.Ptys, "worktrees": overview.Worktrees,
			})).FontSize(13 * scale).TextColor(t.TextMuted)
		} else if m.workspaceBusy {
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
			mobileWorkspaceOverviewAction(c, "mobile-ws-rename", msg(c, "common.rename", nil), icons.Pencil, false, func() {
				m.openWorkspaceEditor("rename", workspace)
			})
			mobileWorkspaceOverviewAction(c, "mobile-ws-relocate", msg(c, "settings.workspaces.relocate", nil), icons.FolderOpen, false, func() {
				m.openWorkspaceEditor("relocate", workspace)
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

func (m *Mobile) registerMobileWorkspace() {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	root := strings.TrimSpace(m.workspaceRootDraft)
	m.workspaceBusy = true
	m.workspaceErr = ""
	go func() {
		workspace, err := server.Connection().CreateWorkspace(context.Background(), root)
		var apiErr *clientkit.APIError
		if errors.As(err, &apiErr) && apiErr.Code == "workspace_exists" {
			workspace, err = mobileExistingWorkspace(server, root)
		}
		m.onMain(func() {
			m.workspaceBusy = false
			if err != nil {
				m.workspaceErr = msgNow("settings.workspaces.addFailed", map[string]any{"error": mobileWorkspaceErrorText(err)})
				return
			}
			m.openWorkspaceEditor("overview", *workspace)
		})
	}()
}

func mobileExistingWorkspace(server *clientcore.ServerCore, root string) (*clientcore.Workspace, error) {
	canonical := root
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		canonical = resolved
	}
	cursor := ""
	for {
		page, err := server.Connection().ListWorkspaces(context.Background(), cursor, 200)
		if err != nil {
			return nil, err
		}
		for _, workspace := range page.Items {
			if workspace.Root == root || workspace.Root == canonical {
				workspace := workspace
				return &workspace, nil
			}
		}
		cursor = page.NextCursor.Or("")
		if cursor == "" {
			return nil, fmt.Errorf("workspace is already registered")
		}
	}
}

func (m *Mobile) updateMobileWorkspace(rootUpdate bool) {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	workspace, ok := m.mobileWorkspace(m.workspaceTarget)
	if !ok {
		return
	}
	var req clientcore.UpdateWorkspaceRequest
	if rootUpdate {
		req = clientcore.UpdateWorkspaceRoot(workspace.Revision, strings.TrimSpace(m.workspaceRootDraft))
	} else {
		req = clientcore.UpdateWorkspaceName(workspace.Revision, m.workspaceNameDraft)
	}
	m.workspaceBusy = true
	m.workspaceErr = ""
	go func() {
		workspace, err := server.Connection().UpdateWorkspace(context.Background(), workspace.ID, req)
		m.onMain(func() {
			m.workspaceBusy = false
			if err != nil {
				m.workspaceErr = msgNow("settings.workspaces.updateFailed", map[string]any{"error": mobileWorkspaceErrorText(err)})
				return
			}
			m.openWorkspaceEditor("overview", *workspace)
		})
	}()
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
	workspaceID := m.workspaceTarget
	m.workspaceBusy = true
	go func() {
		overview, err := server.Connection().WorkspaceOverview(context.Background(), workspaceID)
		m.onMain(func() {
			m.workspaceBusy = false
			if err != nil {
				m.workspaceErr = msgNow("settings.workspaces.overviewFailed", map[string]any{"error": mobileWorkspaceErrorText(err)})
			} else {
				m.workspaceErr = ""
				m.workspaceOverview = overview
			}
		})
	}()
}

func (m *Mobile) browseMobileWorkspaceDirectories(path string) {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	m.workspaceBrowseGen++
	gen := m.workspaceBrowseGen
	draftAtStart := m.workspaceRootDraft
	m.workspaceBrowseBusy = true
	m.workspaceBrowseError = ""
	m.workspaceBrowseTarget = path
	go func() {
		listing, err := server.Connection().ServerDirectories(context.Background(), path)
		m.onMain(func() {
			if gen != m.workspaceBrowseGen || !m.workspaceEditorOpen {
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
			// A navigation updates the path field unless the user typed while
			// the listing was in flight.
			if m.workspaceRootDraft == draftAtStart || m.workspaceRootDraft == path {
				m.workspaceRootDraft = listing.Path
			}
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
