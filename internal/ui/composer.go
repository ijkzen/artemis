package ui

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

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
	// The command panel matches the reference's: a 224-high list on a
	// 16-corner menu surface.
	slashPanelMaxHeight = 224
	slashPanelRadius    = 16
	// The toolbar's narrow steps: below the first width the model chip
	// shows its icon only, below the second the agent chip does too.
	composerCompactModel = 480
	composerCompactAgent = 360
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
	// ActionCommands lists client-local slash commands appended to the
	// Commands section. A server command with the same ID wins.
	ActionCommands func() []SlashCommand
	// Agents lists the agent profiles.
	Agents func() []AgentOption
	// Models lists the catalog models.
	Models func() []ModelOption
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
	// History lists the open workspace's recorded prompts, oldest first.
	// Nil keeps the recall keys on caret movement.
	History func() []string
	// CommandsLoading reports whether the open workspace's command catalog
	// is still being fetched, so the panel shows its loading row. Nil
	// means never.
	CommandsLoading func() bool
	// Skills lists the workspace's skills for the panel's skills section.
	Skills func() []SkillOption
	// SkillsLoading reports whether the open workspace's skill catalog is
	// still being fetched, as CommandsLoading does for commands. Nil means
	// never.
	SkillsLoading func() bool
	// Paste handles one paste into the editor: clipboard files and images
	// become attachments, long text becomes a Pasted text one, and short
	// text inserts. It returns whether the paste was consumed.
	Paste func(text string) bool
	// PasteText reads the clipboard's plain text for the paste seam: the
	// rich editor's paste command carries no text of its own. Nil leaves
	// the seam empty.
	PasteText func() string
	// OpenAttachment opens one attachment's viewer: a picture in the
	// fullscreen lightbox, a text-like file in the side pane's attachment
	// preview. Nil leaves the chips still.
	OpenAttachment func(att AttachedFile, chipIndex int)
	// ContextUsage reads the open session's context usage. Nil hides the
	// context ring.
	ContextUsage func() clientui.ContextUsageInfo
	// ProviderTitle names one provider for the picker's provider menu. Nil
	// shows the raw provider ID.
	ProviderTitle func(id string) string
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
	// Queue is the queue panel's data and effects. Items nil hides the
	// panel.
	Queue QueuePanel
	// Activity wires the activity capsule's rows to the shell's effects.
	Activity clientui.ActivityActions
}

// AttachedFile is one file the composer attaches: the name its chip shows,
// the server-side reference a real session send carries, the local path a
// draft holds until its first prompt creates the session, the MIME the
// viewer opens by — the server's classification once uploaded, the name's
// implication before that — and the decoded thumbnail an image chip shows.
type AttachedFile struct {
	Name  string
	Ref   clientcore.AttachmentRef
	Path  string
	Mime  string
	Thumb *ui.Bitmap
}

// composerAttachmentLimit is how many attachments one draft carries, as
// the reference allows.
const composerAttachmentLimit = 10

// composer is the prompt composer: send, steer while running, queue, stop,
// attachments, slash commands, and the agent and model pickers. The draft's
// text and model pick persist per workspace in the shell's composer store;
// the attachments and the rest of the state are memory-only, and a workspace
// change drops them.
type composer struct {
	actions ComposerActions

	// doc is the draft the editor edits: its tokens are the mention
	// badges, its plain text is the prompt every non-display path reads
	// through prompt.
	doc         *richtext.Document
	attachments []AttachedFile

	// notice is a one-shot toast the next build shows, as the attachment
	// limit's rejection: a toast can only be added while the view builds.
	notice string

	// running marks a live execution: the primary button queues the draft
	// as a message, and an empty draft's primary is stop.
	running bool
	// sending marks a send in flight; the buttons hold still until the
	// overlay reconciles.
	sending bool

	// history marks a session that already carries messages: the
	// placeholder asks for follow-up changes, a fresh one introduces the
	// composer.
	history bool

	// model is the model picker's own choice: empty shows the session's
	// model, which the actions carry. The agent is not a picker-owned field
	// either: the picker shows the session's running profile, which the
	// actions carry, and a choice applies to the session through them.
	model string
	// modelOpen is the model popover's state, and modelPicker what it keeps
	// between frames: the search, the browsed provider, and the effort
	// slider's stop. modelOpenSeen tracks the picker's open transition,
	// which seeds the browsed provider on the selection's provider.
	modelOpen   bool
	modelPicker clientui.ModelPickerState
	// modelOpenSeen marks the open the seed ran for.
	modelOpenSeen bool

	// contextOpen is the context card's popover, and compactModel and
	// compactAgent the toolbar's narrow steps.
	contextOpen  bool
	compactModel bool
	compactAgent bool

	// input is the draft's bound focus handle: choosing a slash command
	// hands the keyboard back to the input.
	input ui.Handle
	// focusPending asks the next view build to focus the input, so opening
	// or restoring a draft readies the keyboard without stealing focus on
	// every rebuild.
	focusPending bool

	// slashDismissed keeps the command panel closed after Esc, until the
	// draft changes: the dismissal sticks to the trigger word it was made
	// against, as the reference does.
	slashDismissed bool
	// slashDoc and slashVersion are the document and text version the
	// panel's state was last synced against, and slashIndex the panel row
	// the keys highlight. slashReset marks a draft change. slashReveal
	// scrolls the highlight into view once, on the change that moved it.
	slashDoc     *richtext.Document
	slashVersion uint64
	slashIndex   int
	slashReset   bool
	slashReveal  bool
	// slashWidth is the composer card's laid-out width, which the floating
	// panel spans.
	slashWidth float32

	// histIndex walks the workspace's recorded prompts while the editor is
	// empty or already browsing: Up pulls an older one in, Down returns.
	// histSeen marks the text the walk put in the editor, so a draft change
	// by any other means ends the walk.
	histIndex int
	histSeen  string
	// commaSeen is the draft the ideographic-comma rewrite last saw.
	commaSeen string

	// queueEdit is an edit in progress on a queued item: the item's text
	// sits in the draft, the displaced one waits in the stash, and the row
	// shows its placeholder. queueEditor is the editor identity this
	// client's locks carry, and queueList the sheet's reorderable rows.
	queueEdit   queueEditState
	queueEditor string
	queueList   ui.ListState

	// todos is the open session's todo list the capsule summarizes, and
	// todoOpen its popover's state. todoReveal scrolls the active row into
	// view once on open, and todoSuppressed holds the failure banner's
	// gate, both as the reference's status row does.
	todos          []clientcore.TodoItem
	todoOpen       bool
	todoReveal     bool
	todoSuppressed bool

	// activity is the open session's activity batch the capsule summarizes,
	// activityOpen its popover's state, and the two pending maps hold rows
	// whose stop request is in flight until the projection settles them.
	activity                 clientcore.SessionActivity
	activityOpen             bool
	activityPendingJobs      map[string]bool
	activityPendingSubagents map[string]bool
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
	return &composer{
		histIndex: -1,
		doc:       richtext.NewDocument(richtext.NewText("")),
	}
}

