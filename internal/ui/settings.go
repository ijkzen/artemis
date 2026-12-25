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
// returns. Eleven categories in three groups: General, Servers, About &
// Updates; Providers & Models, Agents, Commands, Skills, Permissions, MCP;
// Workspaces and Config. Agents and Commands edit the user's definition
// files; Skills is read-only. The data pages fetch once per server or
// workspace and repaint when the workers land.

// settingsGroups is the Settings page's nav, three titled groups the way the
// reference's settingsPageConfig stacks basics, agentCapabilities and
// dataAndStats. The flat settingsCategories order and every page index
// derive from it. The table lives in clientui, the mobile category list's
// source too.
var settingsGroups = clientui.SettingsGroups

// settingsCategories is the Settings page's category list, in the groups'
// documented order. The nav says each one in the language the app shows.
var settingsCategories = clientui.SettingsCategories()

// settingsIcon and settingsCategoryKey are the shared table's local names.
func settingsIcon(category string) *ui.SVG { return clientui.SettingsCategoryIcon(category) }

func settingsCategoryKey(category string) string { return clientui.SettingsCategoryKey(category) }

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

// relayTokenMask stands in for the write-only token in the read-only form.
const relayTokenMask = "••••••••"

// relayForm is the relay dialog's edit draft. token holds only what the user
// types in edit state and is empty outside edit; the read-only summary draws
// relayTokenMask directly and never stores it in the draft. Memory-only.
type relayForm struct {
	url     string
	relayID string
	token   string
}

