package mobileui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
)

const testIdleSessionID = "ses_0192f3aa-7b1c-7d2e-8f3a-1234567890aa"

func summariesForGroups(sessions []groupSession) string {
	var b strings.Builder
	b.WriteString(`{"items":[`)
	for i, s := range sessions {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"id":%q,"workspaceID":%q,"directory":"/repo","title":%q,"status":%q,"depth":0,"created":5,"updated":%d}`,
			s.ID, s.workspace, s.Title, s.Status, s.Updated)
	}
	b.WriteString(`]}`)
	return b.String()
}

func numberedRootSessions(n int, workspace string) []groupSession {
	out := make([]groupSession, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, groupSession{
			ID:        fmt.Sprintf("ses_0192f3bb-7b1c-7d2e-8f3a-%012d", i+1),
			Title:     fmt.Sprintf("S%02d", i),
			Status:    "idle",
			Updated:   int64(1000 + i),
			workspace: workspace,
		})
	}
	return out
}

func openProjectSessionList(t *testing.T, h *mobileHarness) {
	t.Helper()
	h.openWorkspacesPage()
	if err := h.tt.Click("Workspace repo"); err != nil {
		t.Fatalf("open project session list: %v", err)
	}
	h.tt.Frame()
}

func findButtonByPrefix(t *testing.T, tt *ui.Tester, prefix string) (ui.AccessInfo, bool) {
	t.Helper()
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleButton && strings.HasPrefix(info.Name, prefix) && !info.Offscreen {
			return info, true
		}
	}
	return ui.AccessInfo{}, false
}

func assertWithinWindowHorizontally(t *testing.T, tt *ui.Tester, width float32) {
	t.Helper()
	for _, info := range tt.AccessAll() {
		if info.Offscreen || info.Bounds.W <= 0 {
			continue
		}
		if info.Bounds.X < -1 || info.Bounds.X+info.Bounds.W > width+1 {
			t.Errorf("element %q (role %v) bounds %+v cross window width %.0f (LAY-07)", info.Name, info.Role, info.Bounds, width)
		}
	}
}

// TestMobileSessionListGeometryAcrossReviewWidths checks measured layout on
// the rendered view (DESIGN.md §10, SPC-03, LIST-01, A11Y-03, LAY-01, LAY-05,
// LAY-07): 16-DIP side margins on phones, 44×44 search and icon targets, rows
// in the 52–64 band with left-aligned titles, trailing status rings, and no
// trailing more button, long titles never causing horizontal overflow, the
// header/search pinned while the list scrolls, and a centered 640-DIP max
// content column at 768 and in the tablet content pane at 1280.
func TestMobileSessionListGeometryAcrossReviewWidths(t *testing.T) {
	const longTitle = "SupercalifragilisticexpialidociousunbrokenToken"
	groups := numberedRootSessions(16, wireWorkspace)
	groups[len(groups)-1].Title = longTitle
	groups[len(groups)-1].Status = "busy"

	h := newMobileHarness(t)
	reloadSummaries(t, h, summariesForGroups(groups))

	for _, width := range []int{320, 390} {
		h.tt.SetSize(width, 600)
		h.tt.Frame()
		openProjectSessionList(t, h)
		h.tt.SetSize(width, 600)
		h.tt.Frame()

		heading, ok := h.tt.AccessByRole(ui.RoleHeading, "repo")
		if !ok || heading.Bounds.X < 15.5 || heading.Bounds.X > 16.5 {
			t.Fatalf("%d: heading X = %+v (found %v), want 16", width, heading.Bounds, ok)
		}
		box, ok := h.tt.AccessByRole(ui.RoleSearch, "Filter sessions")
		if !ok {
			t.Fatalf("%d: search box missing", width)
		}
		if absF(box.Bounds.X-16) > 0.5 || absF(box.Bounds.W-float32(width-32)) > 0.5 || absF(box.Bounds.H-44) > 0.5 {
			t.Errorf("%d: search box bounds = %+v, want X=16 W=%d H=44", width, box.Bounds, width-32)
		}
		newBtn, ok := h.tt.AccessByRole(ui.RoleButton, "New session")
		if !ok || newBtn.Bounds.W < 44 || newBtn.Bounds.H < 44 || newBtn.Bounds.X+newBtn.Bounds.W > float32(width)-15 {
			t.Errorf("%d: New session button = %+v (found %v), want 44x44 inside 16pt right margin", width, newBtn.Bounds, ok)
		}

		rowMain, ok := h.tt.Access("Session " + longTitle)
		if !ok {
			t.Fatalf("%d: long-title session row missing: %q", width, h.tt.Texts())
		}
		if absF(rowMain.Bounds.X-16) > 0.5 || rowMain.Bounds.H < 52 || rowMain.Bounds.H > 64 {
			t.Errorf("%d: row main bounds = %+v, want X=16 and height 52..64", width, rowMain.Bounds)
		}
		if _, ok := findButtonByPrefix(t, h.tt, "Session actions for "); ok {
			t.Errorf("%d: session list row still shows a trailing more button", width)
		}
		titleR, ok := h.tt.Find(longTitle)
		if !ok || absF(titleR.X-(rowMain.Bounds.X+12)) > 0.5 {
			t.Errorf("%d: row title = %+v (found %v), want left-aligned at row leading padding X=%.1f",
				width, titleR, ok, rowMain.Bounds.X+12)
		}
		ring, ok := paintedRowRingBounds(h.tt, float32(width), rowMain.Bounds, false)
		if !ok || absF(ring.X+ring.W-(rowMain.Bounds.X+rowMain.Bounds.W-14)) > 1.5 {
			t.Errorf("%d: painted ring = %+v (found %v), want 16-DIP ring ending 14 DIP inside row %+v",
				width, ring, ok, rowMain.Bounds)
		}
		if titleR.X+titleR.W > ring.X+0.5 {
			t.Errorf("%d: row title %+v overlaps trailing ring %+v", width, titleR, ring)
		}
		assertWithinWindowHorizontally(t, h.tt, float32(width))

		// The title, New session, and search stay pinned while rows scroll.
		barY, btnY, headingY := box.Bounds.Y, newBtn.Bounds.Y, heading.Bounds.Y
		h.tt.Scroll(float32(width)/2, 420, 0, -350)
		h.tt.Frame()
		boxAfter, _ := h.tt.AccessByRole(ui.RoleSearch, "Filter sessions")
		newAfter, _ := h.tt.AccessByRole(ui.RoleButton, "New session")
		headAfter, _ := h.tt.AccessByRole(ui.RoleHeading, "repo")
		if absF(boxAfter.Bounds.Y-barY) > 0.5 || absF(newAfter.Bounds.Y-btnY) > 0.5 || absF(headAfter.Bounds.Y-headingY) > 0.5 {
			t.Errorf("%d: header/search moved while list scrolled: box %v->%v btn %v->%v", width,
				barY, boxAfter.Bounds.Y, btnY, newAfter.Bounds.Y)
		}
	}

	// 768 uses the phone shell with a centered max-width content column.
	h.tt.SetSize(768, 844)
	h.tt.Frame()
	h.m.popToWorkspaces()
	h.tt.Frame()
	if err := h.tt.Click("Workspace repo"); err != nil {
		t.Fatalf("768: open sessions: %v", err)
	}
	h.tt.Frame()
	box768, ok := h.tt.AccessByRole(ui.RoleSearch, "Filter sessions")
	if !ok || absF(box768.Bounds.W-608) > 0.5 {
		t.Fatalf("768: search box width = %+v, want 608 inside the 640 max column", box768.Bounds)
	}
	if absF(box768.Bounds.X-80) > 1 {
		t.Errorf("768: search box X = %.1f, want centered at 80", box768.Bounds.X)
	}
	head768, _ := h.tt.AccessByRole(ui.RoleHeading, "repo")
	if absF(head768.Bounds.X-box768.Bounds.X) > 1 {
		t.Errorf("768: heading X %.1f != search box X %.1f (edges must align)", head768.Bounds.X, box768.Bounds.X)
	}
	assertWithinWindowHorizontally(t, h.tt, 768)

	// 1280 renders the tablet shell with sessionsView in the detail pane;
	// inside that pane the list still centers on its max width and aligns.
	h.tt.SetSize(1280, 844)
	h.tt.Frame()
	sidebar, ok := h.tt.Access("Sessions sidebar")
	if !ok {
		t.Fatalf("1280: tablet sidebar missing")
	}
	boxWide, ok := h.tt.AccessByRole(ui.RoleSearch, "Filter sessions")
	if !ok || absF(boxWide.Bounds.W-608) > 0.5 {
		t.Fatalf("1280: search box width = %+v, want 608", boxWide.Bounds)
	}
	contentLeft := sidebar.Bounds.X + sidebar.Bounds.W
	leftMargin := boxWide.Bounds.X - contentLeft
	rightMargin := float32(1280) - (boxWide.Bounds.X + boxWide.Bounds.W)
	if leftMargin < 16 || rightMargin < 16 || absF(leftMargin-rightMargin) > 1.5 {
		t.Errorf("1280: content margins left %.1f right %.1f, want symmetric and >=16", leftMargin, rightMargin)
	}
	headWide, _ := h.tt.AccessByRole(ui.RoleHeading, "repo")
	if absF(headWide.Bounds.X-boxWide.Bounds.X) > 1 {
		t.Errorf("1280: heading X %.1f != search box X %.1f", headWide.Bounds.X, boxWide.Bounds.X)
	}
	assertWithinWindowHorizontally(t, h.tt, 1280)
}

func absF(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

// TestMobileSessionListPaginationFilterAndClearSearch protects §5.3:
// five root sessions show initially with Show more paging by five; filtering
// searches every session rather than only the first page; a filter with no
// match explains itself and offers Clear search without claiming the project
// is empty; and both the in-field clear icon and Clear search clear the
// input's own text, not just the bound string.
func TestMobileSessionListPaginationFilterAndClearSearch(t *testing.T) {
	groups := numberedRootSessions(12, wireWorkspace)
	h := newMobileHarness(t)
	reloadSummaries(t, h, summariesForGroups(groups))
	h.tt.SetSize(390, 844)
	openProjectSessionList(t, h)

	for _, title := range []string{"S11", "S10", "S09", "S08", "S07"} {
		if !h.tt.HasText(title) {
			t.Fatalf("initial page missing %s: %q", title, h.tt.Texts())
		}
	}
	if h.tt.HasText("S00") || h.tt.HasText("S06") {
		t.Fatalf("initial page showed more than five roots: %q", h.tt.Texts())
	}
	moreBtn, ok := h.tt.AccessByRole(ui.RoleButton, "Show more")
	if !ok || moreBtn.Bounds.H < 44 {
		t.Fatalf("Show more button = %+v (found %v), want a 44pt touch target", moreBtn.Bounds, ok)
	}

	// Filtering reaches past page one to the oldest session S00.
	if err := h.tt.Click("Filter sessions"); err != nil {
		t.Fatalf("focus filter: %v", err)
	}
	h.tt.Type("s00")
	h.tt.Frame()
	if !h.tt.HasText("S00") || h.tt.HasText("S11") {
		t.Fatalf("filter did not find S00 across all pages: %q", h.tt.Texts())
	}
	if _, ok := h.tt.AccessByRole(ui.RoleButton, "Show more"); ok {
		t.Errorf("Show more should hide while a filter is active")
	}

	// No-results state explains the query, not project emptiness.
	h.tt.Type("zz")
	h.tt.Frame()
	if !h.tt.HasText("No sessions match") {
		t.Fatalf("no-matches explanation missing: %q", h.tt.Texts())
	}
	if h.tt.HasText("No sessions in this project yet") {
		t.Fatalf("filtered-empty wrongly claimed the project has no sessions")
	}
	clearIcon, ok := h.tt.AccessByRole(ui.RoleButton, "Clear session filter")
	if !ok || clearIcon.Bounds.W < 44 || clearIcon.Bounds.H < 44 {
		t.Fatalf("in-field clear icon = %+v (found %v), want 44x44", clearIcon.Bounds, ok)
	}
	if err := h.tt.Click("Clear session filter"); err != nil {
		t.Fatalf("click in-field clear: %v", err)
	}
	h.tt.Frame()
	input, _ := h.tt.AccessByRole(ui.RoleTextField, "Filter sessions")
	if h.m.filter != "" || input.Value != "" {
		t.Fatalf("after in-field clear: filter=%q editor value=%q, want both empty", h.m.filter, input.Value)
	}
	if !h.tt.HasText("S11") || h.tt.HasText("S00") {
		t.Fatalf("clearing filter did not restore the five-row default page: %q", h.tt.Texts())
	}

	// Clear search from the empty result works the same way.
	if err := h.tt.Click("Filter sessions"); err != nil {
		t.Fatalf("refocus filter: %v", err)
	}
	h.tt.Type("nothing-matches-this")
	h.tt.Frame()
	if err := h.tt.Click("Clear search"); err != nil {
		t.Fatalf("click Clear search: %v", err)
	}
	h.tt.Frame()
	input, _ = h.tt.AccessByRole(ui.RoleTextField, "Filter sessions")
	if h.m.filter != "" || input.Value != "" || !h.tt.HasText("S11") {
		t.Fatalf("after Clear search: filter=%q value=%q S11=%v", h.m.filter, input.Value, h.tt.HasText("S11"))
	}

	// Show more pages by five until all 12 are listed, then disappears.
	if err := h.tt.Click("Show more"); err != nil {
		t.Fatalf("first Show more: %v", err)
	}
	h.tt.Frame()
	if !h.tt.HasText("S06") || h.tt.HasText("S01") {
		t.Fatalf("after one Show more: want ten rows, S01 still hidden: %q", h.tt.Texts())
	}
	if err := h.tt.Click("Show more"); err != nil {
		t.Fatalf("second Show more: %v", err)
	}
	h.tt.Frame()
	if !h.tt.HasText("S00") || h.tt.HasText("S01") == false {
		t.Fatalf("after two Show more: want all 12 rows listed: %q", h.tt.Texts())
	}
	if _, ok := h.tt.AccessByRole(ui.RoleButton, "Show more"); ok {
		t.Fatalf("Show more still present once all sessions are shown")
	}
}

// TestMobileSessionListEmptyAndLooseTaskStates protects LIST-06 and IA-03:
// an empty project explains itself and offers a 44pt New session primary
// action that opens a local draft, while the loose-task list names Tasks.
func TestMobileSessionListEmptyAndLooseTaskStates(t *testing.T) {
	h := newMobileHarness(t)
	// Drop the server focus on the fixture session so its sync read does not
	// upsert it back into summaries (clientcore keeps focused sessions listed).
	if err := h.server.SetFocus(nil); err != nil {
		t.Fatalf("clear server focus: %v", err)
	}
	reloadSummaries(t, h, `{"items":[]}`)
	h.tt.SetSize(320, 844)
	openProjectSessionList(t, h)
	if !h.tt.HasText("No sessions in this project yet") {
		t.Fatalf("empty project explanation missing: %q", h.tt.Texts())
	}
	box, _ := h.tt.AccessByRole(ui.RoleSearch, "Filter sessions")
	var cta ui.AccessInfo
	found := false
	for _, info := range h.tt.AccessAll() {
		if info.Role == ui.RoleButton && info.Name == "New session" && info.Bounds.Y > box.Bounds.Y+box.Bounds.H {
			cta, found = info, true
		}
	}
	if !found || cta.Bounds.H < 44 || cta.Bounds.W < 44 {
		t.Fatalf("empty-state New session button = %+v (found %v)", cta.Bounds, found)
	}
	h.tt.ClickAt(cta.Bounds.X+cta.Bounds.W/2, cta.Bounds.Y+cta.Bounds.H/2)
	h.tt.Frame()
	if top := h.m.topRoute(); top.kind != routeSessionPage || !top.draft {
		t.Fatalf("empty-state primary action opened route %+v, want a new draft", top)
	}

	// Loose-task list: localized Tasks title and task-specific empty copy.
	h.m.pushRoute(route{kind: routeSessions, workspace: clientcore.LooseWorkspaceID})
	h.tt.Frame()
	if _, ok := h.tt.AccessByRole(ui.RoleHeading, "Tasks"); !ok {
		t.Fatalf("loose-task list heading is not Tasks: %q", h.tt.Texts())
	}
	if !h.tt.HasText("No tasks yet") {
		t.Fatalf("loose-task empty explanation missing: %q", h.tt.Texts())
	}
}

// TestMobileSessionListLongPressAndEscapeDismissal protects LIST-04 and
// LIST-05 on touch: long-pressing a row opens the app's bottom action sheet
// (never the native popup menu that loses choices on Android), and Escape
// dismisses it cleanly without leaving an invisible modal blocker behind.
func TestMobileSessionListLongPressAndEscapeDismissal(t *testing.T) {
	groups := []groupSession{
		{ID: wireSession, Title: "Wire test", Status: "busy", Updated: 900, workspace: wireWorkspace},
		{ID: testIdleSessionID, Title: "Idle root", Status: "idle", Updated: 800, workspace: wireWorkspace},
	}
	h := newMobileHarness(t)
	reloadSummaries(t, h, summariesForGroups(groups))
	h.tt.SetSize(390, 844)
	openProjectSessionList(t, h)

	row, ok := h.tt.Access("Session Idle root")
	if !ok {
		t.Fatalf("idle row missing: %q", h.tt.Texts())
	}
	cx, cy := row.Bounds.X+row.Bounds.W/2, row.Bounds.Y+row.Bounds.H/2
	h.tt.FingerDown(cx, cy)
	h.tt.Advance(600 * time.Millisecond)
	h.tt.Frame()
	h.tt.FingerUp(cx, cy)
	overlaySettle(h.tt)
	h.tt.Frame()

	if menu := h.tt.Menu(); menu != nil {
		t.Fatalf("long-press opened native context menu %q instead of action sheet", menu)
	}
	if _, ok := h.tt.AccessByRole(ui.RoleDialog, "Idle root"); !ok {
		t.Fatalf("row action sheet did not open with the row's title: %+v", h.tt.AccessAll())
	}
	_ = mobileSheetButton(t, h.tt, "Rename session")
	_ = mobileSheetButton(t, h.tt, "Delete session")

	h.tt.Key(0, ui.KeyEscape)
	overlaySettle(h.tt)
	h.tt.Frame()
	if h.m.actionSheetOpen || h.m.menuFor != "" {
		t.Fatalf("after Escape: actionSheetOpen=%v menuFor=%q, want closed and cleared", h.m.actionSheetOpen, h.m.menuFor)
	}
	if _, ok := h.tt.AccessByRole(ui.RoleDialog, "Idle root"); ok {
		t.Fatalf("row action sheet stayed open after Escape")
	}
	if err := h.tt.Click("Session Idle root"); err != nil {
		t.Fatalf("row did not remain clickable after dismissing sheet: %v", err)
	}
	h.tt.Frame()
	if h.m.topRoute().kind != routeSessionPage || h.m.activeSessionID != testIdleSessionID {
		t.Fatalf("tapping row after Escape opened %+v active=%q, want idle session page", h.m.topRoute(), h.m.activeSessionID)
	}
}

// TestMobileSessionListBusyDeleteDisabledWithReason protects IA-08 and
// STA-05: a running session cannot be deleted (the server answers 409 busy),
// so its action sheet states why and keeps Delete session disabled instead
// of offering an action that silently fails.
func TestMobileSessionListBusyDeleteDisabledWithReason(t *testing.T) {
	h := newMobileHarness(t)
	h.tt.SetSize(390, 844)
	openProjectSessionList(t, h)

	longPressElement(t, h.tt, "Session Wire test")
	if !h.tt.HasText("Stop the running session before deleting it") {
		t.Fatalf("busy delete reason missing from action sheet: %q", h.tt.Texts())
	}
	delBtn := mobileSheetButton(t, h.tt, "Delete session")
	if !delBtn.Disabled {
		t.Fatalf("Delete session on a busy row is enabled, want disabled: %+v", delBtn)
	}
	h.tt.ClickAt(delBtn.Bounds.X+delBtn.Bounds.W/2, delBtn.Bounds.Y+delBtn.Bounds.H/2)
	h.tt.Frame()
	if h.m.deleteSessionID != "" {
		t.Fatalf("disabled Delete opened confirmation for %q", h.m.deleteSessionID)
	}
	if _, ok := h.tt.AccessByRole(ui.RoleAlertDialog, ""); ok {
		t.Fatalf("delete confirmation opened for a disabled busy delete")
	}
	clickMobileSheetButton(t, h.tt, "Cancel")
	overlaySettle(h.tt)
	h.tt.Frame()
	if h.m.actionSheetOpen || h.m.menuFor != "" {
		t.Fatalf("Cancel left action sheet flag set: open=%v menuFor=%q", h.m.actionSheetOpen, h.m.menuFor)
	}
}

// TestMobileSessionListDeleteFailureShowsReasonAndRetries protects CPY-05,
// CPY-04, PERM-02, and the error state matrix: confirmation names the session
// and consequence, Cancel starts focused, a refused delete keeps the dialog
// open with what failed / why / next step and a working retry, and a later
// server deletion event removes the row.
func TestMobileSessionListDeleteFailureShowsReasonAndRetries(t *testing.T) {
	groups := []groupSession{
		{ID: testIdleSessionID, Title: "Idle delete me", Status: "idle", Updated: 800, workspace: wireWorkspace},
	}
	h := newMobileHarness(t)
	reloadSummaries(t, h, summariesForGroups(groups))
	h.tt.SetSize(390, 844)
	openProjectSessionList(t, h)

	path := "/api/v1/sessions/" + testIdleSessionID
	h.fake.setRoute("DELETE", path, 409, `{"error":{"type":"conflict","code":"busy","message":"session has an active execution"}}`)

	longPressElement(t, h.tt, "Session Idle delete me")
	clickMobileSheetButton(t, h.tt, "Delete session")
	overlaySettle(h.tt)
	h.tt.Frame()

	dialog, ok := h.tt.AccessByRole(ui.RoleAlertDialog, "")
	if !ok {
		t.Fatalf("delete confirmation dialog missing: %+v", h.tt.AccessAll())
	}
	if dialog.Bounds.X < 15 || dialog.Bounds.X+dialog.Bounds.W > 390-15 {
		t.Fatalf("delete dialog %+v violates 16-DIP side margins on 390", dialog.Bounds)
	}
	cancelBtn, ok := h.tt.AccessByRole(ui.RoleButton, "Cancel")
	if !ok || !cancelBtn.Focused {
		t.Fatalf("Cancel must take default focus in delete dialog (PERM-02): %+v", cancelBtn)
	}
	confirmBtn, ok := h.tt.AccessByRole(ui.RoleButton, "Delete session")
	if !ok || confirmBtn.Bounds.H < 44 || confirmBtn.Bounds.W < 44 || confirmBtn.Disabled {
		t.Fatalf("confirm button = %+v (found %v), want enabled and >=44x44", confirmBtn, ok)
	}

	if err := h.tt.Click("Delete session"); err != nil {
		t.Fatalf("confirm delete: %v", err)
	}
	var alertText string
	deadline := time.Now().Add(5 * time.Second)
	for alertText == "" {
		h.tt.Frame()
		for _, info := range h.tt.AccessAll() {
			if info.Role == ui.RoleAlert && strings.Contains(info.Name, "Could not delete") {
				alertText = info.Name
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("delete failure never showed an alert: %q", h.tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
	for _, want := range []string{"Idle delete me", "session has an active execution", "try again"} {
		if !strings.Contains(alertText, want) {
			t.Errorf("error alert %q missing %q (CPY-04)", alertText, want)
		}
	}
	if h.m.deleteSessionID != testIdleSessionID {
		t.Fatalf("failed delete closed the confirmation dialog")
	}
	if !h.tt.HasText("Idle delete me") {
		t.Fatalf("failed delete removed the row from the list")
	}
	confirmBtn, _ = h.tt.AccessByRole(ui.RoleButton, "Delete session")
	if confirmBtn.Disabled {
		t.Fatalf("retry confirm button stayed disabled after failure settled")
	}

	// Server accepts the retry: dialog closes, then the authoritative
	// session.deleted event removes the row.
	h.fake.setRoute("DELETE", path, 204, "")
	beforeHits := h.fake.deleteHits(path)
	if err := h.tt.Click("Delete session"); err != nil {
		t.Fatalf("retry delete: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for h.m.deleteSessionID != "" || h.fake.deleteHits(path) <= beforeHits {
		h.tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("delete retry did not complete: deleteSessionID=%q hits=%d", h.m.deleteSessionID, h.fake.deleteHits(path))
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.fake.publish(fmt.Sprintf(`{"id":"evt_delete_%s","created":99,"type":"session.deleted","data":{},"sessionID":%q,"durable":{"aggregateID":%q,"seq":99,"version":1}}`,
		testIdleSessionID, testIdleSessionID, testIdleSessionID))
	deadline = time.Now().Add(5 * time.Second)
	for h.tt.HasText("Idle delete me") {
		h.tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("deleted session row stayed listed after server event: %q", h.tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestMobileSessionListSuspendedBannerKeepsRowsAndResumes protects SHELL-02
// and the offline state row: a suspended connection shows a non-blocking
// banner with a Reconnect action over readable cached rows, and Reconnect
// resumes the link and clears the banner once live.
func TestMobileSessionListSuspendedBannerKeepsRowsAndResumes(t *testing.T) {
	h := newMobileHarness(t)
	h.tt.SetSize(390, 844)
	openProjectSessionList(t, h)

	h.m.Suspend()
	deadline := time.Now().Add(5 * time.Second)
	for h.server.State() != clientkit.StateSuspended {
		h.tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("server did not suspend: %s", h.server.State())
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.tt.Frame()
	banner, ok := h.tt.AccessByRole(ui.RoleStatus, "Connection is paused in the background.")
	if !ok {
		t.Fatalf("suspended banner missing: %q", h.tt.Texts())
	}
	if !h.tt.HasText("Wire test") {
		t.Fatalf("cached session row hidden behind offline state: %q", h.tt.Texts())
	}
	if banner.Bounds.W <= 0 || banner.Bounds.H <= 0 {
		t.Fatalf("banner bounds = %+v", banner.Bounds)
	}
	if err := h.tt.Click("Reconnect"); err != nil {
		t.Fatalf("click Reconnect on suspended banner: %v", err)
	}
	deadline = time.Now().Add(10 * time.Second)
	for h.server.State() != clientkit.StateLive || h.tt.HasText("Connection is paused") {
		h.tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("Reconnect did not resume connection (state=%s): %q", h.server.State(), h.tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestMobileSessionLoadingSkeletonAfter300ms protects PERF-04 and STA-02:
// the waiting explanation shows immediately, skeleton rows hold off until
// 300 ms have elapsed, and once shown they occupy the full content width and
// three 56-DIP row slots with 4-DIP gaps (176 DIP total).
func TestMobileSessionLoadingSkeletonAfter300ms(t *testing.T) {
	m := &Mobile{}
	tt := ui.NewTesterWith(func(c *ui.Context) {
		c.SetTheme(clientui.ThemeFor(false))
		ui.Column(c).FillWidth().Padding(0, 16).Children(func() {
			m.sessionsLoading(c)
		})
	}, 390, 600, ui.TesterOptions{Now: time.Unix(1_700_000_000, 0)})
	loadingText := "Loading sessions from the server…"

	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleStatus, loadingText); !ok {
		t.Fatalf("loading explanation missing on first frame")
	}
	if _, ok := tt.AccessByRole(ui.RoleGroup, loadingText); ok {
		t.Fatalf("skeleton rendered before 300 ms elapsed")
	}
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleGroup, loadingText); ok {
		t.Fatalf("skeleton rendered at 200 ms, before the 300 ms threshold")
	}
	tt.Advance(150 * time.Millisecond)
	tt.Frame()
	group, ok := tt.AccessByRole(ui.RoleGroup, loadingText)
	if !ok {
		t.Fatalf("skeleton group missing after 350 ms")
	}
	if absF(group.Bounds.X-16) > 0.5 || absF(group.Bounds.W-358) > 0.5 || absF(group.Bounds.H-176) > 0.5 {
		t.Errorf("skeleton group bounds = %+v, want X=16 W=358 H=176 (3*56 + 2*4)", group.Bounds)
	}
}

// TestMobileSessionListHoldsLayoutAt200PercentAndTouchTargets protects
// A11Y-06 and LAY-07 at 200% text: touch targets stay at least 44×44, back
// stays above the title, the title never wraps into its rows, and nothing on
// the page overflows horizontally (including an offline banner).
func TestMobileSessionListHoldsLayoutAt200PercentAndTouchTargets(t *testing.T) {
	longTitle := "A session title that is far too long to fit on one narrow phone line at double size"
	groups := []groupSession{
		{ID: testIdleSessionID, Title: longTitle, Status: "busy", Updated: time.Now().Add(-3 * time.Hour).UnixMilli(), workspace: wireWorkspace},
	}
	h := newMobileHarness(t)
	if err := h.server.SetFocus(nil); err != nil {
		t.Fatalf("clear server focus: %v", err)
	}
	reloadSummaries(t, h, summariesForGroups(groups))
	h.tt.SetSize(320, 844)
	openProjectSessionList(t, h)
	h.m.Suspend()
	deadline := time.Now().Add(5 * time.Second)
	for h.server.State() != clientkit.StateSuspended {
		h.tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("server did not suspend: %s", h.server.State())
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	h.tt.SetSize(320, 844)
	h.tt.Frame()
	// At phone height nothing may overflow horizontally even with the banner up.
	assertWithinWindowHorizontally(t, h.tt, 320)
	// Give the 200% header + banner + row a tall viewport so the first row is
	// above the bottom tab bar and its bounds are measurable unclipped.
	h.tt.SetSize(320, 1500)
	h.tt.Frame()
	back, ok := h.tt.AccessByRole(ui.RoleButton, "Back")
	if !ok || back.Bounds.W < 44 || back.Bounds.H < 44 {
		t.Fatalf("200%% back button = %+v", back.Bounds)
	}
	newBtn, ok := h.tt.AccessByRole(ui.RoleButton, "New session")
	if !ok || newBtn.Bounds.W < 44 || newBtn.Bounds.H < 44 {
		t.Fatalf("200%% New session button = %+v", newBtn.Bounds)
	}
	heading, ok := h.tt.AccessByRole(ui.RoleHeading, "repo")
	if !ok || heading.Bounds.Y < back.Bounds.Y+back.Bounds.H-0.5 {
		t.Fatalf("200%% heading %+v overlaps back %+v", heading.Bounds, back.Bounds)
	}
	if heading.Bounds.H > 100 {
		t.Errorf("200%% heading wrapped to multiple lines: %+v", heading.Bounds)
	}
	if _, ok := h.tt.Access("Session actions for " + longTitle); ok {
		t.Fatalf("200%% session list row still shows a trailing more button")
	}
	reconnect, ok := h.tt.AccessByRole(ui.RoleButton, "Reconnect")
	if !ok || reconnect.Bounds.W < 44 || reconnect.Bounds.H < 44 {
		t.Fatalf("200%% banner Reconnect button = %+v (found %v)", reconnect.Bounds, ok)
	}
	if banner, ok := h.tt.AccessByRole(ui.RoleStatus, ""); ok && banner.Bounds.H > 420 {
		t.Errorf("200%% banner grew into an abnormally tall narrow column: %+v", banner.Bounds)
	}
	titleR, ok1 := h.tt.Find(longTitle)
	rowMain, ok2 := h.tt.Access("Session " + longTitle)
	if !ok1 || !ok2 {
		t.Fatalf("200%% row title/main target missing: title=%v row=%v", ok1, ok2)
	}
	if titleR.X < rowMain.Bounds.X-0.5 || titleR.X+titleR.W > rowMain.Bounds.X+rowMain.Bounds.W+1 {
		t.Errorf("200%% row title %+v escapes row main target %+v", titleR, rowMain.Bounds)
	}
	if ring, okRing := paintedRowRingBounds(h.tt, 320, rowMain.Bounds, false); okRing {
		if ring.X+ring.W > rowMain.Bounds.X+rowMain.Bounds.W-12.5 ||
			titleR.X+titleR.W > ring.X+0.5 {
			t.Errorf("200%% ring %+v overlaps title %+v or escapes row %+v", ring, titleR, rowMain.Bounds)
		}
	} else {
		t.Errorf("200%% running ring missing from trailing slot of row %+v", rowMain.Bounds)
	}
	if metaR, okMeta := h.tt.Find("Running · 3h"); okMeta {
		if titleR.Y+titleR.H > metaR.Y+0.5 || metaR.Y+metaR.H > rowMain.Bounds.Y+rowMain.Bounds.H+1 {
			t.Errorf("200%% title %+v / metadata %+v overlap or escape row %+v", titleR, metaR, rowMain.Bounds)
		}
	} else {
		t.Errorf("200%% row metadata text missing from render labels: %q", h.tt.Texts())
	}
}

// TestMobileSessionListMaterialActionSheetShowsReasonAndWorks covers the
// Android Material look (DESIGN.md §10.2): the action sheet surfaces its
// Message reason on Material as well as Cupertino, disables busy delete, and
// closes by an outside tap without leaking its open state.
func TestMobileSessionListMaterialActionSheetShowsReasonAndWorks(t *testing.T) {
	defer mobile.SetLook(mobile.Automatic)
	mobile.SetLook(mobile.Material)
	h := newMobileHarness(t)
	h.tt.SetSize(390, 844)
	openProjectSessionList(t, h)

	longPressElement(t, h.tt, "Session Wire test")
	h.tt.Frame()
	if !h.tt.HasText("Stop the running session before deleting it") {
		t.Fatalf("Material action sheet dropped the Message reason: %q", h.tt.Texts())
	}
	delBtn, ok := h.tt.AccessByRole(ui.RoleButton, "Delete session")
	if !ok || !delBtn.Disabled {
		t.Fatalf("Material Delete session = %+v (found %v), want disabled", delBtn, ok)
	}
	// Tap the dimmed area above the bottom sheet to dismiss it.
	h.tt.FingerDown(195, 60)
	h.tt.FingerUp(195, 60)
	overlaySettle(h.tt)
	h.tt.Frame()
	if h.m.actionSheetOpen || h.m.menuFor != "" {
		t.Fatalf("Material outside tap left action sheet open: open=%v menuFor=%q", h.m.actionSheetOpen, h.m.menuFor)
	}
}

// TestMobileSessionListChineseHighContrast protects CPY-06, A11Y-06, and
// IA-03 under a Chinese locale with dark high-contrast reduced-motion
// preferences: localized labels name the controls and the primary path
// (New session) still opens a draft.
func TestMobileSessionListChineseHighContrast(t *testing.T) {
	h := newMobileHarness(t)
	h.tt.SetDark(true)
	h.tt.SetSize(320, 844)
	openProjectSessionList(t, h)
	h.tt.SetLocale("zh-Hans")
	h.tt.SetPreferences(ui.Preferences{HighContrast: true, ReduceMotion: true})
	h.tt.Frame()

	if _, ok := h.tt.AccessByRole(ui.RoleButton, "返回"); !ok {
		t.Fatalf("Chinese Back label missing: %q", h.tt.Texts())
	}
	if _, ok := h.tt.AccessByRole(ui.RoleButton, "新建会话"); !ok {
		t.Fatalf("Chinese New session label missing: %q", h.tt.Texts())
	}
	if err := h.tt.Click("新建会话"); err != nil {
		t.Fatalf("Chinese New session click: %v", err)
	}
	h.tt.Frame()
	if top := h.m.topRoute(); !top.draft {
		t.Fatalf("Chinese primary path did not open a draft: %+v", top)
	}
	assertWithinWindowHorizontally(t, h.tt, 320)
}

// TestMobileSessionListRTLNoOverlap protects A11Y-07: under RTL direction the
// row's trailing status ring mirrors to the left of the title without
// overlapping it or leaving the row or window.
func TestMobileSessionListRTLNoOverlap(t *testing.T) {
	h := newMobileHarness(t)
	h.tt.SetSize(320, 844)
	openProjectSessionList(t, h)
	h.tt.SetDirection(ui.RightToLeft)
	h.tt.Frame()

	rowMain, ok := h.tt.Access("Session Wire test")
	if !ok {
		t.Fatalf("RTL row main target missing")
	}
	titleR, ok := h.tt.Find("Wire test")
	if !ok {
		t.Fatalf("RTL row title missing")
	}
	ring, ok := paintedRowRingBounds(h.tt, 320, rowMain.Bounds, true)
	if !ok {
		t.Fatalf("RTL running ring missing")
	}
	if ring.X+ring.W > titleR.X+0.5 {
		t.Errorf("RTL ring %+v overlaps or sits right of title %+v (trailing mirrors to the left)", ring, titleR)
	}
	if ring.X < rowMain.Bounds.X-0.5 {
		t.Errorf("RTL ring %+v escapes row main target %+v", ring, rowMain.Bounds)
	}
	assertWithinWindowHorizontally(t, h.tt, 320)
}

// paintedRowRingBounds measures the painted pixels inside a touch row's
// trailing 20-DIP status slot (which mirrors to the physical left in RTL) and
// returns their bounds in window DIPs.
func paintedRowRingBounds(tt *ui.Tester, width float32, row ui.Rect, rtl bool) (ui.Rect, bool) {
	img := tt.Image()
	if img == nil {
		return ui.Rect{}, false
	}
	scale := float32(img.Bounds().Dx()) / width
	slotStart := row.X + row.W - 32
	bgX := row.X + 4
	if rtl {
		slotStart = row.X + 12
		bgX = row.X + row.W - 4
	}
	centerY := row.Y + row.H/2
	bg := img.RGBAAt(int(bgX*scale), int(centerY*scale))
	minX, minY := img.Bounds().Dx(), img.Bounds().Dy()
	maxX, maxY := -1, -1
	for y := max(0, int((centerY-10)*scale)); y <= int((centerY+10)*scale) && y < img.Bounds().Dy(); y++ {
		for x := max(0, int(slotStart*scale)); x <= int((slotStart+20)*scale) && x < img.Bounds().Dx(); x++ {
			if colorDistance(img.RGBAAt(x, y), bg) <= 24 {
				continue
			}
			if x < minX {
				minX = x
			}
			if x > maxX {
				maxX = x
			}
			if y < minY {
				minY = y
			}
			if y > maxY {
				maxY = y
			}
		}
	}
	if maxX < minX || maxY < minY {
		return ui.Rect{}, false
	}
	return ui.Rect{
		X: float32(minX) / scale,
		Y: float32(minY) / scale,
		W: float32(maxX-minX+1) / scale,
		H: float32(maxY-minY+1) / scale,
	}, true
}

// TestMobileSessionDeleteConfirmKeepsConsequenceAt200Percent protects CPY-05
// and A11Y-06 together: at 200% text on a 320-wide phone, the irreversibility
// sentence is rendered in full inside the dialog (never cut mid-sentence by a
// shrunk scroll box) and both Cancel and Delete session stay below it inside
// the panel.
func TestMobileSessionDeleteConfirmKeepsConsequenceAt200Percent(t *testing.T) {
	groups := []groupSession{
		{ID: testIdleSessionID, Title: "Idle", Status: "idle", Updated: 800, workspace: wireWorkspace},
	}
	h := newMobileHarness(t)
	reloadSummaries(t, h, summariesForGroups(groups))
	h.tt.SetSize(320, 844)
	openProjectSessionList(t, h)
	h.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	h.m.beginDeleteSession(testIdleSessionID)
	for range 12 {
		h.tt.Advance(20 * time.Millisecond)
		h.tt.Frame()
	}

	dialog, ok := h.tt.AccessByRole(ui.RoleAlertDialog, `Delete “Idle”?`)
	if !ok {
		t.Fatalf("200%% delete dialog missing: %+v", h.tt.AccessAll())
	}
	fullBody := "Its conversation and history will be deleted. This cannot be undone."
	bodyR, ok := h.tt.Find(fullBody)
	if !ok {
		t.Fatalf("full consequence body not laid out: %q", h.tt.Texts())
	}
	cancelBtn, ok1 := h.tt.AccessByRole(ui.RoleButton, "Cancel")
	delBtn, ok2 := h.tt.AccessByRole(ui.RoleButton, "Delete session")
	if !ok1 || !ok2 {
		t.Fatalf("dialog action buttons missing: %+v", h.tt.AccessAll())
	}
	// Measure the same string at the same font size and width without a
	// clipping ancestor: a dialog body that is not cut shows its full natural
	// height.
	ref := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(clientui.ThemeFor(false))
		ui.Column(c).Width(bodyR.W).Children(func() {
			ui.Text(c, fullBody).FontSize(32).LineHeight(1.5)
		})
	}, 400, 900)
	ref.Frame()
	naturalR, ok := ref.Find(fullBody)
	if !ok {
		t.Fatalf("reference body text did not lay out")
	}
	if bodyR.H < naturalR.H-1 {
		t.Errorf("200%% body visible height = %.1f, want full natural height %.1f (not clipped)", bodyR.H, naturalR.H)
	}
	if bodyR.Y+bodyR.H > cancelBtn.Bounds.Y+1 {
		t.Errorf("body %+v overlaps Cancel %+v", bodyR, cancelBtn.Bounds)
	}
	if delBtn.Bounds.Y+delBtn.Bounds.H > dialog.Bounds.Y+dialog.Bounds.H+1 {
		t.Errorf("Delete button %+v escapes dialog %+v", delBtn.Bounds, dialog.Bounds)
	}
}

// TestMobileSessionRowCopyActionsAndFeedback protects the completed session
// row sheet (DESIGN.md §5.2, CPY-04): Copy session ID and Copy session
// directory write the session's own values to the clipboard and confirm with
// a toast, and a clipboard failure surfaces its reason in an error toast.
func TestMobileSessionRowCopyActionsAndFeedback(t *testing.T) {
	h := newMobileHarness(t)
	h.tt.SetSize(390, 844)
	openProjectSessionList(t, h)

	longPressElement(t, h.tt, "Session Wire test")
	for _, label := range []string{"Rename session", "Copy session ID", "Copy session directory", "Delete session"} {
		if _, ok := h.tt.AccessByRole(ui.RoleButton, label); !ok {
			t.Fatalf("session row sheet missing %q: %q", label, h.tt.Texts())
		}
	}
	if err := h.tt.Click("Copy session ID"); err != nil {
		t.Fatalf("copy session ID: %v", err)
	}
	waitForCondition(t, h.tt, func() bool {
		return h.tt.Clipboard() == wireSession && h.tt.HasText("Copied to clipboard")
	}, "session ID on the clipboard with a copied toast")

	h.tt.FailClipboard(errors.New("clipboard unavailable"))
	longPressElement(t, h.tt, "Session Wire test")
	if err := h.tt.Click("Copy session ID"); err != nil {
		t.Fatalf("copy session ID with failing clipboard: %v", err)
	}
	waitForCondition(t, h.tt, func() bool {
		return h.tt.HasText("Copy failed: clipboard unavailable")
	}, "copy failure toast naming the reason")

	h.tt.FailClipboard(nil)
	longPressElement(t, h.tt, "Session Wire test")
	if err := h.tt.Click("Copy session directory"); err != nil {
		t.Fatalf("copy session directory: %v", err)
	}
	waitForCondition(t, h.tt, func() bool {
		return h.tt.Clipboard() == "/repo" && h.tt.HasText("Copied to clipboard")
	}, "session directory on the clipboard with a copied toast")
}

// TestMobileSessionRowCopyDirectoryDisabledWithoutDirectory protects IA-08
// and STA-05 on touch: a session with no working directory keeps Copy session
// directory visible but disabled, states why on the row itself, and does not
// touch the clipboard when tapped.
func TestMobileSessionRowCopyDirectoryDisabledWithoutDirectory(t *testing.T) {
	h := newMobileHarness(t)
	if err := h.server.SetFocus(nil); err != nil {
		t.Fatalf("clear server focus: %v", err)
	}
	reloadSummaries(t, h, `{"items":[{"id":"`+testIdleSessionID+`","workspaceID":"`+wireWorkspace+`","directory":"","title":"No directory","status":"idle","depth":0,"created":5,"updated":900}]}`)
	h.tt.SetSize(390, 844)
	openProjectSessionList(t, h)

	longPressElement(t, h.tt, "Session No directory")
	btn := mobileSheetButton(t, h.tt, "Copy session directory")
	if !btn.Disabled {
		t.Fatalf("Copy session directory without a directory is enabled: %+v", btn)
	}
	if !h.tt.HasText("This session has no directory to copy") {
		t.Fatalf("disabled Copy session directory omits its reason: %q", h.tt.Texts())
	}
	h.tt.ClickAt(btn.Bounds.X+btn.Bounds.W/2, btn.Bounds.Y+btn.Bounds.H/2)
	h.tt.Frame()
	if h.tt.Clipboard() != "" || !h.m.actionSheetOpen {
		t.Fatalf("disabled Copy session directory changed clipboard=%q or closed the sheet", h.tt.Clipboard())
	}
}

// TestMobileSessionRowMenuKeyOpensActionSheet protects LIST-04 for hardware
// keyboards: tabbing to a session row and pressing Shift+F10 (or the context
// menu key) opens the bottom action sheet, never the native popup menu, and
// without activating the row.
func TestMobileSessionRowMenuKeyOpensActionSheet(t *testing.T) {
	h := newMobileHarness(t)
	h.tt.SetSize(390, 844)
	openProjectSessionList(t, h)

	focused := false
	for range 12 {
		h.tt.Key(0, ui.KeyTab)
		h.tt.Frame()
		if row, ok := h.tt.Access("Session Wire test"); ok && row.Focused {
			focused = true
			break
		}
	}
	if !focused {
		t.Fatalf("Tab never focused the session row: %+v", h.tt.AccessAll())
	}
	h.tt.Key(ui.Shift, ui.KeyF10)
	overlaySettle(h.tt)
	if h.tt.Menu() != nil {
		t.Fatalf("Shift+F10 opened the native menu %q instead of the action sheet", h.tt.Menu())
	}
	if _, ok := h.tt.AccessByRole(ui.RoleDialog, "Wire test"); !ok {
		t.Fatalf("Shift+F10 did not open the row's action sheet: %+v", h.tt.AccessAll())
	}
	if h.m.topRoute().kind != routeSessions {
		t.Fatalf("keyboard menu opened route %v, want the session list", h.m.topRoute().kind)
	}
	if _, ok := h.tt.AccessByRole(ui.RoleButton, "Copy session ID"); !ok {
		t.Fatalf("keyboard-opened sheet lacks Copy session ID: %q", h.tt.Texts())
	}
}

// TestMobileSessionRenameFailureStaysInSheetAndRetries protects CPY-04,
// STA-04, and SET-05: a refused rename keeps the sheet open with an inline
// three-part error and a re-enabled save button, and a later retry succeeds
// and closes the sheet.
func TestMobileSessionRenameFailureStaysInSheetAndRetries(t *testing.T) {
	groups := []groupSession{
		{ID: testIdleSessionID, Title: "Idle rename", Status: "idle", Updated: 800, workspace: wireWorkspace},
	}
	h := newMobileHarness(t)
	if err := h.server.SetFocus(nil); err != nil {
		t.Fatalf("clear server focus: %v", err)
	}
	reloadSummaries(t, h, summariesForGroups(groups))
	h.tt.SetSize(390, 844)
	openProjectSessionList(t, h)

	path := "/api/v1/sessions/" + testIdleSessionID
	h.fake.setRoute("PATCH", path, 500, `{"error":{"type":"internal","code":"storage","message":"disk full"}}`)
	longPressElement(t, h.tt, "Session Idle rename")
	clickMobileSheetButton(t, h.tt, "Rename session")
	overlaySettle(h.tt)
	h.m.renameDraft = "Renamed title"
	h.tt.Frame()
	clickMobileSheetButton(t, h.tt, "Apply the rename")

	waitForCondition(t, h.tt, func() bool {
		return h.tt.HasText("Could not rename") && h.tt.HasText("disk full")
	}, "inline rename failure reason")
	overlaySettle(h.tt)
	if !h.m.sessionRenameOpen || h.m.renameID != testIdleSessionID {
		t.Fatalf("failed rename closed or retargeted the sheet: open=%v id=%q", h.m.sessionRenameOpen, h.m.renameID)
	}
	saveBtn := mobileSheetButton(t, h.tt, "Apply the rename")
	if saveBtn.Disabled {
		t.Fatalf("save button stayed disabled after a failed rename: %+v", saveBtn)
	}

	h.fake.setRoute("PATCH", path, 200, `{"id":"`+testIdleSessionID+`","workspaceID":"`+wireWorkspace+`","directory":"/repo","title":"Renamed title","status":"idle","created":5,"updated":9}`)
	clickMobileSheetButton(t, h.tt, "Apply the rename")
	waitForCondition(t, h.tt, func() bool {
		return !h.m.sessionRenameOpen && strings.Contains(h.fake.lastPost("/"+testIdleSessionID), `"title":"Renamed title"`)
	}, "successful rename retry closing the sheet")
}

func waitForCondition(t *testing.T, tt *ui.Tester, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; texts=%q clipboard=%q", what, tt.Texts(), tt.Clipboard())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestMobileRelativeTimeUsesDesktopIntervals protects sidebar parity: mobile
// rows, details, and the Tasks entry format every timestamp as the same
// relative interval the desktop sidebar shows ("just now", "5m", "3h", "2d" /
// "刚刚", "5分", "3小时", "2天"), including older than 24 hours, rather than
// falling back to an absolute calendar date.
func TestMobileRelativeTimeUsesDesktopIntervals(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name string
		at   int64
		en   string
		zh   string
	}{
		{"zero", 0, "—", "—"},
		{"just-now", now.Add(-20 * time.Second).UnixMilli(), "just now", "刚刚"},
		{"minutes", now.Add(-5 * time.Minute).UnixMilli(), "5m", "5分"},
		{"hours", now.Add(-3 * time.Hour).UnixMilli(), "3h", "3小时"},
		{"one-day", now.Add(-26 * time.Hour).UnixMilli(), "1d", "1天"},
		{"many-days", now.Add(-9 * 24 * time.Hour).UnixMilli(), "9d", "9天"},
	}
	for _, tc := range cases {
		for _, loc := range []struct {
			tag  string
			want string
		}{{"en", tc.en}, {"zh-Hans", tc.zh}} {
			tt := ui.NewTester(func(c *ui.Context) {
				ui.Text(c, relativeTime(c, tc.at))
			}, 200, 60)
			tt.SetLocale(loc.tag)
			tt.Frame()
			if !tt.HasText(loc.want) {
				t.Errorf("%s/%s: relativeTime = %q, want %q (desktop sidebar format)", tc.name, loc.tag, tt.Texts(), loc.want)
			}
		}
	}
}
