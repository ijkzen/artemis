package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// TestSnapshotTranscriptRunningReview writes the running state at two scan
// phases and at a step-text completion while the turn stays running.
func TestSnapshotTranscriptRunningReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	tr := newTranscript()
	entry := turnEntry("m0", "Run the reconnect test until it passes.", "")
	entry.Turn.Running = true
	entry.Turn.DurationMS = 4200
	entry.Turn.Work = []clientui.TranscriptRow{
		{ID: "m0:tool:read", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
			Family: clientui.ToolRead, Tool: "read", Path: "internal/clientkit/connection.go", Status: "success",
		}},
		{ID: "m0:tool:a", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
			Family: clientui.ToolShell, Tool: "shell", Command: "go test ./internal/clientkit/ -run TestReconnect",
			Status: "running", Output: "=== RUN   TestReconnect\n",
		}},
	}
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	tr.setMore(false)
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil, nil) }, 760, 560, ui.TesterOptions{})
	settle := func() {
		for range 8 {
			tt.Advance(60 * time.Millisecond)
			tt.Frame()
		}
	}
	settle()
	writeSnapshot(t, dir, "transcript-running-scan-a-light.png", tt)
	tt.Advance(700 * time.Millisecond)
	tt.Frame()
	writeSnapshot(t, dir, "transcript-running-scan-b-light.png", tt)

	// Completing one text segment while the turn stays running must not add
	// an action row or move Working; these two frames review that boundary.
	entry.Turn.Text = &clientui.TranscriptRow{
		ID: "m0:reply", Kind: clientui.TranscriptAssistant,
		Text: "The first reconnect attempt is still running.", Streaming: true,
	}
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	settle()
	writeSnapshot(t, dir, "transcript-running-step-streaming-light.png", tt)
	entry.Turn.Text.Streaming = false
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	settle()
	writeSnapshot(t, dir, "transcript-running-step-complete-light.png", tt)
	tt.SetDark(true)
	settle()
	writeSnapshot(t, dir, "transcript-running-step-complete-dark.png", tt)

	// The video's boundary: live reasoning becomes a tool call. The empty
	// streaming text has no row and Working keeps the same baseline.
	tt.SetDark(false)
	entry.Turn.Text = &clientui.TranscriptRow{ID: "empty", Kind: clientui.TranscriptAssistant, Streaming: true}
	entry.Turn.Work = []clientui.TranscriptRow{
		{ID: "previous", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
			Family: clientui.ToolShell, Tool: "shell", Command: "go test ./internal/clientkit", Status: "success",
		}},
		{ID: "current-reasoning", Kind: clientui.TranscriptReasoning, Text: "checking the proxy fallback", Streaming: true},
	}
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	settle()
	writeSnapshot(t, dir, "transcript-working-boundary-reasoning-light.png", tt)
	entry.Turn.Text = nil
	entry.Turn.Work[1].Streaming = false
	entry.Turn.Work = append(entry.Turn.Work, clientui.TranscriptRow{
		ID: "current-tool", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
			Family: clientui.ToolShell, Tool: "shell", Command: "sed -n 90,175p src/proxy/forward.rs", Status: "running",
		},
	})
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	settle()
	writeSnapshot(t, dir, "transcript-working-boundary-tool-light.png", tt)
}

