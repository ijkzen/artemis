package ui

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// TestSnapshotComposerReview writes every composer state the alignment
// touched — idle, focused draft, slash menu, running stop, running queue —
// in both themes and at 200% text, so one pass covers the visual inspection.
// It writes nothing unless ARTEMIS_UI_SNAPSHOT names an output directory.
func TestSnapshotComposerReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}

	// Idle and focused draft: the fresh placeholder, then the hairline's
	// focused step with text in the editor.
	idle := newDesktopHarness(t)
	tt := idle.tt
	tt.Frame()
	writeSnapshot(t, dir, "composer-idle-light.png", tt)
	tt.SetDark(true)
	tt.Frame()
	writeSnapshot(t, dir, "composer-idle-dark.png", tt)
	tt.SetDark(false)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("fix the failing test")
	tt.Frame()
	writeSnapshot(t, dir, "composer-draft-light.png", tt)

	// The attachment chips at their 48px: one thumbnail chip, one file chip.
	chips := newDesktopHarness(t)
	chips.d.cfg.PickFiles = func() ([]AttachedFile, error) {
		return []AttachedFile{
			{Name: "notes.md"},
			{Name: "shot.png", Thumb: decodeTestBitmap(t, tinyPNG(t))},
		}, nil
	}
	if err := chips.tt.Click("New session"); err != nil {
		t.Fatalf("open a draft: %v", err)
	}
	if err := chips.tt.Click("Add attachment"); err != nil {
		t.Fatalf("attach the chips: %v", err)
	}
	chips.tt.Frame()
	writeSnapshot(t, dir, "composer-attachments-light.png", chips.tt)
	chips.tt.SetDark(true)
	chips.tt.Frame()
	writeSnapshot(t, dir, "composer-attachments-dark.png", chips.tt)

	// The slash menu above the input; the workspace commands ride the
	// fresh-session fetch, and the composer sources feed the agent section.
	slash := newDesktopHarness(t)
	slash.d.wireComposerSources()
	slash.fake.setCommands(wireWorkspace,
		`{"items":[{"id":"review","description":"Review the working tree"}]}`)
	forgetShownSession(slash.d)
	forgetFetchedCommands(slash.d)
	slash.d.selectSession(wireSession)
	for slash.tt.Frame(); len(slash.d.commandsSource()) == 0; {
		slash.tt.Frame()
	}
	if err := slash.tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	slash.tt.Type("/")
	slash.tt.Frame()
	if !slash.tt.HasText("Review the working tree") {
		t.Fatalf("the slash menu never showed: %q", slash.tt.Texts())
	}
	writeSnapshot(t, dir, "composer-slash-light.png", slash.tt)
	slash.tt.SetDark(true)
	slash.tt.Frame()
	writeSnapshot(t, dir, "composer-slash-dark.png", slash.tt)

	// A running session: the empty draft's primary is stop, a typed draft's
	// is a queue message.
	busy := newDesktopHarnessFull(t, wireBusySessionSync(), "", "")
	bt := busy.tt
	bt.Frame()
	writeSnapshot(t, dir, "composer-running-stop-light.png", bt)
	bt.SetDark(true)
	bt.Frame()
	writeSnapshot(t, dir, "composer-running-stop-dark.png", bt)
	bt.SetDark(false)
	if err := bt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	bt.Type("also update the README")
	bt.Frame()
	writeSnapshot(t, dir, "composer-running-queue-light.png", bt)

	// The queue panel: a stop-paused queue with its banner and two rows,
	// then the edit bar an edit-in-progress shows above the input.
	queue := newDesktopHarnessFull(t, withPausedQueue(queueSessionSync(false)), "", "")
	qt := queue.tt
	qt.Frame()
	writeSnapshot(t, dir, "composer-queue-light.png", qt)
	qt.SetDark(true)
	qt.Frame()
	writeSnapshot(t, dir, "composer-queue-dark.png", qt)
	qt.SetDark(false)
	queue.fake.setRoute(http.MethodPost, "/api/v1/sessions/"+wireSession+"/inbox/"+wireUserMsg+"/lock",
		http.StatusNoContent, `{}`)
	if err := qt.Click("Edit"); err != nil {
		t.Fatalf("take the queued edit: %v", err)
	}
	qt.Frame()
	if !qt.HasText("Editing a queued message") {
		t.Fatalf("the queued edit never took: %q", qt.Texts())
	}
	writeSnapshot(t, dir, "composer-queue-edit-light.png", qt)
	qt.SetDark(true)
	qt.Frame()
	writeSnapshot(t, dir, "composer-queue-edit-dark.png", qt)

	// 200% text keeps the shell readable.
	big := newDesktopHarness(t)
	big.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	big.tt.Frame()
	writeSnapshot(t, dir, "composer-text-200.png", big.tt)

	// The context card: a session whose last turn carries usage, the ring
	// opened onto its card.
	usageSync := strings.Replace(wireSessionSync(),
		`"role":"assistant","text":"done: fixed","status":"complete","created":6}`,
		`"role":"assistant","text":"done: fixed","status":"complete","created":6,
		   "usage":{"inputTokens":72000,"outputTokens":8000,"reasoningTokens":2400,
		            "cacheReadTokens":64000,"cacheWriteTokens":1200}}`, 1)
	usageModel := strings.Replace(usageSync, `"model":"openai/gpt-test"`, `"model":"openai/gpt-test#high"`, 1)
	card := newDesktopHarnessFull(t, usageModel, "", "")
	card.fake.setModels(`{"models":[
		{"id":"openai/gpt-test","providerID":"openai","modelID":"gpt-test","name":"GPT Test",
		 "protocol":"openai_chat","available":true,
		 "capabilities":{"tools":true,"input":["text"],"output":["text"]},
		 "limits":{"context":200000,"input":200000,"output":64000},
		 "variants":[{"id":"low","settings":{"reasoningEffort":"low"}},
		             {"id":"high","settings":{"reasoningEffort":"high"}}]}],"diagnostics":[]}`)
	card.d.wireComposerSources()
	// The harness's construction frames consumed the startup fetch's try
	// before this fixture existed; forget the empty catalog the way a
	// fresh launch starts, so the fixture answers the next fetch.
	forgetFetchedModels(card.d)
	awaitPanel(t, card, func(tt *ui.Tester) bool {
		return hasLabelled(tt, "Model: GPT Test · High")
	}, "the metered chip")
	writeSnapshot(t, dir, "composer-meter-light.png", card.tt)
	if err := card.tt.Click("Context: 40.0%"); err != nil {
		t.Fatalf("open the context card: %v", err)
	}
	card.tt.Frame()
	writeSnapshot(t, dir, "composer-context-light.png", card.tt)
	card.tt.SetDark(true)
	card.tt.Frame()
	writeSnapshot(t, dir, "composer-context-dark.png", card.tt)

	// The mention tokens: a draft whose leading token carries its badge —
	// glyph and colored label, no sigil — for a skill and for a command,
	// in both themes.
	token := newDesktopHarness(t)
	token.d.composer.setPrompt("$go-review fix the failing test")
	token.d.composer.focus()
	token.tt.Frame()
	writeSnapshot(t, dir, "composer-token-skill-light.png", token.tt)
	token.tt.SetDark(true)
	token.tt.Frame()
	writeSnapshot(t, dir, "composer-token-skill-dark.png", token.tt)
	token.tt.SetDark(false)
	token.d.composer.setPrompt("/review check the build")
	token.tt.Frame()
	writeSnapshot(t, dir, "composer-token-command-light.png", token.tt)
	token.tt.SetDark(true)
	token.tt.Frame()
	writeSnapshot(t, dir, "composer-token-command-dark.png", token.tt)
}

