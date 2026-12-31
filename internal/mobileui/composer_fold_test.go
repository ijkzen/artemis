package mobileui

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui/audit"
)

const (
	foldCollapseLabel = "Collapse composer"
	foldExpandLabel   = "Expand composer"
	foldEditorLabel   = "Message the agent…"
)

func foldSettle(tt *ui.Tester) {
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	tt.Advance(100 * time.Millisecond)
	tt.Frame()
}

func foldToggleBounds(t *testing.T, tt *ui.Tester, label string) ui.Rect {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleDisclosure, label)
	if !ok {
		t.Fatalf("fold toggle %q missing from accessibility tree", label)
	}
	if info.Bounds.W < 44 || info.Bounds.H < 44 {
		t.Fatalf("fold toggle hit box = %.1f×%.1f, want at least 44×44", info.Bounds.W, info.Bounds.H)
	}
	return info.Bounds
}

func foldEditorBounds(tt *ui.Tester) (ui.Rect, bool) {
	info, ok := tt.AccessByRole(ui.RoleTextField, foldEditorLabel)
	if !ok {
		return ui.Rect{}, false
	}
	return info.Bounds, true
}

func todoCapsuleX(t *testing.T, tt *ui.Tester) float32 {
	t.Helper()
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleButton && strings.HasPrefix(info.Name, "Todos:") {
			return info.Bounds.X
		}
	}
	t.Fatalf("todo capsule missing from accessibility tree")
	return 0
}

// foldArcPoint is a curved quadratic Bezier trajectory (not a straight
// line): endpoints are exact, and its midpoint bows upward off the chord.
func TestFoldArcPointIsCurvedWithExactEndpoints(t *testing.T) {
	x0, y0, x1, y1 := float32(60), float32(700), float32(330), float32(610)
	sx, sy := foldArcPoint(x0, y0, x1, y1, 0)
	ex, ey := foldArcPoint(x0, y0, x1, y1, 1)
	if sx != x0 || sy != y0 || ex != x1 || ey != y1 {
		t.Fatalf("arc endpoints = (%v,%v)..(%v,%v), want exact (%v,%v)..(%v,%v)", sx, sy, ex, ey, x0, y0, x1, y1)
	}
	mx, my := foldArcPoint(x0, y0, x1, y1, 0.5)
	chordMY := (y0 + y1) / 2
	if my >= chordMY-5 || my >= min(y0, y1)-15 {
		t.Errorf("arc midpoint (%.2f,%.2f) should arc above chord (%.2f) and above both endpoints (min y %.2f)", mx, my, chordMY, min(y0, y1))
	}
	// A straight line would satisfy collinearity at every t; assert t=0.25
	// sits off the chord line as well.
	qx, qy := foldArcPoint(x0, y0, x1, y1, 0.25)
	lineYAtQx := y0 + (y1-y0)*((qx-x0)/(x1-x0))
	if math.Abs(float64(qy-lineYAtQx)) < 3 {
		t.Errorf("arc point (%.2f,%.2f) lies on straight chord (lineY %.2f)", qx, qy, lineYAtQx)
	}
}

