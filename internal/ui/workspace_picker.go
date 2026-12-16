package ui

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The project-folder picker. The add dialog is a modal over the main
// window, not a second OS window, and Settings > Projects embeds the same
// browser below its path field. Both show the server's own directories:
// the desktop never reads the folder itself, so a remote project browses
// exactly like a local one.
const (
	workspaceDialogWidth   = 560
	workspaceDialogList    = 252
	workspaceSettingsList  = 224
	workspaceFolderRowHigh = 32
)

// workspaceBrowserOptions places one copy of the browser. key prefixes the
// element keys; editablePath adds the path field the dialog needs (the
// settings form already owns one); listHeight fixes the folder area so the
// loading, empty, and error states keep the same size; list and selected
// are the virtual list's state and chosen row.
type workspaceBrowserOptions struct {
	key          string
	editablePath bool
	listHeight   float32
	list         *ui.ListState
	selected     *int
}

// workspaceDialogView shows the add-project picker while the dialog is
// open. Esc, the backdrop, and Cancel dismiss it; the folder listing and
// the selection survive a failed registration only in place, never as a
// half-created project.
func (d *Desktop) workspaceDialogView(c *ui.Context) {
	if !d.workspaceDialog {
		return
	}
	t := c.Theme()
	_, serverID, ok := d.activeServer()
	d.mu.Lock()
	busy := d.workspaceBusy
	browseBusy := d.workspaceBrowseBusy
	errText := d.workspaceErr
	selectedPath := d.workspaceSelectedPath
	d.mu.Unlock()

	title := msg(c, "settings.workspaces.chooseTitle", nil)
	dialog := clientui.Modal(c, "workspace-picker", &d.workspaceDialog, func() {
		ui.Column(c).Gap(2).Children(func() {
			ui.Text(c, title).Bold().FontSize(15)
			if ok {
				ui.Text(c, msg(c, "settings.workspaces.dialogHint", map[string]any{
					"server": d.serverDisplayName(serverID),
				})).TextColor(t.TextMuted).FontSize(12)
			}
		})
		if errText != "" {
			ui.Text(c, errText).TextColor(t.Danger).Role(ui.RoleAlert).Label(errText)
		}
		d.workspaceBrowser(c, workspaceBrowserOptions{
			key:          "workspace-picker",
			editablePath: true,
			listHeight:   workspaceDialogList,
			list:         &d.workspaceFolderList,
			selected:     &d.workspaceFolderSelected,
		})
		// The list may have chosen a row while it built; the footer shows
		// the choice in this frame rather than the one before it.
		d.mu.Lock()
		selectedPath = d.workspaceSelectedPath
		d.mu.Unlock()
		ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
			ui.Column(c).Gap(2).Grow(1).Children(func() {
				ui.Text(c, msg(c, "settings.workspaces.selectedFolder", nil)).FontSize(12).
					TextColor(t.TextMuted)
				if selectedPath == "" {
					ui.Text(c, msg(c, "settings.workspaces.noSelection", nil)).FontSize(12).
						TextColor(t.TextMuted)
					return
				}
				path := ui.Text(c, selectedPath).Font("monospace").FontSize(12).
					SingleLine().TruncateMiddle()
				clientui.Tooltip(c, path, selectedPath)
			})
			if ui.Button(c, msg(c, "settings.workspaces.cancel", nil)).Disabled(busy).Clicked() {
				d.closeWorkspaceDialog()
			}
			label := msg(c, "settings.workspaces.add", nil)
			if busy {
				label = msg(c, "settings.workspaces.adding", nil)
			}
			if ui.PrimaryButton(c.Key("workspace-picker-add"), label).
				Disabled(!ok || busy || browseBusy || selectedPath == "").Clicked() {
				d.mu.Lock()
				d.workspaceRoot = selectedPath
				d.mu.Unlock()
				d.registerWorkspace()
			}
		})
	})
	dialog.Panel.Width(workspaceDialogWidth).Label(title)
	if dialog.Dismissed {
		if busy {
			// The add is in flight; closing now would hide its outcome.
			d.workspaceDialog = true
			return
		}
		d.closeWorkspaceDialog()
	}
}

