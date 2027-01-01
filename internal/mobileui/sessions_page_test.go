package mobileui

import (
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

func openProjectSessionList(t *testing.T, h *mobileHarness) {
	t.Helper()
	h.openWorkspacesPage()
	if err := h.tt.Click("Workspace repo"); err != nil {
		t.Fatalf("open project session list: %v", err)
	}
	h.tt.Advance(300 * time.Millisecond)
	h.tt.Frame()
}

// TestMobileSessionListProjectNameLivesInToolbar protects the 2026-12-26
// toolbar-title decision: the workspace name is the page's single level-1
// heading inside the 48-DIP toolbar row alongside Back and New session,
// single-line and left of New session, with no separate large-title band below.
func TestMobileSessionListProjectNameLivesInToolbar(t *testing.T) {
	h := newMobileHarness(t)
	h.tt.SetSize(390, 844)
	openProjectSessionList(t, h)

	title, ok := h.tt.AccessByRole(ui.RoleHeading, "repo")
	if !ok {
		t.Fatalf("project name heading missing: %q", h.tt.Texts())
	}
	back, ok := h.tt.AccessByRole(ui.RoleButton, "Back")
	if !ok {
		t.Fatalf("back button missing: %q", h.tt.Texts())
	}
	add, ok := h.tt.AccessByRole(ui.RoleButton, "New session")
	if !ok {
		t.Fatalf("new session button missing: %q", h.tt.Texts())
	}
	titleMid := title.Bounds.Y + title.Bounds.H/2
	backMid := back.Bounds.Y + back.Bounds.H/2
	addMid := add.Bounds.Y + add.Bounds.H/2
	if absF(titleMid-backMid) > 2 || absF(titleMid-addMid) > 2 {
		t.Errorf("project title center Y %.1f is not in the toolbar row with back %.1f and new %.1f", titleMid, backMid, addMid)
	}
	if !(back.Bounds.X < title.Bounds.X && title.Bounds.X+title.Bounds.W <= add.Bounds.X+0.5) {
		t.Errorf("horizontal order back=%+v title=%+v add=%+v, want back < title < add", back.Bounds, title.Bounds, add.Bounds)
	}
	if title.Bounds.H > 24 {
		t.Errorf("project title height %.1f looks like a large/wrapped title row, want single-line 14pt", title.Bounds.H)
	}
	assertWithinWindowHorizontally(t, h.tt, 390)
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

func absF(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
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
	awaitMobile(t, h.tt, func(tt *ui.Tester) bool { return h.m.topRoute().draft }, "the Chinese draft route")
	settleMobileRoute(h.tt)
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

// The empty session list keeps only the explanation text in the content area:
// per user decision (2026-12-26) no content-level white "New session" CTA button
// is rendered there; creating a session uses the single top-bar + action.
func TestMobileSessionListEmptyStateHasNoContentCTA(t *testing.T) {
	t.Parallel()
	h := newMobileHarness(t)
	tt := h.tt

	for _, tc := range []struct {
		name      string
		workspace clientcore.ID
		body      string
	}{
		{name: "project empty", workspace: clientcore.ParseID("ws_empty_project"), body: "No sessions in this project yet"},
		{name: "loose tasks empty", workspace: clientcore.LooseWorkspaceID, body: "No tasks yet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.m.pushRoute(route{kind: routeSessions, workspace: tc.workspace})
			tt.Frame()
			awaitMobile(t, tt, func(tt *ui.Tester) bool {
				return tt.HasText(tc.body)
			}, "empty explanation")
			overlaySettle(tt)

			var newSessionButtons []ui.AccessInfo
			for _, a := range tt.AccessAll() {
				if a.Role == ui.RoleButton && a.Name == "New session" {
					newSessionButtons = append(newSessionButtons, a)
				}
			}
			if len(newSessionButtons) != 1 {
				t.Fatalf("'New session' buttons = %d (%+v), want exactly 1 (top bar only, no content CTA)", len(newSessionButtons), newSessionButtons)
			}
			topBtn := newSessionButtons[0]
			filter, ok := tt.AccessByRole(ui.RoleTextField, "Filter sessions")
			if !ok {
				t.Fatal("session filter field missing")
			}
			if topBtn.Bounds.Y+topBtn.Bounds.H >= filter.Bounds.Y {
				t.Fatalf("'New session' button at %+v sits below filter at %+v — content CTA still present", topBtn.Bounds, filter.Bounds)
			}

			// The single top-bar button still opens the workspace's draft.
			tt.ClickAt(topBtn.Bounds.X+topBtn.Bounds.W/2, topBtn.Bounds.Y+topBtn.Bounds.H/2)
			awaitMobile(t, tt, func(tt *ui.Tester) bool {
				top, active := h.m.draftActive()
				return active && top.workspace == tc.workspace
			}, "the prepared top-bar draft")
			settleMobileRoute(tt)
			if top, active := h.m.draftActive(); !active || top.workspace != tc.workspace {
				t.Fatalf("tapping top-bar + did not open draft for %v: %+v active=%v", tc.workspace, top, active)
			}
			// Return to the root before the next subtest.
			h.openWorkspacesPage()
		})
	}
}
