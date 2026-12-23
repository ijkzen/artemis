package mobileui

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

const (
	mobileAutomation = "aut_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	mobileModelList  = `{"models":[
		{"id":"anthropic/claude-test","providerID":"anthropic","modelID":"claude-test","name":"Claude Test",
		 "protocol":"anthropic-messages","available":true,
		 "capabilities":{"tools":true,"input":["text"],"output":["text"]},
		 "limits":{"context":200000,"input":200000,"output":64000},"variants":[]}],"diagnostics":[]}`
)

func mobileAutomationJSON(id, title string) string {
	return fmt.Sprintf(`{"id":%q,"workspaceID":%q,"title":%q,"prompt":"Summarize the changes",
		"cronExpr":"0 9 * * *","model":"anthropic/claude-test","recurring":true,"enabled":true,
		"lifecycleStatus":"active","runCount":1,"nextRunAt":%d,"dispatchStatus":"idle",
		"dispatchAttempts":0,"created":1,"updated":2}`,
		id, wireWorkspace, title, time.Now().Add(time.Hour).UnixMilli())
}

// The Scheduled tasks bottom tab hosts the controller's modal dialogs (a
// card's Delete asks first), keeps the run history's row menu inside the
// phone's right margin, and jumps from a run to its session on the Sessions
// tab.
func TestMobileAutomationsTabDialogsAndRunSessionJump(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.setRoute("GET", "/api/v1/automations", http.StatusOK,
		`{"items":[`+mobileAutomationJSON(mobileAutomation, "Daily digest")+`]}`)
	h.fake.setRoute("GET", "/api/v1/models", http.StatusOK, mobileModelList)
	h.fake.setRoute("GET", "/api/v1/automations/"+mobileAutomation+"/runs", http.StatusOK,
		`{"items":[{"runID":"run_0192f3a2-7b1c-7d2e-8f3a-123456789abc","automationID":"`+mobileAutomation+`",
			"workspaceID":"`+wireWorkspace+`","sessionID":"`+wireSession+`","trigger":"schedule",
			"dispatchStatus":"dispatched","outcome":"succeeded","attempts":1,"created":1000,"updated":3400}]}`)
	h.openWorkspacesPage()
	if err := h.tt.Click("Scheduled tasks"); err != nil {
		t.Fatalf("open automations: %v", err)
	}
	awaitMobile(t, h.tt, func(tt *ui.Tester) bool { return tt.HasText("Daily digest") }, "the card")

	if err := h.tt.Click("More actions"); err != nil {
		t.Fatalf("open card menu: %v", err)
	}
	h.tt.Frame()
	if err := h.tt.Click("Delete"); err != nil {
		t.Fatalf("choose Delete: %v", err)
	}
	overlaySettle(h.tt)
	if !h.tt.HasText("Delete scheduled task") {
		t.Fatalf("delete dialog missing over the tab: %q", h.tt.Texts())
	}
	if err := h.tt.Click("Cancel"); err != nil {
		t.Fatalf("cancel delete: %v", err)
	}
	overlaySettle(h.tt)

	if err := h.tt.Click("Daily digest"); err != nil {
		t.Fatalf("open edit: %v", err)
	}
	h.tt.SetSize(320, 844)
	h.tt.Frame()
	historyTab, ok := h.tt.AccessByRole(ui.RoleButton, "History")
	if !ok {
		t.Fatalf("History tab missing: %q", h.tt.Texts())
	}
	saveButton, ok := h.tt.AccessByRole(ui.RoleButton, "Save")
	if !ok {
		t.Fatalf("Save button missing: %q", h.tt.Texts())
	}
	overlaps := historyTab.Bounds.X < saveButton.Bounds.X+saveButton.Bounds.W &&
		saveButton.Bounds.X < historyTab.Bounds.X+historyTab.Bounds.W &&
		historyTab.Bounds.Y < saveButton.Bounds.Y+saveButton.Bounds.H &&
		saveButton.Bounds.Y < historyTab.Bounds.Y+historyTab.Bounds.H
	if overlaps {
		t.Errorf("320: History tab %+v overlaps Save %+v", historyTab.Bounds, saveButton.Bounds)
	}
	runNow, ok := h.tt.AccessByRole(ui.RoleButton, "Run now")
	if !ok {
		t.Fatalf("Run now anchor missing: %q", h.tt.Texts())
	}
	if runNow.Bounds.X+runNow.Bounds.W > 320-16 {
		t.Errorf("320: Run now %+v crosses the 16-DIP right margin", runNow.Bounds)
	}
	h.tt.SetSize(390, 844)
	h.tt.Frame()
	if err := h.tt.Click("History"); err != nil {
		t.Fatalf("open history: %v", err)
	}
	awaitMobile(t, h.tt, func(tt *ui.Tester) bool { return tt.HasText("Succeeded") }, "the run row")
	runNow, ok = h.tt.AccessByRole(ui.RoleButton, "Run now")
	if !ok {
		t.Fatalf("Run now anchor missing: %q", h.tt.Texts())
	}
	clickedRunMenu := false
	var menus []ui.Rect
	for _, info := range h.tt.AccessAll() {
		if info.Role == ui.RoleMenuButton && info.Name == "More actions" {
			menus = append(menus, info.Bounds)
			if info.Bounds.Y > runNow.Bounds.Y {
				if info.Bounds.X+info.Bounds.W > 390-16 {
					t.Errorf("run menu %+v crosses the 16-DIP right margin", info.Bounds)
				}
				h.tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
				clickedRunMenu = true
			}
		}
	}
	if !clickedRunMenu {
		t.Fatalf("run menu missing below %+v (menus: %+v): %q", runNow.Bounds, menus, h.tt.Texts())
	}
	h.tt.Frame()
	if err := h.tt.Click("Go to session"); err != nil {
		t.Fatalf("choose Go to session: %v", err)
	}
	awaitMobile(t, h.tt, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleText, "Wire test")
		return ok
	}, "the session page")
	if got := h.m.activeTab(); got != 0 {
		t.Errorf("active tab = %d, want the Sessions tab (0)", got)
	}
	if got := h.m.activeSessionID; got != wireSession {
		t.Errorf("active session = %q, want %q", got, wireSession)
	}
	if state := h.m.saveState.State(); state.Tab != "sessions" {
		t.Errorf("saved tab = %q, want sessions", state.Tab)
	}
}