// TestSnapshotTranscriptThoughtReview writes the two thought states side by
// side at one turn's end: a finished thought that names how long it took and
// a thought still arriving whose newest line rolls under its scanning label.
func TestSnapshotTranscriptThoughtReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	tr := newTranscript()
	entry := clientui.TranscriptEntry{ID: "m0", Turn: &clientui.TranscriptTurn{
		ID: "m0", Running: true, DurationMS: 0,
		User: &clientui.TranscriptRow{ID: "m0:user", Kind: clientui.TranscriptUser,
			Text: "How does the reconnect backoff work?"},
	}}
	entry.Turn.Work = []clientui.TranscriptRow{
		{ID: "m0:rsn:0", Kind: clientui.TranscriptReasoning, DurationMS: 12400,
			Text: "The client reuses the first delay after every failed attempt, so I should check the connection loop before the transport."},
		// A todo call breaks the run so both thoughts render as rows.
		{ID: "m0:tool:todo", Kind: clientui.TranscriptTool, Card: &clientui.ToolCard{
			Family: clientui.ToolTodo, Tool: "todo", Status: "success", TodoDone: 1, TodoTotal: 3,
			TodoLines: []clientui.TodoLine{
				{Content: "Trace the reconnect loop", Status: "completed"},
				{Content: "Fix the backoff reset", Status: "in_progress"},
				{Content: "Run the reconnect test", Status: "pending"},
			},
		}},
		{ID: "m1:rsn:0", Kind: clientui.TranscriptReasoning, Streaming: true,
			Text: "Reading the loop now: the delay comes from a cached plan built once per connection, and the retry branch never rebuilds it, so every attempt after the first keeps waiting the same 250 milliseconds while the telemetry keeps counting the failures."},
	}
	tr.SetEntries([]clientui.TranscriptEntry{entry})
	tr.setMore(false)
	tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, 760, nil, nil) }, 760, 560, ui.TesterOptions{})
	settle := func() {
		for range 8 {
			tt.Advance(60 * time.Millisecond)
			tt.Frame()
		}
	}
	settle()
	writeSnapshot(t, dir, "transcript-thought-states-light.png", tt)

	// The opened body of the arriving thought follows its end.
	if err := tt.Click("Thinking"); err != nil {
		t.Fatalf("open the arriving thought: %v", err)
	}
	settle()
	writeSnapshot(t, dir, "transcript-thought-streaming-open-light.png", tt)

	tt.SetDark(true)
	settle()
	writeSnapshot(t, dir, "transcript-thought-streaming-open-dark.png", tt)

	// The finished thought under the pointer: the label, the duration and the
	// icon brighten together, as the reference's summary-hover-text does.
	tt.SetDark(false)
	settle()
	if rect, ok := tt.Find("Thought"); ok {
		tt.Move(rect.X+8, rect.Y+rect.H/2)
	}
	settle()
	writeSnapshot(t, dir, "transcript-thought-hover-light.png", tt)
}

// TestSnapshotTranscriptReview writes the transcript's ZCode-aligned rows:
// a finished turn with its folded history, the compaction divider, tool
// summaries, the unfolded group, and an edit's diff.
func TestSnapshotTranscriptReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	h := newDesktopHarnessWith(t, wireTranscriptReview())
	tt := h.tt
	tt.SetSize(1280, 900)
	if runtime.GOOS == "darwin" {
		tt.SetTitleBar(macTrafficLights())
	}
	settle := func() {
		for range 12 {
			tt.Advance(20 * time.Millisecond)
			tt.Frame()
		}
	}
	settle()
	if !tt.HasText("Worked for 1m") {
		t.Fatalf("the transcript review fixture never rendered: %q", tt.Texts())
	}
	writeSnapshot(t, dir, "transcript-review-light.png", tt)

	// Scrolled to the top, the first prompt's bubble and its attachments
	// are part of the review too.
	h.d.transcript.list.ScrollTo(0, ui.Start)
	settle()
	writeSnapshot(t, dir, "transcript-review-top-light.png", tt)

	// The unfolded state: the history, its grouped work, and the edit's
	// diff. It is captured from the top, where the header is in view.
	if err := tt.Click("Worked for 1m"); err != nil {
		t.Fatalf("open the history: %v", err)
	}
	settle()
	if err := tt.Click("Explored 1 item, Ran 1 command, Changed 1 file"); err != nil {
		t.Fatalf("open the grouped work: %v", err)
	}
	settle()
	if err := tt.Click("Edited internal/clientkit/connection.go"); err != nil {
		t.Fatalf("open the edit diff: %v", err)
	}
	settle()
	writeSnapshot(t, dir, "transcript-review-expanded-light.png", tt)

	// The unfolded state at the end of the conversation, where the second
	// turn and its own folded run sit.
	h.d.transcript.JumpToEnd()
	settle()
	writeSnapshot(t, dir, "transcript-review-expanded-end-light.png", tt)

	// The reading column passes 800 DIPs with the side pane closed — its
	// default — so the query map appears at its left.
	settle()
	writeSnapshot(t, dir, "transcript-review-wide-light.png", tt)

	// The query map's hover states: the mark under the pointer raises the
	// mountain and its preview card opens to the right.
	mark, ok := tt.Find("Jump to query 2")
	if !ok {
		t.Fatal("find the second mark: missing")
	}
	tt.Move(mark.X+mark.W/2, mark.Y+mark.H/2)
	for range 15 {
		tt.Advance(20 * time.Millisecond)
		tt.Frame()
	}
	writeSnapshot(t, dir, "transcript-review-rail-hover-light.png", tt)

	tt.SetDark(true)
	settle()
	writeSnapshot(t, dir, "transcript-review-expanded-dark.png", tt)

	// The same hover state in the dark theme.
	mark, ok = tt.Find("Jump to query 2")
	if !ok {
		t.Fatal("find the second mark in the dark theme: missing")
	}
	tt.Move(mark.X+mark.W/2, mark.Y+mark.H/2)
	for range 15 {
		tt.Advance(20 * time.Millisecond)
		tt.Frame()
	}
	writeSnapshot(t, dir, "transcript-review-rail-hover-dark.png", tt)
}

