// The settings search's item index: the results are the settings themselves,
// and picking one lands on its page with the exact row highlighted for two
// seconds, the reference's search behavior.

package ui

import (
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientui"
)

// settingsItem is one addressable setting. Key names the row (or card) the
// page's build wraps; an empty key is a category-level entry that only opens
// the page. Keywords carry both languages' terms, so a query in either
// locale matches.
type settingsItem struct {
	key      string
	category string
	labelKey string
	// section marks a card- or action-level target: it scrolls into view
	// without a row flash.
	section  bool
	keywords []string
}

// settingsItems indexes every setting a search may land on. The keys must
// match the page builds' jump keys.
var settingsItems = []settingsItem{
	{key: "general.appearance", category: "general", labelKey: "settings.appearance",
		keywords: []string{"theme", "light", "dark", "system", "主题", "外观", "深色", "浅色"}},
	{key: "general.language", category: "general", labelKey: "settings.language",
		keywords: []string{"locale", "english", "中文", "language", "语言"}},
	{key: "general.notifications", category: "general", labelKey: "settings.notifications.enable",
		keywords: []string{"notify", "tray", "notifications", "通知", "提醒"}},
	{key: "servers.add", category: "servers", labelKey: "settings.servers.add", section: true,
		keywords: []string{"add", "pair", "direct", "relay", "添加", "服务器", "配对"}},
	{key: "servers.devices", category: "servers", labelKey: "settings.servers.clients", section: true,
		keywords: []string{"device", "paired", "invite", "设备", "邀请"}},
	{key: "workspaces.add", category: "workspaces", labelKey: "settings.workspaces.add", section: true,
		keywords: []string{"project", "folder", "register", "项目", "文件夹"}},
	{key: "providers.add", category: "providers", labelKey: "settings.providers.add", section: true,
		keywords: []string{"provider", "api key", "credential", "模型", "供应商", "密钥"}},
	{key: "agents.new", category: "agents", labelKey: "settings.agents.new", section: true,
		keywords: []string{"agent", "profile", "create", "智能体", "新建"}},
	{key: "commands.new", category: "commands", labelKey: "settings.commands.new", section: true,
		keywords: []string{"slash", "command", "prompt", "命令", "斜杠"}},
	{key: "skills.new", category: "skills", labelKey: "settings.skills.new", section: true,
		keywords: []string{"skill", "create", "技能"}},
	{key: "permissions.rules", category: "permissions", labelKey: "settings.permissions.title", section: true,
		keywords: []string{"rule", "allow", "ask", "deny", "规则", "权限"}},
	{key: "mcp.add", category: "mcp", labelKey: "settings.mcp.new", section: true,
		keywords: []string{"mcp", "server", "stdio", "http", "添加"}},
	{key: "mcp.installed", category: "mcp", labelKey: "settings.mcp.installed", section: true,
		keywords: []string{"mcp", "installed", "tools", "已安装", "工具"}},
	{key: "config.model", category: "config", labelKey: "settings.config.model",
		keywords: []string{"default model", "model", "模型", "默认"}},
	{key: "config.defaultAgent", category: "config", labelKey: "settings.config.defaultAgent",
		keywords: []string{"agent", "default", "profile", "默认", "智能体"}},
	{key: "config.channel", category: "config", labelKey: "settings.config.updateChannel",
		keywords: []string{"channel", "stable", "beta", "update", "渠道", "更新"}},
	{key: "config.defaultTimeout", category: "config", labelKey: "settings.config.defaultTimeout",
		keywords: []string{"shell", "timeout", "seconds", "超时", "秒"}},
	{key: "config.maxTimeout", category: "config", labelKey: "settings.config.maxTimeout",
		keywords: []string{"shell", "timeout", "max", "上限", "超时"}},
	{key: "about.version", category: "about", labelKey: "settings.about.versionLabel",
		keywords: []string{"version", "build", "版本"}},
	{key: "about.channel", category: "about", labelKey: "settings.about.channel",
		keywords: []string{"channel", "stable", "beta", "update", "渠道", "更新"}},
}

