package ui

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// twoFinishedTurnsSync is an idle two-turn session so the query map rail can
// appear and every turn draws its full-width "Worked for" header.
func twoFinishedTurnsSync() string {
	return `{
	  "session": {"id":"` + wireSession + `","workspaceID":"` + wireWorkspace + `","directory":"/repo",
	    "title":"Two turns","status":"idle","agentID":"build","model":"openai/gpt-test","depth":0,"created":5,"updated":9},
	  "watermark": 100,
	  "messages": [
	    {"id":"m_u1","role":"user","text":"first question","status":"complete","created":5},
	    {"id":"m_a1","role":"assistant","text":"first answer","status":"complete","created":6},
	    {"id":"m_u2","role":"user","text":"second question","status":"complete","created":7},
	    {"id":"m_a2","role":"assistant","text":"second answer","status":"complete","created":8}
	  ],
	  "inbox": [],
	  "questions": [],
	  "todos": [],
	  "compactions": []
	}`
}

func settleColumnLayout(h *desktopHarness) {
	// 12 frames × 100ms advance 1.2s of test clock (covering the 150ms inset
	// and sidebar/pane transitions) while rendering only 12 frames under race.
	for range 12 {
		h.tt.Advance(100 * time.Millisecond)
		h.tt.Frame()
	}
}

// messageColumnRects returns the laid-out boxes of the turns' full-width
// work-history trigger buttons, one per visible finished turn.
func messageColumnRects(tt *ui.Tester) []ui.Rect {
	var out []ui.Rect
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleButton && strings.HasPrefix(info.Name, "Worked for") && info.Bounds.W > 0 {
			out = append(out, info.Bounds)
		}
	}
	return out
}

// composerWellBox returns the composer input surface's outer border box from
// the editor's laid-out accessible bounds: the well wraps the editor in 12 DIP
// padding plus a 0.5 DIP hairline on each side.
func composerWellBox(t *testing.T, tt *ui.Tester) ui.Rect {
	t.Helper()
	ed, ok := tt.AccessByRole(ui.RoleTextField, "Message the agent…")
	if !ok || ed.Bounds.W <= 0 {
		t.Fatalf("composer editor not visible: %+v ok=%v", ed.Bounds, ok)
	}
	const inset = 12.5
	return ui.Rect{X: ed.Bounds.X - inset, Y: ed.Bounds.Y - inset, W: ed.Bounds.W + 2*inset, H: ed.Bounds.H + 2*inset}
}

// assertConversationColumn measures the rendered frame and asserts ZCode's
// column geometry contract (.v4-conversation-inset + max-w-6xl, guarded by its
// E2E hasNormalColumnLayout): message column and composer card both span
// min(W - 2*inset, 1152) with inset 16 (48 when the rail shows at W>=800), and
// share the exact left edge and center inside the session pane.
func assertConversationColumn(t *testing.T, h *desktopHarness, label string, winW int, paneLeft float32) (W float32, inset float32) {
	t.Helper()
	W = h.d.contentWidth
	expectedInset := clientui.TranscriptInset
	if W >= clientui.TranscriptWideMin {
		expectedInset = clientui.TranscriptRailInset
	}
	if h.d.transcript.inset != expectedInset {
		t.Errorf("%s: transcript inset = %.1f, want %.1f (W=%.1f)", label, h.d.transcript.inset, expectedInset, W)
	}
	wantW := min(W-2*expectedInset, clientui.TranscriptMaxWidth)
	wantLeft := paneLeft + (W-wantW)/2

	cols := messageColumnRects(h.tt)
	if len(cols) == 0 {
		t.Fatalf("%s: no message column triggers rendered", label)
	}
	for i, r := range cols {
		if math.Abs(float64(r.W-wantW)) > 1 {
			t.Errorf("%s: message column %d width = %.1f, want %.1f (W=%.1f inset=%.0f)", label, i, r.W, wantW, W, expectedInset)
		}
		if math.Abs(float64(r.X-wantLeft)) > 1 {
			t.Errorf("%s: message column %d left = %.1f, want %.1f", label, i, r.X, wantLeft)
		}
	}

	well := composerWellBox(t, h.tt)
	if math.Abs(float64(well.W-wantW)) > 1 {
		t.Errorf("%s: composer card width = %.2f, want %.1f (W=%.1f inset=%.0f)", label, well.W, wantW, W, expectedInset)
	}
	if math.Abs(float64(well.X-wantLeft)) > 1 {
		t.Errorf("%s: composer card left = %.2f, want %.1f", label, well.X, wantLeft)
	}
	return W, expectedInset
}

// TestComposerSharesConversationColumnAcrossWidths guards the desktop session
// geometry contract against regressions where composer and transcript drift
// to different widths: the two must stay equal and centered across wide,
// capped, shrinking-with-rail, rail-breakpoint, and narrow widths, and keep
// sharing that width as the session pane narrows via window resize, side pane
// opening, or sidebar toggle.
func TestComposerSharesConversationColumnAcrossWidths(t *testing.T) {
	// No t.Parallel: NewDesktop writes package-level defaults concurrently.
	cases := []struct {
		name string
		winW int
	}{
		{"very wide window, capped at 1152", 2200},
		{"boundary W == 1152 + 2*48", 1512}, // W = 1512 - 264 = 1248
		{"shrinks under cap with rail inset 48", 1400},
		{"medium window with rail inset 48", 1200},
		{"exact rail breakpoint W == 800", 1064},
		{"below rail breakpoint W == 799 inset 16", 1063},
		{"narrow window inset 16", 760}, // W = 496
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newDesktopHarnessAt(t, twoFinishedTurnsSync(), tc.winW, 900)
			settleColumnLayout(h)
			paneLeft := float32(sidebarWidth)
			assertConversationColumn(t, h, tc.name, tc.winW, paneLeft)

			// Shrinking the window further keeps both columns locked together.
			narrower := tc.winW - 220
			if narrower > 400 {
				h.tt.SetSize(narrower, 900)
				settleColumnLayout(h)
				assertConversationColumn(t, h, tc.name+" resized narrower", narrower, paneLeft)
			}
		})
	}
}

// TestComposerColumnTracksPaneAndSidebarChanges guards alignment while the
// session pane's width changes without a window resize: opening the right
// side pane narrows the session pane (rail may drop out when it crosses 800),
// and collapsing the sidebar widens it.
func TestComposerColumnTracksPaneAndSidebarChanges(t *testing.T) {
	h := newDesktopHarnessAt(t, twoFinishedTurnsSync(), 1500, 900)
	settleColumnLayout(h)
	paneLeft := float32(sidebarWidth)
	assertConversationColumn(t, h, "initial with sidebar and no side pane", 1500, paneLeft)

	h.d.togglePane()
	settleColumnLayout(h)
	WAfterPane, _ := assertConversationColumn(t, h, "side pane open", 1500, paneLeft)
	if WAfterPane >= 1500-paneLeft-100 {
		t.Fatalf("side pane did not narrow the session pane: W=%.1f", WAfterPane)
	}

	h.d.toggleSidebar()
	settleColumnLayout(h)
	assertConversationColumn(t, h, "sidebar closed with side pane open", 1500, 0)
}
