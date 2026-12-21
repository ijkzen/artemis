package mobileui

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// The touch shell's queue panel: the queued prompts' rows above the input
// with the pause banner, the steer and remove actions posting through the
// shell, and a drag rewriting the send order, as the desktop panel does.

// queueSync is the busy fixture with a stop-paused queue and one queued
// prompt waiting.
func queueSync() string {
	sync := strings.Replace(wireSessionSync(),
		`"inbox": [],`,
		`"inbox": [
	    {"id":"`+wireUserMsg+`","messageID":"`+wireUserMsg+`","delivery":"queue","state":"pending","created":5}
	  ],`, 1)
	return strings.Replace(sync,
		`"status":"busy","agentID":"build"`,
		`"status":"busy","agentID":"build","inboxPaused":true,"inboxPauseReason":"stopped"`, 1)
}

func TestQueuePanelShowsTheRowAndRunsItNow(t *testing.T) {
	h := newMobileHarnessConfig(t, queueSync(), "", MobileConfig{})
	tt := h.tt
	tt.Frame()
	deadline := time.Now().Add(10 * time.Second)
	await := func(cond func() bool, what string) {
		t.Helper()
		for {
			tt.Frame()
			if cond() {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("never saw %s: %q", what, tt.Texts())
			}
		}
	}

	// The queued prompt is the panel's row, with the pause banner and the
	// resume above it.
	await(func() bool {
		return tt.HasText("fix the failing test") &&
			tt.HasText("The queue was paused because you stopped the current response")
	}, "the paused panel")

	// Run now promotes the item.
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions/"+wireSession+"/inbox/"+wireUserMsg+"/promote",
		http.StatusNoContent, `{}`)
	if err := tt.Click("Steer"); err != nil {
		t.Fatalf("steer the queued item: %v", err)
	}
	await(func() bool {
		return h.fake.postHits("/promote") == 1
	}, "the promote call")

	// Withdraw removes it, and the removal event empties the panel.
	h.fake.setRoute(http.MethodDelete, "/api/v1/sessions/"+wireSession+"/inbox/"+wireUserMsg,
		http.StatusNoContent, `{}`)
	if err := tt.Click("Remove queued message"); err != nil {
		t.Fatalf("remove the queued item: %v", err)
	}
	await(func() bool {
		return h.fake.deleteHits("/api/v1/sessions/"+wireSession+"/inbox/"+wireUserMsg) == 1
	}, "the withdraw call")
	// A control envelope, not a durable one: the sync's watermark has
	// already consumed every durable sequence below it.
	h.fake.publish(`{"id":"evt_0192f3a2-7b1c-7d2e-8f3a-123456789abc","created":11,` +
		`"type":"inbox.removed","data":{"itemID":"` + wireUserMsg + `","messageID":"` + wireUserMsg + `"},` +
		`"sessionID":"` + wireSession + `"}`)
	await(func() bool {
		return !tt.HasText("Remove queued message")
	}, "the panel to empty")
}