// Reset drops the state a workspace change does not carry over: the
// attachments, the pickers, and the recall walk. The draft text and model
// pick travel with the workspace instead.
func (co *composer) Reset() {
	co.doc = richtext.NewDocument(richtext.NewText(""))
	co.attachments = nil
	co.sending = false
	co.model = ""
	co.modelOpen = false
	co.modelOpenSeen = false
	co.modelPicker.Reset()
	co.contextOpen = false
	co.compactModel = false
	co.compactAgent = false
	co.focusPending = false
	co.history = false
	co.slashDismissed = false
	co.slashDoc = nil
	co.slashVersion = 0
	co.histIndex = -1
	co.histSeen = ""
	co.commaSeen = ""
	co.notice = ""
	co.todos = nil
	co.todoOpen = false
	co.todoReveal = false
	co.todoSuppressed = false
	co.activity = clientcore.SessionActivity{}
	co.activityOpen = false
	co.activityPendingJobs = nil
	co.activityPendingSubagents = nil
}

// prompt is the draft's canonical text: each token's sigil back in place
// of its badge, the words as typed — the string the server admits, the
// store saves, and the recall walk compares.
func (co *composer) prompt() string {
	return clientui.CanonicalPrompt(co.doc.Text())
}

// setPrompt replaces the draft with a canonical prompt, as a recall, a
// queue edit, a restore and a send's failure path do: the tokens it names
// become their badges and the caret rests at the text's end, ready to be
// extended.
func (co *composer) setPrompt(text string) {
	co.doc.SetText(clientui.PromptDocument(text))
	n := co.doc.Text().Len()
	co.doc.SetSelection(n, n)
}

// setPlainText replaces the draft with plain text, as the ideographic
// comma rewrite does: no token parsing, the caret at the end.
func (co *composer) setPlainText(text string) {
	co.doc.SetText(richtext.NewText(text))
	n := co.doc.Text().Len()
	co.doc.SetSelection(n, n)
}

// DraftDocument is the draft's serialized structure for the store's exact
// restore: the tokens it carries, not just the canonical text names. An
// empty draft serializes to nothing worth storing.
func (co *composer) DraftDocument() json.RawMessage {
	text := co.doc.Text()
	if text.Len() == 0 {
		return nil
	}
	data, err := text.MarshalJSON()
	if err != nil {
		return nil
	}
	return data
}

// RestoreDraft puts a saved draft back: its document when it carries one —
// the exact structure it left with, its draw closures re-bound — its
// canonical text parsed otherwise, and the caret at the end either way.
func (co *composer) RestoreDraft(text string, document json.RawMessage) {
	if len(document) > 0 {
		var restored richtext.Text
		if err := json.Unmarshal(document, &restored); err == nil {
			co.doc.SetText(clientui.ReattachPromptTokens(restored))
			n := co.doc.Text().Len()
			co.doc.SetSelection(n, n)
			return
		}
	}
	co.setPrompt(text)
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
	return strings.TrimSpace(co.prompt()) == "" && len(co.attachments) == 0
}

// acceptAttachments lands the picked files as chips, within the
// attachment limit. It runs on the UI thread, whenever the picker's uploads
// finish — a chip is a real attachment reference by the time it shows. An
// injected picker's files carry no classification: the name implies it,
// and an upload overwrites it with the server's.
func (co *composer) acceptAttachments(files []AttachedFile) {
	if over := len(co.attachments) + len(files) - composerAttachmentLimit; over > 0 {
		// The batch overflows the limit: none of it lands, the draft keeps
		// what it had, and the next build says why.
		co.notice = "composer.attach.limit"
		return
	}
	for i := range files {
		if files[i].Mime == "" {
			files[i].Mime = clientui.InferAttachmentMime(files[i].Name)
		}
	}
	co.attachments = append(co.attachments, files...)
}

// onPaste is the paste seam: the shell decides whether the clipboard
// carries attachments or a text too long for the editor; an unconsumed
// paste inserts as text.
func (co *composer) onPaste(text string) bool {
	if co.actions.Paste == nil {
		return false
	}
	return co.actions.Paste(text)
}

// send admits the draft with the delivery kind and clears it. The
// attachments travel with it and leave the chip row. While an edit on a
// queued item is in progress, every delivery is the edit instead: the item's
// content is replaced in place and the displaced draft comes back.
func (co *composer) send(delivery clientcore.InboxDelivery) bool {
	if co.queueEdit.item != "" {
		if co.draftEmpty() || !co.canSend() {
			return false
		}
		co.submitQueueEdit()
		return true
	}
	if co.draftEmpty() || !co.canSend() || co.actions.Send == nil {
		// Nothing goes out: with no target the draft stays for the
		// session that opens next, and nothing is dropped silently.
		return false
	}
	text := strings.TrimSpace(co.prompt())
	files := append([]AttachedFile(nil), co.attachments...)
	co.doc.SetText(richtext.NewText(""))
	co.attachments = nil
	co.sending = true
	co.actions.Send(text, delivery, files)
	return true
}

