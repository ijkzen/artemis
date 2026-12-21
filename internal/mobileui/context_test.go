package mobileui

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

// wireUsageSessionSync is the fixture session's sync read with the finished
// reply carrying a normalized usage report: 40k input tokens and 2k output
// tokens against the catalog's 100k context window.
func wireUsageSessionSync() string {
	sync := wireSessionSync()
	reply := `{"id":"` + wireReplyMsg + `","role":"assistant","text":"done: fixed","status":"complete","created":6,` +
		`"usage":{"inputTokens":40000,"outputTokens":2000,"reasoningTokens":500,` +
		`"cacheReadTokens":1000,"cacheWriteTokens":0,"providerID":"openai","modelID":"gpt-test"}}`
	return strings.Replace(sync,
		`{"id":"`+wireReplyMsg+`","role":"assistant","text":"done: fixed","status":"complete","created":6}`,
		reply, 1)
}

// TestMobileContextMeterShowsAndOpens protects the context meter's parity
// with the desktop composer: the ring chip names the used share once a
// turn has reported usage, and it opens the card with the last turn's
// breakdown.
func TestMobileContextMeterShowsAndOpens(t *testing.T) {
	h := newMobileHarnessSync(t, wireUsageSessionSync(), "")
	loadMobileModels(t, h)

	awaitApproval(t, h, func(tt *ui.Tester) bool {
		_, ok := findButtonByPrefix(t, tt, "Context")
		return ok
	}, "the meter chip to name the used share")
	info, ok := findButtonByPrefix(t, h.tt, "Context")
	if !ok {
		t.Fatalf("the meter chip vanished: %q", h.tt.Texts())
	}
	label := info.Name
	if !strings.Contains(label, "%") {
		t.Errorf("the meter chip lost its percent: %q", label)
	}
	if err := h.tt.Click(label); err != nil {
		t.Fatalf("open the context sheet: %v", err)
	}
	awaitApproval(t, h, func(tt *ui.Tester) bool {
		return tt.HasText("Input") && tt.HasText("Output")
	}, "the context card to show the breakdown")
	// The card rides the shared bottom sheet, not a centered dialog: it
	// settles at the window's bottom edge, so the breakdown rows sit low.
	overlaySettle(h.tt)
	input, ok := h.tt.AccessByRole(ui.RoleText, "Input")
	if !ok {
		t.Fatalf("the breakdown lost its Input row: %q", h.tt.Texts())
	}
	if bottom := input.Bounds.Y + input.Bounds.H; bottom < 600 {
		t.Errorf("the context sheet's Input row bottom = %.1f, want it near the 844-DIP window's bottom", bottom)
	}
}
