package mobileui

import (
	"context"
	"os"
	"path/filepath"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The Workspaces page: the projects the server tracks, each with its facts
// and actions, and the add action. The actions open the workspace editor's
// sheet, the shell's own project form — overview, rename, relocate, delete —
// and the session import rides the system file picker.

// workspacesSettingsPage is the Workspaces category's page.
func (m *Mobile) workspacesSettingsPage(c *ui.Context) {
	t := c.Theme()
	server, _, ok := m.activeServer()
	addLabel := msg(c, "settings.workspaces.add", nil)
	ui.Column(c.Key("settings-workspaces")).Fill().Background(t.Background).Children(func() {
		m.settingsPageBar(c, "workspaces", func() {
			if clientui.QuietIcon(c, "workspaces-add", addLabel, addLabel, icons.Plus,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.startWorkspaceRegistration()
			}
		})
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).Padding(4, 16, 24, 16).Gap(16).FillWidth().Children(func() {
				m.settingsIntro(c, "workspaces")
				if !ok {
					ui.Text(c, msg(c, "settings.servers.none", nil)).TextColor(t.TextMuted)
					return
				}
				m.mu.Lock()
				importBusy := m.workspaceImportBusy
				m.mu.Unlock()
				if importBusy {
					ui.Text(c, msg(c, "settings.workspaces.importing", nil)).TextColor(t.TextMuted).FontSize(13)
				}
				workspaces := server.Workspaces()
				if len(workspaces) == 0 {
					ui.Text(c, msg(c, "settings.workspaces.none", nil)).TextColor(t.TextMuted)
				} else {
					clientui.SettingsListCard(c, func() {
						for i, workspace := range workspaces {
							workspace, i := workspace, i
							clientui.SettingsListRow(c, clientui.SettingsListRowOptions{TopDivider: i > 0}, func() {
								m.workspaceRowActions(c, server, workspace)
							})
						}
					})
				}
			})
		})
	})
}

// workspaceRowActions is one project's row: its name, its root, and the
// actions the desktop row's buttons carry, as touch icons. A rename or a
// relocation opens the editor's form; the delete confirms in it.
func (m *Mobile) workspaceRowActions(c *ui.Context, server *clientcore.ServerCore, workspace clientcore.Workspace) {
	t := c.Theme()
	m.mu.Lock()
	busy := m.workspaceBusy
	importBusy := m.workspaceImportBusy
	m.mu.Unlock()
	detailsLabel := msg(c, "settings.workspaces.details", nil)
	renameLabel := msg(c, "settings.workspaces.rename", nil)
	relocateLabel := msg(c, "settings.workspaces.relocate", nil)
	importLabel := msg(c, "settings.workspaces.import", nil)
	deleteLabel := msg(c, "settings.workspaces.delete", nil)
	ui.Column(c.Key("workspace-" + string(workspace.ID))).Gap(4).FillWidth().Children(func() {
		ui.Text(c, workspace.Name).FontSize(14).SingleLine()
		ui.Text(c, workspace.Root).Font("monospace").FontSize(12).
			TextColor(t.TextMuted).SingleLine()
		ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
			if clientui.QuietIcon(c, "workspace-view-"+string(workspace.ID), detailsLabel, detailsLabel, icons.Info,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.openWorkspaceEditor("overview", workspace)
			}
			if clientui.QuietIcon(c, "workspace-rename-"+string(workspace.ID), renameLabel, renameLabel, icons.Pencil,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.openWorkspaceEditor("rename", workspace)
			}
			if clientui.QuietIcon(c, "workspace-relocate-"+string(workspace.ID), relocateLabel, relocateLabel, icons.FolderOpen,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.openWorkspaceEditor("relocate", workspace)
			}
			if clientui.QuietIcon(c, "workspace-import-"+string(workspace.ID), importLabel, importLabel, icons.Paperclip,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).
				Disabled(busy || importBusy).Clicked() {
				m.importSessions(server, workspace)
			}
			if clientui.QuietIcon(c, "workspace-delete-"+string(workspace.ID), deleteLabel, deleteLabel, icons.Trash,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Disabled(busy).Clicked() {
				m.openWorkspaceEditor("delete", workspace)
			}
		})
	})
}

// startWorkspaceRegistration opens the add form, the shell's own project
// sheet, from the settings page.
func (m *Mobile) startWorkspaceRegistration() {
	if _, _, ok := m.activeServer(); !ok {
		return
	}
	m.mu.Lock()
	m.workspaceErr = ""
	m.mu.Unlock()
	m.openWorkspaceEditor("register", clientcore.Workspace{})
}

// importSessions imports a session archive into one workspace: the file
// picker names the export zip, the server validates it before it commits
// anything, and the note reports the created and skipped counts. The
// imported sessions reach the sidebar through their session.created events.
func (m *Mobile) importSessions(server *clientcore.ServerCore, workspace clientcore.Workspace) {
	m.mu.Lock()
	if m.workspaceImportBusy {
		m.mu.Unlock()
		return
	}
	m.workspaceImportBusy = true
	m.mu.Unlock()
	go func() {
		open := m.openFileDialog
		if open == nil {
			open = mygo.Dialog.Open
		}
		paths, err := open(mygo.OpenDialogOptions{
			Title: msgNow("settings.workspaces.import", nil),
		})
		picked := err == nil && len(paths) > 0 && paths[0] != ""
		if !picked {
			// The user cancelled the picker; the button comes back.
			m.onMain(func() {
				m.mu.Lock()
				m.workspaceImportBusy = false
				m.mu.Unlock()
			})
			return
		}
		path := paths[0]
		file, err := os.Open(path)
		if err != nil {
			m.onMain(func() {
				m.mu.Lock()
				m.workspaceImportBusy = false
				m.workspaceErr = err.Error()
				m.mu.Unlock()
			})
			return
		}
		defer func() { _ = file.Close() }()
		result, err := server.Connection().ImportSession(context.Background(), clientcore.ParseID(string(workspace.ID)),
			filepath.Base(path), file)
		m.onMain(func() {
			m.mu.Lock()
			m.workspaceImportBusy = false
			if err != nil {
				m.workspaceErr = err.Error()
				m.mu.Unlock()
				return
			}
			m.workspaceErr = ""
			m.pendingToast = &ui.Toast{Title: msgNow("settings.workspaces.imported", map[string]any{
				"created": result.Created, "skipped": result.Skipped,
			}), Type: "success"}
			m.mu.Unlock()
		})
	}()
}