// slashActive reports whether the command panel is up: the draft names a
// bare command word and Esc has not dismissed this word. A draft change
// reopens a panel Esc closed and puts the highlight back on the best match.
func (co *composer) slashActive() bool {
	prompt := co.prompt()
	// Key the dismissal off the document and its edit version rather than
	// comparing prompt strings: an edit that clears and retypes "/" before
	// the next frame still counts as a new trigger word.
	if co.slashDoc != co.doc || co.slashVersion != co.doc.Version() {
		co.slashDoc = co.doc
		co.slashVersion = co.doc.Version()
		co.slashDismissed = false
		co.slashIndex = 0
		co.slashReset = true
		co.slashReveal = true
	}
	if !strings.HasPrefix(prompt, "/") {
		return false
	}
	return !co.slashDismissed && !strings.ContainsAny(strings.TrimPrefix(prompt, "/"), " \n")
}

// slashEntries is the panel's rows, grouped as the reference's: the
// workspace's commands, then its skills, then the agent profiles, each
// section's best matches first.
func (co *composer) slashEntries() []clientui.SlashEntry {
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
			// The description localizes here; the filter scores the key's
			// words.
			all = append(all, clientui.SlashEntry{
				Kind: clientui.SlashKindAgent, ID: agent.ID, Title: agent.Title,
				Detail: msgNow(agent.DescriptionKey, nil),
				Score:  clientui.SlashMatch(prefix, agent.ID, agent.Title, agent.DescriptionKey),
			})
		}
	}
	return clientui.SlashEntries(all)
}

// slashSelection is the panel's highlighted row, kept inside the list: a
// draft change puts it back on the best match across the sections, as the
// reference's selection does, until an arrow moves it.
func (co *composer) slashSelection(entries []clientui.SlashEntry) int {
	if len(entries) == 0 {
		return 0
	}
	if co.slashReset {
		return clientui.SlashBestIndex(entries)
	}
	return min(max(co.slashIndex, 0), len(entries)-1)
}

// slashMove moves the panel's highlighted row, clamped at the ends; while
// the panel shows the key never reaches the caret.
func (co *composer) slashMove(step int) bool {
	entries := co.slashEntries()
	if len(entries) == 0 {
		return true // the panel is up with no rows: the caret stays put
	}
	co.slashReset = false
	co.slashReveal = true
	co.slashIndex = co.slashSelection(entries) + step
	co.slashIndex = min(max(co.slashIndex, 0), len(entries)-1)
	return true
}