// The session composer collapses from a bottom-left toolbar button, flies
// its circle icon along a curved Bezier arc to the collapsed expand circle,
// and flies back along the reverse arc on expand. Editor fold timing,
// focus/IME release, draft retention and capsule row layout stay intact.
func TestMobileSessionComposerFoldsAndUnfoldsWithArcFlight(t *testing.T) {
	h := newMobileHarnessSync(t, wireTodoSessionSync(), "")
	tt := h.tt
	foldSettle(tt)

	editor0, ok := foldEditorBounds(tt)
	if !ok {
		t.Fatalf("composer editor missing before fold")
	}
	left0 := foldToggleBounds(t, tt, foldCollapseLabel)
	if _, ok := tt.AccessByRole(ui.RoleDisclosure, foldExpandLabel); ok {
		t.Errorf("expanded composer should not show the collapsed expand button")
	}
	// Bottom-left placement: left-aligned with the editor, below the editor's
	// input box (in the toolbar row, never intruding into the text area), and
	// not riding the top-right border.
	requireNearFold(t, "collapse button left edge aligned with editor", left0.X, editor0.X)
	if left0.Y < editor0.Y+editor0.H {
		t.Errorf("collapse button top %.1f intrudes into editor bottom %.1f", left0.Y, editor0.Y+editor0.H)
	}
	// Capsule row flush with the well's left edge (well padding left 12),
	// and only the column's 8 DIP gap separating capsule bottom from well top
	// (well top = editor0.Y - paddingTop 12 - hairline 0.5).
	capsuleX0 := todoCapsuleX(t, tt)
	requireNearFold(t, "todo capsule left-aligned with well", capsuleX0, editor0.X-12)
	capsuleBottom := float32(0)
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleButton && strings.HasPrefix(info.Name, "Todos:") {
			capsuleBottom = info.Bounds.Y + info.Bounds.H
		}
	}
	requireNearFold(t, "visible gap between capsule row and card top",
		(editor0.Y-12.5)-capsuleBottom, 8)

	h.m.composer.setPlainText("keep my draft")
	h.m.composer.focus()
	tt.Frame()
	if !tt.Focused(foldEditorLabel) {
		t.Fatalf("editor did not take focus before fold")
	}
	if active, _ := tt.TextInputActive(); !active {
		t.Fatalf("editor IME text input not active before fold")
	}

	if err := tt.Click(foldCollapseLabel); err != nil {
		t.Fatalf("click collapse: %v", err)
	}
	tt.Frame()
	if h.m.composer.composerExpanded {
		t.Fatalf("composerExpanded still true after collapse click")
	}
	if tt.Focused(foldEditorLabel) {
		t.Errorf("editor still holds focus after collapse click; soft keyboard would stay up")
	}
	if active, _ := tt.TextInputActive(); active {
		t.Errorf("IME text input still active after collapse; soft keyboard would not hide")
	}
	if _, ok := foldEditorBounds(tt); !ok {
		t.Fatalf("editor unmounted before the collapse animation ran; want gradual fold")
	}

	// Mid-flight: the real left button's circle face has yielded and the one
	// flying circle paints on screen at the tracked Bezier position.
	var flySeen [][2]float32
	circleFill := rgbaAt(tt.Image(), int(left0.X+left0.W/2), int(left0.Y+12))
	for step := 0; step < 5; step++ {
		tt.Advance(25 * time.Millisecond)
		tt.Frame()
		fc := h.m.composer.foldFlyCenter
		flySeen = append(flySeen, fc)
		got := rgbaAt(tt.Image(), int(fc[0]), int(fc[1])-10)
		if got != circleFill {
			t.Errorf("step %d flying circle interior at (%.1f,%.1f) = %v, want circle fill %v", step, fc[0], fc[1], got, circleFill)
		}
	}
	// The flying center moves substantially and its consecutive deltas vary
	// along a curve rather than jumping between fixed endpoints.
	moved := math.Hypot(float64(flySeen[4][0]-flySeen[0][0]), float64(flySeen[4][1]-flySeen[0][1]))
	if moved < 40 {
		t.Errorf("flying center moved only %.1f DIP over 125ms of collapse", moved)
	}

	foldSettle(tt)
	if _, ok := foldEditorBounds(tt); ok {
		t.Fatalf("editor still visible after collapse settled")
	}
	expandBtn := foldToggleBounds(t, tt, foldExpandLabel)
	maxCapsuleRight := float32(0)
	capsuleRowY := float32(-1)
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleButton && strings.HasPrefix(info.Name, "Todos:") {
			maxCapsuleRight = max(maxCapsuleRight, info.Bounds.X+info.Bounds.W)
			capsuleRowY = info.Bounds.Y + info.Bounds.H/2
		}
	}
	requireNearFold(t, "collapsed expand button vertically on capsule row",
		expandBtn.Y+expandBtn.H/2, capsuleRowY)
	if gap := expandBtn.X - maxCapsuleRight; gap < 8 {
		t.Errorf("collapsed expand button left edge only %.1f right of capsule, want >= 8 horizontal gap", gap)
	}
	if expandBtn.Y < 0 || expandBtn.Y+expandBtn.H > 844 {
		t.Errorf("collapsed expand touch box leaves window: %+v", expandBtn)
	}

	// Standalone small circle frame at rest: interior above glyph filled,
	// background 4 DIP above its radius-14 cap.
	ex := int(expandBtn.X + expandBtn.W/2)
	ey := int(expandBtn.Y + expandBtn.H/2)
	bgAbove := rgbaAt(tt.Image(), ex, ey-18)
	if got := rgbaAt(tt.Image(), ex, ey-10); got == bgAbove {
		t.Errorf("collapsed circle interior %v matches background above cap %v", got, bgAbove)
	}

	for _, iss := range audit.Audit(tt.AccessAll(), audit.Options{Fixture: "composer-collapsed", MinHitSide: 44}) {
		if iss.Rule == audit.RuleOverlap ||
			(iss.Rule == audit.RuleHitRegion && strings.Contains(iss.Target, foldExpandLabel)) {
			t.Errorf("collapsed composer audit %s: %s @ %+v", iss.Rule, iss.Detail, iss.Bounds)
		}
	}

	// Surviving capsule still works while folded; draft survives.
	clickMobileLabelled(t, tt, "Todos: ")
	tt.Frame()
	overlaySettle(tt)
	if !tt.HasText("Write the changelog") {
		t.Fatalf("todo capsule sheet did not open while composer folded")
	}
	tt.ClickAt(5, 5)
	tt.Frame()
	overlaySettle(tt)
	if got := h.m.composer.prompt(); got != "keep my draft" {
		t.Fatalf("draft text changed while folded: %q", got)
	}

	// Expand: flies back to bottom-left and restores original geometry.
	if err := tt.Click(foldExpandLabel); err != nil {
		t.Fatalf("click expand: %v", err)
	}
	tt.Frame()
	if !h.m.composer.composerExpanded {
		t.Fatalf("composerExpanded still false after expand click")
	}
	tt.Advance(80 * time.Millisecond)
	tt.Frame()
	expandFly := h.m.composer.foldFlyCenter
	if math.Hypot(float64(expandFly[0]-left0.X-left0.W/2), float64(expandFly[1]-left0.Y-left0.H/2)) < 10 {
		t.Errorf("mid-expand flying center (%.1f,%.1f) already at settled bottom-left", expandFly[0], expandFly[1])
	}
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	editor1, ok := foldEditorBounds(tt)
	if !ok {
		t.Fatalf("editor missing after unfold settled")
	}
	requireNearFold(t, "editor restored to original y after unfold", editor1.Y, editor0.Y)
	left1 := foldToggleBounds(t, tt, foldCollapseLabel)
	requireNearFold(t, "bottom-left button restored to original x after unfold", left1.X, left0.X)
	requireNearFold(t, "bottom-left button restored to original y after unfold", left1.Y, left0.Y)
	if got := h.m.composer.prompt(); got != "keep my draft" {
		t.Fatalf("draft text lost after unfold: %q", got)
	}
}

