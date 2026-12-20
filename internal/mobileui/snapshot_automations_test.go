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
	for _, width := range []int{320, 390, 768, 1280} {
		for _, dark := range []bool{false, true} {
			h.tt.SetSize(width, 844)
			h.tt.SetDark(dark)
			h.tt.Frame()
			writeMobileSnapshot(t, dir,
				fmt.Sprintf("mobile-automations-list-%d-%s.png", width, map[bool]string{false: "light", true: "dark"}[dark]),
				h.tt)
		}
	}
	h.tt.SetSize(390, 844)
	h.tt.SetDark(false)
	h.tt.Frame()
	if err := h.tt.Click("More actions"); err != nil {
		t.Fatalf("open card menu: %v", err)
	}
	h.tt.Frame()
	if err := h.tt.Click("Delete"); err != nil {
		t.Fatalf("choose Delete: %v", err)
	}
	overlaySettle(h.tt)
	writeMobileSnapshot(t, dir, "mobile-automations-delete-390-light.png", h.tt)
	if err := h.tt.Click("Cancel"); err != nil {
		t.Fatalf("cancel delete: %v", err)
	}
	overlaySettle(h.tt)

	h.fake.setRoute("GET", "/api/v1/automations/"+mobileAutomation+"/runs", http.StatusOK,
		`{"items":[{"runID":"run_0192f3a2-7b1c-7d2e-8f3a-123456789abc","automationID":"`+mobileAutomation+`",
			"workspaceID":"`+wireWorkspace+`","sessionID":"`+wireSession+`","trigger":"schedule",
			"dispatchStatus":"dispatched","outcome":"succeeded","attempts":1,"created":1000,"updated":3400}]}`)
	if err := h.tt.Click("Daily digest"); err != nil {
		t.Fatalf("open edit: %v", err)
	}
	h.tt.Frame()
	if err := h.tt.Click("History"); err != nil {
		t.Fatalf("open history: %v", err)
	}
	awaitMobile(t, h.tt, func(tt *ui.Tester) bool { return tt.HasText("Succeeded") }, "the run row")
	for _, width := range []int{320, 390} {
		for _, dark := range []bool{false, true} {
			h.tt.SetSize(width, 844)
			h.tt.SetDark(dark)
			h.tt.Frame()
			writeMobileSnapshot(t, dir,
				fmt.Sprintf("mobile-automations-history-%d-%s.png", width, map[bool]string{false: "light", true: "dark"}[dark]),
				h.tt)
		}
	}

	h.tt.SetSize(390, 844)
	h.tt.SetDark(false)
	h.tt.Frame()
	if err := h.tt.Click("Scheduled tasks"); err != nil {
		t.Fatalf("back to list: %v", err)
	}
	h.tt.Frame()
	if err := h.tt.Click("Add scheduled task"); err != nil {
		t.Fatalf("open create: %v", err)
	}
	h.tt.Frame()
	writeMobileSnapshot(t, dir, "mobile-automations-create-light.png", h.tt)
}
