package clientui

import (
	"github.com/ijkzen/artemis/internal/clientui/icons"

	"github.com/egoist/mygo/ui"
)

// The settings page's category table, one source for both shells: the
// desktop's navigation column and the mobile's category list read the same
// groups, icons, and message keys, in the groups' documented order. The
// groups stack basics, agentCapabilities, and dataAndStats the way the
// reference's settingsPageConfig does.

// SettingsGroup is one titled group of settings categories.
type SettingsGroup struct {
	// ID is the group's stable identifier.
	ID string
	// TitleKey is the group title's message key.
	TitleKey string
	// Categories are the group's categories, in display order.
	Categories []string
}

// SettingsGroups is the settings page's nav, three titled groups. The
// session defaults (default agent, default model) live on the Agents page,
// and saved permission rules have no settings page.
var SettingsGroups = []SettingsGroup{
	{ID: "basics", TitleKey: "settings.group.basics", Categories: []string{"general", "servers", "about"}},
	{ID: "agentCapabilities", TitleKey: "settings.group.agentCapabilities", Categories: []string{"providers", "agents", "commands", "skills", "mcp"}},
	{ID: "dataAndStats", TitleKey: "settings.group.dataAndStats", Categories: []string{"workspaces"}},
}

// SettingsCategories is the settings page's category list, in the groups'
// documented order.
func SettingsCategories() []string {
	var flat []string
	for _, group := range SettingsGroups {
		flat = append(flat, group.Categories...)
	}
	return flat
}

// SettingsCategoryIcon maps a category to its nav glyph, the reference's
// lucide set (settingsPageConfig.ts:65-230).
func SettingsCategoryIcon(category string) *ui.SVG {
	switch category {
	case "general":
		return icons.Settings2
	case "servers":
		return icons.Server
	case "workspaces":
		return icons.Folders
	case "providers":
		return icons.Package
	case "agents":
		return icons.Bot
	case "commands":
		return icons.TerminalCommand
	case "skills":
		return icons.WandSparkles
	case "mcp":
		return icons.Cable
	case "about":
		return icons.Info
	}
	return nil
}

// SettingsCategoryKey is a category's message key.
func SettingsCategoryKey(category string) string {
	return "settings.cat." + category
}
