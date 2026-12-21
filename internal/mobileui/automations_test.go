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

// The scheduled tasks live on their own bottom tab; the tab opens the
// shared list page, whose add action opens the create page and whose tab
// round trip returns to the session list. The bottom bar belongs to the
// root destinations: a pushed page hides it, so the tab switch starts
// from the workspace list.
func TestMobileAutomationsEntryListAndCreate(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.setRoute("GET", "/api/v1/automations", http.StatusOK,
		`{"items":[`+mobileAutomationJSON(mobileAutomation, "Daily digest")+`]}`)
	h.fake.setRoute("GET", "/api/v1/models", http.StatusOK, mobileModelList)
	h.openWorkspacesPage()
	if err := h.tt.Click("Workspace repo"); err != nil {
		t.Fatalf("open the session list: %v", err)
	}
	h.tt.Frame()
	if _, ok := h.tt.AccessByRole(ui.RoleTabList, ""); ok {
		t.Fatalf("the bottom bar shows on a pushed page: %q", h.tt.Texts())
	}
	h.openWorkspacesPage()
	if _, ok := h.tt.AccessByRole(ui.RoleTab, "Scheduled tasks"); !ok {
		t.Fatalf("the Scheduled tasks tab is missing: %q", h.tt.Texts())
	}
	if err := h.tt.Click("Scheduled tasks"); err != nil {
		t.Fatalf("open scheduled tasks: %v", err)
	}
	awaitMobile(t, h.tt, func(tt *ui.Tester) bool { return tt.HasText("Daily digest") }, "the task list")
	if h.tt.HasText("New session") {
		t.Errorf("the session list chrome stayed under scheduled tasks: %q", h.tt.Texts())
	}
	heading, ok := h.tt.AccessByRole(ui.RoleHeading, "Scheduled tasks")
	if !ok {
		t.Fatalf("list heading missing: %q", h.tt.Texts())
	}
	if heading.Bounds.X != 16 {
		t.Errorf("mobile page inset = %.1f, want 16", heading.Bounds.X)
	}
	add, ok := h.tt.AccessByRole(ui.RoleButton, "Add scheduled task")
	if !ok {
		t.Fatalf("add button missing: %q", h.tt.Texts())
	}
	if add.Bounds.X+add.Bounds.W > 390-16+0.5 {
		t.Errorf("add button leaves the page inset: %+v", add.Bounds)
	}
	card, ok := h.tt.AccessByRole(ui.RoleButton, "Daily digest")
	if !ok {
		t.Fatalf("card missing: %q", h.tt.Texts())
	}
	if card.Bounds.W != 390-32 {
		t.Errorf("mobile card width = %.1f, want 358", card.Bounds.W)
	}
	if card.Bounds.H != 132 {
		t.Errorf("mobile card height = %.1f, want 132", card.Bounds.H)
	}
	if err := h.tt.Click("Add scheduled task"); err != nil {
		t.Fatalf("open create page: %v", err)
	}
	h.tt.Frame()
	if !h.tt.HasText("New scheduled task") || !h.tt.HasText("Add schedule") {
		t.Fatalf("create page missing: %q", h.tt.Texts())
	}
	if err := h.tt.Click("Scheduled tasks"); err != nil {
		t.Fatalf("back to list: %v", err)
	}
	h.tt.Frame()
	if !h.tt.HasText("Daily digest") {
		t.Fatalf("back did not return to the list: %q", h.tt.Texts())
	}
	// The tab round trip returns to the sessions tab's root: the stack held
	// the workspace list when the switch left it, and a pushed page never
	// shows the bar to switch from.
	if err := h.tt.Click("Sessions"); err != nil {
		t.Fatalf("back to sessions: %v", err)
	}
	h.tt.Frame()
	if h.m.tab != 0 {
		t.Errorf("tab = %d, want the sessions tab", h.m.tab)
	}
	if !h.tt.HasText("Switch server") || !h.tt.HasText("Workspace repo") {
		t.Fatalf("the sessions root did not return: %q", h.tt.Texts())
	}
}

// Editing a task on the phone asks before discarding a changed draft: the
// edit page's own back — labeled by the list's title, above the bottom bar's
// same-named tab — triggers the controller's prompt.
func TestMobileAutomationsDiscardPrompt(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.setRoute("GET", "/api/v1/automations", http.StatusOK,
		`{"items":[`+mobileAutomationJSON(mobileAutomation, "Daily digest")+`]}`)
	h.fake.setRoute("GET", "/api/v1/models", http.StatusOK, mobileModelList)
	h.openWorkspacesPage()
	if err := h.tt.Click("Scheduled tasks"); err != nil {
		t.Fatalf("open automations: %v", err)
	}
	awaitMobile(t, h.tt, func(tt *ui.Tester) bool { return tt.HasText("Daily digest") }, "the card")
	if err := h.tt.Click("Daily digest"); err != nil {
		t.Fatalf("open edit: %v", err)
	}
	h.tt.Frame()
	clickMobileField(t, h.tt, "Task title")
	h.tt.Type(" updated")
	h.tt.Frame()
	clickAutomationBack(t, h.tt)
	awaitMobile(t, h.tt, func(tt *ui.Tester) bool { return tt.HasText("Discard scheduled task draft?") }, "the discard dialog")
	if err := h.tt.Click("Cancel"); err != nil {
		t.Fatalf("cancel discard: %v", err)
	}
	h.tt.Frame()
	if !h.tt.HasText("Edit scheduled task") {
		t.Fatalf("cancel closed the editor: %q", h.tt.Texts())
	}
	clickAutomationBack(t, h.tt)
	awaitMobile(t, h.tt, func(tt *ui.Tester) bool { return tt.HasText("Discard scheduled task draft?") }, "the discard dialog again")
	if err := h.tt.Click("Discard"); err != nil {
		t.Fatalf("discard: %v", err)
	}
	h.tt.Frame()
	if !h.tt.HasText("Add scheduled task") {
		t.Fatalf("discard did not return to the list: %q", h.tt.Texts())
	}
}

func clickAutomationBack(t *testing.T, tt *ui.Tester) {
	t.Helper()
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleButton && info.Name == "Scheduled tasks" && info.Bounds.Y < 100 {
			tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
			return
		}
	}
	t.Fatalf("the edit page lost its back: %q", tt.Texts())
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

func clickMobileField(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleTextField, name)
	if !ok {
		t.Fatalf("text field %q missing: %q", name, tt.Texts())
	}
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
}
