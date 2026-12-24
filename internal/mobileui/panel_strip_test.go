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
// visual band, active-only close, and the close -> recent -> reopen loop
// through the tab overview popover.
func TestMobilePanelStripTouchSpecAndOverviewHistory(t *testing.T) {
	h := newMobileHarness(t)
	tt := h.tt
	h.m.openMobilePanelTab(mobilePanelTabFiles)
	h.m.openMobilePanelTab(mobilePanelTabReview)
	auditSettle(tt, auditMotionPrefs)
	for i := 0; i < 3; i++ {
		tt.Frame()
	}

	ov, ok := tt.Access("Search tabs")
	if !ok {
		t.Fatalf("overview trigger missing on phone sheet: %q", tt.Texts())
	}
	tog, ok := tt.Access("Close panel")
	if !ok {
		t.Fatalf("close panel button missing")
	}
	files, ok := tt.AccessByRole(ui.RoleButton, "Files")
	if !ok {
		t.Fatalf("Files tab button missing: %q", tt.Texts())
	}
	review, ok := tt.AccessByRole(ui.RoleButton, "Review")
	if !ok {
		t.Fatalf("Review tab button missing")
	}

	// Strip inner width is sheet width 390 - 32 sheet horizontal padding = 358.
	innerLeft := ov.Bounds.X
	innerRight := tog.Bounds.X + tog.Bounds.W + 8 // toggle is last with pr-2 8
	stripW := innerRight - innerLeft
	if !panelNearF(stripW, 358, 1) {
		t.Errorf("strip inner width = %v, want ~358 (390 - 32)", stripW)
	}
	// Unpinned 2-tab share: viewport = 358 - 44 (touch left slot) - 56
	// (right group 4+44+8); itemCount=3 -> 2 gaps of 4 (8 total) and 44 add.
	viewportW := stripW - 44 - 56
	wantTabW := (viewportW - 44 - 8) / 2
	for name, b := range map[string]ui.Rect{"files": files.Bounds, "review": review.Bounds, "overview": ov.Bounds, "toggle": tog.Bounds} {
		if b.H+0.5 < 44 {
			t.Errorf("%s height = %v, want >=44 touch box", name, b.H)
		}
	}
	if !panelNearF(ov.Bounds.W, 44, 0.5) || !panelNearF(tog.Bounds.W, 44, 0.5) {
		t.Errorf("overview/toggle outer widths = %v/%v, want 44", ov.Bounds.W, tog.Bounds.W)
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
	h.m.openMobilePanelTab(mobilePanelTabFiles)
	h.m.openMobilePanelTab(mobilePanelTabReview)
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
	review, ok := tt.AccessByRole(ui.RoleButton, "Review")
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
