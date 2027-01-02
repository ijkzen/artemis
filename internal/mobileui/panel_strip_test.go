package mobileui

import (
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/audit"
)

func panelNearF(got, want, tol float32) bool {
	d := got - want
	if d < 0 {
		d = -d
	}
	return d <= tol
}

func hasPanelTab(tabs []string, kind string) bool {
	return slices.Contains(tabs, kind)
}

// TestMobilePanelStripTouchSpecAndOverviewHistory verifies the phone sheet
// runs the shared desktop-spec strip in its touch adaptation: 44 outer
// slots/buttons with desktop width math, selected pill fill inside a 28
// visual band, no trailing panel-close toggle (the modal sheet closes by
// drag, outside tap, or back), active-only close, and the close -> recent ->
// reopen loop through the tab overview popover.
func TestMobilePanelStripTouchSpecAndOverviewHistory(t *testing.T) {
	h := newMobileHarness(t)
	tt := h.tt
	// Seed a two-tab set (Review + Files, no launcher) so the two-tab width
	// math below is independent of the workspace's default launcher tab.
	h.m.openMobilePanelTab(mobilePanelTabFiles)
	h.m.mu.Lock()
	h.m.panelTabs = []string{mobilePanelTabFiles}
	h.m.storePanelTabsLocked()
	h.m.mu.Unlock()
	h.m.openMobilePanelTab(mobilePanelTabReview)
	auditSettle(tt, auditMotionPrefs)
	for i := 0; i < 3; i++ {
		tt.Frame()
	}

	ov, ok := tt.Access("Search tabs")
	if !ok {
		t.Fatalf("overview trigger missing on phone sheet: %q", tt.Texts())
	}
	if tog, exists := tt.Access("Close panel"); exists {
		t.Fatalf("phone sheet still shows the close panel toggle: %+v", tog.Bounds)
	}
	files, ok := tt.AccessByRole(ui.RoleTab, "Files")
	if !ok {
		t.Fatalf("Files tab button missing: %q", tt.Texts())
	}
	review, ok := tt.AccessByRole(ui.RoleTab, "Review")
	if !ok {
		t.Fatalf("Review tab button missing")
	}
	add, ok := tt.Access("New tab")
	if !ok {
		t.Fatalf("inline add button missing on phone sheet")
	}

	// With no right group rendered, the inline "+" follows the last tab by
	// one 4-DIP gap and the strip spans overview left through the "+" box.
	lastTabRight := files.Bounds.X + files.Bounds.W
	if review.Bounds.X > files.Bounds.X {
		lastTabRight = review.Bounds.X + review.Bounds.W
	}
	if !panelNearF(add.Bounds.X-lastTabRight, 4, 0.5) {
		t.Errorf("gap after last tab before inline add = %v, want 4 (add should be inline)",
			add.Bounds.X-lastTabRight)
	}
	innerLeft := ov.Bounds.X
	innerRight := add.Bounds.X + add.Bounds.W
	stripW := innerRight - innerLeft
	if !panelNearF(stripW, 374, 1) {
		t.Errorf("strip inner width = %v, want ~374 (390 - 16)", stripW)
	}
	// Unpinned 2-tab share without a right group: viewport = 374 - 44
	// (touch left slot); itemCount=3 -> 2 gaps of 4 (8 total) and 44 add.
	viewportW := stripW - 44
	wantTabW := (viewportW - 44 - 8) / 2
	for name, b := range map[string]ui.Rect{"files": files.Bounds, "review": review.Bounds, "overview": ov.Bounds, "add": add.Bounds} {
		if b.H+0.5 < 44 {
			t.Errorf("%s height = %v, want >=44 touch box", name, b.H)
		}
	}
	if !panelNearF(ov.Bounds.W, 44, 0.5) || !panelNearF(add.Bounds.W, 44, 0.5) {
		t.Errorf("overview/add outer widths = %v/%v, want 44", ov.Bounds.W, add.Bounds.W)
	}
	if !panelNearF(files.Bounds.W, wantTabW, 0.6) || !panelNearF(review.Bounds.W, wantTabW, 0.6) {
		t.Errorf("tab outer widths = %v/%v, want %v (156-cap equal flex share)", files.Bounds.W, review.Bounds.W, wantTabW)
	}

	// Active pill paints a fill inside its 28 band (outerY+10) that differs
	// from the transparent 44 outer box just above it (outerY+3); inactive
	// tab's corresponding spot stays page background.
	s1 := tt.Image()
	yActiveFill := int(review.Bounds.Y + 10)
	yAbovePill := int(review.Bounds.Y + 3)
	activeFill := s1.At(int(review.Bounds.X)+12, yActiveFill)
	aboveFill := s1.At(int(review.Bounds.X)+12, yAbovePill)
	inactiveFill := s1.At(int(files.Bounds.X)+12, int(files.Bounds.Y+10))
	ar, ag, ab, _ := activeFill.RGBA()
	br, bg, bb, _ := aboveFill.RGBA()
	ir, ig, ib, _ := inactiveFill.RGBA()
	if ar == br && ag == bg && ab == bb {
		t.Errorf("active pill fill (%v) equals outer transparent spot (%v); 28 pill not painted", activeFill, aboveFill)
	}
	if br != ir || bg != ig || bb != ib {
		t.Errorf("inactive pill spot (%v) differs from outer transparent page spot (%v)", inactiveFill, aboveFill)
	}

	// Active-only close on touch: Review active has Close Review, Files not.
	if !tt.HasText("Close Review") || tt.HasText("Close Files") {
		t.Fatalf("close visibility wrong: Review close=%v Files close=%v",
			tt.HasText("Close Review"), tt.HasText("Close Files"))
	}
	closeR, ok := tt.Find("Close Review")
	if !ok {
		t.Fatalf("active close rect missing")
	}
	tt.ClickAt(closeR.X+closeR.W/2, closeR.Y+closeR.H/2)
	auditSettle(tt, auditMotionPrefs)
	h.m.mu.Lock()
	activeAfterClose := h.m.panelTab
	tabsAfterClose := append([]string(nil), h.m.panelTabs...)
	h.m.mu.Unlock()
	if activeAfterClose != mobilePanelTabFiles || hasPanelTab(tabsAfterClose, mobilePanelTabReview) {
		t.Fatalf("after strip close: active=%q tabs=%v, want Files active and Review gone", activeAfterClose, tabsAfterClose)
	}

	// Overview shows the closed Review in Recently closed and closes through
	// its row click into reopen + activation.
	if err := tt.Click("Search tabs"); err != nil {
		t.Fatalf("open overview: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Open tabs") || !tt.HasText("Recently closed tabs") {
		t.Fatalf("overview headings missing: %q", tt.Texts())
	}

	// Audit the popover's own controls by their labels (popup search input
	// plus the open tab rows), excluding background Files-pane controls
	// painted underneath the non-modal overlay. Row buttons and input are
	// checked for 44 hit side, overlap, duplicates and accessible names.
	popupTop := ov.Bounds.Y + ov.Bounds.H
	panelLeft := ov.Bounds.X
	popupRows := make([]ui.AccessInfo, 0)
	for _, info := range tt.AccessAll() {
		if info.Bounds.Y < popupTop || info.Bounds.X < panelLeft || info.Bounds.X >= panelLeft+288 || info.Bounds.W <= 0 {
			continue
		}
		if info.Name == "Search tabs..." || (info.Role == ui.RoleButton && (info.Name == "Files" || info.Name == "Review")) {
			popupRows = append(popupRows, info)
		}
	}
	issues := audit.Audit(popupRows, audit.Options{
		Fixture:    "panel-overview-controls",
		MinHitSide: 44,
	})
	for _, iss := range issues {
		t.Errorf("overview controls audit %s: %s @ %+v", iss.Rule, iss.Detail, iss.Bounds)
	}

	inInfo, inOK := tt.Access("Search tabs...")
	if !inOK {
		t.Fatalf("overview search input missing")
	}
	var recentRow ui.Rect
	foundRecent := false
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleButton && info.Name == "Review" &&
			info.Bounds.Y >= inInfo.Bounds.Y+inInfo.Bounds.H &&
			info.Bounds.X >= panelLeft && info.Bounds.X < panelLeft+288 && info.Bounds.W > 0 {
			recentRow = info.Bounds
			foundRecent = true
			break
		}
	}
	if !foundRecent {
		t.Fatalf("recent Review row not found in mobile overview")
	}
	tt.ClickAt(recentRow.X+30, recentRow.Y+recentRow.H/2)
	tt.Frame()
	tt.Frame()
	h.m.mu.Lock()
	reopenedActive := h.m.panelTab
	remRecent := len(h.m.panelRecentClosedTabs[h.m.panelWorkspaceKey])
	h.m.mu.Unlock()
	if reopenedActive != mobilePanelTabReview || remRecent != 0 || h.m.panelOverviewOpen {
		t.Errorf("reopen from overview: active=%q remRecent=%d open=%v",
			reopenedActive, remRecent, h.m.panelOverviewOpen)
	}
}

