package ui

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// newTranscriptTest builds a tester around the transcript component's view.
func newTranscriptTest(t *testing.T, tr *transcript) *ui.Tester {
	t.Helper()
	return ui.NewTester(func(c *ui.Context) { tr.view(c, 760, nil, nil) }, 760, 560)
}

// turnEntry builds a finished turn with a prompt and a reply.
func turnEntry(id, prompt, reply string) clientui.TranscriptEntry {
	return clientui.TranscriptEntry{
		ID: id,
		Turn: &clientui.TranscriptTurn{
			ID:   id,
			User: &clientui.TranscriptRow{ID: id + ":user", Kind: clientui.TranscriptUser, Text: prompt},
			Text: &clientui.TranscriptRow{ID: id, Kind: clientui.TranscriptAssistant, Text: reply},
		},
	}
}

// replyEntry builds an assistant-only turn.
func replyEntry(id, text string) clientui.TranscriptEntry {
	return clientui.TranscriptEntry{
		ID: id,
		Turn: &clientui.TranscriptTurn{
			ID:   id,
			Text: &clientui.TranscriptRow{ID: id, Kind: clientui.TranscriptAssistant, Text: text},
		},
	}
}

// The transcript starts pinned to the bottom: the newest turn is in view,
// and appends keep the list following the end.
func TestTranscriptSticksToBottom(t *testing.T) {
	tr := newTranscript()
	entries := make([]clientui.TranscriptEntry, 0, 41)
	for i := 0; i < 40; i++ {
		entries = append(entries, replyEntry(fmt.Sprint("m", i), "reply "+fmt.Sprint(i)))
	}
	tr.SetEntries(entries)
	tt := newTranscriptTest(t, tr)
	tt.Frame()

	if !tr.list.AtEnd() {
		t.Errorf("the transcript did not start at the end")
	}

	// Appends while following keep the end in view: a fresh window with
	// one more turn.
	tr.SetEntries(append(entries, replyEntry("m40", "newest reply")))
	tt.Frame()
	if !tr.list.AtEnd() {
		t.Errorf("an appended turn lost the end")
	}
}

