package ui

import (
	"context"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// Unified ZCode-style ProjectEditor modal and Settings third-level page.
// Both edit one unsaved clientui.ProjectEditorDraft; adding/removing roots or
// switching primary touches only the draft until Save / Create is pressed.

func workspaceRootPaths(ws clientcore.Workspace) []string {
	if len(ws.Roots) > 0 {
		out := make([]string, 0, len(ws.Roots))
		for _, r := range ws.Roots {
			out = append(out, r.Root)
		}
		return out
	}
	if ws.Root != "" {
		return []string{ws.Root}
	}
	return []string{}
}

func workspacePrimaryRoot(ws clientcore.Workspace) string {
	if ws.Root != "" {
		return ws.Root
	}
	for _, r := range ws.Roots {
		if r.IsPrimary {
			return r.Root
		}
	}
	return ""
}

func workspacePrimaryStatus(ws clientcore.Workspace) string {
	return string(ws.PrimaryRootStatus.Or("available"))
}

func workspacePrimaryUnavailable(ws clientcore.Workspace) bool {
	return workspacePrimaryStatus(ws) != "available"
}

func workspacePrimaryDisabledLabel(ws clientcore.Workspace) string {
	switch workspacePrimaryStatus(ws) {
	case "missing":
		return msgNow("project.primaryRootMissing", nil)
	case "unavailable":
		return msgNow("project.primaryRootUnavailable", nil)
	default:
		return ""
	}
}

func projectEditorServerErrorText(err error) string {
	if err == nil {
		return ""
	}
	if apiErr, ok := workspaceAPIError(err); ok {
		switch apiErr.Code {
		case "invalid_root", "invalid_primary_root":
			return msgNow("project.invalidRoot", nil)
		case "workspace_conflict":
			return msgNow("project.conflict", nil)
		case "primary_root_missing":
			return msgNow("project.primaryRootMissing", nil)
		case "primary_root_unavailable":
			return msgNow("project.primaryRootUnavailable", nil)
		default:
			if apiErr.Message != "" {
				return apiErr.Message
			}
		}
	}
	return msgNow("project.invalidRoot", nil)
}

// openProjectEditorCreate opens the sidebar/composer create-project dialog.
func (d *Desktop) openProjectEditorCreate() {
	if _, _, ok := d.activeServer(); !ok {
		return
	}
	d.mu.Lock()
	d.projectEditorGen++
	d.projectEditor = clientui.NewProjectEditorCreateDraft()
	d.workspaceFormOpen = false
	d.workspaceErr = ""
	d.workspaceNote = ""
	d.resetWorkspaceBrowseLocked()
	d.mu.Unlock()
	d.workspaceDialog = true
	if d.win != nil {
		d.win.Show()
		d.win.Focus()
	}
}

// openProjectEditorEdit opens the edit-project dialog for one project.
func (d *Desktop) openProjectEditorEdit(workspace clientcore.Workspace) {
	if _, _, ok := d.activeServer(); !ok {
		return
	}
	d.mu.Lock()
	d.projectEditorGen++
	d.projectEditor = clientui.NewProjectEditorEditDraft(string(workspace.ID), workspace.Revision,
		workspace.Name, workspaceRootPaths(workspace), workspacePrimaryRoot(workspace))
	d.workspaceFormOpen = false
	d.workspaceSelected = string(workspace.ID)
	d.workspaceErr = ""
	d.resetWorkspaceBrowseLocked()
	d.mu.Unlock()
	d.workspaceDialog = true
}

// openProjectEditorPageCreate opens the Settings -> Projects third-level
// create editor page (same shared form, full page).
func (d *Desktop) openProjectEditorPageCreate() {
	if _, _, ok := d.activeServer(); !ok {
		return
	}
	d.mu.Lock()
	d.projectEditorGen++
	d.projectEditor = clientui.NewProjectEditorCreateDraft()
	d.workspaceDialog = false
	d.workspaceErr = ""
	d.resetWorkspaceBrowseLocked()
	d.mu.Unlock()
	d.workspaceFormOpen = true
}

// openProjectEditorPageEdit opens the Settings third-level edit page for one project.
func (d *Desktop) openProjectEditorPageEdit(workspace clientcore.Workspace) {
	if _, _, ok := d.activeServer(); !ok {
		return
	}
	d.mu.Lock()
	d.projectEditorGen++
	d.projectEditor = clientui.NewProjectEditorEditDraft(string(workspace.ID), workspace.Revision,
		workspace.Name, workspaceRootPaths(workspace), workspacePrimaryRoot(workspace))
	d.workspaceDialog = false
	d.workspaceSelected = string(workspace.ID)
	d.workspaceErr = ""
	d.resetWorkspaceBrowseLocked()
	d.mu.Unlock()
	d.workspaceFormOpen = true
}

func (d *Desktop) closeProjectEditor() {
	d.workspaceDialog = false
	d.workspaceFormOpen = false
	d.mu.Lock()
	d.projectEditor = nil
	d.projectEditorGen++
	d.workspaceErr = ""
	d.resetWorkspaceBrowseLocked()
	d.mu.Unlock()
}

func (d *Desktop) startProjectEditorBrowse() {
	d.mu.Lock()
	draft := d.projectEditor
	if draft == nil || draft.Busy {
		d.mu.Unlock()
		return
	}
	draft.Browsing = true
	draft.ErrText = ""
	d.resetWorkspaceBrowseLocked()
	d.mu.Unlock()
	d.browseWorkspaceDirectories("")
}

func (d *Desktop) chooseProjectEditorFolder() {
	d.mu.Lock()
	defer d.mu.Unlock()
	draft := d.projectEditor
	if draft == nil || !draft.Browsing || d.workspaceBrowseBusy || d.workspaceSelectedPath == "" {
		return
	}
	draft.AddRoot(d.workspaceSelectedPath)
	d.workspaceSelectedPath = ""
}

func (d *Desktop) handleProjectEditorFooterAction(draft *clientui.ProjectEditorDraft, action clientui.ProjectEditorFooterAction) {
	switch action {
	case clientui.ProjectEditorFooterNone:
		return
	case clientui.ProjectEditorFooterCancelBrowse:
		d.mu.Lock()
		draft.Browsing = false
		draft.ErrText = ""
		d.mu.Unlock()
	case clientui.ProjectEditorFooterChoose:
		d.chooseProjectEditorFolder()
	case clientui.ProjectEditorFooterCancel:
		d.closeProjectEditor()
	case clientui.ProjectEditorFooterSave:
		d.saveProjectEditor(draft)
	case clientui.ProjectEditorFooterDelete:
		d.deleteFromProjectEditor(draft)
	}
}

func (d *Desktop) deleteFromProjectEditor(draft *clientui.ProjectEditorDraft) {
	server, _, ok := d.activeServer()
	if !ok || !draft.Editing {
		return
	}
	for _, ws := range server.Workspaces() {
		if string(ws.ID) == draft.WorkspaceID {
			d.requestProjectDelete(ws)
			return
		}
	}
}

func (d *Desktop) saveProjectEditor(draft *clientui.ProjectEditorDraft) {
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	d.mu.Lock()
	if d.projectEditor != draft || draft.Busy {
		d.mu.Unlock()
		return
	}
	draft.Busy = true
	draft.ErrText = ""
	roots := append([]string(nil), draft.Roots...)
	if roots == nil {
		roots = []string{}
	}
	primary := draft.Primary
	nameEdited := draft.NameEdited
	name := strings.TrimSpace(draft.Name)
	editing := draft.Editing
	wsID := clientcore.ParseID(draft.WorkspaceID)
	baseRev := draft.BaseRevision
	d.mu.Unlock()

	go func() {
		if editing {
			req := clientcore.UpdateWorkspaceRequest{
				BaseRevision: baseRev,
				Roots:        roots,
			}
			if primary != "" {
				req.PrimaryRoot.Set = true
				req.PrimaryRoot.Value = primary
			}
			if nameEdited {
				req.Name.Set = true
				req.Name.Value = name
			}
			_, err := server.Connection().UpdateWorkspace(context.Background(), wsID, req)
			d.onMain(func() { d.finishProjectEditorSave(server, draft, err) })
			return
		}
		req := &clientcore.CreateWorkspaceRequest{Roots: roots}
		if primary != "" {
			req.PrimaryRoot.Set = true
			req.PrimaryRoot.Value = primary
		}
		if nameEdited && name != "" {
			req.Name.Set = true
			req.Name.Value = name
		}
		req.DefaultName.Set = true
		req.DefaultName.Value = msgNow("project.editor.new", nil)
		_, err := server.Connection().CreateWorkspaceWith(context.Background(), req)
		d.onMain(func() { d.finishProjectEditorSave(server, draft, err) })
	}()
}

func (d *Desktop) finishProjectEditorSave(server *clientcore.ServerCore, draft *clientui.ProjectEditorDraft, err error) {
	d.mu.Lock()
	if d.projectEditor != draft {
		d.mu.Unlock()
		return
	}
	draft.Busy = false
	d.mu.Unlock()
	if err != nil {
		d.mu.Lock()
		draft.ErrText = projectEditorServerErrorText(err)
		d.mu.Unlock()
		if apiErr, ok := workspaceAPIError(err); ok && apiErr.Code == "workspace_conflict" {
			go func() { _ = server.RefreshLists(context.Background()) }()
		}
		return
	}
	wsID := draft.WorkspaceID
	d.closeProjectEditor()
	// Keep current page/session/draft untouched; refresh project list and
	// catalog for the open draft of the edited project so slash entries update.
	go func() {
		_ = server.RefreshLists(context.Background())
		d.onMain(func() {
			if d.draftWorkspace == wsID {
				d.refreshCommands(clientcore.ParseID(wsID))
				d.refreshSkills(clientcore.ParseID(wsID))
			}
		})
	}()
}

// projectEditorDialogView renders the modal ProjectEditor (form or embedded
// server directory browser sub-view).
func (d *Desktop) projectEditorDialogView(c *ui.Context) {
	if !d.workspaceDialog {
		return
	}
	d.mu.Lock()
	draft := d.projectEditor
	if draft == nil {
		d.mu.Unlock()
		d.workspaceDialog = false
		return
	}
	busy := draft.Busy
	browsing := draft.Browsing
	browseBusy := d.workspaceBrowseBusy
	chosen := d.workspaceSelectedPath
	d.mu.Unlock()

	title := msg(c, "project.editor.create", nil)
	if browsing {
		title = msg(c, "project.editor.browse", nil)
	} else if draft.Editing {
		title = msg(c, "project.editor.edit", nil)
	}
	dialog, dismissed := clientui.Modal(c, "project-editor", d.workspaceDialog, func() {
		ui.Column(c).FillWidth().Gap(12).Children(func() {
			ui.Text(c, title).Bold().FontSize(15)
			if browsing {
				d.workspaceBrowser(c, workspaceBrowserOptions{
					key:        "project-editor-browse",
					listHeight: workspaceDialogList,
				})
			} else if clientui.ProjectEditorFormBody(c, clientui.ProjectEditorFormOptions{Draft: draft}) {
				d.startProjectEditorBrowse()
			}
		})
		action := clientui.ProjectEditorFooter(c, "project-editor-dialog", draft, browsing, chosen == "" || browseBusy)
		d.handleProjectEditorFooterAction(draft, action)
	})
	dialog.Width(workspaceDialogWidth).Label(title)
	if dismissed {
		d.mu.Lock()
		lockedBusy := d.projectEditor != nil && d.projectEditor.Busy
		d.mu.Unlock()
		if lockedBusy || busy {
			d.workspaceDialog = true
			return
		}
		d.closeProjectEditor()
	}
}

// workspaceEditorPage renders the Settings third-level ProjectEditor page.
func (d *Desktop) workspaceEditorPage(c *ui.Context) {
	_, _, serverOK := d.activeServer()
	d.mu.Lock()
	draft := d.projectEditor
	if draft == nil {
		d.mu.Unlock()
		d.workspaceFormOpen = false
		return
	}
	browsing := draft.Browsing
	browseBusy := d.workspaceBrowseBusy
	chosen := d.workspaceSelectedPath
	d.mu.Unlock()

	title := msg(c, "project.editor.create", nil)
	if browsing {
		title = msg(c, "project.editor.browse", nil)
	} else if draft.Editing {
		title = msg(c, "project.editor.edit", nil)
	}
	clientui.SettingsBreadcrumb(c, []clientui.SettingsCrumb{
		{Label: msg(c, "settings.cat.workspaces", nil), OnPress: d.closeWorkspaceForm},
		{Label: title},
	})
	clientui.SettingsTitle(c, title)
	clientui.SettingsCard(c, func() {
		ui.Column(c).FillWidth().Padding(clientui.SettingsRowInsetY+4, 16).
			Gap(12).Children(func() {
			if browsing {
				d.workspaceBrowser(c, workspaceBrowserOptions{
					key:        "project-editor-page-browse",
					listHeight: workspaceFormList,
				})
			} else if clientui.ProjectEditorFormBody(c, clientui.ProjectEditorFormOptions{Draft: draft}) {
				d.startProjectEditorBrowse()
			}
			action := clientui.ProjectEditorFooter(c, "project-editor-page", draft, browsing, !serverOK || chosen == "" || browseBusy)
			d.handleProjectEditorFooterAction(draft, action)
		})
	})
}
