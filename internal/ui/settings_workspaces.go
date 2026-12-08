package ui

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
)

func (d *Desktop) quickAddWorkspace() {
	if _, _, ok := d.activeServer(); !ok {
		return
	}
	d.mu.Lock()
	d.workspaceMode = "register"
	d.workspaceRoot = ""
	d.workspaceErr = ""
	d.workspaceNote = ""
	d.workspaceBrowse = nil
	d.workspaceBrowsePath = ""
	d.workspaceSelectedPath = ""
	d.workspaceFilter = ""
	d.workspaceShowHidden = false
	d.workspaceBrowseError = ""
	d.mu.Unlock()
	if d.addWorkspace != nil {
		d.addWorkspace.Show()
	} else {
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:   "Choose a project folder",
			Width:   720,
			Height:  560,
			Content: ui.View(d.addWorkspaceView),
		})
		win.OnClosed(func() {
			if d.addWorkspace == win {
				d.addWorkspace = nil
			}
		})
		d.addWorkspace = win
		win.Show()
	}
	d.browseWorkspaceDirectories("")
}

func (d *Desktop) addWorkspaceView(c *ui.Context) {
	d.viewMu.Lock()
	defer d.viewMu.Unlock()
	t := c.Theme()
	_, serverID, ok := d.activeServer()
	d.mu.Lock()
	busy := d.workspaceBusy
	errText := d.workspaceErr
	browse := d.workspaceBrowse
	browseBusy := d.workspaceBrowseBusy
	browseErr := d.workspaceBrowseError
	selectedPath := d.workspaceSelectedPath
	d.mu.Unlock()
	ui.Column(c).Fill().Background(t.Background).Children(func() {
		ui.Column(c).Padding(18, 20).Gap(6).BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
			ui.Text(c, msg(c, "settings.workspaces.chooseTitle", nil)).Bold().FontSize(20)
			if ok {
				ui.Text(c, msg(c, "settings.workspaces.location", map[string]any{"server": d.serverDisplayName(serverID)})).
					TextColor(t.TextMuted).FontSize(12)
			}
			ui.Text(c, msg(c, "settings.workspaces.registerHint", nil)).TextColor(t.TextMuted).FontSize(12)
		})
		ui.Row(c).Padding(10, 16).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c.Key("add-workspace-path"), &d.workspaceBrowsePath).Grow(1).
				Label(msg(c, "settings.workspaces.root", nil))
			if ui.Button(c, msg(c, "settings.workspaces.go", nil)).Clicked() {
				d.browseWorkspaceDirectories(strings.TrimSpace(d.workspaceBrowsePath))
			}
		})
		if errText != "" {
			settingsError(c, errText)
		}
		if browseErr != "" {
			settingsError(c, browseErr)
		}
		if browseBusy {
			ui.Row(c).Justify(ui.Center).Padding(12, 0).Children(func() {
				ui.Text(c, "…").TextColor(t.TextMuted)
			})
		}
		if browse != nil {
			ui.Scroll(c).Grow(1).Children(func() { d.workspaceBrowserView(c, browse) })
		}
		ui.Row(c).Padding(12, 16).Gap(10).AlignItems(ui.Center).BorderWidth(1, 0, 0, 0).BorderColor(t.Border).Children(func() {
			if selectedPath == "" {
				ui.Text(c, msg(c, "settings.workspaces.noSelection", nil)).TextColor(t.TextMuted).FontSize(12)
			} else {
				ui.Text(c, selectedPath).FontSize(12)
			}
			ui.Spacer(c)
			if ui.Button(c, msg(c, "settings.workspaces.cancel", nil)).Clicked() {
				if d.addWorkspace != nil {
					d.addWorkspace.Close()
				}
			}
			if ui.PrimaryButton(c.Key("add-workspace-submit"), msg(c, "settings.workspaces.add", nil)).
				Disabled(!ok || busy || strings.TrimSpace(selectedPath) == "").Clicked() {
				d.mu.Lock()
				d.workspaceRoot = selectedPath
				d.mu.Unlock()
				d.registerWorkspace()
			}
		})
	})
}