// closeWorkspaceDialog dismisses the picker and drops its transient
// listing, so reopening starts at the server's home and a late reply from
// a request the closed dialog started is ignored.
func (d *Desktop) closeWorkspaceDialog() {
	d.workspaceDialog = false
	d.mu.Lock()
	d.workspaceErr = ""
	d.workspaceBrowse = nil
	d.workspaceBrowsePath = ""
	d.workspaceBrowseTarget = ""
	d.workspaceSelectedPath = ""
	d.workspaceShowHidden = false
	d.workspaceBrowseBusy = false
	d.workspaceBrowseError = ""
	d.workspaceBrowseGen++
	d.resetWorkspaceFolderListsLocked()
	d.mu.Unlock()
}

// selectWorkspacePath records the folder the user picked. The dialog
// submits the selection; the settings form shows the same value in its
// path field, so browsing and typing agree.
func (d *Desktop) selectWorkspacePath(path string) {
	d.mu.Lock()
	d.workspaceSelectedPath = path
	d.workspaceRoot = path
	d.mu.Unlock()
}

// workspaceBrowser renders the path/navigation controls, the folder list,
// and the states the client can be in while it waits for the server.
func (d *Desktop) workspaceBrowser(c *ui.Context, o workspaceBrowserOptions) {
	t := c.Theme()
	d.mu.Lock()
	listing := d.workspaceBrowse
	busy := d.workspaceBrowseBusy
	browseErr := d.workspaceBrowseError
	target := d.workspaceBrowseTarget
	showHidden := d.workspaceShowHidden
	resetLists := d.workspaceListsReset
	if resetLists {
		d.workspaceListsReset = false
	}
	d.mu.Unlock()
	if resetLists {
		// List state is read by layout outside mu, so it is reset here, on
		// the build's thread.
		d.workspaceFolderList = ui.ListState{}
		d.workspaceFolderSelected = -1
		d.settingsFolderList = ui.ListState{}
		d.settingsFolderSelected = -1
	}

	ui.Column(c.Key(o.key)).FillWidth().Gap(8).Children(func() {
		// Where the browser is: the dialog lets the user type the path; the
		// settings form already owns a path field, so its line only names
		// the current folder.
		if o.editablePath {
			caption := ui.Text(c, msg(c, "settings.workspaces.folderPath", nil)).
				FontSize(12).TextColor(t.TextMuted)
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				d.workspaceBrowserNav(c, o, listing)
				path := ui.TextInput(c.Key(o.key+"-path"), &d.workspaceBrowsePath).
					Label(msg(c, "settings.workspaces.folderPath", nil)).
					Font("monospace").Grow(1).AutoFocus().LabelledBy(caption)
				clientui.Tooltip(c, path, msg(c, "settings.workspaces.openFolderHint", nil))
				if path.Submitted() {
					d.browseWorkspaceDirectories(strings.TrimSpace(d.workspaceBrowsePath))
				}
				d.workspaceBrowserHiddenToggle(c, o, showHidden)
			})
		} else {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				d.workspaceBrowserNav(c, o, listing)
				current := target
				if listing != nil {
					current = listing.Path
				}
				path := ui.Text(c, current).Font("monospace").FontSize(12).
					TextColor(t.TextMuted).Grow(1).SingleLine().TruncateMiddle()
				if current != "" {
					clientui.Tooltip(c, path, current)
				}
				d.workspaceBrowserHiddenToggle(c, o, showHidden)
			})
		}

		visible := workspaceVisibleEntries(listing, showHidden)
		ui.Column(c.Key(o.key + "-list")).FillWidth().Height(o.listHeight).Padding(4).Gap(2).
			Background(t.Surface).Radius(8).Children(func() {
			if busy {
				d.workspaceBrowserStatus(c, "settings.workspaces.loading", nil)
			}
			if browseErr != "" {
				d.workspaceBrowserError(c, target, browseErr)
			}
			switch {
			case listing != nil && len(visible) == 0:
				d.workspaceBrowserEmpty(c, listing, showHidden)
			case listing != nil:
				d.workspaceFolderListView(c, o, visible)
			case !busy && browseErr == "":
				d.workspaceBrowserStatus(c, "settings.workspaces.emptyFolder", nil)
			}
		})
		if listing != nil && listing.Truncated {
			ui.Text(c, msg(c, "settings.workspaces.truncated", nil)).FontSize(12).
				TextColor(t.TextMuted)
		}
	})
}

