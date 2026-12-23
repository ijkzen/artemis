package ui

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// The queue panel's interactions: withdraw removes, run-now promotes, the
// paused banner resumes, and the edit flow takes a lock, loads the item into
// the composer, and submits the replacement. Every effect is a call the wire
// server records, and the wire server answers each one.

// queueHarness is a busy session whose sync carries one pending queue item.
func queueHarness(t *testing.T, sync string) (*desktopHarness, *ui.Tester) {
	t.Helper()
	h := newDesktopHarnessFull(t, sync, "", "")
	h.tt.Frame()
	return h, h.tt
}

// queueSessionSync builds the busy fixture's session with one queued prompt
// waiting. locked adds another editor's edit lock.
func queueSessionSync(locked bool) string {
	inboxItem := `{"id":"` + wireUserMsg + `","messageID":"` + wireUserMsg + `","delivery":"queue","state":"pending","created":5`
	if locked {
		inboxItem += `,"editLock":{"editor":"ed_other"}`
	}
	inboxItem += `}`
	return strings.Replace(wireBusySessionSync(),
		`"inbox": [
	    {"id":"`+wireSession+`","messageID":"`+wireUserMsg+`","delivery":"queue","state":"pending","created":5}
	  ],`,
		`"inbox": [
	    `+inboxItem+`
	  ],`, 1)
}

// withPausedQueue teaches the busy fixture's session row the queue's stop
// pause.
func withPausedQueue(sync string) string {
	return strings.Replace(sync,
		`"status":"busy","agentID":"build"`,
		`"status":"busy","agentID":"build","inboxPaused":true,"inboxPauseReason":"stopped"`, 1)
}

// clickQueueAction presses one queued row's action by its accessible label.
func clickQueueAction(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if err := tt.Click(label); err != nil {
		t.Fatalf("click %q: %v", label, err)
	}
}

func awaitQueue(t *testing.T, tt *ui.Tester, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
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

func TestQueuePanelRendersThePausedBannerAndResumes(t *testing.T) {
	h, tt := queueHarness(t, withPausedQueue(queueSessionSync(false)))

	// The queued prompt is the panel's row, with the pause banner above it:
	// the session's sync carries the stopped pause.
	awaitQueue(t, tt, func() bool {
		return tt.HasText("fix the failing test") &&
			tt.HasText("The queue was paused because you stopped the current response")
	}, "the paused panel")

	// Resume posts the resume and clears the banner from the projection's
	// session row through the durable event.
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions/"+wireSession+"/inbox/resume",
		http.StatusNoContent, `{}`)
	clickQueueAction(t, tt, "Continue")
	awaitQueue(t, tt, func() bool {
		return h.fake.postHits("/resume") == 1
	}, "the resume call")
	// The durable event clears the projection's pause, and the banner with
	// it.
	h.fake.publish(wireEnvelope("inbox.resumed", wireSession, `{}`))
	awaitQueue(t, tt, func() bool {
		return !tt.HasText("The queue was paused because you stopped the current response")
	}, "the banner to clear")
}

func TestQueuePanelWithdrawsAndRunsNow(t *testing.T) {
	h, tt := queueHarness(t, withPausedQueue(queueSessionSync(false)))
	awaitQueue(t, tt, func() bool {
		return tt.HasText("fix the failing test")
	}, "the queued row")

	// Run now promotes the item: the promote POST carries no body.
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions/"+wireSession+"/inbox/"+wireUserMsg+"/promote",
		http.StatusAccepted, `{}`)
	clickQueueAction(t, tt, "Steer")
	awaitQueue(t, tt, func() bool {
		return h.fake.postHits("/promote") == 1
	}, "the promote call")

	// Withdraw deletes the item, and the removal event empties the panel.
	h.fake.setRoute(http.MethodDelete, "/api/v1/sessions/"+wireSession+"/inbox/"+wireUserMsg,
		http.StatusNoContent, `{}`)
	clickQueueAction(t, tt, "Remove queued message")
	awaitQueue(t, tt, func() bool {
		return h.fake.deleteHits("/"+wireUserMsg) == 1
	}, "the withdraw call")
	h.fake.publish(wireEnvelope("inbox.removed", wireSession,
		`{"itemID":"`+wireUserMsg+`","messageID":"`+wireUserMsg+`"}`))
	awaitQueue(t, tt, func() bool {
		return !tt.HasText("Remove queued message")
	}, "the panel to empty")
}