// TestTabletPanelStripFloorsAndPinsPlus proves the tablet right panel runs
// the same floor/overflow/pin math with touch boxes: at a narrow 240 panel,
// tabs floor at 60 outer width and "+" pins into the 44-box right group.
func TestTabletPanelStripFloorsAndPinsPlus(t *testing.T) {
	h := newMobileHarness(t)
	tt := h.tt
	tt.SetSize(1100, 844)
	h.m.mu.Lock()
	h.m.panelOpen = true
	h.m.panelWidth = 240
	h.m.mu.Unlock()
	h.m.openMobilePanelTab(mobilePanelTabReview)
	h.m.mu.Lock()
	h.m.panelTabs = []string{mobilePanelTabReview, mobilePanelTabFiles}
	h.m.panelTab = mobilePanelTabReview
	h.m.storePanelTabsLocked()
	h.m.mu.Unlock()
	auditSettle(tt, auditMotionPrefs)
	for i := 0; i < 3; i++ {
		tt.Frame()
	}

	ov, ok := tt.Access("Search tabs")
	if !ok {
		t.Fatalf("tablet overview trigger missing")
	}
	tog, ok := tt.Access("Close panel")
	if !ok {
		t.Fatalf("tablet close panel button missing")
	}
	innerLeft := ov.Bounds.X
	innerRight := tog.Bounds.X + tog.Bounds.W + 8
	innerW := innerRight - innerLeft
	if innerW > 260 {
		t.Fatalf("tablet panel inner width = %v, want narrow (~239) for floor test", innerW)
	}
	h.m.mu.Lock()
	pinned := h.m.panelPlusPinned
	h.m.mu.Unlock()
	if !pinned {
		t.Errorf("narrow tablet strip with 2 tabs did not pin + (inner width %v)", innerW)
	}

	// The horizontal viewport auto-keeps the active tab (Review) fully
	// visible, so Review's AccessInfo width is unclipped and must equal the
	// 60 floor; equal tab widths follow from shared paneTabLayout.
	review, ok := tt.AccessByRole(ui.RoleTab, "Review")
	if !ok {
		t.Fatalf("tablet Review tab missing")
	}
	if !panelNearF(review.Bounds.W, 60, 0.5) {
		t.Errorf("floored active Review outer width = %v, want 60", review.Bounds.W)
	}
	add, ok := tt.Access("New tab")
	if !ok {
		t.Fatalf("pinned + missing")
	}
	if !panelNearF(add.Bounds.W, 44, 0.5) || !panelNearF(tog.Bounds.X-(add.Bounds.X+add.Bounds.W), 4, 0.6) {
		t.Errorf("pinned + / toggle geometry wrong: add=%+v toggle=%+v, want 44 box with gap 4",
			add.Bounds, tog.Bounds)
	}
}

