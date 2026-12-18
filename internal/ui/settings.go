package ui

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
	"github.com/ijkzen/artemis/internal/version"
)

// The Settings page. It is the main window's second level, not a window of
// its own: opening it replaces the shell with the page, and its back row
// returns. Twelve categories, each with its documented actions:
// General, Notifications, Servers, Workspaces, Providers & Models, Agents, Commands,
// Skills, Permissions, Config, MCP, and About & Updates. Agents, Commands,
// and Skills are read-only; the data pages fetch once per server or
// workspace and repaint when the workers land.

// settingsCategories is the Settings page's category list, in the
// documented order. The nav says each one in the language the app shows.
var settingsCategories = []string{"general", "notifications", "servers", "workspaces", "providers", "agents",
	"commands", "skills", "permissions", "config", "mcp", "about"}

// settingsCategoryKey is a category's message key.
func settingsCategoryKey(category string) string {
	return "settings.cat." + category
}

// settingsPage returns a category's page index, the value settingsNav holds:
// a shell action can land on a page without spelling its position.
func settingsPage(category string) int {
	for i, name := range settingsCategories {
		if name == category {
			return i
		}
	}
	return 0
}

// addServerForm is the Servers page's add form. Memory-only: nothing about
// it is ever persisted; the token reaches only the secret store, through
// AddServer.
type addServerForm struct {
	name     string
	endpoint string
	pin      string
	token    string
}

// complete reports whether the form has everything AddServer asks for.
func (f *addServerForm) complete() bool {
	return strings.TrimSpace(f.name) != "" &&
		strings.TrimSpace(f.endpoint) != "" &&
		strings.TrimSpace(f.pin) != "" &&
		strings.TrimSpace(f.token) != ""
}

// submitAddServer adds the form's server: the registry entry, the token in
// the secret store, the attach, and the rail's activation. A failure shows
// in the form; the fields stay.
//
// The worker never touches the form: its fields are bound to the text inputs
// by pointer and owned by the UI thread. It records the outcome under mu and
// asks for a repaint; serversSettings applies it on the next build.
func (d *Desktop) submitAddServer() {
	d.mu.Lock()
	form := d.addServer
	d.addServerDone = false
	d.addServerErr = ""
	d.mu.Unlock()
	spec := AddServerSpec{
		Name:     strings.TrimSpace(form.name),
		Endpoint: strings.TrimSpace(form.endpoint),
		Pin:      strings.TrimSpace(form.pin),
		Token:    strings.TrimSpace(form.token),
	}
	go func() {
		serverID, err := d.AddServer(spec)
		d.mu.Lock()
		if err != nil {
			d.addServerErr = err.Error()
		} else {
			d.addServerDone = true
		}
		d.mu.Unlock()
		if err != nil {
			// The attach that failed leaves the core silent, so ask for the
			// repaint that renders the notice; the success path's attach
			// bumped the revision already.
			d.onMain(func() {})
			return
		}
		d.onMain(func() { d.selectServer(serverID) })
	}()
}

// openSettings shows the Settings page in the main window. In-build callers
// flip the flag and the click's repaint carries it; the menu's and tray's
// off-thread callers pair it with onMain, as the view toggles do.
func (d *Desktop) openSettings() {
	d.mu.Lock()
	d.settingsOpen = true
	d.mu.Unlock()
}

// closeSettings returns from the Settings page to the session view. The
// page's own back row calls it during a build, so it only flips the flag:
// the click's repaint carries it.
func (d *Desktop) closeSettings() {
	d.mu.Lock()
	d.settingsOpen = false
	d.mu.Unlock()
}

// settingsView builds the Settings page under the view lock, the way
// windowless testers drive it. The shell's own build calls settingsPage
// instead: it already holds the lock, and the mutex is not reentrant.
func (d *Desktop) settingsView(c *ui.Context) {
	d.viewMu.Lock()
	defer d.viewMu.Unlock()
	d.settingsPage(c)
}

