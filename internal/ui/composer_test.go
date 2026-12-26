package ui

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// composerHarness wires the composer to recording callbacks the tests
// assert against.
type composerHarness struct {
	c        *composer
	sent     []sentPrompt
	stopped  int
	attached []func([]AttachedFile)
	commands []SlashCommand
	actions  []SlashCommand
	skills   []SkillOption
	models   []ModelOption
	modelSet []string
	// liveModel is the session's durable model the picker reads.
	liveModel string
	// canSend gates whether a send has somewhere to go.
	canSend bool
}

type sentPrompt struct {
	text        string
	delivery    clientcore.InboxDelivery
	attachments int
}

func newComposerHarness() *composerHarness {
	h := &composerHarness{
		c: newComposer(),
		// A target exists by default; the no-target test turns it off.
		canSend: true,
		commands: []SlashCommand{
			{ID: "review", Title: "Review the diff", Description: "Review the working tree"},
			{ID: "test", Title: "Run the tests", Description: "Run the suite"},
		},
		skills: []SkillOption{
			{ID: "go-review", Title: "Go review", Description: "Check the diff conventions"},
			{ID: "diff-style", Title: "Diff style", Description: "Format the change notes"},
		},
		models: []ModelOption{
			{Reference: "openai/gpt-test", Title: "GPT Test", ProviderID: "openai"},
			{Reference: "anthropic/claude-test", Title: "Claude Test", ProviderID: "anthropic", Levels: []string{"low", "high"}},
		},
	}
	h.c.actions = ComposerActions{
		Send: func(text string, delivery clientcore.InboxDelivery, files []AttachedFile) {
			h.sent = append(h.sent, sentPrompt{text: text, delivery: delivery, attachments: len(files)})
		},
		Stop: func() { h.stopped++ },
		// The action keeps the deliver callback: nothing shows until the
		// test calls it, the way the shell's uploads land later.
		Attach: func(deliver func([]AttachedFile)) {
			h.attached = append(h.attached, deliver)
		},
		Commands:       func() []SlashCommand { return h.commands },
		ActionCommands: func() []SlashCommand { return h.actions },
		Skills:         func() []SkillOption { return h.skills },
		Models:         func() []ModelOption { return h.models },
		ApplyModel:     func(reference string) { h.modelSet = append(h.modelSet, reference) },
		Model:          func() string { return h.liveModel },
		CanSend:        func() bool { return h.canSend },
	}
	return h
}

func (h *composerHarness) tester(t *testing.T) *ui.Tester {
	t.Helper()
	return ui.NewTester(func(c *ui.Context) { h.c.view(c, 16) }, 760, 440)
}

// A Backspace beside a mention token deletes the token and the space it
// inserted in one stroke, as the reference's tokens delete; the badge and
// its colored label are one unit.
func TestComposerBackspaceDeletesTheWholeToken(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	h.c.setPrompt("$go-review fix it")
	// The caret rests right after the token's trailing space: the token is
	// the glyph, its label `go-review`, and that space — 11 runes of
	// "$go-review ".
	h.c.doc.SetSelection(11, 11)
	tt.Frame()
	tt.Key(0, ui.KeyBackspace)
	tt.Frame()
	if got := h.c.prompt(); got != "fix it" {
		t.Fatalf("draft = %q, want the token and its space gone", got)
	}
	// A caret inside the args deletes one character, as ever.
	h.c.setPrompt("$go-review fix it")
	n := h.c.doc.Text().Len()
	h.c.doc.SetSelection(n, n)
	tt.Frame()
	tt.Key(0, ui.KeyBackspace)
	tt.Frame()
	if got := h.c.prompt(); got != "$go-review fix i" {
		t.Fatalf("draft = %q, want one character of the args gone", got)
	}
}

// Enter on an idle session queues the prompt; Send and Enter agree.
func TestComposerSendsOnIdle(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("fix the failing test")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()

	if len(h.sent) != 1 || h.sent[0].text != "fix the failing test" {
		t.Fatalf("sent = %+v, want one prompt", h.sent)
	}
	// An idle session's prompt is a queue item.
	if h.sent[0].delivery != clientcore.DeliveryQueue {
		t.Errorf("delivery = %q, want queue while idle", h.sent[0].delivery)
	}
	// The draft leaves with the send.
	if h.c.prompt() != "" {
		t.Errorf("draft survived the send: %q", h.c.prompt())
	}
}

func TestComposerImmediateCompletionDoesNotLatchSending(t *testing.T) {
	h := newComposerHarness()
	h.c.setPrompt("ship the fix")
	h.c.actions.Send = func(string, clientcore.InboxDelivery, []AttachedFile) {
		h.c.sending = false
	}

	if !h.c.send(clientcore.DeliveryQueue) {
		t.Fatal("the prompt was not sent")
	}
	if h.c.sending {
		t.Fatal("an immediate completion left the composer sending forever")
	}
}

// While an execution runs, plain Enter queues the draft and Cmd/Ctrl+Enter
// steers, the reference's reverse delivery; the one primary morphs from a
// queue message (draft holds text) to stop (draft empty).
func TestComposerRunningKeysAndPrimary(t *testing.T) {
	h := newComposerHarness()
	h.c.running = true
	// The overlay reconciles within the frame, so the labels read true.
	h.c.actions.Send = func(text string, delivery clientcore.InboxDelivery, files []AttachedFile) {
		h.sent = append(h.sent, sentPrompt{text: text, delivery: delivery, attachments: len(files)})
		h.c.sending = false
	}
	tt := h.tester(t)
	tt.Frame()
	// An empty draft's primary is stop; nothing offers to send.
	if _, ok := tt.AccessByRole(ui.RoleButton, "Stop"); !ok {
		t.Fatalf("a running empty draft does not show stop: %q", tt.Texts())
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Queue message"); ok {
		t.Errorf("the empty draft offers a queue message button")
	}

	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("also update the README")
	tt.Frame()
	send, ok := tt.AccessByRole(ui.RoleButton, "Queue message")
	if !ok {
		t.Fatalf("the running draft's primary is not a queue message: %q", tt.Texts())
	}
	if send.Disabled {
		t.Errorf("the queue message button is disabled with a draft")
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Stop"); ok {
		t.Errorf("stop stays visible while a draft waits to queue")
	}

	// Plain Enter queues; the modified key steers.
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(h.sent) != 1 || h.sent[0].delivery != clientcore.DeliveryQueue {
		t.Fatalf("sent = %+v, want one queued item", h.sent)
	}
	tt.Type("steer the current pass")
	tt.Key(ui.Cmd, ui.KeyEnter)
	tt.Frame()
	if len(h.sent) != 2 || h.sent[1].delivery != clientcore.DeliverySteer {
		t.Fatalf("sent = %+v, want one steered item", h.sent)
	}

	// The draft is spent; stop comes back as the primary.
	if err := tt.Click("Stop"); err != nil {
		t.Fatalf("stop is not clickable: %v", err)
	}
	tt.Frame()
	if h.stopped != 1 {
		t.Fatalf("stop clicks = %d, want 1", h.stopped)
	}
}

