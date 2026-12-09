package ui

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
	// session. The picker blocks until it is dismissed, so it never runs in
	// the view build.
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
	// Agent is the open session's running agent profile, shown as the
	// picker's checked item. Nil shows the session-less state.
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

// composer is the prompt composer: send, steer while running, queue, stop,
// attachments, slash commands, and the agent and model pickers. The draft
// and the attachments are memory-only: nothing about them is ever
// persisted, and a session change drops them.
type composer struct {
	actions ComposerActions

	draft       string
	attachments []AttachedFile

	// running marks a live execution: Enter steers, the primary button
	// says so, and Stop shows.
	running bool
	// sending marks a send in flight; the buttons hold still until the
	// overlay reconciles.
	sending bool

	// model is the model picker's selection; empty is the session's
	// default. The agent is not a picker-owned field: the picker shows the
	// session's running profile, which the actions carry, and a choice
	// applies to the session through them.
	model string

	// input is the draft's bound focus handle: choosing a slash command
	// hands the keyboard back to the input.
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

// newComposer returns a composer.
func newComposer() *composer {
	return &composer{}
}

// Reset drops the memory-only state: a session change never carries a
// draft, attachments, or picker choices over.
func (co *composer) Reset() {
	co.draft = ""
	co.attachments = nil
	co.sending = false
	co.model = ""
	co.focusPending = false
}

// focus asks the next view build to focus the input.
func (co *composer) focus() {
	co.focusPending = true
}

// canSend reports whether a send has somewhere to go.
func (co *composer) canSend() bool {
	return co.actions.CanSend == nil || co.actions.CanSend()
}

// draftEmpty reports whether a send has nothing to carry.
func (co *composer) draftEmpty() bool {
	return strings.TrimSpace(co.draft) == "" && len(co.attachments) == 0
}

// acceptAttachments lands the picked files as chips. It runs on the UI
// thread, whenever the picker's uploads finish — a chip is a real
// attachment reference by the time it shows.
func (co *composer) acceptAttachments(files []AttachedFile) {
	co.attachments = append(co.attachments, files...)
}

// send admits the draft with the delivery kind and clears it. The
// attachments travel with it and leave the chip row.
func (co *composer) send(delivery clientcore.InboxDelivery) bool {
	if co.draftEmpty() || !co.canSend() || co.actions.Send == nil {
		// Nothing goes out: with no target the draft stays for the
		// session that opens next, and nothing is dropped silently.
		return false
	}
	text := strings.TrimSpace(co.draft)
	files := append([]AttachedFile(nil), co.attachments...)
	co.draft = ""
	co.attachments = nil
	co.sending = true
	co.actions.Send(text, delivery, files)
	return true
}

// slashChoices filters the command menu to the draft's `/<prefix>`.
func (co *composer) slashChoices() []SlashCommand {
	if co.actions.Commands == nil || !strings.HasPrefix(co.draft, "/") {
		return nil
	}
	word := co.draft
	if i := strings.IndexAny(word, " \n"); i >= 0 {
		// A space ends the command word: the menu closes.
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

// view builds the composer into c.
func (co *composer) view(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Padding(12, 16).Children(func() {
		ui.Column(c.Key("composer-card")).Padding(12, 12).Gap(10).Background(t.Surface).Radius(12).
			BorderWidth(1).BorderColor(t.Border).Children(func() {
			if choices := co.slashChoices(); len(choices) > 0 {
				ui.Column(c.Key("slash-menu")).MaxHeight(180).Background(t.Background).Radius(8).
					BorderWidth(1).BorderColor(t.Border).Children(func() {
					for _, command := range choices {
						command := command
						ui.Row(c.Key("slash-"+command.ID)).Padding(6, 10).Gap(8).Children(func() {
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
			if len(co.attachments) > 0 {
				ui.Row(c).Gap(6).Children(func() {
					for i, item := range co.attachments {
						i, item := i, item
						ui.Row(c.Key("att-"+item.Name)).Gap(4).AlignItems(ui.Center).Padding(3, 7).
							Background(t.Background).Radius(6).Children(func() {
							ui.Icon(c, icons.Paperclip).FontSize(12)
							ui.Text(c, item.Name).FontSize(12)
							if ui.Button(c, "").Label(msg(c, "composer.remove", map[string]any{"name": item.Name})).
								Tooltip(msg(c, "composer.remove", map[string]any{"name": item.Name})).Children(func() {
								ui.Icon(c, icons.Close).FontSize(12)
							}).Clicked() {
								co.attachments = append(co.attachments[:i], co.attachments[i+1:]...)
							}
						})
					}
				})
			}
			ui.TextArea(c.Key("composer-input"), &co.draft).Lines(2, 6).Grow(1).
				Label(msg(c, "composer.inputLabel", nil)).
				Placeholder(msg(c, "composer.placeholder", nil)).
				Bind(&co.input).
				OnTextKey(co.onTextKey)
			ui.Row(c.Key("composer-actions")).Gap(8).AlignItems(ui.Center).Children(func() {
				if ui.Button(c.Key("attach"), "").Label(msg(c, "composer.attachLabel", nil)).
					Tooltip(msg(c, "composer.attach", nil)).Children(func() {
					ui.Icon(c, icons.Paperclip)
				}).Clicked() && co.actions.Attach != nil {
					co.actions.Attach(co.acceptAttachments)
				}
				ui.MenuButton(c.Key("agent-picker"),
					msg(c, "composer.agent", map[string]any{"agent": co.agentDisplay()}), co.agentMenu)
				ui.MenuButton(c.Key("model-picker"),
					msg(c, "composer.model", map[string]any{"model": co.modelDisplay()}), co.modelMenu)
				ui.Spacer(c)
				if co.running {
					// Stop is the one control that always matters mid-run; the
					// delivery choice appears only once there is something to
					// deliver, so the row never shows three equal buttons.
					if ui.Button(c.Key("stop"), "").Label(msg(c, "composer.stop", nil)).
						Tooltip(msg(c, "composer.stopHint", nil)).
						Children(func() { ui.Icon(c, icons.Square).FontSize(12) }).Clicked() && co.actions.Stop != nil {
						co.actions.Stop()
					}
					if !co.draftEmpty() {
						if ui.Button(c.Key("queue"), msg(c, "composer.queue", nil)).
							Disabled(co.sending || !co.canSend()).Clicked() {
							co.send(clientcore.DeliveryQueue)
							co.input.Focus()
						}
					}
				} else if co.draftEmpty() {
					ui.Text(c, msg(c, "composer.hint", nil)).TextColor(t.TextMuted).FontSize(11)
				}
				primary := msg(c, "composer.send", nil)
				if co.sending {
					primary = msg(c, "composer.sending", nil)
				} else if co.running {
					primary = msg(c, "composer.steer", nil)
				}
				if ui.PrimaryButton(c.Key("primary-send"), primary).Disabled(co.draftEmpty() || co.sending || !co.canSend()).Clicked() {
					co.send(co.enterDelivery())
					co.input.Focus()
				}
			})
		})
		if co.focusPending {
			co.input.Focus()
			co.focusPending = false
		}
	})
}

// onTextKey is the composer's key seam: Enter sends, Shift+Enter is a
// newline, and Cmd/Ctrl+Enter queues. Enter during an input-method
// composition is consumed by the input before this runs, so composition
// never sends (the spike proved it; ui.TextKey carries it).
func (co *composer) onTextKey(k ui.TextKey) bool {
	switch {
	case k.Key == ui.KeyEnter && k.Mods == 0:
		if co.send(co.enterDelivery()) {
			k.SetText("")
		}
		return true
	case k.Key == ui.KeyEnter && k.Mods&(ui.Cmd|ui.Ctrl) != 0:
		if co.send(clientcore.DeliveryQueue) {
			k.SetText("")
		}
		return true
	}
	return false
}

// enterDelivery is what plain Enter sends: steer while an execution runs,
// queue otherwise.
func (co *composer) enterDelivery() clientcore.InboxDelivery {
	if co.running {
		return clientcore.DeliverySteer
	}
	return clientcore.DeliveryQueue
}

// agentDisplay is the agent picker's label: the open session's running
// profile, or the session-less state.
func (co *composer) agentDisplay() string {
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
func (co *composer) liveAgent() string {
	if co.actions.Agent == nil {
		return ""
	}
	return co.actions.Agent()
}

// modelDisplay is the model picker's label.
func (co *composer) modelDisplay() string {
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

// agentMenu builds the agent picker's menu: every built-in profile listed,
// the session's running one checked, and a choice applies to the session at
// once — the picker shows the session's live profile, which the applied
// event updates.
func (co *composer) agentMenu(m *ui.Menu) {
	if co.actions.Agents == nil {
		return
	}
	live := co.liveAgent()
	for _, agent := range co.actions.Agents() {
		agent := agent
		if m.Item(agent.Title).Radio(agent.ID == live).Chosen() {
			if co.actions.ApplyAgent != nil {
				co.actions.ApplyAgent(agent.ID)
			}
		}
	}
}

// modelMenu builds the model picker's menu; a choice applies to the
// session at once.
func (co *composer) modelMenu(m *ui.Menu) {
	if co.actions.Models == nil {
		return
	}
	for _, model := range co.actions.Models() {
		model := model
		if m.Item(model.Title).Radio(co.model == model.Reference).Chosen() {
			co.model = model.Reference
			if co.actions.ApplyModel != nil {
				co.actions.ApplyModel(model.Reference)
			}
		}
	}
}
