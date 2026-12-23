package clientui

import (
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
)

// SettingsSearchItem is one addressable setting shared by both shells'
// settings search. Key names the row a page highlights; Section items land
// on their category without a row flash.
type SettingsSearchItem struct {
	Key      string
	Category string
	LabelKey string
	Section  bool
	Keywords []string
}

var SettingsSearchIndex = []SettingsSearchItem{
	{Key: "general.appearance", Category: "general", LabelKey: "settings.appearance",
		Keywords: []string{"theme", "light", "dark", "system", "主题", "外观", "深色", "浅色"}},
	{Key: "general.language", Category: "general", LabelKey: "settings.language",
		Keywords: []string{"locale", "english", "中文", "language", "语言"}},
	{Key: "general.notifications", Category: "general", LabelKey: "settings.notifications.enable",
		Keywords: []string{"notify", "tray", "notifications", "通知", "提醒"}},
	{Key: "servers.add", Category: "servers", LabelKey: "settings.servers.add", Section: true,
		Keywords: []string{"add", "pair", "direct", "relay", "添加", "服务器", "配对"}},
	{Key: "servers.devices", Category: "servers", LabelKey: "settings.servers.clients", Section: true,
		Keywords: []string{"device", "paired", "invite", "设备", "邀请"}},
	{Key: "workspaces.add", Category: "workspaces", LabelKey: "settings.workspaces.add", Section: true,
		Keywords: []string{"project", "folder", "register", "项目", "文件夹"}},
	{Key: "providers.add", Category: "providers", LabelKey: "settings.providers.add", Section: true,
		Keywords: []string{"provider", "api key", "credential", "模型", "供应商", "密钥"}},
	{Key: "agents.new", Category: "agents", LabelKey: "settings.agents.new", Section: true,
		Keywords: []string{"agent", "profile", "create", "智能体", "新建"}},
	{Key: "commands.new", Category: "commands", LabelKey: "settings.commands.new", Section: true,
		Keywords: []string{"slash", "command", "prompt", "命令", "斜杠"}},
	{Key: "skills.new", Category: "skills", LabelKey: "settings.skills.new", Section: true,
		Keywords: []string{"skill", "create", "技能"}},
	{Key: "permissions.rules", Category: "permissions", LabelKey: "settings.permissions.title", Section: true,
		Keywords: []string{"rule", "allow", "ask", "deny", "规则", "权限"}},
	{Key: "mcp.add", Category: "mcp", LabelKey: "settings.mcp.new", Section: true,
		Keywords: []string{"mcp", "server", "stdio", "http", "添加"}},
	{Key: "mcp.installed", Category: "mcp", LabelKey: "settings.mcp.installed", Section: true,
		Keywords: []string{"mcp", "installed", "tools", "已安装", "工具"}},
	{Key: "config.model", Category: "config", LabelKey: "settings.config.model",
		Keywords: []string{"default model", "model", "模型", "默认"}},
	{Key: "config.defaultAgent", Category: "config", LabelKey: "settings.config.defaultAgent",
		Keywords: []string{"agent", "default", "profile", "默认", "智能体"}},
	{Key: "config.channel", Category: "config", LabelKey: "settings.config.updateChannel",
		Keywords: []string{"channel", "stable", "beta", "update", "渠道", "更新"}},
	{Key: "config.defaultTimeout", Category: "config", LabelKey: "settings.config.defaultTimeout",
		Keywords: []string{"shell", "timeout", "seconds", "超时", "秒"}},
	{Key: "config.maxTimeout", Category: "config", LabelKey: "settings.config.maxTimeout",
		Keywords: []string{"shell", "timeout", "max", "上限", "超时"}},
	{Key: "about.version", Category: "about", LabelKey: "settings.about.versionLabel",
		Keywords: []string{"version", "build", "版本"}},
	{Key: "about.channel", Category: "about", LabelKey: "settings.about.channel",
		Keywords: []string{"channel", "stable", "beta", "update", "渠道", "更新"}},
}

// SettingsJumpWindow is how long a search jump's highlight stays live.
const SettingsJumpWindow = 2200 * time.Millisecond

// MatchSettingsSearch returns the indexed settings matching query in
// either language's label, keywords, or category name.
func MatchSettingsSearch(c *ui.Context, query string) []SettingsSearchItem {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return nil
	}
	var hits []SettingsSearchItem
	for _, item := range SettingsSearchIndex {
		label := strings.ToLower(msg(c, item.LabelKey, nil))
		category := strings.ToLower(msg(c, SettingsCategoryKey(item.Category), nil))
		matched := strings.Contains(label, query) || strings.Contains(category, query)
		for i := 0; !matched && i < len(item.Keywords); i++ {
			matched = strings.Contains(strings.ToLower(item.Keywords[i]), query)
		}
		if matched {
			hits = append(hits, item)
		}
	}
	return hits
}

// SettingsJumpSection reports whether key names a section-level target
// rather than one row.
func SettingsJumpSection(key string) bool {
	for _, item := range SettingsSearchIndex {
		if item.Key == key {
			return item.Section
		}
	}
	return false
}