// chooseSlash takes the highlighted row: a command or a skill fills the
// draft with the token its row showed, an agent applies to the session and
// closes the panel.
func (co *composer) chooseSlash(entry clientui.SlashEntry) {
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
// arguments follow, the caret resting after them, as the reference's
// insertion does (SlashCommandPlugin.tsx:320-323).
func (co *composer) insertToken(kind clientui.PromptTokenKind, id string) {
	// The length reads before the edit: the document's lock is not
	// re-entrant, and the edit holds it.
	n := co.doc.Text().Len()
	co.doc.Edit(func(e *richtext.Edit) {
		e.Replace(0, n, clientui.PromptTokenDoc(kind, id))
		caret := clientui.PromptTokenRunes(kind, id)
		e.Select(caret, caret)
	})
}

// slashLoading reports whether the panel's command catalog is still
// arriving.
func (co *composer) slashLoading() bool {
	return co.actions.CommandsLoading != nil && co.actions.CommandsLoading()
}

// slashSkillsLoading reports whether the panel's skill catalog is still
// arriving.
func (co *composer) slashSkillsLoading() bool {
	return co.actions.SkillsLoading != nil && co.actions.SkillsLoading()
}

// view builds the composer into c: the draft page's project chip, the slash
// menu and attachment chips, the editor, and the action row. The draft page
// supplies the centered column and its page padding; a session keeps the
// shell's own padding, widened to the query map's inset while the rail
// shows, as the reference's --conversation-inset keeps the two aligned.
// designlint:allow raw-color: 黑 α 胶囊底色效果层，非调色板 token；2026-12-23 确认
func (co *composer) view(c *ui.Context, inset float32) {
	t := c.Theme()
	projectID, projectName, draftPage := co.draftProject()
	// The comma rewrite above can fill the notice too — the toast goes out
	// before anything else of the frame.
	if co.notice != "" {
		c.AddToast(ui.Toast{
			Title: msg(c, co.notice, map[string]any{"count": composerAttachmentLimit}),
			Type:  "error",
		})
		co.notice = ""
	}
	// A draft change by any other means ends a history walk: the recalled
	// text marks itself, so only an edit or a send lands here.
	if prompt := co.prompt(); prompt != co.histSeen {
		co.histIndex = -1
		co.histSeen = prompt
	}
	// The reference turns an ideographic comma typed into an empty draft
	// into the slash trigger, so an IME's 、 opens the command menu the
	// same frame.
	if prompt := co.prompt(); co.commaSeen == "" && strings.HasPrefix(prompt, "、") {
		co.setPlainText("/" + prompt[len("、"):])
	}
	co.commaSeen = co.prompt()
	// An edit whose item left the queue — delivered by the agent or removed
	// elsewhere — becomes an ordinary draft; the edit bar is gone.
	if co.queueEdit.item != "" && co.queueEdit.lockWait == "" &&
		co.actions.Queue.EditHeld != nil && !co.actions.Queue.EditHeld(co.queueEdit.item) {
		co.queueEditInvalidated()
	}
	var queueEntries []QueueEntry
	if co.actions.Queue.Items != nil {
		queueEntries = co.actions.Queue.Items()
	}
	if co.running || co.todoOpen || co.activityOpen {
		// Esc closes the open status popover first and stops the run
		// wherever the focus is otherwise; overlays, dialogs, and the
		// composer's own menu take the key first, so only a bare Esc
		// reaches here.
		c.OnWindowShortcut(0, ui.KeyEscape, co.escapeKey)
	}
	outer := ui.Column(c)
	if !draftPage {
		// The session page's inset tracks the transcript's rail-driven
		// value, animated as the reference's --conversation-inset is.
		outer.Padding(12, outer.Animate("composer-inset", inset, 150*time.Millisecond))
	}
	outer.Children(func() {
		// The session's status capsules ride above the card, the reference's
		// ComposerStatusRow before the queue and the input.
		var todoCapsule, activityCapsule ui.Element
		todoShown := !co.todoSuppressed && len(co.todos) > 0
		activityShown := !co.todoSuppressed && clientui.DeriveActivity(co.activity).HasVisibleActivity
		if !todoShown {
			co.todoOpen = false
		}
		if !activityShown {
			co.activityOpen = false
		}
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
		// The draft's context chip needs a card of its own; a session's
		// composer is the input surface alone, as the reference layout has
		// it. The card stays off the session so the input is not framed
		// twice. No border on the card: the surface already separates it
		// from the page.
		card := ui.Column(c.Key("composer-card")).Gap(8)
		if draftPage {
			card.Padding(8).Background(t.Surface).Radius(16)
		}
		card.Children(func() {
			if draftPage && projectName != "" {
				co.projectChip(c, projectID, projectName)
			}
			// The queue sheet joins the input well from above: its top
			// corners round, its bottom edge meets the well's hairline on
			// one straight seam, and the well rounds its bottom only.
			if len(queueEntries) > 0 {
				co.queuePanelView(c)
			}
			// The input surface carries the editor and the action row
			// behind one hairline; its fill is the reference theme's
			// input token, not a hover step. The reference shell is the
			// 16-corner, half-pixel-hairline card with a soft shadow in
			// the light theme (its dark shadow token is empty).
			well := ui.Column(c.Key("composer-well")).Padding(12).Gap(12).Radius(16).
				BorderWidth(0.5).BorderColor(t.Border).Background(clientui.InputSurface(t))
			if len(queueEntries) > 0 {
				well.Radius(0, 0, 16, 16).BorderWidth(0, 0.5, 0.5, 0.5)
			}
			if !t.Dark {
				well.Shadow(0, 1, 3, 0, ui.RGBA(0, 0, 0, 0.04)).
					Shadow(0, 6, 18, 0, ui.RGBA(0, 0, 0, 0.04))
			}
			var editor ui.Element
			well.Children(func() {
				if co.queueEdit.item != "" {
					co.queueEditBar(c)
				}
				if len(co.attachments) > 0 {
					co.attachmentChips(c)
				}
				editor = richtext.EditorBase(c, co.doc, richtext.EditorOptions{
					Label:       msg(c, "composer.inputLabel", nil),
					Placeholder: co.placeholder(c),
					Font:        ui.Font{Size: 14, LineHeight: 1.5},
					// A chat prompt takes no word-processor Markdown
					// shortcuts.
					NoMarkdown: true,
					// The token labels are the mention badges: the
					// reference's colored medium text, no background.
					TagStyle: func(tag string, s *ui.Span) {
						if kind, _, ok := clientui.PromptTokenOfTag(tag); ok {
							s.Color = clientui.PromptTokenColor(kind, t)
							s.Weight = clientui.PromptTokenWeight
						}
					},
					OnKey:     co.onKey,
					OnCommand: co.onCommand,
				}).Grow(1).MinHeight(40).MaxHeight(160).
					Bind(&co.input)
				ui.Row(c.Key("composer-actions")).Gap(8).AlignItems(ui.Center).Children(func() {
					co.actionRow(c)
				})
			})
			// Focus lives on the editor, so the well carries the state:
			// the hairline steps from 10% to 15% — the reference's
			// border-hover — which is also the hover step, while the
			// fill stays put, as the reference theme's input tokens do.
			switch {
			case editor.Focused():
				well.BorderColor(clientui.InputBorderFocused(t))
			case well.Hovered():
				well.BorderColor(clientui.InputBorderHover(t))
			}
		})
		// The command panel floats above the card, as the reference's
		// portal layer does: it overlays the message area instead of
		// squeezing the layout. Its width spans the card, so it reads the
		// card's laid-out bounds, as the reference's inset-x-0 container
		// spans the composer.
		if co.slashActive() {
			co.slashWidth = card.Bounds().W
			co.slashOverlay(c, card)
		}
		if todoShown && co.todoOpen {
			co.todoPopoverOverlay(c, todoCapsule)
		}
		if activityShown && co.activityOpen {
			co.activityPopoverOverlay(c, activityCapsule)
		}
		if co.focusPending {
			co.input.Focus()
			co.focusPending = false
		}
	})
}

// attachmentChips is the composer's attachment row: an image as a 48×48
// thumbnail, anything else as a 48-high file row, each with its own remove
// button kept visible for touch and keyboard paths. A chip an attachment
// viewer covers is a button — pointer, Enter and Space open it, and hover
// steps the border and fill up to afford it, as the reference's openable
// chips do (attachments.tsx:278-288, ConversationComposer.tsx:2423); one
// no viewer covers stays the still row the reference leaves a zip.
func (co *composer) attachmentChips(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).Gap(8).Children(func() {
		for i, item := range co.attachments {
			i, item := i, item
			remove := func() {
				co.attachments = append(co.attachments[:i], co.attachments[i+1:]...)
			}
			label := msg(c, "composer.remove", map[string]any{"name": item.Name})
			// The keys carry the row's index: two attachments may share a
			// name, and a key belongs to one element.
			key := fmt.Sprintf("att-%d-%s", i, item.Name)
			kind := clientui.AttachmentViewOf(item.Name, item.Mime)
			view := co.actions.OpenAttachment != nil && kind != clientui.AttachmentViewNone
			// An openable chip's accessible name is its open action — the
			// reference's 打开图片预览 on a thumbnail, the file's own name
			// on a file chip, whose content is the name
			// (ConversationComposer.tsx:2406-2425) — never the remove
			// label, which belongs to the corner badge alone.
			chipLabel := item.Name
			if view {
				chipLabel = msg(c, "attachment.openText", nil)
				if kind == clientui.AttachmentViewImage {
					chipLabel = msg(c, "attachment.openImage", nil)
				}
			}
			if item.Thumb != nil {
				// An image chip: the thumbnail fills the 48 box, and the
				// remove rides on its corner — the reference's filled badge.
				// The badge is the chip's sibling, not its child: a button
				// inside a button is invisible to the access tree and
				// takes no click, so the holder box carries both.
				holder := ui.Box(c.Key(key)).Size(48, 48).Shrink(0)
				holder.Children(func() {
					var chip ui.Element
					if view {
						chip = ui.ButtonBase(c.Key("chip-"+key)).Label(chipLabel).
							Size(48, 48).Radius(8).
							Background(t.Surface).Border(1, t.Border).Fill()
						if chip.Hovered() {
							// The openable chip's hover steps the hairline
							// up, the reference's border-hover.
							chip.BorderColor(clientui.BorderHoverColor(t))
						}
					} else {
						chip = ui.Box(c.Key("chip-"+key)).Size(48, 48).Radius(8).
							Background(t.Surface).Border(1, t.Border)
						chip.Label(label)
					}
					chip.Children(func() {
						ui.Image(c, item.Thumb).Size(48, 48)
					})
					if view && chip.Clicked() {
						co.actions.OpenAttachment(item, i)
					}
					removeBadge(c, "att-remove-"+key, label, t, remove)
				})
				continue
			}
			// The file chip: the same row the image chip's still state
			// shares, with the badge riding its top-right corner instead
			// of floating beside it. An openable chip is a button — hover
			// lifts the fill and the border together, the reference's
			// surface-hover and border-hover on one card — and the badge
			// stays its sibling for the reasons above.
			holder := ui.Box(c.Key(key))
			holder.Children(func() {
				var row ui.Element
				if view {
					row = ui.ButtonBase(c.Key("chip-"+key)).Label(chipLabel).
						Gap(8).AlignItems(ui.Center).
						MinHeight(48).Padding(4, 12).Background(t.Surface).Radius(8).
						Border(1, t.Border)
					switch {
					case row.Pressed():
						row.Background(t.SurfacePressed)
					case row.Hovered():
						row.Background(t.SurfaceHover)
						row.BorderColor(clientui.BorderHoverColor(t))
					}
				} else {
					row = ui.Row(c.Key("chip-"+key)).Gap(8).AlignItems(ui.Center).
						MinHeight(48).Padding(4, 12).Background(t.Surface).Radius(8).
						Border(1, t.Border)
					row.Label(label)
				}
				row.Children(func() {
					ui.Icon(c, icons.Paperclip).FontSize(14).TextColor(t.TextMuted)
					ui.Text(c, item.Name).FontSize(12).SingleLine()
				})
				if view && row.Clicked() {
					co.actions.OpenAttachment(item, i)
				}
				removeBadge(c, "att-remove-"+key, label, t, remove)
			})
		}
	})
}

