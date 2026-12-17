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

// The mobile sessions page offers Scheduled tasks under New session; the
// row opens the shared list page, whose add action opens the create page and
// whose back returns to the session list.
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
	if !h.tt.HasText("Scheduled tasks") {
		t.Fatalf("the sessions page lacks the Scheduled tasks entry: %q", h.tt.Texts())
	}
	scheduled, ok := h.tt.Access("Scheduled tasks")
	if !ok {
		t.Fatalf("Scheduled tasks entry missing: %q", h.tt.Texts())
	}
	newButton, ok := h.tt.Access("New session")
	if !ok {
		t.Fatalf("New session button missing: %q", h.tt.Texts())
	}
	if scheduled.Bounds.Y <= newButton.Bounds.Y {
		t.Errorf("Scheduled tasks row %+v is not below New session %+v", scheduled.Bounds, newButton.Bounds)
	}
	if scheduled.Bounds.H < 44 {
		t.Errorf("Scheduled tasks row height = %.1f, want the 44 touch floor", scheduled.Bounds.H)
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
	if err := h.tt.Click("Back"); err != nil {
		t.Fatalf("back to sessions: %v", err)
	}
	h.tt.Frame()
	if h.m.topRoute().kind != routeSessions {
		t.Errorf("top route = %v, want the sessions list", h.m.topRoute().kind)
	}
	if !h.tt.HasText("New session") {
		t.Fatalf("the sessions page did not return: %q", h.tt.Texts())
	}
}

// Editing a task on the phone asks before discarding a changed draft.
func TestMobileAutomationsDiscardPrompt(t *testing.T) {
	h := newMobileHarness(t)
	h.fake.setRoute("GET", "/api/v1/automations", http.StatusOK,
		`{"items":[`+mobileAutomationJSON(mobileAutomation, "Daily digest")+`]}`)
	h.fake.setRoute("GET", "/api/v1/models", http.StatusOK, mobileModelList)
	h.openWorkspacesPage()
	if err := h.tt.Click("Workspace repo"); err != nil {
		t.Fatalf("open sessions: %v", err)
	}
	h.tt.Frame()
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
	if err := h.tt.Click("Scheduled tasks"); err != nil {
		t.Fatalf("back: %v", err)
	}
	awaitMobile(t, h.tt, func(tt *ui.Tester) bool { return tt.HasText("Discard scheduled task draft?") }, "the discard dialog")
	if err := h.tt.Click("Cancel"); err != nil {
		t.Fatalf("cancel discard: %v", err)
	}
	h.tt.Frame()
	if !h.tt.HasText("Edit scheduled task") {
		t.Fatalf("cancel closed the editor: %q", h.tt.Texts())
	}
	if err := h.tt.Click("Scheduled tasks"); err != nil {
		t.Fatalf("back again: %v", err)
	}
	awaitMobile(t, h.tt, func(tt *ui.Tester) bool { return tt.HasText("Discard scheduled task draft?") }, "the discard dialog again")
	if err := h.tt.Click("Discard"); err != nil {
		t.Fatalf("discard: %v", err)
	}
	h.tt.Frame()
	if !h.tt.HasText("Add scheduled task") {
		t.Fatalf("discard did not return to the list: %q", h.tt.Texts())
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
