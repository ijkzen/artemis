package ui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

const (
	wireAutomation       = "aut_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	wireAutomationPaused = "aut_0192f3a1-7b1c-7d2e-8f3a-123456789abc"
	wireAutomationRun    = "aut_0192f3a0-7b1c-7d2e-8f3a-123456789abc:manual:run_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	wireAgentModelList   = `{"models":[
		{"id":"anthropic/claude-test","providerID":"anthropic","modelID":"claude-test","name":"Claude Test",
		 "protocol":"anthropic-messages","available":true,
		 "capabilities":{"tools":true,"input":["text"],"output":["text"]},
		 "limits":{"context":200000,"input":200000,"output":64000},
		 "variants":[{"id":"low","settings":{"reasoningEffort":"low"}},
		             {"id":"high","settings":{"reasoningEffort":"high"}}]}],"diagnostics":[]}`
)

func automationJSON(id, title, lifecycle string, enabled bool, nextRun int64) string {
	status := "idle"
	if lifecycle == "failed" {
		status = "failed_to_dispatch"
	}
	return fmt.Sprintf(`{"id":%q,"workspaceID":%q,"title":%q,"prompt":"Summarize the changes",
		"cronExpr":"0 9 * * *","model":"anthropic/claude-test","recurring":true,"enabled":%t,
		"lifecycleStatus":%q,"runCount":3,"nextRunAt":%d,"dispatchStatus":%q,
		"dispatchAttempts":0,"created":1,"updated":2}`,
		id, wireWorkspace, title, enabled, lifecycle, nextRun, status)
}

func automationHarness(t *testing.T, items string) (*desktopHarness, *ui.Tester) {
	t.Helper()
	h := newDesktopHarness(t)
	h.fake.setRoute("GET", "/api/v1/automations", http.StatusOK, `{"items":[`+items+`]}`)
	h.fake.setRoute("GET", "/api/v1/models", http.StatusOK, wireAgentModelList)
	tt := h.tt
	tt.Frame()
	if err := tt.Click("Scheduled tasks"); err != nil {
		t.Fatalf("open scheduled tasks: %v", err)
	}
	tt.Frame()
	return h, tt
}

// The sidebar entry sits directly under New session and opens the list page.
func TestDesktopAutomationsEntrySitsUnderNewSession(t *testing.T) {
	h := newDesktopHarness(t)
	tt := h.tt
	tt.Frame()
	newRow, ok := tt.Find("New session")
	if !ok {
		t.Fatalf("New session row missing: %q", tt.Texts())
	}
	row, ok := tt.Find("Scheduled tasks")
	if !ok {
		t.Fatalf("Scheduled tasks row missing: %q", tt.Texts())
	}
	if row.X != newRow.X || row.W != newRow.W {
		t.Errorf("scheduled row = %+v, want the New session row's lane %+v", row, newRow)
	}
	if gap := row.Y - (newRow.Y + newRow.H); gap != clientui.Space4 {
		t.Errorf("row gap = %.1f, want 4", gap)
	}
	if h.d.automationsOpen {
		t.Fatal("automations opened before a click")
	}
}

// The list page renders cards, filters, and the top-right add action; the
// card opens the edit page.
func TestDesktopAutomationsListAndEdit(t *testing.T) {
	now := time.Now().UnixMilli()
	item := automationJSON(wireAutomation, "Daily digest", "active", true, now+3600_000)
	h, tt := automationHarness(t, item)
	awaitSettings(t, tt, func() bool { return tt.HasText("Daily digest") }, "the task card")
	tt.Frame()
	if !tt.HasText("Scheduled tasks") || !tt.HasText("Add scheduled task") {
		t.Fatalf("list page chrome missing: %q", tt.Texts())
	}
	add, ok := tt.AccessByRole(ui.RoleButton, "Add scheduled task")
	if !ok {
		t.Fatalf("add button missing: %q", tt.Texts())
	}
	if right := add.Bounds.X + add.Bounds.W; right > 1280 {
		t.Errorf("add button leaves the window: %+v", add.Bounds)
	}
	card, ok := tt.AccessByRole(ui.RoleButton, "Daily digest")
	if !ok {
		t.Fatalf("card missing: %q", tt.Texts())
	}
	if card.Bounds.H != 132 {
		t.Errorf("card height = %.1f, want 132", card.Bounds.H)
	}
	if card.Bounds.W != 440 {
		t.Errorf("card width = %.1f, want 440 on a 1280 window", card.Bounds.W)
	}
	// The bottom row keeps the card's 12-DIP bottom padding and the prompt
	// keeps its 36-DIP box: the status row sits inside the padding instead
	// of squeezing the card's content past it.
	run, ok := tt.Find("Ran 3 times")
	if !ok {
		t.Fatalf("run count badge missing: %q", tt.Texts())
	}
	if gap := card.Bounds.Y + card.Bounds.H - (run.Y + run.H); gap < clientui.Space12 {
		t.Errorf("card bottom gap = %.1f, want at least 12", gap)
	}
	prompt, ok := tt.Find("Summarize the changes")
	if !ok {
		t.Fatalf("prompt summary missing: %q", tt.Texts())
	}
	if prompt.H != 36 {
		t.Errorf("prompt box height = %.1f, want 36 (content squeezed)", prompt.H)
	}

	// The card menu carries the reference's actions.
	if err := tt.Click("More actions"); err != nil {
		t.Fatalf("open card menu: %v", err)
	}
	tt.Frame()
	rows := tt.Menu()
	for _, want := range []string{"Run now", "Pause", "Edit scheduled task", "Delete"} {
		found := false
		for _, row := range rows {
			if strings.Contains(row, want) {
				found = true
			}
		}
		if !found {
			t.Errorf("card menu missing %q: %v", want, rows)
		}
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	if err := tt.Click("Daily digest"); err != nil {
		t.Fatalf("open the edit page: %v", err)
	}
	tt.Frame()
	for _, want := range []string{"Edit scheduled task", "Settings", "History",
		"Daily at 09:00", "Save", "Run now"} {
		if !tt.HasText(want) {
			t.Errorf("edit page missing %q: %q", want, tt.Texts())
		}
	}
	if title, ok := tt.AccessByRole(ui.RoleTextField, "Task title"); !ok || title.Value != "Daily digest" {
		t.Errorf("edit title field = %+v, want Daily digest: %q", title, tt.Texts())
	}
	if prompt, ok := tt.AccessByRole(ui.RoleTextField, "Instructions"); !ok || prompt.Value != "Summarize the changes" {
		t.Errorf("edit prompt field = %+v, want the task prompt: %q", prompt, tt.Texts())
	}
	// Switching to History loads and shows the empty state.
	h.fake.setRoute("GET", "/api/v1/automations/"+wireAutomation+"/runs", http.StatusOK, `{"items":[]}`)
	if err := tt.Click("History"); err != nil {
		t.Fatalf("open history: %v", err)
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("No runs yet.") }, "the history empty state")
}

// The create page starts without a schedule, adds one from the menu, and
// submits the assembled form.
func TestDesktopAutomationsCreateFlow(t *testing.T) {
	h, tt := automationHarness(t, "")
	awaitSettings(t, tt, func() bool { return tt.HasText("No scheduled tasks yet") }, "the empty state")
	if err := tt.Click("Add scheduled task"); err != nil {
		t.Fatalf("open the create page: %v", err)
	}
	tt.Frame()
	for _, want := range []string{"New scheduled task", "Task title", "Schedule", "Add schedule", "Instructions"} {
		if !tt.HasText(want) {
			t.Errorf("create page missing %q: %q", want, tt.Texts())
		}
	}
	if err := tt.Click("Add schedule"); err != nil {
		t.Fatalf("open frequency menu: %v", err)
	}
	tt.Frame()
	overlaySettle(tt)
	// The full-width schedule field opens a menu as wide as the field,
	// flush with its start edge, with the reference's 32-DIP item rows.
	trigger, ok := tt.AccessByRole(ui.RoleMenuButton, "Add schedule")
	if !ok {
		t.Fatalf("schedule add trigger missing: %q", tt.Texts())
	}
	var menu ui.AccessInfo
	foundMenu := false
	for _, node := range tt.AccessAll() {
		if node.Role == ui.RoleMenu && node.Name == "" {
			menu, foundMenu = node, true
		}
	}
	if !foundMenu {
		t.Fatalf("schedule menu missing: %q", tt.Texts())
	}
	if menu.Bounds.X != trigger.Bounds.X {
		t.Errorf("menu X = %.1f, want trigger start %.1f", menu.Bounds.X, trigger.Bounds.X)
	}
	if menu.Bounds.W != trigger.Bounds.W {
		t.Errorf("menu width = %.1f, want trigger width %.1f", menu.Bounds.W, trigger.Bounds.W)
	}
	if gap := menu.Bounds.Y - (trigger.Bounds.Y + trigger.Bounds.H); gap != clientui.Space4 {
		t.Errorf("menu gap below trigger = %.1f, want 4", gap)
	}
	if item, ok := tt.AccessByRole(ui.RoleMenuItem, "Hourly"); !ok || item.Bounds.H < 32 {
		t.Errorf("frequency menu item = %+v ok=%v, want height at least 32", item.Bounds, ok)
	}
	for _, want := range []string{"Hourly", "Daily", "Weekdays", "Weekly", "Monthly", "Custom"} {
		found := false
		for _, item := range tt.Menu() {
			if item == want {
				found = true
			}
		}
		if !found {
			t.Errorf("frequency menu missing %q: %v", want, tt.Menu())
		}
	}
	if err := tt.ChooseMenuItem("Daily"); err != nil {
		t.Fatalf("choose Daily: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Daily at 09:00") {
		t.Fatalf("schedule preview did not appear: %q", tt.Texts())
	}
	// Fill the prompt field.
	clickField(t, tt, "Instructions")
	tt.Type("Write the weekly report")
	tt.Frame()
	h.fake.setRoute("POST", "/api/v1/automations", http.StatusCreated,
		automationJSON(wireAutomation, "Weekly report", "active", true, time.Now().Add(time.Hour).UnixMilli()))
	if err := tt.Click("Create scheduled task"); err != nil {
		t.Fatalf("create the task: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		body := h.fake.lastPost("/automations")
		if strings.Contains(body, "Write the weekly report") {
			if !strings.Contains(body, `"cronExpr":"0 9 * * *"`) ||
				!strings.Contains(body, `"workspaceID":"`+wireWorkspace+`"`) ||
				!strings.Contains(body, `"model":"anthropic/claude-test`) {
				t.Errorf("create body = %s", body)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the create request never landed: %s; texts=%q", body, tt.Texts())
		}
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
}

