package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The Projects page: the server's projects as one list, its add action on
// the top bar. The folder forms — add and relocate — are the page's third
// level (workspaceFolderPage), and the sidebar's add opens the same picker in
// a dialog (workspace_picker.go). Neither takes a typed path: a project's
// folder always comes from the server's own folder picker.

// resetWorkspaceBrowseLocked drops the picker's listing, so the next browse
// starts at the server's home and a late reply from an earlier request is
// ignored. mu must be held.
func (d *Desktop) resetWorkspaceBrowseLocked() {
	d.workspaceBrowse = nil
	d.workspaceBrowseTarget = ""
	d.workspaceSelectedPath = ""
	d.workspaceShowHidden = false
	d.workspaceBrowseBusy = false
	d.workspaceBrowseError = ""
	d.workspaceBrowseGen++
	d.workspaceListsReset = true
}

// quickAddWorkspace opens the sidebar's add-project dialog and browses the
// server's home.
func (d *Desktop) quickAddWorkspace() {
	if _, _, ok := d.activeServer(); !ok {
		return
	}
	d.mu.Lock()
	d.workspaceErr = ""
	d.workspaceNote = ""
	d.resetWorkspaceBrowseLocked()
	d.mu.Unlock()
	d.workspaceDialog = true
	if d.win != nil {
		d.win.Show()
		d.win.Focus()
	}
	d.browseWorkspaceDirectories("")
}

// startWorkspaceRegistration opens the add page from the Projects listing,
// with no chosen folder and no listing from an earlier browse.
func (d *Desktop) startWorkspaceRegistration() {
	if _, _, ok := d.activeServer(); !ok {
		return
	}
	d.mu.Lock()
	d.workspaceErr = ""
	d.workspaceNote = ""
	d.resetWorkspaceBrowseLocked()
	d.workspaceFormMode = "register"
	d.workspaceFormTarget = ""
	d.mu.Unlock()
	d.workspaceFormOpen = true
	d.browseWorkspaceDirectories("")
}

// startWorkspaceRelocation opens the relocate page for one project: the
// same picker, pointed at a new folder for it.
func (d *Desktop) startWorkspaceRelocation(workspace clientcore.Workspace) {
	d.mu.Lock()
	d.workspaceSelected = string(workspace.ID)
	d.workspaceName = workspace.Name
	d.workspaceMode = "overview"
	d.workspaceOverview = nil
	d.workspaceOverviewGate = d.workspaceOverviewGate.Reset()
	d.workspaceErr = ""
	d.resetWorkspaceBrowseLocked()
	d.workspaceFormMode = "relocate"
	d.workspaceFormTarget = string(workspace.ID)
	d.mu.Unlock()
	d.workspaceFormOpen = true
	d.browseWorkspaceDirectories("")
}

// closeWorkspaceForm leaves the add or relocate page without applying it:
// a relocation returns to the project's summary, an add to the listing.
func (d *Desktop) closeWorkspaceForm() {
	if !d.workspaceFormOpen {
		return
	}
	d.workspaceFormOpen = false
	d.mu.Lock()
	d.workspaceErr = ""
	d.resetWorkspaceBrowseLocked()
	d.mu.Unlock()
}

// selectWorkspacePath records the folder the user clicked: it is the choice
// the form page and the dialog commit, until another folder is opened.
func (d *Desktop) selectWorkspacePath(path string) {
	d.mu.Lock()
	d.workspaceSelectedPath = path
	d.mu.Unlock()
}