// Without any status capsule above it, a folded composer still leaves its
// expand button fully onscreen and tappable; the draft page has no fold
// button at all; reduce motion folds without intermediate flight frames.
func TestMobileComposerFoldWithoutCapsulesAndDraftPageExemption(t *testing.T) {
	h := newMobileHarness(t)
	tt := h.tt
	foldSettle(tt)
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleButton && strings.HasPrefix(info.Name, "Todos:") {
			t.Fatalf("fixture expected no todo capsule, got %q", info.Name)
		}
	}
	left := foldToggleBounds(t, tt, foldCollapseLabel)
	editor, _ := foldEditorBounds(tt)
	requireNearFold(t, "bottom-left button left-aligned with editor", left.X, editor.X)

	if err := tt.Click(foldCollapseLabel); err != nil {
		t.Fatalf("click collapse without capsules: %v", err)
	}
	foldSettle(tt)
	if _, ok := foldEditorBounds(tt); ok {
		t.Fatalf("editor still visible after fold without capsules")
	}
	b := foldToggleBounds(t, tt, foldExpandLabel)
	if b.Y < 0 || b.Y+b.H > 844 {
		t.Fatalf("collapsed toggle touch box leaves the 844-high window: %+v", b)
	}
	if err := tt.Click(foldExpandLabel); err != nil {
		t.Fatalf("collapsed toggle not clickable without capsules: %v", err)
	}
	foldSettle(tt)
	if _, ok := foldEditorBounds(tt); !ok {
		t.Fatalf("editor did not return after expanding without capsules")
	}

	// Reduce motion: toggling collapses and expands immediately (no flight).
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	if err := tt.Click(foldCollapseLabel); err != nil {
		t.Fatalf("click collapse with reduce motion: %v", err)
	}
	tt.Frame()
	if _, ok := foldEditorBounds(tt); ok {
		t.Errorf("reduce-motion collapse still shows editor after a frame; want immediate fold")
	}
	foldToggleBounds(t, tt, foldExpandLabel)

	h.m.openDraft(wireWorkspace)
	tt.SetPreferences(ui.Preferences{})
	foldSettle(tt)
	if _, ok := tt.AccessByRole(ui.RoleDisclosure, foldCollapseLabel); ok {
		t.Errorf("draft page unexpectedly shows the fold toggle")
	}
	if _, ok := foldEditorBounds(tt); !ok {
		t.Errorf("draft page editor missing")
	}
}

func requireNearFold(t *testing.T, name string, got, want float32) {
	t.Helper()
	if math.Abs(float64(got-want)) > 1 {
		t.Errorf("%s = %.2f, want %.2f (±1)", name, got, want)
	}
}