// removeBadge is the chips' corner badge: a 14-DIP filled circle inset 2
// DIP on the chip's outer top-right corner — the reference's right-0.5
// top-0.5, which the old in-box placement got as 1 content + 1 hairline.
// The caller places it as a chip's sibling, inside the plain holder box.
func removeBadge(c *ui.Context, key, label string, t *ui.Theme, remove func()) {
	if ui.Button(c.Key(key), "").Label(label).
		Absolute().Top(2).Right(2).ZIndex(2).Size(14, 14).
		Padding(0).Radius(7).Background(t.Accent).Children(func() {
		ui.Icon(c, icons.Close).FontSize(10).TextColor(t.AccentText)
	}).Clicked() {
		remove()
	}
}

// slashOverlay floats the command panel above the composer, as the
// reference's portal layer does: the panel spans the card, one 4px gap
// over its top edge, and covers the message area instead of displacing it.
// A press elsewhere closes it for this trigger word, as the reference's
// blur does.
func (co *composer) slashOverlay(c *ui.Context, card ui.Element) {
	t := c.Theme()
	ui.Overlay(c, func() {
		panel := ui.Column(c.Key("slash-panel")).Width(co.slashWidth)
		clientui.ComposerPanelSurface(t, panel, slashPanelRadius)
		clientui.AnimateMenuAbovePanel(panel)
		panel.Children(func() {
			co.slashList(c)
			if !co.slashQueried() {
				clientui.SlashHintRow(c, msg(c, "composer.slash.hint", nil))
			}
		})
		panel.AttachTo(card, ui.AnchorTopStart, ui.AnchorBottomStart).Margin(0, 0, 4, 0)
		if panel.PressedOutside() {
			co.slashDismissed = true
		}
	})
}

// slashQueried reports whether the trigger word carries a filter, which
// hides the panel's footer hint.
func (co *composer) slashQueried() bool {
	return strings.TrimPrefix(co.prompt(), "/") != ""
}

// slashList builds the panel's sections: the workspace's commands, its
// skills, and the agent profiles, each with its own status line, and one
// highlight across them.
func (co *composer) slashList(c *ui.Context) {
	entries := co.slashEntries()
	selection := co.slashSelection(entries)
	clientui.SlashPanelBody(c, co.slashSections(entries), selection, slashPanelMaxHeight,
		co.slashReveal, co.chooseSlash)
	co.slashReveal = false
}

// slashSections is the panel's three sections in the reference's order,
// each with its own status line: a workspace without any command
// definition says so, a filtered-out one says no match.
func (co *composer) slashSections(entries []clientui.SlashEntry) []clientui.SlashSection {
	of := func(kind clientui.SlashKind) []clientui.SlashEntry {
		var out []clientui.SlashEntry
		for _, entry := range entries {
			if entry.Kind == kind {
				out = append(out, entry)
			}
		}
		return out
	}
	emptyKey := "composer.slash.empty"
	if co.actions.Commands != nil && len(co.actions.Commands()) == 0 {
		emptyKey = "composer.slash.emptyUnavailable"
	}
	return []clientui.SlashSection{
		{
			Kind:        clientui.SlashKindCommand,
			Title:       msgNow("composer.slash.section.commands", nil),
			Entries:     of(clientui.SlashKindCommand),
			Loading:     co.slashLoading(),
			LoadingText: msgNow("composer.slash.loading", nil),
			EmptyText:   msgNow(emptyKey, nil),
		},
		{
			Kind:        clientui.SlashKindSkill,
			Title:       msgNow("composer.slash.section.skills", nil),
			Entries:     of(clientui.SlashKindSkill),
			Loading:     co.slashSkillsLoading(),
			LoadingText: msgNow("composer.slash.loadingSkills", nil),
			EmptyText:   msgNow("composer.slash.emptySkills", nil),
		},
		{
			Kind:        clientui.SlashKindAgent,
			Title:       msgNow("composer.slash.section.agents", nil),
			Entries:     of(clientui.SlashKindAgent),
			LoadingText: msgNow("composer.slash.loading", nil),
			EmptyText:   msgNow("composer.slash.emptyAgents", nil),
		},
	}
}

