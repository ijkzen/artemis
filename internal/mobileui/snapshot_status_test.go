package mobileui

import (
	"os"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

// wireMobileStatusSync carries todos and one running job so the mobile status
// row shows both capsules.
func wireMobileStatusSync() string {
	withJobs := wireMobileActivitySync()
	return strings.Replace(withJobs, `"todos": []`,
		`"todos": [
	    {"id":"todo_1","content":"Fix the failing test","status":"in_progress"},
	    {"id":"todo_2","content":"Write the changelog","status":"pending"}
	  ]`, 1)
}

// TestSnapshotMobileStatusReview writes the phone's status row and the open
// activity popover in both themes.
func TestSnapshotMobileStatusReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	h := newMobileHarnessSync(t, wireMobileStatusSync(), "")
	h.tt.SetSize(320, 844)
	h.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-status-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-status-dark.png", h.tt)
	h.tt.SetDark(false)
	clickMobileLabelled(t, h.tt, "Activity: ")
	h.tt.Frame()
	overlaySettle(h.tt)
	writeMobileSnapshot(t, dir, "mobile-activity-popover-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-activity-popover-dark.png", h.tt)
	h.tt.SetDark(false)
	h.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	h.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-status-text-200.png", h.tt)
}