// Streaming appends coalesce per frame: text that arrived between two
// frames shows whole after the next frame, and the list stays at the end.
func TestTranscriptCoalescesAppendsPerFrame(t *testing.T) {
	tr := newTranscript()
	tr.SetEntries([]clientui.TranscriptEntry{replyEntry("m0", "")})
	tr.entries[0].Turn.Text.Streaming = true
	tt := newTranscriptTest(t, tr)
	tt.Frame()

	// Three deltas arrive before the next frame; each lands in the
	// projection's copy, and the frame the shell rebuilds shows all of
	// them, once.
	text := ""
	for _, word := range []string{"alpha ", "beta ", "gamma"} {
		text += word
		entry := replyEntry("m0", text)
		entry.Turn.Text.Streaming = true
		tr.SetEntries([]clientui.TranscriptEntry{entry})
	}
	tt.Frame()

	if got := tr.entries[0].Turn.Text.Text; got != "alpha beta gamma" {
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
	entries := make([]clientui.TranscriptEntry, 0, 40)
	for i := 0; i < 40; i++ {
		entries = append(entries, replyEntry(fmt.Sprint("m", i), "reply "+fmt.Sprint(i)))
	}
	tr.SetEntries(entries)
	tt := newTranscriptTest(t, tr)
	tt.Frame()

	// Scroll up: the pill floats over the transcript's bottom edge, centered.
	tr.list.ScrollTo(0, ui.Start)
	tt.Frame()
	rect, ok := tt.Find("Jump to latest")
	if !ok {
		t.Fatalf("the floating scroll control is missing: %q", tt.Texts())
	}
	requireNear(t, "jump control center", rect.X+rect.W/2, 380)
	requireNear(t, "jump control bottom", rect.Y+rect.H, 560-16)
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
	entries := make([]clientui.TranscriptEntry, 0, 40)
	for i := 0; i < 40; i++ {
		entries = append(entries, replyEntry(fmt.Sprint("m", i), "reply "+fmt.Sprint(i)))
	}
	tr.SetEntries(entries)
	page := 0
	tr.earlier = func() ([]clientui.TranscriptEntry, bool) {
		page++
		return []clientui.TranscriptEntry{
			replyEntry("old"+fmt.Sprint(page), "older reply "+fmt.Sprint(page)),
		}, page < 2
	}
	tr.setMore(true)
	tt := newTranscriptTest(t, tr)
	tt.Frame()

	// Scroll to the top and anchor on the first entry.
	tr.list.ScrollTo(0, ui.Start)
	tt.Frame()
	first, _ := tr.list.Visible()
	anchor := tr.entries[first].ID

	if err := tt.Click("Load earlier messages"); err != nil {
		t.Fatalf("load earlier is not clickable: %v", err)
	}
	tt.Frame()

	if got := len(tr.entries); got != 41 {
		t.Errorf("entries after load earlier = %d, want 41", got)
	}
	if tr.entries[0].ID != "old1" {
		t.Errorf("the page did not prepend: first entry %q", tr.entries[0].ID)
	}
	// The anchored turn stays in view: the key held the place.
	ids := make([]string, 0, len(tr.entries))
	first, last := tr.list.Visible()
	if first >= 0 {
		for i := first; i <= last && i < len(tr.entries); i++ {
			ids = append(ids, tr.entries[i].ID)
		}
	}
	if _, ok := containsEntry(ids, anchor); !ok {
		t.Errorf("the anchored turn %q left the viewport", anchor)
	}
	// One page more exists.
	if err := tt.Click("Load earlier messages"); err != nil {
		t.Fatalf("the second page is not offered: %v", err)
	}
	tt.Frame()
	if got := len(tr.entries); got != 42 {
		t.Errorf("entries after the second page = %d, want 42", got)
	}
	// History is exhausted: the button goes away.
	if err := tt.Click("Load earlier messages"); err == nil {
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
	tr.SetEntries([]clientui.TranscriptEntry{replyEntry("m0", "live reply")})
	tr.earlier = func() ([]clientui.TranscriptEntry, bool) {
		return []clientui.TranscriptEntry{replyEntry("old0", "older reply")}, false
	}
	tr.setMore(true)
	tr.loadEarlier()
	if got := len(tr.entries); got != 2 {
		t.Fatalf("entries after load earlier = %d, want 2", got)
	}
	// The projection rebuilds: the loaded page stays in front.
	tr.SetEntries([]clientui.TranscriptEntry{replyEntry("m0", "live reply"), replyEntry("m1", "newer reply")})
	if got := len(tr.entries); got != 3 {
		t.Fatalf("entries after a fresh window = %d, want 3", got)
	}
	if tr.entries[0].ID != "old0" || tr.entries[2].ID != "m1" {
		t.Errorf("entries = %v %v %v", tr.entries[0].ID, tr.entries[1].ID, tr.entries[2].ID)
	}
}

// A streaming reply renders its live markdown and a finished one renders
// the finished view of the same text.
func TestTranscriptStreamingRowChrome(t *testing.T) {
	tr := newTranscript()
	entry := turnEntry("m0", "hello", "**hi**")
	entry.Turn.Text.Streaming = true
	tr.SetEntries([]clientui.TranscriptEntry{entry})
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

// The work history and its reasoning and tool rows render folded; opening
// the history shows the rows, and their open state survives the next
// rebuild.
func TestTranscriptHistoryRowsRender(t *testing.T) {
	tr := newTranscript()
	entry := turnEntry("m0", "inspect the fixture", "done: inspected")
	entry.Turn.Work = []clientui.TranscriptRow{
		{ID: "m0:rsn:0", Kind: clientui.TranscriptReasoning, Text: "the failure is in the fixture"},
		{ID: "m0:tool:call_a", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
			Family: clientui.ToolRead, Tool: "read", Status: "success",
			Path: "tracked.txt", Input: "{\n  \"path\": \"tracked.txt\"\n}", Output: "Read file tracked.txt, lines 1-1\n1: original",
			DurationMS: 12,
		}},
		{ID: "m0:tool:call_b", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
			Family: clientui.ToolShell, Tool: "shell", Status: "failed",
			Command: "false", Error: "exited with code 1",
		}},
	}
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	tr.setMore(false)
	// Reduce Motion keeps the disclosure's open animation out of the
	// frame's determinism.
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil, nil) }, 760, 560,
		ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()

	// A finished turn folds its work: the header names the outcome, the
	// rows stay out of the transcript.
	if !tt.HasText("Worked") {
		t.Errorf("the history header is missing: %q", tt.Texts())
	}
	if tt.HasText("tracked.txt") {
		t.Errorf("a folded history shows its work: %q", tt.Texts())
	}

	// Opening the history shows the folded run's summary.
	if err := tt.Click("Worked"); err != nil {
		t.Fatalf("the history header is not clickable: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Explored 1 item, Ran 1 command") {
		t.Errorf("the folded run's summary is missing: %q", tt.Texts())
	}
	if err := tt.Click("Explored 1 item, Ran 1 command"); err != nil {
		t.Fatalf("the folded run is not clickable: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Read tracked.txt") {
		t.Errorf("the tool row is missing: %q", tt.Texts())
	}
	if !tt.HasText("Ran false Failed") {
		t.Errorf("the failed tool row is missing: %q", tt.Texts())
	}

	// Opening the tool shows its result; the failure shows its error.
	if err := tt.Click("Read tracked.txt"); err != nil {
		t.Fatalf("the tool row is not clickable: %v", err)
	}
	tt.Frame()
	if !tt.HasText("1: original") {
		t.Errorf("the opened tool does not show its result: %q", tt.Texts())
	}
	if err := tt.Click("Ran false Failed"); err != nil {
		t.Fatalf("the failed row is not clickable: %v", err)
	}
	tt.Frame()
	if !tt.HasText("exited with code 1") {
		t.Errorf("the opened failed tool does not show its error: %q", tt.Texts())
	}

	// The thought opens to its recorded text.
	if err := tt.Click("Thought"); err != nil {
		t.Fatalf("the reasoning row is not clickable: %v", err)
	}
	tt.Frame()
	if !tt.HasText("the failure is in the fixture") {
		t.Errorf("the opened reasoning row does not show its text: %q", tt.Texts())
	}
}

// Consecutive reasoning and tool rows fold into one summary line; opening
// the group shows the individual rows.
func TestTranscriptGroupsConsecutiveWork(t *testing.T) {
	tr := newTranscript()
	entry := turnEntry("m0", "look", "done")
	entry.Turn.Work = []clientui.TranscriptRow{
		{ID: "m0:rsn:0", Kind: clientui.TranscriptReasoning, Text: "first"},
		{ID: "m0:tool:a", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
			Family: clientui.ToolRead, Tool: "read", Path: "a.go", Status: "success", Output: "Read file a.go, lines 1-1\n1: a",
		}},
		{ID: "m0:tool:b", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
			Family: clientui.ToolRead, Tool: "read", Path: "b.go", Status: "success", Output: "Read file b.go, lines 1-1\n1: b",
		}},
		{ID: "m0:tool:c", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
			Family: clientui.ToolShell, Tool: "shell", Command: "go test", Status: "success", Output: "ok",
		}},
	}
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil, nil) }, 760, 560,
		ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()
	if err := tt.Click("Worked"); err != nil {
		t.Fatalf("the history header is not clickable: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Explored 2 items, Ran 1 command") {
		t.Errorf("the folded group summary is missing: %q", tt.Texts())
	}
	if err := tt.Click("Explored 2 items, Ran 1 command"); err != nil {
		t.Fatalf("the group is not clickable: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Read a.go") || !tt.HasText("Read b.go") || !tt.HasText("Ran go test") {
		t.Errorf("the opened group does not show its rows: %q", tt.Texts())
	}
}

// A running turn shows its work unfolded without a header; finishing folds
// it under the worked-for header.
func TestTranscriptHistoryFoldsWhenTheTurnFinishes(t *testing.T) {
	tr := newTranscript()
	entry := turnEntry("m0", "go", "")
	entry.Turn.Running = true
	entry.Turn.Work = []clientui.TranscriptRow{
		{ID: "m0:tool:a", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
			Family: clientui.ToolShell, Tool: "shell", Command: "sleep 1", Status: "success", Output: "done",
		}},
	}
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	tr.syncHistoryFolding(tr.entries)
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil, nil) }, 760, 560,
		ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()
	if !tt.HasText("Ran sleep 1") {
		t.Fatalf("a running turn hides its work: %q", tt.Texts())
	}
	if tt.HasText("Worked") {
		t.Errorf("a running turn shows the finished header")
	}

	// The turn finishes: the work folds under the header.
	entry.Turn.Running = false
	entry.Turn.DurationMS = 1500
	entry.Turn.Text = &clientui.TranscriptRow{ID: "m0", Kind: clientui.TranscriptAssistant, Text: "done"}
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	tr.syncHistoryFolding(tr.entries)
	tt.Frame()
	if !tt.HasText("Worked for 2s") {
		t.Errorf("the finished header is missing: %q", tt.Texts())
	}
	if tt.HasText("Ran sleep 1") {
		t.Errorf("the finished turn kept its work unfolded: %q", tt.Texts())
	}
}