// An empty draft sends nothing, and the buttons say so to assistive
// technology too.
func TestComposerEmptyDraft(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	tt.Frame()
	if send, ok := tt.AccessByRole(ui.RoleButton, "Send"); !ok || !send.Disabled {
		t.Errorf("an empty draft's Send is not disabled: %+v (found %v)", send, ok)
	}
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("   ")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(h.sent) != 0 {
		t.Fatalf("a blank draft sent %+v", h.sent)
	}
}

// The attach action reports the picked files later, through its deliver
// callback — the picker's dialog and uploads never run in the view build —
// and a delivered batch lands as chips a send carries.
func TestComposerAttachments(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	tt.Frame()

	if err := tt.Click("Add attachment"); err != nil {
		t.Fatalf("attach is not clickable: %v", err)
	}
	tt.Frame()
	if len(h.attached) != 1 {
		t.Fatalf("attach clicks = %d, want the deliver handed to the action", len(h.attached))
	}
	// Nothing shows until the pick is delivered.
	if strings.Contains(strings.Join(tt.Texts(), "\n"), "notes.md") {
		t.Errorf("a chip showed before the pick was delivered: %q", tt.Texts())
	}
	// The pick lands later, on the UI thread: the chips appear then.
	h.attached[0]([]AttachedFile{{
		Name: "notes.md",
		Ref:  clientcore.AttachmentRef{AttachmentID: "att_0192f3a0-7b1c-7d2e-8f3a-123456789abc"},
	}})
	tt.Frame()
	if !strings.Contains(strings.Join(tt.Texts(), "\n"), "notes.md") {
		t.Errorf("the delivered file is not listed: %q", tt.Texts())
	}
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("here is the log")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(h.sent) != 1 || h.sent[0].attachments != 1 {
		t.Fatalf("sent = %+v, want one attachment", h.sent)
	}
	// The attachment leaves with the send.
	if len(h.c.attachments) != 0 {
		t.Errorf("attachments survived the send: %v", h.c.attachments)
	}
}

// Typing a slash at the start of the draft opens the command panel; choosing
// one fills the draft with the command the server expands.
func TestComposerSlashCommands(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("/")
	tt.Frame()
	if !tt.HasText("/review") {
		t.Fatalf("the slash panel is missing: %q", tt.Texts())
	}
	if !tt.HasText("Review the working tree") {
		t.Errorf("the command rows lack their description: %q", tt.Texts())
	}
	// Filter to one command.
	tt.Type("rev")
	tt.Frame()
	if tt.HasText("/test") {
		t.Errorf("the filter left the other command in the panel")
	}
	if err := tt.Click("/review"); err != nil {
		t.Fatalf("the command is not clickable: %v", err)
	}
	tt.Frame()
	if h.c.prompt() != "/review " {
		t.Fatalf("draft = %q, want the command filled in", h.c.prompt())
	}
	// The send goes out as the command text the server expands.
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(h.sent) != 1 || h.sent[0].text != "/review" {
		t.Fatalf("sent = %+v, want the command prompt", h.sent)
	}
}

// A client-local action row sits in the Commands section; choosing it runs
// the action and clears the draft without inserting a token or sending.
func TestComposerSlashActionRunsWithoutFillingTheDraft(t *testing.T) {
	h := newComposerHarness()
	ran := 0
	h.actions = []SlashCommand{{
		ID: "compact", Title: "compact", Description: "Compact the conversation",
		Run: func() { ran++ },
	}}
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("/comp")
	tt.Frame()
	if !tt.HasText("Compact the conversation") {
		t.Fatalf("the action row is missing: %q", tt.Texts())
	}
	if err := tt.Click("/compact"); err != nil {
		t.Fatalf("the action row is not clickable: %v", err)
	}
	tt.Frame()
	if ran != 1 {
		t.Fatalf("action ran %d times, want once", ran)
	}
	if got := h.c.prompt(); got != "" {
		t.Errorf("draft = %q, want the action's trigger word cleared", got)
	}
	if len(h.sent) != 0 {
		t.Errorf("sent = %+v, want no prompt sent by a local action", h.sent)
	}
}

// A server command claims its ID before a local action: the server row shows
// and choosing it fills the draft as a prompt command.
func TestComposerSlashServerCommandWinsOverAction(t *testing.T) {
	h := newComposerHarness()
	h.commands = []SlashCommand{{ID: "compact", Title: "Server compact", Description: "Server-side command"}}
	ran := false
	h.actions = []SlashCommand{{
		ID: "compact", Title: "compact", Description: "Local action",
		Run: func() { ran = true },
	}}
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("/comp")
	tt.Frame()
	if !tt.HasText("Server-side command") || tt.HasText("Local action") {
		t.Fatalf("the server command did not win the row: %q", tt.Texts())
	}
	if err := tt.Click("/compact"); err != nil {
		t.Fatalf("the server command row is not clickable: %v", err)
	}
	tt.Frame()
	if ran {
		t.Error("the local action ran despite a same-name server command")
	}
	if got := h.c.prompt(); got != "/compact " {
		t.Errorf("draft = %q, want the server command filled in", got)
	}
}

