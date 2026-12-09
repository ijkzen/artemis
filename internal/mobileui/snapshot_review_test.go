package mobileui

import (
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"
)

// TestSnapshotReview renders phone and tablet shells for the DESIGN.md review.
// It writes only when ARTEMIS_UI_SNAPSHOT names an existing output directory.
func TestSnapshotReview(t *testing.T) {
	dir := os.Getenv("ARTEMIS_UI_SNAPSHOT")
	if dir == "" {
		t.Skip("set ARTEMIS_UI_SNAPSHOT to write review images")
	}
	h := newMobileHarness(t)
	h.openWorkspacesPage()
	if err := h.tt.Click("Workspace repo"); err != nil {
		t.Fatalf("open the session list: %v", err)
	}
	write := func(name string) {
		img := h.tt.Image()
		if img == nil {
			t.Fatalf("%s: the tester rendered no image", name)
		}
		file, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := png.Encode(file, img); err != nil {
			_ = file.Close()
			t.Fatalf("%s: %v", name, err)
		}
		if err := file.Close(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for _, width := range []int{320, 768, 1280} {
		for _, dark := range []bool{false, true} {
			h.tt.SetSize(width, 844)
			h.tt.SetDark(dark)
			h.tt.Frame()
			name := fmt.Sprintf("mobile-%d-%s.png", width, map[bool]string{false: "light", true: "dark"}[dark])
			write(name)
		}
	}

	h.tt.SetSize(320, 844)
	h.tt.SetDark(false)
	h.tt.Frame()
	if err := h.tt.Click("Session actions for Wire test"); err != nil {
		t.Fatalf("open the shared row actions: %v", err)
	}
	h.tt.Frame()
	write("mobile-session-actions-light.png")

	h.m.clearMenu()
	h.tt.SetPreferences(ui.Preferences{TextScale: 2, ReduceMotion: true})
	h.tt.Frame()
	write("mobile-320-text-200.png")

	// The draft page: New session opens a local conversation whose row only
	// appears after the first message.
	h.tt.SetPreferences(ui.Preferences{})
	h.m.openDraft(wireWorkspace)
	for _, width := range []int{320, 768} {
		for _, dark := range []bool{false, true} {
			h.tt.SetSize(width, 844)
			h.tt.SetDark(dark)
			h.tt.Frame()
			write(fmt.Sprintf("mobile-draft-%d-%s.png", width, map[bool]string{false: "light", true: "dark"}[dark]))
		}
	}
}