// ready reports whether edit state has everything Apply needs. When the
// server already has a relay configured, a blank token keeps its stored token.
func (f *relayForm) ready(configured bool) bool {
	return strings.TrimSpace(f.url) != "" &&
		strings.TrimSpace(f.relayID) != "" &&
		(configured || strings.TrimSpace(f.token) != "")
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
// The frame follows the reference's: a 268-DIP nav on the page wash, the
// detail pane framed in a 12px-cornered panel of its own, and the reading
// column capped at 896 inside it. It runs under viewMu, which the caller
// holds.
func (d *Desktop) settingsPage(c *ui.Context) {
	c.SetTheme(d.themeFor(c))
	t := c.Theme()
	ui.Row(c).Fill().Background(clientui.SettingsBackdrop(t)).Children(func() {
		// The navigation column keeps the reference aside's stack: the
		// back row, the search entry, then the category groups.
		ui.Column(c.Key("settings-nav")).Width(clientui.SettingsNavWidth).FillHeight().
			Role(ui.RoleList).Label(msg(c, "settings.title", nil)).
			Gap(clientui.SettingsNavRowToRow).Children(func() {
			// A hidden title bar leaves the traffic lights over the
			// navigation's top edge, so the band that keeps the sidebar's
			// first row clear of them keeps the page's too.
			if c.TitleBar().Height > 0 {
				ui.Row(c).Height(headerHeight).FillWidth().DragWindow()
			}
			// The wrap's bottom edge is open: the nav column's 16-DIP gap is
			// the whole back-to-search distance (the reference's pb-3 plus
			// the button's m-1).
			ui.Column(c).Padding(12, 12, 0, 12).Children(func() {
				back := clientui.SettingsBackRow(c, "settings-back", msg(c, "settings.back", nil))
				if back.Clicked() {
					d.closeSettings()
				}
			})
			ui.Row(c).Padding(0, 12, 12, 12).Children(func() {
				search := clientui.SettingsSearchEntry(c, "settings-search", msg(c, "settings.search", nil))
				if search.Clicked() {
					d.mu.Lock()
					d.settingsSearchOpen = true
					d.settingsSearchFocus = true
					d.mu.Unlock()
				}
			})
			ui.Scroll(c).Grow(1).MinHeight(0).Children(func() {
				ui.Column(c).Padding(0, 8, 12, 8).Gap(clientui.SettingsNavGroupGap).Children(func() {
					for _, group := range settingsGroups {
						group := group
						clientui.SettingsNavGroup(c, msg(c, group.TitleKey, nil), func() {
							for _, category := range group.Categories {
								category, i := category, settingsPage(category)
								row := clientui.SettingsNavItem(c, "settings-nav-"+category,
									msg(c, settingsCategoryKey(category), nil),
									d.settingsNav == i, settingsIcon(category))
								if row.Clicked() {
									d.settingsNav = i
									// A page re-entry refetches its data: the marks go
									// off, so the next build starts the workers again. A
									// failed fetch keeps its error until then, and no
									// page refetches itself every frame.
									d.refetchSettingsPage(i)
								}
							}
						})
					}
				})
			})
		})
		// The pane sits framed on the wash, one inset away from the window's
		// trailing edges, its top bar the 48-DIP drag band a second-level
		// page fills with its breadcrumb.
		ui.Column(c).Grow(1).FillHeight().
			Padding(clientui.SettingsPanelInset, clientui.SettingsPanelInset,
				clientui.SettingsPanelInset, 0).Children(func() {
			panel := ui.Column(c).Grow(1).FillHeight().Radius(clientui.SettingsPanelRadius).
				BorderWidth(1).BorderColor(t.Border).Background(t.Background)
			panel.Children(func() {
				ui.Row(c).Height(clientui.SettingsSectionBarHeight).FillWidth().DragWindow().
					Padding(0, 8).AlignItems(ui.Center).Children(func() {
					if d.settingsNav == settingsPage("providers") {
						d.providersBar(c)
					} else if d.settingsNav == settingsPage("mcp") && d.mcpFormOpen {
						d.mcpFormBar(c)
					}
				})
				if d.settingsNav == settingsPage("providers") {
					d.providersPage(c)
					return
				}
				ui.Scroll(c).Grow(1).Children(func() {
					// The reading column runs centered, capped at 896, its
					// blocks 32 apart under the 32 gap the header leaves.
					ui.Column(c).FillWidth().MaxWidth(clientui.SettingsContentMaxWidth).
						AlignSelf(ui.Center).Padding(0, clientui.SettingsContentInsetX,
						clientui.SettingsContentInsetY, clientui.SettingsContentInsetX).
						Gap(clientui.SettingsBlockGap).Justify(ui.Start).Children(func() {
						category := settingsCategories[d.settingsNav]
						if category == "mcp" && d.mcpFormOpen {
							// The form view is a second-level page: the
							// breadcrumb rides the top bar and the content
							// starts at the form's own title, the reference
							// hiding the section heading behind the crumb.
							d.mcpFormPage(c)
							return
						}
						ui.Column(c).FillWidth().Gap(clientui.SettingsTitleToIntro).Children(func() {
							clientui.SettingsTitle(c, msg(c, settingsCategoryKey(category), nil))
							// The MCP page carries no intro line, as the
							// reference's does not.
							if intro := msg(c, "settings.intro."+category, nil); intro != "" && category != "mcp" {
								clientui.SettingsIntro(c, intro)
							}
						})
						ui.Column(c).FillWidth().Gap(clientui.SettingsCardGap).Children(func() {
							switch category {
							case "general":
								d.generalSettings(c)
							case "servers":
								d.serversSettings(c)
							case "workspaces":
								d.workspacesSettings(c)
							case "agents":
								d.agentsSettings(c)
							case "commands":
								d.commandsSettings(c)
							case "skills":
								d.skillsSettings(c)
							case "permissions":
								d.permissionsSettings(c)
							case "config":
								d.configSettings(c)
							case "mcp":
								d.mcpSettings(c)
							case "about":
								d.aboutSettings(c)
							}
						})
					})
				})
			})
		})
		d.providerDialogs(c)
		d.agentsDialogs(c)
		d.commandsDialogs(c)
		d.skillsDialogs(c)
		d.mcpDialogs(c)
		if d.settingsNav == settingsPage("servers") {
			d.serversDialogs(c)
		}
		d.settingsSearchDialog(c)
	})
}

// settingsSearchDialog renders the settings search overlay while it is open:
// one 576-DIP dialog with a query field and the settings the query matches,
// the reference's own behavior. Picking one lands on its page with the
// exact row highlighted for two seconds, and closes the dialog. An empty
// query lists the categories.
func (d *Desktop) settingsSearchDialog(c *ui.Context) {
	if !d.settingsSearchOpen {
		return
	}
	panel, dismissed := clientui.Modal(c, "settings-search", d.settingsSearchOpen, func() {
		t := c.Theme()
		_, height := c.Size()
		ui.Column(c).FillWidth().Gap(clientui.Space8).Children(func() {
			field := clientui.SearchField(c, clientui.SearchFieldOptions{
				Key:   "settings-search-query",
				Query: &d.settingsSearchQuery,
				Label: msg(c, "settings.search", nil),
			})
			if d.settingsSearchFocus {
				field.AutoFocus()
				d.settingsSearchFocus = false
			}
			results := d.settingsSearchMatches(c)
			ui.Scroll(c).MaxHeight(height * 55 / 100).Children(func() {
				ui.Column(c).FillWidth().Gap(clientui.SettingsNavRowGap).Children(func() {
					if len(results) == 0 {
						if strings.TrimSpace(d.settingsSearchQuery) != "" {
							ui.Text(c, msg(c, "settings.search.empty", nil)).
								FontSize(clientui.SettingsIntroSize).TextColor(t.TextMuted).
								Padding(32, 16)
							return
						}
						for _, category := range settingsCategories {
							category := category
							row := clientui.SettingsNavItem(c, "settings-search-"+category,
								msg(c, settingsCategoryKey(category), nil), false, settingsIcon(category))
							if row.Clicked() {
								d.startJump(category, "")
							}
						}
						return
					}
					for _, hit := range results {
						hit := hit
						settingsItemRow(c, hit, func() {
							d.startJump(hit.Category, hit.Key)
						})
					}
				})
			})
		})
	})
	panel.Width(clientui.SettingsSearchDialogWidth).Label(msg(c, "settings.search", nil))
	if dismissed {
		d.settingsSearchOpen = false
	}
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
	case "agents":
		d.mu.Lock()
		d.agentTried = nil
		d.agentErr = ""
		d.mu.Unlock()
	case "commands":
		d.mu.Lock()
		d.commandTried = nil
		d.commandErr = ""
		d.mu.Unlock()
	case "config":
		d.mu.Lock()
		d.configTried = nil
		d.mu.Unlock()
	case "about":
		d.mu.Lock()
		d.configTried = nil
		d.configErr = ""
		d.mu.Unlock()
	case "skills":
		d.mu.Lock()
		d.skillTried = nil
		d.skillErr = ""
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

// settingsValueText is a row's read-only value in the control column.
func settingsValueText(c *ui.Context, text string) {
	ui.Text(c, text).FontSize(clientui.SettingsIntroSize).SingleLine()
}

// generalSettings is the General page's blocks: the appearance and language
// picks, then the notification switch. The managed server's identity lives
// on the Servers page, and the accessibility note stays a system concern —
// neither is a setting here.
func (d *Desktop) generalSettings(c *ui.Context) {
	d.mu.Lock()
	appearance := d.prefs.Appearance
	d.mu.Unlock()
	// The selection lives in a shell field, so it persists across frames and
	// a change is written once, not once per frame.
	if d.settingsTheme == nil {
		d.settingsTheme = &appearance
	}
	clientui.SettingsCard(c, func() {
		appearanceRow := clientui.SettingsRow(c, msg(c, "settings.appearance", nil), clientui.SettingsRowOptions{
			Description:  msg(c, "settings.appearance.hint", nil),
			ControlWidth: clientui.SettingsRowControlWide,
			Highlight:    d.jumpActive("general.appearance"),
			Control: func() {
				themeItems := []clientui.SettingsSelectItem{
					{Value: appearanceSystem, Label: msg(c, "settings.appearance.system", nil), Icon: icons.Monitor},
					{Value: appearanceLight, Label: msg(c, "settings.appearance.light", nil), Icon: icons.Sun},
					{Value: appearanceDark, Label: msg(c, "settings.appearance.dark", nil), Icon: icons.Moon},
				}
				clientui.SettingsSelect(c, "settings-theme-select", &d.settingsThemeSelectOpen,
					clientui.SettingsSelectWidth, *d.settingsTheme, themeItems, func(choice string) {
						*d.settingsTheme = choice
					})
			},
		})
		d.jumpScroll(appearanceRow, "general.appearance")
		languageRow := clientui.SettingsRow(c, msg(c, "settings.language", nil), clientui.SettingsRowOptions{
			TopDivider:   true,
			Description:  msg(c, "settings.language.restart", nil),
			ControlWidth: clientui.SettingsRowControlWide,
			Highlight:    d.jumpActive("general.language"),
			Control: func() {
				d.mu.Lock()
				chosen := ""
				if d.win != nil {
					// ChosenLocale waits for the main thread when called off it;
					// the view runs on it once the app is up.
					chosen = mygo.App.ChosenLocale()
				}
				d.mu.Unlock()
				if d.settingsLocale == nil {
					d.settingsLocale = &chosen
				}
				localeItems := []clientui.SettingsSelectItem{
					{Value: "", Label: msg(c, "settings.language.system", nil)},
					{Value: "en", Label: "English"},
					{Value: "zh-Hans", Label: "简体中文"},
				}
				clientui.SettingsSelect(c, "settings-locale-select", &d.settingsLocaleSelectOpen,
					clientui.SettingsSelectWidth, *d.settingsLocale, localeItems, func(choice string) {
						*d.settingsLocale = choice
					})
			},
		})
		d.jumpScroll(languageRow, "general.language")
	})
	if *d.settingsTheme != appearance {
		d.setAppearance(*d.settingsTheme)
	}
	if d.settingsLocale != nil && d.win != nil && *d.settingsLocale != mygo.App.ChosenLocale() {
		mygo.App.SetLocale(*d.settingsLocale)
	}
	d.mu.Lock()
	enabled := d.prefs.Notifications
	d.mu.Unlock()
	clientui.SettingsCard(c, func() {
		notificationsRow := clientui.SettingsRow(c, msg(c, "settings.notifications.enable", nil), clientui.SettingsRowOptions{
			Description: msg(c, "settings.notifications.tray", nil),
			Highlight:   d.jumpActive("general.notifications"),
			Control: func() {
				on := enabled
				clientui.Switch(c, &on)
				if on != enabled {
					d.setNotifications(on)
				}
			},
		})
		d.jumpScroll(notificationsRow, "general.notifications")
	})
}

// configSettings is the Config page's blocks: the redacted resolution's
// diagnostics and sources, and the narrow global allowlist. Every editable
// field saves itself — Enter or leaving the field patches the value, the
// reference's two commit gestures; the page carries no Apply button.
func (d *Desktop) configSettings(c *ui.Context) {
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
	// A fixed-height status slot: the commit result arrives off-thread,
	// and inserting or clearing its line must never push the fields below
	// it up or down while the user is clicking another control.
	ui.Column(c).Height(c.Theme().Space(7)).FillWidth().Children(func() {
		if err != "" {
			settingsError(c, err)
		} else if note != "" {
			settingsSuccess(c, note)
		}
	})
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
	if revision := server.ConfigRevision(); revision != "" && revision != doc.revision && d.settingsFocus == "" {
		// An external config change — another client's edit — refetches the
		// open page; this client's own patches refetch through their action
		// paths, and a focused field keeps its draft.
		d.refreshConfig(server)
	}
	d.mu.Lock()
	reset := d.configReset
	d.configReset = false
	d.mu.Unlock()
	if reset {
		d.resetConfigForm()
	}

	clientui.SettingsCard(c, func() {
		clientui.SettingsRow(c, msg(c, "settings.config.revision", nil),
			clientui.SettingsRowOptions{Control: func() { settingsValueText(c, doc.revision) }})
		clientui.SettingsRow(c, msg(c, "settings.config.scope", nil),
			clientui.SettingsRowOptions{TopDivider: true, Control: func() { settingsValueText(c, doc.scope) }})
		clientui.SettingsRow(c, msg(c, "settings.config.sourcesLabel", nil),
			clientui.SettingsRowOptions{TopDivider: true, Control: func() { settingsValueText(c, itoa(doc.sources)) }})
	})

	if len(doc.diagnostics) == 0 {
		clientui.SettingsCard(c, func() {
			clientui.SettingsRow(c, msg(c, "settings.config.diagnostics", nil), clientui.SettingsRowOptions{
				Description: msg(c, "settings.config.diagnosticsNone", nil),
			})
		})
	} else {
		clientui.SettingsCard(c, func() {
			clientui.SettingsRow(c, msg(c, "settings.config.diagnostics", nil), clientui.SettingsRowOptions{
				Detail: func() {
					t := c.Theme()
					ui.Column(c).FillWidth().Gap(clientui.Space8).Children(func() {
						for i, diagnostic := range doc.diagnostics {
							i, diagnostic := i, diagnostic
							ui.Row(c.Key("diag-" + itoa(i))).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
								ui.Text(c, diagnostic.severity).FontSize(12).TextColor(diagnosticColor(t, diagnostic.severity))
								ui.Text(c, diagnostic.code).FontSize(12)
								ui.Text(c, diagnostic.message).FontSize(12).TextColor(t.TextMuted)
							})
						}
					})
				},
			})
		})
	}

	clientui.SettingsCard(c, func() {
		modelRow := clientui.SettingsRow(c, msg(c, "settings.config.model", nil), clientui.SettingsRowOptions{
			Description: msg(c, "settings.config.allowlist", nil),
			Highlight:   d.jumpActive("config.model"),
			Control: func() {
				input := ui.TextInput(c.Key("cfg-model"), &d.configForm.model).
					Label(msg(c, "settings.config.model", nil)).Placeholder(doc.model).FillWidth()
				lost := d.settingsFieldLostFocus("cfg-model", input.Focused())
				if input.Submitted() || lost {
					d.patchConfigField(server, configKeyModel, doc, func(text string) clientkit.ConfigPatchValues {
						return clientkit.ConfigPatchValues{Model: &text}
					}, strings.TrimSpace(d.configForm.model), doc.model)
				}
			},
		})
		d.jumpScroll(modelRow, "config.model")
		agentRow := clientui.SettingsRow(c, msg(c, "settings.config.defaultAgent", nil), clientui.SettingsRowOptions{
			TopDivider: true,
			Highlight:  d.jumpActive("config.defaultAgent"),
			Control: func() {
				input := ui.TextInput(c.Key("cfg-agent"), &d.configForm.defaultAgent).
					Label(msg(c, "settings.config.defaultAgent", nil)).Placeholder(doc.defaultAgent).FillWidth()
				lost := d.settingsFieldLostFocus("cfg-agent", input.Focused())
				if input.Submitted() || lost {
					d.patchConfigField(server, configKeyDefaultAgent, doc, func(text string) clientkit.ConfigPatchValues {
						return clientkit.ConfigPatchValues{DefaultAgent: &text}
					}, strings.TrimSpace(d.configForm.defaultAgent), doc.defaultAgent)
				}
			},
		})
		d.jumpScroll(agentRow, "config.defaultAgent")
		channelRow := clientui.SettingsRow(c, msg(c, "settings.config.updateChannel", nil), clientui.SettingsRowOptions{
			TopDivider:   true,
			ControlWidth: clientui.SettingsRowControlWide,
			Highlight:    d.jumpActive("config.channel"),
			Control: func() {
				channelItems := []clientui.SettingsSelectItem{
					{Value: "stable", Label: msg(c, "settings.config.channelStable", nil)},
					{Value: "beta", Label: msg(c, "settings.config.channelBeta", nil)},
				}
				clientui.SettingsSelect(c, "cfg-channel", &d.settingsChannelSelectOpen,
					clientui.SettingsSelectWidth, d.configForm.channel, channelItems, func(choice string) {
						d.configForm.channel = choice
						if doc != nil && choice != doc.channel {
							d.patchConfigValues(server, clientkit.ConfigPatchValues{UpdateChannel: &choice})
						}
					})
			},
		})
		d.jumpScroll(channelRow, "config.channel")
		defaultTimeoutRow := clientui.SettingsRow(c, msg(c, "settings.config.defaultTimeout", nil), clientui.SettingsRowOptions{
			TopDivider:  true,
			Description: msg(c, "settings.config.shellTimeouts", nil),
			Highlight:   d.jumpActive("config.defaultTimeout"),
			Control: func() {
				input := ui.TextInput(c.Key("cfg-timeout-default"), &d.configForm.defaultTimeoutMs).
					Label(msg(c, "settings.config.defaultTimeout", nil)).FillWidth()
				lost := d.settingsFieldLostFocus("cfg-timeout-default", input.Focused())
				if input.Submitted() || lost {
					d.patchConfigTimeout(server, doc, true, d.configForm.defaultTimeoutMs, doc.defaultTimeoutMs)
				}
			},
		})
		d.jumpScroll(defaultTimeoutRow, "config.defaultTimeout")
		maxTimeoutRow := clientui.SettingsRow(c, msg(c, "settings.config.maxTimeout", nil), clientui.SettingsRowOptions{
			TopDivider: true,
			Highlight:  d.jumpActive("config.maxTimeout"),
			Control: func() {
				input := ui.TextInput(c.Key("cfg-timeout-max"), &d.configForm.maxTimeoutMs).
					Label(msg(c, "settings.config.maxTimeout", nil)).FillWidth()
				lost := d.settingsFieldLostFocus("cfg-timeout-max", input.Focused())
				if input.Submitted() || lost {
					d.patchConfigTimeout(server, doc, false, d.configForm.maxTimeoutMs, doc.maxTimeoutMs)
				}
			},
		})
		d.jumpScroll(maxTimeoutRow, "config.maxTimeout")
	})
}