// TestSnapshotComposerTodoReview writes the todo capsule's three states and
// its open popover — the reference's status row — in both themes, plus the
// 200% capsule and a long list, so one pass covers the visual inspection.
// It writes nothing unless ARTEMIS_UI_SNAPSHOT names an output directory.
func TestSnapshotComposerTodoReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}

	state := func(status string) string {
		return strings.Replace(wireSessionSync(), `"todos": []`, `"todos":`+status, 1)
	}
	pending := `[{"id":"todo_1","content":"Audit the plan","status":"pending"},
	  {"id":"todo_2","content":"Fix the failing test","status":"pending"}]`
	running := `[{"id":"todo_1","content":"Audit the plan","status":"completed"},
	  {"id":"todo_2","content":"Fix the failing test","status":"in_progress"},
	  {"id":"todo_3","content":"Write the changelog","status":"pending"},
	  {"id":"todo_4","content":"Cancelled item","status":"cancelled"}]`
	done := `[{"id":"todo_1","content":"Audit the plan","status":"completed"},
	  {"id":"todo_2","content":"Fix the failing test","status":"completed"}]`
	many := make([]string, 0, 20)
	for i := 1; i <= 20; i++ {
		status := "pending"
		if i == 15 {
			status = "in_progress"
		}
		many = append(many, `{"id":"todo_`+itoa(i)+`","content":"Step `+itoa(i)+`","status":"`+status+`"}`)
	}

	states := map[string]string{
		"todo-pending":   state(pending),
		"todo-running":   state(running),
		"todo-completed": state(done),
	}
	for name, sync := range states {
		h := newDesktopHarnessFull(t, sync, "", "")
		tt := h.tt
		tt.Frame()
		writeSnapshot(t, dir, name+"-light.png", tt)
		tt.SetDark(true)
		tt.Frame()
		writeSnapshot(t, dir, name+"-dark.png", tt)
		tt.SetDark(false)
	}

	// The hovered capsule: the fill steps to bg-input/50, the hairline to
	// border-hover.
	hovered := newDesktopHarnessFull(t, state(pending), "", "")
	ht := hovered.tt
	ht.Frame()
	capsuleRect, ok := labelledRect(ht, "Todos: ")
	if !ok {
		t.Fatalf("the capsule is missing: %q", ht.Texts())
	}
	ht.Move(capsuleRect.X+capsuleRect.W/2, capsuleRect.Y+capsuleRect.H/2)
	for range 15 {
		ht.Advance(20 * time.Millisecond)
		ht.Frame()
	}
	writeSnapshot(t, dir, "todo-capsule-hover-light.png", ht)

	// The open popover: the three-state list above the capsule, then a
	// long list at its scroll cap.
	open := newDesktopHarnessFull(t, state(running), "", "")
	tt := open.tt
	tt.Frame()
	if err := tt.Click("Todos: In progress"); err != nil {
		t.Fatalf("open the todo popover: %v", err)
	}
	tt.Frame()
	overlaySettle(tt)
	writeSnapshot(t, dir, "todo-popover-light.png", tt)
	tt.SetDark(true)
	tt.Frame()
	writeSnapshot(t, dir, "todo-popover-dark.png", tt)

	long := newDesktopHarnessFull(t, state("["+strings.Join(many, ",")+"]"), "", "")
	lt := long.tt
	lt.Frame()
	if err := lt.Click("Todos: In progress"); err != nil {
		t.Fatalf("open the todo popover: %v", err)
	}
	lt.Frame()
	overlaySettle(lt)
	writeSnapshot(t, dir, "todo-popover-long-light.png", lt)

	// 200% text keeps the capsule readable.
	big := newDesktopHarnessFull(t, state(pending), "", "")
	big.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	big.tt.Frame()
	writeSnapshot(t, dir, "todo-capsule-text-200.png", big.tt)
}
