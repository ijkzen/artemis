package mobileui

import (
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/richtext"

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
	// Run, when non-nil, marks a client-local action: choosing it runs Run
	// immediately and clears the draft instead of filling a `/<ID>` token.
	Run func()
}

// SkillOption is one skill the slash panel's skills section offers. A
// prompt's `$<ID>` token names it; the model activates it through the skill
// tool, so the composer fills the draft with the token and lets the model
// do the activating.
type SkillOption struct {
	ID          string
	Title       string
	Description string
}

// AgentOption is one agent profile the agent picker offers.
type AgentOption struct {
	ID    string
	Title string
}

// ModelOption is one catalog model the model picker offers, with the
// reasoning levels the picker can select on top of it.
type ModelOption = clientui.ModelOption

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
	// ActionCommands lists client-local slash commands appended to the
	// Commands section. A server command with the same ID wins.
	ActionCommands func() []SlashCommand
	// Skills lists the workspace's skills for the panel's skills section.
	Skills func() []SkillOption
	// SkillsLoading reports whether the open workspace's skill catalog is
	// still being fetched. Nil means never.
	SkillsLoading func() bool
	// Agents lists the agent profiles.
	Agents func() []AgentOption
	// Models lists the catalog models.
	Models func() []ModelOption
	// ApplyModel applies one model selection to the session.
	ApplyModel func(reference string)
	// Model is the open session's durable model selection, or the draft's
	// picker choice before its session exists.
	Model func() string
	// ApplyAgent applies one agent profile to the session.
	ApplyAgent func(agentID string)
	// Agent is the open session's running agent profile.
	Agent func() string
	// CanSend reports whether a send has somewhere to go. Nil means yes.
	CanSend func() bool
	// OpenAttachment opens one attachment's viewer: a picture in the
	// fullscreen lightbox, a text-like file in the preview dialog. Nil
	// leaves the chips still.
	OpenAttachment func(att AttachedFile, chipIndex int)
	// Queue is the queue panel's data and effects. Items nil hides the
	// panel.
	Queue QueuePanel
	// Activity wires the activity capsule's rows to the shell's effects.
	Activity clientui.ActivityActions
}

// AttachedFile is one file the composer attaches: the name its chip shows,
// the server-side reference a real session send carries, the local path
// a draft holds until its first prompt creates the session, and the MIME
// the viewer opens by — the server's classification once uploaded, the
// name's implication before that.
type AttachedFile struct {
	Name string
	Ref  clientcore.AttachmentRef
	Path string
	Mime string
}

// mobileSlashMaxHeight caps the floating command panel's list: the phone's
// tighter room keeps the reference's desktop 224 out of the keyboard's way.
const mobileSlashMaxHeight float32 = 180

// mobileComposer is the prompt composer: send, steer while running, queue,
// stop, and the pickers. The draft and the attachments are memory-only:
// nothing about them is ever persisted, and a session change drops them.
type mobileComposer struct {
	actions ComposerActions

	// doc is the draft the editor edits: its tokens are the mention
	// badges, its plain text is the prompt every non-display path reads
	// through prompt.
	doc         *richtext.Document
	attachments []AttachedFile

	// commaSeen is the draft the ideographic-comma rewrite last saw.
	commaSeen string

	// running marks a live execution: the primary button steers, and Stop
	// shows.
	running bool
	// sending marks a send in flight; the buttons hold still until the
	// overlay reconciles.
	sending bool

	// model is the model picker's own choice: empty shows the resolved
	// default, which the actions carry.
	model string
	// modelOpen is the model sheet's state, and modelPicker what its search,
	// browsed provider, and effort slider keep between frames.
	// modelOpenSeen tracks the sheet's open transition, which seeds the
	// browsed provider on the selection's provider.
	modelOpen     bool
	modelOpenSeen bool
	modelPicker   clientui.ModelPickerState

	// error is the last send failure, shown above the input until the next
	// send clears it.
	error string
	// notice is a one-shot queue-panel failure, shown above the input one
	// frame.
	notice string

	// queueEdit is an edit in progress on a queued item, and queueEditor
	// this client's lock identity.
	queueEdit   queueEditState
	queueEditor string

	// input is the draft's bound focus handle.
	input ui.Handle
	// focusPending asks the next view build to focus the input, so opening
	// or restoring a draft readies the keyboard without stealing focus on
	// every rebuild.
	focusPending bool

	// slashDismissed keeps the panel closed after a tap outside, until the
	// draft changes: the dismissal sticks to the trigger word it was made
	// against, and slashSeen is that draft.
	slashDismissed bool
	slashSeen      string
	// slashWidth is the composer column's laid-out width, which the
	// floating panel spans.
	slashWidth float32

	// todos and activity drive the shared status capsules above the input;
	// the popovers share one open identity, and the pending maps hold rows
	// whose stop request is in flight.
	todos                    []clientcore.TodoItem
	todoOpen                 bool
	todoReveal               bool
	todoSuppressed           bool
	activity                 clientcore.SessionActivity
	activityOpen             bool
	activityPendingJobs      map[string]bool
	activityPendingSubagents map[string]bool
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
	return &mobileComposer{
		doc: richtext.NewDocument(richtext.NewText("")),
	}
}