// workspaceBrowserNav is the location navigation before the path: the
// parent folder and the home folder.
func (d *Desktop) workspaceBrowserNav(c *ui.Context, o workspaceBrowserOptions,
	listing *clientcore.ServerDirectoryList) {
	if listing == nil {
		return
	}
	if parent, ok := listing.Parent.Get(); ok {
		label := msg(c, "settings.workspaces.parentFolder", nil)
		if clientui.QuietIcon(c, o.key+"-up", label, label, icons.ArrowUp).Clicked() {
			d.browseWorkspaceDirectories(parent)
		}
	}
	if listing.Home != "" && listing.Path != listing.Home {
		label := msg(c, "settings.workspaces.homeFolder", nil)
		if clientui.QuietIcon(c, o.key+"-home", label, label, icons.House).Clicked() {
			d.browseWorkspaceDirectories(listing.Home)
		}
	}
}

// workspaceBrowserHiddenToggle is the quiet list option after the path:
// whether dotfolders show.
func (d *Desktop) workspaceBrowserHiddenToggle(c *ui.Context, o workspaceBrowserOptions, showHidden bool) {
	hiddenLabel := msg(c, "settings.workspaces.showHidden", nil)
	hiddenIcon := icons.EyeOff
	if showHidden {
		hiddenLabel = msg(c, "settings.workspaces.hideHidden", nil)
		hiddenIcon = icons.Eye
	}
	if clientui.QuietIcon(c, o.key+"-hidden", hiddenLabel, hiddenLabel, hiddenIcon).Clicked() {
		d.mu.Lock()
		d.workspaceShowHidden = !d.workspaceShowHidden
		d.mu.Unlock()
	}
}

// workspaceFolderListView builds the folders in the virtual list: only the
// rows in view are built, so a directory of a thousand entries costs what
// one of ten does. The list chooses with the pointer or the keys, and
// Enter or a double click opens the chosen folder.
func (d *Desktop) workspaceFolderListView(c *ui.Context, o workspaceBrowserOptions, visible []clientcore.ServerDirectoryEntry) {
	o.list.Key = func(i int) any { return visible[i].Path }
	o.list.Label = func(i int) string { return visible[i].Name }
	o.list.Selected = o.selected
	o.list.SelectionColor = c.Theme().SurfacePressed
	folders := ui.List(c, o.list, len(visible)).Grow(1).Gap(2).
		Label(msg(c, "settings.workspaces.folders", nil))
	folders.Rows(func(row ui.ListRow) {
		d.workspaceFolderRow(row.Context, o.key, visible[row.Index], row)
	})
	if folders.Changed() && o.selected != nil {
		if i := *o.selected; i >= 0 && i < len(visible) {
			d.selectWorkspacePath(visible[i].Path)
		}
	}
	if folders.Submitted() && o.selected != nil {
		if i := *o.selected; i >= 0 && i < len(visible) {
			d.browseWorkspaceDirectories(visible[i].Path)
		}
	}
}

