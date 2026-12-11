package mobileui

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// SlashCommand is one command the slash menu offers. The server expands a
// prompt whose text starts with `/<command ID>`; the composer fills the
// draft and lets the server do the expanding.
type SlashCommand struct {
	ID          string
	Title       string
	Description string
}

// AgentOption is one agent profile the agent picker offers.
type AgentOption struct {
	ID    string
	Title string
}

// ModelOption is one catalog model the model picker offers.
type ModelOption struct {
	// Reference is the durable `provider/model#variant` selection.
	Reference string
	Title     string
}

// ComposerActions are the composer's effects, wired by the app.
type ComposerActions struct {
	// Send admits one prompt with its delivery kind and attachments. A draft
	// attachment still carries its local Path; the shell uploads it once the
	// first prompt has created the session.
	Send func(text string, delivery clientcore.InboxDelivery, files []AttachedFile)
	// Stop interrupts the running execution.
	Stop func()
	// Attach opens the attachment picker; the files arrive later, on the UI
	// thread, through deliver. A real session's uploads land as chips; a
	// draft keeps its files' local paths until its first prompt creates the
	// session. Nil hides the attach button: the mobile platform picker wires
	// in when the app ships it.
	Attach func(deliver func(files []AttachedFile))
	// Commands lists the slash commands.
	Commands func() []SlashCommand
	// Agents lists the agent profiles.
	Agents func() []AgentOption
	// Models lists the catalog models.
	Models func() []ModelOption
	// ApplyModel applies one model selection to the session.
	ApplyModel func(reference string)
	// ApplyAgent applies one agent profile to the session.
	ApplyAgent func(agentID string)
	// Agent is the open session's running agent profile.
	Agent func() string
	// CanSend reports whether a send has somewhere to go. Nil means yes.
	CanSend func() bool
}

// AttachedFile is one file the composer attaches: the name its chip shows,
// the server-side reference a real session send carries, and the local path
// a draft holds until its first prompt creates the session.
type AttachedFile struct {
	Name string
	Ref  clientcore.AttachmentRef
	Path string
}

// mobileComposer is the prompt composer: send, steer while running, queue,
// stop, and the pickers. The draft and the attachments are memory-only:
// nothing about them is ever persisted, and a session change drops them.
type mobileComposer struct {
	actions ComposerActions

	draft       string
	attachments []AttachedFile

	// running marks a live execution: the primary button steers, and Stop
	// shows.
	running bool
	// sending marks a send in flight; the buttons hold still until the
	// overlay reconciles.
	sending bool

	// model is the model picker's selection; empty is the session's
	// default.
	model string

	// error is the last send failure, shown above the input until the next
	// send clears it.
	error string

	// input is the draft's bound focus handle.
	input ui.Handle
	// focusPending asks the next view build to focus the input, so opening
	// or restoring a draft readies the keyboard without stealing focus on
	// every rebuild.
	focusPending bool
}

// builtinAgents is the shell's list of the server's built-in profiles
// (GLOSSARY: build, plan, general, explore).
func builtinAgents() []AgentOption {
	return []AgentOption{
		{ID: "build", Title: "Build"},
		{ID: "plan", Title: "Plan"},
		{ID: "general", Title: "General"},
		{ID: "explore", Title: "Explore"},
	}
}

// newMobileComposer returns a composer.
func newMobileComposer() *mobileComposer {
	return &mobileComposer{}
}

// Reset drops the memory-only state: a session change never carries a
// draft, attachments, or picker choices over.
func (co *mobileComposer) Reset() {
	co.draft = ""
	co.attachments = nil
	co.sending = false
	co.model = ""
	co.error = ""
	co.focusPending = false
}

// focus asks the next view build to focus the input.
func (co *mobileComposer) focus() {
	co.focusPending = true
}

// canSend reports whether a send has somewhere to go.
func (co *mobileComposer) canSend() bool {
	return co.actions.CanSend == nil || co.actions.CanSend()
}

// draftEmpty reports whether a send has nothing to carry.
func (co *mobileComposer) draftEmpty() bool {
	return strings.TrimSpace(co.draft) == "" && len(co.attachments) == 0
}

// acceptAttachments lands the picked files as chips. It runs on the UI
// thread, whenever the picker's work is delivered.
func (co *mobileComposer) acceptAttachments(files []AttachedFile) {
	co.attachments = append(co.attachments, files...)
}

// send admits the draft with the delivery kind and clears it. The
// attachments travel with it and leave the chip row.
func (co *mobileComposer) send(delivery clientcore.InboxDelivery) bool {
	if co.draftEmpty() || !co.canSend() || co.actions.Send == nil {
		return false
	}
	text := strings.TrimSpace(co.draft)
	files := append([]AttachedFile(nil), co.attachments...)
	co.actions.Send(text, delivery, files)
	co.draft = ""
	co.attachments = nil
	co.sending = true
	co.error = ""
	return true
}

