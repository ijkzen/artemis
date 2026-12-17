package mobileui

import (
	"fmt"
	"net/http"
	"os"
	"testing"

	"github.com/egoist/mygo/ui"
)

// TestSnapshotMobileAutomationsReview renders the phone scheduled-task list
// and create page in both themes.
func TestSnapshotMobileAutomationsReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	h := newMobileHarness(t)
	items := mobileAutomationJSON(mobileAutomation, "Daily digest") + "," +
		fmt.Sprintf(`{"id":"aut_0192f3a1-7b1c-7d2e-8f3a-123456789abc","workspaceID":%q,"title":"Weekly review",
		  "prompt":"Summarize the changes","cronExpr":"0 9 * * *","model":"anthropic/claude-test","recurring":true,
		  "enabled":true,"lifecycleStatus":"active","runCount":1,"nextRunAt":%d,"dispatchStatus":"idle",
		  "dispatchAttempts":0,"created":1,"updated":2}`, wireWorkspace, 0)
	h.fake.setRoute("GET", "/api/v1/automations", http.StatusOK, `{"items":[`+items+`]}`)
	h.fake.setRoute("GET", "/api/v1/models", http.StatusOK, mobileModelList)
	h.openWorkspacesPage()
	if err := h.tt.Click("Workspace repo"); err != nil {
		t.Fatalf("open sessions: %v", err)
	}
	h.tt.Frame()
	if err := h.tt.Click("Scheduled tasks"); err != nil {
		t.Fatalf("open automations: %v", err)
	}
	awaitMobile(t, h.tt, func(tt *ui.Tester) bool { return tt.HasText("Daily digest") }, "the list")
	h.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-automations-list-light.png", h.tt)
	h.tt.SetDark(true)
	h.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-automations-list-dark.png", h.tt)
	h.tt.SetDark(false)
	h.tt.Frame()
	if err := h.tt.Click("Add scheduled task"); err != nil {
		t.Fatalf("open create: %v", err)
	}
	h.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-automations-create-light.png", h.tt)
}