// The floating jump control must read as a control against the page: its
// fill is the opaque input surface, not a 3-5% hover layer that vanishes.
func TestTranscriptJumpControlIsOpaque(t *testing.T) {
	tr := newTranscript()
	entries := make([]clientui.TranscriptEntry, 0, 40)
	for i := 0; i < 40; i++ {
		entries = append(entries, replyEntry(fmt.Sprint("m", i), "reply "+fmt.Sprint(i)))
	}
	tr.SetEntries(entries)
	tt := ui.NewTesterWith(func(c *ui.Context) {
		c.SetTheme(clientui.LightTheme())
		tr.view(c, 760, nil, nil)
	}, 760, 560, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()
	tr.list.ScrollTo(0, ui.Start)
	tt.Frame()

	rect, ok := tt.Find("Jump to latest")
	if !ok {
		t.Fatalf("the floating scroll control is missing: %q", tt.Texts())
	}
	// Sample inside the circle and right of the arrow: the theme's page is
	// #f8f8f8, so a near-white pixel is the input surface (#ffffff).
	img := tt.Image()
	r, _, _, _ := img.At(int(rect.X+rect.W-5), int(rect.Y+rect.H/2)).RGBA()
	if r < 0xfb00 {
		t.Errorf("the jump control's fill is not the opaque input surface: R=%#04x", r)
	}
}

// The disclosure owns its header-to-work spacing: the turn's 20-DIP flow
// gap must not leak between the header and the body, and the reference's
// own header padding (8 + hairline) plus content margin (20) must remain.
func TestTranscriptHistoryHeaderToWorkGap(t *testing.T) {
	tr := newTranscript()
	entry := turnEntry("m0", "inspect the fixture", "done")
	entry.Turn.DurationMS = 1500
	entry.Turn.Work = []clientui.TranscriptRow{
		{ID: "m0:tool:a", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
			Family: clientui.ToolRead, Tool: "read", Path: "tracked.txt", Status: "success",
			Output: "Read file tracked.txt, lines 1-1\n1: original",
		}},
	}
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	tr.setMore(false)
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil, nil) }, 760, 560,
		ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()
	if err := tt.Click("Worked for 2s"); err != nil {
		t.Fatalf("the history header is not clickable: %v", err)
	}
	tt.Frame()

	header, ok := tt.Find("Worked for 2s")
	if !ok {
		t.Fatalf("the history header is missing: %q", tt.Texts())
	}
	row, ok := tt.Find("Read tracked.txt")
	if !ok {
		t.Fatalf("the first work row is missing: %q", tt.Texts())
	}
	gap := row.Y - (header.Y + header.H)
	t.Logf("header %+v, first row %+v, gap %v", header, row, gap)
	// The trigger rects meet at the content's mt-5 edge: 20 DIP. The old
	// parent-gap leak made it 40; a zero content margin makes it 0.
	if gap < 16 || gap > 24 {
		t.Errorf("header-to-work gap = %v, want the reference's 20-DIP content margin", gap)
	}
}

