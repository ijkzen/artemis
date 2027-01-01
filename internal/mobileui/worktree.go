package mobileui

import (
	"context"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

type mobileWorktreeRefs struct {
	refs      *clientcore.WorktreeRefs
	fetchedAt time.Time
	loading   bool
}

type mobileWorktreeUI struct {
	controller *clientcore.WorktreeController
	refs       map[string]*mobileWorktreeRefs
	outputOpen map[string]bool
}

func (m *Mobile) worktreesUI() *mobileWorktreeUI {
	if m.worktreeState.controller == nil {
		m.worktreeState.refs = make(map[string]*mobileWorktreeRefs)
		m.worktreeState.outputOpen = make(map[string]bool)
		m.worktreeState.controller = clientcore.NewWorktreeController(clientcore.WorktreeControllerHooks{
			OnMain: m.onMain,
			RestoreDraft: func(workspace, text string, files []clientcore.WorktreeDraftFile, model string) {
				attached := mobileAttachedFromWorktree(files)
				m.restoreFailedDraft(workspace, text, attached, model, "")
				if draft := m.drafts[workspace]; draft != nil {
					draft.worktree = false
					draft.worktreeRef = ""
				}
				m.composer.sending = false
			},
			OpenSession: func(server *clientcore.ServerCore, workspace string, sessionID clientcore.ID, promptText string) {
				// Already inside OnMain: never call m.onMain again here.
				excerpt := clientui.SessionExcerpt(promptText)
				if excerpt != "" {
					if m.titleHints == nil {
						m.titleHints = map[string]string{}
					}
					m.titleHints[string(sessionID)] = excerpt
				}
				m.composer.sending = false
				delete(m.drafts, workspace)
				m.deleteComposerDraftEntry(workspace)
				if _, active := m.draftActive(); active {
					m.queueSessionsNav("replace", sessionDetailPath(workspace, string(sessionID)))
				}
			},
		})
	}
	return &m.worktreeState
}

func mobileAttachedFromWorktree(files []clientcore.WorktreeDraftFile) []AttachedFile {
	out := make([]AttachedFile, 0, len(files))
	for _, f := range files {
		out = append(out, AttachedFile{Name: f.Name, Ref: f.Ref, Path: f.Path})
	}
	return out
}

func mobileWorktreeDraftFiles(files []AttachedFile) []clientcore.WorktreeDraftFile {
	out := make([]clientcore.WorktreeDraftFile, 0, len(files))
	for _, f := range files {
		out = append(out, clientcore.WorktreeDraftFile{Name: f.Name, Ref: f.Ref, Path: f.Path})
	}
	return out
}

func (m *Mobile) worktreeDraftAvailable(server *clientcore.ServerCore, workspace string) bool {
	if server == nil || server.Connection() == nil || workspace == "" ||
		clientcore.IsLooseWorkspace(clientcore.ParseID(workspace)) ||
		!server.Connection().Has(clientcore.CapabilityWorktrees) {
		return false
	}
	for _, ws := range server.Workspaces() {
		if string(ws.ID) == workspace && (ws.Root == "" || mobilePrimaryUnavailable(ws)) {
			return false
		}
	}
	wu := m.worktreesUI()
	entry := wu.refs[workspace]
	if entry == nil || (time.Since(entry.fetchedAt) > 30*time.Second && !entry.loading) {
		if entry == nil {
			entry = &mobileWorktreeRefs{}
			wu.refs[workspace] = entry
		}
		if !entry.loading {
			entry.loading = true
			conn := server.Connection()
			go func() {
				refs, err := conn.WorktreeRefs(context.Background(), clientcore.ParseID(workspace))
				m.onMain(func() {
					cur := m.worktreeState.refs[workspace]
					if cur == nil {
						cur = &mobileWorktreeRefs{}
						m.worktreeState.refs[workspace] = cur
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

func (m *Mobile) worktreeDraftOptionsForComposer() (clientui.WorktreeDraftBarOptions, bool) {
	workspace := ""
	if top, active := m.draftActive(); active {
		workspace = string(top.workspace)
	}
	server, _, ok := m.activeServer()
	if !ok || !m.worktreeDraftAvailable(server, workspace) {
		return clientui.WorktreeDraftBarOptions{}, false
	}
	draft := m.drafts[workspace]
	if draft == nil {
		return clientui.WorktreeDraftBarOptions{}, false
	}
	wu := m.worktreesUI()
	refs := wu.refs[workspace].refs
	bar := clientui.WorktreeDraftBarOptions{
		Checked: draft.worktree,
		Ref:     draft.worktreeRef,
		Touch:   true,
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

func (m *Mobile) worktreeCreationCardView(c *ui.Context, server *clientcore.ServerCore, workspace string) bool {
	wu := m.worktreesUI()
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

func (m *Mobile) sendWorktreeDraft(server *clientcore.ServerCore, workspace, text string, files []AttachedFile) {
	draft := m.drafts[workspace]
	base, model := "", ""
	if draft != nil {
		base, model = draft.worktreeRef, draft.model
	}
	m.composer.sending = false
	m.worktreesUI().controller.Start(server, workspace, base, model, text, mobileWorktreeDraftFiles(files))
}

func (m *Mobile) worktreeCreatingRows(c *ui.Context, server *clientcore.ServerCore, workspace string) {
	creations := server.WorktreeCreations(workspace)
	for _, rec := range creations {
		if rec.Phase == clientcore.WorktreePhaseDone || rec.Phase == clientcore.WorktreePhaseDismissed {
			continue
		}
		wid := string(rec.WorkspaceID)
		row := clientui.QuietRow(c, "wt-creating-"+rec.ID, false, func() {
			ui.Text(c, msg(c, "worktree.sidebarCreating", nil)).FontSize(12).
				TextColor(c.Theme().TextMuted).FillWidth()
		}, clientui.QuietRowOptions{Density: clientui.DensityComfortable})
		row.Label(msg(c, "worktree.sidebarCreating", nil))
		if row.Clicked() {
			m.openDraft(wid)
		}
	}
}