// settingsPage builds the Settings page's content, with the app's theme,
// its appearance preference, and the desktop's accessibility preferences.
// It runs under viewMu, which the caller holds.
func (d *Desktop) settingsPage(c *ui.Context) {
	c.SetTheme(d.themeFor(c))
	t := c.Theme()
	ui.Row(c).Fill().Background(t.Background).Children(func() {
		// The navigation column keeps the category list's shape; the back
		// row leads it, as the reference's aside opens with the back
		// button before its search and groups.
		ui.Column(c.Key("settings-nav")).Width(clientui.SettingsNavWidth).FillHeight().
			Role(ui.RoleList).Label(msg(c, "settings.title", nil)).
			BorderWidth(0, 1, 0, 0).BorderColor(t.Border).Children(func() {
			// A hidden title bar leaves the traffic lights over the
			// navigation's top edge, so the band that keeps the sidebar's
			// first row clear of them keeps the page's too.
			if c.TitleBar().Height > 0 {
				ui.Row(c).Height(headerHeight).FillWidth().DragWindow()
			}
			ui.Column(c).Padding(clientui.SettingsPageInset).Gap(clientui.Space4).Children(func() {
				back := clientui.QuietRow(c, "settings-back", false, func() {
					ui.Icon(c, icons.ArrowLeft).FontSize(16).TextColor(t.Text)
					ui.Text(c, msg(c, "settings.back", nil)).Grow(1).SingleLine()
				}).Height(32).Role(ui.RoleButton)
				// The reference spaces the back button from what follows
				// with 12: the column's 4 gap plus the row's 8 bottom
				// margin reaches it.
				back.Margin(0, 0, 8, 0)
				if back.Clicked() {
					d.closeSettings()
				}
				ui.Text(c, msg(c, "settings.title", nil)).Bold()
				for i, category := range settingsCategories {
					i, category := i, category
					row := clientui.QuietRow(c, "settings-nav-"+category, d.settingsNav == i, func() {
						ui.Text(c, msg(c, settingsCategoryKey(category), nil)).Grow(1).SingleLine()
					}).Height(32).Role(ui.RoleTab)
					if row.Clicked() {
						d.settingsNav = i
						// A page re-entry refetches its data: the marks go off,
						// so the next build starts the workers again. A failed
						// fetch keeps its error until then, and no page refetches
						// itself every frame.
						d.refetchSettingsPage(i)
					}
				}
			})
		})
		ui.Column(c).Grow(1).FillHeight().
			Padding(clientui.SettingsPageInset).Gap(clientui.Space12).
			Justify(ui.Start).Children(func() {
			if d.settingsNav == settingsPage("providers") {
				d.providersPage(c)
				return
			}
			ui.Scroll(c).Grow(1).Children(func() {
				ui.Column(c).Gap(12).Justify(ui.Start).Children(func() {
					switch d.settingsNav {
					case 0:
						d.generalSettings(c)
					case 1:
						d.notificationsSettings(c)
					case 2:
						d.serversSettings(c)
					case 3:
						d.workspacesSettings(c)
					case 5:
						d.readonlySettings(c, readonlyAgents)
					case 6:
						d.readonlySettings(c, readonlyCommands)
					case 7:
						d.readonlySettings(c, readonlySkills)
					case 8:
						d.permissionsSettings(c)
					case 9:
						d.configSettings(c)
					case 10:
						d.mcpSettings(c)
					case 11:
						d.aboutSettings(c)
					}
				})
			})
		})
		d.providerDialogs(c)
	})
}

