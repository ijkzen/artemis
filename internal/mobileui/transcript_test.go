package mobileui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/ijkzen/artemis/internal/clientui"
)

// wireLongSessionSync builds a sync read with turns turns: one user message
// and one assistant reply per turn, so the transcript pages past the
// newest-page bound.
func wireLongSessionSync(turns int) string {
	var messages strings.Builder
	for i := 0; i < turns; i++ {
		fmt.Fprintf(&messages, `{"id":"msg_user_%d","role":"user","text":"question %d","status":"complete","created":%d},`, i, i, 10+i*2)
		fmt.Fprintf(&messages, `{"id":"msg_reply_%d","role":"assistant","text":"answer %d","status":"complete","created":%d},`, i, i, 11+i*2)
	}
	msgs := strings.TrimSuffix(messages.String(), ",")
	return `{
	  "session": {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	    "title":"Wire test","status":"idle","agentID":"build","model":"openai/gpt-test","depth":0,"created":5,"updated":9},
	  "watermark": 100,
	  "messages": [` + msgs + `],
	  "inbox": [],
	  "questions": [],
	  "todos": [],
	  "compactions": []
	}`
}

// TestMobileTranscriptPagesAndJumps protects the transcript's desktop
// parity: a long session opens on the newest page with a Load earlier
// anchor, the anchor prepends the older rows, scrolling up shows the
// jump-to-latest pill, and the pill returns the list to its end.
func TestMobileTranscriptPagesAndJumps(t *testing.T) {
	h := newMobileHarnessSync(t, wireLongSessionSync(45), "")
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("question 44") },
		"the newest turn to show")
	if h.tt.HasText("question 0") {
		t.Fatalf("the transcript opened with rows above the newest page: %q", h.tt.Texts())
	}
	if !h.tt.HasText("Load earlier messages") {
		t.Fatalf("the load-earlier anchor is missing: %q", h.tt.Texts())
	}
	if err := h.tt.Click("Load earlier messages"); err != nil {
		t.Fatalf("load earlier: %v", err)
	}
	h.tt.Frame()
	// The prepend anchors the viewport on the rows it held and the list
	// keeps following its end, so no jump pill shows until the reader
	// scrolls away (TR-06).
	if _, ok := h.tt.AccessByRole(ui.RoleButton, "Jump to latest"); ok {
		t.Fatalf("the jump pill showed while the list sat at its end")
	}
	// The older page shows once the reader scrolls up to it (completed turns
	// each carry a Worked status header, so give the scroll enough distance).
	for i := 0; i < 80 && !h.tt.HasText("question 0"); i++ {
		h.tt.Scroll(195, 300, 0, -1200)
		h.tt.Frame()
	}
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("question 0") },
		"the older page to prepend")
	if _, ok := h.tt.AccessByRole(ui.RoleButton, "Jump to latest"); !ok {
		t.Fatalf("the jump pill is missing after scrolling up: %q", h.tt.Texts())
	}
	if err := h.tt.Click("Jump to latest"); err != nil {
		t.Fatalf("jump to latest: %v", err)
	}
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("question 44") },
		"the jump to return to the newest turn")
}

// TestMobileTranscriptQueryMapAtTabletWidth protects the wide layout's
// query map parity: at the tablet width the navigator rides the
// transcript's left and a mark's tap jumps to its turn.
func TestMobileTranscriptQueryMapAtTabletWidth(t *testing.T) {
	h := newMobileHarnessSync(t, wireLongSessionSync(45), "")
	h.tt.SetSize(1280, 844)
	h.tt.Frame()
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("question 44") },
		"the tablet layout to open the session")
	if _, ok := h.tt.AccessByRole(ui.RoleNavigation, "Conversation query map"); !ok {
		t.Fatalf("the query map is missing at the tablet width: %q", h.tt.Texts())
	}
}

