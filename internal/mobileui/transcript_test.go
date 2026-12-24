package mobileui

import (
	"fmt"
	"strings"
	"testing"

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
