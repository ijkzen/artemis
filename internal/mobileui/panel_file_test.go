package mobileui

import (
	"encoding/json"
	"fmt"
	"image/color"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// mobileFileToolsSync builds an idle session turn carrying Read, Write, and
// Edit tool calls so all three filename chips render on one row each.
func mobileFileToolsSync() string {
	return `{
	  "session": {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	    "title":"Wire test","status":"idle","depth":0,"created":5,"updated":9},
	  "watermark": 100,
	  "messages": [
	    {"id":"` + wireUserMsg + `","role":"user","text":"touch files","status":"complete","created":5},
	    {"id":"` + wireReplyMsg + `","role":"assistant","text":"done","status":"complete","created":6,
	     "toolCalls":[
	       {"toolCallID":"call_0192f3a0-7b1c-7d2e-8f3a-123456789abc","tool":"read","title":"Read tracked.txt",
	        "input":{"path":"src/tracked.txt"},"status":"success","content":[{"type":"text","text":"snippet"}],"durationMs":5},
	       {"toolCallID":"call_0192f3a1-7b1c-7d2e-8f3a-123456789abc","tool":"write","title":"Write new.txt",
	        "input":{"path":"src/new.txt","content":"abc"},"status":"success","content":[{"type":"text","text":"ok"}],"durationMs":5},
	       {"toolCallID":"call_0192f3a2-7b1c-7d2e-8f3a-123456789abc","tool":"edit","title":"Edit edit.go",
	        "input":{"path":"src/edit.go","oldString":"a","newString":"b"},"status":"success","content":[{"type":"text","text":"ok"}],"durationMs":5}
	     ]}
	  ],
	  "inbox": [],
	  "questions": [],
	  "todos": [],
	  "compactions": []
	}`
}

// Tapping a tool filename chip on mobile (Read / Write / Edit) must open a
// touch-sized file preview tab in the context panel backed by the workspace
// file API's full text, dedupe by workspace path, and clean its state on close
// while remaining restorable from the tab set.
func TestMobileTranscriptFileChipOpensFullFilePanelTab(t *testing.T) {
	fake := newWireServer()
	fake.setSync(wireSession, mobileFileToolsSync())
	fake.setSummaries(wireSummaries())

	fullText := "package demo\n" + strings.Repeat("// mobile filler line\n", 60) + "MOBILE_FULL_TAIL_SENTINEL\n"
	fullRaw, err := json.Marshal(map[string]any{"path": "src/tracked.txt", "size": len(fullText), "text": fullText})
	if err != nil {
		t.Fatalf("marshal full file: %v", err)
	}
	fullBody := string(fullRaw)
	var mu sync.Mutex
	pathCalls := map[string]int{}
	fake.setRouteFunc("GET", "/api/v1/workspaces/"+wireWorkspace+"/files/content",
		func(w http.ResponseWriter, r *http.Request) {
			rel := r.URL.Query().Get("path")
			mu.Lock()
			pathCalls[rel]++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if rel != "src/tracked.txt" {
				_, _ = w.Write([]byte(`{"path":"other","size":5,"text":"other"}`))
				return
			}
			_, _ = w.Write([]byte(fullBody))
		})

	h := newMobileHarnessWithFake(t, fake, MobileConfig{})
	m := h.m
	tt := h.tt
	for i := 0; i < 3; i++ {
		tt.Frame()
	}
	for k, p := range m.open {
		if strings.HasPrefix(k, "history:") || strings.HasPrefix(k, "workgroup:") {
			*p = true
		}
	}
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		_, ok := tt.AccessByRole(ui.RoleButton, "Open src/tracked.txt")
		return ok
	}, "the Read filename chip to mount on mobile")

	for _, label := range []string{"Open src/tracked.txt", "Open src/new.txt", "Open src/edit.go"} {
		chip, ok := tt.AccessByRole(ui.RoleButton, label)
		if !ok {
			t.Fatalf("missing mobile file chip %q: %+v", label, tt.AccessAll())
		}
		if chip.Bounds.H+0.5 < 44 {
			t.Fatalf("chip %q height %.1f below 44-DIP touch floor", label, chip.Bounds.H)
		}
	}

	chip, _ := tt.AccessByRole(ui.RoleButton, "Open src/tracked.txt")
	tt.ClickAt(chip.Bounds.X+chip.Bounds.W/2, chip.Bounds.Y+chip.Bounds.H/2)
	auditSettle(tt, auditMotionPrefs)
	mobileCodeLoaded := func(tt *ui.Tester) bool {
		m.mu.Lock()
		tb := m.panelWFiles[mobileWorkspaceFileKey(wireWorkspace, "src/tracked.txt")]
		loaded := tb != nil && tb.loaded && tb.text == fullText && tb.edState != nil && tb.edState.Buffer.String() == fullText
		m.mu.Unlock()
		if !loaded {
			return false
		}
		ed, ok := tt.AccessByRole(ui.RoleTextField, "src/tracked.txt")
		return ok && ed.Bounds.W > 50 && ed.Bounds.H > 50
	}
	awaitMobile(t, tt, mobileCodeLoaded, "the mobile panel to mount the code editor and load the whole workspace file")

	tabKind := clientui.WorkspaceFileTabKind("src/tracked.txt")
	m.mu.Lock()
	if !m.panelOpen || m.panelTab != tabKind || !hasPanelTab(m.panelTabs, tabKind) {
		t.Fatalf("mobile panel open=%v tab=%q tabs=%v, want active %q", m.panelOpen, m.panelTab, m.panelTabs, tabKind)
	}
	stateKey := mobileWorkspaceFileKey(wireWorkspace, "src/tracked.txt")
	tab := m.panelWFiles[stateKey]
	if tab == nil || !tab.loaded || tab.text != fullText {
		t.Fatalf("mobile file tab state = %+v, want loaded full text", tab)
	}
	m.mu.Unlock()
	if countMobilePanelTabs(m.panelTabs, tabKind) != 1 {
		t.Fatalf("duplicate tabs after first click: %v", m.panelTabs)
	}
	mu.Lock()
	if pathCalls["src/tracked.txt"] != 1 || pathCalls["/repo/src/tracked.txt"] != 0 {
		t.Fatalf("unexpected workspace content request paths: %v", pathCalls)
	}
	mu.Unlock()
	for k, p := range m.open {
		if strings.HasPrefix(k, "tool:") && *p {
			t.Errorf("tapping the filename unfolded tool disclosure %q", k)
		}
	}

	refresh, ok := tt.Access("Refresh file")
	if !ok || refresh.Bounds.W+0.5 < 44 || refresh.Bounds.H+0.5 < 44 {
		t.Fatalf("refresh control must meet the 44-DIP touch target: ok=%v bounds=%+v", ok, refresh.Bounds)
	}

	// Reopening by absolute path dedupes to the same tab without refetching.
	m.openWorkspaceFilePreview("/repo/src/tracked.txt")
	auditSettle(tt, auditMotionPrefs)
	if countMobilePanelTabs(m.panelTabs, tabKind) != 1 {
		t.Fatalf("absolute-path reopen added a duplicate tab: %v", m.panelTabs)
	}
	mu.Lock()
	if pathCalls["src/tracked.txt"] != 1 {
		t.Fatalf("dedup reopen refetched the file: %v", pathCalls)
	}
	mu.Unlock()

	// Close drops cached state and records recent-closed; reopening from the
	// remembered tab kind rebuilds and reloads it.
	idx := -1
	for i, k := range m.panelTabs {
		if k == tabKind {
			idx = i
			break
		}
	}
	m.closeMobilePanelTab(idx)
	auditSettle(tt, auditMotionPrefs)
	m.mu.Lock()
	_, stillCached := m.panelWFiles[stateKey]
	m.mu.Unlock()
	if stillCached || hasPanelTab(m.panelTabs, tabKind) {
		t.Fatalf("close left tab or cached state: tabs=%v cached=%v", m.panelTabs, stillCached)
	}

	m.openMobilePanelTab(tabKind)
	auditSettle(tt, auditMotionPrefs)
	awaitMobile(t, tt, mobileCodeLoaded, "reopening the mobile file tab to rebuild its state")
	mu.Lock()
	if pathCalls["src/tracked.txt"] != 2 {
		t.Fatalf("reopen after close should refetch once: %v", pathCalls)
	}
	mu.Unlock()
}

