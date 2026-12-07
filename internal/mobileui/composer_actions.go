package mobileui

import (
	"context"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// composerActions wires the composer to the shell's calls.
func (m *Mobile) composerActions() ComposerActions {
	return ComposerActions{
		Send:       m.sendPrompt,
		Stop:       m.interrupt,
		Attach:     m.attachFiles,
		Commands:   m.commandsSource,
		Agents:     m.agentsSource,
		Models:     m.modelsSource,
		ApplyModel: m.applyModel,
		ApplyAgent: m.applyAgent,
		Agent:      m.liveAgent,
		CanSend:    m.canSend,
	}
}

// commandsSource is the slash menu's entries: the injected source, or the
// focused session's workspace commands fetched over the server's commands
// endpoint — the same catalog a prompt's `/<command ID>` expands through.
func (m *Mobile) commandsSource() []SlashCommand {
	if m.cfg.Commands != nil {
		return m.cfg.Commands()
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

// agentsSource is the agent picker's profiles: the injected source, or the
// shell's list of the server's built-in profiles.
func (m *Mobile) agentsSource() []AgentOption {
	if m.cfg.Agents != nil {
		return m.cfg.Agents()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.agents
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

// liveAgent is the open session's running agent profile.
func (m *Mobile) liveAgent() string {
	_, proj, ok := m.activeSession()
	if !ok {
		return ""
	}
	if agent, ok := proj.Session.AgentID.Get(); ok {
		return agent
	}
	return ""
}

// canSend reports whether a send has somewhere to go.
func (m *Mobile) canSend() bool {
	_, _, ok := m.activeSession()
	return ok
}

// wireComposerSources feeds the composer's pickers with the shell's own
// data: the built-in agent profiles at once, and the server's merged catalog
// over GET /api/v1/models. It runs once the attachment is live.
func (m *Mobile) wireComposerSources() {
	m.mu.Lock()
	m.agents = builtinAgents()
	m.mu.Unlock()
	m.refreshModels()
}

// refreshModels fetches the active server's merged catalog for the model
// picker, once per server: the tried mark goes on before the fetch leaves,
// so a re-entry while the fetch is in flight does not start a second one. A
// failed fetch takes the mark back off, so the next attach retries the
// server.
func (m *Mobile) refreshModels() {
	if m.cfg.Models != nil {
		return
	}
	server, serverID, ok := m.activeServer()
	if !ok {
		return
	}
	m.mu.Lock()
	tried := m.modelsTried[serverID]
	if !tried {
		if m.modelsTried == nil {
			m.modelsTried = map[string]bool{}
		}
		m.modelsTried[serverID] = true
	}
	m.mu.Unlock()
	if tried {
		return
	}
	go func() {
		list, err := server.Connection().Models(context.Background())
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
			options = append(options, ModelOption{Reference: model.ID, Title: model.Name})
		}
		m.onMain(func() {
			m.mu.Lock()
			m.models = options
			m.mu.Unlock()
		})
	}()
}

// sendPrompt admits one prompt through the optimistic overlay and releases
// the composer when the send settles.
func (m *Mobile) sendPrompt(text string, delivery clientcore.InboxDelivery, refs []clientcore.AttachmentRef) {
	server, session, ok := m.activeSession()
	if !ok {
		return
	}
	result := server.SendPrompt(context.Background(), session.Session.ID, clientcore.PromptInput{
		Text:        text,
		Delivery:    delivery,
		Attachments: refs,
	})
	go func() {
		<-result
		m.onMain(func() { m.composer.sending = false })
	}()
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

// attachFiles delivers the injected picker's already-uploaded references as
// chips. A nil picker never reaches this action: the composer hides it.
func (m *Mobile) attachFiles(deliver func([]AttachedFile)) {
	if m.cfg.PickFiles == nil {
		return
	}
	files, err := m.cfg.PickFiles()
	if err != nil {
		return
	}
	deliver(files)
}

// applyModel applies one model selection to the open session. A refusal
// clears the picker: the session's model never lies.
func (m *Mobile) applyModel(reference string) {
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

// applyAgent applies one agent profile to the open session.
func (m *Mobile) applyAgent(agent string) {
	server, session, ok := m.activeSession()
	if !ok {
		return
	}
	go func() {
		_, _ = server.Connection().UpdateSession(context.Background(),
			session.Session.ID, clientcore.UpdateSessionAgent(agent))
	}()
}

// createSession opens a session in a workspace and opens its page: the
// list's new-session action, with no modal between the tap and the page.
func (m *Mobile) createSession(workspace string) {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	go func() {
		session, err := server.Connection().CreateSession(context.Background(),
			clientcore.CreateSessionIn(clientcore.ParseID(workspace), ""))
		if err != nil {
			logf("create the session: %v", err)
			return
		}
		id := string(session.ID)
		m.onMain(func() {
			m.selectSession(workspace, id)
		})
	}()
}

// activeServerIs reports whether the named server is the active one.
func (m *Mobile) activeServerIs(serverID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activeServerID == serverID
}