const (
	configKeyModel        = "model"
	configKeyDefaultAgent = "defaultAgent"
	configKeyDefTimeoutMs = "defaultTimeoutMs"
	configKeyMaxTimeoutMs = "maxTimeoutMs"
)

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
	serverID            string
	revision, scope     string
	model, defaultAgent string
	channel             string
	defaultTimeoutMs    int64
	maxTimeoutMs        int64
	sources             int
	diagnostics         []configDiagnosticRow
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
	d.configFetchSeq++
	seq := d.configFetchSeq
	pendingSnapshot := make(map[string]string, len(d.configPending))
	for key, value := range d.configPending {
		pendingSnapshot[key] = value
	}
	d.mu.Unlock()
	go func() {
		revision, err := server.Connection().Config(context.Background())
		d.onMain(func() {
			d.mu.Lock()
			// Never apply an older response over one already applied (two
			// overlapping refetches can finish out of order and roll the
			// form back); a lone late answer after leaving the page still
			// lands, as before.
			if seq < d.configAppliedSeq {
				d.mu.Unlock()
				return
			}
			d.configAppliedSeq = seq
			if err != nil {
				d.configErr = err.Error()
				// Leaving the config page resets the marks; the late answer
				// rebuilds the map instead of writing into the nil one.
				if d.configTried == nil {
					d.configTried = map[string]bool{}
				}
				d.configTried[serverID] = false
				d.clearConfigPendingLocked(pendingSnapshot)

				d.mu.Unlock()
				return
			}
			d.configErr = ""
			// The view is built from the revision's fields alone; the page
			// never names the wire type.
			view := &configViewState{
				serverID: serverID,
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
				configKeyModel:        &view.model,
				configKeyDefaultAgent: &view.defaultAgent,
				"updateChannel":       &view.channel,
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
			d.configDoc = view
			d.configReset = true
			// Writes captured when this GET left are reflected in (or
			// superseded by) the fresh resolution; drop their dedupe marks.
			// A write made after this GET started carries a different
			// pending value or is cleared on its own later refetch.
			d.clearConfigPendingLocked(pendingSnapshot)

			d.mu.Unlock()
		})
	}()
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

// patchConfigValues patches the global allowlist off-thread; the result
// lands under the shell's lock as the page's note or error.
func (d *Desktop) patchConfigValues(server *clientcore.ServerCore, values clientkit.ConfigPatchValues) {
	d.patchConfigValuesKey(server, "", values)
}

// patchConfigValuesKey is patchConfigValues for one tracked field key:
// failures release its pending marker so the next commit can retry, while
// successes keep the marker until a fresh config GET clears it — so an
// Enter commit followed immediately by the focus loss Enter causes cannot
// send a second identical PATCH against a stale doc baseline.
func (d *Desktop) patchConfigValuesKey(server *clientcore.ServerCore, key string, values clientkit.ConfigPatchValues) {
	go func() {
		_, err := server.Connection().PatchConfigValues(context.Background(), values)
		d.onMain(func() {
			d.mu.Lock()
			if err != nil {
				d.configErr = err.Error()
				d.configNote = ""
				if key != "" && d.configPending != nil {
					delete(d.configPending, key)
				}
			} else {
				d.configErr = ""
				d.configNote = msgNow("settings.config.applied", nil)
				delete(d.configTried, server.ID())
			}
			d.mu.Unlock()
			if err == nil {
				d.refreshConfigValues()
			}
		})
	}()
}

// claimConfigPending records an in-flight field value, returning false
// when that exact value is already awaiting confirmation.
func (d *Desktop) claimConfigPending(key, value string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.configPending[key] == value {
		return false
	}
	if d.configPending == nil {
		d.configPending = map[string]string{}
	}
	d.configPending[key] = value
	return true
}

// clearConfigPendingLocked drops the snapshot's pending marks once a
// matching fresh resolution has arrived. The caller holds d.mu.
func (d *Desktop) clearConfigPendingLocked(snapshot map[string]string) {
	for key, value := range snapshot {
		if d.configPending[key] == value {
			delete(d.configPending, key)
		}
	}
}

// patchConfigField patches one allowlist text value when the field commits:
// a changed, non-empty value not already awaiting confirmation.
func (d *Desktop) patchConfigField(server *clientcore.ServerCore, key string, doc *configViewState,
	values func(string) clientkit.ConfigPatchValues, text, current string) {
	if text == "" || text == current || doc == nil || !d.claimConfigPending(key, text) {
		return
	}
	d.patchConfigValuesKey(server, key, values(text))
}

// patchConfigTimeout patches one shell timeout when its field commits; a
// value that does not parse or is already being committed never leaves twice.
func (d *Desktop) patchConfigTimeout(server *clientcore.ServerCore, doc *configViewState, defaultOne bool, text string, current int64) {
	if doc == nil {
		return
	}
	value, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
	if err != nil || value == current {
		return
	}
	key := configKeyDefTimeoutMs
	values := clientkit.ConfigPatchValues{}
	if defaultOne {
		values.DefaultTimeoutMs = &value
	} else {
		key = configKeyMaxTimeoutMs
		values.MaxTimeoutMs = &value
	}
	if !d.claimConfigPending(key, strconv.FormatInt(value, 10)) {
		return
	}
	d.patchConfigValuesKey(server, key, values)
}

// aboutSettings is the About & Updates page's blocks: the versions this
// build carries, and the release channel the global config resolves. The
// channel is read-only here; editing lives in one place on the Config page,
// reached through the jump button (search jumps straight there too).
func (d *Desktop) aboutSettings(c *ui.Context) {
	clientui.SettingsCard(c, func() {
		versionRow := clientui.SettingsRow(c, msg(c, "settings.about.versionLabel", nil),
			clientui.SettingsRowOptions{
				Highlight: d.jumpActive("about.version"),
				Control:   func() { settingsValueText(c, version.Version) },
			})
		d.jumpScroll(versionRow, "about.version")
		if server, _, ok := d.activeServer(); ok {
			meta := server.Connection().Meta()
			clientui.SettingsRow(c, msg(c, "settings.about.serverLabel", nil), clientui.SettingsRowOptions{
				TopDivider: true, Control: func() { settingsValueText(c, meta.ServerVersion) }})
			clientui.SettingsRow(c, msg(c, "settings.about.protocolLabel", nil), clientui.SettingsRowOptions{
				TopDivider: true, Control: func() { settingsValueText(c, meta.ProtocolVersion) }})
		}
	})

	server, _, serverOK := d.activeServer()
	serverID := ""
	if serverOK {
		serverID = server.ID()
	}
	d.mu.Lock()
	tried := d.configTried[serverID]
	configErr := d.configErr
	doc := d.configDoc
	d.mu.Unlock()
	// Fetch once per visit while there is no error on screen: on failure the
	// error block's Retry (or leaving and returning) starts the next fetch,
	// never a loop under the frame.
	if serverOK && !tried && configErr == "" {
		d.refreshConfig(server)
	}

	channelLabel := "…"
	if configErr != "" {
		channelLabel = "—"
	}
	if doc != nil && doc.serverID == serverID && doc.channel != "" {
		switch doc.channel {
		case "stable":
			channelLabel = msg(c, "settings.config.channelStable", nil)
		case "beta":
			channelLabel = msg(c, "settings.config.channelBeta", nil)
		default:
			channelLabel = doc.channel
		}
	}

	rows := clientui.SettingsRowOptions{
		Description:  msg(c, "settings.about.updates", nil),
		ControlWidth: clientui.SettingsRowControlWide,
		Control: func() {
			settingsValueText(c, channelLabel)
			if ui.Button(c.Key("about-change-channel"), msg(c, "settings.about.changeChannel", nil)).Clicked() {
				d.startJump("config", "config.channel")
			}
		},
	}
	if configErr != "" {
		rows.Detail = func() {
			ui.Row(c).FillWidth().Gap(clientui.Space8).AlignItems(ui.Center).Children(func() {
				ui.Column(c).Grow(1).Children(func() { settingsError(c, configErr) })
				if serverOK {
					if ui.Button(c.Key("about-channel-retry"), msg(c, "settings.providers.retry", nil)).Clicked() {
						d.mu.Lock()
						d.configErr = ""
						d.mu.Unlock()
						d.refreshConfig(server)
					}
				}
			})
		}
	}
	clientui.SettingsCard(c, func() {
		clientui.SettingsRow(c, msg(c, "settings.about.channel", nil), rows)
	})
}