// A running tool's verb scans: its glyphs change between two phases of the
// 4 s cycle, so the row reads as still working and not as a static label.
func TestTranscriptRunningVerbShimmers(t *testing.T) {
	tr := newTranscript()
	entry := turnEntry("m0", "go", "")
	entry.Turn.Running = true
	entry.Turn.Work = []clientui.TranscriptRow{
		{ID: "m0:tool:a", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
			Family: clientui.ToolShell, Tool: "shell", Command: "go test ./...", Status: "running",
		}},
	}
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	tt := newTranscriptTest(t, tr)
	tt.Frame()
	rect, ok := tt.Find("Running go test ./...")
	if !ok {
		t.Fatalf("the running tool row is missing: %q", tt.Texts())
	}

	before := tt.Image()
	tt.Advance(500 * time.Millisecond)
	tt.Frame()
	after := tt.Image()
	changed := 0
	for y := int(rect.Y); y < int(rect.Y+rect.H); y++ {
		for x := int(rect.X); x < int(rect.X+rect.W); x++ {
			if before.RGBAAt(x, y) != after.RGBAAt(x, y) {
				changed++
			}
		}
	}
	if changed == 0 {
		t.Errorf("the running verb did not scan between two phases")
	}
}

// The wide layout's query map jumps to a turn.
func TestTranscriptNavigatorJumpsToTurn(t *testing.T) {
	tr := newTranscript()
	entries := make([]clientui.TranscriptEntry, 0, 30)
	for i := 0; i < 30; i++ {
		entries = append(entries, turnEntry(fmt.Sprint("m", i), fmt.Sprint("prompt ", i), fmt.Sprint("reply ", i)))
	}
	tr.SetEntries(entries)
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 1000, nil, nil) }, 1000, 420,
		ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()
	if err := tt.Click("Jump to query 1"); err != nil {
		t.Fatalf("the first query mark is not clickable: %v", err)
	}
	tt.Frame()
	first, _ := tr.list.Visible()
	if first != 0 {
		t.Errorf("the query map did not jump to the first turn: visible from %d", first)
	}
	if err := tt.Click("Jump to query 30"); err != nil {
		t.Fatalf("the last query mark is not clickable: %v", err)
	}
	tt.Frame()
	if !tt.HasText("reply 29") {
		t.Errorf("the last query mark did not reach the newest turn: %q", tt.Texts())
	}
}

// A finished thought stops saying Thinking when the turn moves on to its next
// step: the row that is still arriving scans, the earlier one names itself and
// how long it took, and only the arriving row keeps a preview line.
func TestTranscriptFinishedThoughtNamesItsDuration(t *testing.T) {
	tr := newTranscript()
	entry := clientui.TranscriptEntry{ID: "m0", Turn: &clientui.TranscriptTurn{ID: "m0", Running: true}}
	entry.Turn.User = &clientui.TranscriptRow{ID: "m0:user", Kind: clientui.TranscriptUser, Text: "look"}
	entry.Turn.Work = []clientui.TranscriptRow{
		{ID: "m0:rsn:0", Kind: clientui.TranscriptReasoning, Text: "the first thought ended here", DurationMS: 12000},
		// A todo call breaks the run, so both thoughts render as rows of their
		// own instead of folding into one group summary.
		{ID: "m0:tool:todo", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
			Family: clientui.ToolTodo, Tool: "todo", Status: "success", TodoDone: 1, TodoTotal: 2,
		}},
		{ID: "m1:rsn:0", Kind: clientui.TranscriptReasoning, Text: "the second thought is still arriving", Streaming: true},
	}
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil, nil) }, 760, 560,
		ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()

	if !tt.HasText("Thought") {
		t.Errorf("the finished thought lost its label: %q", tt.Texts())
	}
	if !tt.HasText("12 seconds") {
		t.Errorf("the finished thought does not name how long it took: %q", tt.Texts())
	}
	if !tt.HasText("Thinking") {
		t.Errorf("the arriving thought lost its label: %q", tt.Texts())
	}
	if !tt.HasText("the second thought is still arriving") {
		t.Errorf("the arriving thought does not show its newest line: %q", tt.Texts())
	}
	if tt.HasText("the first thought ended here") {
		t.Errorf("a finished thought keeps a streaming preview: %q", tt.Texts())
	}

	// The thought finishes and its row says so without the preview.
	entry.Turn.Work[2].Streaming = false
	entry.Turn.Work[2].DurationMS = 4000
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	tt.Frame()
	if tt.HasText("Thinking") {
		t.Errorf("a finished turn still says Thinking: %q", tt.Texts())
	}
	if !tt.HasText("4 seconds") {
		t.Errorf("the finished thought lost its own duration: %q", tt.Texts())
	}
}