// refetchSettingsPage clears a page's fetched-once marks, so the next build
// refetches its data. A failing page's error stays up until the user leaves
// and comes back — no page retries in a loop under the frame.
func (d *Desktop) refetchSettingsPage(nav int) {
	switch settingsCategories[nav] {
	case "servers":
		d.mu.Lock()
		d.devicesTried = nil
		d.mu.Unlock()
	case "workspaces":
		d.mu.Lock()
		d.workspaceOverview = nil
		d.workspaceOverviewTried = false
		d.workspaceErr = ""
		d.workspaceNote = ""
		d.mu.Unlock()
	case "providers":
		d.mu.Lock()
		d.providersTried = nil
		d.mu.Unlock()
	case "agents", "commands", "skills", "config", "about":
		d.mu.Lock()
		d.configTried = nil
		d.mu.Unlock()
	case "permissions":
		d.mu.Lock()
		d.rulesTried = nil
		d.mu.Unlock()
	case "mcp":
		d.mu.Lock()
		d.mcpTried = nil
		d.mu.Unlock()
	}
}

// settingsHeading is a page's title.
func settingsHeading(c *ui.Context, key string) {
	ui.Text(c, msg(c, key, nil)).Bold().Role(ui.RoleHeading).Level(2)
}

// settingsNote is a page's muted hint line.
func settingsNote(c *ui.Context, key string, args map[string]any) {
	ui.Text(c, msg(c, key, args)).TextColor(c.Theme().TextMuted).FontSize(12)
}

// settingsError is a page's error line, announced when it appears.
func settingsError(c *ui.Context, text string) {
	ui.Text(c, text).TextColor(c.Theme().Danger).
		Role(ui.RoleAlert).Label(text)
}

// settingsSuccess is a page's confirmation line, announced when it appears.
func settingsSuccess(c *ui.Context, text string) {
	ui.Text(c, text).TextColor(c.Theme().Success).
		Role(ui.RoleStatus).Label(text)
}

// generalSettings is the General page: the appearance and the language the
// app owns, the accessibility preferences it follows, and the managed
// server's live identity.
func (d *Desktop) generalSettings(c *ui.Context) {
	t := c.Theme()
	settingsHeading(c, "settings.cat.general")
	serverID, endpoint, state := d.managedSnapshot()
	ui.Column(c).Gap(2).Children(func() {
		ui.Text(c, msg(c, "settings.general.server", nil)).TextColor(t.TextMuted).FontSize(12)
		ui.Text(c, msg(c, "settings.general.identity", map[string]any{"id": shortID(serverID)}))
		ui.Text(c, msg(c, "settings.general.endpoint", map[string]any{"endpoint": endpoint}))
		ui.Text(c, msg(c, "settings.general.connection", map[string]any{"state": string(state)}))
		ui.Text(c, msg(c, "settings.general.version", map[string]any{"version": version.Version})).
			TextColor(t.TextMuted).FontSize(12)
	})

	ui.Text(c, msg(c, "settings.appearance", nil)).Bold().Role(ui.RoleHeading).Level(3)
	d.mu.Lock()
	appearance := d.prefs.Appearance
	d.mu.Unlock()
	// The selection lives in a shell field, so it persists across frames and
	// a change is written once, not once per frame.
	if d.settingsTheme == nil {
		d.settingsTheme = &appearance
	}
	ui.RadioGroup(c, func() {
		ui.Row(c).Gap(12).Children(func() {
			ui.Radio(c, d.settingsTheme, appearanceSystem, msg(c, "settings.appearance.system", nil))
			ui.Radio(c, d.settingsTheme, appearanceLight, msg(c, "settings.appearance.light", nil))
			ui.Radio(c, d.settingsTheme, appearanceDark, msg(c, "settings.appearance.dark", nil))
		})
	})
	if *d.settingsTheme != appearance {
		d.setAppearance(*d.settingsTheme)
	}

	ui.Text(c, msg(c, "settings.language", nil)).Bold().Role(ui.RoleHeading).Level(3)
	d.mu.Lock()
	chosen := ""
	if d.win != nil {
		// ChosenLocale waits for the main thread when called off it; the
		// view runs on it once the app is up.
		chosen = mygo.App.ChosenLocale()
	}
	d.mu.Unlock()
	if d.settingsLocale == nil {
		d.settingsLocale = &chosen
	}
	ui.RadioGroup(c, func() {
		ui.Row(c).Gap(12).Children(func() {
			ui.Radio(c, d.settingsLocale, "", msg(c, "settings.language.system", nil))
			ui.Radio(c, d.settingsLocale, "en", "English")
			ui.Radio(c, d.settingsLocale, "zh-Hans", "简体中文")
		})
	})
	if *d.settingsLocale != chosen {
		mygo.App.SetLocale(*d.settingsLocale)
	}
	settingsNote(c, "settings.language.restart", nil)

	ui.Text(c, msg(c, "settings.a11y", nil)).Bold().Role(ui.RoleHeading).Level(3)
	prefs := c.Preferences()
	settingsNote(c, "settings.a11y.follows", map[string]any{"scale": prefs.TextScale})
}