// cancelWorkspaceEdit leaves the rename form without applying it.
func (d *Desktop) cancelWorkspaceEdit() {
	d.mu.Lock()
	d.workspaceErr = ""
	d.workspaceMode = "overview"
	if d.workspaceSelected == "" {
		d.workspaceMode = ""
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
	d.mu.Unlock()
	workspaces := server.Workspaces()

	// The top bar keeps the Agents page's anatomy: the count on the left,
	// the add action on the right.
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
		ui.Text(c, msg(c, "settings.workspaces.count", map[string]any{"count": len(workspaces)})).
			FontSize(clientui.SettingsIntroSize).TextColor(t.TextMuted)
		ui.Spacer(c)
		addLabel := msg(c, "settings.workspaces.add", nil)
		add := ui.ButtonBase(c.Key("workspaces-add")).
			Width(clientui.IconControlSize).Height(clientui.IconControlSize).Radius(6).Center().
			Label(addLabel)
		clientui.Tooltip(c, add, addLabel)
		add.Children(func() { ui.Icon(c, icons.Plus).FontSize(14).TextColor(t.TextMuted) })
		if add.Clicked() {
			d.startWorkspaceRegistration()
		}
		d.jumpScroll(add, "workspaces.add")
	})

	if errText != "" {
		settingsError(c, errText)
	}
	if note != "" {
		settingsSuccess(c, note)
	}

	if mode == "rename" {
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
	}

	// Stamp-gated silent refetch: first selection loads immediately and
	// server.WorkspaceStamp advances on coarse session/execution/job/project
	// lifecycle changes. Existing counters stay visible while refreshing.
	if selected != "" && !busy {
		d.refreshWorkspaceOverview()
	}
	if overview != nil && string(overview.Workspace.ID) == selected {
		ui.Text(c, msg(c, "settings.workspaces.summary", map[string]any{
			"sessions": overview.Sessions, "active": overview.ActiveExecutions,
			"jobs": overview.Jobs, "ptys": overview.Ptys, "worktrees": overview.Worktrees,
		})).FontSize(12).TextColor(t.TextMuted)
	}

	if len(workspaces) == 0 {
		settingsNote(c, "settings.workspaces.none", nil)
		return
	}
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
							d.startWorkspaceRelocation(workspace)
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

// workspaceFolderPage is the add and relocate page, the listing's third
// level: a breadcrumb back to the projects, the title with its one-line
// hint, and the server's folder picker in one card. There is no path field —
// the folder always comes from the picker — and the primary action commits
// the chosen folder.
func (d *Desktop) workspaceFolderPage(c *ui.Context) {
	t := c.Theme()
	_, _, serverOK := d.activeServer()
	d.mu.Lock()
	busy := d.workspaceBusy
	browseBusy := d.workspaceBrowseBusy
	errText := d.workspaceErr
	relocate := d.workspaceFormMode == "relocate"
	chosen := d.workspaceSelectedPath
	d.mu.Unlock()
	title := msg(c, "settings.workspaces.add", nil)
	hint := msg(c, "settings.workspaces.registerHint", nil)
	if relocate {
		title = msg(c, "settings.workspaces.relocate", nil)
		hint = ""
		if workspace, ok := d.selectedWorkspace(); ok {
			hint = msg(c, "settings.workspaces.relocateHint", map[string]any{"name": workspace.Name})
		}
	}
	clientui.SettingsBreadcrumb(c, []clientui.SettingsCrumb{
		{Label: msg(c, "settings.cat.workspaces", nil), OnPress: d.closeWorkspaceForm},
		{Label: title},
	})
	ui.Column(c).FillWidth().Gap(clientui.SettingsTitleToIntro).Children(func() {
		clientui.SettingsTitle(c, title)
		clientui.SettingsIntro(c, hint)
	})
	clientui.SettingsCard(c, func() {
		ui.Column(c).FillWidth().Padding(clientui.SettingsRowInsetY+4, 16).
			Gap(12).Children(func() {
			d.agentField(c, msg(c, "settings.workspaces.folderPath", nil), false, func() {
				d.workspaceBrowser(c, workspaceBrowserOptions{
					key:        "workspace-form",
					listHeight: workspaceFormList,
				})
			})
			// The choice under the list: the current folder, or the row the
			// user clicked.
			ui.Text(c, msg(c, "settings.workspaces.selectedFolder", nil)).FontSize(12).TextColor(t.TextMuted)
			if chosen == "" {
				ui.Text(c, msg(c, "settings.workspaces.noSelection", nil)).FontSize(12).TextColor(t.TextMuted)
			} else {
				clientui.Tooltip(c, ui.Text(c, chosen).Font("monospace").FontSize(12).SingleLine().TruncateMiddle(), chosen)
			}
			if errText != "" {
				settingsError(c, errText)
			}
			ui.Row(c).FillWidth().Gap(clientui.Space8).Children(func() {
				ui.Spacer(c)
				label := title
				if busy {
					label = msg(c, "settings.workspaces.adding", nil)
					if relocate {
						label = msg(c, "settings.workspaces.updating", nil)
					}
				}
				submit := ui.PrimaryButton(c.Key("workspace-submit-folder"), label).
					Disabled(!serverOK || busy || browseBusy || chosen == "")
				if submit.Clicked() {
					if relocate {
						d.relocateWorkspace()
					} else {
						d.registerWorkspace()
					}
				}
				if ui.Button(c, msg(c, "common.cancel", nil)).Clicked() {
					d.closeWorkspaceForm()
				}
			})
		})
	})
}