func countMobilePanelTabs(tabs []string, kind string) int {
	n := 0
	for _, k := range tabs {
		if k == kind {
			n++
		}
	}
	return n
}

// A finger drag over the mobile code preview must pan the code scroll view
// following the finger, never drag the bottom sheet card around, and scroll
// back down on a reverse finger drag.
func TestMobileFilePreviewFingerPanScrollsCodeNotSheet(t *testing.T) {
	fake := newWireServer()
	fake.setSync(wireSession, wireSessionSync())
	fake.setSummaries(wireSummaries())

	var sb strings.Builder
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&sb, "func uniqueLine%03d(ctx context.Context) string { return fmt.Sprint(%d, \"payload\") }\n", i, i*37)
	}
	full := sb.String()
	bodyRaw, err := json.Marshal(map[string]any{"path": "src/long.go", "size": len(full), "text": full})
	if err != nil {
		t.Fatal(err)
	}
	fake.setRoute("GET", "/api/v1/workspaces/"+wireWorkspace+"/files/content", 200, string(bodyRaw))
	h := newMobileHarnessWithFake(t, fake, MobileConfig{})
	m := h.m
	tt := h.tt
	m.openWorkspaceFilePreview("src/long.go")
	auditSettle(tt, auditMotionPrefs)
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		ed, ok := tt.AccessByRole(ui.RoleTextField, "src/long.go")
		return ok && ed.Bounds.H > 100
	}, "mobile file editor to mount inside the panel sheet")
	auditSettle(tt, auditMotionPrefs)

	dlgBefore, ok := mobileDialogRect(tt)
	if !ok {
		t.Fatalf("panel dialog missing")
	}
	ed, _ := tt.AccessByRole(ui.RoleTextField, "src/long.go")
	beforeImg := tt.Image()

	// Drag finger up 220 DIPs in 22 x 10-DIP steps of 16ms, then hold and lift.
	startX := ed.Bounds.X + ed.Bounds.W*0.55
	startY := ed.Bounds.Y + ed.Bounds.H*0.7
	tt.FingerDown(startX, startY)
	tt.Frame()
	maxSheetShift := float32(0)
	for i := 1; i <= 22; i++ {
		y := startY - float32(i)*10
		tt.FingerMove(startX, y)
		tt.Advance(16 * time.Millisecond)
		tt.Frame()
		if d, ok := mobileDialogRect(tt); ok {
			if s := absFloat32(d.Y - dlgBefore.Y); s > maxSheetShift {
				maxSheetShift = s
			}
		}
	}
	tt.Advance(150 * time.Millisecond)
	tt.Frame()
	tt.FingerUp(startX, startY-220)
	tt.Advance(500 * time.Millisecond)
	tt.Frame()
	afterUpImg := tt.Image()

	x0, x1 := int(ed.Bounds.X+40), int(ed.Bounds.X+ed.Bounds.W-40)
	boxY0, boxY1 := int(ed.Bounds.Y+16), int(ed.Bounds.Y+ed.Bounds.H-16)
	upShift := bestVerticalShift(beforeImg, afterUpImg, x0, x1, boxY0, boxY1, 280)
	t.Logf("up drag -220 DIP: maxSheetShift=%.1f DIP, code content dy=%d px", maxSheetShift, upShift)

	if maxSheetShift > 2 {
		t.Fatalf("finger pan dragged the sheet card by %.1f DIP instead of scrolling code", maxSheetShift)
	}
	// Content must track finger travel (after the ~8 DIP touchSlop deadzone).
	if upShift > -170 || upShift < -240 {
		t.Fatalf("code content did not track finger travel: dy=%d px, want between -240 and -170", upShift)
	}

	// Reverse drag down 220 DIPs brings the original view back.
	downX := startX
	downY := startY - 160
	tt.FingerDown(downX, downY)
	tt.Frame()
	for i := 1; i <= 22; i++ {
		tt.FingerMove(downX, downY+float32(i)*10)
		tt.Advance(16 * time.Millisecond)
		tt.Frame()
		if d, ok := mobileDialogRect(tt); ok {
			if s := absFloat32(d.Y - dlgBefore.Y); s > maxSheetShift {
				maxSheetShift = s
			}
		}
	}
	tt.Advance(150 * time.Millisecond)
	tt.Frame()
	tt.FingerUp(downX, downY+220)
	tt.Advance(500 * time.Millisecond)
	tt.Frame()
	afterDownImg := tt.Image()
	backShift := bestVerticalShift(beforeImg, afterDownImg, x0, x1, boxY0, boxY1, 200)
	t.Logf("down drag +220 DIP: maxSheetShift=%.1f DIP, return offset vs initial=%d px", maxSheetShift, backShift)
	if maxSheetShift > 2 {
		t.Fatalf("reverse pan dragged the sheet card by %.1f DIP", maxSheetShift)
	}
	if absPanelInt(backShift) > 20 {
		t.Fatalf("reverse finger drag did not return to top: residual offset=%d px", backShift)
	}
}