// notificationsSettings is the Notifications page: the click-only behavior,
// the enable switch, and what the tray mirrors.
func (d *Desktop) notificationsSettings(c *ui.Context) {
	settingsHeading(c, "settings.cat.notifications")
	d.mu.Lock()
	enabled := d.prefs.Notifications
	d.mu.Unlock()
	on := &enabled
	ui.Switch(c, on).Label(msg(c, "settings.notifications.enable", nil))
	if *on != enabled {
		d.setNotifications(*on)
	}
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, msg(c, "settings.notifications.enable", nil))
	})
	settingsNote(c, "settings.notifications.clickonly", nil)
	settingsNote(c, "settings.notifications.tray", nil)
}

// configSettings is the Config page: the redacted resolution's diagnostics
// and sources, and the narrow global allowlist the PATCH endpoint accepts.
func (d *Desktop) configSettings(c *ui.Context) {
	settingsHeading(c, "settings.cat.config")
	server, _, ok := d.activeServer()
	if !ok {
		settingsNote(c, "settings.servers.none", nil)
		return
	}
	d.mu.Lock()
	err := d.configErr
	note := d.configNote
	doc := d.configDoc
	d.mu.Unlock()
	if err != "" {
		settingsError(c, err)
	}
	if note != "" {
		settingsSuccess(c, note)
	}
	d.mu.Lock()
	tried := d.configTried[server.ID()]
	d.mu.Unlock()
	if !tried {
		d.refreshConfig(server)
	}
	if doc == nil {
		ui.Text(c, "…").TextColor(c.Theme().TextMuted)
		return
	}

	ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
		ui.Text(c, msg(c, "settings.config.revision", nil)).TextColor(c.Theme().TextMuted)
		ui.Text(c, doc.revision).FontSize(12)
		ui.Text(c, msg(c, "settings.config.scope", nil)).TextColor(c.Theme().TextMuted)
		ui.Text(c, doc.scope).FontSize(12)
		ui.Text(c, msg(c, "settings.config.sources", map[string]any{"count": doc.sources})).
			TextColor(c.Theme().TextMuted).FontSize(12)
	})
	t := c.Theme()
	ui.Text(c, msg(c, "settings.config.diagnostics", nil)).Bold().Role(ui.RoleHeading).Level(3)
	if len(doc.diagnostics) == 0 {
		ui.Text(c, msg(c, "settings.config.diagnosticsNone", nil)).TextColor(t.TextMuted)
	}
	for i, diagnostic := range doc.diagnostics {
		i, diagnostic := i, diagnostic
		ui.Row(c.Key("diag-" + itoa(i))).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, diagnostic.severity).FontSize(12).TextColor(diagnosticColor(t, diagnostic.severity))
			ui.Text(c, diagnostic.code).FontSize(12)
			ui.Text(c, diagnostic.message).FontSize(12).TextColor(t.TextMuted)
		})
	}

	ui.Text(c, msg(c, "settings.config.editable", nil)).Bold().Role(ui.RoleHeading).Level(3)
	settingsNote(c, "settings.config.allowlist", nil)
	d.mu.Lock()
	if d.configReset {
		d.configReset = false
		d.mu.Unlock()
		d.resetConfigForm()
	} else {
		d.mu.Unlock()
	}
	form := &d.configForm
	ui.TextInput(c.Key("cfg-model"), &form.model).Label(msg(c, "settings.config.model", nil)).
		Placeholder(doc.model)
	ui.TextInput(c.Key("cfg-agent"), &form.defaultAgent).Label(msg(c, "settings.config.defaultAgent", nil)).
		Placeholder(doc.defaultAgent)
	channel := form.channel
	ui.RadioGroup(c, func() {
		ui.Row(c).Gap(12).Children(func() {
			ui.Radio(c, &channel, "stable", msg(c, "settings.config.channelStable", nil))
			ui.Radio(c, &channel, "beta", msg(c, "settings.config.channelBeta", nil))
		})
	})
	form.channel = channel
	ui.Text(c, msg(c, "settings.config.shellTimeouts", nil)).Bold().Role(ui.RoleHeading).Level(3)
	ui.Row(c).Gap(8).Children(func() {
		ui.TextInput(c.Key("cfg-timeout-default"), &form.defaultTimeoutMs).
			Label(msg(c, "settings.config.defaultTimeout", nil)).Width(140)
		ui.TextInput(c.Key("cfg-timeout-max"), &form.maxTimeoutMs).
			Label(msg(c, "settings.config.maxTimeout", nil)).Width(140)
	})
	if ui.PrimaryButton(c, msg(c, "settings.config.apply", nil)).Clicked() {
		d.applyConfig(server)
	}
}