// settingsJumpWindow is how long a jump's highlight and scroll stay live,
// the reference's two-second flash plus a small settle.
const settingsJumpWindow = 2200 * time.Millisecond

// startJump lands the search on one result: the category opens with its
// refetch, the target key highlights for the window, and the page scrolls
// the target into view once. An empty key is a category-level landing.
func (d *Desktop) startJump(category, key string) {
	i := settingsPage(category)
	d.settingsNav = i
	d.refetchSettingsPage(i)
	d.settingsSearchOpen = false
	d.settingsSearchQuery = ""
	d.mu.Lock()
	d.settingsJumpKey = key
	d.settingsJumpAt = time.Now().Add(settingsJumpWindow)
	d.settingsJumpScrolled = key == ""
	d.mu.Unlock()
	if key != "" {
		// The expiry repaints once more, so the flash drops without waiting
		// for the next event.
		time.AfterFunc(settingsJumpWindow, func() { d.onMain(func() {}) })
	}
}

// jumpActive reports whether the two-second window targets this key.
func (d *Desktop) jumpActive(key string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return key != "" && d.settingsJumpKey == key && time.Now().Before(d.settingsJumpAt)
}

// jumpScroll scrolls one jump target into view once per jump: the first
// build after the jump centers it; later frames leave the user's scrolling
// alone. The element is the page's own row or card.
func (d *Desktop) jumpScroll(el ui.Element, key string) {
	d.mu.Lock()
	first := d.settingsJumpKey == key && !d.settingsJumpScrolled && time.Now().Before(d.settingsJumpAt)
	if first {
		d.settingsJumpScrolled = true
	}
	d.mu.Unlock()
	if first {
		el.ScrollIntoView(ui.ScrollIntoViewOptions{Block: ui.ScrollCenter, Animation: &ui.Smooth})
	}
}

// settingsSearchMatches returns the results the query matches: the indexed
// settings whose label, keywords, or category match, and behind them the
// categories themselves. An empty query lists the categories, as before.
func (d *Desktop) settingsSearchMatches(c *ui.Context) []settingsItem {
	query := strings.ToLower(strings.TrimSpace(d.settingsSearchQuery))
	if query == "" {
		return nil
	}
	var hits []settingsItem
	for _, item := range settingsItems {
		label := strings.ToLower(msg(c, item.labelKey, nil))
		category := strings.ToLower(msg(c, settingsCategoryKey(item.category), nil))
		matched := strings.Contains(label, query) || strings.Contains(category, query)
		for i := 0; !matched && i < len(item.keywords); i++ {
			matched = strings.Contains(strings.ToLower(item.keywords[i]), query)
		}
		if matched {
			hits = append(hits, item)
		}
	}
	return hits
}

// settingsItemRow is one search result: the setting's label and, muted, the
// category that hosts it.
func settingsItemRow(c *ui.Context, item settingsItem, chosen func()) {
	t := c.Theme()
	row := ui.ButtonBase(c.Key("settings-search-"+item.key)).Height(clientui.SettingsNavItemHeight).
		FillWidth().Justify(ui.Start).AlignItems(ui.Center).Gap(clientui.SettingsNavItemGap).
		Radius(clientui.SettingsCardRadius).Padding(0, clientui.SettingsNavItemInsetX)
	row.Children(func() {
		ui.Icon(c, settingsIcon(item.category)).FontSize(16).TextColor(t.Text)
		ui.Text(c, msg(c, item.labelKey, nil)).Grow(1).SingleLine()
		ui.Text(c, msg(c, settingsCategoryKey(item.category), nil)).
			FontSize(12).TextColor(t.TextMuted).SingleLine()
	})
	if row.Clicked() {
		chosen()
	}
}
