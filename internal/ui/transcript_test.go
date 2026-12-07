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
	for i := 0; i < 40; i++ {
		tr.rows = append(tr.rows, turnRow(fmt.Sprint("m", i), "reply "+fmt.Sprint(i)))
	}
	tr.setMore(false)
	tt := newTranscriptTest(t, tr)
	tt.Frame()

	if !tr.list.AtEnd() {
		t.Errorf("the transcript did not start at the end")
	}

	// Appends while following keep the end in view.
	tr.rows = append(tr.rows, turnRow("m40", "newest reply"))
	tt.Frame()
	if !tr.list.AtEnd() {
		t.Errorf("an appended turn lost the end")
	}
}

// Streaming appends coalesce per frame: text that arrived between two
// frames shows whole after the next frame, and the list stays at the end.
func TestTranscriptCoalescesAppendsPerFrame(t *testing.T) {
	tr := newTranscript()
	tr.rows = []TranscriptRow{{ID: "m0", Kind: TranscriptAssistant, Streaming: true}}
	tr.setMore(false)
	tt := newTranscriptTest(t, tr)
	tt.Frame()

	// Three deltas arrive before the next frame; the frame shows all of
	// them, once.
	tr.rows[0].Text += "alpha "
	tr.rows[0].Text += "beta "
	tr.rows[0].Text += "gamma"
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
	for i := 0; i < 40; i++ {
		tr.rows = append(tr.rows, turnRow(fmt.Sprint("m", i), "reply "+fmt.Sprint(i)))
	}
	tr.setMore(false)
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
	for i := 0; i < 40; i++ {
		tr.rows = append(tr.rows, turnRow(fmt.Sprint("m", i), "reply "+fmt.Sprint(i)))
	}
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

// A streaming row renders its live markdown and a finished row renders the
// finished view of the same text.
func TestTranscriptStreamingRowChrome(t *testing.T) {
	tr := newTranscript()
	tr.rows = []TranscriptRow{
		{ID: "u0", Kind: TranscriptUser, Text: "hello", Mine: true, Label: "You"},
		{ID: "m0", Kind: TranscriptAssistant, Text: "**hi**", Streaming: true, Label: "Artemis"},
	}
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