// slashChoices filters the command menu to the draft's `/<prefix>`.
func (co *mobileComposer) slashChoices() []SlashCommand {
	if co.actions.Commands == nil || !strings.HasPrefix(co.draft, "/") {
		return nil
	}
	word := co.draft
	if i := strings.IndexAny(word, " \n"); i >= 0 {
		return nil
	}
	prefix := strings.TrimPrefix(word, "/")
	var out []SlashCommand
	for _, command := range co.actions.Commands() {
		if prefix == "" ||
			strings.HasPrefix(command.ID, prefix) ||
			strings.Contains(strings.ToLower(command.Title), strings.ToLower(prefix)) {
			out = append(out, command)
		}
	}
	return out
}

// view builds the composer into c, with the pending badge above it.
func (m *Mobile) composerView(c *ui.Context) {
	if _, proj, ok := m.activeSession(); ok {
		m.composer.running = proj.Execution != nil &&
			string(proj.Execution.Status) == "running"
	} else {
		m.composer.running = false
	}
	m.composerBadge(c)
	m.composer.view(c)
}

// composerBadge is the badge above the composer: the open session's pending
// asks — the same count the session list's row badge and the tab badge
// mirror.
func (m *Mobile) composerBadge(c *ui.Context) {
	_, proj, ok := m.activeSession()
	if !ok {
		return
	}
	approvals, questions := len(proj.Permissions), len(proj.Questions)
	if approvals == 0 && questions == 0 {
		return
	}
	t := c.Theme()
	var text string
	switch {
	case approvals > 0 && questions > 0:
		text = msg(c, "shell.pending.approvals", map[string]any{"count": approvals}) +
			" · " + msg(c, "shell.pending.questions", map[string]any{"count": questions})
	case approvals > 0:
		text = msg(c, "shell.pending.approvalSuffix", map[string]any{"count": approvals})
	default:
		text = msg(c, "shell.pending.questionSuffix", map[string]any{"count": questions})
	}
	ui.Row(c.Key("composer-badge")).Gap(4).AlignItems(ui.Center).Justify(ui.Center).
		Padding(4, 0).Children(func() {
		pill := ui.Row(c).Gap(4).AlignItems(ui.Center).Padding(4, 8).
			Background(t.SurfacePressed).Radius(10).
			Role(ui.RoleStatus).Label(text)
		pill.Children(func() {
			ui.Icon(c, icons.Bell).FontSize(14).TextColor(t.Warning)
			ui.Text(c, text).FontSize(12)
		})
	})
}