// placeholder is the editor's hint, derived like the reference's: a running
// execution asks for queued follow-ups, a session with history asks for the
// next change, and a fresh one introduces the composer.
func (co *composer) placeholder(c *ui.Context) string {
	switch {
	case co.running:
		return msg(c, "composer.placeholder.queueing", nil)
	case co.history:
		return msg(c, "composer.placeholder.followup", nil)
	default:
		return msg(c, "composer.placeholder.full", nil)
	}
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
	clientui.Tooltip(c, chip, msg(c, "shell.switchProject", nil))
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
// the left; the context ring, the model picker, and the one primary action
// on the right. The primary is send while there is something to send — a
// queue message while an execution runs — and stop while a run holds the
// empty draft. A narrow row compacts the pickers to their icons, the model
// chip first, as the reference's toolbar does.
func (co *composer) actionRow(c *ui.Context) {
	width, _ := c.Size()
	// The narrow steps follow the reference's order: the model chip's text
	// drops first, then the agent chip's. Their labels keep the full value,
	// and the steps read the width the row lays out with.
	co.compactModel = width < composerCompactModel
	co.compactAgent = co.compactModel || width < composerCompactAgent
	if clientui.QuietIcon(c, "attach", msg(c, "composer.attachLabel", nil),
		msg(c, "composer.attach", nil), icons.Plus).Clicked() && co.actions.Attach != nil {
		co.actions.Attach(co.acceptAttachments)
	}
	agent := co.agentDisplay()
	if agent == "" {
		// No live profile and no action to read one from: the picker still
		// names a profile, the list's first, as the reference's resolver
		// does — it never shows a "default" placeholder.
		if agents := co.actions.Agents; agents != nil {
			if options := agents(); len(options) > 0 {
				agent = options[0].Title
			}
		}
	}
	co.pickerChip(c, "agent-picker", icons.Bot, agent,
		msg(c, "composer.agent", map[string]any{"agent": agent}),
		false, composerAgentMenuWidth, co.agentMenu, clientui.ComposerAgentMenuOptions)
	ui.Spacer(c)
	co.contextRing(c)
	co.modelPickerChip(c)
	if co.running && co.draftEmpty() {
		stop := ui.Button(c.Key("primary-stop"), "").Label(msg(c, "composer.stop", nil)).
			Padding(4).Radius(12).MinHeight(28).MinWidth(28)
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
	if co.sending {
		primary = msg(c, "composer.sending", nil)
	} else if co.running {
		// The run keeps going: the send becomes a queue message.
		primary = msg(c, "composer.queueMessage", nil)
	}
	send := ui.PrimaryButton(c.Key("primary-send"), "").Label(primary).
		Padding(4).Radius(12).MinHeight(28).MinWidth(28).
		Disabled(co.sending || !co.canSend() || (!co.running && co.draftEmpty()))
	clientui.Tooltip(c, send, primary)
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
// full role, so the chip reads "Build" but announces "Agent: Build". An
// empty value shows the icon alone, the toolbar's narrow step.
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
			if value != "" {
				ui.Text(c, value).FontSize(12)
			}
			ui.Icon(c, icons.ChevronDown).FontSize(12).TextColor(t.TextMuted)
		})
		chip.PopoverMenuButton(build, options(t, end, width))
	})
}

// contextRing is the toolbar's context usage: the ring as its icon, and the
// card's popover on it. Nothing shows while the shell offers no usage — no
// measured turn and no known window.
func (co *composer) contextRing(c *ui.Context) {
	if co.actions.ContextUsage == nil {
		return
	}
	usage := co.actions.ContextUsage()
	// A session with nothing measured yet has no share to show, as the
	// reference's renderable rule keeps the ring off until real usage.
	if usage.Used <= 0 {
		return
	}
	t := c.Theme()
	menuTheme := clientui.ComposerMenuTheme(t)
	menu := ui.MenuBase(c.Key("context-ring"), &co.contextOpen)
	trigger := menu.Trigger
	trigger.Padding(4).Radius(6).MinHeight(28).MinWidth(28)
	trigger.Label(msg(c, "composer.context.button",
		map[string]any{"percent": clientui.ContextPercentLabel(usage.Percent())}))
	switch {
	case trigger.Pressed(), trigger.Hovered():
		trigger.Background(t.SurfacePressed)
	}
	// The ring paints in the trigger's centered 14-DIP glyph, the
	// reference's icon inside its 28-DIP ghost button.
	trigger.Draw(func(p *ui.Painter, r ui.Rect) {
		clientui.PaintContextRing(p, clientui.ContextRingGlyphRect(r), t, usage.Percent())
	})
	panel := menu.Popup(func(panel ui.Element) {
		clientui.ComposerPanelSurface(t, panel, slashPanelRadius)
		clientui.AnimateMenuPanel(panel)
		panel.Width(clientui.ContextCardPanelWidth)
		co.contextCard(c, panel, usage, *menuTheme)
	})
	panel.AttachTo(trigger, ui.AnchorBottomEnd, ui.AnchorTopEnd).Margin(4, 0, 0, 0)
}

