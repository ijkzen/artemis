package mobileui

import (
	"context"
	"errors"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

// Multi-directory ProjectEditor on mobile: one shared draft rendered either
// in the project bottom sheet (modes "create"/"edit") or on the Settings
// third-level add page (route path workspaceFormRoutePath).

func mobileWorkspaceRootPaths(ws clientcore.Workspace) []string {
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

func mobileWorkspacePrimary(ws clientcore.Workspace) string {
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

func mobilePrimaryStatus(ws clientcore.Workspace) string {
	return string(ws.PrimaryRootStatus.Or("available"))
}

func mobilePrimaryUnavailable(ws clientcore.Workspace) bool {
	return mobilePrimaryStatus(ws) != "available"
}

func mobilePrimaryDisabledHint(ws clientcore.Workspace) string {
	switch mobilePrimaryStatus(ws) {
	case "missing":
		return msgNow("project.primaryRootMissing", nil)
	case "unavailable":
		return msgNow("project.primaryRootUnavailable", nil)
	default:
		return ""
	}
}

func mobileAPIErrorInfo(err error) (string, string, bool) {
	if err == nil {
		return "", "", false
	}
	var apiErr *clientkit.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Code, apiErr.Message, true
	}
	return "", "", false
}

func mobileProjectErrorText(err error) string {
	if err == nil {
		return ""
	}
	if code, msgText, ok := mobileAPIErrorInfo(err); ok {
		switch code {
		case "invalid_root", "invalid_primary_root":
			return msgNow("project.invalidRoot", nil)
		case "workspace_conflict":
			return msgNow("project.conflict", nil)
		case "primary_root_missing":
			return msgNow("project.primaryRootMissing", nil)
		case "primary_root_unavailable":
			return msgNow("project.primaryRootUnavailable", nil)
		default:
			if msgText != "" {
				return msgText
			}
		}
	}
	return msgNow("project.invalidRoot", nil)
}

func mobileProjectToastError(err error) string {
	if code, _, ok := mobileAPIErrorInfo(err); ok {
		switch code {
		case "primary_root_missing":
			return msgNow("project.primaryRootMissing", nil)
		case "primary_root_unavailable":
			return msgNow("project.primaryRootUnavailable", nil)
		}
	}
	return mobileWorkspaceErrorText(err)
}

// openMobileProjectEditorCreate opens the bottom sheet in create mode with a
// fresh empty draft (nothing browsed or created until user acts).
func (m *Mobile) openMobileProjectEditorCreate() {
	if _, _, ok := m.activeServer(); !ok {
		return
	}
	m.projectEditor = clientui.NewProjectEditorCreateDraft()
	m.workspaceMode = "create"
	m.workspaceTarget = ""
	m.workspaceErr = ""
	m.workspaceOverview = nil
	m.resetMobileWorkspaceBrowser()
	m.workspaceRootDraft = ""
	m.workspaceEditorOpen = true
}

// openMobileProjectEditorEdit opens the bottom sheet in edit mode for one project.
func (m *Mobile) openMobileProjectEditorEdit(ws clientcore.Workspace) {
	if _, _, ok := m.activeServer(); !ok {
		return
	}
	m.projectEditor = clientui.NewProjectEditorEditDraft(string(ws.ID), ws.Revision,
		ws.Name, mobileWorkspaceRootPaths(ws), mobileWorkspacePrimary(ws))
	m.workspaceMode = "edit"
	m.workspaceTarget = ws.ID
	m.workspaceErr = ""
	m.workspaceOverview = nil
	m.resetMobileWorkspaceBrowser()
	m.workspaceRootDraft = ""
	m.workspaceEditorOpen = true
}

// openMobileProjectEditorPage initializes the create draft for the Settings
// third-level page before its route is pushed.
func (m *Mobile) openMobileProjectEditorPage() {
	m.projectEditor = clientui.NewProjectEditorCreateDraft()
	m.workspaceErr = ""
	m.resetMobileWorkspaceBrowser()
	m.workspaceRootDraft = ""
}

func (m *Mobile) closeMobileProjectEditorPage() {
	m.projectEditor = nil
	m.resetMobileWorkspaceBrowser()
	m.workspaceRootDraft = ""
	m.workspaceErr = ""
}

func (m *Mobile) startMobileProjectEditorBrowse() {
	draft := m.projectEditor
	if draft == nil || draft.Busy {
		return
	}
	draft.Browsing = true
	draft.ErrText = ""
	m.resetMobileWorkspaceBrowser()
	m.workspaceRootDraft = ""
	m.browseMobileWorkspaceDirectories("")
}

func (m *Mobile) chooseMobileProjectEditorFolder() {
	draft := m.projectEditor
	if draft == nil || !draft.Browsing || m.workspaceBrowseBusy || m.workspaceRootDraft == "" {
		return
	}
	draft.AddRoot(m.workspaceRootDraft)
	m.workspaceRootDraft = ""
}

func (m *Mobile) mobileProjectEditorIsPage() bool {
	return m.settingsRouterPath() == workspaceFormRoutePath
}

// mobileProjectEditorFooter builds touch-sized buttons for the editor's
// form or browser view on sheet or page, invoking actions on tap.
func (m *Mobile) mobileProjectEditorFooter(c *ui.Context, keyPrefix string, draft *clientui.ProjectEditorDraft, browseMode bool, onAction func(action string)) {
	row := ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center)
	row.Children(func() {
		if browseMode {
			if clientui.TouchButton(c, clientui.TouchButtonOptions{
				Key: keyPrefix + "-browse-cancel", Label: msg(c, "common.cancel", nil), Disabled: draft.Busy,
			}).Clicked() {
				onAction("cancelBrowse")
			}
			ui.Spacer(c)
			chooseDisabled := draft.Busy || m.workspaceBrowseBusy || m.workspaceRootDraft == ""
			if clientui.TouchButton(c, clientui.TouchButtonOptions{
				Key: keyPrefix + "-browse-choose", Label: msg(c, "project.editor.browse", nil), Primary: true, Disabled: chooseDisabled,
			}).Clicked() {
				onAction("choose")
			}
			return
		}
		if draft.Editing {
			if clientui.TouchButton(c, clientui.TouchButtonOptions{
				Key: keyPrefix + "-delete", Label: msg(c, "project.editor.delete", nil), Destructive: true, Disabled: draft.Busy,
			}).Clicked() {
				onAction("delete")
			}
		}
		ui.Spacer(c)
		if clientui.TouchButton(c, clientui.TouchButtonOptions{
			Key: keyPrefix + "-cancel", Label: msg(c, "common.cancel", nil), Disabled: draft.Busy,
		}).Clicked() {
			onAction("cancel")
		}
		label := msg(c, "project.editor.create", nil)
		if draft.Editing {
			label = msg(c, "common.save", nil)
		}
		if clientui.TouchButton(c, clientui.TouchButtonOptions{
			Key: keyPrefix + "-save", Label: label, Primary: true, Disabled: draft.Busy,
		}).Clicked() {
			onAction("save")
		}
	})
}

func (m *Mobile) handleMobileProjectEditorAction(draft *clientui.ProjectEditorDraft, action string) {
	if draft == nil {
		return
	}
	switch action {
	case "cancelBrowse":
		draft.Browsing = false
		draft.ErrText = ""
	case "choose":
		m.chooseMobileProjectEditorFolder()
	case "cancel":
		if m.mobileProjectEditorIsPage() {
			m.closeWorkspaceAddPage()
		} else {
			m.closeWorkspaceEditor()
		}
	case "save":
		m.saveMobileProjectEditor(draft)
	case "delete":
		m.workspaceMode = "delete"
		m.workspaceTarget = clientcore.ParseID(draft.WorkspaceID)
		m.workspaceErr = ""
		m.projectEditor = nil
	}
}

func (m *Mobile) saveMobileProjectEditor(draft *clientui.ProjectEditorDraft) {
	server, _, ok := m.activeServer()
	if !ok || draft.Busy {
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
	go func() {
		if editing {
			req := clientcore.UpdateWorkspaceRequest{BaseRevision: baseRev, Roots: roots}
			if primary != "" {
				req.PrimaryRoot.Set = true
				req.PrimaryRoot.Value = primary
			}
			if nameEdited {
				req.Name.Set = true
				req.Name.Value = name
			}
			_, err := server.Connection().UpdateWorkspace(context.Background(), wsID, req)
			m.onMain(func() { m.finishMobileProjectEditorSave(server, draft, err) })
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
		m.onMain(func() { m.finishMobileProjectEditorSave(server, draft, err) })
	}()
}

func (m *Mobile) finishMobileProjectEditorSave(server *clientcore.ServerCore, draft *clientui.ProjectEditorDraft, err error) {
	if m.projectEditor != draft {
		return
	}
	draft.Busy = false
	if err != nil {
		draft.ErrText = mobileProjectErrorText(err)
		if code, _, ok := mobileAPIErrorInfo(err); ok && code == "workspace_conflict" {
			go func() { _ = server.RefreshLists(context.Background()) }()
		}
		return
	}
	wsID := draft.WorkspaceID
	if m.mobileProjectEditorIsPage() {
		m.closeMobileProjectEditorPage()
		m.leaveSettingsFormPath(workspaceFormRoutePath)
	} else {
		m.closeWorkspaceEditor()
	}
	// Stay on the current session/draft; refresh the project list and slash
	// catalogs for the open draft if its project was edited.
	go func() {
		_ = server.RefreshLists(context.Background())
		m.onMain(func() {
			if m.draftWorkspaceOpen(wsID) {
				m.refreshCommands(clientcore.ParseID(wsID))
				m.refreshSkills(clientcore.ParseID(wsID))
			}
		})
	}()
}

func (m *Mobile) draftWorkspaceOpen(id string) bool {
	if top, active := m.draftActive(); active {
		return string(top.workspace) == id
	}
	return false
}

// prepareMobileProjectDraft resolves a project's primary directory on the
// server (initializing 0-root default root and checking availability) before
// pushing its draft route. Failure keeps the current page and queues a short
// toast; superseded intents discard late replies. Loose tasks bypass prepare.
func (m *Mobile) prepareMobileProjectDraft(workspace string) {
	server, _, ok := m.activeServer()
	if !ok || workspace == "" || m.composer.sending {
		return
	}
	if clientcore.IsLooseWorkspace(clientcore.ParseID(workspace)) {
		m.openDraft(workspace)
		return
	}
	if top, active := m.draftActive(); active && string(top.workspace) == workspace {
		m.composer.focus()
		return
	}
	m.mu.Lock()
	m.prepareDraftGen++
	gen := m.prepareDraftGen
	m.mu.Unlock()
	go func() {
		_, err := server.Connection().PrepareWorkspaceSession(context.Background(), clientcore.ParseID(workspace))
		m.onMain(func() {
			m.mu.Lock()
			if gen != m.prepareDraftGen {
				m.mu.Unlock()
				return
			}
			m.mu.Unlock()
			if err != nil {
				m.mu.Lock()
				m.pendingToast = &ui.Toast{Title: mobileProjectToastError(err), Type: "error"}
				m.mu.Unlock()
				return
			}
			// Defer the router push to m.view's flushPendingRouterNav: in
			// headless tests m.onMain runs on a worker goroutine between build
			// and layout, where touching ui.Router races layoutTree.
			m.queueSessionsNav("open-draft", workspace)
		})
	}()
}

// editDraftProjectMobile opens the edit-project sheet for the open draft's project.
func (m *Mobile) editDraftProjectMobile() {
	top, active := m.draftActive()
	if !active || clientcore.IsLooseWorkspace(top.workspace) {
		return
	}
	if ws, ok := m.mobileWorkspace(top.workspace); ok {
		m.openMobileProjectEditorEdit(ws)
	}
}

// openProjectFilesInRoot navigates to the project's session list (so the
// context panel resolves the right workspace) and opens the Files panel rooted
// at one project root `root`.
func (m *Mobile) openProjectFilesInRoot(workspaceID clientcore.ID, root string) {
	top := m.topRoute()
	if top.kind != routeSessions || top.workspace != workspaceID {
		m.pushRoute(route{kind: routeSessions, workspace: workspaceID})
	}
	m.mu.Lock()
	m.filesPanelRoot = root
	m.mu.Unlock()
	m.openPanelTab(mobilePanelTabFiles)
}
