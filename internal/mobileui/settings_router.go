package mobileui

import (
	"strings"

	"github.com/ijkzen/artemis/internal/clientui"
)

// The Settings tab's navigation on its own ui.Router: /settings is the
// category list, /settings/{category} a category page, and deeper paths under
// a category (e.g. /settings/mcp/form) its inner form or provider detail.
// Form structs (draft input) stay on Mobile; which page is shown is driven by
// the router location and mirrored into open flags by syncSettingsRouter.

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

func (m *Mobile) pushSettingsPath(target string) {
	m.ensureRouter()
	m.settingsRouter.Push(target)
	m.syncSettingsRouter()
}

func (m *Mobile) replaceSettingsPath(target string) {
	m.ensureRouter()
	m.settingsRouter.Replace(target)
	m.syncSettingsRouter()
}

func (m *Mobile) backSettingsTo(fallback string) {
	m.ensureRouter()
	if m.settingsRouter.CanGoBack() {
		m.settingsRouter.Back()
	} else {
		m.settingsRouter.Replace(fallback)
	}
	m.syncSettingsRouter()
}

// openSettingsCategory pushes one category's page.
func (m *Mobile) openSettingsCategory(category string) {
	if !knownSettingsCategory(category) {
		return
	}
	m.pushSettingsPath(settingsCategoryPath(category))
}

// closeSettingsCategory pops back toward the Settings list (one level of
// category history when categories stacked from search, else the list).
func (m *Mobile) closeSettingsCategory() {
	m.backSettingsTo(settingsRootPath)
}

// closeSettingsFormRoute returns from an inner settings form to its category
// page on the router (arrow back and Cancel share this path).
func (m *Mobile) closeSettingsFormRoute() {
	cat := m.topSettingsCategory()
	if cat == "" {
		return
	}
	target := settingsCategoryPath(cat)
	if m.settingsRouterPath() == target {
		return
	}
	m.backSettingsTo(target)
}

// leaveSettingsFormPath queues closing formPath after a submit or delete
// succeeded, unless the user already navigated elsewhere. Safe from m.onMain
// callbacks on any goroutine: m.view executes the route change on UI thread.
func (m *Mobile) leaveSettingsFormPath(formPath string) {
	if m.settingsRouterPath() != formPath {
		return
	}
	cat := m.topSettingsCategory()
	if cat != "" {
		m.queueSettingsNav("back", settingsCategoryPath(cat))
	}
}

// topSettingsCategory copies the category of the settings router's path,
// empty on the category list.
func (m *Mobile) topSettingsCategory() string {
	return settingsCategoryFromPath(m.settingsRouterPath())
}

func settingsCategoryFromPath(p string) string {
	rest, ok := strings.CutPrefix(p, settingsRootPath+"/")
	if !ok || rest == "" {
		return ""
	}
	category := strings.SplitN(rest, "/", 2)[0]
	if !knownSettingsCategory(category) {
		return ""
	}
	return category
}

func (m *Mobile) syncSettingsRouter() {
	m.ensureRouter()
	loc := m.settingsRouter.Location()
	path := m.settingsRouter.Path()

	m.mu.Lock()
	m.curSettingsPath = path
	if loc == m.lastSettingsLoc {
		m.mu.Unlock()
		return
	}
	m.lastSettingsLoc = loc

	// Settings sub-page open flags derive from the router path alone.
	m.mcpFormOpen = path == mcpFormRoutePath
	m.agentFormOpen = path == agentFormRoutePath
	m.skillFormOpen = path == skillFormRoutePath
	m.commandFormOpen = path == commandFormRoutePath
	m.providerCreating = path == providerNewRoutePath
	if rest, ok := strings.CutPrefix(path, providerDetailPrefix); ok && rest != "" && !strings.Contains(rest, "/") {
		nextID := unescapeRouteSeg(rest)
		if nextID != m.providerOpenID {
			m.providerDoc = nil
			m.providerModels = nil
		}
		m.providerOpenID = nextID
	} else {
		m.providerOpenID = ""
	}
	m.mu.Unlock()

	if path != mcpFormRoutePath {
		m.closeMCPForm()
	}
	m.saveNavigation()
}

// settingsServerMenuPrefix and friends name the settings tiles' targets in
// the shell's shared menuFor: a held finger on a tile opens its action
// sheet (LIST-05), the way a session row's long press opens its own.
const (
	settingsServerMenuPrefix = "settings-server:"
	settingsDeviceMenuPrefix = "settings-device:"
	settingsMCPServerMenuPre = "settings-mcp:"
)
