package mobileui

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// TestMobileComposerSteerSendsNow protects the explicit Steer the desktop's
// reverse delivery carries (CMP-02): while a turn runs and the draft holds
// text, the steer action sends it with the steer delivery, promoting it
// past the queued items; the primary still queues.
func TestMobileComposerSteerSendsNow(t *testing.T) {
	h := newMobileHarness(t)
	awaitApproval(t, h, func(tt *ui.Tester) bool { return tt.HasText("Stop") },
		"the running session's composer")
	if err := h.tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	h.tt.Frame()
	h.tt.Type("steer this in")
	h.tt.Frame()
	steer, ok := findButtonByPrefix(t, h.tt, "Steer")
	if !ok {
		t.Fatalf("the steer action is missing: %q", h.tt.Texts())
	}
	if err := h.tt.Click(steer.Name); err != nil {
		t.Fatalf("tap Steer: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for h.fake.postHits("/prompt") < 1 {
		h.tt.Frame()
		if time.Now().After(deadline) {
			t.Fatalf("never saw the steer reach the server: %d posts", h.fake.postHits("/prompt"))
		}
		time.Sleep(5 * time.Millisecond)
	}
	body := h.fake.lastPost("/prompt")
	if !strings.Contains(body, `"delivery":"steer"`) {
		t.Errorf("the steer lost its delivery: %s", body)
	}
	if !strings.Contains(body, "steer this in") {
		t.Errorf("the steer lost its text: %s", body)
	}
}