// Reset drops the memory-only state: a session change never carries a
// draft, attachments, or picker choices over.
func (co *mobileComposer) Reset() {
	co.doc = richtext.NewDocument(richtext.NewText(""))
	co.attachments = nil
	co.sending = false
	co.model = ""
	co.modelOpen = false
	co.modelOpenSeen = false
	co.modelPicker.Reset()
	co.error = ""
	co.notice = ""
	co.queueEdit = queueEditState{}
	co.focusPending = false
	co.commaSeen = ""
	co.slashDismissed = false
	co.slashSeen = ""
	co.todos = nil
	co.todoOpen = false
	co.todoReveal = false
	co.todoSuppressed = false
	co.activity = clientcore.SessionActivity{}
	co.activityOpen = false
	co.activityPendingJobs = nil
	co.activityPendingSubagents = nil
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
	return strings.TrimSpace(co.prompt()) == "" && len(co.attachments) == 0
}

// prompt is the draft's canonical text: each token's sigil back in place
// of its badge, the words as typed — the string the server admits.
func (co *mobileComposer) prompt() string {
	return clientui.CanonicalPrompt(co.doc.Text())
}

// setPrompt replaces the draft with a canonical prompt: the tokens it
// names become their badges and the caret rests at the text's end.
func (co *mobileComposer) setPrompt(text string) {
	co.doc.SetText(clientui.PromptDocument(text))
	n := co.doc.Text().Len()
	co.doc.SetSelection(n, n)
}

// setPlainText replaces the draft with plain text, as the ideographic
// comma rewrite does: no token parsing, the caret at the end.
func (co *mobileComposer) setPlainText(text string) {
	co.doc.SetText(richtext.NewText(text))
	n := co.doc.Text().Len()
	co.doc.SetSelection(n, n)
}

// acceptAttachments lands the picked files as chips. It runs on the UI
// thread, whenever the picker's work is delivered.
func (co *mobileComposer) acceptAttachments(files []AttachedFile) {
	// An injected picker's files carry no classification: the name implies
	// it, and an upload overwrites it with the server's.
	for i := range files {
		if files[i].Mime == "" {
			files[i].Mime = clientui.InferAttachmentMime(files[i].Name)
		}
	}
	co.attachments = append(co.attachments, files...)
}

// send admits the draft with the delivery kind and clears it. The
// attachments travel with it and leave the chip row. While an edit on a
// queued item is in progress, every delivery is the edit instead.
func (co *mobileComposer) send(delivery clientcore.InboxDelivery) bool {
	if co.queueEdit.item != "" {
		if co.draftEmpty() || !co.canSend() {
			return false
		}
		co.submitQueueEdit()
		return true
	}
	if co.draftEmpty() || !co.canSend() || co.actions.Send == nil {
		return false
	}
	text := strings.TrimSpace(co.prompt())
	files := append([]AttachedFile(nil), co.attachments...)
	co.actions.Send(text, delivery, files)
	co.doc.SetText(richtext.NewText(""))
	co.attachments = nil
	co.sending = true
	co.error = ""
	return true
}

// slashActive reports whether the panel is up: the draft names a bare
// command word and a tap outside has not dismissed this word. A draft
// change reopens a panel a tap closed.
func (co *mobileComposer) slashActive() bool {
	prompt := co.prompt()
	if !strings.HasPrefix(prompt, "/") {
		return false
	}
	if prompt != co.slashSeen {
		co.slashSeen = prompt
		co.slashDismissed = false
	}
	return !co.slashDismissed && !strings.ContainsAny(strings.TrimPrefix(prompt, "/"), " \n")
}