// Mobile's history-folding sync only auto-folds a normal finished turn with a
// trailing reply; forced-open turns keep their disclosure flag untouched.
func TestMobileSyncHistoryFoldingSkipsForcedOpenTurns(t *testing.T) {
	m := &Mobile{}
	open := func(v bool) *bool { return &v }
	m.open = map[string]*bool{
		"history:ok":   open(true),
		"history:fail": open(true),
		"history:notx": open(true),
	}
	entries := []clientui.TranscriptEntry{
		{ID: "ok", Turn: &clientui.TranscriptTurn{ID: "ok", Running: false, DurationMS: 1500,
			User: &clientui.TranscriptRow{ID: "u1", Text: "a"},
			Text: &clientui.TranscriptRow{ID: "a1", Text: "reply"}}},
		{ID: "fail", Turn: &clientui.TranscriptTurn{ID: "fail", Running: false, Failed: true,
			User: &clientui.TranscriptRow{ID: "u2", Text: "b"}}},
		{ID: "notx", Turn: &clientui.TranscriptTurn{ID: "notx", Running: false,
			User: &clientui.TranscriptRow{ID: "u3", Text: "c"},
			Work: []clientui.TranscriptRow{{ID: "t", Kind: clientui.TranscriptTool}}}},
	}
	// Record previous running=true for all three so transitions fire.
	m.running = map[string]bool{"ok": true, "fail": true, "notx": true}
	m.syncHistoryFolding(entries)
	if *m.open["history:ok"] {
		t.Fatal("normal finished turn did not auto-fold")
	}
	if !*m.open["history:fail"] || !*m.open["history:notx"] {
		t.Fatal("forced-open turn had its open flag cleared")
	}
}

// TestMobileTranscriptMarginsMatchComposer protects DESIGN.md's mobile rule
// that the single-column body and the composer share the 16-DIP page inset:
// the transcript's content edges sit flush with the composer well's outer
// box (16 and width-16), never double-inset to 32 by a second list padding.
func TestMobileTranscriptMarginsMatchComposer(t *testing.T) {
	h := newMobileHarnessSync(t, wireLongSessionSync(3), "")
	h.tt.SetSize(390, 844)
	auditSettle(h.tt, auditMotionPrefs)
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("answer 2") },
		"the newest finished reply to render")

	// Left-aligned reply text starts at the content column's left edge.
	reply, ok := h.tt.Find("answer 2")
	if !ok {
		t.Fatalf("reply text geometry missing: %q", h.tt.Texts())
	}
	// Bubbles are right-aligned inside the full-width prompt row, so the
	// lowest visible bubble's right edge is the content column's right edge.
	var bubbleRight float32
	for _, info := range h.tt.AccessAll() {
		if info.Role == ui.RoleGroup && info.Name == "Your message" &&
			info.Bounds.W > 0 && info.Bounds.Y > 48 && info.Bounds.Y < 600 {
			if r := info.Bounds.X + info.Bounds.W; r > bubbleRight {
				bubbleRight = r
			}
		}
	}
	if bubbleRight == 0 {
		t.Fatalf("no visible prompt bubble found: %q", h.tt.Texts())
	}

	// Scan a row through the middle of the composer well (clear of its 16-DIP
	// rounded corners) for the well's solid InputSurface fill span.
	editor, ok := h.tt.Access("Message the agent…")
	if !ok {
		t.Fatalf("composer editor missing from accessibility tree")
	}
	surface := rgba8(clientui.InputSurface(clientui.ThemeFor(false)))
	img := h.tt.Image()
	y := int(editor.Bounds.Y) + int(editor.Bounds.H)/2
	wellMinX, wellMaxX := -1, -1
	for x := 0; x < 390; x++ {
		if rgbaAt(img, x, y) == surface {
			if wellMinX < 0 {
				wellMinX = x
			}
			wellMaxX = x
		}
	}
	if wellMinX < 0 {
		t.Fatalf("composer well fill not found on scanline y=%d", y)
	}
	// The well's 0.5-DIP hairline sits outside its solid interior fill:
	// interior [17..372] on a 390-wide screen means an outer box of 16..374.
	wellLeft := float32(wellMinX) - 1
	wellRight := float32(wellMaxX) + 2

	abs := func(v float32) float32 {
		if v < 0 {
			return -v
		}
		return v
	}
	if abs(reply.X-16) > 1 || abs(wellLeft-16) > 2 {
		t.Errorf("left edge misaligned: content=%v composer well=%v (want both 16)", reply.X, wellLeft)
	}
	if abs(bubbleRight-374) > 1 || abs(wellRight-374) > 2 {
		t.Errorf("right edge misaligned: content=%v composer well=%v (want both 374)", bubbleRight, wellRight)
	}
	if abs(reply.X-wellLeft) > 2 || abs(bubbleRight-wellRight) > 2 {
		t.Errorf("content and composer edges differ: left %v vs %v, right %v vs %v",
			reply.X, wellLeft, bubbleRight, wellRight)
	}
}

