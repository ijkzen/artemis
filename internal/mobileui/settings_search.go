package mobileui

import (
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

func (m *Mobile) settingsJumpField(c *ui.Context, key, label string, build func()) {
	field := clientui.SettingsField(c, label, build)
	m.jumpDecorate(c, field, key)
}

// settingsJumpBlock wraps one single-root block so a search jump can tint
// and scroll its element without changing the surrounding layout.
func (m *Mobile) settingsJumpBlock(c *ui.Context, key string, build func(*ui.Context)) {
	col := ui.Column(c).FillWidth()
	col.Children(func() { build(c) })
	m.jumpDecorate(c, col, key)
}

func (m *Mobile) jumpActive(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return key != "" && m.settingsJumpKey == key && time.Now().Before(m.settingsJumpAt)
}

func (m *Mobile) jumpDecorate(c *ui.Context, el ui.Element, key string) {
	m.mu.Lock()
	active := key != "" && m.settingsJumpKey == key && time.Now().Before(m.settingsJumpAt)
	scroll := active && !m.settingsJumpScrolled
	if scroll {
		m.settingsJumpScrolled = true
	}
	m.mu.Unlock()
	if !active {
		return
	}
	// Tint highlight changes no border or padding geometry.
	el.Background(c.Theme().SurfacePressed).Radius(8)
	if scroll {
		el.ScrollIntoView(ui.ScrollIntoViewOptions{Block: ui.ScrollCenter, Animation: &ui.Smooth})
	}
}

func (m *Mobile) startSettingsJump(category, key string) {
	if m.topSettingsCategory() != category {
		m.openSettingsCategory(category)
	} else if m.settingsRouterPath() != settingsCategoryPath(category) {
		m.replaceSettingsPath(settingsCategoryPath(category))
	}
	m.refetchMobileSettingsCategory(category)
	m.mu.Lock()
	m.settingsSearchOpen = false
	m.settingsSearchQuery = ""
	m.settingsJumpKey = key
	m.settingsJumpAt = time.Now().Add(clientui.SettingsJumpWindow)
	m.settingsJumpScrolled = key == "" || clientui.SettingsJumpSection(key)
	m.mu.Unlock()
	if key != "" {
		time.AfterFunc(clientui.SettingsJumpWindow, func() { m.onMain(func() {}) })
	}
}

func (m *Mobile) refetchMobileSettingsCategory(category string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch category {
	case "servers":
		m.devicesTried = nil
	case "providers":
		m.providersTried = nil
	case "agents":
		m.agentTried = nil
	case "commands":
		m.commandTried = nil
	case "config", "about":
		m.configTried = nil
	case "skills":
		m.skillTried = nil
	case "permissions":
		m.rulesTried = nil
	case "mcp":
		m.mcpTried = nil
	case "workspaces":
		m.workspaceOverview = nil
	}
}

func (m *Mobile) settingsSearchSheet(c *ui.Context) {
	if !m.settingsSearchOpen {
		return
	}
	clientui.MobileSheet(c, &m.settingsSearchOpen, clientui.MobileSheetOptions{
		FitContent: true,
		MaxDetent:  0.85,
		MaxWidth:   560,
		Label:      msg(c, "settings.search", nil),
	}, func() {
		t := c.Theme()
		ui.Column(c).Padding(4, 16, 24, 16).Gap(8).FillWidth().Children(func() {
			field := clientui.SearchField(c, clientui.SearchFieldOptions{
				Key:         "settings-search-query",
				Query:       &m.settingsSearchQuery,
				Label:       msg(c, "settings.search", nil),
				Placeholder: msg(c, "settings.search", nil),
				Density:     clientui.DensityComfortable,
			})
			if m.settingsSearchFocus {
				field.AutoFocus()
				m.settingsSearchFocus = false
			}
			query := strings.TrimSpace(m.settingsSearchQuery)
			hits := clientui.MatchSettingsSearch(c, query)
			ui.Scroll(c).MaxHeight(360).Children(func() {
				ui.Column(c).FillWidth().Gap(4).Children(func() {
					switch {
					case query != "" && len(hits) == 0:
						ui.Text(c, msg(c, "settings.search.empty", nil)).FontSize(14).
							TextColor(t.TextMuted).Padding(24, 8)
					case query == "":
						for _, category := range clientui.SettingsCategories() {
							category := category
							m.settingsSearchRow(c, category,
								clientui.SettingsCategoryIcon(category),
								msg(c, clientui.SettingsCategoryKey(category), nil), "", func() {
									m.startSettingsJump(category, "")
								})
						}
					default:
						for _, hit := range hits {
							hit := hit
							m.settingsSearchRow(c, hit.Key, clientui.SettingsCategoryIcon(hit.Category),
								msg(c, hit.LabelKey, nil), msg(c, clientui.SettingsCategoryKey(hit.Category), nil),
								func() { m.startSettingsJump(hit.Category, hit.Key) })
						}
					}
				})
			})
		})
	})
}

func (m *Mobile) settingsSearchRow(c *ui.Context, key string, icon *ui.SVG, label, sub string, chosen func()) {
	t := c.Theme()
	row := ui.ButtonBase(c.Key("mobile-settings-hit-"+key)).FillWidth().Height(44).Shrink(0).
		Padding(4, 8).Radius(8).AlignItems(ui.Center).Justify(ui.Start).Gap(8).Label(label)
	if row.Hovered() || row.Pressed() {
		row.Background(t.SurfaceHover)
	}
	row.Children(func() {
		ui.Icon(c, icon).FontSize(20).TextColor(t.TextMuted)
		ui.Column(c).Grow(1).Gap(2).Children(func() {
			ui.Text(c, label).FontSize(16).SingleLine()
			if sub != "" {
				ui.Text(c, sub).FontSize(12).TextColor(t.TextMuted).SingleLine()
			}
		})
		ui.Icon(c, icons.ChevronRight).FontSize(16).TextColor(t.TextMuted)
	})
	if row.Clicked() {
		chosen()
	}
}
