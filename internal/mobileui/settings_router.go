package mobileui

import (
	"github.com/ijkzen/artemis/internal/clientui"
)

// The Settings tab's two-level navigation: the category list at the stack's
// bottom, one pushed page per category above it (SET-01's single column,
// IA-01's 列表 → 详情 → sheet). The pages' sheets and menus mount beside the
// stack in settingsView, so the navigation helpers only move the stack.

// knownSettingsCategory reports whether the named category is one the
// settings list shows. A saved page that no longer exists (an older build's
// save state) does not reopen.
func knownSettingsCategory(category string) bool {
	for _, known := range clientui.SettingsCategories() {
		if known == category {
			return true
		}
	}
	return false
}

// openSettingsCategory pushes one category's page onto the Settings stack.
func (m *Mobile) openSettingsCategory(category string) {
	if !knownSettingsCategory(category) {
		return
	}
	m.mcpFormOpen = false
	m.mu.Lock()
	m.settingsStack = append(m.settingsStack, category)
	m.mu.Unlock()
	m.saveNavigation()
}

// closeSettingsCategory pops the Settings stack's top page back to the page
// under it, or to the category list. The list stays at the bottom.
func (m *Mobile) closeSettingsCategory() {
	m.mcpFormOpen = false
	m.mu.Lock()
	if len(m.settingsStack) > 0 {
		m.settingsStack = m.settingsStack[:len(m.settingsStack)-1]
	}
	m.mu.Unlock()
	m.saveNavigation()
}

// topSettingsCategory copies the stack's top category, empty at the list.
func (m *Mobile) topSettingsCategory() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.settingsStack) == 0 {
		return ""
	}
	return m.settingsStack[len(m.settingsStack)-1]
}

// saveSettingsPage records the stack's top category in the save state.
// saveNavigation owns the state's write; this only fills the field.
func (m *Mobile) saveSettingsPageLocked() string {
	if len(m.settingsStack) == 0 {
		return ""
	}
	return m.settingsStack[len(m.settingsStack)-1]
}

// settingsServerMenuPrefix and friends name the settings tiles' targets in
// the shell's shared menuFor: a held finger on a tile opens its action
// sheet (LIST-05), the way a session row's long press opens its own.
const (
	settingsServerMenuPrefix = "settings-server:"
	settingsDeviceMenuPrefix = "settings-device:"
	settingsMCPServerMenuPre = "settings-mcp:"
)
