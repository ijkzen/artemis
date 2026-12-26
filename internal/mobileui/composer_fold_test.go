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

// The session composer's floating direction button rides the well's
// top-right corner, folds the whole card over 200ms (not instantaneously),
// drops editor focus on collapse, leaves only the left-aligned capsules
// and the toggle, and unfolds back to the exact original editor geometry
// with the draft intact.
func TestMobileSessionComposerFoldsAndUnfoldsWithAnimation(t *testing.T) {
	h := newMobileHarnessSync(t, wireTodoSessionSync(), "")
	tt := h.tt
	foldSettle(tt)

	editor0, ok := foldEditorBounds(tt)
	if !ok {
		t.Fatalf("composer editor missing before fold")
	}
	toggle0 := foldToggleBounds(t, tt, foldCollapseLabel)
	// Toggle's 44-high touch box is centered on the well's top border, and
	// the foldable well pads 24 above the editor.
	requireNearFold(t, "toggle center rides well top edge",
		toggle0.Y+toggle0.H/2, editor0.Y-24)
	// Capsule row is flush with the well's left edge (well padding left 12).
	capsuleX0 := todoCapsuleX(t, tt)
	requireNearFold(t, "todo capsule left-aligned with well", capsuleX0, editor0.X-12)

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

	// Mid-animation at 50ms into a 200ms transition: the panel has not
	// been unmounted instantaneously and the toggle is clickable state 2.
	foldToggleBounds(t, tt, foldExpandLabel)
	if _, ok := foldEditorBounds(tt); !ok {
		t.Fatalf("editor unmounted before the collapse animation ran; want gradual height fold")
	}

	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	if _, ok := foldEditorBounds(tt); ok {
		t.Fatalf("editor still visible after collapse settled")
	}
	toggle1 := foldToggleBounds(t, tt, foldExpandLabel)
	// Folded with capsules present, the toggle sits on the SAME row as the
	// capsules, vertically centered with them and to their right with at
	// least 8 DIP of horizontal clearance (reserved by PaddingRight(64)).
	maxCapsuleRight := float32(0)
	capsuleRowY := float32(-1)
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleButton && strings.HasPrefix(info.Name, "Todos:") {
			maxCapsuleRight = max(maxCapsuleRight, info.Bounds.X+info.Bounds.W)
			capsuleRowY = info.Bounds.Y + info.Bounds.H/2
		}
	}
	requireNearFold(t, "collapsed toggle vertically on capsule row",
		toggle1.Y+toggle1.H/2, capsuleRowY)
	if gap := toggle1.X - maxCapsuleRight; gap < 8 {
		t.Errorf("collapsed toggle left edge only %.1f right of capsule, want >= 8 horizontal gap", gap)
	}
	if toggle1.Y < 0 || toggle1.Y+toggle1.H > 844 {
		t.Errorf("collapsed toggle touch box leaves window: %+v", toggle1)
	}

	// Collapsed-state toggle clears the 44x44 minimum and overlaps nothing.
	for _, iss := range audit.Audit([]ui.AccessInfo{{
		Role: ui.RoleDisclosure, Name: foldExpandLabel, Bounds: toggle1,
	}}, audit.Options{Fixture: "composer-collapsed", MinHitSide: 44}) {
		t.Errorf("collapsed composer audit %s: %s @ %+v", iss.Rule, iss.Detail, iss.Bounds)
	}
	for _, iss := range audit.Audit(tt.AccessAll(), audit.Options{Fixture: "composer-collapsed", MinHitSide: 44}) {
		if iss.Rule == audit.RuleOverlap ||
			(iss.Rule == audit.RuleHitRegion && strings.Contains(iss.Target, foldExpandLabel)) {
			t.Errorf("collapsed composer audit %s: %s @ %+v", iss.Rule, iss.Detail, iss.Bounds)
		}
	}

	// The surviving capsule still opens its todo sheet while folded.
	clickMobileLabelled(t, tt, "Todos: ")
	tt.Frame()
	overlaySettle(tt)
	if !tt.HasText("Write the changelog") {
		t.Fatalf("todo capsule sheet did not open while composer folded")
	}
	tt.ClickAt(5, 5)
	tt.Frame()
	overlaySettle(tt)
	if tt.HasText("Write the changelog") {
		t.Fatalf("todo capsule sheet did not close on outside tap")
	}

	if got := h.m.composer.prompt(); got != "keep my draft" {
		t.Fatalf("draft text changed while folded: %q", got)
	}

	// Unfold: animates back and restores the editor's original position.
	if err := tt.Click(foldExpandLabel); err != nil {
		t.Fatalf("click expand: %v", err)
	}
	tt.Frame()
	if !h.m.composer.composerExpanded {
		t.Fatalf("composerExpanded still false after expand click")
	}
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	editor1, ok := foldEditorBounds(tt)
	if !ok {
		t.Fatalf("editor missing after unfold settled")
	}
	requireNearFold(t, "editor restored to original y after unfold", editor1.Y, editor0.Y)
	toggle2 := foldToggleBounds(t, tt, foldCollapseLabel)
	requireNearFold(t, "toggle restored to original center after unfold",
		toggle2.Y+toggle2.H/2, toggle0.Y+toggle0.H/2)
	if got := h.m.composer.prompt(); got != "keep my draft" {
		t.Fatalf("draft text lost after unfold: %q", got)
	}
}

// Without any status capsule above it, a folded composer still leaves its
// expand button fully onscreen and tappable; the draft page has no fold
// button at all.
func TestMobileComposerFoldWithoutCapsulesAndDraftPageExemption(t *testing.T) {
	h := newMobileHarness(t)
	tt := h.tt
	foldSettle(tt)
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleButton && strings.HasPrefix(info.Name, "Todos:") {
			t.Fatalf("fixture expected no todo capsule, got %q", info.Name)
		}
	}
	foldToggleBounds(t, tt, foldCollapseLabel)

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

	h.m.openDraft(wireWorkspace)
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
