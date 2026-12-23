package mobileui

import (
	"testing"
)

const mobileWireConfigRevision = `{"revision":"cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","scope":"project",` +
	`"workspaceID":"ws_0192f3a0-7b1c-7d2e-8f3a-123456789abc","sources":[],"diagnostics":[],"values":{},"updated":7}`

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
