package ui

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

// draftConversation is one new-session draft: the composer state of a
// conversation the shell holds locally until its first prompt creates the
// server session. Drafts are memory-only and keyed by workspace.
type draftConversation struct {
	text        string
	attachments []AttachedFile
	model       string
	agent       string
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
	if d.draftWorkspace == workspace {
		d.composer.focus()
		return
	}
	d.stashDraft()
	d.mu.Lock()
	d.activeSessionID = ""
	d.mu.Unlock()
	_ = server.SetFocus(nil)
	d.draftWorkspace = workspace
	if d.drafts == nil {
		d.drafts = map[string]*draftConversation{}
	}
	draft := d.drafts[workspace]
	if draft == nil {
		draft = &draftConversation{}
		d.drafts[workspace] = draft
	}
	d.composer.Reset()
	d.composer.draft = draft.text
	d.composer.attachments = cloneAttachments(draft.attachments)
	d.composer.model = draft.model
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
	d.rightOpen = false
	d.terminalOpen = false
	d.refreshCommands(clientcore.ParseID(workspace))
	d.saveNavigation()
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
	draft.text = d.composer.draft
	draft.attachments = cloneAttachments(d.composer.attachments)
	draft.model = d.composer.model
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

// discardDraft drops one workspace's draft, with the composer when it was the
// open one.
func (d *Desktop) discardDraft(workspace string) {
	delete(d.drafts, workspace)
	if d.draftWorkspace != workspace {
		return
	}
	d.draftWorkspace = ""
	d.composer.Reset()
}

// draftBody is the content area of one draft: the explanation that the
// session joins the list only after its first message, and the composer. The
// header is the shell's draft header.
func (d *Desktop) draftBody(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Grow(1).FillHeight().Children(func() {
		ui.Column(c).Grow(1).Justify(ui.Center).AlignItems(ui.Center).Padding(24, 24).Children(func() {
			ui.Column(c).MaxWidth(560).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, msg(c, "shell.draft.hint", nil)).TextColor(t.TextMuted).Justify(ui.Center)
			})
		})
		d.composerView(c)
	})
}

// draftHeader is the content header of a draft: the new session's title and
// project, without session-only actions.
func (d *Desktop) draftHeader(c *ui.Context, sidebarWidth float32) {
	t := c.Theme()
	workspace := d.draftWorkspace
	server, _, ok := d.activeServer()
	if ok {
		for _, item := range server.Workspaces() {
			if string(item.ID) == d.draftWorkspace {
				workspace = item.Name
				break
			}
		}
	}
	ui.Row(c.Key("header")).Height(headerHeight).Padding(0, 18).
		PaddingLeft(headerLeading(c, sidebarWidth)).Gap(10).AlignItems(ui.Center).
		BorderWidth(0, 0, 1, 0).BorderColor(t.Border).DragWindow().
		Children(func() {
			// Without a macOS title bar there are no traffic lights to put
			// the sidebar action beside: it leads the header instead.
			if c.TitleBar().Height == 0 {
				d.sidebarHeaderToggle(c)
			}
			ui.Column(c).Gap(1).Children(func() {
				ui.Text(c, msg(c, "shell.newSession", nil)).Bold()
				if workspace != "" {
					ui.Text(c, workspace).TextColor(t.TextMuted).FontSize(11)
				}
			})
		})
}

// sendDraft turns the open draft into a session and sends its first prompt:
// create, apply the draft's model and agent picks, upload its attachments,
// then send. A failure deletes the session it created and restores the draft
// and its composer.
func (d *Desktop) sendDraft(server *clientcore.ServerCore, serverID, workspace, text string, delivery clientcore.InboxDelivery, files []AttachedFile) {
	draft := d.drafts[workspace]
	model, agent := "", ""
	if draft != nil {
		model, agent = draft.model, draft.agent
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
				d.restoreDraft(workspace, text, files, model, agent, true)
				d.sidebarError = msgNow("sidebar.createSessionFailed", map[string]any{"error": err.Error()})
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
				d.restoreDraft(workspace, text, files, model, agent, true)
				d.sidebarError = msgNow("composer.startFailed", map[string]any{"error": err.Error()})
			})
		}
		if model != "" {
			if _, err := server.Connection().UpdateSession(ctx, id, clientcore.UpdateSessionModel(model)); err != nil {
				fail(err)
				return
			}
		}
		if agent != "" {
			if _, err := server.Connection().UpdateSession(ctx, id, clientcore.UpdateSessionAgent(agent)); err != nil {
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
	if d.draftWorkspace != workspace || !restoreComposer {
		return
	}
	d.composer.draft = text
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