// slashEntries is the panel's rows, grouped as the reference's: the
// workspace's commands, then its skills, then the agent profiles, each
// section's best matches first.
func (co *mobileComposer) slashEntries() []clientui.SlashEntry {
	if !co.slashActive() {
		return nil
	}
	prefix := strings.ToLower(strings.TrimPrefix(co.prompt(), "/"))
	var all []clientui.SlashEntry
	seen := map[string]bool{}
	if co.actions.Commands != nil {
		for _, command := range co.actions.Commands() {
			seen[strings.ToLower(command.ID)] = true
			all = append(all, clientui.SlashEntry{
				Kind: clientui.SlashKindCommand, ID: command.ID,
				// A command row shows the token the choice fills the draft
				// with, as the reference's `/value` rows do.
				Title:  "/" + command.ID,
				Detail: clientui.BuiltinSlashCommandDetail(command.ID, command.Description),
				Score:  clientui.SlashMatch(prefix, command.ID, command.Title, command.Description),
			})
		}
	}
	if co.actions.ActionCommands != nil {
		for _, action := range co.actions.ActionCommands() {
			if action.Run == nil || seen[strings.ToLower(action.ID)] {
				continue
			}
			all = append(all, clientui.SlashEntry{
				Kind: clientui.SlashKindCommand, ID: action.ID,
				Title: "/" + action.ID, Detail: action.Description, Run: action.Run,
				Score: clientui.SlashMatch(prefix, action.ID, action.Title, action.Description),
			})
		}
	}
	if co.actions.Skills != nil {
		for _, skill := range co.actions.Skills() {
			all = append(all, clientui.SlashEntry{
				Kind: clientui.SlashKindSkill, ID: skill.ID,
				// A skill row shows the `$<ID>` token the choice fills the
				// draft with, as the reference's skill rows do.
				Title: "$" + skill.ID, Detail: skill.Description,
				Score: clientui.SlashMatch(prefix, skill.ID, skill.Title, skill.Description),
			})
		}
	}
	if co.actions.Agents != nil {
		for _, agent := range co.actions.Agents() {
			all = append(all, clientui.SlashEntry{
				Kind: clientui.SlashKindAgent, ID: agent.ID, Title: agent.Title,
				Score: clientui.SlashMatch(prefix, agent.ID, agent.Title, ""),
			})
		}
	}
	return clientui.SlashEntries(all)
}

// chooseSlash takes the tapped row: a command or a skill fills the draft
// with the token its row showed, an agent applies to the session and
// closes the panel.
func (co *mobileComposer) chooseSlash(entry clientui.SlashEntry) {
	switch entry.Kind {
	case clientui.SlashKindAgent:
		co.doc.SetText(richtext.NewText(""))
		if co.actions.ApplyAgent != nil {
			co.actions.ApplyAgent(entry.ID)
		}
	case clientui.SlashKindSkill:
		co.insertToken(clientui.PromptSkillToken, entry.ID)
	default:
		if entry.Run != nil {
			co.doc.SetText(richtext.NewText(""))
			entry.Run()
			break
		}
		co.insertToken(clientui.PromptCommandToken, entry.ID)
	}
	co.input.Focus()
}

// insertToken fills the draft — the trigger word the panel showed for —
// with the token: its glyph, its tagged label, and the space its
// arguments follow, as the reference's insertion does.
func (co *mobileComposer) insertToken(kind clientui.PromptTokenKind, id string) {
	// The length reads before the edit: the document's lock is not
	// re-entrant, and the edit holds it.
	n := co.doc.Text().Len()
	co.doc.Edit(func(e *richtext.Edit) {
		e.Replace(0, n, clientui.PromptTokenDoc(kind, id))
		caret := clientui.PromptTokenRunes(kind, id)
		e.Select(caret, caret)
	})
}

