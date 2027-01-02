package ui

import (
	"fmt"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// TestDesktopSubagentAskShowsOnMainDockAndRepliesToChild proves a subagent's
// permission ask appears in the main session's own approval dock (both with
// the side tab closed and open in the foreground), labels its source child
// session, and posts the user's decision to the CHILD session's reply path.
func TestDesktopSubagentAskShowsOnMainDockAndRepliesToChild(t *testing.T) {
	h := newDesktopHarnessFull(t, wireSessionSync(), "", wireSubagentSummaries())
	h.fake.setSync(wireSubagentChild, wireSubagentChildSync())
	tt := h.tt
	h.d.core.SetForeground(true)

	server, err := h.d.Core().Server("wire")
	if err != nil {
		t.Fatalf("Core().Server: %v", err)
	}
	const req1 = "per_0192f3a1-7b1c-7d2e-8f3a-1234567890d1"
	const req2 = "per_0192f3a1-7b1c-7d2e-8f3a-1234567890d2"

	publishAsk := func(reqID string) {
		data := fmt.Sprintf(`{"request":{"id":%q,"sessionID":%q,`+
			`"workspaceID":%q,"toolCallID":"call_1",`+
			`"tool":"bash","action":"shell","resources":[],"required":false,"reason":"rule","createdAt":11}}`,
			reqID, wireSubagentChild, wireWorkspace)
		h.fake.publish(wireEnvelope("permission.asked", wireSubagentChild, data))
	}
	waitFor := func(desc string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			tt.Advance(20 * time.Millisecond)
			tt.Frame()
			if cond() {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s; texts=%q", desc, tt.Texts())
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	replyCount := func(sessionID, reqID string) int {
		want := "POST /api/v1/sessions/" + sessionID + "/permissions/" + reqID + "/reply"
		h.fake.mu.Lock()
		defer h.fake.mu.Unlock()
		n := 0
		for _, r := range h.fake.requests {
			if r == want {
				n++
			}
		}
		return n
	}

	// Phase 1: subagent side tab is NOT open; child is unfocused.
	publishAsk(req1)
	waitFor("child approval card on main dock", func() bool {
		h.d.mu.Lock()
		ask := h.d.sheetAsk
		h.d.mu.Unlock()
		return ask == req1 && tt.HasText("Subagent: Child run")
	})
	if !tt.HasText("done: fixed") {
		t.Fatalf("main transcript disappeared behind child approval dock: %q", tt.Texts())
	}
	if got := len(h.d.Core().Attention()); got != 0 {
		t.Fatalf("foreground root with visible child ask fired attention intents: %v", h.d.Core().Attention())
	}
	serverCore, _, ok := h.d.activeSession()
	if !ok {
		t.Fatal("active session vanished")
	}
	proj, ok := serverCore.Session(clientcore.ParseID(wireSession))
	if !ok || len(proj.Permissions) != 1 {
		t.Fatalf("root projection permissions = %+v, want 1 child ask", proj.Permissions)
	}
	h.d.replyApproval(server, &proj, proj.Permissions[0], clientcore.DecisionOnce, "")
	waitFor("first child ask to resolve and clear the dock", func() bool {
		h.d.mu.Lock()
		ask := h.d.sheetAsk
		h.d.mu.Unlock()
		return ask == "" && replyCount(wireSubagentChild, req1) == 1
	})
	if n := replyCount(wireSession, req1); n != 0 {
		t.Fatalf("child approval was posted to parent reply path %d times", n)
	}

	// Phase 2: subagent side tab OPEN alongside the main session. The child is
	// focused too, yet its approval must still land on the main session dock.
	h.d.openPaneSubagent(clientcore.ActivitySubagent{ChildSessionID: wireSubagentChild, Title: "Child run"})
	waitFor("subagent side tab focused alongside root", func() bool {
		return len(server.Focus()) == 2
	})
	publishAsk(req2)
	waitFor("child approval card while side tab open", func() bool {
		h.d.mu.Lock()
		ask := h.d.sheetAsk
		h.d.mu.Unlock()
		return ask == req2 && tt.HasText("Subagent: Child run")
	})
	for _, intent := range h.d.Core().Attention() {
		if intent.Kind == clientcore.AttentionApproval {
			t.Fatalf("approval intent fired despite visible root card: %+v", intent)
		}
	}
	_, proj2, ok := h.d.activeSession()
	if !ok || len(proj2.Permissions) != 1 || proj2.Permissions[0].ID != req2 {
		t.Fatalf("root projection while side tab open has wrong asks: %+v", proj2.Permissions)
	}
	h.d.replyApproval(server, &proj2, proj2.Permissions[0], clientcore.DecisionAlways, "")
	waitFor("second child ask settled through Always", func() bool {
		return replyCount(wireSubagentChild, req2) == 1 && projAskGone(server, req2)
	})
}

func projAskGone(server *clientcore.ServerCore, reqID clientcore.ID) bool {
	proj, ok := server.Session(clientcore.ParseID(wireSession))
	if !ok {
		return false
	}
	for _, r := range proj.Permissions {
		if r.ID == reqID {
			return false
		}
	}
	return true
}
