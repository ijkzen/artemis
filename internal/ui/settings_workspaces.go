package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

func (d *Desktop) quickAddWorkspace() {
	if _, _, ok := d.activeServer(); !ok {
		return
	}
	d.mu.Lock()
	d.workspaceErr = ""
	d.workspaceNote = ""
	d.workspaceBrowse = nil
	d.workspaceBrowsePath = ""
	d.workspaceBrowseTarget = ""
	d.workspaceSelectedPath = ""
	d.workspaceShowHidden = false
	d.workspaceBrowseError = ""
	d.resetWorkspaceFolderListsLocked()
	d.mu.Unlock()
	d.workspaceDialog = true
	if d.win != nil {
		d.win.Show()
		d.win.Focus()
	}
	d.browseWorkspaceDirectories("")
}

// startWorkspaceRegistration puts the Projects page back in its add form:
// no selected project, no stale result, and no listing from an earlier
// browse.
func (d *Desktop) startWorkspaceRegistration() {
	d.mu.Lock()
	d.workspaceMode = "register"
	d.workspaceSelected = ""
	d.workspaceRoot = ""
	d.workspaceName = ""
	d.workspaceErr = ""
	d.workspaceNote = ""
	d.workspaceBrowse = nil
	d.workspaceBrowsePath = ""
	d.workspaceBrowseTarget = ""
	d.workspaceSelectedPath = ""
	d.workspaceShowHidden = false
	d.workspaceBrowseError = ""
	d.workspaceBrowseGen++
	d.workspaceOverview = nil
	d.workspaceOverviewTried = false
	d.mu.Unlock()
}

// cancelWorkspaceEdit leaves rename or relocation without applying it.
func (d *Desktop) cancelWorkspaceEdit() {
	d.mu.Lock()
	d.workspaceErr = ""
	d.workspaceBrowse = nil
	d.workspaceBrowseError = ""
	d.workspaceBrowseGen++
	d.workspaceMode = "overview"
	if d.workspaceSelected == "" {
		d.workspaceMode = "register"
	}
	d.mu.Unlock()
}

func (d *Desktop) workspacesSettings(c *ui.Context) {
	t := c.Theme()
	server, _, ok := d.activeServer()
	if !ok {
		settingsNote(c, "settings.servers.none", nil)
		return
	}
	d.mu.Lock()
	mode := d.workspaceMode
	selected := d.workspaceSelected
	busy := d.workspaceBusy
	importBusy := d.workspaceImportBusy
	errText := d.workspaceErr
	note := d.workspaceNote
	overview := d.workspaceOverview
	browse := d.workspaceBrowse
	browseBusy := d.workspaceBrowseBusy
	browseErr := d.workspaceBrowseError
	overviewTried := d.workspaceOverviewTried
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
	if mode == "register" || mode == "relocate" {
		settingsNote(c, "settings.workspaces.registerHint", nil)
	}

	switch mode {
	case "rename":
		if workspace, ok := d.selectedWorkspace(); ok {
			settingsNote(c, "settings.workspaces.renameHint", map[string]any{"name": workspace.Name})
		}
		caption := ui.Text(c, msg(c, "settings.workspaces.name", nil)).FontSize(12).
			TextColor(t.TextMuted)
		ui.TextInput(c.Key("workspace-name"), &d.workspaceName).
			Label(msg(c, "settings.workspaces.name", nil)).LabelledBy(caption)
		ui.Row(c).Gap(8).Children(func() {
			if ui.PrimaryButton(c.Key("workspace-submit-name"), msg(c, "settings.workspaces.save", nil)).
				Disabled(busy).Clicked() {
				d.renameWorkspace()
			}
			if ui.Button(c, msg(c, "common.cancel", nil)).Clicked() {
				d.cancelWorkspaceEdit()
			}
			ui.Spacer(c)
		})
	case "relocate":
		if workspace, ok := d.selectedWorkspace(); ok {
			settingsNote(c, "settings.workspaces.relocateHint", map[string]any{"name": workspace.Name})
		}
		d.workspacePathField(c, busy, mode)
	case "overview":
		addRow := ui.Row(c).Children(func() {
			if ui.Button(c, msg(c, "settings.workspaces.add", nil)).Clicked() {
				d.startWorkspaceRegistration()
			}
			ui.Spacer(c)
		})
		d.jumpScroll(addRow, "workspaces.add")
	default:
		d.workspacePathField(c, busy, "register")
	}

	if browse != nil || browseBusy || browseErr != "" {
		d.workspaceBrowser(c, workspaceBrowserOptions{
			key:        "settings-workspace-picker",
			listHeight: workspaceSettingsList,
			list:       &d.settingsFolderList,
			selected:   &d.settingsFolderSelected,
		})
	}

	if selected != "" && overview == nil && !busy && !overviewTried {
		d.refreshWorkspaceOverview()
	}
	if overview != nil && string(overview.Workspace.ID) == selected {
		ui.Text(c, msg(c, "settings.workspaces.summary", map[string]any{
			"sessions": overview.Sessions, "active": overview.ActiveExecutions,
			"jobs": overview.Jobs, "ptys": overview.Ptys, "worktrees": overview.Worktrees,
		})).FontSize(12).TextColor(t.TextMuted)
	}

	workspaces := server.Workspaces()
	if len(workspaces) == 0 {
		settingsNote(c, "settings.workspaces.none", nil)
	} else {
		clientui.SettingsListCard(c, func() {
			for i, workspace := range workspaces {
				workspace, i := workspace, i
				clientui.SettingsListRow(c, clientui.SettingsListRowOptions{TopDivider: i > 0}, func() {
					ui.Column(c.Key("workspace-" + string(workspace.ID))).Gap(4).Children(func() {
						ui.Text(c, workspace.Name).FontSize(clientui.SettingsIntroSize)
						root := ui.Text(c, workspace.Root).Font("monospace").FontSize(12).
							TextColor(t.TextMuted).SingleLine().TruncateMiddle()
						clientui.Tooltip(c, root, workspace.Root)
						ui.Row(c).Gap(8).Children(func() {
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
							if ui.Button(c.Key("workspace-import"), msg(c, "settings.workspaces.import", nil)).
								Disabled(importBusy).Clicked() {
								d.importSessions(server, workspace)
							}
						})
					})
				})
			}
		})
	}
}

