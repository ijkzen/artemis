package ui

import (
	"context"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

type desktopWorktreeRefs struct {
	refs      *clientcore.WorktreeRefs
	fetchedAt time.Time
	loading   bool
}

type desktopWorktreeUI struct {
	controller *clientcore.WorktreeController
	refs       map[string]*desktopWorktreeRefs
	outputOpen map[string]bool
}

func (d *Desktop) worktreesUI() *desktopWorktreeUI {
	if d.worktreeState.controller == nil {
		d.worktreeState.refs = make(map[string]*desktopWorktreeRefs)
		d.worktreeState.outputOpen = make(map[string]bool)
		d.worktreeState.controller = clientcore.NewWorktreeController(clientcore.WorktreeControllerHooks{
			OnMain: d.onMain,
			RestoreDraft: func(workspace, text string, files []clientcore.WorktreeDraftFile, model string) {
				attached := desktopAttachedFromWorktree(files)
				d.restoreDraft(workspace, text, attached, model, "", true)
				if draft := d.drafts[workspace]; draft != nil {
					draft.worktree = false
					draft.worktreeRef = ""
				}
				d.composer.sending = false
			},
			OpenSession: func(server *clientcore.ServerCore, workspace string, sessionID clientcore.ID, promptText string) {
				excerpt := clientui.SessionExcerpt(promptText)
				if excerpt != "" {
					// Already running inside OnMain: never nest onMain.
					if d.titleHints == nil {
						d.titleHints = map[string]string{}
					}
					d.titleHints[string(sessionID)] = excerpt
				}
				model, agent := "", ""
				if draft := d.drafts[workspace]; draft != nil {
					model, agent = draft.model, draft.agent
				}
				d.applyComposerDraftEntry(workspace, "", model, agent)
				delete(d.drafts, workspace)
				d.composer.sending = false
				// Keep a navigation the user made elsewhere; otherwise open the new session.
				if d.draftWorkspace == workspace || (d.draftWorkspace == "" && d.activeSessionID == "") {
					d.mu.Lock()
					d.activeServerID = server.ID()
					d.activeSessionID = string(sessionID)
					d.mu.Unlock()
					d.draftWorkspace = ""
					_ = server.SetFocus(clientcore.IDs(sessionID))
					d.saveNavigation()
				}
			},
		})
	}
	return &d.worktreeState
}

func desktopAttachedFromWorktree(files []clientcore.WorktreeDraftFile) []AttachedFile {
	out := make([]AttachedFile, 0, len(files))
	for _, f := range files {
		out = append(out, AttachedFile{Name: f.Name, Ref: f.Ref, Path: f.Path})
	}
	return out
}

func desktopWorktreeDraftFiles(files []AttachedFile) []clientcore.WorktreeDraftFile {
	out := make([]clientcore.WorktreeDraftFile, 0, len(files))
	for _, f := range files {
		out = append(out, clientcore.WorktreeDraftFile{Name: f.Name, Ref: f.Ref, Path: f.Path})
	}
	return out
}

func (d *Desktop) worktreeDraftAvailable(server *clientcore.ServerCore, workspace string) bool {
	if server == nil || server.Connection() == nil || workspace == "" ||
		clientcore.IsLooseWorkspace(clientcore.ParseID(workspace)) ||
		!server.Connection().Has(clientcore.CapabilityWorktrees) {
		return false
	}
	for _, ws := range server.Workspaces() {
		if string(ws.ID) == workspace && (ws.Root == "" || workspacePrimaryUnavailable(ws)) {
			return false
		}
	}
	wu := d.worktreesUI()
	entry := wu.refs[workspace]
	if entry == nil || (time.Since(entry.fetchedAt) > 30*time.Second && !entry.loading) {
		if entry == nil {
			entry = &desktopWorktreeRefs{}
			wu.refs[workspace] = entry
		}
		if !entry.loading {
			entry.loading = true
			conn := server.Connection()
			go func() {
				refs, err := conn.WorktreeRefs(context.Background(), clientcore.ParseID(workspace))
				d.onMain(func() {
					cur := wu.refs[workspace]
					if cur == nil {
						cur = &desktopWorktreeRefs{}
						wu.refs[workspace] = cur
					}
					cur.loading = false
					cur.fetchedAt = time.Now()
					if err == nil {
						cur.refs = refs
					}
				})
			}()
		}
		return entry.refs != nil && entry.refs.IsGit
	}
	return entry.refs != nil && entry.refs.IsGit
}

func (d *Desktop) worktreeDraftOptionsForComposer() (clientui.WorktreeDraftBarOptions, bool) {
	workspace := d.draftWorkspace
	server, _, ok := d.activeServer()
	if !ok || !d.worktreeDraftAvailable(server, workspace) {
		return clientui.WorktreeDraftBarOptions{}, false
	}
	draft := d.drafts[workspace]
	if draft == nil {
		return clientui.WorktreeDraftBarOptions{}, false
	}
	wu := d.worktreesUI()
	refs := wu.refs[workspace].refs
	bar := clientui.WorktreeDraftBarOptions{
		Checked: draft.worktree,
		Ref:     draft.worktreeRef,
		OnToggle: func(on bool) {
			draft.worktree = on
			if !on {
				draft.worktreeRef = ""
			}
		},
		OnSelectRef: func(ref string) {
			draft.worktreeRef = ref
		},
	}
	if refs != nil {
		bar.LocalBranches = refs.LocalBranches
		bar.RemoteBranches = refs.RemoteBranches
		if head, ok := refs.Head.Get(); ok {
			if head.Branch.Or("") != "" {
				bar.CurrentBranchName = head.Branch.Or("")
				bar.HeadDetailLabel = head.Branch.Or("")
			} else {
				sha := head.Sha
				if len(sha) > 7 {
					sha = sha[:7]
				}
				bar.CurrentBranchName = "detached · " + sha
				bar.HeadDetailLabel = bar.CurrentBranchName
			}
		}
	}
	if bar.CurrentBranchName == "" {
		bar.CurrentBranchName = "HEAD"
		bar.HeadDetailLabel = "HEAD"
	}
	return bar, true
}

func (d *Desktop) worktreeCreationCardView(c *ui.Context, server *clientcore.ServerCore, workspace string) bool {
	wu := d.worktreesUI()
	job, ok := wu.controller.View(server, workspace)
	if !ok {
		return false
	}
	clientui.WorktreeCreationView(c, clientui.WorktreeCreationViewOptions{
		Phase:          string(job.Phase),
		PromptText:     job.PromptText,
		Output:         job.Output,
		ExpandedOutput: wu.outputOpen[job.ClientRequestID],
		ErrorCode:      job.ErrorCode,
		ErrorDetail:    job.ErrorDetail,
		Running:        job.Running,
		OnToggleOutput: func() {
			wu.outputOpen[job.ClientRequestID] = !wu.outputOpen[job.ClientRequestID]
		},
		OnRetry: func(init bool) {
			branch := ""
			if init {
				branch = job.UnbornBranch
			}
			wu.controller.Action(server, workspace, clientcore.WorktreeActionRetry, branch)
		},
		OnWithoutWorktree: func() {
			wu.controller.Action(server, workspace, clientcore.WorktreeActionWithoutWorktree, "")
		},
		OnDismiss: func() {
			wu.controller.Action(server, workspace, clientcore.WorktreeActionDismiss, "")
		},
	})
	return true
}

func (d *Desktop) sendWorktreeDraft(server *clientcore.ServerCore, workspace, text string, files []AttachedFile) {
	draft := d.drafts[workspace]
	base, model := "", ""
	if draft != nil {
		base, model = draft.worktreeRef, draft.model
	}
	d.worktreesUI().controller.Start(server, workspace, base, model, text, desktopWorktreeDraftFiles(files))
}

func (d *Desktop) worktreeCreatingRows(c *ui.Context, workspace string) {
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	creations := server.WorktreeCreations(workspace)
	if len(creations) == 0 {
		return
	}
	// Only render records that are not already represented by an open local
	// card for this workspace: sidebar rows stay visible for other clients'
	// or still-running background creations.
	for _, rec := range creations {
		if rec.Phase == clientcore.WorktreePhaseDone || rec.Phase == clientcore.WorktreePhaseDismissed {
			continue
		}
		wid := string(rec.WorkspaceID)
		row := clientui.QuietRow(c, "wt-creating-"+rec.ID, false, func() {
			ui.Text(c, msg(c, "worktree.sidebarCreating", nil)).FontSize(12).
				TextColor(c.Theme().TextMuted).FillWidth()
		})
		row.Label(msg(c, "worktree.sidebarCreating", nil))
		if row.Clicked() {
			d.startDraft(wid)
		}
	}
}
