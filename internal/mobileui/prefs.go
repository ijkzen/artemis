package mobileui

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
)

// The mobile app's presentation preferences: the appearance the view themes
// with. They live in one small file next to the registry, the way the
// desktop's prefs.json does — never in a server's state. The touch shell's
// other choices (recent models, drafts) stay memory-only; only a preference
// the user sets in Settings persists.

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
}

// defaultPrefs are the preferences a fresh app starts with.
func defaultPrefs() mobilePrefs {
	return mobilePrefs{Appearance: appearanceSystem}
}

// loadPrefs reads the preference file, falling back to the defaults on any
// problem.
func loadPrefs(path string) mobilePrefs {
	prefs := defaultPrefs()
	data, err := os.ReadFile(path)
	if err != nil {
		return prefs
	}
	var saved mobilePrefs
	if err := json.Unmarshal(data, &saved); err != nil {
		return prefs
	}
	switch saved.Appearance {
	case appearanceSystem, appearanceLight, appearanceDark:
		prefs.Appearance = saved.Appearance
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
