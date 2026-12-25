package clientui

import (
	"github.com/egoist/mygo/ui"
)

// Settings usage group IDs for the Agents settings page.
const (
	AgentGroupPrimary  = "primary"
	AgentGroupSubagent = "subagent"
)

// Tools badge summary kinds returned by ToolsBadgeSummary.
const (
	ToolsBadgeAll   = "all"
	ToolsBadgeNone  = "none"
	ToolsBadgeCount = "count"
)

// AgentInGroup reports whether a profile with mode belongs in the given usage
// group, matching OpenCode V2's selector filters: main-agent selectors keep
// `mode !== "subagent"` and subagent candidates keep `mode !== "primary"`, so
// `all` (and an empty mode, which the loader normalizes to `all`) is in both.
func AgentInGroup(mode, group string) bool {
	switch group {
	case AgentGroupPrimary:
		return mode != "subagent"
	case AgentGroupSubagent:
		return mode != "primary"
	default:
		return false
	}
}

// ToolsBadgeSummary decides which count badge a row's tools disclosure shows.
// When summarySet is true (server sent the runtime-derived summary), it reads
// the actual advertised tool list rather than the raw allowlist: "all" only
// when nothing was filtered out, "none" when no tools are advertised, and
// "count" with the exact advertised count otherwise. Without a server summary
// (minimal fixtures omitting the fields), it falls back to the raw allowlist
// while preserving an explicit empty allowlist as "none".
func ToolsBadgeSummary(summarySet, allTools bool, effectiveTools, configuredTools []string) (string, int) {
	if summarySet {
		if allTools && len(effectiveTools) > 0 {
			return ToolsBadgeAll, len(effectiveTools)
		}
		if len(effectiveTools) == 0 {
			return ToolsBadgeNone, 0
		}
		return ToolsBadgeCount, len(effectiveTools)
	}
	if configuredTools == nil {
		return ToolsBadgeAll, 0
	}
	if len(configuredTools) == 0 {
		return ToolsBadgeNone, 0
	}
	return ToolsBadgeCount, len(configuredTools)
}

// AgentToolList renders the expanded concrete tool list as a borderless flow
// of compact monospace tag chips (DESIGN.md 4.3 Radius 4 small tags, 4/8
// spacing, no outer box so the row never nests a card inside its card). Each
// chip sizes to its tool name on a fixed 24pt height; tools with ask/partial
// access carry their localized suffix immediately inside the same chip
// rather than floating far right. Chips are static tags, not touch targets.
func AgentToolList(c *ui.Context, tools []string, toolAccess map[string]string, emptyLabel, askLabel, partialLabel string, statusFontSize float32) {
	t := c.Theme()
	if len(tools) == 0 {
		ui.Text(c, emptyLabel).FontSize(statusFontSize).TextColor(t.TextMuted)
		return
	}
	flow := ui.Row(c).FillWidth().Wrap().Gap(8)
	flow.Children(func() {
		for _, name := range tools {
			name := name
			chip := ui.Row(c.Key("agent-tool-chip-"+name)).Shrink(0).Height(24).MaxWidth(280).Radius(4).
				AlignItems(ui.Center).Gap(4).Background(t.SurfaceHover).Padding(0, 8)
			chip.Children(func() {
				ui.Text(c, name).Font("monospace").FontSize(12).TextColor(t.Text).SingleLine()
				switch toolAccess[name] {
				case "ask":
					ui.Text(c, askLabel).FontSize(statusFontSize).TextColor(t.TextMuted).SingleLine()
				case "partial":
					ui.Text(c, partialLabel).FontSize(statusFontSize).TextColor(t.TextMuted).SingleLine()
				}
			})
		}
	})
}
