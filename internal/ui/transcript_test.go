package ui

import (
	"fmt"
	"testing"

	"github.com/egoist/mygo/ui"
)

// newTranscriptTest builds a tester around the transcript component's view.
func newTranscriptTest(t *testing.T, tr *transcript) *ui.Tester {
	t.Helper()
	return ui.NewTester(func(c *ui.Context) { tr.view(c) }, 760, 560)
}

// turnRow builds a finished assistant row.
func turnRow(id, text string) TranscriptRow {
	return TranscriptRow{ID: id, Kind: TranscriptAssistant, Text: text, Label: "Artemis"}
}

// The transcript starts pinned to the bottom: the newest turn is in view,
// and appends keep the list following the end.
func TestTranscriptSticksToBottom(t *testing.T) {
	tr := newTranscript()
	rows := make([]TranscriptRow, 0, 41)
	for i := 0; i < 40; i++ {
		rows = append(rows, turnRow(fmt.Sprint("m", i), "reply "+fmt.Sprint(i)))
	}
	tr.SetRows(rows)
	tt := newTranscriptTest(t, tr)
	tt.Frame()

	if !tr.list.AtEnd() {
		t.Errorf("the transcript did not start at the end")
	}

	// Appends while following keep the end in view: a fresh window with
	// one more turn.
	tr.SetRows(append(rows, turnRow("m40", "newest reply")))
	tt.Frame()
	if !tr.list.AtEnd() {
		t.Errorf("an appended turn lost the end")
	}
}

// Streaming appends coalesce per frame: text that arrived between two
// frames shows whole after the next frame, and the list stays at the end.
func TestTranscriptCoalescesAppendsPerFrame(t *testing.T) {
	tr := newTranscript()
	tr.SetRows([]TranscriptRow{{ID: "m0", Kind: TranscriptAssistant, Streaming: true}})
	tt := newTranscriptTest(t, tr)
	tt.Frame()

	// Three deltas arrive before the next frame; each lands in the
	// projection's copy, and the frame the shell rebuilds shows all of
	// them, once.
	text := ""
	for _, word := range []string{"alpha ", "beta ", "gamma"} {
		text += word
		tr.SetRows([]TranscriptRow{{ID: "m0", Kind: TranscriptAssistant, Text: text, Streaming: true}})
	}
	tt.Frame()

	if got := tr.rows[0].Text; got != "alpha beta gamma" {
		t.Errorf("streamed text = %q, want the coalesced append", got)
	}
	if !tr.list.AtEnd() {
		t.Errorf("streaming lost the end")
	}
}

// Scrolling up shows the jump-to-latest pill; clicking it returns to the
// end and following resumes.
func TestTranscriptJumpToLatest(t *testing.T) {
	tr := newTranscript()
	rows := make([]TranscriptRow, 0, 40)
	for i := 0; i < 40; i++ {
		rows = append(rows, turnRow(fmt.Sprint("m", i), "reply "+fmt.Sprint(i)))
	}
	tr.SetRows(rows)
	tt := newTranscriptTest(t, tr)
	tt.Frame()

	// Scroll up: the pill appears.
	tr.list.ScrollTo(0, ui.Start)
	tt.Frame()
	if err := tt.Click("Jump to latest"); err != nil {
		t.Fatalf("the pill is not clickable: %v", err)
	}
	tt.Frame()
	if !tr.list.AtEnd() {
		t.Errorf("jump to latest did not return to the end")
	}
}

// Loading earlier prepends a page of older turns and the keyed list keeps
// the turn that was in view in view.
func TestTranscriptLoadEarlierAnchors(t *testing.T) {
	tr := newTranscript()
	rows := make([]TranscriptRow, 0, 40)
	for i := 0; i < 40; i++ {
		rows = append(rows, turnRow(fmt.Sprint("m", i), "reply "+fmt.Sprint(i)))
	}
	tr.SetRows(rows)
	page := 0
	tr.earlier = func() ([]TranscriptRow, bool) {
		page++
		return []TranscriptRow{
			turnRow("old"+fmt.Sprint(page), "older reply "+fmt.Sprint(page)),
		}, page < 2
	}
	tr.setMore(true)
	tt := newTranscriptTest(t, tr)
	tt.Frame()

	// Scroll to the top and anchor on the first row.
	tr.list.ScrollTo(0, ui.Start)
	tt.Frame()
	first, _ := tr.list.Visible()
	anchor := tr.rows[first].ID

	if err := tt.Click("Load earlier"); err != nil {
		t.Fatalf("load earlier is not clickable: %v", err)
	}
	tt.Frame()

	if got := len(tr.rows); got != 41 {
		t.Errorf("rows after load earlier = %d, want 41", got)
	}
	if tr.rows[0].ID != "old1" {
		t.Errorf("the page did not prepend: first row %q", tr.rows[0].ID)
	}
	// The anchored turn stays in view: the key held the place.
	if _, ok := containsRow(tr.rowsInView(), anchor); !ok {
		t.Errorf("the anchored turn %q left the viewport", anchor)
	}
	// One page more exists.
	if err := tt.Click("Load earlier"); err != nil {
		t.Fatalf("the second page is not offered: %v", err)
	}
	tt.Frame()
	if got := len(tr.rows); got != 42 {
		t.Errorf("rows after the second page = %d, want 42", got)
	}
	// History is exhausted: the button goes away.
	if err := tt.Click("Load earlier"); err == nil {
		t.Errorf("the load-earlier button stayed after history ran out")
	}
}