// configForm are the Config page's editable fields, owned by the UI thread.
// The zero form starts with the resolution's own values as placeholders.
type configForm struct {
	model            string
	defaultAgent     string
	channel          string
	defaultTimeoutMs string
	maxTimeoutMs     string
}

// configDiagnosticRow is one diagnostic for the Config page.
type configDiagnosticRow struct {
	severity, code, message string
}

// configViewState is the fetched redacted resolution the Config page shows.
type configViewState struct {
	revision, scope     string
	model, defaultAgent string
	channel             string
	defaultTimeoutMs    int64
	maxTimeoutMs        int64
	sources             int
	diagnostics         []configDiagnosticRow
	agents              map[string]agentValue
	skills              []string
}

// agentValue is one resolved agent profile's read-only summary.
type agentValue struct {
	model    string
	disabled bool
}

// diagnosticColor maps a severity to its color.
func diagnosticColor(t *ui.Theme, severity string) ui.Color {
	switch severity {
	case "error":
		return t.Danger
	case "warning":
		return t.Warning
	}
	return t.TextMuted
}

// refreshConfig fetches the redacted resolution once per server. The tried
// mark goes on before the fetch leaves, so a repaint during the fetch does
// not start a second one; the view rebuilds the form from the answer on the
// UI thread.
func (d *Desktop) refreshConfig(server *clientcore.ServerCore) {
	serverID := server.ID()
	d.mu.Lock()
	if d.configTried == nil {
		d.configTried = map[string]bool{}
	}
	d.configTried[serverID] = true
	d.mu.Unlock()
	go func() {
		revision, err := server.Connection().Config(context.Background())
		d.onMain(func() {
			d.mu.Lock()
			if err != nil {
				d.configErr = err.Error()
				// Leaving the config page resets the marks; the late answer
				// rebuilds the map instead of writing into the nil one.
				if d.configTried == nil {
					d.configTried = map[string]bool{}
				}
				d.configTried[serverID] = false
				d.mu.Unlock()
				return
			}
			d.configErr = ""
			// The view is built from the revision's fields alone; the page
			// never names the wire type.
			view := &configViewState{
				revision: revision.Revision,
				scope:    string(revision.Scope),
				sources:  len(revision.Sources),
			}
			for _, diagnostic := range revision.Diagnostics {
				view.diagnostics = append(view.diagnostics, configDiagnosticRow{
					severity: string(diagnostic.Severity),
					code:     diagnostic.Code,
					message:  diagnostic.Message,
				})
			}
			for key, into := range map[string]*string{
				"model":         &view.model,
				"defaultAgent":  &view.defaultAgent,
				"updateChannel": &view.channel,
			} {
				if raw, ok := revision.Values[key]; ok {
					_ = json.Unmarshal(raw, into)
				}
			}
			if raw, ok := revision.Values["shell"]; ok {
				var shell any
				if err := json.Unmarshal(raw, &shell); err == nil {
					view.defaultTimeoutMs, view.maxTimeoutMs = shellTimeouts(shell)
				}
			}
			if raw, ok := revision.Values["agents"]; ok {
				var agents any
				if err := json.Unmarshal(raw, &agents); err == nil {
					view.agents = configAgentsOf(agents)
				}
			}
			if raw, ok := revision.Values["skills"]; ok {
				var skills any
				if err := json.Unmarshal(raw, &skills); err == nil {
					view.skills = configSkillsOf(skills)
				}
			}
			d.configDoc = view
			d.configReset = true
			d.mu.Unlock()
		})
	}()
}

