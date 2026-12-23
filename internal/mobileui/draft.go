package mobileui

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

// mobileDraft is one new-session draft: the composer state of a conversation
// the shell holds locally until its first prompt creates the server session.
// Draft attachments and live map entries are memory-only; text and picks persist.
type mobileDraft struct {
	text        string
	attachments []AttachedFile
	model       string
	agent       string
}

// draftActive reports whether the top page is a new-session draft.
func (m *Mobile) draftActive() (route, bool) {
	top := m.topRoute()
	if top.kind != routeSessionPage || !top.draft {
		return route{}, false
	}
	return top, true
}

// openDraft opens (or restores) one workspace's draft page. It creates
// nothing on the server: sending the first prompt does.
func (m *Mobile) openDraft(workspace string) {
	if _, _, ok := m.activeServer(); !ok || workspace == "" || m.composer.sending {
		return
	}
	if top, active := m.draftActive(); active && string(top.workspace) == workspace {
		m.composer.focus()
		return
	}
	m.flushComposerDraft()
	m.stashDraft(m.composerWorkspace())
	if m.drafts == nil {
		m.drafts = map[string]*mobileDraft{}
	}
	if _, ok := m.drafts[workspace]; !ok {
		m.drafts[workspace] = &mobileDraft{}
	}
	m.pushRoute(route{kind: routeSessionPage, workspace: clientcore.ParseID(workspace), draft: true})
	m.composerScope = ""
	m.syncComposerScope()
	m.composer.focus()
	m.refreshCommands(clientcore.ParseID(workspace))
	m.refreshSkills(clientcore.ParseID(workspace))
}

// stashDraft records one draft's composer state before navigation resets it.
// A send in flight already owns the draft's values: the send chain restores
// them on failure.
func (m *Mobile) stashDraft(workspace string) {
	if workspace == "" || m.composer.sending {
		return
	}
	if m.drafts == nil {
		m.drafts = map[string]*mobileDraft{}
	}
	draft := m.drafts[workspace]
	if draft == nil {
		draft = &mobileDraft{}
		m.drafts[workspace] = draft
	}
	draft.text = m.composer.prompt()
	draft.attachments = cloneAttachments(m.composer.attachments)
	draft.model = m.composer.model
	m.applyComposerDraftEntry(workspace, draft.text, m.composer.DraftDocument(), draft.model, draft.agent)
}

// restoreDraft loads one draft's composer state back onto its page.
func (m *Mobile) restoreDraft(workspace string) {
	if m.drafts == nil {
		m.drafts = map[string]*mobileDraft{}
	}
	draft := m.drafts[workspace]
	if draft == nil {
		draft = &mobileDraft{}
		m.drafts[workspace] = draft
	}
	m.composerScope = workspace
	m.composerScopeDraft = true
	m.composer.Reset()
	if saved, ok := m.composerStore.drafts[workspace]; ok {
		m.composer.RestoreDraft(saved.Text, saved.Document)
		m.composer.model = saved.Model
		draft.text, draft.model = saved.Text, saved.Model
	} else {
		m.composer.setPrompt(draft.text)
		m.composer.model = draft.model
	}
	m.composer.attachments = cloneAttachments(draft.attachments)
	m.composer.sending = false
	m.composer.focus()
}

// replaceTopSession turns the open draft page into the session its first
// prompt created, without stacking a fourth page.
func (m *Mobile) replaceTopSession(workspace, sessionID string) {
	m.mu.Lock()
	if len(m.stack) > 0 {
		top := m.stack[len(m.stack)-1]
		if top.kind == routeSessionPage && top.draft && string(top.workspace) == workspace {
			top.draft = false
			top.session = clientcore.ParseID(sessionID)
			m.stack[len(m.stack)-1] = top
			m.activeSessionID = sessionID
		}
	}
	m.mu.Unlock()
	m.clearMenu()
	m.mu.Lock()
	m.panelOpen = false
	m.mu.Unlock()
	if server, _, ok := m.activeServer(); ok {
		_ = server.SetFocus(clientcore.IDs(clientcore.ParseID(sessionID)))
	}
	m.saveNavigation()
}