// view builds the composer into c.
func (co *mobileComposer) view(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Padding(8, 12).Gap(8).BorderWidth(1, 0, 0, 0).BorderColor(t.Border).Children(func() {
		if co.error != "" {
			ui.Text(c, co.error).TextColor(t.Danger).FontSize(12)
		}
		// The slash command menu rides above the input while the draft
		// names one.
		if choices := co.slashChoices(); len(choices) > 0 {
			ui.Column(c.Key("slash-menu")).MaxHeight(180).Background(t.Surface).Radius(8).
				BorderWidth(1).BorderColor(t.Border).Children(func() {
				for _, command := range choices {
					command := command
					ui.Row(c.Key("slash-"+command.ID)).Padding(4, 8).Gap(8).Children(func() {
						if ui.Button(c, command.Title).Justify(ui.Start).Clicked() {
							co.draft = "/" + command.ID + " "
							co.input.Focus()
						}
						if command.Description != "" {
							ui.Text(c, command.Description).TextColor(t.TextMuted).FontSize(11)
						}
					})
				}
			})
		}
		// The attachment chips.
		if len(co.attachments) > 0 {
			ui.Row(c).Gap(8).Children(func() {
				for i, item := range co.attachments {
					i, item := i, item
					ui.Row(c.Key("att-"+item.Name)).Gap(4).AlignItems(ui.Center).Padding(2, 8).
						Background(t.Surface).Radius(6).Children(func() {
						ui.Icon(c, icons.Paperclip).FontSize(12)
						ui.Text(c, item.Name).FontSize(12)
						if ui.Button(c, "").Label("Remove " + item.Name).Children(func() {
							ui.Icon(c, icons.Close).FontSize(12)
						}).Clicked() {
							co.attachments = append(co.attachments[:i], co.attachments[i+1:]...)
						}
					})
				}
			})
		}
		// The pickers, the delivery choice, and stop. A large text scale
		// wraps the row rather than clipping Stop off the right edge.
		pickers := ui.Row(c.Key("composer-pickers")).Gap(8).AlignItems(ui.Center)
		if c.Preferences().TextScale > 1.25 {
			pickers.Wrap()
		}
		pickers.Children(func() {
			ui.MenuButton(c.Key("agent-picker"),
				msg(c, "composer.agent", map[string]any{"agent": co.agentDisplay()}), co.agentMenu)
			ui.MenuButton(c.Key("model-picker"),
				msg(c, "composer.model", map[string]any{"model": co.modelDisplay()}), co.modelMenu)
			ui.Spacer(c)
			if co.running {
				if !co.draftEmpty() {
					if ui.Button(c.Key("queue"), msg(c, "composer.queue", nil)).
						Disabled(co.sending || !co.canSend()).Clicked() {
						co.send(clientcore.DeliveryQueue)
						co.input.Focus()
					}
				}
				// Stop stays reachable through the whole run; the send button
				// below is the one primary action.
				if ui.Button(c.Key("stop"), "").Label(msg(c, "composer.stop", nil)).
					Tooltip(msg(c, "composer.stopHint", nil)).
					Children(func() { ui.Icon(c, icons.Square).FontSize(12) }).Clicked() && co.actions.Stop != nil {
					co.actions.Stop()
				}
			}
		})
		// The input and the primary action.
		ui.Row(c.Key("composer-actions")).Gap(8).AlignItems(ui.End).Children(func() {
			if co.actions.Attach != nil {
				if ui.Button(c.Key("attach"), "").Label(msg(c, "composer.attachLabel", nil)).
					Tooltip(msg(c, "composer.attach", nil)).Children(func() {
					ui.Icon(c, icons.Paperclip)
				}).Clicked() {
					co.actions.Attach(co.acceptAttachments)
				}
			}
			ui.TextArea(c.Key("composer-input"), &co.draft).Lines(1, 5).Grow(1).
				Label(msg(c, "composer.inputLabel", nil)).
				Placeholder(msg(c, "composer.inputLabel", nil)).
				Bind(&co.input)
			primary := msg(c, "composer.send", nil)
			if co.running {
				primary = msg(c, "composer.steer", nil)
			}
			if ui.PrimaryButton(c.Key("primary-send"), primary).Disabled(co.draftEmpty() || co.sending || !co.canSend()).Clicked() {
				co.send(co.enterDelivery())
				co.input.Focus()
			}
		})
		if co.focusPending {
			co.input.Focus()
			co.focusPending = false
		}
	})
}

// enterDelivery is what the primary button sends: steer while an execution
// runs, queue otherwise.
func (co *mobileComposer) enterDelivery() clientcore.InboxDelivery {
	if co.running {
		return clientcore.DeliverySteer
	}
	return clientcore.DeliveryQueue
}

// agentDisplay is the agent picker's label: the open session's running
// profile, or the session-less state.
func (co *mobileComposer) agentDisplay() string {
	live := co.liveAgent()
	if live == "" {
		return "default"
	}
	if co.actions.Agents != nil {
		for _, agent := range co.actions.Agents() {
			if agent.ID == live {
				return agent.Title
			}
		}
	}
	return live
}

// liveAgent reads the session's running profile through the actions.
func (co *mobileComposer) liveAgent() string {
	if co.actions.Agent == nil {
		return ""
	}
	return co.actions.Agent()
}

// modelDisplay is the model picker's label.
func (co *mobileComposer) modelDisplay() string {
	if co.model == "" {
		return "default"
	}
	if co.actions.Models != nil {
		for _, model := range co.actions.Models() {
			if model.Reference == co.model {
				return model.Title
			}
		}
	}
	return co.model
}

// agentMenu builds the agent picker's menu.
func (co *mobileComposer) agentMenu(menu *ui.Menu) {
	if co.actions.Agents == nil {
		return
	}
	live := co.liveAgent()
	for _, agent := range co.actions.Agents() {
		agent := agent
		if menu.Item(agent.Title).Radio(agent.ID == live).Chosen() {
			if co.actions.ApplyAgent != nil {
				co.actions.ApplyAgent(agent.ID)
			}
		}
	}
}

// modelMenu builds the model picker's menu; a choice applies to the session
// at once.
func (co *mobileComposer) modelMenu(menu *ui.Menu) {
	if co.actions.Models == nil {
		return
	}
	for _, model := range co.actions.Models() {
		model := model
		if menu.Item(model.Title).Radio(co.model == model.Reference).Chosen() {
			co.model = model.Reference
			if co.actions.ApplyModel != nil {
				co.actions.ApplyModel(model.Reference)
			}
		}
	}
}

// itoa is the small non-negative-integer formatter the badges use.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	if n < 0 {
		return "?" // counts are never negative; a negative is a bug, not a value
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}