func TestQueuePanelShowsAnotherEditorsLock(t *testing.T) {
	h, tt := queueHarness(t, withPausedQueue(queueSessionSync(true)))

	// The sync's item carries another editor's lock: the row shows the held
	// notice with its release, and no actions.
	awaitQueue(t, tt, func() bool {
		return tt.HasText("Being edited in another window or device") && tt.HasText("Release")
	}, "the held notice")

	// Releasing posts the release for another editor's lock.
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions/"+wireSession+"/inbox/"+wireUserMsg+"/release",
		http.StatusNoContent, `{}`)
	clickQueueAction(t, tt, "Release")
	awaitQueue(t, tt, func() bool {
		return h.fake.postHits("/release") == 1
	}, "the release call")
}

func TestQueuePanelEditFlowLocksEditsAndReleases(t *testing.T) {
	h, tt := queueHarness(t, withPausedQueue(queueSessionSync(false)))
	awaitQueue(t, tt, func() bool {
		return tt.HasText("Edit")
	}, "the row actions")

	// Edit takes the lock and loads the text into the composer.
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions/"+wireSession+"/inbox/"+wireUserMsg+"/lock",
		http.StatusNoContent, `{}`)
	clickQueueAction(t, tt, "Edit")
	awaitQueue(t, tt, func() bool {
		return tt.HasText("Editing a queued message") && h.fake.postHits("/lock") == 1
	}, "the edit bar")
	if body := h.fake.lastPost("/lock"); !strings.Contains(body, "editor") {
		t.Errorf("lock body = %q, want the editor identity", body)
	}

	// The composer's draft now holds the item's text; submit replaces in
	// place.
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type(" and also the docs")
	h.fake.setRoute("PATCH", "/api/v1/sessions/"+wireSession+"/inbox/"+wireUserMsg,
		http.StatusNoContent, `{}`)
	tt.Key(0, ui.KeyEnter)
	awaitQueue(t, tt, func() bool {
		return h.fake.postHits("/"+wireUserMsg) == 1
	}, "the edit submit")
	if body := h.fake.lastPost("/" + wireUserMsg); !strings.Contains(body, "fix the failing test and also the docs") {
		t.Errorf("edit body = %q, want the replaced text", body)
	}
	awaitQueue(t, tt, func() bool {
		return !tt.HasText("Editing a queued message")
	}, "the edit bar to leave")
}

func TestQueueEditInvalidatesWhenTheItemLeaves(t *testing.T) {
	h, tt := queueHarness(t, withPausedQueue(queueSessionSync(false)))
	awaitQueue(t, tt, func() bool {
		return tt.HasText("Edit")
	}, "the row actions")

	// Take the edit, then remove the item elsewhere: the edit bar leaves and
	// the text stays as an ordinary draft.
	h.fake.setRoute(http.MethodPost, "/api/v1/sessions/"+wireSession+"/inbox/"+wireUserMsg+"/lock",
		http.StatusNoContent, `{}`)
	clickQueueAction(t, tt, "Edit")
	awaitQueue(t, tt, func() bool {
		return tt.HasText("Editing a queued message")
	}, "the edit bar")

	h.fake.publish(wireEnvelope("inbox.removed", wireSession,
		`{"itemID":"`+wireUserMsg+`","messageID":"`+wireUserMsg+`"}`))
	awaitQueue(t, tt, func() bool {
		return !tt.HasText("Editing a queued message") &&
			tt.HasText("The queued message is no longer waiting")
	}, "the invalidation notice")
}

func TestShellQueueSendWaitsInThePanel(t *testing.T) {
	h := newDesktopHarnessFull(t, wireBusySessionSync(), "", "")
	tt := h.tt
	tt.Frame()
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("hold this for later")
	tt.Key(0, ui.KeyEnter)

	deadline := time.Now().Add(5 * time.Second)
	for {
		tt.Frame()
		if tt.HasText("hold this for later") && tt.HasText("Remove queued message") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the queued prompt never reached the panel: %q", tt.Texts())
		}
	}
}