// sendDraft turns the open draft into a session and sends its first prompt:
// create, apply the draft's model and agent picks, upload its attachments,
// then send. A failure deletes the session it created and restores the
// draft and its composer.
func (m *Mobile) sendDraft(server *clientcore.ServerCore, workspace, text string, delivery clientcore.InboxDelivery, files []AttachedFile) {
	draft := m.drafts[workspace]
	model, agent := "", ""
	// The restore path puts back what the user picked, not what the
	// resolver chose for them.
	rawModel, rawAgent := "", ""
	if draft != nil {
		rawModel, rawAgent = draft.model, draft.agent
		// The session the first prompt creates carries what the composer
		// showed: the picks resolved through the remembered choices, not
		// the bare stored values.
		defaults := m.composerDefaults()
		agent = clientui.ResolveAgentSelection(draft.agent, defaults.defaultAgent)
		model = clientui.ResolveModelSelection(draft.model, defaults.agentModels[agent],
			defaults.defaultModel, m.recentModels(), m.modelsSource())
	}
	excerpt := clientui.SessionExcerpt(text)
	if excerpt == "" && len(files) > 0 {
		excerpt = files[0].Name
	}
	m.composerError("")
	go func() {
		ctx := context.Background()
		session, err := server.Connection().CreateSession(ctx,
			clientcore.CreateSessionIn(clientcore.ParseID(workspace), ""))
		if err != nil {
			m.onMain(func() {
				m.composer.sending = false
				m.restoreFailedDraft(workspace, text, files, rawModel, rawAgent)
				m.composerError(msgNow("sidebar.createSessionFailed", map[string]any{"error": err.Error()}))
			})
			return
		}
		id := session.ID
		m.onMain(func() {
			if excerpt == "" {
				return
			}
			if m.titleHints == nil {
				m.titleHints = map[string]string{}
			}
			m.titleHints[string(id)] = excerpt
		})
		fail := func(err error) {
			_ = server.Connection().DeleteSession(context.Background(), id)
			m.onMain(func() {
				m.composer.sending = false
				delete(m.titleHints, string(id))
				m.mu.Lock()
				if m.activeSessionID == string(id) {
					m.activeSessionID = ""
				}
				m.mu.Unlock()
				m.restoreFailedDraft(workspace, text, files, rawModel, rawAgent)
				m.composerError(msgNow("composer.startFailed", map[string]any{"error": err.Error()}))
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
		m.onMain(func() {
			m.composer.sending = false
			delete(m.drafts, workspace)
			m.deleteComposerDraftEntry(workspace)
			// A page the user opened while the send was in flight wins; the
			// row still lands in the list.
			if _, active := m.draftActive(); active {
				m.replaceTopSession(workspace, string(id))
			}
		})
	}()
}

// composerError sets the composer's visible error on the UI thread.
func (m *Mobile) composerError(text string) {
	m.composer.error = text
}

// restoreFailedDraft puts a failed send's values back. When the draft page is
// still on top, the composer gets them too; a navigation away keeps the
// draft for the next New session.
func (m *Mobile) restoreFailedDraft(workspace, text string, files []AttachedFile, model, agent string) {
	if m.drafts == nil {
		m.drafts = map[string]*mobileDraft{}
	}
	m.drafts[workspace] = &mobileDraft{
		text:        text,
		attachments: cloneAttachments(files),
		model:       model,
		agent:       agent,
	}
	m.applyComposerDraftEntry(workspace, text, m.composer.DraftDocument(), model, agent)
	if top, active := m.draftActive(); !active || string(top.workspace) != workspace {
		return
	}
	m.composer.setPrompt(text)
	m.composer.attachments = cloneAttachments(files)
	m.composer.model = model
	m.composerScope = workspace
	m.composerScopeDraft = true
	m.composer.sending = false
	m.composer.focus()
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

// sessionRowTitle is a session row's display title: the server title, the
// first message's excerpt until that title arrives, or empty.
func (m *Mobile) sessionRowTitle(server *clientcore.ServerCore, id, title string) string {
	if title != "" {
		delete(m.titleHints, id)
		return title
	}
	if hint := m.titleHints[id]; hint != "" {
		return hint
	}
	if proj, ok := server.Session(clientcore.ParseID(id)); ok {
		return clientui.SessionExcerpt(proj.FirstUserText())
	}
	return ""
}

// sessionTitle is the open session's display title: its server title, the
// first-message excerpt until that title arrives, or the untitled
// placeholder.
func (m *Mobile) sessionTitle(c *ui.Context, proj *clientcore.SessionProjection) string {
	if title := strings.TrimSpace(proj.Session.Title); title != "" {
		return title
	}
	id := string(proj.Session.ID)
	if hint := m.titleHints[id]; hint != "" {
		return hint
	}
	if excerpt := clientui.SessionExcerpt(proj.FirstUserText()); excerpt != "" {
		return excerpt
	}
	return msg(c, "shell.untitled", nil)
}