func (d *Desktop) selectWorkspaceOverview(workspace clientcore.Workspace) {
	d.mu.Lock()
	d.workspaceMode = "overview"
	d.workspaceSelected = string(workspace.ID)
	d.workspaceName = workspace.Name
	d.workspaceOverview = nil
	d.workspaceOverviewGate = d.workspaceOverviewGate.Reset()
	d.workspaceErr = ""
	d.mu.Unlock()
}

func (d *Desktop) editWorkspaceName(workspace clientcore.Workspace) {
	d.selectWorkspaceOverview(workspace)
	d.mu.Lock()
	d.workspaceMode = "rename"
	d.mu.Unlock()
}

// registerWorkspace adds the chosen folder as a project. The add page and
// the sidebar's dialog share it; each closes itself when the write lands.
func (d *Desktop) registerWorkspace() {
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	d.mu.Lock()
	root := d.workspaceSelectedPath
	if root == "" {
		d.mu.Unlock()
		return
	}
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
			d.workspaceName = workspace.Name
			d.workspaceOverview = nil
			d.workspaceOverviewGate = d.workspaceOverviewGate.Reset()
			d.mu.Unlock()
			if d.workspaceDialog {
				d.closeWorkspaceDialog()
				return
			}
			d.workspaceFormOpen = false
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

// relocateWorkspace points the project at the folder the picker chose.
func (d *Desktop) relocateWorkspace() {
	workspace, ok := d.selectedWorkspace()
	if !ok {
		return
	}
	d.mu.Lock()
	root := d.workspaceSelectedPath
	if root == "" {
		d.mu.Unlock()
		return
	}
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
			d.workspaceName = updated.Name
			d.workspaceOverview = nil
			d.workspaceOverviewGate = d.workspaceOverviewGate.Reset()
			d.mu.Unlock()
			d.workspaceFormOpen = false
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
			d.workspaceMode = ""
			d.workspaceOverview = nil
			d.workspaceOverviewGate = d.workspaceOverviewGate.Reset()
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
	gate, tok, start := d.workspaceOverviewGate.Begin(server.WorkspaceStamp())
	if !start {
		d.mu.Unlock()
		return
	}
	d.workspaceOverviewGate = gate
	d.mu.Unlock()
	go func() {
		overview, err := server.Connection().WorkspaceOverview(context.Background(), clientcore.ID(selected))
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			g, apply := d.workspaceOverviewGate.Done(tok)
			d.workspaceOverviewGate = g
			if !apply || d.workspaceSelected != selected {
				return
			}
			if err != nil {
				if d.workspaceOverview == nil {
					d.workspaceErr = msgNow("settings.workspaces.overviewFailed", map[string]any{"error": err.Error()})
				}
			} else {
				d.workspaceErr = ""
				d.workspaceOverview = overview
			}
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

// browseWorkspaceDirectories asks the server for one folder's subfolders. An
// empty path is the server's home.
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
	d.mu.Unlock()
	go func() {
		listing, err := server.Connection().ServerDirectories(context.Background(), path)
		d.onMain(func() {
			d.mu.Lock()
			if gen != d.workspaceBrowseGen {
				// The form closed or another browse superseded this one.
				d.mu.Unlock()
				return
			}
			d.workspaceBrowseBusy = false
			if err != nil {
				d.workspaceBrowseError = workspaceBrowseErrorText(err)
				d.mu.Unlock()
				return
			}
			d.workspaceBrowseError = ""
			d.workspaceBrowse = listing
			// The opened folder is the choice until a row is clicked.
			d.workspaceSelectedPath = listing.Path
			d.workspaceListsReset = true
			d.mu.Unlock()
		})
	}()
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