// contextCard is the context card's content: the title and compact summary,
// the used share's bar, and the last turn's breakdown with the cache hit
// rate, as the reference's card reads.
func (co *composer) contextCard(c *ui.Context, panel ui.Element, usage clientui.ContextUsageInfo, menuTheme ui.Theme) {
	t := c.Theme()
	used := usage.Last
	input, output, reasoning := int64(0), int64(0), int64(0)
	cacheRate := 0.0
	if used != nil {
		input, output, reasoning = used.Input, used.Output, used.Reasoning
		cacheRate = used.CacheHitRate()
	}
	// The header: the title, the hairline, the percent over the summary.
	ui.Column(c).Padding(12).Gap(8).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, msg(c, "composer.context.title", nil)).FontSize(12).
				FontWeight(500).TextColor(t.TextMuted).Grow(1)
			ui.Text(c, clientui.ContextSummaryLabel(usage.Used, usage.Limit)).
				FontSize(12).FontWeight(500).TextColor(t.TextMuted)
		})
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, clientui.ContextPercentLabel(usage.Percent())).
				FontSize(15).FontWeight(500).Grow(1)
			if used != nil {
				ui.Text(c, msg(c, "composer.context.lastTurn", nil)).FontSize(11).
					TextColor(t.TextMuted)
			}
		})
		bar := ui.Box(c.Key("context-bar")).Height(8).Radius(4).Grow(1).
			Background(t.Text.Alpha(0.08))
		bar.Draw(func(p *ui.Painter, r ui.Rect) {
			clientui.PaintContextBar(p, r, t, usage, input, output)
		})
	})
	ui.Box(c).Height(1).FillWidth().Background(t.Border)
	// The last turn's breakdown, and the cache hit rate once it earns its
	// row.
	if used == nil {
		return
	}
	ui.Column(c).Padding(12).Gap(4).Children(func() {
		co.contextRow(c, menuTheme, msg(c, "composer.context.input", nil), input, usage.Used)
		co.contextRow(c, menuTheme, msg(c, "composer.context.output", nil), output, usage.Used)
		if reasoning > 0 {
			co.contextRow(c, menuTheme, msg(c, "composer.context.reasoning", nil), reasoning, usage.Used)
		}
		if rate := clientui.ContextCacheHitRateLabel(cacheRate); rate != "" {
			ui.Row(c.Key("context-cache")).Gap(8).AlignItems(ui.Center).Padding(4, 0).Children(func() {
				ui.Text(c, msg(c, "composer.context.cacheHitRate", nil)).FontSize(12).
					TextColor(t.TextMuted).Grow(1)
				ui.Text(c, rate).FontSize(12).FontWeight(500)
			})
		}
	})
}

// contextRow is one breakdown line: the label, and the token count with its
// share of the context, the reference's read.
func (co *composer) contextRow(c *ui.Context, menuTheme ui.Theme, label string, tokens, used int64) {
	t := c.Theme()
	ui.Row(c.Key("context-row-" + label)).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Box(c).Size(8, 8).Radius(2).Border(1, t.Border).Background(t.Text.Alpha(0.30))
		ui.Text(c, label).FontSize(12).TextColor(t.TextMuted).Grow(1)
		share := ""
		if used > 0 {
			share = clientui.ContextPercentLabel(float64(tokens) / float64(used))
		}
		ui.Text(c, share).FontSize(12).SingleLine().MinWidth(48).TextAlign(ui.End)
		ui.Text(c, clientui.FormatCompactTokens(tokens)).FontSize(12).SingleLine().
			MinWidth(56).TextAlign(ui.End)
	})
}

// onKey is the composer's key seam, the editor's OnKey: the command panel
// takes Esc, the arrows, Tab, and Enter first; then the delivery keys —
// Enter sends, Shift+Enter is a newline, and Cmd/Ctrl+Enter is the reverse
// delivery — and an empty draft walks the workspace's prompt history. A
// Backspace beside a token deletes the token and the space it inserted in
// one stroke, as the reference's tokens delete. An input method's
// composition reaches the editor through its own path, so composition
// never sends.
func (co *composer) onKey(key ui.Key, mods ui.Modifiers) bool {
	switch {
	case key == ui.KeyBackspace && mods == 0:
		anchor, caret := co.doc.Selection()
		a, z := min(anchor, caret), max(anchor, caret)
		if a, z, ok := clientui.PromptDeletionRange(co.doc.Text(), a, z); ok {
			co.doc.Edit(func(e *richtext.Edit) {
				e.Replace(a, z, richtext.Text{})
				e.Select(a, a)
			})
			return true
		}
		return false
	case key == ui.KeyEscape:
		if co.slashActive() {
			// The draft keeps its command word; only the panel closes.
			co.slashDismissed = true
			return true
		}
		return false
	case key == ui.KeyUp && mods == 0:
		if co.slashActive() {
			return co.slashMove(-1)
		}
		return co.recallHistory(-1)
	case key == ui.KeyDown && mods == 0:
		if co.slashActive() {
			return co.slashMove(1)
		}
		return co.recallHistory(1)
	case key == ui.KeyTab && mods == 0:
		if entries := co.slashEntries(); len(entries) > 0 {
			co.chooseSlash(entries[co.slashSelection(entries)])
			return true
		}
		return false
	case key == ui.KeyEnter && mods == 0:
		// A candidate takes Enter; with none — the empty or loading panel,
		// or the panel closed — the draft goes out as it stands.
		if entries := co.slashEntries(); co.slashActive() && len(entries) > 0 {
			co.chooseSlash(entries[co.slashSelection(entries)])
			return true
		}
		co.send(co.enterDelivery())
		return true
	case key == ui.KeyEnter && mods&(ui.Cmd|ui.Ctrl) != 0:
		co.send(co.modifiedDelivery())
		return true
	}
	return false
}

// onCommand is the edit command the editor's menus ask before it acts: the
// paste seam reads the clipboard for the shell, whose answer keeps the
// editor from pasting what it turned into attachments.
func (co *composer) onCommand(name string) bool {
	if name == "paste" && co.actions.Paste != nil {
		text := ""
		if co.actions.PasteText != nil {
			text = co.actions.PasteText()
		}
		return co.actions.Paste(text)
	}
	return false
}

// enterDelivery is what plain Enter sends: a queue item, which an idle
// session sends at once and a running execution admits after the current
// prompt — the reference routes Enter to the queue while it runs.
func (co *composer) enterDelivery() clientcore.InboxDelivery {
	return clientcore.DeliveryQueue
}