// launcherRowRect locates one of the launcher body's tool buttons by its
// label below the launcher's "Open" heading (distinguishing it from the
// strip's same-named tab buttons).
func launcherRowRect(tt *ui.Tester, label string) (ui.Rect, bool) {
	open, ok := tt.Find("Open")
	if !ok {
		return ui.Rect{}, false
	}
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleButton && info.Name == label &&
			info.Bounds.Y >= open.Y+open.H && info.Bounds.W > 0 {
			return info.Bounds, true
		}
	}
	return ui.Rect{}, false
}

// TestMobileSessionHeaderPanelToggleOpensLauncher protects the header's
// right-sidebar icon contract: a fresh workspace defaults to the single
// launcher ("new tab") tab (not pre-opened Review and Files tabs), clicking
// the header icon opens the phone sheet on that launcher offering Files and
// Review entries, and clicking it again toggles the panel closed rather than
// re-opening a review tab.
func TestMobileSessionHeaderPanelToggleOpensLauncher(t *testing.T) {
	t.Parallel()
	h := newMobileHarness(t)
	tt := h.tt
	tt.Frame()

	h.m.mu.Lock()
	defaultTabs := append([]string(nil), h.m.panelTabs...)
	defaultActive := h.m.panelTab
	h.m.mu.Unlock()
	if len(defaultTabs) != 1 || defaultTabs[0] != mobilePanelTabLauncher || defaultActive != mobilePanelTabLauncher {
		t.Fatalf("fresh workspace default tabs = %v active = %q, want only launcher", defaultTabs, defaultActive)
	}

	if err := tt.Click("Toggle side pane"); err != nil {
		t.Fatalf("click header panel toggle: %v", err)
	}
	auditSettle(tt, auditMotionPrefs)
	for i := 0; i < 4; i++ {
		overlaySettle(tt)
	}
	var reviewRow ui.Rect
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		h.m.mu.Lock()
		onLauncher := h.m.panelOpen && h.m.panelTab == mobilePanelTabLauncher
		h.m.mu.Unlock()
		if !onLauncher {
			return false
		}
		_, okF := launcherRowRect(tt, "Files")
		var okR bool
		reviewRow, okR = launcherRowRect(tt, "Review")
		return okF && okR
	}, "the header toggle to open the phone sheet on the launcher with Files and Review")
	if _, ok := tt.Access("Close panel"); ok {
		t.Fatalf("phone sheet renders the top-right close icon")
	}

	// Only the launcher tab is open in the strip before picking an entry.
	if _, ok := tt.AccessByRole(ui.RoleTab, "Review"); ok {
		t.Fatalf("Review tab was pre-opened alongside the default launcher")
	}

	// Tapping the launcher's Review button opens the Review tab.
	tt.ClickAt(reviewRow.X+reviewRow.W/2, reviewRow.Y+reviewRow.H/2)
	overlaySettle(tt)
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		return h.m.panelOpen && h.m.panelTab == mobilePanelTabReview
	}, "the launcher Review entry to activate the Review tab")

	// The header toggle is a toggle: closing then reopening returns to the
	// launcher tab, not to Review.
	h.m.togglePanelLauncher()
	h.m.mu.Lock()
	openAfterClose := h.m.panelOpen
	h.m.mu.Unlock()
	if openAfterClose {
		t.Fatalf("second toggle did not close the panel")
	}
	h.m.togglePanelLauncher()
	h.m.mu.Lock()
	reopenedOnLauncher := h.m.panelOpen && h.m.panelTab == mobilePanelTabLauncher
	h.m.mu.Unlock()
	if !reopenedOnLauncher {
		t.Fatalf("reopening did not land on the launcher tab")
	}
}

