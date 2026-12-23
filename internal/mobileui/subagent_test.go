package mobileui

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// wireSubagentSessionSync is the fixture session's sync read with one
// running subagent child, so the activity capsule carries its open row.
func wireSubagentSessionSync() string {
	started := time.Now().UnixMilli() - 30_000
	return strings.Replace(wireSessionSync(), `"todos": []`,
		`"todos": [],
	  "subagents": [{"childSessionID":"`+wireSession2+`","sessionID":"`+wireSession+`",
	    "workspaceID":"`+wireWorkspace+`","title":"Explore the plan","status":"running",
	    "startedAt":`+strconv.FormatInt(started, 10)+`,"depth":1}]`, 1)
}

// wireChildSessionSync is the child session's sync read: one finished
// prompt and reply the subagent panel renders.
func wireChildSessionSync() string {
	return `{
	  "session": {"id":"` + wireSession2 + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	    "title":"Explore the plan","status":"busy","agentID":"explore","model":"openai/gpt-test","depth":1,"created":6,"updated":9},
	  "watermark": 100,
	  "messages": [
	    {"id":"msg_child_u","role":"user","text":"scout the parser","status":"complete","created":6},
	    {"id":"msg_child_a","role":"assistant","text":"found three candidates","status":"complete","created":7}
	  ],
	  "inbox": [],
	  "questions": [],
	  "todos": [],
	  "compactions": []
	}`
}

// TestMobileSubagentPanelAtTabletWidth protects the tablet's subagent
// parity with the desktop side pane: opening the child from the activity
// capsule shows its read-only conversation in the right panel alongside
// the parent's, and the child joins the focus set so its projection stays
// live.
func TestMobileSubagentPanelAtTabletWidth(t *testing.T) {
	h := newMobileHarnessSync(t, wireSubagentSessionSync(), "")
	h.fake.setSync(wireSession2, wireChildSessionSync())
	h.tt.SetSize(1280, 844)
	h.tt.Frame()
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Activity: Active 1") },
		"the activity capsule to show the running child")
	if err := h.tt.Click("Activity: Active 1"); err != nil {
		t.Fatalf("open the activity popover: %v", err)
	}
	overlaySettle(h.tt)
	if err := h.tt.Click("Open subagent session"); err != nil {
		t.Fatalf("open the subagent: %v", err)
	}
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		return tt.HasText("scout the parser") && tt.HasText("found three candidates")
	}, "the child's conversation to show in the panel")
	if !h.m.panelOpen || !strings.HasPrefix(h.m.panelTab, mobilePanelTabSubagent) {
		t.Errorf("panelOpen=%v panelTab=%q, want the subagent tab", h.m.panelOpen, h.m.panelTab)
	}
	// The parent page stays put behind the panel.
	if !h.tt.HasText("fix the failing test") {
		t.Errorf("the parent's transcript left the screen: %q", h.tt.Texts())
	}
}
