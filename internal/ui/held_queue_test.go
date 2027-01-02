package ui

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

const heldQueueItemTestID = "msg_0192f3a0-7b1c-7d2e-8f3a-999999999901"

// heldQueueIdleSync builds an idle session left with a stop-paused queue
// holding one pending item ("second queued"); the interrupted prompt is in
// messages and NOT in inbox, matching the server after ADR-0045.
func heldQueueIdleSync() string {
	return `{
	  "session": {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	    "title":"Held session","status":"idle","agentID":"build","inboxPaused":true,"inboxPauseReason":"stopped","depth":0,"created":5,"updated":9},
	  "watermark": 100,
	  "execution": {"id":"exe_0192f3a0-7b1c-7d2e-8f3a-123456789abc","status":"interrupted","reason":"user","started":5,"ended":8},
	  "messages": [
	    {"id":"` + wireUserMsg + `","role":"user","text":"stopped prompt text","status":"complete","created":5},
	    {"id":"` + heldQueueItemTestID + `","role":"user","text":"second queued","status":"complete","created":7}
	  ],
	  "inbox": [
	    {"id":"` + heldQueueItemTestID + `","messageID":"` + heldQueueItemTestID + `","delivery":"queue","state":"pending","created":7}
	  ],
	  "questions": [], "todos": [], "compactions": []
	}`
}

// Invariant (ZCode choice + cancel restore): submitting a new message while
// idle with a held queue opens the clear/keep confirmation without posting
// anything; Esc closes it and restores the draft into the composer.
func TestDesktopHeldQueueConfirmCancelRestoresDraft(t *testing.T) {
	h, tt := queueHarness(t, heldQueueIdleSync())
	awaitQueue(t, tt, func() bool {
		return tt.HasText("second queued") && tt.HasText("stopped prompt text")
	}, "held queue row and stopped prompt bubble")

	h.d.composer.setPrompt("draft to preserve")
	tt.Frame()
	if !h.d.composer.send("queue") {
		t.Fatal("composer.send refused a non-empty idle draft")
	}
	awaitQueue(t, tt, func() bool {
		return tt.HasText("You're about to send a message. Clear the 1 previously queued messages?")
	}, "held-queue confirmation dialog")
	if got := h.fake.postHits("/prompt"); got != 0 {
		t.Fatalf("POST /prompt fired before user confirmed dialog: %d", got)
	}

	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	awaitQueue(t, tt, func() bool { return !h.d.heldQueueSend.open }, "dialog to close on Esc")
	if got := h.d.composer.prompt(); got != "draft to preserve" {
		t.Errorf("restored draft = %q, want %q", got, "draft to preserve")
	}
	if got := h.fake.postHits("/prompt"); got != 0 {
		t.Errorf("cancelled dialog posted %d prompts, want 0", got)
	}
}

// Invariant: each confirmation button posts its own heldQueueDisposition with
// the frozen expectedHeldQueueItemIds and does not put the draft back.
func TestDesktopHeldQueueConfirmButtonsPostDisposition(t *testing.T) {
	cases := []struct {
		name  string
		label string
		want  string
	}{
		{"keep", "Send message", `"heldQueueDisposition":"keepQueueAndSend"`},
		{"clear", "Clear queue", `"heldQueueDisposition":"clearQueueAndSend"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, tt := queueHarness(t, heldQueueIdleSync())
			awaitQueue(t, tt, func() bool { return tt.HasText("second queued") }, "queue row")

			h.d.composer.setPrompt("new prompt body")
			tt.Frame()
			if !h.d.composer.send("queue") {
				t.Fatal("composer.send refused draft")
			}
			awaitQueue(t, tt, func() bool { return tt.HasText("Send message?") }, "dialog title")
			if err := tt.Click(tc.label); err != nil {
				t.Fatalf("click %q: %v", tc.label, err)
			}
			awaitQueue(t, tt, func() bool { return h.fake.postHits("/prompt") == 1 }, "one prompt POST")

			body := h.fake.lastPost("/prompt")
			if !strings.Contains(body, tc.want) ||
				!strings.Contains(body, `"text":"new prompt body"`) ||
				!strings.Contains(body, `"expectedHeldQueueItemIds":["`+heldQueueItemTestID+`"]`) {
				t.Errorf("prompt POST body = %s, missing %s with frozen IDs and text", body, tc.want)
			}
			if h.d.heldQueueSend.open {
				t.Error("confirmation dialog still open after action")
			}
		})
	}
}
