package ui

import (
	"testing"
)

// TestSlashPanelAnimates protects the desktop slash panel's enter motion:
// the panel comes in scaled and slid from its trigger before it rests.
func TestSlashPanelAnimates(t *testing.T) {
	h := newComposerHarness()
	tt := h.tester(t)
	if err := tt.Click("Message the agent…"); err != nil {
		t.Fatalf("focus the composer: %v", err)
	}
	tt.Type("/")
	tt.Frame()
	start, ok := tt.Find("Type to search commands, skills, or agents")
	if !ok {
		t.Fatalf("the slash panel's hint row is missing: %q", tt.Texts())
	}
	overlaySettle(tt)
	rest, ok := tt.Find("Type to search commands, skills, or agents")
	if !ok {
		t.Fatal("the slash panel disappeared")
	}
	if start.W >= rest.W {
		t.Fatalf("the slash panel did not scale in: start %v rest %v", start, rest)
	}
}