func (d *Desktop) openWorkspaceRegistration() {
	d.mu.Lock()
	d.settingsNav = 3
	d.workspaceMode = "register"
	d.workspaceSelected = ""
	d.workspaceRoot = ""
	d.workspaceName = ""
	d.workspaceErr = ""
	d.workspaceNote = ""
	d.workspaceBrowse = nil
	d.workspaceOverview = nil
	d.mu.Unlock()
	d.openSettings()
}

func (d *Desktop) workspacesSettings(c *ui.Context) {
	t := c.Theme()
	settingsHeading(c, "settings.cat.workspaces")
	server, _, ok := d.activeServer()
	if !ok {
		settingsNote(c, "settings.servers.none", nil)
		return
	}
	d.mu.Lock()
	mode := d.workspaceMode
	selected := d.workspaceSelected
	busy := d.workspaceBusy
	errText := d.workspaceErr
	note := d.workspaceNote
	overview := d.workspaceOverview
	browse := d.workspaceBrowse
	browseBusy := d.workspaceBrowseBusy
	browseErr := d.workspaceBrowseError
	d.mu.Unlock()
	if mode == "" {
		mode = "register"
	}
	if errText != "" {
		settingsError(c, errText)
	}
	if note != "" {
		settingsSuccess(c, note)
	}
	ui.Text(c, msg(c, "settings.workspaces.registerHint", nil)).TextColor(t.TextMuted).FontSize(12)

	ui.Row(c).Gap(8).Children(func() {
		if ui.Button(c, msg(c, "settings.workspaces.add", nil)).Clicked() {
			d.openWorkspaceRegistration()
		}
		if ui.Button(c, msg(c, "settings.workspaces.browse", nil)).Clicked() {
			d.browseWorkspaceDirectories("")
		}
	})
	ui.TextInput(c.Key("workspace-root"), &d.workspaceRoot).Label(msg(c, "settings.workspaces.root", nil)).
		Placeholder(msg(c, "settings.workspaces.root", nil))
	if mode == "register" || mode == "relocate" {
		label := msg(c, "settings.workspaces.register", nil)
		if mode == "relocate" {
			label = msg(c, "settings.workspaces.relocate", nil)
		}
		ui.Row(c).Children(func() {
			if ui.PrimaryButton(c.Key("workspace-submit-root"), label).Label(msg(c, "project.submit", nil)).Disabled(busy || strings.TrimSpace(d.workspaceRoot) == "").Clicked() {
				if mode == "relocate" {
					d.relocateWorkspace()
				} else {
					d.registerWorkspace()
				}
			}
			ui.Spacer(c)
		})
	}
	if mode == "rename" {
		ui.TextInput(c.Key("workspace-name"), &d.workspaceName).Label(msg(c, "settings.workspaces.name", nil))
		ui.Row(c).Children(func() {
			if ui.PrimaryButton(c.Key("workspace-submit-name"), msg(c, "settings.workspaces.save", nil)).Disabled(busy).Clicked() {
				d.renameWorkspace()
			}
			ui.Spacer(c)
		})
	}
	if browseBusy {
		ui.Text(c, "…").TextColor(t.TextMuted)
	}
	if browseErr != "" {
		settingsError(c, browseErr)
	}
	if browse != nil {
		d.workspaceBrowserView(c, browse)
	}

	workspaces := server.Workspaces()
	if len(workspaces) == 0 {
		settingsNote(c, "settings.workspaces.none", nil)
	} else {
		ui.Text(c, msg(c, "settings.workspaces.list", nil)).Bold()
	}
	for _, workspace := range workspaces {
		workspace := workspace
		ui.Column(c.Key("workspace-"+string(workspace.ID))).Gap(4).Padding(8, 8).Background(t.Surface).Children(func() {
			ui.Text(c, workspace.Name).Bold()
			ui.Text(c, workspace.Root).FontSize(12).TextColor(t.TextMuted)
			ui.Row(c).Gap(6).Children(func() {
				if ui.Button(c.Key("workspace-view"), msg(c, "settings.workspaces.details", nil)).Clicked() {
					d.selectWorkspaceOverview(workspace)
				}
				if ui.Button(c.Key("workspace-rename"), msg(c, "settings.workspaces.rename", nil)).Clicked() {
					d.editWorkspaceName(workspace)
				}
				if ui.Button(c.Key("workspace-relocate"), msg(c, "settings.workspaces.relocate", nil)).Clicked() {
					d.editWorkspaceRoot(workspace)
				}
				if ui.Button(c.Key("workspace-delete"), msg(c, "settings.workspaces.delete", nil)).Disabled(busy).Clicked() {
					d.deleteWorkspace(workspace)
				}
			})
		})
	}
	if selected != "" && overview == nil && !busy {
		d.refreshWorkspaceOverview()
	}
	if overview != nil && string(overview.Workspace.ID) == selected {
		ui.Text(c, msg(c, "settings.workspaces.summary", map[string]any{
			"sessions": overview.Sessions, "active": overview.ActiveExecutions,
			"jobs": overview.Jobs, "ptys": overview.Ptys, "worktrees": overview.Worktrees,
		})).FontSize(12).TextColor(t.TextMuted)
	}
}

