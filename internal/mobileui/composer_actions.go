package mobileui

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"

	"github.com/egoist/mygo/ui"
	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// recentModelsLimit is how many models the shell remembers, the reference's
// recent list: the picks a later composer preselects.
const recentModelsLimit = 5

// composerActions wires the composer to the shell's calls.
func (m *Mobile) composerActions() ComposerActions {
	return ComposerActions{
		Send:                  m.sendPrompt,
		Stop:                  m.interrupt,
		Attach:                m.attachFiles,
		Commands:              m.commandsSource,
		ActionCommands:        m.slashActions,
		CommandsLoading:       m.commandsLoading,
		Skills:                m.skillsSource,
		SkillsLoading:         m.skillsLoading,
		Models:                m.modelsSource,
		ApplyModel:            m.applyModel,
		Model:                 m.liveModel,
		CanSend:               m.canSend,
		History:               m.composerHistory,
		Paste:                 m.pasteInto,
		OpenAttachment:        m.openComposerAttachment,
		ContextUsage:          m.contextUsage,
		ProviderTitle:         m.providerTitle,
		Project:               m.composerProject,
		Projects:              m.composerProjects,
		SelectProject:         m.selectDraftProject,
		AddProject:            m.openMobileProjectEditorCreate,
		EditProject:           m.editDraftProjectMobile,
		Files:                 m.composerFiles,
		FilesLoading:          m.composerFilesLoading,
		SearchFiles:           m.searchComposerFiles,
		WorktreeDraft:         m.worktreeDraftOptionsForComposer,
		PromptSuggestionState: m.promptSuggestionState,
		PromptSuggestionStart: m.startPromptSuggestion,
		Activity: clientui.ActivityActions{
			OnCancelJob:      m.cancelActivityJob,
			OnOpenJob:        m.openActivityJob,
			OnCancelSubagent: m.cancelActivitySubagent,
			OnOpenSubagent:   m.openActivitySubagent,
		},
		Queue: QueuePanel{
			Items:      m.queueEntries,
			Paused:     m.queuePaused,
			Withdraw:   m.queueWithdraw,
			RunNow:     m.queueRunNow,
			Reorder:    m.queueReorder,
			Resume:     m.queueResume,
			BeginEdit:  m.queueBeginEdit,
			SubmitEdit: m.queueSubmitEdit,
			CancelEdit: m.queueReleaseEdit,
			EditHeld:   m.queueEditHeld,
		},
	}
}

