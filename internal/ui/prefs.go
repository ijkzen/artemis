package ui

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
)

// The desktop's own presentation preferences: the appearance the window
// themes with, and whether a session that needs the user posts a
// notification. They live in one small file under the desktop's data
// directory, next to the registry — never in a server's state.

// Appearance names are the saved appearance choices.
const (
	appearanceSystem = "system"
	appearanceLight  = "light"
	appearanceDark   = "dark"
)

// prefsFile is the desktop's preference file name.
const prefsFile = "prefs.json"

// desktopPrefs are the saved presentation preferences.
type desktopPrefs struct {
	// Appearance is system, light, or dark.
	Appearance string `json:"appearance"`
	// Notifications reports whether attention intents post notifications.
	Notifications bool `json:"notifications"`
	// AutoCheckUpdates controls background update checks and downloads.
	AutoCheckUpdates bool `json:"autoCheckUpdates"`
	// TerminalPercent is the terminal panel's height, a percentage of the
	// content column, as the user last dragged it.
	TerminalPercent float32 `json:"terminalPercent,omitempty"`
	// PanePercent is the side pane's width, a percentage of the body, as
	// the user last dragged it. The pane's open state and tabs are not
	// saved: they are in-memory state per workspace, as the reference
	// keeps them.
	PanePercent float32 `json:"panePercent,omitempty"`
	// EditorID is the opaque identity this desktop's queue edit locks carry.
	// It survives restarts, so a lock the app took mid-edit is still its own
	// when it comes back.
	EditorID string `json:"editorID,omitempty"`
}

// defaultPrefs are the preferences a fresh desktop starts with.
func defaultPrefs() desktopPrefs {
	return desktopPrefs{
		Appearance:       appearanceSystem,
		Notifications:    true,
		AutoCheckUpdates: true,
		TerminalPercent:  terminalPercentDefault,
		PanePercent:      panePercentDefault,
	}
}

// prefsPath is the preference file's path, next to the registry.
func prefsPath(registryPath string) string {
	return filepath.Join(filepath.Dir(registryPath), prefsFile)
}

// loadPrefs reads the preference file, falling back to the defaults on any
// problem.
func loadPrefs(path string) desktopPrefs {
	prefs := defaultPrefs()
	data, err := os.ReadFile(path)
	if err != nil {
		return prefs
	}
	var saved desktopPrefs
	saved.AutoCheckUpdates = prefs.AutoCheckUpdates
	if err := json.Unmarshal(data, &saved); err != nil {
		return prefs
	}
	switch saved.Appearance {
	case appearanceSystem, appearanceLight, appearanceDark:
		prefs.Appearance = saved.Appearance
	}
	prefs.Notifications = saved.Notifications
	prefs.AutoCheckUpdates = saved.AutoCheckUpdates
	if saved.TerminalPercent >= terminalPercentMin && saved.TerminalPercent <= terminalPercentMax {
		prefs.TerminalPercent = saved.TerminalPercent
	}
	if saved.PanePercent >= panePercentMin && saved.PanePercent <= panePercentMax {
		prefs.PanePercent = saved.PanePercent
	}
	return prefs
}

// prefsWriteMu serializes the preference file's writes: two rapid changes
// must not interleave their bytes.
var prefsWriteMu sync.Mutex

// savePrefs writes the preference file. A failure is logged and dropped:
// the preferences are presentation only.
func savePrefs(path string, prefs desktopPrefs) {
	prefsWriteMu.Lock()
	defer prefsWriteMu.Unlock()
	data, err := json.MarshalIndent(prefs, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		log.Printf("ui: save the preferences: %v", err)
		return
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		log.Printf("ui: save the preferences: %v", err)
	}
}