// The model picker browses one provider at a time: the provider row opens
// the flyout, a choice there switches the list, and a model applies to the
// session.
func TestComposerModelPicker(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	tt.Frame()

	clickLabelled(t, tt, "Model: ")
	tt.Frame()
	if err := tt.Click("Provider: openai"); err != nil {
		t.Fatalf("open the provider flyout: %v", err)
	}
	tt.Frame()
	if err := tt.Click("anthropic"); err != nil {
		t.Fatalf("browse the provider: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Claude Test"); err != nil {
		t.Fatalf("choose the model: %v", err)
	}
	tt.Frame()
	if len(h.modelSet) != 1 || h.modelSet[0] != "anthropic/claude-test" {
		t.Fatalf("model applied = %v, want anthropic/claude-test", h.modelSet)
	}
	// The chip follows the choice, so the popover can stay open for the
	// effort slider.
	if !hasLabelled(tt, "Model: Claude Test") {
		t.Errorf("the chip does not show the choice: %q", tt.Texts())
	}
}

// The chip shows the session's model and level, not a placeholder, so a
// reopened session reads its real model.
func TestComposerModelChipShowsLiveModel(t *testing.T) {
	h := newComposerHarness()
	h.liveModel = "anthropic/claude-test#high"
	tt := h.tester(t)
	tt.Frame()
	if !hasLabelled(tt, "Model: Claude Test · High") {
		t.Fatalf("the chip does not show the live model: %q", tt.Texts())
	}
}

// Picking another model applies that model alone: the effort section must
// follow the row chosen in the same build, not the model the frame opened on.
func TestComposerModelPickerDoesNotReapplyTheOldLevel(t *testing.T) {
	h := newComposerHarness()
	h.liveModel = "anthropic/claude-test#high"
	tt := h.tester(t)
	tt.Frame()
	clickLabelled(t, tt, "Model: ")
	tt.Frame()
	if err := tt.Click("Provider: anthropic"); err != nil {
		t.Fatalf("open the provider flyout: %v", err)
	}
	tt.Frame()
	if err := tt.Click("openai"); err != nil {
		t.Fatalf("browse the provider: %v", err)
	}
	tt.Frame()
	if err := tt.Click("GPT Test"); err != nil {
		t.Fatalf("choose the other model: %v", err)
	}
	tt.Frame()
	if len(h.modelSet) != 1 || h.modelSet[0] != "openai/gpt-test" {
		t.Fatalf("model applied = %v, want only the picked model", h.modelSet)
	}
}

// The desktop model picker lists each model once and offers its reasoning
// levels as one effort control; raising the effort applies the
// provider/model#level reference.
func TestDesktopModelPickerShowsReasoningLevels(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setRoute("GET", "/api/v1/models", 200, `{"models":[
		{"id":"anthropic/claude-test","providerID":"anthropic","modelID":"claude-test","name":"Claude Test",
		 "protocol":"anthropic-messages","available":true,
		 "capabilities":{"tools":true,"input":["text"],"output":["text"]},
		 "limits":{"context":200000,"input":200000,"output":64000},
		 "variants":[{"id":"low","settings":{"reasoningEffort":"low"}},
		             {"id":"high","settings":{"reasoningEffort":"high"}}]}],"diagnostics":[]}`)
	h.fake.setRoute("PATCH", "/api/v1/sessions/"+wireSession, 200, `{"id":"`+wireSession+`",
		"workspaceID":"`+wireWorkspace+`","directory":"/repo","title":"Session Wire test",
		"status":"idle","created":5,"updated":6,"agent":"build","model":"anthropic/claude-test#high"}`)
	h.d.mu.Lock()
	h.d.models = nil
	h.d.modelsTried = nil
	h.d.mu.Unlock()
	h.d.wireComposerSources()
	deadline := time.Now().Add(10 * time.Second)
	for {
		h.tt.Frame()
		h.d.mu.Lock()
		options := append([]ModelOption(nil), h.d.models...)
		h.d.mu.Unlock()
		if len(options) == 1 && len(options[0].Levels) == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the model picker never received the variants: %+v", options)
		}
		time.Sleep(5 * time.Millisecond)
	}

	clickLabelled(t, h.tt, "Model: ")
	if err := h.tt.Click("Claude Test"); err != nil {
		t.Fatalf("choose the model: %v", err)
	}
	h.tt.Frame()
	// The model list stays open for the effort slider: dragging to its end
	// applies the highest level.
	slider, ok := h.tt.Find("Adjust reasoning effort")
	if !ok {
		t.Fatalf("the effort slider is not shown: %q", h.tt.Texts())
	}
	h.tt.ClickAt(slider.X+slider.W-2, slider.Y+slider.H/2)
	h.tt.Frame()
	if body := h.fake.lastPost("/" + wireSession); !strings.Contains(body, `"model":"anthropic/claude-test#high"`) {
		t.Fatalf("session model update = %q, want the level reference", body)
	}
	if recent := h.d.composerStore.recent; len(recent) == 0 || recent[0] != "anthropic/claude-test#high" {
		t.Errorf("remembered selections = %v, want the level kept", recent)
	}
}

// The composer's bottom line carries no agent dropdown and no current-agent
// indicator at any width: only attach sits on the left, and no control
// announces or displays an agent profile.
func TestComposerActionRowHasNoAgentPickerOrIndicator(t *testing.T) {
	h := newComposerHarness()
	tt := ui.NewTester(func(c *ui.Context) { h.c.view(c, 16) }, 760, 440)
	for _, width := range []float32{760, 320} {
		tt.SetSize(int(width), 440)
		tt.Frame()
		for _, info := range tt.AccessAll() {
			if info.Bounds.W <= 0 {
				continue
			}
			if strings.HasPrefix(info.Name, "Agent:") || strings.HasPrefix(info.Name, "智能体：") {
				t.Fatalf("width %.0f still announces an agent picker: %q", width, info.Name)
			}
			if (info.Role == ui.RoleButton || info.Role == ui.RoleMenuButton) && (info.Name == "Build" || info.Name == "Plan") {
				t.Fatalf("width %.0f still shows an agent chip: %q", width, info.Name)
			}
		}
		attach, ok := tt.AccessByRole(ui.RoleButton, "Add attachment")
		if !ok || attach.Bounds.W <= 0 {
			t.Fatalf("width %.0f: the attach button is missing: %+v", width, tt.AccessAll())
		}
		// Every other button sharing attach's row sits strictly to its right;
		// nothing follows attach on the left side of the spacer.
		modelFound := false
		for _, info := range tt.AccessAll() {
			if info.Bounds.W <= 0 || (info.Role != ui.RoleButton && info.Role != ui.RoleMenuButton) {
				continue
			}
			if strings.HasPrefix(info.Name, "Model:") {
				modelFound = true
				if info.Bounds.X <= attach.Bounds.X {
					t.Errorf("model chip sits left of attach at width %.0f: %+v vs %+v", width, info.Bounds, attach.Bounds)
				}
			}
		}
		if !modelFound {
			t.Errorf("width %.0f: model picker missing from the action row", width)
		}
	}
}

// A send with nowhere to go leaves the draft alone: nothing is dropped
// silently and the buttons do not stick disabled.
func TestComposerNoTargetKeepsDraft(t *testing.T) {
	h := newComposerHarness()
	h.canSend = false
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("a prompt for the next session")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(h.sent) != 0 {
		t.Fatalf("a target-less send posted %+v", h.sent)
	}
	if got := h.c.prompt(); got != "a prompt for the next session" {
		t.Fatalf("draft = %q, want it kept for the next session", got)
	}
	if send, ok := tt.AccessByRole(ui.RoleButton, "Send"); !ok || !send.Disabled {
		t.Errorf("Send is not disabled without a target: %+v (found %v)", send, ok)
	}
}

// Reset drops the composer's own state — the attachments, the pickers, the
// recall walk: the draft text and model pick travel with the workspace
// instead.
func TestComposerResetDropsItsOwnState(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("a draft nobody may keep")

	// The workspace changes; the composer resets.
	h.c.Reset()
	tt.Frame()
	if h.c.prompt() != "" || len(h.c.attachments) != 0 {
		t.Fatalf("reset left %q and %v", h.c.prompt(), h.c.attachments)
	}
}

// Enter during an input-method composition never sends; the Enter after
// the composition does. MyGo consumes composition Enter before OnTextKey.
func TestComposerIMESafety(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Compose("にほん", 3)
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(h.sent) != 0 {
		t.Fatalf("Enter during composition sent %+v", h.sent)
	}
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("hello")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(h.sent) != 1 || h.sent[0].text != "hello" {
		t.Fatalf("sent = %+v, want the composed-then-typed text", h.sent)
	}
}