// A thought still arriving keeps its newest text in view: the one-line
// preview's viewport rolls to the end as the line grows, rather than showing
// the words it started with.
func TestTranscriptStreamingThoughtRollsToItsNewestLine(t *testing.T) {
	tr := newTranscript()
	entry := clientui.TranscriptEntry{ID: "m0", Turn: &clientui.TranscriptTurn{ID: "m0", Running: true}}
	entry.Turn.User = &clientui.TranscriptRow{ID: "m0:user", Kind: clientui.TranscriptUser, Text: "look"}
	text := strings.Repeat("first words ", 20) + "first tail"
	entry.Turn.Work = []clientui.TranscriptRow{
		{ID: "m0:rsn:0", Kind: clientui.TranscriptReasoning, Text: text, Streaming: true},
	}
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil, nil) }, 760, 560,
		ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()

	state := tr.scroll["preview-m0:rsn:0"]
	if state == nil {
		t.Fatalf("the streaming preview keeps no scroll place")
	}
	if state.MaxX < 50 {
		t.Fatalf("the preview line did not overflow its row: MaxX = %v", state.MaxX)
	}
	if state.X != state.MaxX {
		t.Errorf("the preview shows its start, not the newest text: X = %v of MaxX %v", state.X, state.MaxX)
	}

	// More text arrives: the viewport moves with the line's new end.
	entry.Turn.Work[0].Text = text + " and then a much longer newest tail arrives"
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	tt.Frame()
	if state.X != state.MaxX {
		t.Errorf("a grown preview left the viewport behind: X = %v of MaxX %v", state.X, state.MaxX)
	}
	if !tt.HasText("and then a much longer newest tail arrives") {
		t.Errorf("the preview lost its newest line: %q", tt.Texts())
	}
}

// The opened body of a thought still arriving follows its end, unless the
// reader scrolled up from it: then the place the reader chose stays put while
// the text keeps growing.
func TestTranscriptStreamingThoughtBodyFollowsItsEnd(t *testing.T) {
	tr := newTranscript()
	var lines []string
	for i := 0; i < 40; i++ {
		lines = append(lines, fmt.Sprintf("line %d of the arriving thought", i))
	}
	entry := clientui.TranscriptEntry{ID: "m0", Turn: &clientui.TranscriptTurn{ID: "m0", Running: true}}
	entry.Turn.User = &clientui.TranscriptRow{ID: "m0:user", Kind: clientui.TranscriptUser, Text: "look"}
	entry.Turn.Work = []clientui.TranscriptRow{
		{ID: "m0:rsn:0", Kind: clientui.TranscriptReasoning, Text: strings.Join(lines, "\n"), Streaming: true},
	}
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil, nil) }, 760, 560,
		ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()
	if err := tt.Click("Thinking"); err != nil {
		t.Fatalf("the thought is not clickable: %v", err)
	}
	tt.Frame()

	state := tr.scroll["reason-scroll:m0:rsn:0"]
	if state == nil {
		t.Fatalf("the opened thought keeps no scroll place")
	}
	if state.MaxY < 40 {
		t.Fatalf("the opened thought did not overflow its 240-high body: MaxY = %v", state.MaxY)
	}
	if state.Y != state.MaxY {
		t.Errorf("the opened thought did not follow its end: Y = %v of MaxY %v", state.Y, state.MaxY)
	}

	// The reader scrolls up: the next arrival must not yank the view back.
	state.Y = 0
	tt.Frame()
	entry.Turn.Work[0].Text = strings.Join(append(lines, "line 40 of the arriving thought"), "\n")
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	tt.Frame()
	if state.Y != 0 {
		t.Errorf("an arrival moved the reader's place: Y = %v", state.Y)
	}
}

