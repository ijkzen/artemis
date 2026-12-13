package ui

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// newTranscriptTest builds a tester around the transcript component's view.
func newTranscriptTest(t *testing.T, tr *transcript) *ui.Tester {
	t.Helper()
	return ui.NewTester(func(c *ui.Context) { tr.view(c, 760, nil) }, 760, 560)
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
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil) }, 760, 560,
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
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil) }, 760, 560,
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
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil) }, 760, 560,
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
		tr.view(c, 760, nil)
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
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil) }, 760, 560,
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
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 1000, nil) }, 1000, 420,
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