// Esc closes the command menu and keeps the draft's command word; a draft
// change reopens the menu; a bare Esc outside the menu is left for the
// shell's stop shortcut.
func TestComposerEscapeClosesTheSlashMenu(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("/")
	tt.Frame()
	if !tt.HasText("/review") {
		t.Fatalf("the slash panel is missing: %q", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if tt.HasText("/review") {
		t.Errorf("Esc did not close the slash panel: %q", tt.Texts())
	}
	if got := h.c.prompt(); got != "/" {
		t.Fatalf("draft = %q, want the command word kept", got)
	}
	// A draft change reopens the panel on the new word.
	tt.Type("rev")
	tt.Frame()
	if !tt.HasText("/review") {
		t.Errorf("the panel did not reopen on the new word: %q", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if tt.HasText("/review") {
		t.Errorf("the panel stayed open after Esc")
	}
	// With the menu closed, Enter sends the raw draft and Esc consumed
	// nothing of the composer's own.
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(h.sent) != 1 || h.sent[0].text != "/rev" {
		t.Fatalf("sent = %+v, want the raw command word", h.sent)
	}
	if h.stopped != 0 {
		t.Fatalf("stop clicks = %d, want 0", h.stopped)
	}
}

// The placeholder follows the session: a fresh one introduces the composer,
// a session with history asks for follow-up changes, and a running one asks
// for queued follow-ups.
func TestComposerPlaceholderFollowsTheSession(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	tt.Frame()
	if got := composerEditor(t, tt).Placeholder; got != "Ask Artemis anything, / for commands" {
		t.Errorf("fresh placeholder = %q", got)
	}
	h.c.history = true
	tt.Frame()
	if got := composerEditor(t, tt).Placeholder; got != "Ask for follow-up changes" {
		t.Errorf("follow-up placeholder = %q", got)
	}
	h.c.running = true
	tt.Frame()
	if got := composerEditor(t, tt).Placeholder; got != "Keep typing to queue follow-up changes" {
		t.Errorf("running placeholder = %q", got)
	}
}

// composerEditor finds the composer's editor in the accessibility tree.
func composerEditor(t *testing.T, tt *ui.Tester) ui.AccessInfo {
	t.Helper()
	for _, info := range tt.AccessAll() {
		if info.Name == "Message the agent…" {
			return info
		}
	}
	t.Fatalf("the composer editor is missing: %q", tt.Texts())
	return ui.AccessInfo{}
}

// A bare Esc anywhere in the window stops the running execution; the
// reference gives Esc-stop to the whole window, and overlays take their own
// Esc first.
func TestShellEscapeStopsTheRun(t *testing.T) {
	h := newDesktopHarnessFull(t, wireBusySessionSync(), "", "")
	tt := h.tt
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	deadline := time.Now().Add(10 * time.Second)
	for h.fake.postHits("/interrupt") == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("Esc did not stop the run: %q", tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
		tt.Frame()
	}
}

// The composer shell follows the reference's measured geometry: the editor
// rests 40 DIP tall and the shell keeps 12 DIP between it and the action
// row.
func TestComposerShellGeometry(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	tt.Frame()
	editor := composerEditor(t, tt)
	if got := editor.Bounds.H; got < 39.5 || got > 40.5 {
		t.Errorf("the resting editor is %.1f DIP tall, want 40", got)
	}
	row, ok := tt.Find("Add attachment")
	if !ok {
		t.Fatalf("the action row is missing: %q", tt.Texts())
	}
	if got := row.Y - (editor.Bounds.Y + editor.Bounds.H); got < 11.5 || got > 12.5 {
		t.Errorf("the editor sits %.1f DIP above the action row, want 12", got)
	}
}

// An empty draft's Up pulls the newest recorded prompt in and walks older;
// Down returns, and Down past the newest gives the empty draft back. An
// edit ends the walk.
func TestComposerHistoryRecall(t *testing.T) {
	h := newComposerHarness()
	entries := []string{"first prompt", "second prompt"}
	h.c.actions.History = func() []string { return entries }
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}

	tt.Key(0, ui.KeyUp)
	tt.Frame()
	if got := h.c.prompt(); got != "second prompt" {
		t.Fatalf("draft = %q, want the newest prompt recalled", got)
	}
	tt.Key(0, ui.KeyUp)
	tt.Frame()
	if got := h.c.prompt(); got != "first prompt" {
		t.Fatalf("draft = %q, want the older prompt", got)
	}
	// The oldest stays; the caret does not jump either.
	tt.Key(0, ui.KeyUp)
	tt.Frame()
	if got := h.c.prompt(); got != "first prompt" {
		t.Fatalf("draft = %q, want the walk held at the oldest", got)
	}
	tt.Key(0, ui.KeyDown)
	tt.Frame()
	if got := h.c.prompt(); got != "second prompt" {
		t.Fatalf("draft = %q, want the walk back to the newest", got)
	}
	tt.Key(0, ui.KeyDown)
	tt.Frame()
	if got := h.c.prompt(); got != "" {
		t.Fatalf("draft = %q, want the walk to end with the empty draft", got)
	}

	// An edit ends the walk: Up moves the caret instead of recalling.
	tt.Type("typed over the recall")
	tt.Frame()
	tt.Key(0, ui.KeyUp)
	tt.Frame()
	if got := h.c.prompt(); !strings.HasPrefix(got, "typed over the recall") {
		t.Fatalf("draft = %q, want the edit kept and no recall", got)
	}
	if h.c.histIndex != -1 {
		t.Fatalf("histIndex = %d, want the walk over", h.c.histIndex)
	}
}

// A recalled prompt rests the caret at its end, ready to be extended: the
// walk starts from an empty draft, whose app-set text would leave the
// caret at 0, and walking back to a longer prompt would leave it mid-text.
// Typing right after the recall shows where the caret rests.
func TestComposerHistoryRecallRestsTheCaretAtTheEnd(t *testing.T) {
	h := newComposerHarness()
	entries := []string{"first prompt", "second prompt with more words"}
	h.c.actions.History = func() []string { return entries }
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}

	// The first recall pulls the newest prompt in, and the caret follows.
	tt.Key(0, ui.KeyUp)
	tt.Frame()
	if got := h.c.prompt(); got != "second prompt with more words" {
		t.Fatalf("draft = %q, want the newest prompt recalled", got)
	}
	tt.Type("x")
	tt.Frame()
	if got := h.c.prompt(); got != "second prompt with more wordsx" {
		t.Fatalf("draft = %q, want the recalled prompt extended at its end", got)
	}

	// The edit ended the walk; an empty draft recalls again. Up twice
	// walks to the oldest prompt, and Down returns to the newest, longer
	// than the one the walk held — the caret follows it too.
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Key(0, ui.KeyBackspace)
	tt.Frame()
	tt.Key(0, ui.KeyUp)
	tt.Frame()
	if got := h.c.prompt(); got != "second prompt with more words" {
		t.Fatalf("draft = %q, want the newest prompt recalled again", got)
	}
	tt.Key(0, ui.KeyUp)
	tt.Frame()
	if got := h.c.prompt(); got != "first prompt" {
		t.Fatalf("draft = %q, want the oldest prompt", got)
	}
	tt.Key(0, ui.KeyDown)
	tt.Frame()
	if got := h.c.prompt(); got != "second prompt with more words" {
		t.Fatalf("draft = %q, want the walk back to the newest", got)
	}
	tt.Type("x")
	tt.Frame()
	if got := h.c.prompt(); got != "second prompt with more wordsx" {
		t.Fatalf("draft = %q, want the recalled prompt extended at its end", got)
	}
}

// Choosing a slash command rests the caret after the filled token, ready
// for its arguments: the app-set draft would leave the caret where the
// filter word held it, in the middle of "/test ". Typing right after the
// choice shows where the caret rests.
func TestComposerSlashChoiceRestsTheCaretAtTheEnd(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("/")
	tt.Frame()
	if !tt.HasText("/test") {
		t.Fatalf("the rows are missing: %q", tt.Texts())
	}
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if got := h.c.prompt(); got != "/test " {
		t.Fatalf("draft = %q, want the highlighted command chosen", got)
	}
	tt.Type("x")
	tt.Frame()
	if got := h.c.prompt(); got != "/test x" {
		t.Fatalf("draft = %q, want the choice extended after the command word", got)
	}
}

// A recorded history collapses a consecutive repeat and stays inside the
// newest 30.
func TestComposerRecordPromptCollapsesAndCaps(t *testing.T) {
	h := newDesktopHarness(t)
	record := func(text string) { h.d.recordPrompt(wireWorkspace, text) }
	record("first")
	record("first")
	record("second")
	// Alternating texts never repeat consecutively, so the cap has to
	// retire the oldest on its own.
	for i := 0; i < promptHistoryLimit+5; i++ {
		if i%2 == 0 {
			record("even filler")
		} else {
			record("odd filler")
		}
	}
	entries := h.d.composerHistory()
	if len(entries) != promptHistoryLimit {
		t.Fatalf("history length = %d, want the %d cap", len(entries), promptHistoryLimit)
	}
	if got := entries[len(entries)-1]; got != "even filler" {
		t.Errorf("newest = %q, want the last prompt", got)
	}
	for _, entry := range entries {
		if entry == "second" {
			t.Errorf("the oldest prompt survived beyond the cap")
			break
		}
	}
	if got := h.d.composerHistory(); len(got) > 1 && got[len(got)-2] == got[len(got)-1] {
		t.Errorf("a consecutive repeat stayed in the history: %v", got[len(got)-2:])
	}
}

// An ideographic comma typed into an empty draft becomes the slash trigger;
// one exposed by an edit does not.
func TestComposerIdeographicCommaOpensTheSlashMenu(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("、")
	tt.Frame()
	if !tt.HasText("/review") {
		t.Fatalf("the comma did not open the slash panel: %q", tt.Texts())
	}
	if got := h.c.prompt(); got != "/" {
		t.Fatalf("draft = %q, want the comma rewritten to the trigger", got)
	}

	// A comma that only an edit exposed stays text.
	h.c.Reset()
	tt.Frame()
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("re-focus the composer: %v", err)
	}
	tt.Type("hi")
	tt.Type("、you")
	tt.Frame()
	if tt.HasText("/review") {
		t.Errorf("a mid-draft comma opened the slash panel")
	}
	if got := h.c.prompt(); got != "hi、you" {
		t.Fatalf("draft = %q, want the comma kept as text", got)
	}
}

// readComposerStore reads the desktop's composer store file, waiting for
// the off-thread write.
func readComposerStore(t *testing.T, path string) composerStoreDocument {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			var document composerStoreDocument
			if err := json.Unmarshal(data, &document); err != nil {
				t.Fatalf("parse the composer store: %v", err)
			}
			if document.Version != composerStoreVersion {
				t.Fatalf("store version = %d, want %d", document.Version, composerStoreVersion)
			}
			return document
		}
		if !time.Now().After(deadline) {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		t.Fatalf("the composer store never reached %s", path)
	}
}