func (d *Desktop) workspaceBrowserView(c *ui.Context, listing *clientcore.ServerDirectoryList) {
	t := c.Theme()
	d.mu.Lock()
	filter := strings.ToLower(strings.TrimSpace(d.workspaceFilter))
	showHidden := d.workspaceShowHidden
	selectedPath := d.workspaceSelectedPath
	d.mu.Unlock()
	ui.Column(c.Key("workspace-browser")).FillWidth().Children(func() {
		ui.Column(c).Padding(8, 16).Gap(8).BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				if parent, ok := listing.Parent.Get(); ok {
					if ui.Button(c, msg(c, "settings.workspaces.up", nil)).Clicked() {
						d.browseWorkspaceDirectories(parent)
					}
				}
				if ui.Button(c, msg(c, "settings.workspaces.home", nil)).Clicked() {
					d.browseWorkspaceDirectories(listing.Home)
				}
				if ui.Button(c, msg(c, "settings.workspaces.usePath", nil)).Clicked() {
					d.mu.Lock()
					d.workspaceRoot = listing.Path
					d.workspaceSelectedPath = listing.Path
					d.mu.Unlock()
				}
				ui.Spacer(c)
				hiddenLabel := msg(c, "settings.workspaces.showHidden", nil)
				if showHidden {
					hiddenLabel = msg(c, "settings.workspaces.hideHidden", nil)
				}
				if ui.Button(c, hiddenLabel).Clicked() {
					d.workspaceShowHidden = !d.workspaceShowHidden
				}
			})
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, listing.Path).FontSize(12).TextColor(t.TextMuted)
				ui.Spacer(c)
				ui.TextInput(c.Key("workspace-filter"), &d.workspaceFilter).Width(180).
					Placeholder(msg(c, "settings.workspaces.filter", nil)).Label(msg(c, "settings.workspaces.filter", nil))
			})
		})
		visible := 0
		for _, entry := range listing.Items {
			if (!showHidden && strings.HasPrefix(entry.Name, ".")) ||
				(filter != "" && !strings.Contains(strings.ToLower(entry.Name), filter)) {
				continue
			}
			visible++
			entry := entry
			selected := selectedPath == entry.Path
			ui.Row(c.Key("server-dir-"+entry.Path)).Gap(4).AlignItems(ui.Center).
				BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
				button := ui.Button(c.Key("select-dir"), entry.Name).Justify(ui.Start).Grow(1).Padding(9, 12)
				if selected {
					button.Background(t.SurfacePressed)
				}
				if button.Clicked() {
					d.mu.Lock()
					d.workspaceRoot = entry.Path
					d.workspaceSelectedPath = entry.Path
					d.mu.Unlock()
				}
				if ui.Button(c.Key("open-dir"), "").Label("Open " + entry.Name).Children(func() {
					ui.Text(c, "›").TextColor(t.TextMuted)
				}).Clicked() {
					d.browseWorkspaceDirectories(entry.Path)
				}
			})
		}
		if visible == 0 {
			ui.Row(c).Justify(ui.Center).Padding(20, 12).Children(func() {
				ui.Text(c, msg(c, "settings.workspaces.noDirectories", nil)).TextColor(t.TextMuted).FontSize(12)
			})
		}
		if listing.Truncated {
			ui.Text(c, msg(c, "settings.workspaces.truncated", nil)).TextColor(t.TextMuted).FontSize(12)
		}
	})
}

