package ui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// draftColumnWidth is the draft page's centered column, the reference
// layout's 672px composer width; the greeting shares it.
const draftColumnWidth = 672

// draftConversation is one new-session draft: the composer state of a
// conversation the shell holds locally until its first prompt creates the
// server session. Drafts are memory-only and keyed by workspace.
type draftConversation struct {
	text        string
	attachments []AttachedFile
	model       string
	agent       string
	worktree    bool
	worktreeRef string
}

// currentDraft returns the open draft, nil when none is open.
func (d *Desktop) currentDraft() *draftConversation {
	if d.draftWorkspace == "" {
		return nil
	}
	return d.drafts[d.draftWorkspace]
}

// startDraft opens a workspace's draft, restoring an earlier draft's composer
// state. It creates nothing on the server: sending the first prompt does.
func (d *Desktop) startDraft(workspace string) {
	server, _, ok := d.activeServer()
	if !ok || workspace == "" || d.sessionCreating {
		return
	}
	d.closeAutomationsView()
	if d.draftWorkspace == workspace {
		d.composer.focus()
		return
	}
	// A pending debounced write lands now: the draft page reloads from the
	// store, so the last keystrokes must be in it.
	if d.composerFlushPending {
		d.composerFlushPending = false
		d.flushComposerDraft()
	}
	d.stashDraft()
	d.mu.Lock()
	d.activeSessionID = ""
	d.restoredSessionID = ""
	d.mu.Unlock()
	_ = server.SetFocus(nil)
	d.draftWorkspace = workspace
	if d.drafts == nil {
		d.drafts = map[string]*draftConversation{}
	}
	draft := d.drafts[workspace]
	if draft == nil {
		// A draft this desktop has not opened yet picks up the store's
		// saved text and picks.
		draft = &draftConversation{}
		if saved, ok := d.composerStore.drafts[workspace]; ok {
			draft.text, draft.model, draft.agent = saved.Text, saved.Model, saved.Agent
		}
		d.drafts[workspace] = draft
	}
	// The scope key does not change when the open session shares the
	// workspace, so the swap below is forced: the draft page always shows
	// the workspace's draft.
	d.composerScope = ""
	d.syncComposerScope()
	d.composer.attachments = cloneAttachments(draft.attachments)
	d.composer.focus()
	d.sidebarError = ""
	d.sidebarNotice = ""
	d.filter = ""
	d.filterOpen = false
	d.projectsCollapsed = false
	if d.wsCollapsed == nil {
		d.wsCollapsed = map[string]bool{}
	}
	d.wsCollapsed[workspace] = false
	d.clearSheet()
	d.clearPanel()
	d.clearTerminals()
	d.mu.Lock()
	d.terminalOpen = false
	d.mu.Unlock()
	d.refreshCommands(clientcore.ParseID(workspace))
	d.refreshSkills(clientcore.ParseID(workspace))
	d.saveNavigation()
}

// prepareProjectDraft resolves the project's primary root on the server
// (initializing a 0-root project's default directory and re-checking
// availability) before entering its draft. On failure it keeps the current
// session or draft and shows a short toast; a superseded or newer navigation
// intent discards the late result. Loose Tasks bypass project preparation.
func (d *Desktop) prepareProjectDraft(workspace string) {
	server, _, ok := d.activeServer()
	if !ok || workspace == "" || d.sessionCreating {
		return
	}
	if clientcore.IsLooseWorkspace(clientcore.ParseID(workspace)) {
		d.startDraft(workspace)
		return
	}
	if d.draftWorkspace == workspace {
		d.composer.focus()
		return
	}
	d.mu.Lock()
	d.prepareDraftGen++
	gen := d.prepareDraftGen
	d.mu.Unlock()
	go func() {
		_, err := server.Connection().PrepareWorkspaceSession(context.Background(), clientcore.ParseID(workspace))
		d.onMain(func() {
			d.mu.Lock()
			if gen != d.prepareDraftGen {
				d.mu.Unlock()
				return
			}
			d.mu.Unlock()
			if err != nil {
				d.mu.Lock()
				d.pendingToast = projectPrimaryToastError(err)
				d.mu.Unlock()
				return
			}
			d.startDraft(workspace)
		})
	}()
}

// takePendingToast consumes the next-frame toast queued by an async action.
func (d *Desktop) takePendingToast() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	toast := d.pendingToast
	d.pendingToast = ""
	return toast
}

func projectPrimaryToastError(err error) string {
	if apiErr, ok := workspaceAPIError(err); ok {
		switch apiErr.Code {
		case "primary_root_missing":
			return msgNow("project.primaryRootMissing", nil)
		case "primary_root_unavailable":
			return msgNow("project.primaryRootUnavailable", nil)
		}
	}
	return apiDetail(err)
}

