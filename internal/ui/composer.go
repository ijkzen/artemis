package ui

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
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
	// DescriptionKey is the picker row's second line: what the profile
	// does, in the catalog's words. Empty shows no subtitle.
	DescriptionKey string
}

// ModelOption is one catalog model the model picker offers, with the
// reasoning levels the picker can select on top of it.
type ModelOption = clientui.ModelOption

// menuCheckMark marks the chosen row of a composer picker menu. A trailing
// check keeps the row's icon at the panel's edge; the engine's radio mark
// would reserve a 16px gutter on every row.
const menuCheckMark = "✓"

// The composer menus use the reference layout's dropdown widths (w-72 and
// w-64): a content-sized menu reads cramped beside the 672px composer.
const (
	composerProjectMenuWidth = 288
	composerAgentMenuWidth   = 256
)

// ProjectOption is one project the composer's project chip offers.
type ProjectOption struct {
	ID   string
	Name string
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
	// OpenProviders opens the provider settings, the surface that fixes a
	// catalog with nothing usable.
	OpenProviders func()
	// ApplyModel applies one model selection to the session.
	ApplyModel func(reference string)
	// Model is the open session's durable model selection, or the draft's
	// picker choice before its session exists. The picker shows it until the
	// user picks another.
	Model func() string
	// ApplyAgent applies one agent profile to the session.
	ApplyAgent func(agentID string)
	// Agent is the open session's running agent profile, shown as the
	// picker's checked item. Nil shows the session-less state.
	Agent func() string
	// CanSend reports whether a send has somewhere to go. Nil means yes.
	CanSend func() bool
	// Project reports the open draft's project for the chip above the
	// editor. Nil or ok=false hides the chip: a session's composer shows
	// none.
	Project func() (id, name string, ok bool)
	// Projects lists the projects the chip switches between.
	Projects func() []ProjectOption
	// SelectProject opens another project's new-session draft.
	SelectProject func(id string)
	// AddProject opens the add-project flow.
	AddProject func()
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

	// model is the model picker's own choice: empty shows the session's
	// model, which the actions carry. The agent is not a picker-owned field
	// either: the picker shows the session's running profile, which the
	// actions carry, and a choice applies to the session through them.
	model string
	// modelOpen is the model popover's state, and modelPicker what it keeps
	// between frames: the search and the effort slider's stop.
	modelOpen   bool
	modelPicker clientui.ModelPickerState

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
		{ID: "build", Title: "Build", DescriptionKey: "composer.agent.build.description"},
		{ID: "plan", Title: "Plan", DescriptionKey: "composer.agent.plan.description"},
		{ID: "general", Title: "General", DescriptionKey: "composer.agent.general.description"},
		{ID: "explore", Title: "Explore", DescriptionKey: "composer.agent.explore.description"},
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
	co.modelOpen = false
	co.modelPicker.Reset()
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

// view builds the composer into c: the draft page's project chip, the slash
// menu and attachment chips, the editor, and the action row. The draft page
// supplies the centered column and its page padding; a session keeps the
// shell's own padding.
func (co *composer) view(c *ui.Context) {
	t := c.Theme()
	projectID, projectName, draftPage := co.draftProject()
	outer := ui.Column(c)
	if !draftPage {
		outer.Padding(12, 16)
	}
	outer.Children(func() {
		// The draft's context chip needs a card of its own; a session's
		// composer is the input surface alone, as the reference layout has
		// it. The card stays off the session so the input is not framed
		// twice. No border on the card: the surface already separates it
		// from the page.
		card := ui.Column(c.Key("composer-card")).Gap(8)
		if draftPage {
			card.Padding(8).Background(t.Surface).Radius(12)
		}
		card.Children(func() {
			if draftPage && projectName != "" {
				co.projectChip(c, projectID, projectName)
			}
			if choices := co.slashChoices(); len(choices) > 0 {
				ui.Column(c.Key("slash-menu")).MaxHeight(180).Background(t.Background).Radius(8).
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
			// The input surface carries the editor and the action row
			// behind one hairline; its fill is the reference theme's
			// input token, not a hover step.
			well := ui.Column(c.Key("composer-well")).Padding(12).Gap(8).Radius(12).
				BorderWidth(1).BorderColor(t.Border).Background(clientui.InputSurface(t))
			var editor ui.Element
			well.Children(func() {
				if len(co.attachments) > 0 {
					ui.Row(c).Gap(8).Children(func() {
						for i, item := range co.attachments {
							i, item := i, item
							ui.Row(c.Key("att-"+item.Name)).Gap(4).AlignItems(ui.Center).Padding(2, 8).
								Background(t.Surface).Radius(6).Children(func() {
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
				editor = ui.TextAreaBase(c.Key("composer-input"), &co.draft).Lines(2, 6).Grow(1).
					MinHeight(52).
					Label(msg(c, "composer.inputLabel", nil)).
					Placeholder(msg(c, "composer.placeholder", nil)).
					Bind(&co.input).
					OnTextKey(co.onTextKey)
				ui.Row(c.Key("composer-actions")).Gap(8).AlignItems(ui.Center).Children(func() {
					co.actionRow(c)
				})
			})
			// Focus lives on the editor, so the well carries the state: the
			// hairline steps from 10% to 15%, while the fill stays put, as
			// the reference theme's input token does.
			if editor.Focused() {
				well.BorderColor(clientui.InputBorderFocused(t))
			}
		})
		if co.focusPending {
			co.input.Focus()
			co.focusPending = false
		}
	})
}

// draftProject reads the open draft's project through the actions.
func (co *composer) draftProject() (id, name string, ok bool) {
	if co.actions.Project == nil {
		return "", "", false
	}
	return co.actions.Project()
}

// projectChip is the draft page's project control: the chip names the
// project, and its menu switches to another project's draft or opens the
// add-project flow.
func (co *composer) projectChip(c *ui.Context, projectID, name string) {
	t := c.Theme()
	ui.Row(c.Key("composer-project-row")).AlignItems(ui.Center).Children(func() {
		ui.Themed(c, clientui.ComposerMenuTheme(t)).Background(ui.Transparent).Children(func() {
			co.projectChipButton(c, t, projectID, name)
		})
	})
}

// projectChipButton builds the chip inside the menu's theme, so the menu
// it opens highlights in the menu's hover, not the page's brand.
func (co *composer) projectChipButton(c *ui.Context, t *ui.Theme, projectID, name string) {
	chip := ui.ButtonBase(c.Key("composer-project")).Padding(4, 8).Radius(6).Gap(4).
		AlignItems(ui.Center).MinHeight(28)
	chip.Label(msg(c, "shell.project", map[string]any{"name": name}))
	chip.Tooltip(msg(c, "shell.switchProject", nil))
	switch {
	case chip.Pressed():
		chip.Background(t.SurfacePressed)
	case chip.Hovered():
		chip.Background(t.SurfaceHover)
	}
	chip.Children(func() {
		ui.Icon(c, icons.Folder).FontSize(14).TextColor(t.TextMuted)
		ui.Text(c, name).FontSize(12)
		ui.Icon(c, icons.ChevronDown).FontSize(12).TextColor(t.TextMuted)
	})
	chip.PopoverMenuButton(func(m *ui.Menu) {
		if co.actions.Projects != nil {
			for _, project := range co.actions.Projects() {
				project := project
				item := m.Item(project.Name).Icon(icons.MenuFolder())
				if project.ID == projectID {
					// A trailing check, not Radio: a radio mark reserves its
					// 16px gutter in every row, checked or not.
					item.Trailing(menuCheckMark)
				}
				if item.Chosen() && project.ID != projectID && co.actions.SelectProject != nil {
					co.actions.SelectProject(project.ID)
				}
			}
		}
		m.Separator()
		if m.Item(msg(c, "shell.addProject", nil)).Icon(icons.MenuPlus()).
			Chosen() && co.actions.AddProject != nil {
			co.actions.AddProject()
		}
	}, clientui.ComposerMenuOptions(t, false, composerProjectMenuWidth))
}

// actionRow is the composer's bottom line: attach and the agent picker on
// the left; the queue and stop controls while running; the model picker and
// the one primary action on the right.
func (co *composer) actionRow(c *ui.Context) {
	if clientui.QuietIcon(c, "attach", msg(c, "composer.attachLabel", nil),
		msg(c, "composer.attach", nil), icons.Plus).Clicked() && co.actions.Attach != nil {
		co.actions.Attach(co.acceptAttachments)
	}
	agent := co.agentDisplay()
	if agent == "" {
		agent = msg(c, "composer.default", nil)
	}
	co.pickerChip(c, "agent-picker", icons.Bot, agent,
		msg(c, "composer.agent", map[string]any{"agent": agent}),
		false, composerAgentMenuWidth, co.agentMenu, clientui.ComposerAgentMenuOptions)
	ui.Spacer(c)
	if co.running && !co.draftEmpty() {
		// The delivery choice appears only once there is something to
		// deliver, so the row never shows two equal primaries.
		if ui.Button(c.Key("queue"), msg(c, "composer.queue", nil)).
			Disabled(co.sending || !co.canSend()).Clicked() {
			co.send(clientcore.DeliveryQueue)
			co.input.Focus()
		}
	}
	if co.running {
		if clientui.QuietIcon(c, "stop", msg(c, "composer.stop", nil),
			msg(c, "composer.stopHint", nil), icons.Square).Clicked() && co.actions.Stop != nil {
			co.actions.Stop()
		}
	}
	co.modelPickerChip(c)
	primary := msg(c, "composer.send", nil)
	if co.sending {
		primary = msg(c, "composer.sending", nil)
	} else if co.running {
		primary = msg(c, "composer.steer", nil)
	}
	send := ui.PrimaryButton(c.Key("primary-send"), "").Label(primary).Tooltip(primary).
		Padding(4).Radius(12).MinHeight(28).MinWidth(28).
		Disabled(co.draftEmpty() || co.sending || !co.canSend())
	send.Children(func() {
		if co.sending {
			ui.Spinner(c)
		} else {
			ui.Icon(c, icons.ArrowUp)
		}
	})
	if send.Clicked() {
		co.send(co.enterDelivery())
		co.input.Focus()
	}
}

// pickerChip is one picker in the action row: the role's icon, the current
// value, and the framework's chevron, while the accessible name keeps the
// full role, so the chip reads "Build" but announces "Agent: Build".
func (co *composer) pickerChip(c *ui.Context, key string, icon *ui.SVG, value, label string, end bool, width float32, build func(m *ui.Menu), options func(*ui.Theme, bool, float32) ui.PopoverMenuButtonOptions) {
	t := c.Theme()
	ui.Themed(c, clientui.ComposerMenuTheme(t)).Background(ui.Transparent).Children(func() {
		chip := ui.ButtonBase(c.Key(key)).Padding(4, 8).Radius(6).Gap(4).
			AlignItems(ui.Center).MinHeight(28)
		chip.Label(label)
		switch {
		case chip.Pressed(), chip.Hovered():
			// The chip sits on the input surface: its own state steps one
			// layer up to stay visible.
			chip.Background(t.SurfacePressed)
		}
		chip.Children(func() {
			ui.Icon(c, icon).FontSize(14).TextColor(t.TextMuted)
			ui.Text(c, value).FontSize(12)
			ui.Icon(c, icons.ChevronDown).FontSize(12).TextColor(t.TextMuted)
		})
		chip.PopoverMenuButton(build, options(t, end, width))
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
		return ""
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

// currentModel is the selection the model picker shows: its own choice while
// a patch is in flight, else the session's or draft's model.
func (co *composer) currentModel() string {
	if co.model != "" {
		return co.model
	}
	if co.actions.Model != nil {
		return co.actions.Model()
	}
	return ""
}

// modelOptions is the picker's catalog.
func (co *composer) modelOptions() []clientui.ModelOption {
	if co.actions.Models == nil {
		return nil
	}
	return co.actions.Models()
}

// modelPickerChip is the model picker: the chip names the current model and
// its reasoning level, and its popover searches the catalog and adjusts the
// selected model's effort in place. A choice stays on the session, so the
// popover stays open for the slider.
func (co *composer) modelPickerChip(c *ui.Context) {
	t := c.Theme()
	menuTheme := clientui.ComposerMenuTheme(t)
	menu := ui.MenuBase(c.Key("model-picker"), &co.modelOpen)
	chip := menu.Trigger
	chip.Padding(4, 8).Radius(6).Gap(4).AlignItems(ui.Center).MinHeight(28)
	title, level := clientui.ModelDisplay(c, co.modelOptions(), co.currentModel())
	display := title
	if display == "" {
		display = msg(c, "composer.model.select", nil)
	}
	label := display
	if level != "" {
		label += " · " + level
	}
	chip.Label(msg(c, "composer.model", map[string]any{"model": label}))
	switch {
	case chip.Pressed(), chip.Hovered():
		chip.Background(t.SurfacePressed)
	}
	chip.Children(func() {
		ui.Icon(c, icons.CPU).FontSize(14).TextColor(t.TextMuted)
		text := t.Text
		if title == "" {
			text = t.TextMuted
		}
		ui.Text(c, display).FontSize(12).TextColor(text).SingleLine().MaxWidth(200)
		if level != "" {
			ui.Text(c, level).FontSize(12).TextColor(t.TextMuted).SingleLine()
		}
		ui.Icon(c, icons.ChevronDown).FontSize(12).TextColor(t.TextMuted)
	})
	panel := menu.Popup(func(panel ui.Element) {
		clientui.ModelPickerPanel(menuTheme, panel, clientui.ModelPickerWidth)
		panel.Label(msg(c, "composer.model.panel", nil))
		clientui.ModelPickerBody(c, &co.modelPicker, clientui.ModelPickerOptions{
			Models:  co.modelOptions,
			Current: co.currentModel,
			Apply: func(reference string) {
				co.model = reference
				if co.actions.ApplyModel != nil {
					co.actions.ApplyModel(reference)
				}
			},
			RowHeight: clientui.ModelPickerRowHeight,
			Row: func(model clientui.ModelOption, selected bool) bool {
				if model.Unavailable {
					clientui.ModelUnavailableRow(c, ui.Row(c), model, clientui.ModelPickerRowHeight)
					return false
				}
				item := menu.Item().KeepOpen()
				text := menuTheme.Text
				if item.Highlighted() {
					item.Background(menuTheme.Accent)
					text = menuTheme.AccentText
				}
				clientui.ModelRow(c, item, model.Title, selected, text, clientui.ModelPickerRowHeight)
				return item.Clicked()
			},
			// The fix for a picker with nothing usable lives in the provider
			// settings, so the shortcut closes the popover and opens them.
			OpenProviders: func() {
				co.modelOpen = false
				if co.actions.OpenProviders != nil {
					co.actions.OpenProviders()
				}
			},
		})
	})
	// The reference's popover opens below the chip and flips above where the
	// window has no room, which is where a session's composer sits.
	panel.AttachTo(chip, ui.AnchorBottomEnd, ui.AnchorTopEnd).Margin(4, 0, 0, 0)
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
		item := m.Item(agent.Title).Icon(icons.MenuBot())
		if agent.DescriptionKey != "" {
			item.Subtitle(msgNow(agent.DescriptionKey, nil))
		}
		if agent.ID == live {
			item.Trailing(menuCheckMark)
		}
		if item.Chosen() {
			if co.actions.ApplyAgent != nil {
				co.actions.ApplyAgent(agent.ID)
			}
		}
	}
}