// A running step's preamble keeps its place as the next step starts: the row
// stays above the call it introduced, so the summary rows around it never jump
// while the turn moves on.
func TestShellRunningStepKeepsItsRowsInPlace(t *testing.T) {
	// A taller window keeps the transcript shorter than its viewport on every
	// platform's text metrics, so following the end does not scroll the
	// finished rows the assertion is about.
	h := newDesktopHarnessFull(t, wireBusySessionSync(), "", "", 1280, 1100)
	tt := h.tt
	tt.Frame()
	settle := func() {
		for i := 0; i < 16; i++ {
			tt.Advance(50 * time.Millisecond)
			tt.Frame()
		}
	}
	server, err := h.d.Core().Server("wire")
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	await := func(what string, cond func(clientcore.SessionProjection) bool) {
		deadline := time.Now().Add(10 * time.Second)
		for {
			if proj, ok := server.Session(wireSession); ok && cond(proj) {
				settle()
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("never observed %s", what)
			}
			tt.Frame()
			time.Sleep(5 * time.Millisecond)
		}
	}
	h.fake.publish(wireEnvelope("message.created", wireSession,
		`{"messageID":"msg_0192f3d0-7b1c-7d2e-8f3a-000000000000","role":"user","text":"请再核对一次"}`))
	await("the second prompt", func(p clientcore.SessionProjection) bool {
		for _, message := range p.Messages {
			if message.Text == "请再核对一次" {
				return true
			}
		}
		return false
	})

	const m1 = "msg_0192f3d1-7b1c-7d2e-8f3a-000000000001"
	const m2 = "msg_0192f3d1-7b1c-7d2e-8f3a-000000000002"
	const preamble = "我来完整逐行核对这四个文件。"
	h.fake.publish(wireEnvelope("message.started", wireSession, fmt.Sprintf(`{"messageID":%q,"step":2}`, m1)))
	h.fake.publish(wireEnvelope("message.reasoning", wireSession, fmt.Sprintf(`{"messageID":%q,"text":"先看文件"}`, m1)))
	h.fake.publish(wireEnvelope("message.delta", wireSession, fmt.Sprintf(`{"messageID":%q,"text":%q}`, m1, preamble)))
	await("the preamble stream", func(p clientcore.SessionProjection) bool {
		return p.Streaming != nil && p.Streaming.Text == preamble
	})
	h.fake.publish(wireEnvelope("message.completed", wireSession, fmt.Sprintf(
		`{"messageID":%q,"text":%q,"reasoning":[{"text":"先看文件","durationMs":3000}]}`, m1, preamble)))
	h.fake.publish(wireEnvelope("session.tool.called", wireSession, fmt.Sprintf(
		`{"toolCallID":"call_1","tool":"read","title":"Read a.go","input":{"path":"a.go"},"messageID":%q}`, m1)))
	await("the tool row", func(p clientcore.SessionProjection) bool {
		for _, message := range p.Messages {
			if string(message.ID) == m1 && len(message.ToolCalls) == 1 {
				return true
			}
		}
		return false
	})

	before, ok := tt.Find(preamble)
	if !ok {
		t.Fatalf("the preamble never rendered: %q", tt.Texts())
	}
	call, ok := tt.Find("Reading a.go")
	if !ok {
		t.Fatalf("the call the preamble introduced is not a row of its own: %q", tt.Texts())
	}
	if before.Y >= call.Y {
		t.Fatalf("the preamble is below the call it introduced: %.2f vs %.2f", before.Y, call.Y)
	}

	// The next step writes its own text: the finished rows must not move.
	h.fake.publish(wireEnvelope("message.started", wireSession, fmt.Sprintf(`{"messageID":%q,"step":3}`, m2)))
	h.fake.publish(wireEnvelope("message.delta", wireSession,
		fmt.Sprintf(`{"messageID":%q,"text":"核对完 types 口径，现在运行测试。"}`, m2)))
	await("the next step's stream", func(p clientcore.SessionProjection) bool {
		return p.Streaming != nil && string(p.Streaming.MessageID) == m2 &&
			p.Streaming.Text == "核对完 types 口径，现在运行测试。"
	})
	after, ok := tt.Find(preamble)
	if !ok {
		t.Fatalf("the preamble vanished when the next step started: %q", tt.Texts())
	}
	if delta := after.Y - before.Y; delta > 1 || delta < -1 {
		t.Errorf("the preamble moved %.2f DIP when the next step started", delta)
	}
	if callAfter, ok := tt.Find("Reading a.go"); ok && after.Y >= callAfter.Y {
		t.Errorf("the preamble slid below its call: %.2f vs %.2f", after.Y, callAfter.Y)
	}
}

// A prompt folds from its measured height at the current width, rather than
// a character-count proxy that changes meaning when the column narrows.
func TestTranscriptPromptCollapsesByRenderedHeight(t *testing.T) {
	tr := newTranscript()
	entry := turnEntry("m0", strings.Repeat("short ", 62), "")
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil, nil) }, 760, 560,
		ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	for range 4 {
		tt.Frame()
	}
	if tt.HasText("Show more") {
		t.Fatalf("a prompt that fits the 120-DIP preview folded at the wide size")
	}

	tt.SetSize(360, 560)
	for range 4 {
		tt.Frame()
	}
	if !tt.HasText("Show more") {
		t.Fatalf("the same prompt did not fold after its wrapped height grew: %q", tt.Texts())
	}
	if err := tt.Click("Show more"); err != nil {
		t.Fatalf("open the long prompt: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Show less") {
		t.Errorf("the expanded prompt has no collapse control: %q", tt.Texts())
	}
	if err := tt.Click("Show less"); err != nil {
		t.Fatalf("fold the long prompt again: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Show more") {
		t.Errorf("the folded prompt has no expand control: %q", tt.Texts())
	}
}

// The reply action copies all assistant text in the turn, including prose
// folded into the work history before the final reply.
func TestTranscriptReplyCopiesTheWholeTurn(t *testing.T) {
	tr := newTranscript()
	entry := clientui.TranscriptEntry{ID: "m0", Turn: &clientui.TranscriptTurn{
		ID:       "m0",
		CopyText: "first I inspect\n\nthe final answer",
		Work: []clientui.TranscriptRow{{
			ID: "a0", Kind: clientui.TranscriptAssistant, Text: "first I inspect",
		}},
		Text: &clientui.TranscriptRow{ID: "a1", Kind: clientui.TranscriptAssistant, Text: "the final answer"},
	}}
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	copied := ""
	tt := ui.NewTesterWith(func(c *ui.Context) {
		tr.view(c, 760, func(_ *ui.Context, _, text string) { copied = text }, nil)
	}, 760, 560, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()
	if rect, ok := tt.Find("the final answer"); ok {
		tt.Move(rect.X+8, rect.Y+rect.H/2)
	}
	tt.Frame()
	if err := tt.Click("Copy"); err != nil {
		t.Fatalf("copy the reply: %v", err)
	}
	if copied != "first I inspect\n\nthe final answer" {
		t.Errorf("copied text = %q, want the whole turn", copied)
	}
}

// A running consecutive group lends its header to the active tool; the
// aggregate returns when the reader opens the group.
func TestTranscriptRunningGroupShowsActiveTool(t *testing.T) {
	tr := newTranscript()
	entry := turnEntry("m0", "run the checks", "")
	entry.Turn.Running = true
	entry.Turn.Work = []clientui.TranscriptRow{
		{ID: "read", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
			Family: clientui.ToolRead, Tool: "read", Path: "internal/clientkit/connection.go", Status: "success",
		}},
		{ID: "shell", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
			Family: clientui.ToolShell, Tool: "shell", Command: "go test ./internal/clientkit", Status: "running",
		}},
	}
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil, nil) }, 760, 560,
		ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()
	if !tt.HasText("Running") || !tt.HasText("go test ./internal/clientkit") {
		t.Fatalf("the running group does not show its active tool: %q", tt.Texts())
	}
	aggregate := "Explore 1 item, Run 1 command"
	aggregateCount := func() int {
		count := 0
		for _, text := range tt.Texts() {
			if text == aggregate {
				count++
			}
		}
		return count
	}
	// The closed header carries the aggregate as its accessible name; it is
	// not also a visible statistics text until the reader opens the group.
	if got := aggregateCount(); got != 1 {
		t.Errorf("aggregate occurrences while closed = %d, want only the accessible name", got)
	}
	if err := tt.Click(aggregate); err != nil {
		t.Fatalf("open the running group: %v", err)
	}
	tt.Frame()
	if got := aggregateCount(); got < 2 {
		t.Errorf("the opened group does not show its aggregate: %q", tt.Texts())
	}
}