// commandsSource is the slash menu's entries: the injected source, or the
// focused session's workspace commands fetched over the server's commands
// endpoint — the same catalog a prompt's `/<command ID>` expands through.
func (m *Mobile) commandsSource() []SlashCommand {
	if m.cfg.Commands != nil {
		return m.cfg.Commands()
	}
	if top, active := m.draftActive(); active {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.commands[string(top.workspace)]
	}
	_, proj, ok := m.activeSession()
	if !ok {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.commands[string(proj.Session.WorkspaceID)]
}

// refreshCommands fetches one workspace's slash commands once. A failed fetch
// clears its mark so a later session switch retries.
func (m *Mobile) refreshCommands(workspace clientcore.ID) {
	if m.cfg.Commands != nil || workspace == "" {
		return
	}
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	m.mu.Lock()
	tried := m.commandsTried[string(workspace)]
	if !tried {
		if m.commandsTried == nil {
			m.commandsTried = map[string]bool{}
		}
		m.commandsTried[string(workspace)] = true
	}
	m.mu.Unlock()
	if tried {
		return
	}
	go func() {
		list, err := server.Connection().ListCommands(context.Background(), workspace)
		if err != nil {
			m.onMain(func() {
				m.mu.Lock()
				delete(m.commandsTried, string(workspace))
				m.mu.Unlock()
			})
			return
		}
		options := make([]SlashCommand, 0, len(list.Items))
		for _, item := range list.Items {
			options = append(options, SlashCommand{
				ID:          item.ID,
				Title:       item.ID,
				Description: item.Description.Or(""),
			})
		}
		m.onMain(func() {
			m.mu.Lock()
			if m.commands == nil {
				m.commands = map[string][]SlashCommand{}
			}
			m.commands[string(workspace)] = options
			m.mu.Unlock()
		})
	}()
}

// skillsSource is the slash panel's skills section: the focused
// workspace's skills fetched over the server's skills endpoint — the same
// catalog the skill tool activates through.
func (m *Mobile) skillsSource() []SkillOption {
	if top, active := m.draftActive(); active {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.skills[string(top.workspace)]
	}
	_, proj, ok := m.activeSession()
	if !ok {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.skills[string(proj.Session.WorkspaceID)]
}

// skillsLoading reports whether the focused workspace's skill fetch is in
// flight.
func (m *Mobile) skillsLoading() bool {
	workspace := ""
	if top, active := m.draftActive(); active {
		workspace = string(top.workspace)
	} else if _, proj, ok := m.activeSession(); ok {
		workspace = string(proj.Session.WorkspaceID)
	}
	if workspace == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.skillsTried[workspace] && m.skills[workspace] == nil
}

// refreshSkills fetches one workspace's skills for the slash panel once,
// under the commands' once-per-workspace discipline. A failed fetch clears
// its mark so a later session switch retries.
func (m *Mobile) refreshSkills(workspace clientcore.ID) {
	if workspace == "" {
		return
	}
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	m.mu.Lock()
	tried := m.skillsTried[string(workspace)]
	if !tried {
		if m.skillsTried == nil {
			m.skillsTried = map[string]bool{}
		}
		m.skillsTried[string(workspace)] = true
	}
	m.mu.Unlock()
	if tried {
		return
	}
	go func() {
		list, err := server.Connection().ListSkills(context.Background(), workspace)
		if err != nil {
			m.onMain(func() {
				m.mu.Lock()
				delete(m.skillsTried, string(workspace))
				m.mu.Unlock()
			})
			return
		}
		options := make([]SkillOption, 0, len(list.Items))
		for _, item := range list.Items {
			title := item.ID
			if item.Name.Set && item.Name.Value != "" {
				title = item.Name.Value
			}
			options = append(options, SkillOption{
				ID:          item.ID,
				Title:       title,
				Description: item.Description.Or(""),
			})
		}
		m.onMain(func() {
			m.mu.Lock()
			if m.skills == nil {
				m.skills = map[string][]SkillOption{}
			}
			m.skills[string(workspace)] = options
			m.mu.Unlock()
		})
	}()
}

// modelsSource is the model picker's catalog: the injected source, or the
// list the shell fetched from the server.
func (m *Mobile) modelsSource() []ModelOption {
	if m.cfg.Models != nil {
		return m.cfg.Models()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.models
}

// liveAgent is the profile whose default model pair previews in the
// composer: the open session's agent, or Build for a draft. The agent itself
// is never shown in the composer.
func (m *Mobile) liveAgent() string {
	if _, active := m.draftActive(); active {
		return clientui.ResolveAgentSelection("")
	}
	_, proj, ok := m.activeSession()
	if !ok {
		return clientui.ResolveAgentSelection("")
	}
	if agent, ok := proj.Session.AgentID.Get(); ok && agent != "" {
		return agent
	}
	return clientui.ResolveAgentSelection("")
}

// liveModel is the model the picker names: the open session's durable
// selection, or the draft's resolved one — its pick, else the most recent
// usable remembered pick, then the first usable catalog model, as the
// reference resolves.
func (m *Mobile) liveModel() string {
	defaults := m.composerDefaults()
	in := clientui.LiveModelInput{
		AgentDefault:  defaults.agentModels[m.liveAgent()],
		ConfigDefault: defaults.defaultModel,
		Models:        m.modelsSource(),
	}
	var server *clientcore.ServerCore
	var workspaceID, sessionID, draftAgent string
	if top, active := m.draftActive(); active {
		in.Draft = true
		if draft := m.drafts[string(top.workspace)]; draft != nil {
			in.DraftModel = draft.model
		}
		draftAgent = m.liveAgent()
		if srv, _, ok := m.activeServer(); ok {
			server = srv
			workspaceID = string(top.workspace)
			in.WorkspaceLast = clientcore.WorkspaceLastModel(srv.Workspaces(), workspaceID)
		}
	} else if srv, proj, ok := m.activeSession(); ok {
		server = srv
		in.SessionModel = proj.Session.Model.Or("")
		workspaceID = string(proj.Session.WorkspaceID)
		sessionID = string(proj.Session.ID)
	}
	needsServerDefault := (!in.Draft && in.SessionModel == "") ||
		(in.Draft && in.DraftModel == "" && in.WorkspaceLast == "")
	if needsServerDefault && server != nil && workspaceID != "" {
		m.mu.Lock()
		gen := m.modelsGeneration
		m.mu.Unlock()
		key := fmt.Sprintf("%s|%s|%s|%s|%d", workspaceID, sessionID, draftAgent, server.ConfigRevision(), gen)
		if m.resolvedModels.Begin(key, time.Now()) {
			go func() {
				model, err := server.Connection().ResolvedModel(context.Background(), workspaceID, sessionID, draftAgent)
				m.onMain(func() { m.resolvedModels.Complete(key, model, err == nil, time.Now()) })
			}()
		}
		if value, ok := m.resolvedModels.Lookup(key); ok {
			in.ResolvedDefault, in.ResolvedDefaultReady = value, true
		}
	}
	return clientui.ResolveLiveModel(in)
}

// pushRecentModel remembers one model selection, reasoning level included,
// most recent first.
func (m *Mobile) pushRecentModel(reference string) {
	if m.composerStore == nil {
		return
	}
	m.composerStore.recent = clientui.PushRecentModel(m.composerStore.recent, reference, recentModelsLimit)
	m.saveComposerStore()
}

// contextUsage reads the open session's context usage, the desktop
// composer's meter: the last turn's measured tokens over the catalog's
// context window for the selection that ran it.
func (m *Mobile) contextUsage() clientui.ContextUsageInfo {
	info := clientui.ContextUsageInfo{}
	_, proj, ok := m.activeSession()
	if !ok {
		return info
	}
	usage, ok := clientcore.LastTurnUsage(proj.Messages)
	if !ok {
		return info
	}
	info.Last = &clientui.UsageSnapshot{
		Input:      usage.Input,
		Output:     usage.Output,
		Reasoning:  usage.Reasoning,
		CacheRead:  usage.CacheRead,
		CacheWrite: usage.CacheWrite,
	}
	info.Used = usage.Input + usage.Output
	info.Limit = m.currentModelContext()
	if info.Limit <= 0 {
		info.Limit = m.modelContextOf(usage.ProviderID, usage.ModelID)
	}
	return info
}

// currentModelContext is the open model's context window, 0 when the
// catalog lacks the model or its limits.
func (m *Mobile) currentModelContext() int64 {
	reference := m.liveModel()
	base, _ := clientcore.SplitModelReference(reference)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, model := range m.models {
		if model.Reference == base {
			return model.Context
		}
	}
	return 0
}

// modelContextOf is the context window the catalog reports for a turn's
// provider/model pair — the selection a session without its own resolves
// at turn time — 0 when the catalog lacks the pair.
func (m *Mobile) modelContextOf(providerID, modelID string) int64 {
	if providerID == "" || modelID == "" {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, model := range m.models {
		if model.ProviderID != providerID {
			continue
		}
		// The reference is provider/model#variant; the pair matches the
		// model's segment exactly, variant aside.
		base := model.Reference
		if i := strings.IndexByte(base, '#'); i >= 0 {
			base = base[:i]
		}
		if base == providerID+"/"+modelID {
			return model.Context
		}
	}
	return 0
}

// canSend reports whether a send has somewhere to go.
func (m *Mobile) canSend() bool {
	if _, _, ok := m.activeSession(); ok {
		return true
	}
	_, active := m.draftActive()
	return active
}

// wireComposerSources feeds the composer's pickers with the shell's own
// data: the built-in agent profiles at once, and the server's merged catalog
// over GET /api/v1/models. It runs once the attachment is live.
func (m *Mobile) wireComposerSources() {
	m.refreshModels()
}

// syncModels refetches the catalog when the composer's workspace changed: a
// project's config may overlay the global one, so the picker asks for the
// workspace its session drafts in. The fetched workspace's mark makes the
// comparison; a fetch in flight holds its mark until it lands, and the next
// frame refetches if it answered for an older workspace.
func (m *Mobile) syncModels() {
	workspace := m.composerWorkspace()
	m.mu.Lock()
	fetching := m.activeServerID != "" && m.modelsTried[m.activeServerID]
	fetched := m.modelsWorkspace
	m.mu.Unlock()
	if fetching || workspace == fetched {
		return
	}
	m.refreshModels()
}

// refreshModels fetches the active server's merged model catalog for the
// composer's picker, for the workspace the composer drafts for: the open
// session's, else the draft's, else the global listing. The tried mark goes
// on before the fetch leaves, so a re-entry while the fetch is in flight
// does not start a second one. A failed fetch takes the mark back off, so
// the next attach retries the server.
func (m *Mobile) refreshModels() {
	if m.cfg.Models != nil {
		return
	}
	server, serverID, ok := m.activeServer()
	if !ok {
		return
	}
	workspace := m.composerWorkspace()
	m.mu.Lock()
	tried := m.modelsTried[serverID]
	if !tried {
		if m.modelsTried == nil {
			m.modelsTried = map[string]bool{}
		}
		m.modelsTried[serverID] = true
		m.modelsWorkspace = workspace
	}
	m.mu.Unlock()
	if tried {
		return
	}
	go func() {
		list, err := server.Connection().Models(context.Background(), clientcore.ParseID(workspace), true)
		if err != nil {
			m.onMain(func() {
				m.mu.Lock()
				delete(m.modelsTried, serverID)
				m.mu.Unlock()
			})
			return
		}
		options := make([]ModelOption, 0, len(list.Models))
		for _, model := range list.Models {
			// Reasoning levels are model variants: the picker lists the model
			// once and offers the levels as its effort.
			levels := make([]string, 0, len(model.Variants))
			for _, variant := range model.Variants {
				levels = append(levels, variant.ID)
			}
			options = append(options, ModelOption{
				Reference:   model.ID,
				Title:       model.Name,
				Levels:      levels,
				Unavailable: !model.Available,
				Reason:      model.Reason.Or(""),
				ProviderID:  model.ProviderID,
				Context:     model.Limits.Context,
			})
		}
		m.onMain(func() {
			m.mu.Lock()
			m.models = options
			m.modelsGeneration++
			m.mu.Unlock()
		})
	}()
}

// sendPrompt admits one prompt through the optimistic overlay and releases
// the composer when the send settles. A draft has no session yet: its first
// prompt creates the session and then sends. A refusal restores the draft —
// the held-queue send's failure path behaves the same — and says why.
func (m *Mobile) sendPrompt(text string, delivery clientcore.InboxDelivery, files []AttachedFile) {
	if m.maybeConfirmHeldQueue(text, delivery, files) {
		return
	}
	m.recordPrompt(m.composerWorkspace(), text)
	server, session, ok := m.activeSession()
	if ok {
		sessionID := string(session.Session.ID)
		refs := make([]clientcore.AttachmentRef, 0, len(files))
		for _, file := range files {
			refs = append(refs, file.Ref)
		}
		result := server.SendPrompt(context.Background(), session.Session.ID, clientcore.PromptInput{
			Text:        text,
			Delivery:    delivery,
			Attachments: refs,
		})
		go func() {
			settled := <-result
			m.onMain(func() {
				m.composer.sending = false
				if settled.Err == nil || m.activeSessionID != sessionID {
					// A session switch reset the composer to its new scope.
					return
				}
				m.composerError(msgNow("composer.sendFailed", map[string]any{"error": settled.Err.Error()}))
				m.composer.RestoreDraft(text, nil)
				m.composer.attachments = files
				m.composer.focus()
			})
		}()
		return
	}
	top, active := m.draftActive()
	server, _, ok = m.activeServer()
	if !ok || !active {
		return
	}
	m.sendDraft(server, string(top.workspace), text, delivery, files)
}

// interrupt stops the active session's execution.
func (m *Mobile) interrupt() {
	server, session, ok := m.activeSession()
	if !ok {
		return
	}
	go func() {
		_ = server.Interrupt(context.Background(), session.Session.ID)
	}()
}

// attachFiles opens the attachment picker and hands the chosen files to the
// composer. An injected picker answers inline on the calling thread (tests
// drive it so). Otherwise the system document picker runs on a background
// goroutine — it blocks until dismissed, and attachPaths' session uploads
// run network round trips off the UI thread. A draft's files stay local
// paths until its first prompt creates the session.
func (m *Mobile) attachFiles(deliver func([]AttachedFile)) {
	if m.cfg.PickFiles != nil {
		files, err := m.cfg.PickFiles()
		if err != nil {
			return
		}
		deliver(files)
		return
	}
	open := m.openFileDialog
	if open == nil {
		open = mygo.Dialog.Open
	}
	go func() {
		paths, err := open(mygo.OpenDialogOptions{
			Title:    msgNow("composer.attach", nil),
			Multiple: true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		m.attachPaths(paths, deliver)
	}()
}

// activeServerIs reports whether the named server is the active one.

// applyModel applies one model selection to the open session. A refusal
// clears the picker: the session's model never lies. In a draft the pick is
// held for the session the first prompt creates.
func (m *Mobile) applyModel(reference string) {
	m.pushRecentModel(reference)
	if top, active := m.draftActive(); active {
		if m.drafts == nil {
			m.drafts = map[string]*mobileDraft{}
		}
		draft := m.drafts[string(top.workspace)]
		if draft == nil {
			draft = &mobileDraft{}
			m.drafts[string(top.workspace)] = draft
		}
		draft.model = reference
		m.applyComposerDraftEntry(string(top.workspace), m.composer.prompt(),
			m.composer.DraftDocument(), reference, draft.agent)
		// Persist the manual pair on the project on the server immediately so
		// a future session remembers it even before this draft's first send.
		if reference != "" {
			workspace := string(top.workspace)
			if server, _, ok := m.activeServer(); ok {
				go func() {
					_, _ = server.Connection().SetWorkspaceModel(context.Background(),
						clientcore.ParseID(workspace), reference)
				}()
			}
		}
		return
	}
	server, session, ok := m.activeSession()
	if !ok || reference == "" {
		return
	}
	go func() {
		if _, err := server.Connection().UpdateSession(context.Background(),
			session.Session.ID, clientcore.UpdateSessionModel(reference)); err != nil {
			m.onMain(func() { m.composer.model = "" })
		}
	}()
}

// activeServerIs reports whether the named server is the active one.
func (m *Mobile) activeServerIs(serverID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activeServerID == serverID
}

// commandsLoading reports whether the focused workspace's command fetch is
// in flight, the touch twin of the desktop composer's loading gate.
func (m *Mobile) commandsLoading() bool {
	workspace := m.composerWorkspace()
	if workspace == "" || m.cfg.Commands != nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.commandsTried[workspace] && m.commands[workspace] == nil
}

// invalidateSlashCatalog drops and refetches one workspace's slash
// commands and skills so the composer panel sees setting edits at once.
func (m *Mobile) invalidateSlashCatalog(workspace string) {
	if workspace == "" {
		return
	}
	m.mu.Lock()
	delete(m.commandsTried, workspace)
	delete(m.commands, workspace)
	delete(m.skillsTried, workspace)
	delete(m.skills, workspace)
	m.mu.Unlock()
	id := clientcore.ParseID(workspace)
	m.refreshCommands(id)
	m.refreshSkills(id)
}

// composerConfigDefaults holds one server's redacted defaults the draft
// composer's resolution reads.
type composerConfigDefaults struct {
	defaultModel     string
	promptPrediction *bool
	agentModels      map[string]string
	// revision is the config revision these values were stamped at — the
	// one they were read at, or the one a failed or pre-write read
	// attempted. The Agents page's defaults card refetches once the feed
	// reports a newer one.
	revision string
}

func (m *Mobile) composerDefaults() composerConfigDefaults {
	_, serverID, ok := m.activeServer()
	if !ok {
		return composerConfigDefaults{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.composerConfig[serverID]
}

func (m *Mobile) ensureConfigValues() {
	_, serverID, ok := m.activeServer()
	if !ok {
		return
	}
	m.mu.Lock()
	tried := m.configValuesTried[serverID]
	if !tried {
		if m.configValuesTried == nil {
			m.configValuesTried = map[string]bool{}
		}
		m.configValuesTried[serverID] = true
	}
	m.mu.Unlock()
	if !tried {
		m.refreshConfigValues()
	}
}

// refreshConfigValues fetches the active server's redacted default model
// and per-agent model overrides off the UI thread.
//
// One read is out at a time, so no answer lands over a newer one: a call
// during a read is owed one follow-up instead. An answer stamps the revision
// it was read at, which is what the defaults card compares the feed's
// against; a failed read stamps the revision it attempted, so the card does
// not retry it every frame. A read that left with a defaults write still out
// only stamps: it may predate the write, whose completion orders the read
// that applies.
func (m *Mobile) refreshConfigValues() {
	server, serverID, ok := m.activeServer()
	if !ok {
		return
	}
	attempted := server.ConfigRevision()
	m.mu.Lock()
	if m.configValuesFetching {
		m.configValuesDirty = true
		m.mu.Unlock()
		return
	}
	m.configValuesFetching = true
	m.configValuesFetchedStamp = server.ConfigStamp()
	settled := m.configDefaultSettled
	m.mu.Unlock()
	go func() {
		revision, err := server.Connection().Config(context.Background())
		m.onMain(func() {
			defaults := composerConfigDefaults{}
			if err == nil {
				defaults.revision = revision.Revision
				if raw, ok := revision.Values["model"]; ok {
					_ = json.Unmarshal(raw, &defaults.defaultModel)
				}
				promptPrediction := true
				if raw, ok := revision.Values["promptPrediction"]; ok {
					_ = json.Unmarshal(raw, &promptPrediction)
				}
				defaults.promptPrediction = &promptPrediction
				if raw, ok := revision.Values["agents"]; ok {
					var agents any
					if err := json.Unmarshal(raw, &agents); err == nil {
						defaults.agentModels = composerConfigAgentModels(agents)
					}
				}
			}
			m.mu.Lock()
			m.configValuesFetching = false
			if m.composerConfig == nil {
				m.composerConfig = map[string]composerConfigDefaults{}
			}
			if m.configValuesTried == nil {
				m.configValuesTried = map[string]bool{}
			}
			m.configValuesTried[serverID] = true
			if err != nil {
				// The values stay; only the stamp moves.
				shown := m.composerConfig[serverID]
				shown.revision = attempted
				m.composerConfig[serverID] = shown
			} else if m.configDefaultWrites == settled {
				m.composerConfig[serverID] = defaults
			} else {
				shown := m.composerConfig[serverID]
				shown.revision = defaults.revision
				m.composerConfig[serverID] = shown
			}
			dirty := m.configValuesDirty
			m.configValuesDirty = false
			m.mu.Unlock()
			if dirty {
				m.refreshConfigValues()
			}
		})
	}()
}

func composerConfigAgentModels(raw any) map[string]string {
	object, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]string, len(object))
	for id, entry := range object {
		fields, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if model, ok := fields["model"].(string); ok && model != "" {
			thought, _ := fields["thoughtLevel"].(string)
			out[id] = clientui.PairModelReference(model, thought)
		}
	}
	return out
}

func (m *Mobile) providerTitle(id string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, row := range m.providers {
		if row.id == id && row.name != "" {
			return row.name
		}
	}
	return id
}

func (m *Mobile) ensureProviderTitles() {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	// Stamp-gated inside refreshProviders: keeps composer provider titles
	// current after external provider edits without refetch loops.
	m.refreshProviders(server)
}

func (m *Mobile) composerProject() (id, name string, ok bool) {
	top, active := m.draftActive()
	if !active || clientcore.IsLooseWorkspace(top.workspace) {
		return "", "", false
	}
	id = string(top.workspace)
	name = id
	if server, _, serverOK := m.activeServer(); serverOK {
		for _, item := range server.Workspaces() {
			if item.ID == top.workspace {
				name = item.Name
				break
			}
		}
	}
	return id, name, true
}

func (m *Mobile) composerProjects() []ProjectOption {
	server, _, ok := m.activeServer()
	if !ok {
		return nil
	}
	workspaces := server.Workspaces()
	projects := make([]ProjectOption, 0, len(workspaces))
	for _, item := range workspaces {
		projects = append(projects, ProjectOption{ID: string(item.ID), Name: item.Name, MultiRoot: len(item.Roots) > 1})
	}
	return projects
}

func (m *Mobile) selectDraftProject(id string) {
	top, active := m.draftActive()
	if !active || id == "" || string(top.workspace) == id || m.composer.sending {
		return
	}
	m.prepareProjectDraftForSwitch(string(top.workspace), id)
}

func (m *Mobile) prepareProjectDraftForSwitch(fromID, id string) {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	go func() {
		_, err := server.Connection().PrepareWorkspaceSession(context.Background(), clientcore.ParseID(id))
		m.onMain(func() {
			if err != nil {
				m.mu.Lock()
				m.pendingToast = &ui.Toast{Title: mobileProjectToastError(err), Type: "error"}
				m.mu.Unlock()
				return
			}
			// Re-check the draft we started from is still open (or already switched).
			curTop, stillDraft := m.draftActive()
			if !stillDraft || string(curTop.workspace) != fromID {
				return
			}
			// Flush on the UI thread in m.view (never push Router from m.onMain).
			m.queueSessionsNav("switch-draft", id, fromID)
		})
	}()
}

func (m *Mobile) selectDraftProjectNow(id string) {
	top, active := m.draftActive()
	if !active || id == "" || string(top.workspace) == id || m.composer.sending {
		return
	}
	m.stashDraft(string(top.workspace))
	m.replaceSessionsPath(draftRoutePath(id))
	m.composer.Reset()
	m.restoreDraft(id)
	m.updateSessionFocus()
	m.refreshCommands(clientcore.ParseID(id))
	m.refreshSkills(clientcore.ParseID(id))
	m.saveNavigation()
}
