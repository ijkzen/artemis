package ui

import (
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
)

const wireSubagentChild = "ses_0192f3a1-7b1c-7d2e-8f3a-123456789abc"

// wireSubagentChildSync is the child session's sync read: one finished
// exchange so the read-only side pane transcript has content to show.
func wireSubagentChildSync() string {
	return `{
	  "session": {"id":"` + wireSubagentChild + `","workspaceID":"` + wireWorkspace + `",
	    "parentID":"` + wireSession + `","directory":"/repo","title":"Child run",
	    "status":"busy","agentID":"build","depth":1,"created":6,"updated":9},
	  "watermark": 20,
	  "messages": [
	    {"id":"msg_0192f3a1-7b1c-7d2e-8f3a-123456789111","role":"user","text":"child task","status":"complete","created":7},
	    {"id":"msg_0192f3a1-7b1c-7d2e-8f3a-123456789222","role":"assistant","text":"child reply","status":"complete","created":8}
	  ],
	  "inbox": [], "questions": [], "todos": [], "compactions": []
	}`
}

func wireSubagentSummaries() string {
	return `{"items":[
	  {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	   "title":"Wire test","status":"busy","depth":0,"created":5,"updated":900},
	  {"id":"` + wireSubagentChild + `","workspaceID":"` + wireWorkspace + `",
	   "parentID":"` + wireSession + `","directory":"/repo","title":"Child run",
	   "status":"busy","depth":1,"created":6,"updated":800}
	]}`
}

// TestDesktopActivityOpensSubagentSideTab protects the ZCode-style subagent
// view: the child session is not a sidebar row, its activity row opens a
// read-only right pane tab, the main session stays active, and opening the
// same child again reuses the one tab.
func TestDesktopActivityOpensSubagentSideTab(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), "", wireSubagentSummaries())
	h.fake.setSync(wireSubagentChild, wireSubagentChildSync())
	tt := h.tt
	tt.Frame()
	clickLabelled(t, tt, "Activity: Active 1")
	tt.Frame()
	overlaySettle(tt)
	clickLabelled(t, tt, "Open subagent session")
	tt.Frame()
	deadline := time.Now().Add(10 * time.Second)
	for {
		tt.Advance(20 * time.Millisecond)
		tt.Frame()
		if tt.HasText("child task") && tt.HasText("child reply") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the subagent side tab never showed its transcript: %q", tt.Texts())
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.d.mu.Lock()
	tabs := append([]string(nil), h.d.paneTabs...)
	active := h.d.activeSessionID
	paneOpen := h.d.paneOpen
	paneActive := h.d.paneActive
	h.d.mu.Unlock()
	if len(tabs) != 1 || tabs[0] != paneSubagentTabKind(wireSubagentChild) {
		t.Fatalf("pane tabs = %v, want one subagent tab", tabs)
	}
	if !paneOpen || paneActive != 0 {
		t.Fatalf("pane open=%v active=%d, want the subagent tab active", paneOpen, paneActive)
	}
	if active != wireSession {
		t.Fatalf("active session = %q, want the parent %q", active, wireSession)
	}
	// The child is not a read-only main session: selecting the parent again
	// still shows the parent transcript in the content column.
	if !tt.HasText("done: fixed") {
		t.Errorf("the main transcript left the screen: %q", tt.Texts())
	}

	// Opening the same child again reuses the tab, and the child focus joins
	// the parent's so both projections stay live.
	clickLabelled(t, tt, "Activity: Active 1")
	tt.Frame()
	overlaySettle(tt)
	clickLabelled(t, tt, "Open subagent session")
	tt.Frame()
	h.d.mu.Lock()
	again := append([]string(nil), h.d.paneTabs...)
	h.d.mu.Unlock()
	if len(again) != 1 {
		t.Fatalf("reopening created %d tabs, want the existing one reused: %v", len(again), again)
	}
	server, _ := h.d.Core().Server("wire")
	focus := server.Focus()
	if len(focus) != 2 || string(focus[0]) != wireSession || string(focus[1]) != wireSubagentChild {
		t.Errorf("focused sessions = %v, want parent and active subagent", focus)
	}
	_ = clientcore.ParseID
}
