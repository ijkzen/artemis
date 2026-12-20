package ui

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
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

	// The General page's theme select writes the choice through and saves
	// it: open the select, then pick Light from its menu.
	tt := ui.NewTester(func(c *ui.Context) { d.settingsView(c) }, 760, 560)
	tt.Frame()
	if err := tt.Click("System"); err != nil {
		t.Fatalf("the theme select is not clickable: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Light"); err != nil {
		t.Fatalf("the Light option is not clickable: %v", err)
	}
	d.mu.Lock()
	appearance = d.prefs.Appearance
	d.mu.Unlock()
	if appearance != appearanceLight {
		t.Fatalf("the radio chose %q, want light", appearance)
	}
	// The preference file's write runs off the calling thread; wait for it.
	deadline := time.Now().Add(5 * time.Second)
	for {
		prefs := loadPrefs(d.prefsPath)
		if prefs.Appearance == appearanceLight {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the saved preference is %q, want light", prefs.Appearance)
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Restore the system choice for the cleanup's other frames, and wait for
	// its off-thread write: a write still running while the harness's TempDir
	// is removed fails the cleanup with a not-empty directory.
	d.setAppearance(appearanceSystem)
	deadline = time.Now().Add(5 * time.Second)
	for loadPrefs(d.prefsPath).Appearance != appearanceSystem {
		if time.Now().After(deadline) {
			t.Fatalf("the restored preference never landed as %q", appearanceSystem)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Removing a server runs off the click's thread: the entry, its token, and
// the attach all go, and the shell moves off the removed server.
func TestRemoveServerDropsTheEntryAndTheToken(t *testing.T) {
	h := newDesktopHarness(t)
	d := h.d
	// A registry entry with its token, assembled directly: the removal's
	// blocking work is what the test exercises, not the attach.
	pin := "sha256:02030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f2021"
	serverID := pin
	if err := d.registry.Put(clientcore.ServerEntry{
		ID: serverID, Name: "Box", Endpoint: "https://artemis.invalid:7443",
		Pin: serverID, Link: clientcore.LinkDirect,
	}); err != nil {
		t.Fatalf("registry.Put: %v", err)
	}
	if err := h.secrets.Put(serverID, "dev_token_1"); err != nil {
		t.Fatalf("secrets.Put: %v", err)
	}
	d.selectServer(serverID)

	// The removal's blocking work — the attach's stop, the registry file,
	// the secret store — runs off the calling thread.
	d.RemoveServer(serverID)
	deadline := time.Now().Add(5 * time.Second)
	for {
		d.mu.Lock()
		entries := len(d.registry.Servers())
		active := d.activeServerID
		d.mu.Unlock()
		_, hasToken := h.secrets.Get(serverID)
		if entries == 0 && active != serverID && !hasToken {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the removal never finished: entries %d, active %q, token %v", entries, active, hasToken)
		}
		time.Sleep(5 * time.Millisecond)
	}
	// The removal's save-state write runs off the main thread too: the file
	// stops naming the removed server once it lands.
	deadline = time.Now().Add(5 * time.Second)
	for {
		state := readSaveState(t, d.cfg.SaveStatePath)
		if !strings.Contains(state, serverID) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the save state still names the removed server: %s", state)
		}
		time.Sleep(5 * time.Millisecond)
	}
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
	// The file's write runs off the calling thread; wait for each choice to
	// land.
	waitFor := func(want bool, what string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			prefs := loadPrefs(d.prefsPath)
			if prefs.Notifications == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("the saved preference never says %v (%s)", want, what)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	d.setNotifications(false)
	waitFor(false, "after the switch went off")
	d.setNotifications(true)
	waitFor(true, "after the switch went back on")
}

// The terminal panel's saved height loads only inside its band: a stray or
// hand-edited value falls back to the reference's 30%.
func TestTerminalPercentLoadsWithinItsBand(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/prefs.json"
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("write the preferences: %v", err)
		}
	}
	write(`{"appearance":"system","notifications":true,"terminalPercent":42}`)
	if got := loadPrefs(path).TerminalPercent; got != 42 {
		t.Errorf("the saved terminal height = %v, want 42", got)
	}
	for _, body := range []string{
		`{"terminalPercent":5}`,
		`{"terminalPercent":95}`,
		`{}`,
	} {
		write(body)
		if got := loadPrefs(path).TerminalPercent; got != terminalPercentDefault {
			t.Errorf("%s: the terminal height = %v, want the default", body, got)
		}
	}
}

// The side pane's saved width loads only inside its band: a stray or
// hand-edited value falls back to the reference's 45%.
func TestPanePercentLoadsWithinItsBand(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/prefs.json"
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("write the preferences: %v", err)
		}
	}
	write(`{"appearance":"dark","panePercent":60}`)
	if got := loadPrefs(path).PanePercent; got != 60 {
		t.Errorf("the saved pane width = %v, want 60", got)
	}
	for _, body := range []string{
		`{"panePercent":5}`,
		`{"panePercent":95}`,
		`{}`,
	} {
		write(body)
		if got := loadPrefs(path).PanePercent; got != panePercentDefault {
			t.Errorf("%s: the pane width = %v, want the default", body, got)
		}
	}
}