func mobileDialogRect(tt *ui.Tester) (ui.Rect, bool) {
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleDialog {
			return info.Bounds, true
		}
	}
	return ui.Rect{}, false
}

func absPanelInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func absFloat32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

// bestVerticalShift matches a fixed 100-DIP-tall template from the vertical
// center of before against positions in after (y+dy) for dy in [-maxShift,
// maxShift]. The template and N are identical for every candidate. Negative
// dy means content moved up on screen.
func bestVerticalShift(a, b interface{ At(x, y int) color.Color }, x0, x1, boxY0, boxY1, maxShift int) int {
	mid := (boxY0 + boxY1) / 2
	yStart, yEnd := mid-50, mid+50
	bestDy, bestMAD := 0, 1e18
	for dy := -maxShift; dy <= maxShift; dy += 2 {
		var sum float64
		n := 0
		for y := yStart; y < yEnd; y += 2 {
			ay := y + dy
			for x := x0; x < x1; x += 5 {
				r1, g1, b1, _ := a.At(x, y).RGBA()
				r2, g2, b2, _ := b.At(x, ay).RGBA()
				sum += absDiff255(r1, r2) + absDiff255(g1, g2) + absDiff255(b1, b2)
				n++
			}
		}
		if n > 0 && sum/float64(n) < bestMAD {
			bestMAD = sum / float64(n)
			bestDy = dy
		}
	}
	return bestDy
}