// workspacePathField is the add/relocate form: a typed path and the
// server's folder browser, with the primary action that commits it.
func (d *Desktop) workspacePathField(c *ui.Context, busy bool, mode string) {
	caption := ui.Text(c, msg(c, "settings.workspaces.root", nil)).FontSize(12).
		TextColor(c.Theme().TextMuted)
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		path := ui.TextInput(c.Key("workspace-root"), &d.workspaceRoot).
			Label(msg(c, "settings.workspaces.root", nil)).Font("monospace").
			Grow(1).LabelledBy(caption)
		if path.Submitted() && strings.TrimSpace(d.workspaceRoot) != "" && !busy {
			d.submitWorkspaceRoot(mode)
		}
		if ui.Button(c, msg(c, "settings.workspaces.browse", nil)).Clicked() {
			d.browseWorkspaceDirectories("")
		}
	})
	ui.Row(c).Gap(8).Children(func() {
		label := msg(c, "settings.workspaces.register", nil)
		if mode == "relocate" {
			label = msg(c, "settings.workspaces.relocate", nil)
		}
		if busy {
			label = msg(c, "settings.workspaces.adding", nil)
			if mode == "relocate" {
				label = msg(c, "settings.workspaces.updating", nil)
			}
		}
		if ui.PrimaryButton(c.Key("workspace-submit-root"), label).
			Disabled(busy || strings.TrimSpace(d.workspaceRoot) == "").Clicked() {
			d.submitWorkspaceRoot(mode)
		}
		if mode == "relocate" {
			if ui.Button(c, msg(c, "common.cancel", nil)).Clicked() {
				d.cancelWorkspaceEdit()
			}
		}
		ui.Spacer(c)
	})
}

// submitWorkspaceRoot runs the form's primary action for its mode.
func (d *Desktop) submitWorkspaceRoot(mode string) {
	if mode == "relocate" {
		d.relocateWorkspace()
		return
	}
	d.registerWorkspace()
}

func (d *Desktop) selectWorkspaceOverview(workspace clientcore.Workspace) {
	d.mu.Lock()
	d.workspaceMode = "overview"
	d.workspaceSelected = string(workspace.ID)
	d.workspaceRoot = workspace.Root
	d.workspaceName = workspace.Name
	d.workspaceOverview = nil
	d.workspaceOverviewTried = false
	d.workspaceBrowse = nil
	d.workspaceBrowseGen++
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
				d.workspaceErr = msgNow("settings.workspaces.addFailed", map[string]any{"error": err.Error()})
				d.mu.Unlock()
				return
			}
			d.workspaceErr = ""
			d.workspaceNote = msgNow("settings.workspaces.registered", nil)
			d.workspaceSelected = string(workspace.ID)
			d.workspaceMode = "overview"
			d.workspaceRoot = workspace.Root
			d.workspaceOverview = nil
			d.workspaceOverviewTried = false
			d.mu.Unlock()
			d.closeWorkspaceDialog()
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
				d.workspaceErr = msgNow("settings.workspaces.updateFailed", map[string]any{"error": err.Error()})
				d.mu.Unlock()
				return
			}
			d.workspaceErr = ""
			d.workspaceNote = msgNow(note, nil)
			d.workspaceMode = "overview"
			d.workspaceRoot = updated.Root
			d.workspaceName = updated.Name
			d.workspaceOverview = nil
			d.workspaceOverviewTried = false
			d.workspaceBrowse = nil
			d.workspaceBrowseGen++
			d.mu.Unlock()
		})
	}()
}

