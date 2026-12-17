package ui

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// TestSnapshotAutomationsReview writes the scheduled-task list and editor in
// both themes so the visual pass covers every card state and the form.
func TestSnapshotAutomationsReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	now := time.Now().UnixMilli()
	items := strings.Join([]string{
		automationJSON(wireAutomation, "Daily digest", "active", true, now+3600_000),
		strings.Replace(automationJSON(wireAutomationPaused, "Weekly review", "completed", false, 0),
			`"title":"Weekly review"`, `"title":"Weekly review","recurring":false`, 1),
		strings.Replace(automationJSON("aut_0192f3a2-7b1c-7d2e-8f3a-123456789abc", "Failing report", "failed", false, 0),
			`"title":"Failing report"`, `"title":"Failing report","lastError":"provider offline"`, 1),
	}, ",")
	h, tt := automationHarness(t, items)
	awaitSettings(t, tt, func() bool {
		return tt.HasText("Daily digest") && tt.HasText("Weekly review") && tt.HasText("Failing report")
	}, "the cards")
	tt.Frame()
	writeSnapshot(t, dir, "automations-list-light.png", tt)
	tt.SetDark(true)
	tt.Frame()
	writeSnapshot(t, dir, "automations-list-dark.png", tt)
	tt.SetDark(false)
	tt.Frame()
	if err := tt.Click("Daily digest"); err != nil {
		t.Fatalf("open edit: %v", err)
	}
	tt.Frame()
	writeSnapshot(t, dir, "automations-edit-light.png", tt)
	tt.SetDark(true)
	tt.Frame()
	writeSnapshot(t, dir, "automations-edit-dark.png", tt)
	tt.SetDark(false)
	tt.Frame()
	h.fake.setRoute("GET", "/api/v1/automations/"+wireAutomation+"/runs", http.StatusOK,
		`{"items":[{"runID":"`+wireAutomation+`:1","automationID":"`+wireAutomation+`","workspaceID":"`+wireWorkspace+`",
		  "trigger":"schedule","scheduledAt":`+fmt.Sprint(now-60000)+`,"dispatchStatus":"dispatched",
		  "outcome":"succeeded","sessionID":"`+wireSession+`","attempts":1,"created":`+fmt.Sprint(now-60000)+`,
		  "updated":`+fmt.Sprint(now-45000)+`}]}`)
	if err := tt.Click("History"); err != nil {
		t.Fatalf("open history: %v", err)
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("Succeeded") }, "the history row")
	tt.Frame()
	writeSnapshot(t, dir, "automations-history-light.png", tt)

	// Create page: blank schedule and the custom repeat dialog.
	create, ct := automationHarness(t, "")
	awaitSettings(t, ct, func() bool { return ct.HasText("No scheduled tasks yet") }, "the empty state")
	ct.Frame()
	if err := ct.Click("Add scheduled task"); err != nil {
		t.Fatalf("open create: %v", err)
	}
	ct.Frame()
	writeSnapshot(t, dir, "automations-create-light.png", ct)
	if err := ct.Click("Add schedule"); err != nil {
		t.Fatalf("open schedule menu: %v", err)
	}
	ct.Frame()
	overlaySettle(ct)
	writeSnapshot(t, dir, "automations-schedule-menu-light.png", ct)
	ct.SetDark(true)
	ct.Frame()
	writeSnapshot(t, dir, "automations-schedule-menu-dark.png", ct)
	ct.SetDark(false)
	ct.Frame()
	if err := ct.ChooseMenuItem("Custom"); err != nil {
		t.Fatalf("open custom repeat: %v", err)
	}
	ct.Frame()
	overlaySettle(ct)
	writeSnapshot(t, dir, "automations-custom-repeat-light.png", ct)
	ct.SetDark(true)
	ct.Frame()
	writeSnapshot(t, dir, "automations-custom-repeat-dark.png", ct)
	ct.SetDark(false)
	ct.Frame()
	_, _ = h, create
	_ = ui.RoleButton
}