// ensureDraft opens a draft when the active server has workspaces but no
// session is open. The reference layout has no session-less chooser page: a
// workspace without a session is a draft, so the main area is one
// conversation surface from the first frame. A selected session (even one
// still syncing) or an already open draft keeps the call a no-op, so the view
// can run it on every rebuild.
func (d *Desktop) ensureDraft() {
	if d.draftWorkspace != "" || d.sessionCreating {
		return
	}
	d.mu.Lock()
	sessionID := d.activeSessionID
	d.mu.Unlock()
	if sessionID != "" {
		return
	}
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	workspaces := server.Workspaces()
	if len(workspaces) == 0 {
		return
	}
	d.startDraft(preferredWorkspace(server, workspaces))
}

// preferredWorkspace picks the workspace a session-less landing drafts in: the
// newest session's, so the app reopens where the user worked last, then the
// server's first workspace when it has no sessions yet. The summaries come
// newest first.
func preferredWorkspace(server *clientcore.ServerCore, workspaces []clientcore.Workspace) string {
	for _, summary := range server.Summaries() {
		for _, workspace := range workspaces {
			if workspace.ID == summary.WorkspaceID {
				return string(summary.WorkspaceID)
			}
		}
	}
	return string(workspaces[0].ID)
}

// stashDraft records the open draft's composer state before navigation resets
// the composer. A send in flight already owns the draft's values: the send
// chain restores them on failure, so stashing the cleared composer would lose
// the pre-send text.
func (d *Desktop) stashDraft() {
	if d.draftWorkspace == "" || d.composer.sending {
		return
	}
	if d.drafts == nil {
		d.drafts = map[string]*draftConversation{}
	}
	draft := d.drafts[d.draftWorkspace]
	if draft == nil {
		draft = &draftConversation{}
		d.drafts[d.draftWorkspace] = draft
	}
	draft.text = d.composer.prompt()
	draft.attachments = cloneAttachments(d.composer.attachments)
	draft.model = d.composer.model
	// The stash is the durable write too: leaving the draft's scope is
	// where its text lands in the store.
	d.applyComposerDraftEntry(d.draftWorkspace, draft.text, draft.model, draft.agent)
}

// leaveDraft stashes the open draft and closes it: a session or server switch
// is taking over the view.
func (d *Desktop) leaveDraft() {
	if d.draftWorkspace == "" {
		return
	}
	d.stashDraft()
	d.draftWorkspace = ""
	d.composer.focusPending = false
}

// discardDraft drops one workspace's draft, with the composer when it was
// the open one. The store forgets the workspace's draft and history too: a
// deleted project leaves nothing behind.
func (d *Desktop) discardDraft(workspace string) {
	delete(d.drafts, workspace)
	if d.composerStore != nil {
		delete(d.composerStore.drafts, workspace)
		delete(d.composerStore.history, workspace)
		for i, key := range d.composerStore.recency {
			if key == workspace {
				d.composerStore.recency = append(d.composerStore.recency[:i], d.composerStore.recency[i+1:]...)
				break
			}
		}
		d.saveComposerStore()
	}
	if d.draftWorkspace != workspace {
		return
	}
	d.draftWorkspace = ""
	d.composer.Reset()
	d.composerScope = ""
}

// greetingKeyForTime picks the draft page's greeting for the hour, in the
// reference page's six buckets: 5, 9, 12, 14, 18, and 23 are the boundaries.
func greetingKeyForTime(now time.Time) string {
	switch hour := now.Hour(); {
	case hour >= 5 && hour < 9:
		return "shell.draft.greeting.morningEarly"
	case hour >= 9 && hour < 12:
		return "shell.draft.greeting.morning"
	case hour >= 12 && hour < 14:
		return "shell.draft.greeting.noon"
	case hour >= 14 && hour < 18:
		return "shell.draft.greeting.afternoon"
	case hour >= 18 && hour < 23:
		return "shell.draft.greeting.evening"
	default:
		return "shell.draft.greeting.lateNight"
	}
}

// nextGreetingBoundary is the next hour the greeting changes, so the open
// draft rebuilds then even when nothing else happens.
func nextGreetingBoundary(now time.Time) time.Time {
	for _, hour := range []int{5, 9, 12, 14, 18, 23} {
		boundary := time.Date(now.Year(), now.Month(), now.Day(), hour, 0, 0, 0, now.Location())
		if boundary.After(now) {
			return boundary
		}
	}
	return time.Date(now.Year(), now.Month(), now.Day()+1, 5, 0, 0, 0, now.Location())
}

