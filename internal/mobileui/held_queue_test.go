package mobileui

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

const mobileHeldQueueItemID = "msg_0192f3a0-7b1c-7d2e-8f3a-888888888801"

func mobileHeldQueueIdleSync() string {
	return `{
	  "session": {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	    "title":"Held session","status":"idle","agentID":"build","inboxPaused":true,"inboxPauseReason":"stopped","depth":0,"created":5,"updated":9},
	  "watermark": 100,
	  "execution": {"id":"exe_0192f3a0-7b1c-7d2e-8f3a-123456789abc","status":"interrupted","reason":"user","started":5,"ended":8},
	  "messages": [
	    {"id":"` + wireUserMsg + `","role":"user","text":"stopped mobile prompt","status":"complete","created":5},
	    {"id":"` + mobileHeldQueueItemID + `","role":"user","text":"second queued","status":"complete","created":7}
	  ],
	  "inbox": [
	    {"id":"` + mobileHeldQueueItemID + `","messageID":"` + mobileHeldQueueItemID + `","delivery":"queue","state":"pending","created":7}
	  ],
	  "questions": [], "todos": [], "compactions": []
	}`
}

func awaitMobileHeldQueue(t *testing.T, tt *ui.Tester, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("never saw %s: %q", what, tt.Texts())
}

// Invariant: mobile send under a held queue also routes through ZCode's
// clear/keep dialog (no silent enqueue behind the pause), with Esc restoring
// the draft and Clear queue posting clearQueueAndSend.
func TestMobileHeldQueueConfirmDialogAndClear(t *testing.T) {
	h := newMobileHarnessConfig(t, mobileHeldQueueIdleSync(), "", MobileConfig{})
	tt := h.tt
	awaitMobileHeldQueue(t, tt, func() bool { return tt.HasText("second queued") }, "mobile queue row")

	h.m.composer.setPrompt("mobile new prompt")
	tt.Frame()
	if !h.m.composer.send("queue") {
		t.Fatal("mobile composer.send refused draft")
	}
	awaitMobileHeldQueue(t, tt, func() bool {
		return tt.HasText("Send message?") && tt.HasText("Clear the 1 previously queued messages?")
	}, "mobile held-queue dialog")
	if h.fake.postHits("/prompt") != 0 {
		t.Fatal("mobile dialog posted prompt before confirmation")
	}

	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	awaitMobileHeldQueue(t, tt, func() bool { return !h.m.heldQueueSend.open }, "dialog closed on Esc")
	if got := h.m.composer.prompt(); got != "mobile new prompt" {
		t.Fatalf("mobile restored draft = %q, want original draft", got)
	}

	// Reopen and confirm Clear queue posts clearQueueAndSend.
	h.m.composer.setPrompt("mobile new prompt")
	tt.Frame()
	h.m.composer.send("queue")
	awaitMobileHeldQueue(t, tt, func() bool { return tt.HasText("Send message?") }, "dialog reopened")
	if err := tt.Click("Clear queue"); err != nil {
		t.Fatalf("tap Clear queue: %v", err)
	}
	awaitMobileHeldQueue(t, tt, func() bool { return h.fake.postHits("/prompt") == 1 }, "clear POST /prompt")
	body := h.fake.lastPost("/prompt")
	if !strings.Contains(body, `"heldQueueDisposition":"clearQueueAndSend"`) ||
		!strings.Contains(body, `"text":"mobile new prompt"`) {
		t.Errorf("mobile clear POST body = %s", body)
	}
}