// A typed draft reaches the store through the view's debounced write.
func TestComposerDraftFlushesToTheStore(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("a draft worth keeping")
	tt.Frame()
	tt.Advance(draftFlushDelay)
	tt.Frame()

	document := readComposerStore(t, h.d.composerStorePath)
	saved, ok := document.Drafts[wireWorkspace]
	if !ok {
		t.Fatalf("the store holds no draft for the workspace: %+v", document.Drafts)
	}
	if saved.Text != "a draft worth keeping" {
		t.Fatalf("saved draft = %q", saved.Text)
	}
}

// A draft follows its workspace: another session of the same workspace
// opens with the text still in the composer.
func TestComposerDraftCarriesAcrossSessionsInAWorkspace(t *testing.T) {
	second := "ses_0192f3a0-7b1c-7d2e-8f3a-123456789def"
	h := newDesktopHarness(t)
	h.fake.setSync(second, strings.ReplaceAll(wireSessionSync(), wireSession, second))
	tt := h.tt
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("carried text")
	tt.Frame()

	h.d.selectSession(second)
	tt.Frame()
	if got := h.d.composer.prompt(); got != "carried text" {
		t.Fatalf("draft = %q, want it carried across the workspace's sessions", got)
	}

	// Another workspace's draft does not take it along.
	h.d.startDraft(wireWorkspace)
	tt.Frame()
	// The draft page reopens the workspace's own draft: the same text.
	if got := h.d.composer.prompt(); got != "carried text" {
		t.Fatalf("draft page draft = %q, want the workspace's draft", got)
	}
}

// A restart restores the store: a draft page opens with the saved text and
// model pick.
func TestComposerDraftRestoresFromTheStore(t *testing.T) {
	h := newDesktopHarness(t)
	fixture := t.TempDir() + "/composer.json"
	body := `{"version":1,"drafts":{"` + wireWorkspace + `":{"text":"restored draft","model":"anthropic/claude-test#high"}}}`
	if err := os.WriteFile(fixture, []byte(body), 0o600); err != nil {
		t.Fatalf("write the store fixture: %v", err)
	}
	h.d.composerStore = loadComposerStore(fixture)

	h.d.startDraft(wireWorkspace)
	h.tt.Frame()
	if got := h.d.composer.prompt(); got != "restored draft" {
		t.Fatalf("draft = %q, want the store's draft restored", got)
	}
	if got := h.d.composer.model; got != "anthropic/claude-test#high" {
		t.Fatalf("model pick = %q, want the store's pick restored", got)
	}
	// The recall reads the store's history for the workspace.
	h.d.composerStore.history[wireWorkspace] = []string{"recorded prompt"}
	h.d.composer.model = ""
	h.d.composer.setPrompt("")
	h.tt.Frame()
	if got := h.d.composerHistory(); len(got) != 1 || got[0] != "recorded prompt" {
		t.Fatalf("history = %v, want the store's recorded prompt", got)
	}
}