// slashOverlay floats the command panel above the composer, as the
// reference's portal layer does: the panel spans the composer's width, one
// 4px gap over its top edge, and covers the conversation instead of
// displacing it. A tap elsewhere closes it for this trigger word.
func (co *mobileComposer) slashOverlay(c *ui.Context, column ui.Element) {
	t := c.Theme()
	ui.Overlay(c, func() {
		panel := ui.Column(c.Key("slash-panel")).Width(co.slashWidth)
		clientui.ComposerPanelSurface(t, panel, 16)
		clientui.AnimateMenuAbovePanel(panel)
		panel.Children(func() {
			entries := co.slashEntries()
			sections := []clientui.SlashSection{
				{
					Kind:      clientui.SlashKindCommand,
					Title:     msgNow("composer.slash.section.commands", nil),
					Entries:   slashOfKind(entries, clientui.SlashKindCommand),
					EmptyText: msgNow("composer.slash.empty", nil),
				},
				{
					Kind:      clientui.SlashKindSkill,
					Title:     msgNow("composer.slash.section.skills", nil),
					Entries:   slashOfKind(entries, clientui.SlashKindSkill),
					Loading:   co.actions.SkillsLoading != nil && co.actions.SkillsLoading(),
					EmptyText: msgNow("composer.slash.emptySkills", nil),
				},
				{
					Kind:      clientui.SlashKindAgent,
					Title:     msgNow("composer.slash.section.agents", nil),
					Entries:   slashOfKind(entries, clientui.SlashKindAgent),
					EmptyText: msgNow("composer.slash.emptyAgents", nil),
				},
			}
			clientui.SlashPanelBody(c, sections, 0, mobileSlashMaxHeight, false, co.chooseSlash)
			if strings.TrimPrefix(co.prompt(), "/") == "" {
				clientui.SlashHintRow(c, msg(c, "composer.slash.hint", nil))
			}
		})
		panel.AttachTo(column, ui.AnchorTopStart, ui.AnchorBottomStart).Margin(0, 0, 4, 0)
		if panel.PressedOutside() {
			co.slashDismissed = true
		}
	})
}

// slashOfKind is one section's rows.
func slashOfKind(entries []clientui.SlashEntry, kind clientui.SlashKind) []clientui.SlashEntry {
	var out []clientui.SlashEntry
	for _, entry := range entries {
		if entry.Kind == kind {
			out = append(out, entry)
		}
	}
	return out
}