// TestMobileCloseLastPanelTabHidesPanel verifies closing the last tab on
// either mobile placement (phone sheet or tablet right pane) closes the
// panel without creating a launcher tab, stays empty across workspace
// switches, and reopens onto a fresh launcher from the header toggle.
func TestMobileCloseLastPanelTabHidesPanel(t *testing.T) {
	t.Parallel()
	h := newMobileHarness(t)
	h.m.openMobilePanelTab(mobilePanelTabReview)
	h.m.mu.Lock()
	launcherIdx := -1
	for i, kind := range h.m.panelTabs {
		if kind == mobilePanelTabLauncher {
			launcherIdx = i
			break
		}
	}
	h.m.mu.Unlock()
	if launcherIdx >= 0 {
		h.m.closeMobilePanelTab(launcherIdx)
	}
	h.m.mu.Lock()
	onlyReview := len(h.m.panelTabs) == 1 && h.m.panelTabs[0] == mobilePanelTabReview
	h.m.mu.Unlock()
	if !onlyReview {
		t.Fatalf("setup did not isolate review tab: %v", h.m.panelTabs)
	}

	h.m.closeMobilePanelTab(0)
	h.m.mu.Lock()
	open := h.m.panelOpen
	tabs := append([]string(nil), h.m.panelTabs...)
	active := h.m.panelTab
	h.m.mu.Unlock()
	if open || len(tabs) != 0 || active != "" {
		t.Fatalf("after last tab close: open=%v tabs=%v active=%q, want closed empty panel", open, tabs, active)
	}

	h.m.mu.Lock()
	currentWS := h.m.panelWorkspaceKey
	h.m.panelWorkspaceKey = "other-workspace"
	h.m.panelTabs = []string{mobilePanelTabFiles}
	h.m.panelTab = mobilePanelTabFiles
	h.m.mu.Unlock()
	h.m.syncMobilePanelWorkspace()
	h.m.mu.Lock()
	tabsAfterSwitch := append([]string(nil), h.m.panelTabs...)
	savedOther := append([]string(nil), h.m.panelTabsByWS["other-workspace"]...)
	h.m.mu.Unlock()
	if len(tabsAfterSwitch) != 0 {
		t.Fatalf("returning to %q resurrected launcher tabs: %v", currentWS, tabsAfterSwitch)
	}
	if len(savedOther) != 1 || savedOther[0] != mobilePanelTabFiles {
		t.Fatalf("other workspace tab set not stored: %v", savedOther)
	}

	h.m.togglePanelLauncher()
	h.m.mu.Lock()
	reopened := h.m.panelOpen && h.m.panelTab == mobilePanelTabLauncher
	h.m.mu.Unlock()
	if !reopened {
		t.Fatalf("header toggle after last-tab close did not reopen on launcher")
	}
}