func absDiff255(x, y uint32) float64 {
	d := int64(x>>8) - int64(y>>8)
	if d < 0 {
		d = -d
	}
	return float64(d)
}

// On the phone bottom sheet the file preview header and code body sit 8 DIP
// from each screen edge (sheet outer 8 + preview inner 0), aligned with the
// tab strip's left edge, instead of the old 24-DIP double gutter.
func TestMobileFilePreviewMarginsAreEightDIP(t *testing.T) {
	fake := newWireServer()
	fake.setSync(wireSession, wireSessionSync())
	fake.setSummaries(wireSummaries())
	fake.setRoute("GET", "/api/v1/workspaces/"+wireWorkspace+"/files/content", 200,
		`{"path":"src/a.go","size":120,"text":"package demo\nfunc a() int { return 1 }\n"}`)
	h := newMobileHarnessWithFake(t, fake, MobileConfig{})
	tt := h.tt
	h.m.openWorkspaceFilePreview("src/a.go")
	auditSettle(tt, auditMotionPrefs)
	awaitMobile(t, tt, func(tt *ui.Tester) bool {
		ed, ok := tt.AccessByRole(ui.RoleTextField, "src/a.go")
		return ok && ed.Bounds.W > 100
	}, "file code editor mounted on phone sheet")
	auditSettle(tt, auditMotionPrefs)

	ed, _ := tt.AccessByRole(ui.RoleTextField, "src/a.go")
	left := float64(ed.Bounds.X)
	right := 390 - float64(ed.Bounds.X+ed.Bounds.W)
	t.Logf("code editor margins: left=%.2f DIP, right=%.2f DIP, width=%.2f DIP", left, right, ed.Bounds.W)
	if absFloat32(float32(left-8)) > 1.5 || absFloat32(float32(right-8)) > 1.5 {
		t.Fatalf("code body margins = left %.2f, right %.2f, want 8 DIP each", left, right)
	}
	// Tab strip's overview button shares the 8-DIP left gutter.
	ov, ok := tt.AccessByRole(ui.RoleButton, "Search tabs")
	if !ok || absFloat32(ov.Bounds.X-8) > 1.5 {
		t.Fatalf("tab strip left edge = %+v, want 8 DIP", ov.Bounds.X)
	}
}
