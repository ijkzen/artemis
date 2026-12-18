package ui

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// The attention notifier: a session that needs the user posts one
// notification whose body names the kind alone, whose ID routes back to the
// intent's server and session, and whose click opens them.

func TestAttentionPostsAndRoutesNotifications(t *testing.T) {
	h := newDesktopHarness(t)
	var mu sync.Mutex
	posts := map[string]string{}
	clicks := 0
	var inFlight sync.WaitGroup
	h.d.cfg.Notify = func(id, title, body string, click func()) {
		inFlight.Add(1)
		defer inFlight.Done()
		mu.Lock()
		posts[id] = body
		clicks++
		mu.Unlock()
		click()
	}
	stopAttention := h.d.watchAttention()
	// The wait runs before the harness's own cleanup, so a notification's
	// click work — which writes the save state — never races the temp
	// directory's removal.
	t.Cleanup(func() {
		stopAttention()
		inFlight.Wait()
	})

	// An execution fails on the tracked session: the projection's event
	// fires the intent, the watcher sees it, and the notifier posts.
	h.fake.publish(wireEnvelope("execution.started", wireSession,
		`{"executionID":"exe_0192f3a0-7b1c-7d2e-8f3a-123456789abc"}`))
	h.fake.publish(wireEnvelope("execution.failed", wireSession,
		`{"executionID":"exe_0192f3a0-7b1c-7d2e-8f3a-123456789abc","code":"boom","message":"no"}`))

	deadline := time.Now().Add(5 * time.Second)
	var id string
	for {
		mu.Lock()
		for key := range posts {
			id = key
		}
		mu.Unlock()
		if id != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no notification was posted")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !strings.Contains(posts[id], "Execution failed") {
		t.Errorf("the body %q does not name the kind", posts[id])
	}
	intent, routable := intentOfID(id)
	if !routable {
		t.Fatalf("the posted ID %q does not route", id)
	}
	if intent.Server != "wire" || intent.Session != clientcore.ID(wireSession) {
		t.Errorf("the ID routes to %s/%s, want wire/%s", intent.Server, intent.Session, wireSession)
	}
	if clicks == 0 {
		t.Errorf("the notification's click action never ran")
	}
	// The shell routed to the intent's session.
	h.d.mu.Lock()
	session := h.d.activeSessionID
	h.d.mu.Unlock()
	if session != wireSession {
		t.Errorf("the click routed to %q, want %q", session, wireSession)
	}
}

// A focused session on a foreground window never posts: the intent is
// suppressed at the core the moment the window's focus is wired through,
// and notifications resume when the window blurs (NOT-01).
func TestForegroundFocusedSessionNeverPosts(t *testing.T) {
	h := newDesktopHarness(t)
	var mu sync.Mutex
	posts := 0
	h.d.cfg.Notify = func(id, title, body string, click func()) {
		mu.Lock()
		posts++
		mu.Unlock()
	}
	stopAttention := h.d.watchAttention()
	t.Cleanup(stopAttention)

	// The harness's session is on screen and the window is focused: a
	// failing execution behind it stays silent.
	h.d.windowFocusChanged(true)
	h.fake.publish(wireEnvelope("execution.started", wireSession,
		`{"executionID":"exe_0192f3a0-7b1c-7d2e-8f3a-123456789abc"}`))
	h.fake.publish(wireEnvelope("execution.failed", wireSession,
		`{"executionID":"exe_0192f3a0-7b1c-7d2e-8f3a-123456789abc","code":"boom","message":"no"}`))
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	quiet := posts
	mu.Unlock()
	if quiet != 0 {
		t.Fatalf("the on-screen session's failure posted %d notifications", quiet)
	}

	// The window blurs: the next failure is the user's business again.
	h.d.windowFocusChanged(false)
	if h.d.core.Foreground() {
		t.Fatalf("the core still reads foreground after the blur")
	}
	h.fake.publish(wireEnvelope("execution.started", wireSession,
		`{"executionID":"exe_0192f3a0-7b1c-7d2e-8f3a-123456789abc"}`))
	h.fake.publish(wireEnvelope("execution.failed", wireSession,
		`{"executionID":"exe_0192f3a0-7b1c-7d2e-8f3a-123456789abc","code":"boom","message":"no"}`))
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		seen := posts
		mu.Unlock()
		if seen > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no notification posted after the window blurred")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Opening the session drops its waiting intents: the tray stops counting
// what the user is looking at, and a blurred window's stale waiting state
// does not outlive the visit.
func TestOpeningTheSessionClearsItsIntents(t *testing.T) {
	h := newDesktopHarness(t)
	// No injected notifier: the watcher posts nothing, but the intents and
	// the tray count still move.
	stopAttention := h.d.watchAttention()
	t.Cleanup(stopAttention)

	h.fake.publish(wireEnvelope("execution.started", wireSession,
		`{"executionID":"exe_0192f3a0-7b1c-7d2e-8f3a-123456789abc"}`))
	h.fake.publish(wireEnvelope("execution.failed", wireSession,
		`{"executionID":"exe_0192f3a0-7b1c-7d2e-8f3a-123456789abc","code":"boom","message":"no"}`))
	deadline := time.Now().Add(5 * time.Second)
	for len(h.d.core.Attention()) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("no intent fired for the failed execution")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Reopening the session — the click's own route — clears what waits.
	d := h.d
	d.mu.Lock()
	server := d.activeServerID
	d.mu.Unlock()
	d.core.MarkAttentionSeen(server, clientcore.ID(wireSession))
	if left := d.core.Attention(); len(left) != 0 {
		t.Errorf("the session's intents survived the visit: %+v", left)
	}
}