// wireTranscriptReview is a finished two-turn session with reasoning, tool
// calls, a compaction marker, and an edit's diff, all stamped near now so
// the worked-for durations read like a real session.
func wireTranscriptReview() string {
	now := time.Now().UnixMilli()
	return fmt.Sprintf(`{
	  "session": {"id":"%s","workspaceID":"%s","directory":"/repo",
	    "title":"Fix the relay reconnect loop","status":"idle","agentID":"build","model":"openai/gpt-test","depth":0,"created":%d,"updated":%d},
	  "watermark": 100,
	  "messages": [
	    {"id":"msg_review_u1","role":"user","text":"Walk through the failing relay reconnect test and fix the backoff.","status":"complete","created":%d},
	    {"id":"msg_review_a1","role":"assistant","status":"complete","created":%d,"text":"",
	     "reasoning":[{"text":"The test fails in the reconnect backoff: the client reuses the first delay after every failed attempt. The fix belongs in the connection loop, not the transport."}],
	     "toolCalls":[
	       {"toolCallID":"call_review_read_1","tool":"read","input":{"path":"internal/clientkit/connection.go"},"status":"success",
	        "content":[{"type":"text","text":"Read file internal/clientkit/connection.go, lines 1120-1145\n1120: func (c *Connection) backoff() time.Duration {\n1121: \treturn c.delay\n1122: }"}],"durationMs":12},
	       {"toolCallID":"call_review_shell_1","tool":"shell","input":{"command":"go test ./internal/clientkit/ -run TestReconnect"},"status":"success",
	        "content":[{"type":"text","text":"ok  github.com/ijkzen/artemis/internal/clientkit  1.204s"}],"durationMs":2400},
	       {"toolCallID":"call_review_edit_1","tool":"edit","input":{"path":"internal/clientkit/connection.go","oldString":"func (c *Connection) backoff() time.Duration {\n\treturn c.delay\n}","newString":"func (c *Connection) backoff() time.Duration {\n\tc.delay = min(c.delay*2, maxReconnectDelay)\n\treturn c.delay\n}"},"status":"success",
	        "content":[{"type":"text","text":"Edited internal/clientkit/connection.go (1 replacement)"}],"durationMs":30}
	     ]},
	    {"id":"msg_review_a1_reply","role":"assistant","status":"complete","created":%d,
	     "text":"# Relay reconnect loop\n\nThe client retried at the same delay, so a flapping relay kept every tab in the same retry burst. The loop now backs off between attempts and resets on a successful frame.\n\n~~~go\nif !connected {\n\tdelay = min(delay*2, maxDelay)\n}\n~~~\n\n| Attempt | Delay |\n| --- | --- |\n| 1 | 250ms |\n| 2 | 500ms |"},
	    {"id":"msg_review_u2","role":"user","text":"Summarize the change for the release notes.","status":"complete","created":%d},
	    {"id":"msg_review_a2","role":"assistant","status":"complete","created":%d,"text":"",
	     "toolCalls":[
	       {"toolCallID":"call_review_read_2","tool":"read","input":{"path":"internal/clientkit/connection.go"},"status":"success",
	        "content":[{"type":"text","text":"Read file internal/clientkit/connection.go, lines 1120-1128\n1120: func (c *Connection) backoff() time.Duration {"}],"durationMs":9},
	       {"toolCallID":"call_review_read_3","tool":"read","input":{"path":"internal/clientkit/connection_test.go"},"status":"success",
	        "content":[{"type":"text","text":"Read file internal/clientkit/connection_test.go, lines 40-66\n40: func TestReconnectBackoff(t *testing.T) {"}],"durationMs":7},
	       {"toolCallID":"call_review_shell_2","tool":"shell","input":{"command":"git diff --stat"},"status":"success",
	        "content":[{"type":"text","text":" internal/clientkit/connection.go      | 4 +++-\n 1 file changed, 3 insertions(+), 1 deletion(-)"}],"durationMs":25}
	     ]},
	    {"id":"msg_review_a2_reply","role":"assistant","status":"complete","created":%d,
	     "text":"The reconnect loop now backs off exponentially and resets after a successful frame, so a flapping relay no longer puts every tab in the same retry burst."}
	  ],
	  "inbox": [],
	  "questions": [],
	  "todos": [],
	  "compactions": [
	    {"id":"cmp_review_a","agent":"compaction","trigger":"overflow","summary":"Earlier turns covered the relay reconnect loop.",
	     "firstKeptMessageID":"msg_review_u2","summarizedThroughMessageID":"msg_review_a1",
	     "beforeTokens":12000,"afterTokens":2400,"created":%d}
	  ]
	}`, wireSession, wireWorkspace, now-300000, now-30000,
		now-240000, now-180000, now-179999, now-60000, now-59000, now-58000, now-100000)
}

