package mobileui

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
)

// The mobile app's saved preferences: appearance and system notifications,
// plus the tablet panel's dragged width. They live in prefs.json next to the
// registry; composer drafts and recent models live in composer.json.

// Appearance names are the saved appearance choices.
const (
	appearanceSystem = "system"
	appearanceLight  = "light"
	appearanceDark   = "dark"
)

// prefsFile is the mobile app's preference file name.
const prefsFile = "prefs.json"

// mobilePrefs are the saved presentation preferences.
type mobilePrefs struct {
	// Appearance is system, light, or dark.
	Appearance string `json:"appearance"`
	// Notifications sends attention intents to the system notifier.
	Notifications bool `json:"notifications"`
	// AutoCheckUpdates enables background update checks and APK downloads.
	AutoCheckUpdates bool `json:"autoCheckUpdates"`
	// PanelWidth is the tablet right pane's saved width in DIP.
	PanelWidth float32 `json:"panelWidth,omitempty"`
}

// defaultPrefs are the preferences a fresh app starts with.
func defaultPrefs() mobilePrefs {
	return mobilePrefs{Appearance: appearanceSystem, Notifications: true, AutoCheckUpdates: true}
}

// loadPrefs reads the preference file, falling back to the defaults on any
// problem.
func loadPrefs(path string) mobilePrefs {
	prefs := defaultPrefs()
	data, err := os.ReadFile(path)
	if err != nil {
		return prefs
	}
	saved := prefs
	if err := json.Unmarshal(data, &saved); err != nil {
		return prefs
	}
	switch saved.Appearance {
	case appearanceSystem, appearanceLight, appearanceDark:
		prefs.Appearance = saved.Appearance
	}
	prefs.Notifications = saved.Notifications
	prefs.AutoCheckUpdates = saved.AutoCheckUpdates
	if saved.PanelWidth >= 240 && saved.PanelWidth <= 900 {
		prefs.PanelWidth = saved.PanelWidth
	}
	return prefs
}

// prefsWriteMu serializes the preference file's writes: two rapid changes
// must not interleave their bytes.
var prefsWriteMu sync.Mutex

// savePrefs writes the preference file. A failure is logged and dropped:
// the preferences are presentation only.
func savePrefs(path string, prefs mobilePrefs) {
	prefsWriteMu.Lock()
	defer prefsWriteMu.Unlock()
	data, err := json.MarshalIndent(prefs, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		log.Printf("mobileui: save the preferences: %v", err)
		return
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		log.Printf("mobileui: save the preferences: %v", err)
	}
}