// TestMobileTranscriptScrollsWithoutScrollbar protects the mobile session
// reading surface: the transcript list draws no overlay scrollbar (proven by
// a sentinel magenta theme scrollbar color while the pointer hovers over the
// list and while scrolling), while scrolling still moves the list and the
// content keeps its 16-DIP right margin.
func TestMobileTranscriptScrollsWithoutScrollbar(t *testing.T) {
	h := newMobileHarnessSync(t, wireLongSessionSync(45), "")
	h.tt.SetSize(390, 844)
	auditSettle(h.tt, auditMotionPrefs)
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("question 44") },
		"the newest turn to load into the shell transcript")

	const sentinelR, sentinelG, sentinelB = 255, 0, 255
	magentaPixels := func(tt *ui.Tester) int {
		img := tt.Image()
		n := 0
		for y := 0; y < img.Bounds().Dy(); y++ {
			for x := 0; x < img.Bounds().Dx(); x++ {
				c := img.RGBAAt(x, y)
				if c.R == sentinelR && c.G == sentinelG && c.B == sentinelB {
					n++
				}
			}
		}
		return n
	}

	tr := newMobileTranscript()
	tr.setEntries(transcriptEntriesForSession(h.m, wireSession), true)
	tt := ui.NewTester(func(c *ui.Context) {
		th := clientui.ThemeFor(false)
		th.Scrollbar = ui.RGB(sentinelR, sentinelG, sentinelB)
		c.SetTheme(th)
		ui.Column(c).Fill().Background(th.Background).Padding(0, clientui.Space16).Children(func() {
			h.m.transcriptViewWith(c, &tr)
		})
	}, 390, 844)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	if !tr.list.AtEnd() {
		tr.list.ScrollToEnd()
		tt.Frame()
	}
	if !tr.list.AtEnd() {
		t.Fatalf("transcript did not open at its newest end")
	}

	// Hover in the middle of the list: an unhidden overlay scrollbar shows
	// its track/thumb on hover, and would sit over the content's right edge.
	tt.Move(195, 300)
	tt.Frame()
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if n := magentaPixels(tt); n != 0 {
		t.Fatalf("scrollbar painted on hover: %d sentinel scrollbar pixels", n)
	}

	// Scrolling still moves the visible window and still draws no scrollbar.
	beforeFirst, _ := tr.list.Visible()
	tt.Scroll(195, 300, 0, -1200)
	tt.Frame()
	afterFirst, _ := tr.list.Visible()
	if afterFirst >= beforeFirst || tr.list.AtEnd() {
		t.Fatalf("transcript did not scroll away from the end: first row %d -> %d, atEnd=%v",
			beforeFirst, afterFirst, tr.list.AtEnd())
	}
	if n := magentaPixels(tt); n != 0 {
		t.Fatalf("scrollbar painted while scrolling: %d sentinel scrollbar pixels", n)
	}

	// Content right edge still aligns with the composer inset (390-16=374).
	var bubbleRight float32
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleGroup && info.Name == "Your message" && info.Bounds.W > 0 {
			if r := info.Bounds.X + info.Bounds.W; r > bubbleRight {
				bubbleRight = r
			}
		}
	}
	if bubbleRight < 373 || bubbleRight > 375 {
		t.Fatalf("content right edge moved: bubble right=%v, want 374", bubbleRight)
	}
}