func (d *Desktop) selectWorkspaceOverview(workspace clientcore.Workspace) {
	d.mu.Lock()
	d.workspaceMode = "overview"
	d.workspaceSelected = string(workspace.ID)
	d.workspaceRoot = workspace.Root
	d.workspaceName = workspace.Name
	d.workspaceOverview = nil
	d.workspaceBrowse = nil
	d.workspaceErr = ""
	d.mu.Unlock()
}

func (d *Desktop) editWorkspaceName(workspace clientcore.Workspace) {
	d.selectWorkspaceOverview(workspace)
	d.mu.Lock()
	d.workspaceMode = "rename"
	d.mu.Unlock()
}

func (d *Desktop) editWorkspaceRoot(workspace clientcore.Workspace) {
	d.selectWorkspaceOverview(workspace)
	d.mu.Lock()
	d.workspaceMode = "relocate"
	d.mu.Unlock()
}

func (d *Desktop) registerWorkspace() {
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	d.mu.Lock()
	root := strings.TrimSpace(d.workspaceRoot)
	d.workspaceBusy = true
	d.workspaceErr = ""
	d.mu.Unlock()
	go func() {
		workspace, err := server.Connection().CreateWorkspace(context.Background(), root)
		if apiErr, ok := workspaceAPIError(err); ok && apiErr.Code == "workspace_exists" {
			workspace, err = findExistingWorkspace(server, root)
		}
		d.onMain(func() {
			d.mu.Lock()
			d.workspaceBusy = false
			if err != nil {
				d.workspaceErr = err.Error()
				d.mu.Unlock()
				return
			}
			d.workspaceErr = ""
			d.workspaceNote = msgNow("settings.workspaces.registered", nil)
			d.workspaceSelected = string(workspace.ID)
			d.workspaceMode = "overview"
			d.workspaceRoot = workspace.Root
			d.workspaceOverview = nil
			d.workspaceBrowse = nil
			d.mu.Unlock()
			if d.addWorkspace != nil {
				d.addWorkspace.Close()
			}
		})
	}()
}