// A pure one-file change group names the file and its diff instead of making
// the reader expand the group to learn what changed.
func TestTranscriptCollapsedChangeGroupNamesTheFile(t *testing.T) {
	tr := newTranscript()
	entry := turnEntry("m0", "fix it", "done")
	entry.Turn.Work = []clientui.TranscriptRow{
		{ID: "edit-a", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
			Family: clientui.ToolEdit, Tool: "edit", Path: "internal/clientkit/connection.go",
			OldString: "return delay", NewString: "return delay * 2", DiffAdded: 1, DiffRemoved: 1, Status: "success",
		}},
		{ID: "edit-b", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
			Family: clientui.ToolEdit, Tool: "edit", Path: "internal/clientkit/connection.go",
			OldString: "delay * 2", NewString: "min(delay*2, maxDelay)", DiffAdded: 1, DiffRemoved: 1, Status: "success",
		}},
	}
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil, nil) }, 760, 560,
		ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()
	if err := tt.Click("Worked"); err != nil {
		t.Fatalf("open the history: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Changed 1 file") || !tt.HasText("connection.go") || !tt.HasText("+2") || !tt.HasText("-2") {
		t.Errorf("the collapsed change summary is incomplete: %q", tt.Texts())
	}
}

// The Working status owns one stable line while its own per-second timer ticks
// from c.Now() without SetEntries or projection changes, even under ReduceMotion.
func TestTranscriptWorkingRowStaysOnOneLine(t *testing.T) {
	for _, width := range []int{320, 760} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			start := time.UnixMilli(1_800_000_000_000)
			tr := newTranscript()
			entry := turnEntry("m0", "Run the reconnect test until it passes.", "")
			entry.Turn.Running = true
			entry.Turn.Loading = true
			entry.Turn.StartedAt = start.UnixMilli()
			entry.Turn.Work = []clientui.TranscriptRow{
				{ID: "shell", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
					Family: clientui.ToolShell, Tool: "shell", Command: "go test ./internal/clientkit/ -run TestReconnect", Status: "running",
				}},
			}
			tr.SetEntries([]clientui.TranscriptEntry{entry})
			tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, float32(width), nil, nil) }, width, 560,
				ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}, Now: start})
			var baseline ui.Rect
			for frame := 0; frame < 6; frame++ {
				if frame > 0 {
					tt.Advance(time.Second)
				}
				status, ok := tt.AccessByRole(ui.RoleStatus, "Working…")
				if !ok {
					t.Fatalf("frame %d lost the Working status: %q", frame, tt.Texts())
				}
				if _, ok := tt.Find(fmt.Sprintf("%ds", frame)); !ok {
					t.Fatalf("frame %d did not advance elapsed text on its own: %q", frame, tt.Texts())
				}
				if frame == 0 {
					baseline = status.Bounds
					continue
				}
				if status.Bounds.Y != baseline.Y || status.Bounds.H != baseline.H {
					t.Fatalf("frame %d moved the Working row: first=%+v now=%+v", frame, baseline, status.Bounds)
				}
			}
		})
	}
}

// A completed text segment inside a still-running turn must not mount its
// hover actions and push Working onto a different line.
func TestTranscriptWorkingRowDoesNotMoveWhenStepTextCompletes(t *testing.T) {
	tr := newTranscript()
	entry := turnEntry("m0", "inspect", "")
	entry.Turn.Running = true
	entry.Turn.Loading = true
	entry.Turn.Text = nil
	entry.Turn.Work = []clientui.TranscriptRow{{
		ID: "a0", Kind: clientui.TranscriptAssistant, Text: "I found the cause.", Streaming: true,
	}}
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil, nil) }, 760, 560,
		ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	copyButtons := func() int {
		count := 0
		for _, item := range tt.AccessAll() {
			if item.Role == ui.RoleButton && item.Name == "Copy" {
				count++
			}
		}
		return count
	}
	tt.Frame()
	before, ok := tt.AccessByRole(ui.RoleStatus, "Working…")
	if !ok {
		t.Fatalf("the running status is missing: %q", tt.Texts())
	}
	beforeCopies := copyButtons()

	entry.Turn.Work[0].Streaming = false
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	tt.Frame()
	after, ok := tt.AccessByRole(ui.RoleStatus, "Working…")
	if !ok {
		t.Fatalf("the running status disappeared: %q", tt.Texts())
	}
	if after.Bounds.Y != before.Bounds.Y || after.Bounds.H != before.Bounds.H {
		t.Fatalf("completed step text moved Working: before=%+v after=%+v copy buttons=%d->%d",
			before.Bounds, after.Bounds, beforeCopies, copyButtons())
	}
}