// draftBody is the content area of one draft: the time greeting over the
// composer, centered in the reading column, with the terminal panel below
// when open. The header is the shell's draft header.
func (d *Desktop) draftBody(c *ui.Context) {
	ui.Column(c).Key("draft-body").Grow(1).FillHeight().Children(func() {
		content := func() {
			ui.Column(c).Grow(1).FillHeight().Children(func() {
				// The greeting sits about a third down the page, so the composer
				// lands where the eye is, as the reference layout does. The
				// remaining space below stays empty: no suggestions or lists.
				// The empty top band also drags the window, standing in for the
				// title bar the draft page does not have.
				ui.Box(c).HeightPercent(34).DragWindow()
				now := c.Now()
				if wait := nextGreetingBoundary(now).Sub(now); wait > 0 {
					c.After(wait)
				}
				ui.Row(c).FillWidth().Justify(ui.Center).Padding(0, 24).Children(func() {
					ui.Column(c).MaxWidth(draftColumnWidth).FillWidth().Gap(40).Children(func() {
						ui.Text(c, msg(c, greetingKeyForTime(now), nil)).
							FillWidth().TextAlign(ui.Center).FontSize(28).FontWeight(500).LineHeight(1.3)
						server, _, serverOK := d.activeServer()
						if serverOK && d.worktreeCreationCardView(c, server, d.draftWorkspace) {
							return
						}
						d.composerView(c)
					})
				})
			})
		}
		if d.terminalVisible() {
			d.splitTerminal(c, content)
		} else {
			content()
		}
		// The terminal and panel actions float over the page's top-right,
		// icon-only as the reference layout has them. Both work off the
		// draft's project, so neither waits for a session.
		ui.Row(c.Key("draft-actions")).Absolute().Top(14).Right(16).Gap(4).ZIndex(10).
			Children(func() {
				if clientui.QuietIcon(c, "terminal-toggle", msg(c, "shell.toggleTerminal", nil),
					msg(c, "shell.toggleTerminal", nil), icons.Terminal).Clicked() {
					d.toggleTerminalPanel()
				}
				if clientui.QuietIcon(c, "draft-panel-toggle", msg(c, "shell.togglePanel", nil),
					msg(c, "shell.togglePanel", nil), icons.PanelRight).Clicked() {
					d.togglePane()
				}
			})
	})
}

// sendDraft turns the open draft into a session and sends its first prompt:
// create, apply the draft's model pick, upload its attachments,
// then send. A failure deletes the session it created and restores the draft
// and its composer.
func (d *Desktop) sendDraft(server *clientcore.ServerCore, serverID, workspace, text string, delivery clientcore.InboxDelivery, files []AttachedFile) {
	draft := d.drafts[workspace]
	// The restore path puts back what the user picked, not what the
	// resolver chose for them. Drafts never override the session agent:
	// new sessions run the server-side Build default.
	rawModel := ""
	if draft != nil {
		rawModel = draft.model
	}
	if draft != nil && draft.worktree {
		d.sendWorktreeDraft(server, workspace, text, files)
		return
	}
	excerpt := clientui.SessionExcerpt(text)
	if excerpt == "" && len(files) > 0 {
		excerpt = files[0].Name
	}
	d.sessionCreating = true
	d.sidebarError = ""
	go func() {
		ctx := context.Background()
		session, err := server.Connection().CreateSession(ctx,
			clientcore.CreateSessionIn(clientcore.ParseID(workspace), ""))
		if err != nil {
			d.onMain(func() {
				d.sessionCreating = false
				d.composer.sending = false
				d.restoreDraft(workspace, text, files, rawModel, "", true)
				if apiErr, ok := workspaceAPIError(err); ok && (apiErr.Code == "primary_root_missing" || apiErr.Code == "primary_root_unavailable") {
					d.pendingToast = projectPrimaryToastError(err)
					d.sidebarError = ""
				} else {
					d.sidebarError = msgNow("sidebar.createSessionFailed", map[string]any{"error": err.Error()})
				}
			})
			return
		}
		id := session.ID
		d.onMain(func() {
			// The row shows the excerpt from the first message until the
			// server's generated title arrives.
			if excerpt == "" {
				return
			}
			if d.titleHints == nil {
				d.titleHints = map[string]string{}
			}
			d.titleHints[string(id)] = excerpt
		})
		fail := func(err error) {
			_ = server.Connection().DeleteSession(context.Background(), id)
			d.onMain(func() {
				d.sessionCreating = false
				d.composer.sending = false
				delete(d.titleHints, string(id))
				// The user may have opened the row while the send was in
				// flight: the session it named no longer exists.
				d.mu.Lock()
				if d.activeSessionID == string(id) {
					d.activeSessionID = ""
				}
				d.mu.Unlock()
				d.restoreDraft(workspace, text, files, rawModel, "", true)
				d.sidebarError = msgNow("composer.startFailed", map[string]any{"error": err.Error()})
			})
		}
		// Only an explicit manual model pick in this draft overrides the model:
		// otherwise the server-seeded project pair (or agent default when the
		// project has none) stands, and the Agent default pair's level is never
		// clobbered by a resolved default model string.
		if rawModel != "" {
			if _, err := server.Connection().UpdateSession(ctx, id, clientcore.UpdateSessionModel(rawModel)); err != nil {
				fail(err)
				return
			}
		}
		refs, err := uploadDraftFiles(ctx, server.Connection(), id, files)
		if err != nil {
			fail(err)
			return
		}
		settled := <-server.SendPrompt(ctx, id, clientcore.PromptInput{
			Text:        text,
			Delivery:    delivery,
			Attachments: refs,
		})
		if settled.Err != nil {
			fail(settled.Err)
			return
		}
		d.onMain(func() {
			d.sessionCreating = false
			d.composer.sending = false
			// The sent prompt empties the draft; the model pick stays for
			// the workspace's next one.
			if draft := d.drafts[workspace]; draft != nil {
				d.applyComposerDraftEntry(workspace, "", draft.model, draft.agent)
			}
			delete(d.drafts, workspace)
			// A session the user switched to while the send was in flight
			// wins over the draft's session: the row still lands in the list.
			if d.draftWorkspace != workspace {
				return
			}
			d.mu.Lock()
			d.activeServerID = serverID
			d.activeSessionID = string(id)
			d.mu.Unlock()
			d.draftWorkspace = ""
			_ = server.SetFocus(clientcore.IDs(id))
			d.saveNavigation()
		})
	}()
}

