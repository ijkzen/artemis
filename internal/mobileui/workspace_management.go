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
	"github.com/ijkzen/artemis/internal/ui/icons"
)

func (m *Mobile) openWorkspaceEditor(mode string, workspace clientcore.Workspace) {
	m.workspaceMode = mode
	m.workspaceTarget = workspace.ID
	m.workspaceRootDraft = workspace.Root
	m.workspaceNameDraft = workspace.Name
	m.workspaceErr = ""
	m.workspaceOverview = nil
	m.workspaceBrowse = nil
	m.workspaceBrowseError = ""
}

func (m *Mobile) workspaceManagementSheet(c *ui.Context) {
	if m.workspaceMode == "" {
		return
	}
	t := c.Theme()
	ui.Overlay(c, func() {
		back := ui.Box(c.Key("workspace-backdrop")).Absolute().Left(0).Top(0).Right(0).Bottom(0).
			Center().Background(ui.RGBA(0, 0, 0, 0.4)).Modal()
		back.Children(func() {
			ui.Column(c.Key("workspace-card")).MaxWidth(420).MaxHeight(560).
				Padding(12, 14).Gap(8).Background(t.Background).Radius(10).
				Role(ui.RoleAlertDialog).Label("Project management").Children(func() {
				ui.Row(c).AlignItems(ui.Center).Children(func() {
					ui.Text(c, "Project management").Bold()
					ui.Spacer(c)
					if ui.Button(c, "").Label("Close workspace management").Children(func() {
						ui.Icon(c, icons.Close)
					}).Clicked() {
						m.workspaceMode = ""
						m.workspaceBrowse = nil
					}
				})
				if m.workspaceErr != "" {
					ui.Text(c, m.workspaceErr).TextColor(t.Danger).Role(ui.RoleAlert)
				}
				switch m.workspaceMode {
				case "register", "relocate":
					label := "Add project"
					if m.workspaceMode == "relocate" {
						label = "Relocate workspace root"
					}
					ui.Text(c, label).Bold()
					ui.TextInput(c.Key("mobile-workspace-root"), &m.workspaceRootDraft).Label("Project folder")
					if ui.Button(c, "Browse server directories").Clicked() {
						m.browseMobileWorkspaceDirectories("")
					}
					if ui.PrimaryButton(c.Key("mobile-workspace-submit"), label).Label("Submit project").
						Disabled(m.workspaceBusy || strings.TrimSpace(m.workspaceRootDraft) == "").Clicked() {
						if m.workspaceMode == "register" {
							m.registerMobileWorkspace()
						} else {
							m.updateMobileWorkspace(true)
						}
					}
				case "rename":
					ui.Text(c, "Rename workspace").Bold()
					ui.TextInput(c.Key("mobile-workspace-name"), &m.workspaceNameDraft).Label("Display name (optional)")
					if ui.PrimaryButton(c.Key("mobile-workspace-submit"), "Save name").Disabled(m.workspaceBusy).Clicked() {
						m.updateMobileWorkspace(false)
					}
				case "delete":
					ui.Text(c, "Delete project?").Bold()
					ui.Text(c, "All sessions and their history will be deleted. Active work stops. The root, worktrees, and user files stay on disk.")
					ui.Row(c).Gap(8).Children(func() {
						if ui.Button(c, "Cancel").Clicked() {
							m.workspaceMode = "overview"
						}
						if ui.Button(c, "Confirm delete").Disabled(m.workspaceBusy).Clicked() {
							m.deleteMobileWorkspace()
						}
					})
				case "overview":
					m.mobileWorkspaceOverviewView(c)
				}
				if m.workspaceBusy || m.workspaceBrowseBusy {
					ui.Text(c, "…").TextColor(t.TextMuted)
				}
				if m.workspaceBrowseError != "" {
					ui.Text(c, m.workspaceBrowseError).TextColor(t.Danger)
				}
				if m.workspaceBrowse != nil {
					m.mobileWorkspaceBrowser(c, m.workspaceBrowse)
				}
			})
		})
	})
}

func (m *Mobile) mobileWorkspaceOverviewView(c *ui.Context) {
	workspace, ok := m.mobileWorkspace(m.workspaceTarget)
	if !ok {
		m.workspaceMode = "register"
		return
	}
	ui.Text(c, workspace.Name).Bold()
	ui.Text(c, workspace.Root).FontSize(12)
	if m.workspaceOverview == nil && !m.workspaceBusy {
		m.refreshMobileWorkspaceOverview()
	}
	if overview := m.workspaceOverview; overview != nil {
		ui.Text(c, fmt.Sprintf("Sessions %d · Active %d · Jobs %d · PTYs %d · Worktrees %d",
			overview.Sessions, overview.ActiveExecutions, overview.Jobs, overview.Ptys, overview.Worktrees)).FontSize(12)
	}
	ui.Row(c).Gap(8).Children(func() {
		if ui.Button(c, "Open sessions").Clicked() {
			m.workspaceMode = ""
			m.pushRoute(route{kind: routeSessions, workspace: workspace.ID})
		}
		if ui.Button(c, "Rename").Clicked() {
			m.openWorkspaceEditor("rename", workspace)
		}
		if ui.Button(c, "Relocate root").Clicked() {
			m.openWorkspaceEditor("relocate", workspace)
		}
		if ui.Button(c, "Delete").Clicked() {
			m.openWorkspaceEditor("delete", workspace)
		}
	})
}

func (m *Mobile) mobileWorkspaceBrowser(c *ui.Context, listing *clientcore.ServerDirectoryList) {
	t := c.Theme()
	ui.Column(c.Key("mobile-workspace-browser")).Gap(4).Background(t.Surface).Children(func() {
		ui.Text(c, listing.Path).Bold()
		ui.Row(c).Gap(6).Children(func() {
			if parent, ok := listing.Parent.Get(); ok {
				if ui.Button(c, "Parent").Clicked() {
					m.browseMobileWorkspaceDirectories(parent)
				}
			}
			if ui.Button(c, "Home").Clicked() {
				m.browseMobileWorkspaceDirectories(listing.Home)
			}
			if ui.Button(c, "Use current").Clicked() {
				m.workspaceRootDraft = listing.Path
				m.workspaceBrowse = nil
			}
		})
		for _, entry := range listing.Items {
			entry := entry
			ui.Row(c.Key("mobile-dir-" + entry.Path)).Gap(6).Children(func() {
				if ui.Button(c, entry.Name).Clicked() {
					m.browseMobileWorkspaceDirectories(entry.Path)
				}
				if ui.Button(c, "Select").Clicked() {
					m.workspaceRootDraft = entry.Path
					m.workspaceBrowse = nil
				}
			})
		}
	})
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
				m.workspaceErr = err.Error()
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
				m.workspaceErr = err.Error()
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
				m.workspaceErr = err.Error()
				return
			}
			m.workspaceMode = ""
			m.workspaceOverview = nil
			m.mu.Lock()
			m.activeSessionID = ""
			m.mu.Unlock()
			m.composer.Reset()
			m.popToWorkspaces()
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
				m.workspaceErr = err.Error()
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
	m.workspaceBrowseBusy = true
	m.workspaceBrowseError = ""
	go func() {
		listing, err := server.Connection().ServerDirectories(context.Background(), path)
		m.onMain(func() {
			m.workspaceBrowseBusy = false
			if err != nil {
				m.workspaceBrowseError = err.Error()
			} else {
				m.workspaceBrowseError = ""
				m.workspaceBrowse = listing
			}
		})
	}()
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
