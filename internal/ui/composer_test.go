package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// composerHarness wires the composer to recording callbacks the tests
// assert against.
type composerHarness struct {
	c        *composer
	sent     []sentPrompt
	stopped  int
	attached []func([]AttachedFile)
	commands []SlashCommand
	agents   []AgentOption
	models   []ModelOption
	modelSet []string
	agentSet []string
	// liveAgent is the session's running profile the picker reads.
	liveAgent string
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
			{ID: "review", Title: "Review the diff"},
			{ID: "test", Title: "Run the tests"},
		},
		agents: []AgentOption{
			{ID: "build", Title: "Build"},
			{ID: "plan", Title: "Plan"},
		},
		models: []ModelOption{
			{Reference: "openai/gpt-test", Title: "GPT Test"},
			{Reference: "anthropic/claude-test", Title: "Claude Test", Levels: []string{"low", "high"}},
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
		Commands:   func() []SlashCommand { return h.commands },
		Agents:     func() []AgentOption { return h.agents },
		Models:     func() []ModelOption { return h.models },
		ApplyModel: func(reference string) { h.modelSet = append(h.modelSet, reference) },
		ApplyAgent: func(agent string) { h.agentSet = append(h.agentSet, agent) },
		Agent:      func() string { return h.liveAgent },
		Model:      func() string { return h.liveModel },
		CanSend:    func() bool { return h.canSend },
	}
	return h
}

func (h *composerHarness) tester(t *testing.T) *ui.Tester {
	t.Helper()
	return ui.NewTester(func(c *ui.Context) { h.c.view(c) }, 760, 220)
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
	if h.c.draft != "" {
		t.Errorf("draft survived the send: %q", h.c.draft)
	}
}

func TestComposerImmediateCompletionDoesNotLatchSending(t *testing.T) {
	h := newComposerHarness()
	h.c.draft = "ship the fix"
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

// While an execution runs, Enter steers and the split button's Queue waits
// for the next execution; Stop interrupts.
func TestComposerSteerQueueStop(t *testing.T) {
	h := newComposerHarness()
	h.c.running = true
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}

	tt.Type("also update the README")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(h.sent) != 1 || h.sent[0].delivery != clientcore.DeliverySteer {
		t.Fatalf("sent = %+v, want one steer item", h.sent)
	}

	tt.Type("and a second pass later")
	tt.Key(ui.Cmd, ui.KeyEnter)
	tt.Frame()
	if len(h.sent) != 2 || h.sent[1].delivery != clientcore.DeliveryQueue {
		t.Fatalf("sent = %+v, want a queued second item", h.sent)
	}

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

// Typing a slash at the start of the draft opens the command menu; choosing
// one fills the draft with the command the server expands.
func TestComposerSlashCommands(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("/")
	tt.Frame()
	if !tt.HasText("Review the diff") {
		t.Fatalf("the slash menu is missing: %q", tt.Texts())
	}
	// Filter to one command.
	tt.Type("rev")
	tt.Frame()
	if tt.HasText("Run the tests") {
		t.Errorf("the filter left the other command in the menu")
	}
	if err := tt.Click("Review the diff"); err != nil {
		t.Fatalf("the command is not clickable: %v", err)
	}
	tt.Frame()
	if h.c.draft != "/review " {
		t.Fatalf("draft = %q, want the command filled in", h.c.draft)
	}
	// The send goes out as the command text the server expands.
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(h.sent) != 1 || h.sent[0].text != "/review" {
		t.Fatalf("sent = %+v, want the command prompt", h.sent)
	}
}

// The model picker lists the catalog once per model and applies the choice to
// the session.
func TestComposerModelPicker(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	tt.Frame()

	clickLabelled(t, tt, "Model: ")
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
}

// The agent picker lists the profiles and applies the choice to the session;
// the display follows the session's live profile, which the applied event
// updates.
func TestComposerAgentPicker(t *testing.T) {
	h := newComposerHarness()
	h.liveAgent = "plan"
	tt := h.tester(t)
	tt.Frame()

	if err := tt.Click("Agent: Plan"); err != nil {
		t.Fatalf("the agent picker is not clickable: %v", err)
	}
	if err := tt.ChooseMenuItem("Build"); err != nil {
		t.Fatalf("choose the profile: %v", err)
	}
	tt.Frame()
	if len(h.agentSet) != 1 || h.agentSet[0] != "build" {
		t.Fatalf("agent applied = %v, want build", h.agentSet)
	}
	// The display reads the session's live profile: once the server's
	// applied event lands, the picker shows it.
	h.liveAgent = "build"
	tt.Frame()
	if got := h.c.agentDisplay(); got != "Build" {
		t.Fatalf("agent display = %q, want the applied Build", got)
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
	if got := h.c.draft; got != "a prompt for the next session" {
		t.Fatalf("draft = %q, want it kept for the next session", got)
	}
	if send, ok := tt.AccessByRole(ui.RoleButton, "Send"); !ok || !send.Disabled {
		t.Errorf("Send is not disabled without a target: %+v (found %v)", send, ok)
	}
}

// A draft is memory-only: switching sessions drops it, and nothing writes
// it anywhere durable.
func TestComposerDraftIsMemoryOnly(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("a draft nobody may keep")

	// The session changes; the composer resets.
	h.c.Reset()
	tt.Frame()
	if h.c.draft != "" || len(h.c.attachments) != 0 {
		t.Fatalf("reset left %q and %v", h.c.draft, h.c.attachments)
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
