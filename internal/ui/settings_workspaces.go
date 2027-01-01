package ui

import (
	"context"
	"errors"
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
// the top bar opening the multi-directory create page. Both creation and
// editing use the shared ProjectEditor (name + source folders + primary),
// never a bare folder picker or a separate relocate form.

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

// quickAddWorkspace opens the sidebar's create-project editor dialog.
func (d *Desktop) quickAddWorkspace() {
	d.openProjectEditorCreate()
}

// startWorkspaceRegistration opens the Settings add page with a fresh editor.
func (d *Desktop) startWorkspaceRegistration() {
	d.openProjectEditorPageCreate()
}

// closeWorkspaceForm leaves the third-level editor page without applying it.
func (d *Desktop) closeWorkspaceForm() {
	d.closeProjectEditor()
}

// selectWorkspacePath records the folder the user clicked in the server
// directory browser sub-view.
func (d *Desktop) selectWorkspacePath(path string) {
	d.mu.Lock()
	d.workspaceSelectedPath = path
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
					if rootLabel := workspace.Root; rootLabel != "" {
						root := ui.Text(c, rootLabel).Font("monospace").FontSize(12).
							TextColor(t.TextMuted).SingleLine().TruncateMiddle()
						clientui.Tooltip(c, root, rootLabel)
					}
					ui.Row(c).Gap(8).Children(func() {
						if ui.Button(c.Key("workspace-view"), msg(c, "settings.workspaces.details", nil)).Clicked() {
							d.selectWorkspaceOverview(workspace)
						}
						if ui.Button(c.Key("workspace-edit"), msg(c, "project.editor.edit", nil)).Clicked() {
							d.openProjectEditorPageEdit(workspace)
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

// workspaceFolderPage is the Projects listing's third level: the shared
// multi-directory create editor page (with an embedded browser sub-view).
func (d *Desktop) workspaceFolderPage(c *ui.Context) {
	d.workspaceEditorPage(c)
}

func (d *Desktop) selectWorkspaceOverview(workspace clientcore.Workspace) {
	d.mu.Lock()
	d.workspaceSelected = string(workspace.ID)
	d.workspaceOverview = nil
	d.workspaceOverviewGate = d.workspaceOverviewGate.Reset()
	d.workspaceErr = ""
	d.mu.Unlock()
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