// The list's status filter narrows cards, and the run count/status badges
// reflect the task fields.
func TestDesktopAutomationsFiltersAndStatus(t *testing.T) {
	now := time.Now().UnixMilli()
	items := automationJSON(wireAutomation, "Daily digest", "active", true, now+3600_000) + "," +
		automationJSON(wireAutomationPaused, "Weekly review", "completed", false, 0)
	h, tt := automationHarness(t, items)
	awaitSettings(t, tt, func() bool { return tt.HasText("Daily digest") && tt.HasText("Weekly review") },
		"both cards")
	tt.Frame()
	filter, ok := tt.AccessByRole(ui.RoleButton, "Completed")
	if !ok {
		t.Fatalf("the Completed filter pill is missing: %q", tt.Texts())
	}
	tt.ClickAt(filter.Bounds.X+filter.Bounds.W/2, filter.Bounds.Y+filter.Bounds.H/2)
	tt.Frame()
	if tt.HasText("Daily digest") {
		t.Errorf("the completed filter kept the active card: %q", tt.Texts())
	}
	if !tt.HasText("Weekly review") {
		t.Errorf("the completed filter dropped the completed card: %q", tt.Texts())
	}
	_ = h
	_ = json.Valid
}

// Edit actions: pause, run now, unsaved-discard prompt, and delete.
func TestDesktopAutomationsEditActionsAndDialogs(t *testing.T) {
	now := time.Now().UnixMilli()
	active := automationJSON(wireAutomation, "Daily digest", "active", true, now+3600_000)
	h, tt := automationHarness(t, active)
	awaitSettings(t, tt, func() bool { return tt.HasText("Daily digest") }, "the card")
	tt.Frame()
	if err := tt.Click("Daily digest"); err != nil {
		t.Fatalf("open edit: %v", err)
	}
	tt.Frame()

	// Pause from the edit menu; the list reloads with the paused task.
	pausedJSON := automationJSON(wireAutomation, "Daily digest", "paused", false, 0)
	h.fake.setRoute("GET", "/api/v1/automations", http.StatusOK, `{"items":[`+pausedJSON+`]}`)
	h.fake.setRoute("POST", "/api/v1/automations/"+wireAutomation+"/enabled", http.StatusOK, pausedJSON)
	if err := tt.Click("More actions"); err != nil {
		t.Fatalf("open edit menu: %v", err)
	}
	tt.Frame()
	if err := tt.ChooseMenuItem("Pause"); err != nil {
		t.Fatalf("pause: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(h.fake.lastPost("/enabled"), `"enabled":false`) && !time.Now().After(deadline) {
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
	if !strings.Contains(h.fake.lastPost("/enabled"), `"enabled":false`) {
		t.Fatalf("pause never reached the server: %q", h.fake.lastPost("/enabled"))
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("Paused") }, "the paused status")

	// Run now saves first, then posts to /run and shows the queued notice.
	h.fake.setRoute("PATCH", "/api/v1/automations/"+wireAutomation, http.StatusOK, pausedJSON)
	h.fake.setRoute("POST", "/api/v1/automations/"+wireAutomation+"/run", http.StatusOK,
		`{"status":"queued"}`)
	if err := tt.Click("Run now"); err != nil {
		t.Fatalf("run now: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for h.fake.postHits("/run") == 0 && !time.Now().After(deadline) {
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
	if h.fake.postHits("/run") == 0 {
		t.Fatalf("run now never posted")
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("Triggered; running shortly") }, "the queued notice")

	// Editing the title marks the form dirty: back asks to discard.
	clickField(t, tt, "Task title")
	tt.Type(" updated")
	tt.Frame()
	clickAutomationPageBack(t, tt)
	awaitSettings(t, tt, func() bool { return tt.HasText("Discard scheduled task draft?") }, "the discard dialog")
	tt.Frame()
	if err := tt.Click("Cancel"); err != nil {
		t.Fatalf("cancel discard: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Edit scheduled task") {
		t.Fatalf("cancel closed the editor: %q", tt.Texts())
	}
	clickAutomationPageBack(t, tt)
	awaitSettings(t, tt, func() bool { return tt.HasText("Discard scheduled task draft?") }, "the discard dialog again")
	tt.Frame()
	if err := tt.Click("Discard"); err != nil {
		t.Fatalf("discard: %v", err)
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("Add scheduled task") }, "the list")

	// Delete from the card menu confirms in a dialog first.
	h.fake.setRoute("GET", "/api/v1/automations", http.StatusOK, `{"items":[]}`)
	h.fake.setRoute("DELETE", "/api/v1/automations/"+wireAutomation, http.StatusNoContent, "")
	if err := tt.Click("More actions"); err != nil {
		t.Fatalf("open card menu: %v", err)
	}
	tt.Frame()
	if err := tt.ChooseMenuItem("Delete"); err != nil {
		t.Fatalf("request delete: %v", err)
	}
	awaitSettings(t, tt, func() bool { return tt.HasText(`Delete “Daily digest”? This cannot be undone.`) }, "the delete dialog")
	tt.Frame()
	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("confirm delete: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for h.fake.deleteHits("/"+wireAutomation) == 0 && !time.Now().After(deadline) {
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
	if h.fake.deleteHits("/"+wireAutomation) == 0 {
		t.Fatalf("delete never reached the server")
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("No scheduled tasks yet") }, "the empty list")
}

// The history tab renders runs, paginates eight per page, and opens their
// session.
func TestDesktopAutomationsHistoryPagination(t *testing.T) {
	now := time.Now().UnixMilli()
	item := automationJSON(wireAutomation, "Daily digest", "active", true, now+3600_000)
	h, tt := automationHarness(t, item)
	awaitSettings(t, tt, func() bool { return tt.HasText("Daily digest") }, "the card")
	tt.Frame()
	var runs []string
	for i := 0; i < 10; i++ {
		runs = append(runs, fmt.Sprintf(`{"runID":"%s:%d","automationID":%q,"workspaceID":%q,
			"trigger":"schedule","scheduledAt":%d,"dispatchStatus":"dispatched","outcome":"succeeded",
			"sessionID":%q,"attempts":1,"created":%d,"updated":%d}`,
			wireAutomation, i, wireAutomation, wireWorkspace, now-int64(i)*60000,
			wireSession, now-int64(i)*60000, now-int64(i)*60000+12000))
	}
	h.fake.setRoute("GET", "/api/v1/automations/"+wireAutomation+"/runs", http.StatusOK,
		`{"items":[`+strings.Join(runs, ",")+`]}`)
	h.fake.setRoute("GET", "/api/v1/automations/"+wireAutomation, http.StatusOK, item)
	if err := tt.Click("Daily digest"); err != nil {
		t.Fatalf("open edit: %v", err)
	}
	tt.Frame()
	if err := tt.Click("History"); err != nil {
		t.Fatalf("open history: %v", err)
	}
	awaitSettings(t, tt, func() bool { return tt.HasText("Next") }, "the history table")
	tt.Frame()
	if got := countText(tt.Texts(), "Succeeded"); got != 8 {
		t.Errorf("page one rows = %d, want 8: %q", got, tt.Texts())
	}
	if err := tt.Click("Next"); err != nil {
		t.Fatalf("next page: %v", err)
	}
	tt.Frame()
	if got := countText(tt.Texts(), "Succeeded"); got != 2 {
		t.Errorf("page two rows = %d, want 2: %q", got, tt.Texts())
	}
	// The row menu jumps to the produced session.
	clickLastMenuButton(t, tt, "More actions")
	if err := tt.ChooseMenuItem("Go to session"); err != nil {
		t.Fatalf("open the run's session: %v", err)
	}
	tt.Frame()
	if h.d.automationsOpen {
		t.Errorf("the automation page stayed open after jumping to the session")
	}
}

// clickAutomationPageBack clicks the editor's breadcrumb back button, not
// the sidebar's Scheduled tasks entry that shares its name.
func clickAutomationPageBack(t *testing.T, tt *ui.Tester) {
	t.Helper()
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleButton && info.Name == "Scheduled tasks" && info.Bounds.X > sidebarWidth {
			tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
			tt.Frame()
			return
		}
	}
	t.Fatalf("the editor back button is missing: %q", tt.Texts())
}

// clickLastMenuButton clicks the lowest visible menu button with the name,
// picking a history row's menu over the page header's own menu.
func clickLastMenuButton(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	var target *ui.AccessInfo
	for _, info := range tt.AccessAll() {
		if info.Role != ui.RoleMenuButton || info.Name != name || info.Bounds.W <= 0 {
			continue
		}
		copy := info
		if target == nil || copy.Bounds.Y > target.Bounds.Y {
			target = &copy
		}
	}
	if target == nil {
		t.Fatalf("no visible menu button %q: %q", name, tt.Texts())
	}
	tt.ClickAt(target.Bounds.X+target.Bounds.W/2, target.Bounds.Y+target.Bounds.H/2)
	tt.Frame()
}

func countText(texts []string, needle string) int {
	count := 0
	for _, text := range texts {
		if text == needle {
			count++
		}
	}
	return count
}

// Creating without a schedule or prompt is refused locally: the request never
// reaches the server, and the client shows the required-field state.
func TestDesktopAutomationsCreateValidatesRequiredFields(t *testing.T) {
	h, tt := automationHarness(t, "")
	awaitSettings(t, tt, func() bool { return tt.HasText("No scheduled tasks yet") }, "the empty state")
	tt.Frame()
	if err := tt.Click("Add scheduled task"); err != nil {
		t.Fatalf("open create: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Create scheduled task"); err != nil {
		t.Fatalf("click create: %v", err)
	}
	tt.Frame()
	tt.Frame()
	if body := h.fake.lastPost("/automations"); body != "" {
		t.Errorf("an invalid create reached the server: %s", body)
	}
	if !tt.HasText("New scheduled task") {
		t.Errorf("the editor closed on invalid input: %q", tt.Texts())
	}
}

// Adding a custom schedule opens the repeat dialog; confirming fills the
// builder and a later create submits the rule.
func TestDesktopAutomationsCustomRepeatCreate(t *testing.T) {
	h, tt := automationHarness(t, "")
	awaitSettings(t, tt, func() bool { return tt.HasText("No scheduled tasks yet") }, "the empty state")
	tt.Frame()
	if err := tt.Click("Add scheduled task"); err != nil {
		t.Fatalf("open create: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Add schedule"); err != nil {
		t.Fatalf("open frequency menu: %v", err)
	}
	tt.Frame()
	if err := tt.ChooseMenuItem("Custom"); err != nil {
		t.Fatalf("open custom repeat: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Custom repeat") {
		t.Fatalf("custom repeat dialog did not open: %q", tt.Texts())
	}
	overlaySettle(tt)
	// The selected "Never ends" radio centers its 6-DIP dot inside the
	// 16-DIP circle: the circle's center is the dot's fill and points 4
	// DIPs away on every side are the accent fill.
	never, ok := tt.AccessByRole(ui.RoleButton, "Never ends")
	if !ok {
		t.Fatalf("Never ends radio missing: %q", tt.Texts())
	}
	cx := int(never.Bounds.X) + 8 + 8
	cy := int(never.Bounds.Y) + int(never.Bounds.H)/2
	img := tt.Image()
	dot := img.At(cx, cy)
	ring := img.At(cx+4, cy)
	if dot == ring {
		t.Fatalf("radio center %v matches its ring %v, want the dot over the accent fill", dot, ring)
	}
	for _, offset := range [][2]int{{-4, 0}, {0, -4}, {0, 4}} {
		if got := img.At(cx+offset[0], cy+offset[1]); got != ring {
			t.Errorf("radio pixel at offset %v = %v, want accent %v (dot off-center)", offset, got, ring)
		}
	}
	if err := tt.Click("Confirm"); err != nil {
		t.Fatalf("confirm custom repeat: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Every 1 days") || !tt.HasText("Daily at 09:00") {
		// The compact pill and the preview summarize the new schedule.
		if !tt.HasText("Every 1 days") {
			t.Errorf("custom pill missing: %q", tt.Texts())
		}
	}
	clickField(t, tt, "Instructions")
	tt.Type("Run the custom report")
	tt.Frame()
	h.fake.setRoute("POST", "/api/v1/automations", http.StatusCreated,
		automationJSON(wireAutomation, "Custom report", "active", true, time.Now().Add(time.Hour).UnixMilli()))
	if err := tt.Click("Create scheduled task"); err != nil {
		t.Fatalf("create: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		body := h.fake.lastPost("/automations")
		if strings.Contains(body, "Run the custom report") {
			if !strings.Contains(body, `"scheduleRule"`) || !strings.Contains(body, `"unit":"daily"`) ||
				!strings.Contains(body, `"interval":1`) {
				t.Errorf("custom create body = %s", body)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("custom create never landed: %s", body)
		}
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
}

// Failed tasks offer Restart instead of Pause; completed tasks offer neither.
func TestDesktopAutomationsTerminalTaskMenus(t *testing.T) {
	now := time.Now().UnixMilli()
	items := automationJSON(wireAutomation, "Failing report", "failed", false, 0) + "," +
		automationJSON(wireAutomationPaused, "Done report", "completed", false, 0)
	_, tt := automationHarness(t, items)
	awaitSettings(t, tt, func() bool { return tt.HasText("Failing report") && tt.HasText("Done report") }, "the cards")
	tt.Frame()
	// Open the failed card's menu: the card's own "More actions" is in the
	// left column at the card's top-right.
	card, ok := tt.AccessByRole(ui.RoleButton, "Failing report")
	if !ok {
		t.Fatalf("failed card missing: %q", tt.Texts())
	}
	tt.ClickAt(card.Bounds.X+card.Bounds.W-24, card.Bounds.Y+24)
	tt.Frame()
	rows := tt.Menu()
	joined := strings.Join(rows, "|")
	for _, want := range []string{"Run now", "Restart", "Edit scheduled task", "Delete"} {
		if !strings.Contains(joined, want) {
			t.Errorf("failed card menu missing %q: %v", want, rows)
		}
	}
	if strings.Contains(joined, "Pause") || strings.Contains(joined, "Resume") {
		t.Errorf("failed card menu offered pause: %v", rows)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	done, ok := tt.AccessByRole(ui.RoleButton, "Done report")
	if !ok {
		t.Fatalf("completed card missing: %q", tt.Texts())
	}
	tt.ClickAt(done.Bounds.X+done.Bounds.W-24, done.Bounds.Y+24)
	tt.Frame()
	rows = tt.Menu()
	joined = strings.Join(rows, "|")
	if strings.Contains(joined, "Restart") || strings.Contains(joined, "Pause") || strings.Contains(joined, "Resume") {
		t.Errorf("completed card menu offered lifecycle actions: %v", rows)
	}
	_ = now
}