// An empty streaming text message produces no transcript row and no extra
// spacing before the Working status line.
func TestTranscriptWorkingRowIgnoresEmptyStreamingText(t *testing.T) {
	project := func(extraEmpty bool) clientcore.SessionProjection {
		extra := ""
		if extraEmpty {
			extra = `{"id":"empty","role":"assistant","text":"","status":"complete","created":1700000000500},`
		}
		body := `{
		  "messages": [
		    {"id":"u1","role":"user","text":"inspect","status":"complete","created":1700000000000},` + extra + `
		    {"id":"a1","role":"assistant","text":"","status":"streaming","created":1700000001000}
		  ],
		  "streaming": {"messageID":"a1","text":"","reasoning":"checking the transport"},
		  "execution": {"id":"exec1","status":"running","started":1700000000000}
		}`
		var proj clientcore.SessionProjection
		if err := json.Unmarshal([]byte(body), &proj); err != nil {
			t.Fatalf("decode projection: %v", err)
		}
		return proj
	}
	tr := newTranscript()
	p := project(false)
	tr.SetEntries(clientui.BuildTranscript(&p))
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil, nil) }, 760, 560, ui.TesterOptions{})
	tt.Frame()
	before, ok := tt.AccessByRole(ui.RoleStatus, "Working…")
	if !ok {
		t.Fatalf("the running status is missing: %q", tt.Texts())
	}

	p = project(true)
	tr.SetEntries(clientui.BuildTranscript(&p))
	tt.Frame()
	after, ok := tt.AccessByRole(ui.RoleStatus, "Working…")
	if !ok {
		t.Fatalf("the running status is missing after empty text: %q", tt.Texts())
	}
	if after.Bounds.Y != before.Bounds.Y || after.Bounds.H != before.Bounds.H {
		t.Fatalf("empty text moved Working: before=%+v after=%+v", before, after)
	}
}

// A live reasoning step becoming a tool call changes only the tail row; the
// status must keep its line when the projection crosses that boundary.
func TestTranscriptWorkingRowStaysWhenReasoningBecomesATool(t *testing.T) {
	decode := func(body string) clientcore.SessionProjection {
		t.Helper()
		var projection clientcore.SessionProjection
		if err := json.Unmarshal([]byte(body), &projection); err != nil {
			t.Fatalf("decode the projection: %v", err)
		}
		return projection
	}
	reasoning := decode(`{
	  "messages": [
	    {"id":"u1","role":"user","text":"inspect","status":"complete","created":1000},
	    {"id":"previous","role":"assistant","text":"","status":"complete","created":1200,
	     "toolCalls":[{"toolCallID":"previous-call","tool":"shell","status":"success"}]},
	    {"id":"current","role":"assistant","text":"","status":"streaming","created":1500}
	  ],
	  "streaming": {"messageID":"current","text":"","reasoning":"checking the proxy"},
	  "execution": {"id":"exec1","status":"running","started":946684800000}
	}`)
	tool := decode(`{
	  "messages": [
	    {"id":"u1","role":"user","text":"inspect","status":"complete","created":1000},
	    {"id":"previous","role":"assistant","text":"","status":"complete","created":1200,
	     "toolCalls":[{"toolCallID":"previous-call","tool":"shell","status":"success"}]},
	    {"id":"current","role":"assistant","text":"","status":"complete","created":1500,
	     "reasoning":[{"text":"checking the proxy"}],
	     "toolCalls":[{"toolCallID":"current-call","tool":"shell","status":"running"}]}
	  ],
	  "execution": {"id":"exec1","status":"running","started":946684800000}
	}`)
	tr := newTranscript()
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil, nil) }, 760, 560, ui.TesterOptions{})
	tr.SetEntries(clientui.BuildTranscript(&reasoning))
	tt.Frame()
	before, ok := tt.AccessByRole(ui.RoleStatus, "Working…")
	if !ok {
		t.Fatalf("the running status is missing: %q", tt.Texts())
	}
	withoutEmpty := clientui.BuildTranscript(&reasoning)
	withoutEmpty[0].Turn.Text = nil
	tr.SetEntries(withoutEmpty)
	tt.Frame()
	middle, _ := tt.AccessByRole(ui.RoleStatus, "Working…")
	tr.SetEntries(clientui.BuildTranscript(&tool))
	tt.Frame()
	after, ok := tt.AccessByRole(ui.RoleStatus, "Working…")
	if !ok {
		t.Fatalf("the running status disappeared: %q", tt.Texts())
	}
	if after.Bounds.Y != before.Bounds.Y || after.Bounds.H != before.Bounds.H {
		t.Fatalf("reasoning to tool moved Working: before=%+v without empty=%+v after=%+v", before.Bounds, middle.Bounds, after.Bounds)
	}
}