// configAgentsOf decodes the redacted agents map for the read-only page.
func configAgentsOf(raw any) map[string]agentValue {
	object, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]agentValue, len(object))
	for id, entry := range object {
		agent, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		value := agentValue{}
		if model, ok := agent["model"].(string); ok {
			value.model = model
		}
		if disabled, ok := agent["disabled"].(bool); ok {
			value.disabled = disabled
		}
		out[id] = value
	}
	return out
}

// configSkillsOf decodes the redacted skills list for the read-only page.
func configSkillsOf(raw any) []string {
	array, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(array))
	for _, entry := range array {
		if text, ok := entry.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

// resetConfigForm rebinds the Config page's form from the fetched
// resolution. It runs on the UI thread only: the worker that fetched the
// resolution leaves configReset set, and the view applies it before the
// fields bind.
func (d *Desktop) resetConfigForm() {
	d.mu.Lock()
	doc := d.configDoc
	d.mu.Unlock()
	if doc == nil {
		return
	}
	form := configForm{
		model:            doc.model,
		defaultAgent:     doc.defaultAgent,
		channel:          "stable",
		defaultTimeoutMs: strconv.FormatInt(doc.defaultTimeoutMs, 10),
		maxTimeoutMs:     strconv.FormatInt(doc.maxTimeoutMs, 10),
	}
	if doc.channel != "" {
		form.channel = doc.channel
	}
	d.configForm = form
}

// shellTimeouts reads the shell timeout values out of a decoded shell
// object.
func shellTimeouts(shell any) (defaultMs, maxMs int64) {
	object, ok := shell.(map[string]any)
	if !ok {
		return 0, 0
	}
	if value, ok := object["defaultTimeoutMs"].(float64); ok {
		defaultMs = int64(value)
	}
	if value, ok := object["maxTimeoutMs"].(float64); ok {
		maxMs = int64(value)
	}
	return defaultMs, maxMs
}

// applyConfig patches the global allowlist with the form's changed values.
// It runs off the UI thread; the result lands under the shell's lock.
func (d *Desktop) applyConfig(server *clientcore.ServerCore) {
	d.mu.Lock()
	form := d.configForm
	doc := d.configDoc
	d.mu.Unlock()
	if doc == nil {
		return
	}
	values := clientkit.ConfigPatchValues{}
	if text := strings.TrimSpace(form.model); text != "" && text != doc.model {
		values.Model = &text
	}
	if text := strings.TrimSpace(form.defaultAgent); text != "" && text != doc.defaultAgent {
		values.DefaultAgent = &text
	}
	if form.channel != "" && form.channel != doc.channel {
		values.UpdateChannel = &form.channel
	}
	if form.defaultTimeoutMs != "" {
		if value, err := strconv.ParseInt(strings.TrimSpace(form.defaultTimeoutMs), 10, 64); err == nil &&
			value != doc.defaultTimeoutMs {
			values.DefaultTimeoutMs = &value
		}
	}
	if form.maxTimeoutMs != "" {
		if value, err := strconv.ParseInt(strings.TrimSpace(form.maxTimeoutMs), 10, 64); err == nil &&
			value != doc.maxTimeoutMs {
			values.MaxTimeoutMs = &value
		}
	}
	if values.Model == nil && values.DefaultAgent == nil && values.UpdateChannel == nil &&
		values.DefaultTimeoutMs == nil && values.MaxTimeoutMs == nil {
		return
	}
	go func() {
		_, err := server.Connection().PatchConfigValues(context.Background(), values)
		d.onMain(func() {
			d.mu.Lock()
			if err != nil {
				d.configErr = err.Error()
				d.configNote = ""
			} else {
				d.configErr = ""
				d.configNote = msgNow("settings.config.applied", nil)
				delete(d.configTried, server.ID())
			}
			d.mu.Unlock()
		})
	}()
}

// aboutSettings is the About & Updates page: the versions this build
// carries, and the release channel the global config follows.
func (d *Desktop) aboutSettings(c *ui.Context) {
	t := c.Theme()
	settingsHeading(c, "settings.cat.about")
	ui.Text(c, msg(c, "settings.about.version", map[string]any{"version": version.Version}))
	if server, _, ok := d.activeServer(); ok {
		meta := server.Connection().Meta()
		ui.Text(c, msg(c, "settings.about.server", map[string]any{
			"server": meta.ServerVersion, "protocol": meta.ProtocolVersion,
		})).TextColor(t.TextMuted).FontSize(12)
	}
	ui.Text(c, msg(c, "settings.about.channel", nil)).Bold().Role(ui.RoleHeading).Level(3)
	d.mu.Lock()
	chosen := ""
	busy := d.configChannelBusy
	if d.configDoc != nil {
		chosen = d.configDoc.channel
	}
	d.mu.Unlock()
	// The selection persists across frames, and a write waits out the one
	// in flight, so a radio click patches once.
	if d.settingsChannel == nil {
		d.settingsChannel = &chosen
	}
	ui.RadioGroup(c, func() {
		ui.Row(c).Gap(12).Children(func() {
			ui.Radio(c, d.settingsChannel, "stable", msg(c, "settings.config.channelStable", nil))
			ui.Radio(c, d.settingsChannel, "beta", msg(c, "settings.config.channelBeta", nil))
		})
	})
	if *d.settingsChannel != chosen && *d.settingsChannel != "" && !busy {
		if server, _, ok := d.activeServer(); ok {
			d.applyChannel(server, *d.settingsChannel)
		}
	}
	settingsNote(c, "settings.about.updates", nil)
}

// applyChannel patches the update channel. It runs off the UI thread.
func (d *Desktop) applyChannel(server *clientcore.ServerCore, channel string) {
	d.mu.Lock()
	d.configChannelBusy = true
	d.mu.Unlock()
	go func() {
		values := clientkit.ConfigPatchValues{UpdateChannel: &channel}
		_, err := server.Connection().PatchConfigValues(context.Background(), values)
		d.onMain(func() {
			d.mu.Lock()
			d.configChannelBusy = false
			if err != nil {
				d.configErr = err.Error()
			} else {
				d.configErr = ""
				d.configNote = msgNow("settings.config.applied", nil)
				delete(d.configTried, server.ID())
			}
			d.mu.Unlock()
		})
	}()
}
