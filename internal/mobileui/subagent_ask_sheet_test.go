package mobileui

import (
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// TestMobileSubagentAskOpensSheetOnRootAndRepliesToChild proves a pending
// subagent permission opens the root session's bottom sheet (with the source
// subagent label) and routes the reply to the child's session URL.
func TestMobileSubagentAskOpensSheetOnRootAndRepliesToChild(t *testing.T) {
	h := newMobileHarness(t)
	tt := h.tt

	childAskID := "per_0192f3a1-7b1c-7d2e-8f3a-1234567890e1"
	childPath := "/api/v1/sessions/" + wireSession2 + "/permissions/" + childAskID + "/reply"
	h.fake.mu.Lock()
	h.fake.routes["POST "+childPath] = routeAnswer{
		status: 200,
		body:   `{"requestID":"` + childAskID + `","sessionID":"` + wireSession2 + `","decision":"once","actor":"local","at":12}`,
	}
	h.fake.mu.Unlock()

	// Open the parent session's detail page and focus it in the foreground.
	h.m.selectSession(wireWorkspace, wireSession)
	deadline := time.Now().Add(10 * time.Second)
	for {
		tt.Frame()
		h.m.mu.Lock()
		active := h.m.activeSessionID
		h.m.mu.Unlock()
		if active == wireSession {
			if _, ok := h.server.Session(clientcore.ParseID(wireSession)); ok {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("root session detail never opened")
		}
		time.Sleep(5 * time.Millisecond)
	}

	h.fake.publish(wireEnvelope("permission.asked", wireSession2,
		`{"request":{"id":"`+childAskID+`","sessionID":"`+wireSession2+`",`+
			`"workspaceID":"`+wireWorkspace+`","toolCallID":"call_m1",`+
			`"tool":"bash","action":"shell","resources":[],"required":false,"reason":"rule","createdAt":11}}`))

	deadline = time.Now().Add(10 * time.Second)
	for {
		tt.Advance(20 * time.Millisecond)
		tt.Frame()
		h.m.mu.Lock()
		open := h.m.sheetAsk == childAskID && h.m.sheetOpen != nil && *h.m.sheetOpen
		h.m.mu.Unlock()
		if open && tt.HasText("Subagent: Child run") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("mobile child approval sheet never showed: ask texts=%q", tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}

	server, proj, ok := h.m.activeSession()
	if !ok || len(proj.Permissions) != 1 {
		t.Fatalf("mobile root projection lacks child ask: %+v", proj.Permissions)
	}
	h.m.replyApproval(server, &proj, proj.Permissions[0], clientcore.DecisionOnce, "")

	postCount := func() int {
		h.fake.mu.Lock()
		defer h.fake.mu.Unlock()
		return h.fake.gets["POST "+childPath]
	}
	deadline = time.Now().Add(10 * time.Second)
	for postCount() != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("reply never posted once to child URL %s; count=%d", childPath, postCount())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestMobileSubagentAskOpensSheetWhenPanelChildFocused mirrors the desktop
// foreground trap: with the subagent's own read-only panel tab open, the child
// is focused too, and its ask must still surface on the main session sheet.
func TestMobileSubagentAskOpensSheetWhenPanelChildFocused(t *testing.T) {
	h := newMobileHarness(t)
	tt := h.tt
	m := h.m
	m.core.SetForeground(true)

	m.selectSession(wireWorkspace, wireSession)
	m.openPanelSubagent(wireSession2, "Child run")
	deadline := time.Now().Add(10 * time.Second)
	for {
		tt.Frame()
		m.mu.Lock()
		active := m.activeSessionID
		m.mu.Unlock()
		if active == wireSession && len(h.server.Focus()) == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("root and child panel focus never established: focus=%v", h.server.Focus())
		}
		time.Sleep(5 * time.Millisecond)
	}
	m.core.SetForeground(true)

	childAskID := "per_0192f3a1-7b1c-7d2e-8f3a-1234567890e2"
	h.fake.publish(wireEnvelope("permission.asked", wireSession2,
		`{"request":{"id":"`+childAskID+`","sessionID":"`+wireSession2+`",`+
			`"workspaceID":"`+wireWorkspace+`","toolCallID":"call_m2",`+
			`"tool":"bash","action":"shell","resources":[],"required":false,"reason":"rule","createdAt":11}}`))

	deadline = time.Now().Add(10 * time.Second)
	for {
		tt.Advance(20 * time.Millisecond)
		tt.Frame()
		m.mu.Lock()
		ask := m.sheetAsk
		m.mu.Unlock()
		if ask == childAskID && tt.HasText("Subagent: Child run") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("sheet never showed with child panel focused: sheetAsk=%q texts=%q", ask, tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
	for _, intent := range m.Core().Attention() {
		if intent.Kind == clientcore.AttentionApproval {
			t.Fatalf("foreground approval intent fired despite visible sheet: %+v", intent)
		}
	}
}
