package mobileui

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

const mobileWireCompaction = `{"id":"cmp_0192f3a0-7b1c-7d2e-8f3a-123456789abc","agent":"compaction","trigger":"manual",` +
	`"summary":"Objective: test","firstKeptMessageID":"msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc",` +
	`"summarizedThroughMessageID":"msg_0192f3a0-7b1c-7d2e-8f3a-123456789abc",` +
	`"beforeTokens":100,"afterTokens":20,"created":5}`

const mobileWireConfigRevision = `{"revision":"cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","scope":"project",` +
	`"workspaceID":"ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc","sources":[],"diagnostics":[],"values":{},"updated":7}`

// idleSessionSync is the mobile fixture with its running execution removed, so
// the slash panel offers /compact.
func idleSessionSync(t *testing.T) string {
	t.Helper()
	running := `"execution": {"id":"exe_0192f3a0-7b1c-7d2e-8f3a-123456789abc","status":"running","started":5},`
	idle := strings.Replace(wireSessionSync(), running, "", 1)
	if idle == wireSessionSync() {
		t.Fatal("the mobile fixture no longer carries the running execution")
	}
	return idle
}

// The touch slash panel's /compact row posts the compact endpoint on an idle
// session and clears the trigger word without sending a prompt.
func TestMobileSlashCompactPostsAndClearsDraft(t *testing.T) {
	h := newMobileHarnessSync(t, idleSessionSync(t), "")
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions/"+wireSession+"/compact", http.StatusOK, mobileWireCompaction)
	if err := h.tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	h.tt.Type("/compact")
	h.tt.Frame()
	if !h.tt.HasText("/compact") {
		t.Fatalf("the compact action is missing: %q", h.tt.Texts())
	}
	if err := h.tt.Click("/compact"); err != nil {
		t.Fatalf("the compact row is not clickable: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for h.fake.postHits("/compact") == 0 {
		h.tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("the compact endpoint was never called")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := h.m.composer.prompt(); got != "" {
		t.Errorf("draft = %q, want the trigger word cleared", got)
	}
	if got := h.fake.postHits("/prompt"); got != 0 {
		t.Errorf("prompt posts = %d, want none from a local action", got)
	}
}

// A running session hides /compact while /reload stays available and reloads
// the focused workspace's configuration.
func TestMobileSlashReloadPostsWorkspaceReload(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.setRoute(http.MethodPost, "/api/v1/config/reload", http.StatusOK, mobileWireConfigRevision)
	if err := h.tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	h.tt.Type("/")
	h.tt.Frame()
	if h.tt.HasText("/compact") {
		t.Errorf("the compact action showed on a running session: %q", h.tt.Texts())
	}
	if !h.tt.HasText("/reload") {
		t.Fatalf("the reload action is missing: %q", h.tt.Texts())
	}
	if err := h.tt.Click("/reload"); err != nil {
		t.Fatalf("the reload row is not clickable: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for h.fake.postHits("/reload") == 0 {
		h.tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("the config reload endpoint was never called")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := h.m.composer.prompt(); got != "" {
		t.Errorf("draft = %q, want the trigger word cleared", got)
	}
}

// A second /compact tap while the first is still in flight is refused locally
// instead of racing the server's compacting reservation.
func TestMobileSlashCompactRejectsASecondInFlightRequest(t *testing.T) {
	h := newMobileHarness(t)
	h.m.mu.Lock()
	h.m.compacting = map[string]bool{wireSession: true}
	h.m.mu.Unlock()
	h.m.compactActiveSession()
	if got := h.fake.postHits("/compact"); got != 0 {
		t.Errorf("compact posts = %d, want none for a duplicate request", got)
	}
	if got := h.m.composer.notice; got != "composer.slash.compacting" {
		t.Errorf("notice = %q, want composer.slash.compacting", got)
	}
}