// view builds the composer into c, with the pending badge above it.
func (m *Mobile) composerView(c *ui.Context) {
	if _, proj, ok := m.activeSession(); ok {
		m.composer.running = proj.Execution != nil &&
			string(proj.Execution.Status) == "running"
		m.composer.todos = proj.Todos
		m.composer.activity = proj.Activity
	} else {
		m.composer.running = false
		m.composer.todos = nil
		m.composer.activity = clientcore.SessionActivity{}
	}
	m.composer.pruneActivityPending()
	// Both status capsules hide under the failure banner, the reference's
	// !visibleError gate.
	m.composer.todoSuppressed = m.failureBannerVisible()
	// The reference turns an ideographic comma typed into an empty draft
	// into the slash trigger, so an IME's 、 opens the command menu.
	if prompt := m.composer.prompt(); m.composer.commaSeen == "" && strings.HasPrefix(prompt, "、") {
		m.composer.setPlainText("/" + prompt[len("、"):])
	}
	m.composer.commaSeen = m.composer.prompt()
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
	// An edit whose item left the queue becomes an ordinary draft.
	if co.queueEdit.item != "" && co.queueEdit.lockWait == "" &&
		co.actions.Queue.EditHeld != nil && !co.actions.Queue.EditHeld(co.queueEdit.item) {
		co.queueEditInvalidated()
	}
	var queueEntries []QueueEntry
	if co.actions.Queue.Items != nil {
		queueEntries = co.actions.Queue.Items()
	}
	column := ui.Column(c).Padding(8, 12).Gap(8).BorderWidth(1, 0, 0, 0).BorderColor(t.Border)
	var todoCapsule, activityCapsule ui.Element
	todoShown := !co.todoSuppressed && len(co.todos) > 0
	activityShown := !co.todoSuppressed && clientui.DeriveActivity(co.activity).HasVisibleActivity
	if !todoShown {
		co.todoOpen = false
	}
	if !activityShown {
		co.activityOpen = false
	}
	column.Children(func() {
		if todoShown || activityShown {
			clientui.ComposerStatusRow(c, func() {
				if todoShown {
					todoCapsule, _ = clientui.TodoCapsule(c, clientui.TodoCapsuleOptions{
						Todos: co.todos, Open: co.todoOpen,
						OnToggle: func() {
							co.todoOpen = !co.todoOpen
							if co.todoOpen {
								co.activityOpen = false
								co.todoReveal = true
							}
						},
					})
				}
				if activityShown {
					activityCapsule, _ = clientui.ActivityCapsule(c, clientui.ActivityCapsuleOptions{
						Activity: co.activity, Open: co.activityOpen,
						OnToggle: func() {
							co.activityOpen = !co.activityOpen
							if co.activityOpen {
								co.todoOpen = false
							}
						},
					})
				}
			})
		}
		if co.notice != "" {
			ui.Text(c, msg(c, co.notice, nil)).TextColor(t.Danger).FontSize(12)
			co.notice = ""
		}
		if co.error != "" {
			ui.Text(c, co.error).TextColor(t.Danger).FontSize(12)
		}
		// The queue sheet rides above the input, as the desktop panel does.
		if len(queueEntries) > 0 {
			co.queuePanelView(c)
		}
		// The attachment chips, under the editing notice a queue edit shows.
		// A chip an attachment viewer covers is a button — a tap opens it,
		// and the row carries the reference's 48-high touch target
		// (ConversationComposer.tsx:2423); one no viewer covers stays still.
		if co.queueEdit.item != "" {
			co.queueEditBar(c)
		}
		if len(co.attachments) > 0 {
			ui.Row(c).Gap(8).Children(func() {
				for i, item := range co.attachments {
					i, item := i, item
					kind := clientui.AttachmentViewOf(item.Name, item.Mime)
					openable := co.actions.OpenAttachment != nil &&
						kind != clientui.AttachmentViewNone
					// The remove badge is the row's sibling, not its child:
					// a button inside a button is invisible to the access
					// tree and takes no click, so a plain holder carries
					// both.
					holder := ui.Box(c.Key("att-" + item.Name))
					holder.Children(func() {
						var row ui.Element
						if openable {
							// An openable chip's accessible name is its
							// open action, never the remove label.
							openLabel := msg(c, "attachment.openText", nil)
							if kind == clientui.AttachmentViewImage {
								openLabel = msg(c, "attachment.openImage", nil)
							}
							row = ui.ButtonBase(c.Key("chip-att-"+item.Name)).Label(openLabel).Gap(4).
								AlignItems(ui.Center).MinHeight(48).Padding(4, 12).
								Background(t.Surface).Radius(6).BorderWidth(1).BorderColor(t.Border)
							if row.Pressed() {
								row.Background(t.SurfacePressed)
							}
						} else {
							row = ui.Row(c.Key("chip-att-"+item.Name)).Gap(4).AlignItems(ui.Center).
								MinHeight(44).Padding(4, 12).
								Background(t.Surface).Radius(6).BorderWidth(1).BorderColor(t.Border)
							row.Label(item.Name)
						}
						row.Children(func() {
							ui.Icon(c, icons.Paperclip).FontSize(12)
							ui.Text(c, item.Name).FontSize(12).SingleLine()
						})
						if openable && row.Clicked() {
							co.actions.OpenAttachment(item, i)
						}
						// The badge rides the chip's outer top-right corner,
						// 2 DIP in, as the desktop's does.
						if ui.Button(c, "").Label("Remove "+item.Name).
							Absolute().Top(2).Right(2).ZIndex(2).Size(14, 14).
							Padding(0).Radius(7).Background(t.Accent).Children(func() {
							ui.Icon(c, icons.Close).FontSize(10).TextColor(t.AccentText)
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
		width, _ := c.Size()
		if c.Preferences().TextScale > 1.25 || width < 360 {
			// A large text scale or a narrow phone wraps the row rather than
			// clipping the model chip's name off the right edge.
			pickers.Wrap()
		}
		pickers.Children(func() {
			agent := co.agentDisplay()
			if agent == "" {
				// No live profile and no action to read one from: the picker
				// still names a profile, the list's first, as the
				// reference's resolver does.
				if co.actions.Agents != nil {
					if options := co.actions.Agents(); len(options) > 0 {
						agent = options[0].Title
					}
				}
			}
			ui.MenuButton(c.Key("agent-picker"),
				msg(c, "composer.agent", map[string]any{"agent": agent}), co.agentMenu).
				MinHeight(44)
			co.modelPickerButton(c)
		})
		// The input and the primary action. The primary is send while there
		// is something to send — a queue message while an execution runs —
		// and stop while a run holds the empty draft.
		ui.Row(c.Key("composer-actions")).Gap(8).AlignItems(ui.End).Children(func() {
			if co.actions.Attach != nil {
				attach := ui.Button(c.Key("attach"), "").Label(msg(c, "composer.attachLabel", nil)).Height(44).Width(44)
				clientui.Tooltip(c, attach, msg(c, "composer.attach", nil))
				if attach.Children(func() {
					ui.Icon(c, icons.Paperclip)
				}).Clicked() {
					co.actions.Attach(co.acceptAttachments)
				}
			}
			richtext.EditorBase(c, co.doc, richtext.EditorOptions{
				Label:       msg(c, "composer.inputLabel", nil),
				Placeholder: co.placeholder(c),
				Font:        ui.Font{Size: 14, LineHeight: 1.5},
				NoMarkdown:  true,
				TagStyle: func(tag string, s *ui.Span) {
					if kind, _, ok := clientui.PromptTokenOfTag(tag); ok {
						s.Color = clientui.PromptTokenColor(kind, c.Theme())
						s.Weight = clientui.PromptTokenWeight
					}
				},
			}).Grow(1).MinHeight(40).MaxHeight(120).
				Bind(&co.input)
			if co.running && co.draftEmpty() {
				stop := ui.Button(c.Key("primary-stop"), "").Label(msg(c, "composer.stop", nil)).Height(44).Width(44)
				clientui.Tooltip(c, stop, msg(c, "composer.stopHint", nil))
				stop.Children(func() {
					ui.Icon(c, icons.Square).FontSize(14)
				})
				if stop.Clicked() && co.actions.Stop != nil {
					co.actions.Stop()
				}
				return
			}
			primary := msg(c, "composer.send", nil)
			if co.running {
				// The run keeps going: the send becomes a queue message.
				primary = msg(c, "composer.queueMessage", nil)
			}
			if ui.PrimaryButton(c.Key("primary-send"), primary).
				Disabled(co.sending || !co.canSend() || (!co.running && co.draftEmpty())).Clicked() {
				co.send(clientcore.DeliveryQueue)
				co.input.Focus()
			}
		})
		if co.focusPending {
			co.input.Focus()
			co.focusPending = false
		}
	})
	// The command panel floats above the composer, as the reference's
	// portal layer does: it covers the conversation instead of squeezing
	// the layout. Its width spans the composer column, so it reads the
	// column's laid-out bounds.
	if co.slashActive() {
		co.slashWidth = column.Bounds().W
		co.slashOverlay(c, column)
	}
	if todoShown && co.todoOpen {
		co.todoPopoverOverlay(c, todoCapsule)
	}
	if activityShown && co.activityOpen {
		co.activityPopoverOverlay(c, activityCapsule)
	}
	co.modelPickerSheet(c)
}

// placeholder is the editor's hint on a compact surface: a running
// execution asks for queued follow-ups, and the short form otherwise.
func (co *mobileComposer) placeholder(c *ui.Context) string {
	if co.running {
		return msg(c, "composer.placeholder.queueing", nil)
	}
	return msg(c, "composer.placeholder.short", nil)
}

// agentDisplay is the agent picker's label: the open session's running
// profile, or the session-less state.
func (co *mobileComposer) agentDisplay() string {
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
func (co *mobileComposer) liveAgent() string {
	if co.actions.Agent == nil {
		return ""
	}
	return co.actions.Agent()
}

// currentModel is the selection the model picker shows: its own choice while
// a patch is in flight, else the session's or draft's model.
func (co *mobileComposer) currentModel() string {
	if co.model != "" {
		return co.model
	}
	if co.actions.Model != nil {
		return co.actions.Model()
	}
	return ""
}

// modelOptions is the model picker's catalog.
func (co *mobileComposer) modelOptions() []clientui.ModelOption {
	if co.actions.Models == nil {
		return nil
	}
	return co.actions.Models()
}

// modelPickerButton is the composer's model chip: it names the current model
// and level, and opens the model sheet.
func (co *mobileComposer) modelPickerButton(c *ui.Context) {
	t := c.Theme()
	chip := ui.ButtonBase(c.Key("model-picker")).Padding(4, 8).Radius(6).Gap(4).
		AlignItems(ui.Center).MinHeight(44)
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
	case chip.Pressed():
		chip.Background(t.SurfacePressed)
	case chip.Hovered():
		chip.Background(t.SurfaceHover)
	}
	chip.Children(func() {
		ui.Icon(c, icons.CPU).FontSize(14).TextColor(t.TextMuted)
		text := t.Text
		if title == "" {
			text = t.TextMuted
		}
		ui.Text(c, display).FontSize(13).TextColor(text).SingleLine().MaxWidth(160)
		if level != "" {
			ui.Text(c, level).FontSize(13).TextColor(t.TextMuted).SingleLine()
		}
		ui.Icon(c, icons.ChevronDown).FontSize(12).TextColor(t.TextMuted)
	})
	if chip.Clicked() {
		co.modelOpen = true
	}
}

// modelPickerSheet is the model picker on touch: the same search, model list
// and effort slider as the desktop's popover, in a sheet. Picking a model
// stays open for the slider; the close button, the backdrop and Escape close
// it.
func (co *mobileComposer) modelPickerSheet(c *ui.Context) {
	if !co.modelOpen {
		return
	}
	// Each open starts on the selection's provider, as the reference's menu
	// opens on the selected group; the user's browse lasts the open.
	if !co.modelOpenSeen {
		co.modelOpenSeen = true
		co.modelPicker.SeedProvider(clientui.ProviderIDOf(co.modelOptions(), co.currentModel()))
	}
	t := c.Theme()
	ui.Overlay(c, func() {
		back := ui.Box(c.Key("model-backdrop")).Absolute().Left(0).Top(0).Right(0).Bottom(0).
			Background(ui.RGBA(0, 0, 0, 0.4)).Modal().Transition(clientui.BackdropTransition())
		if back.Clicked() {
			co.modelOpen = false
		}
		panel := ui.Column(c.Key("model-sheet")).FillWidth().MaxWidth(360).MaxHeight(560).
			Padding(12, 16).Gap(8).Background(t.Background).Radius(10).
			Role(ui.RoleDialog).Label(msg(c, "composer.model.panel", nil)).
			Transition(clientui.DialogTransition())
		// Clicks in the sheet stay in it; only the backdrop closes.
		panel.Clicked()
		panel.Children(func() {
			ui.Row(c.Key("model-sheet-header")).AlignItems(ui.Center).Children(func() {
				ui.Text(c, msg(c, "composer.model.heading", nil)).Bold()
				ui.Spacer(c)
				if ui.Button(c, "").Label(msg(c, "mobile.model.close", nil)).Height(44).Width(44).Children(func() {
					ui.Icon(c, icons.Close)
				}).Clicked() {
					co.modelOpen = false
				}
			})
			clientui.ModelPickerBody(c, &co.modelPicker, clientui.ModelPickerOptions{
				Models:  co.modelOptions,
				Current: co.currentModel,
				Apply: func(reference string) {
					co.model = reference
					if co.actions.ApplyModel != nil {
						co.actions.ApplyModel(reference)
					}
				},
				RowHeight: clientui.ModelPickerTouchRowHeight,
				// The slider's drag target is a touch target here.
				SliderHeight: clientui.ModelPickerTouchRowHeight,
				Row: func(model clientui.ModelOption, selected bool) bool {
					if model.Unavailable {
						clientui.ModelUnavailableRow(c, ui.Row(c), model,
							clientui.ModelPickerTouchRowHeight)
						return false
					}
					row := ui.ButtonBase(c).Padding(0, 8).Radius(6).Gap(8).
						AlignItems(ui.Center).MinHeight(clientui.ModelPickerTouchRowHeight)
					text := t.Text
					switch {
					case row.Pressed():
						row.Background(t.SurfacePressed)
					case row.Hovered():
						row.Background(t.SurfaceHover)
					}
					clientui.ModelRow(c, row, model.Title, selected, text,
						clientui.ModelPickerTouchRowHeight)
					return row.Clicked()
				},
			})
		})
		panel.AttachTo(back, ui.AnchorCenter, ui.AnchorCenter)
	})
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

// todoPopoverOverlay floats the shared todo detail panel above the capsule.
func (co *mobileComposer) todoPopoverOverlay(c *ui.Context, capsule ui.Element) {
	clientui.TodoPopoverOverlay(c, capsule, clientui.TodoPopoverOptions{
		Todos: co.todos, RevealActive: co.todoReveal,
		OnDismiss: func() { co.todoOpen = false },
	})
	co.todoReveal = false
}