// workspaceFolderRow is one folder in the virtual list. The list chooses
// the row; the trailing icon opens it, and Enter or a double click does
// the same.
func (d *Desktop) workspaceFolderRow(c *ui.Context, prefix string, entry clientcore.ServerDirectoryEntry, row ui.ListRow) {
	t := c.Theme()
	el := ui.Row(c.Key(prefix+"-dir-"+entry.Path)).Height(workspaceFolderRowHigh).
		AlignItems(ui.Center).Gap(8).Padding(0, 12).Radius(8).FillWidth()
	clientui.Tooltip(c, el, entry.Path)
	if row.Hovered() && !row.Selected() {
		el.Background(t.SurfaceHover)
	}
	el.Children(func() {
		ui.Icon(c, icons.Folder).FontSize(16).TextColor(t.TextMuted)
		ui.Text(c, entry.Name).Grow(1).SingleLine()
		label := msg(c, "settings.workspaces.openFolderNamed", map[string]any{"name": entry.Name})
		if clientui.QuietIcon(c, prefix+"-open-"+entry.Path, label, label, icons.ChevronRight).Clicked() {
			d.browseWorkspaceDirectories(entry.Path)
		}
	})
}

// workspaceBrowserStatus is a one-line state, announced and worded rather
// than left as a spinner.
func (d *Desktop) workspaceBrowserStatus(c *ui.Context, key string, args map[string]any) {
	t := c.Theme()
	status := msg(c, key, args)
	ui.Row(c).Gap(8).AlignItems(ui.Center).Padding(4, 8).Children(func() {
		ui.Text(c, status).FontSize(12).TextColor(t.TextMuted).
			Role(ui.RoleStatus).Label(status)
	})
}

// workspaceBrowserError says what failed, keeps the server's reason, and
// offers the retry that makes the next step explicit.
func (d *Desktop) workspaceBrowserError(c *ui.Context, target, detail string) {
	t := c.Theme()
	path := target
	if path == "" {
		path = msg(c, "settings.workspaces.serverHome", nil)
	}
	failed := msg(c, "settings.workspaces.loadFailed", map[string]any{"path": path})
	ui.Column(c).Gap(4).Padding(4, 8).Children(func() {
		ui.Text(c, failed).FontSize(12).TextColor(t.Danger).
			Role(ui.RoleAlert).Label(failed)
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			clientui.Tooltip(c, ui.Text(c, detail).FontSize(12).TextColor(t.TextMuted).Grow(1).SingleLine(), detail)
			if ui.Button(c, msg(c, "settings.workspaces.retry", nil)).Clicked() {
				d.browseWorkspaceDirectories(target)
			}
		})
	})
}

// workspaceBrowserEmpty covers the empty folder and the folder that holds
// only hidden entries; the latter offers the action that reveals them.
func (d *Desktop) workspaceBrowserEmpty(c *ui.Context, listing *clientcore.ServerDirectoryList, showHidden bool) {
	t := c.Theme()
	hiddenOnly := false
	if !showHidden {
		for _, entry := range listing.Items {
			if strings.HasPrefix(entry.Name, ".") {
				hiddenOnly = true
				break
			}
		}
	}
	ui.Column(c).Grow(1).Justify(ui.Center).AlignItems(ui.Center).Gap(8).Padding(8, 12).
		Children(func() {
			if hiddenOnly {
				ui.Text(c, msg(c, "settings.workspaces.hiddenOnly", nil)).FontSize(12).
					TextColor(t.TextMuted)
				if ui.Button(c, msg(c, "settings.workspaces.showHidden", nil)).Clicked() {
					d.mu.Lock()
					d.workspaceShowHidden = true
					d.mu.Unlock()
				}
				return
			}
			ui.Text(c, msg(c, "settings.workspaces.emptyFolder", nil)).FontSize(12).
				TextColor(t.TextMuted)
		})
}

// workspaceVisibleEntries applies the hidden rule in one place, so the list
// and its empty state always agree on what is shown.
func workspaceVisibleEntries(listing *clientcore.ServerDirectoryList,
	showHidden bool) []clientcore.ServerDirectoryEntry {
	if listing == nil {
		return nil
	}
	visible := make([]clientcore.ServerDirectoryEntry, 0, len(listing.Items))
	for _, entry := range listing.Items {
		if !showHidden && strings.HasPrefix(entry.Name, ".") {
			continue
		}
		visible = append(visible, entry)
	}
	return visible
}