// importSessions imports a session archive into one workspace: the file
// picker names the export zip, the server validates it before it commits
// anything, and the note reports the created and skipped counts. The
// imported sessions reach the sidebar through their session.created events.
func (d *Desktop) importSessions(server *clientcore.ServerCore, workspace clientcore.Workspace) {
	d.mu.Lock()
	if d.workspaceImportBusy {
		d.mu.Unlock()
		return
	}
	d.workspaceImportBusy = true
	d.workspaceErr = ""
	d.workspaceNote = ""
	d.mu.Unlock()
	go func() {
		path := ""
		picked := false
		if d.cfg.PickArchive != nil {
			path, picked = d.cfg.PickArchive()
		} else {
			paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
				Title: msgNow("settings.workspaces.import", nil),
			})
			picked = err == nil && len(paths) > 0 && paths[0] != ""
			if picked {
				path = paths[0]
			}
		}
		if !picked {
			// The user cancelled the picker; the button comes back.
			d.onMain(func() {
				d.mu.Lock()
				d.workspaceImportBusy = false
				d.mu.Unlock()
			})
			return
		}
		file, err := os.Open(path)
		if err != nil {
			d.onMain(func() {
				d.mu.Lock()
				d.workspaceImportBusy = false
				d.workspaceErr = err.Error()
				d.mu.Unlock()
			})
			return
		}
		defer func() { _ = file.Close() }()
		result, err := server.Connection().ImportSession(context.Background(), clientcore.ParseID(string(workspace.ID)),
			filepath.Base(path), file)
		d.onMain(func() {
			d.mu.Lock()
			d.workspaceImportBusy = false
			if err != nil {
				d.workspaceErr = err.Error()
				d.mu.Unlock()
				return
			}
			d.workspaceNote = msgNow("settings.workspaces.imported", map[string]any{
				"created": result.Created, "skipped": result.Skipped,
			})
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
			Parent:  d.win,
			Type:    mygo.MessageWarning,
			Title:   msgNow("settings.workspaces.deleteTitle", map[string]any{"name": workspace.Name}),
			Message: workspace.Root,
			Detail:  msgNow("settings.workspaces.deleteBody", nil),
			Buttons: []string{msgNow("common.delete", nil), msgNow("common.cancel", nil)},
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
				d.workspaceErr = msgNow("settings.workspaces.deleteFailed", map[string]any{"error": err.Error()})
				d.mu.Unlock()
				return
			}
			d.workspaceErr = ""
			d.workspaceNote = msgNow("settings.workspaces.deleted", nil)
			d.workspaceSelected = ""
			d.workspaceMode = "register"
			d.workspaceOverview = nil
			d.workspaceOverviewTried = false
			d.workspaceBrowse = nil
			d.workspaceBrowseGen++
			if clearActive {
				d.activeSessionID = ""
			}
			d.mu.Unlock()
			d.discardDraft(string(workspace.ID))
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
	d.workspaceOverviewTried = true
	d.mu.Unlock()
	go func() {
		overview, err := server.Connection().WorkspaceOverview(context.Background(), clientcore.ID(selected))
		d.onMain(func() {
			d.mu.Lock()
			d.workspaceBusy = false
			if err != nil {
				d.workspaceErr = msgNow("settings.workspaces.overviewFailed", map[string]any{"error": err.Error()})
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
	d.workspaceBrowseGen++
	gen := d.workspaceBrowseGen
	d.workspaceBrowseBusy = true
	d.workspaceBrowseError = ""
	d.workspaceBrowseTarget = path
	d.workspaceBrowsePath = path
	d.mu.Unlock()
	go func() {
		listing, err := server.Connection().ServerDirectories(context.Background(), path)
		d.onMain(func() {
			d.mu.Lock()
			if gen != d.workspaceBrowseGen {
				// The dialog closed or another browse superseded this one.
				d.mu.Unlock()
				return
			}
			d.workspaceBrowseBusy = false
			if err != nil {
				d.workspaceBrowseError = workspaceBrowseErrorText(err)
				// The failed path was never opened: keep the current folder's
				// path in the field so the field and the list still agree.
				if d.workspaceBrowse != nil {
					d.workspaceBrowsePath = d.workspaceBrowse.Path
				}
				d.mu.Unlock()
				return
			}
			d.workspaceBrowseError = ""
			d.workspaceBrowse = listing
			d.workspaceBrowsePath = listing.Path
			d.workspaceSelectedPath = listing.Path
			d.workspaceRoot = listing.Path
			d.resetWorkspaceFolderListsLocked()
			d.mu.Unlock()
		})
	}()
}

// resetWorkspaceFolderListsLocked asks the next browser build to start
// both folder lists afresh: a new folder begins at its top with no row
// chosen (the folder itself is the selection). The list state is read by
// layout outside mu, so the reset happens on the UI thread in the build,
// not here. mu must be held.
func (d *Desktop) resetWorkspaceFolderListsLocked() {
	d.workspaceListsReset = true
}

func workspaceAPIError(err error) (*clientkit.APIError, bool) {
	var apiErr *clientkit.APIError
	ok := errors.As(err, &apiErr)
	return apiErr, ok
}

// workspaceBrowseErrorText keeps the server's own reason without the
// client's transport prefix; a non-API failure keeps its full text because
// the transport details are the only clue to what went wrong.
func workspaceBrowseErrorText(err error) string {
	if apiErr, ok := workspaceAPIError(err); ok && apiErr.Message != "" {
		return apiErr.Message
	}
	return err.Error()
}