// modifiedDelivery is what Cmd/Ctrl+Enter sends: the reverse delivery,
// steering the run while one executes, a plain send otherwise.
func (co *composer) modifiedDelivery() clientcore.InboxDelivery {
	if co.running {
		return clientcore.DeliverySteer
	}
	return clientcore.DeliveryQueue
}

// recallHistory walks the workspace's recorded prompts: Up pulls an older
// one into an empty draft, Down returns toward it, and Down past the newest
// gives the draft back. The walk ends the moment the draft changes any
// other way; Up at the oldest stays put, so the caret never jumps.
func (co *composer) recallHistory(step int) bool {
	if co.prompt() != "" && co.histIndex < 0 {
		return false // a non-empty draft moves its caret
	}
	entries := co.historyEntries()
	if len(entries) == 0 {
		return false
	}
	if co.histIndex < 0 {
		if step > 0 {
			return false // nothing to return to yet
		}
		co.histIndex = len(entries) - 1
	} else {
		next := co.histIndex + step
		switch {
		case next < 0:
			return true
		case next >= len(entries):
			co.histIndex, co.histSeen = -1, ""
			co.setPlainText("")
			return true
		default:
			co.histIndex = next
		}
	}
	entry := entries[co.histIndex]
	co.histSeen = entry
	co.setPrompt(entry)
	return true
}

// historyEntries is the workspace's recorded prompts, oldest first.
func (co *composer) historyEntries() []string {
	if co.actions.History == nil {
		return nil
	}
	return co.actions.History()
}

// openModelPicker opens the model popover: Cmd/Ctrl+M's work.
func (co *composer) openModelPicker() {
	co.modelOpen = true
}

// cycleEffort applies the current model's next reasoning level, wrapping
// through its default: Cmd/Ctrl+T's work. A model without levels stays.
func (co *composer) cycleEffort() {
	next := clientui.NextEffortLevel(co.modelOptions(), co.currentModel())
	if next == "" {
		return
	}
	co.model = next
	if co.actions.ApplyModel != nil {
		co.actions.ApplyModel(next)
	}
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
// its reasoning level — the level with the reference's vertical effort
// meter beside it — and its popover searches the catalog and adjusts the
// selected model's effort in place. A choice stays on the session, so the
// popover stays open for the slider. A narrow row drops the texts for the
// icon alone.
func (co *composer) modelPickerChip(c *ui.Context) {
	t := c.Theme()
	// Each open starts on the selection's provider, as the reference's menu
	// opens on the selected group; the user's browse lasts the open.
	if co.modelOpen && !co.modelOpenSeen {
		co.modelOpenSeen = true
		co.modelPicker.SeedProvider(clientui.ProviderIDOf(co.modelOptions(), co.currentModel()))
	}
	if !co.modelOpen {
		co.modelOpenSeen = false
	}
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
		if co.compactModel {
			// The narrow step: the icon and the chevron alone.
			ui.Icon(c, icons.ChevronDown).FontSize(12).TextColor(t.TextMuted)
			return
		}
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
		clientui.AnimateMenuPanel(panel)
		panel.Label(msg(c, "composer.model.panel", nil))
		clientui.ModelPickerBody(c, &co.modelPicker, clientui.ModelPickerOptions{
			Models:        co.modelOptions,
			Current:       co.currentModel,
			ProviderTitle: co.actions.ProviderTitle,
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
			// The provider row is the panel's first row: a submenu item the
			// pointer's hover or a click opens, whose flyout lists the
			// catalog's providers and checks the browsed one, as the
			// reference's panel does.
			ProviderRow: func(viewed string, providers []clientui.ProviderGroup, pick func(id string)) {
				title := viewed
				if co.actions.ProviderTitle != nil {
					title = co.actions.ProviderTitle(viewed)
				}
				// The reference's trigger row: min-h 32, 8px side padding, the
				// provider name at the base text size, and a 16px chevron at
				// the row's end in the subtle step, hovered or open on the
				// menu-hover layer — a navigation surface, not the selected
				// model's accent.
				row := menu.SubmenuItem()
				row.Padding(clientui.Space0, clientui.Space8).Radius(6).AlignItems(ui.Center).
					MinHeight(clientui.ModelPickerRowHeight).FillWidth()
				row.Label(msg(c, "composer.model.provider", map[string]any{"provider": title}))
				if row.Highlighted() {
					row.Background(t.SurfaceHover)
				}
				row.Children(func() {
					ui.Text(c, title).FontSize(14).TextColor(menuTheme.Text)
					ui.Spacer(c)
					ui.Icon(c, icons.ChevronRight).FontSize(16).TextColor(t.TextMuted)
				})
				menu.Submenu(row, func(flyout ui.Element) {
					clientui.ModelPickerPanel(menuTheme, flyout, 0)
					clientui.AnimateSubmenuPanel(flyout)
					// The flyout's top rides the parent panel's top edge (the
					// reference's align offset), a row's padding below the
					// trigger row's own top.
					// The reference's standoff: the flyout's right edge 9px
					// off the trigger row's left, 4px outside the panel edge.
					flyout.Margin(-clientui.Space4-1, -clientui.Space8-1, 0, 0)
					for _, provider := range providers {
						provider := provider
						// The reference's option row: min-h 32, the name at the
						// base text size, 8px left and a 32px right zone the
						// check rides at 8px from the edge in the subtle step,
						// hovered on the menu-hover layer.
						item := menu.Item().KeepOpen()
						item.MinHeight(clientui.ModelPickerRowHeight).FillWidth().Radius(6).
							AlignItems(ui.Center).
							Padding(clientui.Space0, clientui.Space8+clientui.Space24, clientui.Space0, clientui.Space8)
						if item.Highlighted() {
							item.Background(t.SurfaceHover)
						}
						item.Children(func() {
							ui.Text(c, provider.Title).FontSize(14).TextColor(menuTheme.Text)
							if provider.ID == viewed {
								ui.Icon(c, icons.Check).FontSize(16).TextColor(t.TextMuted).
									Absolute().Top(8).Right(8)
							}
						})
						if item.Clicked() {
							pick(provider.ID)
						}
					}
				})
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
