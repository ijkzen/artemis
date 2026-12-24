package ui

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

// A sync payload from an older server may still carry a legacy `revert` key;
// the current review tab ignores it and renders only live, actionable changes.
func TestShellReviewTabIgnoresLegacyStagedRevertPayload(t *testing.T) {
	legacy := `{"snapshotID":"snp_0192f3a0-7b1c-7d2e-8f3a-123456789abc","step":3,
	  "files":[{"path":"main.go","status":"modified"}],"diff":"diff --git a/main.go b/main.go\n","created":9}`
	syncBody := strings.Replace(wireSessionSync(), `"questions": [],`, `"revert": `+legacy+`,`, 1)
	h := newDesktopHarnessWith(t, syncBody)
	h.fake.setRoute("GET", "/api/v1/sessions/"+wireSession+"/changes", 200, wireReviewChanges())
	openPaneOn(t, h, paneTabReview)

	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("Changes from") },
		"the live changes view")
	for _, absent := range []string{"A revert is staged", "Commit revert", "Cancel revert"} {
		if h.tt.HasText(absent) {
			t.Errorf("review tab shows removed revert control %q", absent)
		}
	}
	if h.fake.postHits("/revert/stage") != 0 || h.fake.postHits("/revert/commit") != 0 ||
		h.fake.deleteHits("/revert") != 0 {
		t.Errorf("review tab posted removed revert requests")
	}
}
