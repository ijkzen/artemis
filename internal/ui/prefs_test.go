package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

// The desktop's own presentation preferences: the appearance radio
// re-themes the shell, and the choice is durable in the prefs file.

func TestAppearanceRadioRethemesAndPersists(t *testing.T) {
	h := newDesktopHarness(t)
	d := h.d

	// The system preference is the start.
	d.mu.Lock()
	appearance := d.prefs.Appearance
	d.mu.Unlock()
	if appearance != appearanceSystem {
		t.Fatalf("the fresh desktop starts with %q, want system", appearance)
	}

	// The General page's radio writes the choice through and saves it.
	tt := ui.NewTester(func(c *ui.Context) { d.settingsView(c) }, 760, 560)
	tt.Frame()
	if err := tt.Click("Light"); err != nil {
		t.Fatalf("the Light radio is not clickable: %v", err)
	}
	d.mu.Lock()
	appearance = d.prefs.Appearance
	d.mu.Unlock()
	if appearance != appearanceLight {
		t.Fatalf("the radio chose %q, want light", appearance)
	}
	prefs := loadPrefs(d.prefsPath)
	if prefs.Appearance != appearanceLight {
		t.Errorf("the saved preference is %q, want light", prefs.Appearance)
	}

	// Restore the system choice for the cleanup's other frames.
	d.setAppearance(appearanceSystem)
}

// The notifications switch records whether a session that needs the user
// posts a notification.
func TestNotificationsSwitchPersists(t *testing.T) {
	h := newDesktopHarness(t)
	d := h.d
	d.mu.Lock()
	enabled := d.prefs.Notifications
	d.mu.Unlock()
	if !enabled {
		t.Fatalf("the fresh desktop starts with notifications off")
	}
	d.setNotifications(false)
	prefs := loadPrefs(d.prefsPath)
	if prefs.Notifications {
		t.Errorf("the saved preference says on, want off")
	}
	d.setNotifications(true)
	prefs = loadPrefs(d.prefsPath)
	if !prefs.Notifications {
		t.Errorf("the saved preference says off, want on")
	}
}