// The command panel's keys walk its rows: Down and Up move the highlight
// with clamps at the ends, Enter and Tab take the highlighted row, and the
// best match is preselected from the start.
func TestComposerSlashKeyboardSelection(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	// The empty filter preselects the first row: the first command.
	tt.Type("/")
	tt.Frame()
	if !tt.HasText("/test") {
		t.Fatalf("the rows are missing: %q", tt.Texts())
	}
	// Down moves the highlight; Enter takes it and fills the word.
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if got := h.c.prompt(); got != "/test " {
		t.Fatalf("draft = %q, want the highlighted command chosen", got)
	}
	// A fresh panel preselects again, and Up clamps at the top.
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("/")
	tt.Frame()
	tt.Key(0, ui.KeyUp)
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if got := h.c.prompt(); got != "/review " {
		t.Fatalf("draft = %q, want the clamped first row chosen", got)
	}
	// Tab takes the highlighted row too.
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("/")
	tt.Frame()
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	if got := h.c.prompt(); got != "/test " {
		t.Fatalf("draft = %q, want Tab choosing the highlighted row", got)
	}
}

// The panel scores the filter: an ID prefix outranks a title substring, so
// the best match heads the list and is what Enter takes.
func TestComposerSlashScoresTheFilter(t *testing.T) {
	h := newComposerHarness()
	h.commands = []SlashCommand{
		{ID: "plan", Title: "Run the planner"},
		{ID: "test", Title: "Run the tests"},
	}
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("/t")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	// "t" prefixes "test"'s ID but only sits inside the planner's title,
	// so the test command is the preselected best match.
	if got := h.c.prompt(); got != "/test " {
		t.Fatalf("draft = %q, want the ID prefix match chosen", got)
	}
}

// Agent switching is a local slash command, never an agent-profile row: the
// panel has no AGENTS section and no agent-profile row for Build or Plan;
// /plan and /build live in Commands as Run actions that switch and clear the
// typed trigger without inserting a command token or sending a prompt.
func TestComposerSlashUsesLocalAgentCommandsNotAgentRows(t *testing.T) {
	h := newComposerHarness()
	var ran []string
	h.actions = []SlashCommand{
		{ID: "plan", Title: "plan", Description: "Switch to Plan agent", Run: func() { ran = append(ran, "plan") }},
		{ID: "build", Title: "build", Description: "Switch to Build agent", Run: func() { ran = append(ran, "build") }},
	}
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("/")
	tt.Frame()
	if tt.HasText("AGENTS") || tt.HasText("No matching agents") {
		t.Fatalf("the panel still shows an agents section: %q", tt.Texts())
	}
	if tt.HasText("Reads and plans without changing files.") {
		t.Fatalf("an agent profile row is still listed: %q", tt.Texts())
	}
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("/pl")
	tt.Frame()
	if err := tt.Click("/plan"); err != nil {
		t.Fatalf("the /plan command row is not clickable: %v", err)
	}
	tt.Frame()
	if len(ran) != 1 || ran[0] != "plan" {
		t.Fatalf("/plan runs = %v, want [plan]", ran)
	}
	if got := h.c.prompt(); got != "" {
		t.Fatalf("draft = %q, want the /plan filter cleared", got)
	}
	if len(h.sent) != 0 {
		t.Fatalf("/plan sent a prompt: %+v", h.sent)
	}
}