// An empty transcript shows an empty-state note instead of nothing.
func TestTranscriptEmptyState(t *testing.T) {
	tr := newTranscript()
	tr.setMore(false)
	tt := newTranscriptTest(t, tr)
	tt.Frame()
	if !tt.HasText("No messages yet") {
		t.Errorf("empty state missing: %q", tt.Texts())
	}
}

// A fresh projection window keeps the pages the user loaded earlier: the
// live window replaces itself, the loaded history stays.
func TestTranscriptFreshWindowKeepsLoadedPages(t *testing.T) {
	tr := newTranscript()
	tr.SetRows([]TranscriptRow{turnRow("m0", "live reply")})
	tr.earlier = func() ([]TranscriptRow, bool) {
		return []TranscriptRow{turnRow("old0", "older reply")}, false
	}
	tr.setMore(true)
	tr.loadEarlier()
	if got := len(tr.rows); got != 2 {
		t.Fatalf("rows after load earlier = %d, want 2", got)
	}
	// The projection rebuilds: the loaded page stays in front.
	tr.SetRows([]TranscriptRow{turnRow("m0", "live reply"), turnRow("m1", "newer reply")})
	if got := len(tr.rows); got != 3 {
		t.Fatalf("rows after a fresh window = %d, want 3", got)
	}
	if tr.rows[0].ID != "old0" || tr.rows[2].ID != "m1" {
		t.Errorf("rows = %v %v %v", tr.rows[0].ID, tr.rows[1].ID, tr.rows[2].ID)
	}
}

// A streaming row renders its live markdown and a finished row renders the
// finished view of the same text.
func TestTranscriptStreamingRowChrome(t *testing.T) {
	tr := newTranscript()
	tr.SetRows([]TranscriptRow{
		{ID: "u0", Kind: TranscriptUser, Text: "hello", Mine: true, Label: "You"},
		{ID: "m0", Kind: TranscriptAssistant, Text: "**hi**", Streaming: true, Label: "Artemis"},
	})
	tr.setMore(false)
	tt := newTranscriptTest(t, tr)
	tt.Frame()
	if !tt.HasText("hello") {
		t.Errorf("the user row is missing: %q", tt.Texts())
	}
	if !tt.HasText("hi") {
		t.Errorf("the streamed reply is missing: %q", tt.Texts())
	}
}

// The reasoning block and the tool cards render collapsed; opening one
// shows its content, and its open state survives the next rebuild.
func TestTranscriptReasoningAndToolCardsRender(t *testing.T) {
	tr := newTranscript()
	tr.SetRows([]TranscriptRow{
		{ID: "m0:rsn:0", Kind: TranscriptReasoning, Text: "the failure is in the fixture", Label: "Reasoning"},
		{ID: "m0:tool:call_a", Kind: TranscriptToolCard, Card: &ToolCard{
			Tool: "read", Title: "Read tracked.txt", Status: "success",
			Input: "{\n  \"path\": \"tracked.txt\"\n}", Output: "original", DurationMS: 12,
		}},
		{ID: "m0:tool:call_b", Kind: TranscriptToolCard, Card: &ToolCard{
			Tool: "shell", Status: "failed", Error: "exited with code 1",
		}},
		{ID: "m0", Kind: TranscriptAssistant, Text: "done: inspected", Label: "Artemis"},
	})
	tr.setMore(false)
	// Reduce Motion keeps the disclosure's open animation out of the
	// frame's determinism.
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c) }, 760, 560,
		ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()

	if !tt.HasText("read — Read tracked.txt — succeeded") {
		t.Errorf("the card's headline is missing: %q", tt.Texts())
	}
	if !tt.HasText("shell — shell — failed") {
		t.Errorf("the failed card's headline is missing: %q", tt.Texts())
	}
	if tt.HasText("tracked.txt\noriginal") {
		t.Errorf("a closed card shows its content")
	}

	// Opening the succeeded card shows the input and the result.
	if err := tt.Click("read — Read tracked.txt — succeeded · 12ms"); err != nil {
		t.Fatalf("the card is not clickable: %v", err)
	}
	tt.Frame()
	if !tt.HasText("original") {
		t.Errorf("the opened card does not show its result: %q", tt.Texts())
	}
	if !tt.HasText(`"path": "tracked.txt"`) {
		t.Errorf("the opened card does not show its input: %q", tt.Texts())
	}

	// The failed card's headline carries the failure where the label ends.
	if err := tt.Click("shell — shell — failed"); err != nil {
		t.Fatalf("the failed card is not clickable: %v", err)
	}
	tt.Frame()
	if !tt.HasText("exited with code 1") {
		t.Errorf("the opened failed card does not show its error: %q", tt.Texts())
	}

	// The reasoning block opens to its recorded markdown.
	if err := tt.Click("Reasoning"); err != nil {
		t.Fatalf("the reasoning block is not clickable: %v", err)
	}
	tt.Frame()
	if !tt.HasText("the failure is in the fixture") {
		t.Errorf("the opened reasoning block does not show its text: %q", tt.Texts())
	}
}