// TestSnapshotReview renders the shell to PNG files for a human or agent to
// look at. It writes nothing unless ARTEMIS_UI_SNAPSHOT names an output
// directory, so the ordinary test run stays side-effect free.
func TestSnapshotReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	h := newDesktopHarness(t)
	items := make([]string, 0, 5)
	titles := []string{
		"Fix the relay reconnect loop",
		"Add workspace switcher",
		"Review the pairing flow",
		"Refactor the transcript paging",
		"Update the mobile composer",
	}
	now := time.Now()
	for i, title := range titles {
		id := fmt.Sprintf("ses_0192f3a1-7b1c-7d2e-8f3a-123456789%03d", i)
		if i == 0 {
			id = wireSession
		}
		items = append(items, fmt.Sprintf(
			`{"id":"%s","workspaceID":"%s","directory":"/repo","title":"%s","status":"%s","depth":0,"created":%d,"updated":%d}`,
			id, wireWorkspace, title, map[bool]string{true: "busy", false: "idle"}[i == 0],
			now.Add(-time.Duration(7-i)*24*time.Hour).UnixMilli(),
			now.Add(-time.Duration(i)*time.Minute-time.Duration(i)*time.Hour).UnixMilli()))
	}
	items = append(items, fmt.Sprintf(
		`{"id":"ses_0192f3a1-7b1c-7d2e-8f3a-123456789abc","workspaceID":"%s","parentID":"%s","directory":"/repo","title":"Child: reproduce the flake","status":"idle","depth":1,"created":%d,"updated":%d}`,
		wireWorkspace, wireSession, now.Add(-6*time.Hour).UnixMilli(), now.Add(-5*time.Minute).UnixMilli()))
	h.fake.setSummaries(`{"items":[` + strings.Join(items, ",") + `]}`)
	syncBody := strings.Replace(wireSessionSync(), `"title":"Wire test"`, `"title":"Fix the relay reconnect loop"`, 1)
	syncBody = strings.Replace(syncBody, `"updated":9`, fmt.Sprintf(`"updated":%d`, now.UnixMilli()), 1)
	h.fake.setSync(wireSession, syncBody)
	server, err := h.d.Core().Server("wire")
	if err != nil {
		t.Fatalf("attach the fixture server: %v", err)
	}
	server.Connection().Suspend()
	server.Connection().Resume()
	awaitLive(t, server)
	for range 20 {
		h.tt.Frame()
		if h.tt.HasText("Child: reproduce the flake") {
			break
		}
	}
	if !h.tt.HasText("Child: reproduce the flake") {
		t.Fatalf("the fixture sessions never rendered: %q", h.tt.Texts())
	}
	h.tt.SetSize(1200, 800)
	// macOS hides the system title bar: the traffic lights float over the
	// sidebar's top band. The headless tester draws the band, not the
	// system's lights.
	if runtime.GOOS == "darwin" {
		h.tt.SetTitleBar(macTrafficLights())
	}
	h.tt.Frame()

	writeSnapshot(t, dir, "shell-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "shell-dark.png", h.tt)

	// The shell's default has the side pane closed; the open state moves
	// the toggle into the pane's own strip and narrows the reading column.
	h.tt.SetDark(false)
	h.tt.Frame()
	if err := h.tt.Click("Toggle side pane"); err != nil {
		t.Fatalf("open the side pane for the review images: %v", err)
	}
	h.tt.Advance(time.Second)
	h.tt.Frame()
	writeSnapshot(t, dir, "shell-pane-open-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "shell-pane-open-dark.png", h.tt)
	if err := h.tt.Click("Toggle side pane"); err != nil {
		t.Fatalf("close the side pane for the review images: %v", err)
	}
	h.tt.Advance(time.Second)
	h.tt.Frame()

	// A running turn: the transcript owns the state (Working + elapsed); the
	// header's title row stays quiet like the reference's.
	busy := newDesktopHarnessFull(t, wireBusySessionSync(), "", "")
	busy.tt.SetSize(1200, 800)
	busy.tt.Frame()
	writeSnapshot(t, dir, "shell-busy-light.png", busy.tt)
	busy.tt.SetDark(true)
	busy.tt.Frame()
	writeSnapshot(t, dir, "shell-busy-dark.png", busy.tt)

	// The sidebar closed: the action keeps the window's top-left corner and
	// the header takes the width back.
	h.tt.SetDark(false)
	h.tt.Frame()
	if err := h.tt.Click("Collapse sidebar"); err != nil {
		t.Fatalf("collapse the sidebar for the review images: %v", err)
	}
	h.tt.Advance(sidebarAnimation)
	h.tt.Frame()
	writeSnapshot(t, dir, "shell-sidebar-closed-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "shell-sidebar-closed-dark.png", h.tt)
	if err := h.tt.Click("Expand sidebar"); err != nil {
		t.Fatalf("expand the sidebar for the review images: %v", err)
	}
	h.tt.Advance(sidebarAnimation)
	h.tt.Frame()

	rightClickSidebarRow(t, h.tt, "Project repo")
	overlaySettle(h.tt)
	writeSnapshot(t, dir, "project-menu-dark.png", h.tt)
	h.tt.Key(0, ui.KeyEscape)
	h.tt.SetDark(false)
	h.tt.Frame()
	rightClickSidebarRow(t, h.tt, "Session Fix the relay reconnect loop")
	overlaySettle(h.tt)
	writeSnapshot(t, dir, "session-menu-light.png", h.tt)
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()

	// The server switcher's popover: the reference dropdown menu surface,
	// 256 wide with its divider spanning the panel, and the highlighted row
	// in both themes.
	if err := h.tt.Click("Server Build box"); err != nil {
		t.Fatalf("open the server switcher: %v", err)
	}
	h.tt.Frame()
	overlaySettle(h.tt)
	writeSnapshot(t, dir, "server-menu-light.png", h.tt)
	live, ok := h.tt.AccessByRole(ui.RoleMenuItemRadio, "Build box")
	if !ok {
		t.Fatalf("the server switcher never listed the live server: %q", h.tt.Texts())
	}
	h.tt.Move(live.Bounds.X+live.Bounds.W/2, live.Bounds.Y+live.Bounds.H/2)
	h.tt.Frame()
	writeSnapshot(t, dir, "server-menu-hover-light.png", h.tt)
	h.tt.Move(600, 400)
	h.tt.Frame()
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "server-menu-dark.png", h.tt)
	h.tt.Move(live.Bounds.X+live.Bounds.W/2, live.Bounds.Y+live.Bounds.H/2)
	h.tt.Frame()
	writeSnapshot(t, dir, "server-menu-hover-dark.png", h.tt)
	h.tt.Move(600, 400)
	h.tt.Frame()
	h.tt.Key(0, ui.KeyEscape)
	h.tt.SetDark(false)
	h.tt.Frame()

	// A server that never connects: its hollow dot and Disconnected status
	// show the state beside the live one.
	if _, err := h.d.Core().Attach("down", wireConnection(h.fake)); err != nil {
		t.Fatalf("attach an offline server for the review image: %v", err)
	}
	h.d.setServerName("down", "Offline box")
	h.tt.Frame()
	if err := h.tt.Click("Server Build box"); err != nil {
		t.Fatalf("open the server switcher with an offline server: %v", err)
	}
	h.tt.Frame()
	overlaySettle(h.tt)
	writeSnapshot(t, dir, "server-menu-offline-light.png", h.tt)
	h.tt.Key(0, ui.KeyEscape)
	h.tt.Frame()

	// At 200% text the menu widens with the text scale and truncates a long
	// server name to one line while its full name stays the accessible label.
	h.d.setServerName("down", "A very long offline build server name that must truncate")
	h.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	h.tt.Frame()
	if err := h.tt.Click("Server Build box"); err != nil {
		t.Fatalf("open the server switcher at 200%% text: %v", err)
	}
	h.tt.Frame()
	writeSnapshot(t, dir, "server-menu-text-200.png", h.tt)
	h.tt.Key(0, ui.KeyEscape)
	h.tt.SetPreferences(ui.Preferences{})
	h.d.setServerName("down", "Offline box")
	h.tt.Frame()

	// The sidebar's delete confirmations are dialogs over the shell, not
	// inline rows: review both in both themes.
	rightClickSidebarRow(t, h.tt, "Project repo")
	if err := h.tt.ChooseMenuItem("Delete project"); err != nil {
		t.Fatalf("open the project delete dialog: %v", err)
	}
	h.tt.Frame()
	overlaySettle(h.tt)
	writeSnapshot(t, dir, "project-delete-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "project-delete-dark.png", h.tt)
	h.tt.Key(0, ui.KeyEscape)
	h.tt.SetDark(false)
	h.tt.Frame()

	rightClickSidebarRow(t, h.tt, "Session Review the pairing flow")
	if err := h.tt.ChooseMenuItem("Delete session"); err != nil {
		t.Fatalf("open the session delete dialog: %v", err)
	}
	h.tt.Frame()
	overlaySettle(h.tt)
	writeSnapshot(t, dir, "session-delete-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "session-delete-dark.png", h.tt)
	h.tt.Key(0, ui.KeyEscape)
	h.tt.SetDark(false)
	h.tt.Frame()

	for _, width := range []int{320, 768, 1280} {
		for _, dark := range []bool{false, true} {
			tt := ui.NewTester(func(c *ui.Context) {
				c.SetTheme(h.d.themeFor(c))
				h.d.sidebar(c, sidebarWidth)
			}, width, 800)
			tt.SetDark(dark)
			tt.Frame()
			name := fmt.Sprintf("sidebar-%d-%s.png", width, map[bool]string{false: "light", true: "dark"}[dark])
			writeSnapshot(t, dir, name, tt)
		}
	}
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(h.d.themeFor(c))
		h.d.sidebar(c, sidebarWidth)
	}, 320, 800)
	tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	tt.Frame()
	writeSnapshot(t, dir, "sidebar-320-text-200.png", tt)

	// The draft state: New session opens a local conversation, and the list
	// stays unchanged until its first prompt creates the session.
	h.d.startDraft(wireWorkspace)
	h.tt.SetSize(1200, 800)
	h.tt.SetDark(false)
	h.tt.Frame()
	writeSnapshot(t, dir, "shell-draft-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "shell-draft-dark.png", h.tt)

	// The session-less landing is the same draft page: clearing the open
	// session lets ensureDraft open one. Review it at the desktop's minimum
	// width and at a wide window, in both themes.
	h.d.leaveDraft()
	h.d.mu.Lock()
	h.d.activeSessionID = ""
	h.d.mu.Unlock()
	for _, width := range []int{960, 1280} {
		for _, dark := range []bool{false, true} {
			h.tt.SetSize(width, 800)
			h.tt.SetDark(dark)
			h.tt.Frame()
			name := fmt.Sprintf("landing-%d-%s.png", width, map[bool]string{false: "light", true: "dark"}[dark])
			writeSnapshot(t, dir, name, h.tt)
		}
	}
	h.tt.SetDark(false)

	// The add-project dialog and the Settings browser that shares it. The
	// dialog is the component under review, so it gets both themes, the
	// desktop's minimum window width, and a hovered folder row.
	directories := `{"path":"/home/server","home":"/home/server","parent":"/home","items":[` +
		`{"name":"artemis","path":"/home/server/artemis","symlink":false},` +
		`{"name":"cmd","path":"/home/server/cmd","symlink":false},` +
		`{"name":"docs","path":"/home/server/docs","symlink":false},` +
		`{"name":"internal","path":"/home/server/internal","symlink":false},` +
		`{"name":".git","path":"/home/server/.git","symlink":false}],"truncated":false}`
	h.fake.setRoute("GET", "/api/v1/server/directories", 200, directories)
	h.tt.SetSize(1280, 820)
	h.tt.SetDark(false)
	h.d.quickAddWorkspace()
	awaitSettings(t, h.tt, func() bool { return h.tt.HasText("artemis") },
		"the picker's folder list")
	overlaySettle(h.tt)
	writeSnapshot(t, dir, "picker-light.png", h.tt)
	h.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	h.tt.Frame()
	writeSnapshot(t, dir, "picker-text-200.png", h.tt)
	h.tt.SetPreferences(ui.Preferences{})
	h.tt.Frame()
	if rect, ok := h.tt.Find("artemis"); ok {
		h.tt.Move(rect.X+rect.W/2, rect.Y+rect.H/2)
		h.tt.Frame()
		writeSnapshot(t, dir, "picker-hover-light.png", h.tt)
	}
	if err := h.tt.Click("artemis"); err != nil {
		t.Fatalf("select a folder for the review image: %v", err)
	}
	h.tt.Frame()
	writeSnapshot(t, dir, "picker-selected-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeSnapshot(t, dir, "picker-dark.png", h.tt)
	h.tt.SetSize(960, 620)
	h.tt.Frame()
	writeSnapshot(t, dir, "picker-min-dark.png", h.tt)
	h.tt.SetDark(false)
	h.tt.SetSize(1280, 820)
	h.tt.Frame()
	h.fake.setRoute("GET", "/api/v1/server/directories", 500,
		`{"error":{"type":"internal","code":"internal","message":"the folder is unreadable"}}`)
	h.d.workspaceBrowsePath = "/nope"
	if err := h.tt.Click("Folder path"); err != nil {
		t.Fatalf("focus the picker's path: %v", err)
	}
	h.tt.Key(0, ui.KeyEnter)
	awaitSettings(t, h.tt, func() bool { return h.tt.HasText("Could not open") },
		"the picker's load failure")
	writeSnapshot(t, dir, "picker-error-light.png", h.tt)
	if err := h.tt.Click("Cancel"); err != nil {
		t.Fatalf("close the picker: %v", err)
	}
	h.tt.Frame()

	h.fake.setRoute("GET", "/api/v1/server/directories", 200, directories)
	settings := settingsTester(t, h)
	settings.Frame()
	if err := settings.Click("Projects"); err != nil {
		t.Fatalf("open the Projects page: %v", err)
	}
	settings.Frame()
	if err := settings.Click("Browse folders"); err != nil {
		t.Fatalf("open the settings folder browser: %v", err)
	}
	awaitSettings(t, settings, func() bool { return settings.HasText("artemis") },
		"the settings folder list")
	writeSnapshot(t, dir, "settings-projects-light.png", settings)
	settings.SetDark(true)
	settings.Frame()
	writeSnapshot(t, dir, "settings-projects-dark.png", settings)
}

// TestSnapshotTranscriptPromptReview renders the measured long-prompt fold,
// its opaque circular disclosure, and the expanded state across the review
// widths and both themes.
func TestSnapshotTranscriptPromptReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	text := strings.Repeat("The reconnect loop keeps every retry at the same delay.\n", 7) +
		"Check the reset path before changing the transport."
	for _, width := range []int{320, 760, 1280} {
		for _, dark := range []bool{false, true} {
			tr := newTranscript()
			entry := turnEntry("prompt-review", text, "The complete message stays readable when expanded.")
			tr.SetEntries([]clientui.TranscriptEntry{entry})
			tr.setMore(false)
			tt := ui.NewTesterWith(func(c *ui.Context) { tr.view(c, float32(width), nil, nil) }, width, 720, ui.TesterOptions{})
			tt.SetDark(dark)
			settle := func() {
				for range 8 {
					tt.Advance(20 * time.Millisecond)
					tt.Frame()
				}
			}
			settle()
			theme := "light"
			if dark {
				theme = "dark"
			}
			writeSnapshot(t, dir, fmt.Sprintf("transcript-prompt-%d-collapsed-%s.png", width, theme), tt)
			if width == 760 {
				if err := tt.Click("Show more"); err != nil {
					t.Fatalf("expand the review prompt: %v", err)
				}
				settle()
				writeSnapshot(t, dir, fmt.Sprintf("transcript-prompt-%d-expanded-%s.png", width, theme), tt)
			}
		}
	}
}

// TestSnapshotAttachmentViewerReview writes the lightbox the image chips
// open — open, zoomed in, and dark — and the side pane's attachment
// preview tab with its bounded text.
func TestSnapshotAttachmentViewerReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	h := newDesktopHarness(t)
	shotPath := writeAttachmentPNG(t, os.TempDir(),
		"artemis-snapshot-shot.png", 400, 300)
	bitmap, err := ui.DecodeBitmap(readFile(t, shotPath))
	if err != nil {
		t.Fatalf("decode the review picture: %v", err)
	}
	tt := attachDraftChips(t, h, []AttachedFile{
		{Name: "shot.png", Thumb: bitmap},
		{Name: "second.png", Thumb: bitmap},
	})
	if err := tt.Click("Open image preview"); err != nil {
		t.Fatalf("open the lightbox: %v", err)
	}
	tt.Frame()
	overlaySettle(tt)
	writeSnapshot(t, dir, "attachment-lightbox-light.png", tt)

	// A zoomed picture: the zoom strip reads it and the picture pans.
	for i := 0; i < 2; i++ {
		tt.Wheel(640, 410, 0, -100)
	}
	tt.Frame()
	writeSnapshot(t, dir, "attachment-lightbox-zoomed-light.png", tt)

	tt.SetDark(true)
	tt.Frame()
	writeSnapshot(t, dir, "attachment-lightbox-dark.png", tt)
	tt.SetDark(false)
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// The attachment preview tab: a draft text file's bounded body.
	path := filepath.Join(os.TempDir(), "artemis-snapshot-notes.md")
	if err := os.WriteFile(path, []byte("# Draft\n\nThe bounded text the preview tab reads, with a long third line to show the wrapping and the scroll.\n"), 0o600); err != nil {
		t.Fatalf("write the review text: %v", err)
	}
	tt2 := attachDraftChips(t, h, []AttachedFile{{Name: "notes.md", Path: path}})
	if err := tt2.Click("Open text preview"); err != nil {
		t.Fatalf("open the preview: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !tt2.HasText("The bounded text") {
		// The pane's open animation runs on the tester's clock, which
		// only Advance moves.
		tt2.Advance(10 * time.Millisecond)
		tt2.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("the preview never loaded: %q", tt2.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
	// The pane rests at its saved share before the review reads it.
	tt2.Advance(300 * time.Millisecond)
	tt2.Frame()
	writeSnapshot(t, dir, "attachment-pane-light.png", tt2)
	tt2.SetDark(true)
	tt2.Frame()
	writeSnapshot(t, dir, "attachment-pane-dark.png", tt2)
}

// TestSnapshotTooltipReview writes the shared ZCode-style hover hint in
// both appearances: the Zai light/dark fill, border, radius, padding and
// 12px medium text, above its trigger.
func TestSnapshotTooltipReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	tt := ui.NewTesterWith(func(c *ui.Context) {
		c.SetTheme(clientui.ThemeFor(c.Theme().Dark))
		ui.Column(c).Padding(48, 24).Children(func() {
			b := ui.ButtonBase(c.Key("tip-anchor")).Width(96).Height(28).Label("Tooltip target")
			clientui.Tooltip(c, b, "Open settings")
		})
	}, 480, 240, ui.TesterOptions{})
	tt.Frame()
	anchor, ok := tt.Access("Tooltip target")
	if !ok {
		t.Fatal("no tooltip anchor")
	}
	tt.Move(anchor.Bounds.X+anchor.Bounds.W/2, anchor.Bounds.Y+anchor.Bounds.H/2)
	settle := func() {
		for range 12 {
			tt.Advance(20 * time.Millisecond)
			tt.Frame()
		}
	}
	settle()
	writeSnapshot(t, dir, "tooltip-light.png", tt)
	tt.SetDark(true)
	settle()
	writeSnapshot(t, dir, "tooltip-dark.png", tt)
}

// TestSnapshotCompactingReview writes the in-progress compaction divider in
// both themes, as the session shows it while session.compacting is active.
func TestSnapshotCompactingReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	h := newDesktopHarness(t)
	tt := h.tt
	tt.SetSize(1280, 900)
	if runtime.GOOS == "darwin" {
		tt.SetTitleBar(macTrafficLights())
	}
	h.fake.publish(`{"id":"evt_0192f3a0-7b1c-7d2e-8f3a-123456789abc","created":9,` +
		`"type":"session.compacting","data":{"active":true,"trigger":"manual"},"sessionID":"` + wireSession + `"}`)
	deadline := time.Now().Add(5 * time.Second)
	for !tt.HasText("Compressing context") {
		tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("the compacting marker never appeared: %q", tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
	for range 12 {
		tt.Advance(20 * time.Millisecond)
		tt.Frame()
	}
	writeSnapshot(t, dir, "transcript-compacting-light.png", tt)
	tt.SetDark(true)
	for range 12 {
		tt.Advance(20 * time.Millisecond)
		tt.Frame()
	}
	writeSnapshot(t, dir, "transcript-compacting-dark.png", tt)
}