// A filter with no matches shows the empty state, and Enter still sends the
// raw word for the server to judge.
func TestComposerSlashEmptyState(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("/zzz")
	tt.Frame()
	if !tt.HasText("No matching commands") {
		t.Fatalf("the empty state is missing: %q", tt.Texts())
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(h.sent) != 1 || h.sent[0].text != "/zzz" {
		t.Fatalf("sent = %+v, want the raw word sent", h.sent)
	}
}

// A workspace whose command catalog is still arriving shows the loading
// row, and the panel's keys keep the caret in place.
func TestComposerSlashLoadingState(t *testing.T) {
	h := newComposerHarness()
	h.c.actions.Commands = nil // no rows yet: the fetch is in flight
	h.c.actions.CommandsLoading = func() bool { return true }
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("/")
	tt.Frame()
	if !tt.HasText("Loading commands…") {
		t.Fatalf("the loading row is missing: %q", tt.Texts())
	}
	tt.Key(0, ui.KeyDown)
	tt.Frame()
	if got := h.c.prompt(); got != "/" {
		t.Fatalf("draft = %q, want the caret held while the panel shows", got)
	}
}

// The panel lists the workspace's skills under their own section after
// the commands, and choosing one fills the draft with the
// `$<ID>` token the model activates through the skill tool.
func TestComposerSlashSkillsSection(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("/go")
	tt.Frame()
	if !tt.HasText("SKILLS") {
		t.Fatalf("the skills section is missing: %q", tt.Texts())
	}
	if !tt.HasText("Check the diff conventions") {
		t.Errorf("the skill rows lack their description: %q", tt.Texts())
	}
	if err := tt.Click("$go-review"); err != nil {
		t.Fatalf("the skill row is not clickable: %v", err)
	}
	tt.Frame()
	if got := h.c.prompt(); got != "$go-review " {
		t.Fatalf("draft = %q, want the skill token filled in", got)
	}
}

// A skill catalog still arriving shows the skills section's loading row
// while the other sections list theirs.
func TestComposerSlashSkillsLoading(t *testing.T) {
	h := newComposerHarness()
	h.c.actions.Skills = nil // no rows yet: the fetch is in flight
	h.c.actions.SkillsLoading = func() bool { return true }
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("/")
	tt.Frame()
	if !tt.HasText("Loading skills…") {
		t.Fatalf("the skills loading row is missing: %q", tt.Texts())
	}
	if !tt.HasText("/review") {
		t.Errorf("the commands section vanished behind the skills fetch: %q", tt.Texts())
	}
}

// A workspace with no command definitions says so instead of showing an
// empty section, as the reference's unavailable state does.
func TestComposerSlashEmptyCatalogSaysSo(t *testing.T) {
	h := newComposerHarness()
	h.c.actions.Commands = func() []SlashCommand { return nil }
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("/")
	tt.Frame()
	if !tt.HasText("No commands are defined for this workspace") {
		t.Fatalf("the unavailable state is missing: %q", tt.Texts())
	}
	if tt.HasText("No matching commands") {
		t.Errorf("an empty catalog read as a filtered-out one: %q", tt.Texts())
	}
}

// The panel floats above the composer, as the reference's portal layer
// does: opening it leaves the editor where it was — no layout squeeze —
// and its bottom edge holds one 4px gap over the input surface's top,
// with the sections covering the message area. An idle session keeps the
// queue sheet out of the way, so the anchor is the input surface itself.
func TestShellSlashPanelFloatsOverTheComposer(t *testing.T) {
	h := newDesktopHarnessWith(t, wireManyMessagesSync(1))
	h.fake.setCommands(wireWorkspace,
		`{"items":[{"id":"review","description":"Review the working tree"}]}`)
	h.fake.setSkills(wireWorkspace,
		`{"items":[{"id":"go-review","description":"Check the diff conventions"}]}`)
	forgetShownSession(h.d)
	forgetFetchedCommands(h.d)
	forgetFetchedSkills(h.d)
	h.d.selectSession(wireSession)
	tt := h.tt
	deadline := time.Now().Add(5 * time.Second)
	for {
		tt.Frame()
		if src := h.d.commandsSource(); len(src) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the workspace commands never arrived")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Frame()
	closed := composerEditor(t, tt).Bounds
	tt.Type("/")
	tt.Frame()
	overlaySettle(tt)
	open := composerEditor(t, tt).Bounds
	if diff := open.Y - closed.Y; diff < -0.5 || diff > 0.5 {
		t.Fatalf("the panel moved the editor %.1f DIP, want it floating in place", diff)
	}
	hint, ok := tt.Find("Type to search commands or skills")
	if !ok {
		t.Fatalf("the panel's hint row is missing: %q", tt.Texts())
	}
	// The well pads the editor by 12 and the gap is 4, so the panel's
	// bottom rests 16 DIP over the editor's top.
	gap := open.Y - (hint.Y + hint.H)
	if gap < 14.5 || gap > 17.5 {
		t.Errorf("the panel sits %.1f DIP over the editor, want the 4px gap", gap)
	}
	if header, ok := tt.Find("COMMANDS"); ok && header.Y >= open.Y {
		t.Errorf("the panel does not cover the message area above the composer")
	}
	if !tt.HasText("$go-review") {
		t.Errorf("the workspace skills never reached the panel: %q", tt.Texts())
	}
}

// The toolbar's context ring shows once the session has measured usage, and
// its card reads the share and the last turn's breakdown.
func TestComposerContextRingAndCard(t *testing.T) {
	h := newComposerHarness()
	levels := []clientui.ModelOption{{
		Reference: "openai/gpt-test", Title: "GPT Test", Levels: []string{"low", "high"},
		Context: 1000,
	}}
	h.models = levels
	h.c.actions.ContextUsage = func() clientui.ContextUsageInfo {
		return clientui.ContextUsageInfo{
			Used: 360, Limit: 1000,
			Last: &clientui.UsageSnapshot{
				Input: 300, Output: 60, Reasoning: 20, CacheRead: 270,
			},
		}
	}
	tt := h.tester(t)
	tt.Frame()
	// The ring is the toolbar's context control, its name carrying the
	// share.
	if _, ok := tt.Access("Context: 36.0%"); !ok {
		t.Fatalf("the context ring is missing: %q", tt.Texts())
	}
	if err := tt.Click("Context: 36.0%"); err != nil {
		t.Fatalf("the ring is not clickable: %v", err)
	}
	tt.Frame()
	if !tt.HasText("36.0%") || !tt.HasText("360 / 1.0k") {
		t.Fatalf("the card lost its share: %q", tt.Texts())
	}
	// The breakdown names the last turn's parts, and the cache hit rate
	// rides its own row.
	if !tt.HasText("Input") || !tt.HasText("Output") || !tt.HasText("Reasoning") {
		t.Errorf("the card lost the breakdown: %q", tt.Texts())
	}
	if !tt.HasText("90.0%") {
		t.Errorf("the cache hit rate row is missing: %q", tt.Texts())
	}
	// A turn with no usage and no window shows nothing.
	h.c.actions.ContextUsage = func() clientui.ContextUsageInfo { return clientui.ContextUsageInfo{} }
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if _, ok := tt.Access("Context: 36.0%"); ok {
		t.Errorf("an unmeasured session still shows the ring")
	}
}

// The model chip names the level beside the model, and the chip's popover
// alone carries the effort control.
func TestComposerModelMeter(t *testing.T) {
	h := newComposerHarness()
	h.liveModel = "anthropic/claude-test#high"
	tt := h.tester(t)
	tt.Frame()
	if !hasLabelled(tt, "Model: Claude Test · High") {
		t.Fatalf("the chip lost its value: %q", tt.Texts())
	}
	if _, ok := tt.Access("Adjust reasoning effort"); ok {
		t.Errorf("the chip leaked the slider's label")
	}
}

// The provider row is the panel's first row: it names the provider the
// panel browses, its flyout lists every provider with a check on the
// browsed one, and a choice there switches the model list to that provider.
func TestComposerModelProviderFlyout(t *testing.T) {
	h := newComposerHarness()
	h.models = []ModelOption{
		{Reference: "openai/gpt-test", Title: "GPT Test", ProviderID: "openai"},
		{Reference: "anthropic/claude-test", Title: "Claude Test", ProviderID: "anthropic"},
	}
	h.c.actions.ProviderTitle = func(id string) string {
		if id == "anthropic" {
			return "Anthropic"
		}
		return id
	}
	tt := h.tester(t)
	tt.Frame()
	clickLabelled(t, tt, "Model: ")
	// The row names the browsed provider — the catalog's first with no
	// selection.
	if !tt.HasText("Provider: openai") {
		t.Fatalf("the provider row is missing: %q", tt.Texts())
	}
	if err := tt.Click("Provider: openai"); err != nil {
		t.Fatalf("open the provider flyout: %v", err)
	}
	tt.Frame()
	if !tt.HasText("GPT Test") || !tt.HasText("Anthropic") {
		t.Fatalf("the flyout is missing the providers: %q", tt.Texts())
	}
	if err := tt.Click("Anthropic"); err != nil {
		t.Fatalf("browse the provider: %v", err)
	}
	tt.Frame()
	// The row shows the browsed provider and the list switched to it.
	if !tt.HasText("Provider: Anthropic") {
		t.Fatalf("the row does not follow the choice: %q", tt.Texts())
	}
	if !tt.HasText("Claude Test") || tt.HasText("GPT Test") {
		t.Fatalf("the list did not switch to the provider: %q", tt.Texts())
	}
}

// A single-provider catalog keeps the provider row and its flyout: the
// reference never drops to a bare model list.
func TestComposerModelSingleProviderKeepsItsRow(t *testing.T) {
	h := newComposerHarness()
	h.models = []ModelOption{
		{Reference: "openai/gpt-test", Title: "GPT Test", ProviderID: "openai"},
	}
	tt := h.tester(t)
	tt.Frame()
	clickLabelled(t, tt, "Model: ")
	tt.Frame()
	if !tt.HasText("Provider: openai") {
		t.Fatalf("the provider row is missing: %q", tt.Texts())
	}
	if err := tt.Click("Provider: openai"); err != nil {
		t.Fatalf("open the provider flyout: %v", err)
	}
	tt.Frame()
	if !tt.HasText("GPT Test") {
		t.Fatalf("the flyout does not list the provider: %q", tt.Texts())
	}
}

// The effort cycle walks the model's levels and wraps through its default.
func TestComposerCycleEffort(t *testing.T) {
	h := newComposerHarness()
	h.liveModel = "anthropic/claude-test"
	if next := clientui.NextEffortLevel(h.models, h.liveModel); next != "anthropic/claude-test#low" {
		t.Fatalf("next = %q, want the first level", next)
	}
	if next := clientui.NextEffortLevel(h.models, "anthropic/claude-test#low"); next != "anthropic/claude-test#high" {
		t.Fatalf("next = %q, want the next level", next)
	}
	if next := clientui.NextEffortLevel(h.models, "anthropic/claude-test#high"); next != "anthropic/claude-test" {
		t.Fatalf("next = %q, want the wrap to the default", next)
	}
	// The cycle applies through the shell, as the picker does. It runs
	// before the levelless fixture replaces the catalog below.
	tt := h.tester(t)
	tt.Frame()
	h.c.cycleEffort()
	tt.Frame()
	if len(h.modelSet) != 1 || h.modelSet[0] != "anthropic/claude-test#low" {
		t.Fatalf("applied = %v, want the cycled level", h.modelSet)
	}

	// A levelless model stays.
	h.models = []ModelOption{{Reference: "openai/gpt-plain", Title: "Plain"}}
	if next := clientui.NextEffortLevel(h.models, "openai/gpt-plain"); next != "" {
		t.Fatalf("next = %q, want no cycle", next)
	}
}

// The toolbar's shortcuts open the model picker and cycle the effort,
// wherever the focus is.
func TestComposerToolbarShortcuts(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setModels(`{"models":[{"id":"openai/gpt-test","providerID":"openai","modelID":"gpt-test","name":"GPT Test","protocol":"openai_chat","available":true,
		"capabilities":{"tools":true,"input":["text"],"output":["text"]},
		"limits":{"context":4096,"input":4096,"output":1024},
		"variants":[{"id":"low","settings":{"reasoningEffort":"low"}},{"id":"high","settings":{"reasoningEffort":"high"}}]}],"diagnostics":[]}`)
	forgetFetchedModels(h.d)
	h.d.wireComposerSources()
	tt := h.tt
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return hasLabelled(tt, "Model: GPT Test")
	}, "the model catalog")

	// Cmd+M opens the picker with the focus elsewhere.
	tt.Key(ui.Cmd, ui.KeyM)
	tt.Frame()
	if _, ok := tt.Access("Search models…"); !ok {
		t.Fatalf("Cmd+M never opened the model picker: %q", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	// Cmd+T cycles the level through the shell.
	tt.Key(ui.Cmd, ui.KeyT)
	tt.Frame()
	if body := h.fake.lastPost("/" + wireSession); !strings.Contains(body, `"model":"openai/gpt-test#low"`) {
		t.Fatalf("Cmd+T applied %q", body)
	}
}

// The composer's token paints its badge: the label's ink is the skill
// token color and the glyph's ink stands left of it, so the display reads
// the reference's colored mention and not plain text.
func TestComposerTokenPaintsTheBadge(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	h.c.setPrompt("$go-review fix it")
	tt.Frame()
	editor, ok := tt.Access("Message the agent…")
	if !ok {
		t.Fatalf("the editor is missing: %q", tt.Texts())
	}
	box := editor.Bounds
	skill := clientui.SkillTokenColor(false)
	img := tt.Image()
	ink, words := false, false
	for y := int(box.Y); y < int(box.Y+box.H); y++ {
		for x := int(box.X); x < int(box.X+box.W); x++ {
			c := img.RGBAAt(x, y)
			if near(c.R, skill.R, 30) && near(c.G, skill.G, 30) && near(c.B, skill.B, 30) {
				ink = true
			}
			// The plain text ink: the near-black of the theme's text.
			if c.R < 80 && c.G < 80 && c.B < 80 {
				words = true
			}
		}
	}
	if !ink {
		t.Fatal("no skill-colored ink in the editor: the badge did not paint")
	}
	if !words {
		t.Fatal("no plain text ink in the editor")
	}
}

// near reports whether two color channels are within slack.
func near(a, b, slack uint8) bool {
	d := int(a) - int(b)
	return d >= -int(slack) && d <= int(slack)
}

// Reopening the slash panel after outside-click or Esc dismissal and a
// non-slash draft change works on the very next "/" word.
func TestSlashReopensAfterOutsideDismissAndEditorClick(t *testing.T) {
	for _, how := range []string{"outside-click", "escape"} {
		t.Run(how, func(t *testing.T) {
			h := newComposerHarness()
			tt := h.tester(t)
			tt.Frame()

			if err := tt.Click("Message the agent…"); err != nil {
				t.Fatalf("focus editor: %v", err)
			}
			tt.Type("/")
			tt.Frame()
			if !tt.HasText("/review") {
				t.Fatalf("slash panel did not open initially: %q", tt.Texts())
			}

			if how == "outside-click" {
				tt.ClickAt(5, 5)
			} else {
				tt.Key(0, ui.KeyEscape)
			}
			for i := 0; i < 3; i++ {
				tt.Frame()
			}
			if tt.HasText("/review") {
				t.Fatal("dismissal did not close the slash panel")
			}

			// Change the draft to non-slash text, then clear it and type "/"
			// again from a fresh editor click.
			tt.Key(ui.Cmd, ui.KeyA)
			tt.Type("plain text")
			tt.Frame()
			tt.Key(ui.Cmd, ui.KeyA)
			tt.Key(0, ui.KeyBackspace)
			tt.Frame()
			if err := tt.Click("Message the agent…"); err != nil {
				t.Fatalf("click editor again: %v", err)
			}
			tt.Frame()
			tt.Type("/")
			for i := 0; i < 3; i++ {
				tt.Frame()
				if !tt.HasText("/review") {
					t.Fatalf("frame %d: slash panel did not reopen after fresh '/': dismissed=%v version=%d prompt=%q", i, h.c.slashDismissed, h.c.slashVersion, h.c.prompt())
				}
			}
		})
	}
}

// A clear and retype of "/" that both land before the next frame still
// counts as a fresh slash trigger because document versions advance.
func TestSlashReopensOnCoalescedClearAndRetype(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	h.c.setPlainText("/")
	tt.Frame()
	h.c.slashDismissed = true
	h.c.slashDoc = h.c.doc
	h.c.slashVersion = h.c.doc.Version()

	// Both edits happen before the next frame runs slashActive.
	h.c.setPlainText("")
	h.c.setPlainText("/")
	tt.Frame()
	if !tt.HasText("/review") {
		t.Fatalf("coalesced clear and retype of '/' left the panel closed")
	}
}
