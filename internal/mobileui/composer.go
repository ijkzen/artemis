package mobileui

import (
	"context"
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

// ModelOption is one catalog model the model picker offers, with the
// reasoning levels the picker can select on top of it.
type ModelOption = clientui.ModelOption

// ProjectOption is one project the draft composer chip can switch to.
type ProjectOption struct {
	ID   string
	Name string
	// MultiRoot marks a project with more than one root directory.
	MultiRoot bool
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
	// session. Nil hides the attach button.
	Attach func(deliver func(files []AttachedFile))
	// Commands lists the slash commands.
	Commands func() []SlashCommand
	// ActionCommands lists client-local slash commands appended to the
	// Commands section. A server command with the same ID wins.
	ActionCommands func() []SlashCommand
	// CommandsLoading reports whether the open workspace's command catalog
	// is still being fetched, so the panel shows its loading row. Nil
	// means never.
	CommandsLoading func() bool
	// Skills lists the workspace's skills for the panel's skills section.
	Skills func() []SkillOption
	// SkillsLoading reports whether the open workspace's skill catalog is
	// still being fetched. Nil means never.
	SkillsLoading func() bool
	// Models lists the catalog models.
	Models func() []ModelOption
	// ApplyModel applies one model selection to the session.
	ApplyModel func(reference string)
	// Model is the open session's durable model selection, or the draft's
	// picker choice before its session exists.
	Model func() string
	// CanSend reports whether a send has somewhere to go. Nil means yes.
	CanSend func() bool
	// History lists the open workspace's recorded prompts, oldest first.
	// Nil keeps the recall keys on caret movement.
	History func() []string
	// Paste handles one paste into the editor: clipboard files and images
	// become attachments, long text becomes a Pasted text one, and short
	// text inserts. It returns whether the paste was consumed.
	Paste func(text string) bool
	// OpenAttachment opens one attachment's viewer: a picture in the
	// fullscreen lightbox, a text-like file in the preview dialog. Nil
	// leaves the chips still.
	OpenAttachment func(att AttachedFile, chipIndex int)
	// ContextUsage reads the open session's context usage. Nil hides the
	// meter, as the desktop composer does.
	ContextUsage func() clientui.ContextUsageInfo
	// ProviderTitle names one provider for the picker's provider menu. Nil
	// shows the raw provider ID.
	ProviderTitle func(id string) string
	// Project reports the open draft's project for the chip above the
	// editor. Nil or ok=false hides the chip.
	Project func() (id, name string, ok bool)
	// Projects lists the projects the chip switches between.
	Projects func() []ProjectOption
	// SelectProject opens another project's new-session draft.
	SelectProject func(id string)
	// AddProject opens the create-project editor flow.
	AddProject func()
	// EditProject opens the edit-project sheet for the current draft project.
	EditProject  func()
	Files        func() []clientui.FileMentionItem
	FilesLoading func() bool
	SearchFiles  func(query string)
	// WorktreeDraft returns the draft worktree controls for the repository
	// row when ok is true; ok=false hides them.
	WorktreeDraft func() (clientui.WorktreeDraftBarOptions, bool)
	// Queue is the queue panel's data and effects. Items nil hides the
	// panel.
	Queue QueuePanel
	// Activity wires the activity capsule's rows to the shell's effects.
	Activity clientui.ActivityActions
	// PromptSuggestionState returns the open session's id, applied durable
	// revision, whether prompt prediction is enabled, and whether the session
	// is idle and eligible. Nil disables suggestions.
	PromptSuggestionState func() (sessionID string, revision int64, enabled, idle bool)
	// PromptSuggestionStart runs one async prediction query and calls deliver
	// on the UI thread. Nil disables suggestions.
	PromptSuggestionStart func(ctx context.Context, sessionID string, revision int64, deliver func(text string, ok bool))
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

// Mobile composer action badges paint at ZCode's 28×28 icon-md size
// (components/ui/button.tsx:36 size-7, v4/ConversationComposer.tsx:2863) and
// desktop composer's 28 (internal/ui/composer.go:1145), with Radius(12) under
// DESIGN.md §4.3's radius cap, inside a 44×44 touch target (CMP-07, A11Y-03).
const (
	mobileComposerTouchTarget  float32 = 44
	mobileComposerVisualSize   float32 = 28
	mobileComposerVisualRadius float32 = 12
)

// mobileComposerBadge is the painted face of one icon action in the mobile
// composer's action row.
type mobileComposerBadge struct {
	icon     *ui.SVG
	iconSize float32
	iconTint ui.Color
	bg       ui.Color
	hoverBg  ui.Color
	pressBg  ui.Color
	spinner  bool
}

// mobileComposerIconAction draws a quiet 28×28 badge centered in a 44×44
// touch target: the outer ButtonBase carries the hit box, accessible name,
// label and tooltip at 44×44 (CMP-07, A11Y-03), while the inner face paints
// only the compact 28×28 visual so the primary does not loom over the row.
func mobileComposerIconAction(c *ui.Context, key, label, tooltip string, disabled bool, badge mobileComposerBadge) bool {
	button := ui.ButtonBase(c.Key(key)).
		Width(mobileComposerTouchTarget).Height(mobileComposerTouchTarget).
		MinWidth(mobileComposerTouchTarget).MinHeight(mobileComposerTouchTarget).Shrink(0).
		Padding(0).Radius(mobileComposerVisualRadius).Center().Label(label).Disabled(disabled)
	clientui.Tooltip(c, button, tooltip)
	bg := badge.bg
	if !disabled {
		switch {
		case button.Pressed():
			bg = badge.pressBg
		case button.Hovered():
			bg = badge.hoverBg
		}
	}
	button.Children(func() {
		face := ui.Box(c.Key(key+"-face")).Size(mobileComposerVisualSize, mobileComposerVisualSize).
			Radius(mobileComposerVisualRadius).Center().Shrink(0).Background(bg)
		face.Children(func() {
			if badge.spinner {
				ui.Spinner(c).Size(badge.iconSize, badge.iconSize).TextColor(badge.iconTint)
			} else {
				ui.Icon(c, badge.icon).FontSize(badge.iconSize).TextColor(badge.iconTint).Shrink(0)
			}
		})
	})
	return button.Clicked()
}

// mobileComposer is the prompt composer: send, steer while running, queue,
// stop, and the pickers. Unsent draft text, mention structure, and model and
// agent picks persist in the shell's local composer store.
type mobileComposer struct {
	actions ComposerActions

	// doc is the draft the editor edits: its tokens are the mention
	// badges, its plain text is the prompt every non-display path reads
	// through prompt.
	doc         *richtext.Document
	attachments []AttachedFile

	// commaSeen is the draft the ideographic-comma rewrite last saw.
	commaSeen string
	// histIndex walks the workspace's recorded prompts while the draft is
	// empty or already browsing; histSeen marks the walk's text so a manual
	// edit ends the walk.
	histIndex int
	histSeen  string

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
	// browsed provider, and effort slider keep between frames. The shared
	// picker seeds the browsed provider on open.
	modelOpen   bool
	modelPicker clientui.ModelPickerState
	// projectOpen is the draft's project-switch sheet's state.
	projectOpen bool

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
	// queueList is the panel's virtualized list; a drag rewrites the send
	// order through its Reorder callback.
	queueList ui.ListState

	// input is the draft's bound focus handle.
	input ui.Handle
	// services is the view-captured clipboard service the paste pipeline
	// reads: whatever the clipboard holds rides its formats.
	services ui.Services
	// focusPending asks the next view build to focus the input, so opening
	// or restoring a draft readies the keyboard without stealing focus on
	// every rebuild.
	focusPending bool
	// composerExpanded is the session composer's unfold state, toggled by
	// the bottom-left toolbar collapse button or the collapsed circle
	// expand button while the icon flies along a Bezier arc between them.
	// Draft composers never fold. foldSession scopes the state to one session.
	composerExpanded bool
	foldSession      string
	foldLeftHandle   ui.Handle
	foldRightHandle  ui.Handle
	foldLeftCenter   [2]float32
	foldLeftSeen     bool
	foldFlyCenter    [2]float32

	// slashDismissed keeps the panel closed after a tap outside, until the
	// draft changes: the dismissal sticks to the trigger word it was made
	// against, and slashSeen is that draft.
	slashDismissed bool
	slashSeen      string
	// slashWidth is the composer column's laid-out width, which the
	// floating panel spans.
	slashWidth float32
	fileState  mobileFileMentionState

	// contextOpen is the context usage sheet's state.
	contextOpen bool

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

	// suggestion is the session's ephemeral next-prompt suggestion; UI-thread only.
	suggestion clientui.PromptSuggestionController
}

// newMobileComposer returns a composer.
func newMobileComposer() *mobileComposer {
	return &mobileComposer{
		histIndex:        -1,
		composerExpanded: true,
		doc:              richtext.NewDocument(richtext.NewText("")),
	}
}

// Reset clears the live editor and transient picker state before a new
// scope's saved draft loads.
func (co *mobileComposer) Reset() {
	co.doc = richtext.NewDocument(richtext.NewText(""))
	co.attachments = nil
	co.sending = false
	co.model = ""
	co.modelOpen = false
	co.modelPicker.Reset()
	co.error = ""
	co.notice = ""
	co.queueEdit = queueEditState{}
	co.focusPending = false
	co.composerExpanded = true
	co.commaSeen = ""
	co.histIndex = -1
	co.histSeen = ""
	co.slashDismissed = false
	co.slashSeen = ""
	co.fileState = mobileFileMentionState{}
	co.contextOpen = false
	co.projectOpen = false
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
// workspace's commands (including local /compact and /reload actions),
// then its skills, each section's best matches first. There is no agent
// section.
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
	return clientui.SlashEntries(all)
}

// chooseSlash takes the tapped row: a skill fills the draft with the token
// its row showed, and a command either runs its local action or fills its
// command token; the panel closes.
func (co *mobileComposer) chooseSlash(entry clientui.SlashEntry) {
	switch entry.Kind {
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
			commandsLoading := co.actions.CommandsLoading != nil && co.actions.CommandsLoading()
			sections := []clientui.SlashSection{
				{
					Kind:        clientui.SlashKindCommand,
					Title:       msgNow("composer.slash.section.commands", nil),
					Entries:     slashOfKind(entries, clientui.SlashKindCommand),
					Loading:     commandsLoading,
					LoadingText: msgNow("composer.slash.loading", nil),
					EmptyText:   msgNow("composer.slash.empty", nil),
				},
				{
					Kind:        clientui.SlashKindSkill,
					Title:       msgNow("composer.slash.section.skills", nil),
					Entries:     slashOfKind(entries, clientui.SlashKindSkill),
					Loading:     co.actions.SkillsLoading != nil && co.actions.SkillsLoading(),
					LoadingText: msgNow("composer.slash.loadingSkills", nil),
					EmptyText:   msgNow("composer.slash.emptySkills", nil),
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
		if panel.OverlayShortcut(0, ui.KeyEscape) {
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

// composerView builds the composer into c, with the pending badge above it;
// only the session detail page passes foldable = true (the draft stays open).
func (m *Mobile) composerView(c *ui.Context, foldable bool) {
	m.syncComposerScope()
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
	m.composer.services = c.Services()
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
	if foldable {
		// Sessions in one workspace share a composer scope, so fold
		// state is scoped here: opening another session unfolds it.
		if sid := string(m.topRoute().session); sid != m.composer.foldSession {
			m.composer.foldSession = sid
			m.composer.composerExpanded = true
		}
	}
	if prompt := m.composer.prompt(); prompt != m.composer.histSeen {
		m.composer.histIndex = -1
		m.composer.histSeen = prompt
	}
	if m.composerFlushPending {
		m.composerFlushPending = false
		m.flushComposerDraft()
	}
	if !m.composerFlushPending && m.composerDraftDirty() {
		m.composerFlushPending = true
		c.After(mobileDraftFlushDelay)
	}
	m.composer.view(c, foldable)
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

// view builds the composer into c: the status capsules left-aligned above
// the card, and the card — the queue sheet joining the well from above —
// with the editor and the action row behind one hairline. On the session
// page (foldable) the bottom-left action-row button folds the card away
// while the circle icon flies along a Bezier arc to the collapsed expand
// circle; expanding flies it back along the same arc. The draft page never
// folds.
func (co *mobileComposer) view(c *ui.Context, foldable bool) {
	// An edit whose item left the queue becomes an ordinary draft.
	if co.queueEdit.item != "" && co.queueEdit.lockWait == "" &&
		co.actions.Queue.EditHeld != nil && !co.actions.Queue.EditHeld(co.queueEdit.item) {
		co.queueEditInvalidated()
	}
	var queueEntries []QueueEntry
	if co.actions.Queue.Items != nil {
		queueEntries = co.actions.Queue.Items()
	}
	column := ui.Column(c).Padding(12, clientui.Space16).Gap(8)
	var activityCapsule ui.Element
	todoShown := !co.todoSuppressed && len(co.todos) > 0
	activityShown := !co.todoSuppressed && clientui.DeriveActivity(co.activity).HasVisibleActivity
	if !todoShown {
		co.todoOpen = false
	}
	if !activityShown {
		co.activityOpen = false
	}
	// A pending focus request unfolds a folded session composer before the
	// editor builds, so focus never targets an unmounted input.
	if co.focusPending {
		co.composerExpanded = true
	}
	hasCapsules := todoShown || activityShown
	column.Children(func() {
		if hasCapsules {
			statusRow := clientui.ComposerStatusRow(c, func() {
				if todoShown {
					clientui.TodoCapsule(c, clientui.TodoCapsuleOptions{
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
			// ComposerStatusRow's shared 16 bottom inset plus the column Gap
			// and wrapper margins used to leave 32 DIP above the card. Drop
			// the shared bottom inset on mobile so only the column's Gap(8)
			// separates capsules from the card (same on draft and session).
			statusRow.PaddingBottom(0)
			if foldable {
				// Reserve the toggle's lane on the right so capsules never
				// wrap or grow under it while it joins this row on fold.
				statusRow.PaddingRight(64)
			}
		}
		if !foldable {
			co.statusMessages(c)
			if co.actions.Project != nil {
				if _, name, ok := co.actions.Project(); ok {
					wo, hasWT := clientui.WorktreeDraftBarOptions{}, false
					if co.actions.WorktreeDraft != nil {
						wo, hasWT = co.actions.WorktreeDraft()
					}
					ui.Row(c.Key("composer-project-row")).FillWidth().AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
						co.projectChip(c, name)
						if hasWT && wo.Checked {
							clientui.WorktreeBranchCapsule(c, wo)
						}
						if hasWT {
							ui.Spacer(c)
							clientui.WorktreeToggleCheckbox(c, wo)
						}
					})
				}
			}
			card := co.cardView(c, queueEntries, false, 1)
			if co.slashActive() {
				co.slashWidth = card.Bounds().W
				co.slashOverlay(c, card)
			}
			if co.fileMentionActive() && !co.slashActive() {
				co.slashWidth = card.Bounds().W
				co.fileMentionOverlay(c, card)
			}
		} else {
			if co.composerExpanded {
				co.statusMessages(c)
			} else {
				co.notice = ""
			}
			// The collapsed expand button keeps its fixed spot on the capsule
			// row: with PaddingBottom(0) on statusRow and column Gap(8), the
			// capsule bottom sits 8 above foldWrap's top and its center 24
			// above, so Top(-46) centers the 44-high touch box on it. Without
			// capsules the wrapper keeps a 44-high strip (Top 0).
			foldWrap := ui.Column(c.Key("composer-fold")).FillWidth()
			if !hasCapsules {
				foldWrap.MinHeight(mobileComposerTouchTarget)
			}
			var card ui.Element
			foldWrap.Children(func() {
				openTarget := float32(0)
				if co.composerExpanded {
					openTarget = 1
				}
				foldClip := ui.Column(c.Key("composer-fold-clip")).Shrink(0)
				progress := foldClip.Animate("open", openTarget, 200*time.Millisecond)
				if lb := co.foldLeftHandle.Bounds(c); lb.W > 0 {
					co.foldLeftCenter = [2]float32{lb.X + lb.W/2, lb.Y + lb.H/2}
					co.foldLeftSeen = true
				}

				expandTop := float32(0)
				expandFaceOpacity := float32(0)
				if hasCapsules {
					expandTop = -46
				}
				if progress == 0 {
					expandFaceOpacity = 1
				}
				expandBtn := co.foldCircleButton(c, "composer-fold-expand", msg(c, "composer.expand", nil),
					icons.ChevronUp, &co.foldRightHandle, expandFaceOpacity).
					Absolute().Top(expandTop).Right(8)
				expandBtn.Expanded(false).IgnoreInput(progress > 0).AccessHidden(progress > 0)
				if expandBtn.Clicked() {
					co.composerExpanded = true
				}

				if co.composerExpanded || progress > 0 {
					foldClip.IgnoreInput(!co.composerExpanded || progress < 1).Children(func() {
						inner := ui.Column(c.Key("composer-fold-inner")).Shrink(0)
						inner.Children(func() {
							leftFaceOpacity := float32(0)
							if progress == 1 {
								leftFaceOpacity = 1
							}
							card = co.cardView(c, queueEntries, true, leftFaceOpacity)
						})
						if progress < 1 {
							foldClip.ClipY().Height(progress * inner.Bounds().H)
						}
					})
				}
				if progress > 0 && progress < 1 {
					co.foldFlightOverlay(c, foldWrap, progress)
				}
			})
			if co.composerExpanded && co.slashActive() {
				co.slashWidth = card.Bounds().W
				co.slashOverlay(c, card)
			}
			if co.composerExpanded && co.fileMentionActive() && !co.slashActive() {
				co.slashWidth = card.Bounds().W
				co.fileMentionOverlay(c, card)
			}
		}
		if co.focusPending {
			co.input.Focus()
			co.focusPending = false
		}
		if activityShown && co.activityOpen {
			co.activityPopoverOverlay(c, activityCapsule)
		}
	})
	co.modelPickerSheet(c)
	co.projectSheet(c)
	co.contextSheet(c)
	co.todoSheet(c)
}

// foldCircleButton builds one 44×44 disclosure button with a 28×28 circle
// face. Both fold endpoints share identical face metrics so the flying
// circle hands over to the real button with no pixel jump.
func (co *mobileComposer) foldCircleButton(c *ui.Context, key, label string, icon *ui.SVG, handle *ui.Handle, faceOpacity float32) ui.Element {
	t := c.Theme()
	btn := ui.ButtonBase(c.Key(key)).
		Width(mobileComposerTouchTarget).Height(mobileComposerTouchTarget).
		MinWidth(mobileComposerTouchTarget).MinHeight(mobileComposerTouchTarget).Shrink(0).
		Padding(0).Center().Role(ui.RoleDisclosure).Label(label).Bind(handle)
	clientui.Tooltip(c, btn, label)
	bg := clientui.InputSurface(t)
	switch {
	case btn.Pressed():
		bg = t.SurfacePressed
	case btn.Hovered():
		bg = t.SurfaceHover
	}
	btn.Children(func() {
		ui.Box(c.Key(key+"-face")).Size(mobileComposerVisualSize, mobileComposerVisualSize).
			Radius(mobileComposerVisualSize / 2).Center().Shrink(0).
			Background(bg).BorderWidth(0.5).BorderColor(t.Border).
			Opacity(faceOpacity).Children(func() {
			ui.Icon(c, icon).FontSize(16).TextColor(t.TextMuted).Shrink(0)
		})
	})
	return btn
}

// foldArcPoint returns a point on the quadratic Bezier flight path from
// (x0, y0) to (x1, y1) at parameter t in [0, 1]. The control point sits well
// above both endpoints so the flight arcs high over the card's top edge
// instead of cutting diagonally through the editor's text area. At t = 0
// and t = 1 the result is exactly the endpoints.
func foldArcPoint(x0, y0, x1, y1, t float32) (float32, float32) {
	cx := (x0+x1)/2 + 24
	cy := min(y0, y1) - 110
	u := 1 - t
	return u*u*x0 + 2*u*t*cx + t*t*x1, u*u*y0 + 2*u*t*cy + t*t*y1
}

// foldFlightOverlay paints the single in-flight circle on top of the fold
// wrapper (outside the panel's clip). s = 1-progress runs 0 -> 1 on collapse
// (bottom-left to collapsed spot) and 1 -> 0 on expand (reverse arc).
func (co *mobileComposer) foldFlightOverlay(c *ui.Context, foldWrap ui.Element, progress float32) {
	t := c.Theme()
	lb := co.foldLeftHandle.Bounds(c)
	lx, ly := lb.X+lb.W/2, lb.Y+lb.H/2
	if lb.W == 0 && co.foldLeftSeen {
		lx, ly = co.foldLeftCenter[0], co.foldLeftCenter[1]
	}
	rb := co.foldRightHandle.Bounds(c)
	rx, ry := rb.X+rb.W/2, rb.Y+rb.H/2
	s := min(max(1-progress, 0), 1)
	px, py := foldArcPoint(lx, ly, rx, ry, s)
	co.foldFlyCenter = [2]float32{px, py}

	fw := foldWrap.Bounds()
	off := (mobileComposerTouchTarget - mobileComposerVisualSize) / 2
	fly := ui.Box(c.Key("composer-fold-flight")).Size(mobileComposerTouchTarget, mobileComposerTouchTarget).
		Absolute().Left(px - fw.X - mobileComposerTouchTarget/2).
		Top(py - fw.Y - mobileComposerTouchTarget/2).
		IgnoreInput(true).AccessHidden(true)
	fly.Children(func() {
		face := ui.Box(c.Key("composer-fold-flight-face")).Size(mobileComposerVisualSize, mobileComposerVisualSize).
			Absolute().Left(off).Top(off).Radius(mobileComposerVisualSize / 2).
			Background(clientui.InputSurface(t)).BorderWidth(0.5).BorderColor(t.Border)
		// Lift shadow peaks mid-flight and vanishes at both endpoints, so
		// handoff to either real circle keeps identical pixels.
		if air := 4 * s * (1 - s); air > 0.02 {
			face.Shadow(0, 2, 8, 0, t.TextMuted.Alpha(0.18*air))
		}
		// One glyph rotating from down (0°) to up (180°): no double-icon
		// crossfade ghosting, and endpoints match ChevronDown/ChevronUp.
		glyph := ui.Box(c.Key("composer-fold-flight-glyph")).Size(mobileComposerVisualSize, mobileComposerVisualSize).
			Absolute().Left(off).Top(off).Center()
		glyph.Children(func() {
			ui.Icon(c, icons.ChevronDown).FontSize(16).TextColor(t.TextMuted).
				Shrink(0).Rotate(180 * s)
		})
	})
}

func (co *mobileComposer) statusMessages(c *ui.Context) {
	t := c.Theme()
	if co.notice != "" {
		ui.Text(c, msg(c, co.notice, nil)).TextColor(t.Danger).FontSize(12)
		co.notice = ""
	}
	if co.error != "" {
		ui.Text(c, co.error).TextColor(t.Danger).FontSize(12)
	}
}

// cardView builds the composer card: the queue panel (when non-empty) above
// the input well. foldFaceOpacity hides the bottom-left circle face while
// the flying circle replaces it mid-transition.
// designlint:allow raw-color: 黑 α 胶囊底色效果层，非调色板 token；2026-12-23 确认
func (co *mobileComposer) cardView(c *ui.Context, queueEntries []QueueEntry, foldable bool, foldFaceOpacity float32) ui.Element {
	t := c.Theme()
	card := ui.Column(c.Key("composer-card")).Gap(8)
	card.Children(func() {
		if len(queueEntries) > 0 {
			co.queuePanelView(c)
		}
		// The input surface carries the editor and the action row behind
		// one hairline; its fill is the reference theme's input token.
		well := ui.Column(c.Key("composer-well")).Padding(12).Gap(12).Radius(16).
			BorderWidth(0.5).BorderColor(t.Border).Background(clientui.InputSurface(t))
		if len(queueEntries) > 0 {
			well.Radius(0, 0, 16, 16)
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
			co.syncPromptSuggestion()
			if s := co.suggestion.Display(co.draftEmptyForSuggestion()); s != "" {
				co.promptSuggestionChip(c, s)
			}
			editor = clientui.ComposerEditorBase(c, co.doc, richtext.EditorOptions{
				Label:       msg(c, "composer.inputLabel", nil),
				Placeholder: co.placeholder(c),
				NoMarkdown:  true,
				TagStyle: func(tag string, s *ui.Span) {
					if kind, _, ok := clientui.PromptTokenOfTag(tag); ok {
						s.Color = clientui.PromptTokenColor(kind, t)
						s.Weight = clientui.PromptTokenWeight
					}
				},
				// The paste seam: the clipboard's files, images, and long
				// texts become attachments before the editor inserts.
				OnKey:     co.onKey,
				OnCommand: co.onCommand,
			}, &co.input)
			ui.Row(c.Key("composer-actions")).Gap(8).AlignItems(ui.Center).Children(func() {
				co.actionRow(c, foldable, foldFaceOpacity)
			})
		})
		// Focus lives on the editor, so the well carries the state: the
		// hairline steps up, the reference's border-hover.
		switch {
		case editor.Focused():
			well.BorderColor(clientui.InputBorderFocused(t))
		case well.Hovered():
			well.BorderColor(clientui.InputBorderHover(t))
		}
	})
	return card
}

// attachmentChips renders each attachment as a removable touch row: an
// inline open action where the viewer supports one, then a sibling 44×44
// remove button carrying the localized composer.remove label. The chip
// row wraps on narrow screens rather than overflowing horizontally, and a
// chip caps at the well's inner width with its filename truncating so the
// 44×44 remove button always stays on-screen.
func (co *mobileComposer) attachmentChips(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).Gap(8).Wrap().FillWidth().Children(func() {
		for i, item := range co.attachments {
			i, item := i, item
			kind := clientui.AttachmentViewOf(item.Name, item.Mime)
			openable := co.actions.OpenAttachment != nil &&
				kind != clientui.AttachmentViewNone
			holder := ui.Row(c.Key("att-" + itoa(i))).AlignItems(ui.Center).Gap(4).
				MaxWidthPercent(100).Background(t.Surface).Radius(6).BorderWidth(1).BorderColor(t.Border)
			holder.Children(func() {
				if openable {
					openLabel := msg(c, "attachment.openText", nil)
					if kind == clientui.AttachmentViewImage {
						openLabel = msg(c, "attachment.openImage", nil)
					}
					openBtn := ui.ButtonBase(c.Key("chip-att-"+itoa(i))).Height(44).Shrink(1).MinWidth(0).
						Padding(0, 12).Radius(6).AlignItems(ui.Center).Gap(4).Label(openLabel)
					openBtn.Children(func() {
						ui.Icon(c, icons.Paperclip).FontSize(14).TextColor(t.TextMuted).Shrink(0)
						ui.Text(c, item.Name).FontSize(13).TextColor(t.Text).SingleLine().Shrink(1).MinWidth(0)
					})
					if openBtn.Clicked() {
						co.actions.OpenAttachment(item, i)
					}
				} else {
					ui.Row(c).Height(44).AlignItems(ui.Center).Gap(4).Padding(0, 12).
						Shrink(1).MinWidth(0).Children(func() {
						ui.Icon(c, icons.Paperclip).FontSize(14).TextColor(t.TextMuted).Shrink(0)
						ui.Text(c, item.Name).FontSize(13).TextColor(t.Text).SingleLine().Shrink(1).MinWidth(0)
					})
				}
				removeLabel := msg(c, "composer.remove", map[string]any{"name": item.Name})
				removeBtn := ui.ButtonBase(c.Key("chip-remove-" + itoa(i))).Width(44).Height(44).
					Shrink(0).Center().Radius(6).Label(removeLabel)
				removeBtn.Children(func() {
					ui.Icon(c, icons.Close).FontSize(14).TextColor(t.TextMuted)
				})
				if removeBtn.Clicked() {
					co.attachments = append(co.attachments[:i], co.attachments[i+1:]...)
				}
			})
		}
	})
}

// actionRow is the well's footer, the desktop action row's touch twin:
// only the attach button on the left — the agent picker is gone and the
// running profile is never shown here — and the context meter, the model
// chip, and the primary on the right — stop while a run holds the empty
// draft, steer plus queue-send while one runs with a draft, plain send
// otherwise. Narrow widths drop the model chip's visible value. The two
// groups wrap against each other (never internally) when a crowded 320pt
// row or large text scale cannot fit both, and the trailing group keeps its
// buttons right-aligned on whichever line they land on (A11Y-03, A11Y-06).
func (co *mobileComposer) actionRow(c *ui.Context, foldable bool, foldFaceOpacity float32) {
	t := c.Theme()
	width, _ := c.Size()
	compactModel := width < 480
	ui.Row(c).Gap(8).AlignItems(ui.Center).Justify(ui.SpaceBetween).FillWidth().Wrap().Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Shrink(0).Children(func() {
			if foldable {
				collapseBtn := co.foldCircleButton(c, "composer-fold-collapse", msg(c, "composer.collapse", nil),
					icons.ChevronDown, &co.foldLeftHandle, foldFaceOpacity)
				collapseBtn.Expanded(true).IgnoreInput(foldFaceOpacity < 1).AccessHidden(foldFaceOpacity < 1)
				if collapseBtn.Clicked() {
					co.composerExpanded = false
				}
			}
			if co.actions.Attach != nil {
				if mobileComposerIconAction(c, "attach", msg(c, "composer.attachLabel", nil), msg(c, "composer.attach", nil), false,
					mobileComposerBadge{
						icon: icons.Paperclip, iconSize: 16, iconTint: t.TextMuted,
						hoverBg: t.SurfaceHover, pressBg: t.SurfacePressed,
					}) {
					co.actions.Attach(co.acceptAttachments)
				}
			}
		})
		ui.Row(c).Gap(8).AlignItems(ui.Center).Justify(ui.End).Grow(1).Shrink(0).Children(func() {
			co.contextRingButton(c)
			co.modelPickerButton(c, compactModel)
			if co.running && co.draftEmpty() {
				if mobileComposerIconAction(c, "primary-stop", msg(c, "composer.stop", nil), msg(c, "composer.stopHint", nil), false,
					mobileComposerBadge{
						icon: icons.Square, iconSize: 14, iconTint: t.Text,
						bg: t.SurfaceHover, hoverBg: t.SurfacePressed, pressBg: t.SurfacePressed,
					}) && co.actions.Stop != nil {
					co.actions.Stop()
				}
				return
			}
			// The run keeps going: the explicit Steer the reference's reverse
			// delivery carries sends the draft now, promoting it past the
			// queued items (CMP-02); the primary still queues.
			if co.running {
				if mobileComposerIconAction(c, "primary-steer", msg(c, "composer.queue.sendNow", nil), msg(c, "composer.steerHint", nil), false,
					mobileComposerBadge{
						icon: icons.ArrowUp, iconSize: 16, iconTint: t.TextMuted,
						hoverBg: t.SurfaceHover, pressBg: t.SurfacePressed,
					}) {
					co.send(clientcore.DeliverySteer)
					co.input.Focus()
				}
			}
			primary := msg(c, "composer.send", nil)
			if co.sending {
				primary = msg(c, "composer.sending", nil)
			} else if co.running {
				// The run keeps going: the send becomes a queue message.
				primary = msg(c, "composer.queueMessage", nil)
			}
			sendDisabled := co.sending || !co.canSend() || (!co.running && co.draftEmpty())
			if mobileComposerIconAction(c, "primary-send", primary, primary, sendDisabled,
				mobileComposerBadge{
					icon: icons.ArrowUp, iconSize: 16, iconTint: t.AccentText,
					bg: t.Accent, hoverBg: t.AccentHover, pressBg: t.AccentPressed,
					spinner: co.sending,
				}) {
				co.send(clientcore.DeliveryQueue)
				co.input.Focus()
			}
		})
	})
}

// onCommand is the edit command the editor asks before it acts: the paste
// seam reads the clipboard for the shell, whose answer keeps the editor
// from pasting what it turned into attachments.
func (co *mobileComposer) onCommand(name string) bool {
	if name == "paste" && co.actions.Paste != nil {
		return co.actions.Paste("")
	}
	return false
}

// placeholder is the editor's hint on a compact surface: a running
// execution asks for queued follow-ups, and the short form otherwise.
func (co *mobileComposer) placeholder(c *ui.Context) string {
	if s := co.suggestion.Display(co.draftEmptyForSuggestion()); s != "" {
		return s
	}
	if co.running {
		return msg(c, "composer.placeholder.queueing", nil)
	}
	return msg(c, "composer.placeholder.short", nil)
}

// promptSuggestion helpers fill the draft only; acceptance never sends.

func (co *mobileComposer) draftEmptyForSuggestion() bool {
	return co.prompt() == "" && len(co.attachments) == 0 && co.queueEdit.item == ""
}

func (co *mobileComposer) syncPromptSuggestion() {
	if co.actions.PromptSuggestionState == nil || co.actions.PromptSuggestionStart == nil {
		co.suggestion.Start = nil
		co.suggestion.Sync("", 0, false, false, false)
		return
	}
	sessionID, revision, enabled, idle := co.actions.PromptSuggestionState()
	co.suggestion.Start = co.actions.PromptSuggestionStart
	co.suggestion.Sync(sessionID, revision, enabled, !co.running && idle, co.draftEmptyForSuggestion())
}

func (co *mobileComposer) acceptPromptSuggestion() bool {
	if co.running || !co.draftEmptyForSuggestion() {
		return false
	}
	text := co.suggestion.Accept()
	if text == "" {
		return false
	}
	co.setPrompt(text)
	co.histIndex = -1
	co.histSeen = ""
	co.input.Focus()
	return true
}

// promptSuggestionChip is the tappable touch twin of desktop's Tab acceptance:
// it carries only the suggestion text itself (no explanatory caption).
func (co *mobileComposer) promptSuggestionChip(c *ui.Context, text string) {
	t := c.Theme()
	btn := ui.ButtonBase(c.Key("prompt-suggestion-chip")).Height(44).FillWidth().
		Padding(0, 12).Radius(8).AlignItems(ui.Center).
		BorderWidth(0.5).BorderColor(t.Border).Background(t.Surface).Label(text)
	btn.Children(func() {
		ui.Text(c, text).FontSize(13).TextColor(t.TextMuted).SingleLine()
	})
	if btn.Clicked() {
		co.acceptPromptSuggestion()
	}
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

// modelPickerButton is the action row's model chip: it names the current
// model and level, and opens the model sheet. The compact step drops the
// visible name, the desktop chip's narrow step; the accessible name keeps
// the full role.
func (co *mobileComposer) modelPickerButton(c *ui.Context, compact bool) {
	if clientui.MobileModelPickerTrigger(c, "model-picker", co.modelOptions(), co.currentModel(),
		msg(c, "composer.model.select", nil), compact, func(label string) string {
			return msg(c, "composer.model", map[string]any{"model": label})
		}) {
		co.modelOpen = true
	}
}

// modelPickerSheet is the model picker on touch: the shared bottom sheet
// carries the same search, model list, and effort slider as the desktop's
// popover; it closes by drag, a tap outside, or back. Picking a model
// stays open for the slider, as the desktop's menu does. The composer sheet
// never shows an inherit row.
func (co *mobileComposer) modelPickerSheet(c *ui.Context) {
	if !co.modelOpen {
		co.modelPicker.SeedOnOpen(false, nil, "")
		return
	}
	// Each open starts on the selection's provider, as the reference's menu
	// opens on the selected group; the user's browse lasts the open.
	co.modelPicker.SeedOnOpen(true, co.modelOptions(), co.currentModel())
	clientui.MobileSheet(c, &co.modelOpen, clientui.MobileSheetOptions{
		FitContent: true,
		MaxWidth:   480,
		Label:      msg(c, "composer.model.panel", nil),
	}, func() {
		ui.Column(c).Padding(4, 16, 24, 16).Gap(8).FillWidth().Children(func() {
			ui.Text(c, msg(c, "composer.model.heading", nil)).FontSize(20).FontWeight(600)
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
				RowHeight:    clientui.ModelPickerTouchRowHeight,
				SliderHeight: clientui.ModelPickerTouchRowHeight,
				Row: func(model clientui.ModelOption, selected bool) bool {
					return clientui.MobileModelRow(c, model, selected, clientui.ModelPickerTouchRowHeight)
				},
			})
		})
	})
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

// projectChip is the draft's project switcher: a touch-sized chip naming
// the draft's project and opening its choice sheet.
func (co *mobileComposer) projectChip(c *ui.Context, name string) {
	t := c.Theme()
	chip := ui.ButtonBase(c.Key("composer-project")).Height(44).Shrink(0).Padding(4, 8).Radius(6).Gap(4).
		AlignItems(ui.Center).Justify(ui.Start).
		Label(msg(c, "shell.project", map[string]any{"name": name}))
	switch {
	case chip.Pressed():
		chip.Background(t.SurfacePressed)
	case chip.Hovered():
		chip.Background(t.SurfaceHover)
	}
	chip.Children(func() {
		icon := icons.Folder
		if co.actions.Project != nil && co.actions.Projects != nil {
			pid, _, _ := co.actions.Project()
			for _, item := range co.actions.Projects() {
				if item.ID == pid && item.MultiRoot {
					icon = icons.Folders
				}
			}
		}
		ui.Icon(c, icon).FontSize(14).TextColor(t.TextMuted)
		ui.Text(c, name).FontSize(14).TextColor(t.Text).SingleLine()
		ui.Icon(c, icons.ChevronDown).FontSize(14).TextColor(t.TextMuted)
	})
	if chip.Clicked() {
		co.projectOpen = true
	}
}

func (co *mobileComposer) projectSheet(c *ui.Context) {
	if !co.projectOpen {
		return
	}
	currentID := ""
	if co.actions.Project != nil {
		currentID, _, _ = co.actions.Project()
	}
	clientui.MobileSheet(c, &co.projectOpen, clientui.MobileSheetOptions{
		FitContent: true,
		MaxWidth:   480,
		Label:      msg(c, "shell.switchProject", nil),
	}, func() {
		t := c.Theme()
		ui.Column(c).Padding(4, 16, 24, 16).Gap(4).FillWidth().Children(func() {
			ui.Text(c, msg(c, "shell.switchProject", nil)).FontSize(20).FontWeight(600)
			if co.actions.Projects != nil {
				for _, project := range co.actions.Projects() {
					project := project
					row := ui.ButtonBase(c.Key("project-option-"+project.ID)).FillWidth().MinHeight(44).
						Padding(4, 8).Radius(8).AlignItems(ui.Center).Justify(ui.Start).Gap(8).
						Label(project.Name)
					row.Children(func() {
						icon := icons.Folder
						if project.MultiRoot {
							icon = icons.Folders
						}
						ui.Icon(c, icon).FontSize(16).TextColor(t.TextMuted)
						ui.Text(c, project.Name).FontSize(16).TextColor(t.Text).Grow(1).SingleLine()
						if project.ID == currentID {
							ui.Icon(c, icons.Check).FontSize(16).TextColor(t.Text)
						}
					})
					if row.Clicked() {
						co.projectOpen = false
						if project.ID != currentID && co.actions.SelectProject != nil {
							co.actions.SelectProject(project.ID)
						}
					}
				}
			}
			if co.actions.EditProject != nil && currentID != "" {
				editLabel := msg(c, "project.editor.edit", nil)
				edit := ui.ButtonBase(c.Key("project-edit")).FillWidth().Height(44).Shrink(0).Padding(4, 8).
					Radius(8).AlignItems(ui.Center).Justify(ui.Start).Gap(8).Label(editLabel)
				edit.Children(func() {
					ui.Icon(c, icons.Pencil).FontSize(16).TextColor(t.TextMuted)
					ui.Text(c, editLabel).FontSize(16).TextColor(t.Text)
				})
				if edit.Clicked() {
					co.projectOpen = false
					co.actions.EditProject()
				}
			}
			addLabel := msg(c, "project.editor.create", nil)
			add := ui.ButtonBase(c.Key("project-add")).FillWidth().Height(44).Shrink(0).Padding(4, 8).
				Radius(8).AlignItems(ui.Center).Justify(ui.Start).Gap(8).Label(addLabel)
			add.Children(func() {
				ui.Icon(c, icons.Plus).FontSize(16).TextColor(t.TextMuted)
				ui.Text(c, addLabel).FontSize(16).TextColor(t.Text)
			})
			if add.Clicked() {
				co.projectOpen = false
				if co.actions.AddProject != nil {
					co.actions.AddProject()
				}
			}
		})
	})
}