// restoreDraft puts a failed send's values back. When the user is still
// composing, the composer gets them too; a navigation away keeps the draft
// for the next New session.
func (d *Desktop) restoreDraft(workspace, text string, files []AttachedFile, model, agent string, restoreComposer bool) {
	if d.drafts == nil {
		d.drafts = map[string]*draftConversation{}
	}
	d.drafts[workspace] = &draftConversation{
		text:        text,
		attachments: cloneAttachments(files),
		model:       model,
		agent:       agent,
	}
	// The restored values are the store's too: the failed send never
	// happened as far as the draft is concerned.
	d.applyComposerDraftEntry(workspace, text, model, agent)
	if d.draftWorkspace != workspace || !restoreComposer {
		return
	}
	d.composer.setPrompt(text)
	d.composer.attachments = cloneAttachments(files)
	d.composer.model = model
	d.composer.sending = false
	d.composer.focus()
}

// uploadDraftFiles uploads a draft's local attachments to the session its
// first prompt created. A reference an injected picker already uploaded
// passes through.
func uploadDraftFiles(ctx context.Context, conn *clientkit.Connection, session clientcore.ID, files []AttachedFile) ([]clientcore.AttachmentRef, error) {
	refs := make([]clientcore.AttachmentRef, 0, len(files))
	for _, file := range files {
		if file.Path == "" {
			refs = append(refs, file.Ref)
			continue
		}
		source, err := os.Open(file.Path)
		if err != nil {
			return nil, err
		}
		attachment, err := conn.UploadAttachment(ctx, session, filepath.Base(file.Path), "", source)
		_ = source.Close()
		if err != nil {
			return nil, err
		}
		refs = append(refs, clientcore.AttachmentRef{AttachmentID: attachment.ID})
	}
	return refs, nil
}

// cloneAttachments copies a chip list so a draft and the composer never
// alias one another's slice.
func cloneAttachments(files []AttachedFile) []AttachedFile {
	return append([]AttachedFile(nil), files...)
}

// sessionTitle is the open session's display title: its server title, the
// first-message excerpt until that title arrives, or the untitled
// placeholder.
func (d *Desktop) sessionTitle(c *ui.Context, proj *clientcore.SessionProjection) string {
	if title := strings.TrimSpace(proj.Session.Title); title != "" {
		return title
	}
	id := string(proj.Session.ID)
	if hint := d.titleHints[id]; hint != "" {
		return hint
	}
	if excerpt := clientui.SessionExcerpt(proj.FirstUserText()); excerpt != "" {
		return excerpt
	}
	return msg(c, "shell.untitled", nil)
}
