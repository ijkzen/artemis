package clientui_test

import (
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/clientui"
)

// Invariant: both desktop and mobile settings navigation share
// SettingsGroups/SettingsCategories, and neither exposes a memory settings
// category, group, or icon mapping.
func TestSettingsNavigationHasNoMemoryCategory(t *testing.T) {
	t.Parallel()
	for _, cat := range clientui.SettingsCategories() {
		if strings.Contains(strings.ToLower(cat), "memory") {
			t.Fatalf("settings category %q exposes memory settings", cat)
		}
	}
	for _, group := range clientui.SettingsGroups {
		if strings.Contains(strings.ToLower(group.ID), "memory") {
			t.Fatalf("settings group %q references memory", group.ID)
		}
	}
	if icon := clientui.SettingsCategoryIcon("memory"); icon != nil {
		t.Fatal("memory category has an icon mapping despite having no settings page")
	}
}