func findExistingWorkspace(server *clientcore.ServerCore, root string) (*clientcore.Workspace, error) {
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

func (d *Desktop) renameWorkspace() {
	workspace, ok := d.selectedWorkspace()
	if !ok {
		return
	}
	d.mu.Lock()
	name := d.workspaceName
	d.workspaceBusy = true
	d.workspaceErr = ""
	d.mu.Unlock()
	d.updateWorkspace(workspace, clientcore.UpdateWorkspaceName(workspace.Revision, name), "settings.workspaces.renamed")
}

func (d *Desktop) relocateWorkspace() {
	workspace, ok := d.selectedWorkspace()
	if !ok {
		return
	}
	d.mu.Lock()
	root := strings.TrimSpace(d.workspaceRoot)
	d.workspaceBusy = true
	d.workspaceErr = ""
	d.mu.Unlock()
	d.updateWorkspace(workspace, clientcore.UpdateWorkspaceRoot(workspace.Revision, root), "settings.workspaces.relocated")
}

func (d *Desktop) updateWorkspace(workspace clientcore.Workspace, req clientcore.UpdateWorkspaceRequest, note string) {
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	go func() {
		updated, err := server.Connection().UpdateWorkspace(context.Background(), workspace.ID, req)
		d.onMain(func() {
			d.mu.Lock()
			d.workspaceBusy = false
			if err != nil {
				d.workspaceErr = err.Error()
				d.mu.Unlock()
				return
			}
			d.workspaceErr = ""
			d.workspaceNote = msgNow(note, nil)
			d.workspaceMode = "overview"
			d.workspaceRoot = updated.Root
			d.workspaceName = updated.Name
			d.workspaceOverview = nil
			d.mu.Unlock()
		})
	}()
}

func (d *Desktop) deleteWorkspace(workspace clientcore.Workspace) {
	confirmed := false
	if d.cfg.ConfirmWorkspaceDelete != nil {
		confirmed = d.cfg.ConfirmWorkspaceDelete()
	} else {
		result, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent:  d.settings,
			Type:    mygo.MessageWarning,
			Title:   "Delete workspace",
			Message: workspace.Name,
			Detail:  "All sessions and their history will be deleted. Active work stops. The root, worktrees, and user files stay on disk.",
			Buttons: []string{"Delete", "Cancel"},
		})
		confirmed = err == nil && result.Button == 0
	}
	if !confirmed {
		return
	}
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	d.mu.Lock()
	d.workspaceBusy = true
	d.workspaceErr = ""
	d.mu.Unlock()
	go func() {
		err := server.Connection().DeleteWorkspace(context.Background(), workspace.ID)
		d.onMain(func() {
			_, projection, active := d.activeSession()
			clearActive := active && projection.Session.WorkspaceID == workspace.ID
			d.mu.Lock()
			d.workspaceBusy = false
			if err != nil {
				d.workspaceErr = err.Error()
				d.mu.Unlock()
				return
			}
			d.workspaceErr = ""
			d.workspaceNote = msgNow("settings.workspaces.deleted", nil)
			d.workspaceSelected = ""
			d.workspaceMode = "register"
			d.workspaceOverview = nil
			if clearActive {
				d.activeSessionID = ""
			}
			d.mu.Unlock()
			d.composer.Reset()
			d.clearSheet()
			d.clearPanel()
			d.clearTerminals()
			d.saveNavigation()
		})
	}()
}

func (d *Desktop) refreshWorkspaceOverview() {
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	d.mu.Lock()
	selected := d.workspaceSelected
	if selected == "" {
		d.mu.Unlock()
		return
	}
	d.workspaceBusy = true
	d.mu.Unlock()
	go func() {
		overview, err := server.Connection().WorkspaceOverview(context.Background(), clientcore.ID(selected))
		d.onMain(func() {
			d.mu.Lock()
			d.workspaceBusy = false
			if err != nil {
				d.workspaceErr = err.Error()
			} else {
				d.workspaceErr = ""
				d.workspaceOverview = overview
			}
			d.mu.Unlock()
		})
	}()
}

func (d *Desktop) selectedWorkspace() (clientcore.Workspace, bool) {
	server, _, ok := d.activeServer()
	if !ok {
		return clientcore.Workspace{}, false
	}
	d.mu.Lock()
	selected := d.workspaceSelected
	d.mu.Unlock()
	for _, workspace := range server.Workspaces() {
		if string(workspace.ID) == selected {
			return workspace, true
		}
	}
	return clientcore.Workspace{}, false
}

func (d *Desktop) browseWorkspaceDirectories(path string) {
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	d.mu.Lock()
	d.workspaceBrowseBusy = true
	d.workspaceBrowseError = ""
	d.mu.Unlock()
	go func() {
		listing, err := server.Connection().ServerDirectories(context.Background(), path)
		d.onMain(func() {
			d.mu.Lock()
			d.workspaceBrowseBusy = false
			if err != nil {
				d.workspaceBrowseError = err.Error()
			} else {
				d.workspaceBrowseError = ""
				d.workspaceBrowse = listing
				d.workspaceBrowsePath = listing.Path
				d.workspaceSelectedPath = ""
				d.workspaceFilter = ""
			}
			d.mu.Unlock()
		})
	}()
}

func workspaceAPIError(err error) (*clientkit.APIError, bool) {
	var apiErr *clientkit.APIError
	ok := errors.As(err, &apiErr)
	return apiErr, ok
}
