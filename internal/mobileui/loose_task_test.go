package mobileui

import (
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
)

// reloadSummaries suspends and resumes the connection after swapping the
// session list, so the shell refetches summaries.
func reloadSummaries(t *testing.T, h *mobileHarness, body string) {
	t.Helper()
	h.m.Suspend()
	deadline := time.Now().Add(10 * time.Second)
	for h.server.State() != clientkit.StateSuspended {
		if time.Now().After(deadline) {
			t.Fatalf("after suspend the connection is %s, want suspended", h.server.State())
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.fake.setSummaries(body)
	h.m.Resume()
	awaitLive(t, h.server)
}
