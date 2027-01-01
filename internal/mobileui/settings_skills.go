package mobileui

import (
	"context"
	"regexp"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The Skills page: one scope at a time behind the scope select, the
// diagnostics banner, and the create form that replaces the listing in
// place. The row's tap opens the detail sheet; a managed skill toggles and
// deletes from its row.

// skillNamePattern shapes a skill's name, the server's rule mirrored.
var skillNamePattern = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// mobileSkillView is one skill for the page.
type mobileSkillView struct {
	id          string
	name        string
	description string
	scope       string
	source      string
	path        string
	enabled     bool
}

// writable reports whether the skill is a definition file in a skills root
// the server manages: the compatibility directories are read in place and
// the configuration's skills list owns its entries, so neither is togglable
// or deletable from here.
func (s mobileSkillView) writable() bool {
	return s.source == "file"
}

// mobileSkillDiagnostic is one listing finding, the banner's entry.
type mobileSkillDiagnostic struct {
	severity string
	code     string
	message  string
	path     string
}

// mobileSkillCreateForm is the create form's fields, owned by the UI thread.
type mobileSkillCreateForm struct {
	name        string
	description string
	body        string
}

// valid reports whether the draft may leave the form, by the server's name
// rules.
func (f mobileSkillCreateForm) valid() bool {
	length := len([]rune(strings.TrimSpace(f.name)))
	return length >= 3 && length <= 50 && skillNamePattern.MatchString(strings.TrimSpace(f.name)) &&
		strings.TrimSpace(f.description) != "" && strings.TrimSpace(f.body) != ""
}

// skillsSettingsPage is the Skills category's page.
func (m *Mobile) skillsListView(c *ui.Context) {
	t := c.Theme()
	server, _, ok := m.activeServer()
	if !ok {
		ui.Column(c.Key("settings-skills")).Fill().Background(t.Background).Children(func() {
			m.settingsPageBar(c, "skills", nil)
			m.settingsNotePage(c, "skills", "settings.servers.none")
		})
		return
	}
	workspace, hasWorkspace := m.settingsWorkspace(server)
	listKey := m.mobileDefListKey(workspace, "skills")
	if !hasWorkspace {
		ui.Column(c.Key("settings-skills")).Fill().Background(t.Background).Children(func() {
			m.settingsPageBar(c, "skills", nil)
			m.settingsNotePage(c, "skills", "settings.servers.none")
		})
		return
	}
	if m.skillScope == "" {
		m.skillScope = "user"
	}
	m.mu.Lock()
	list := m.skillList[listKey]
	diagnostics := m.skillDiagnostics
	skillsErr := m.skillErr
	scope := m.skillScope
	m.mu.Unlock()
	if skillsErr != "" {
		m.skillsErrorBanner(c, skillsErr)
	}
	search := strings.ToLower(strings.TrimSpace(m.skillSearch))
	filtered := make([]mobileSkillView, 0, len(list))
	for _, skill := range list {
		if scope == "user" && skill.scope != "global" {
			continue
		}
		if scope == "project" && skill.scope != "project" {
			continue
		}
		if search != "" &&
			!strings.Contains(strings.ToLower(skill.name), search) &&
			!strings.Contains(strings.ToLower(skill.description), search) {
			continue
		}
		filtered = append(filtered, skill)
	}
	newLabel := msg(c, "settings.skills.new", nil)
	refreshLabel := msg(c, "settings.skills.refresh", nil)
	ui.Column(c.Key("settings-skills")).Fill().Background(t.Background).Children(func() {
		m.settingsPageBar(c, "skills", func() {
			if clientui.QuietIcon(c, "skills-refresh", refreshLabel, refreshLabel, icons.RefreshCw,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.mu.Lock()
				clientcore.ResetFetchGate(&m.skillTried, listKey)
				m.mu.Unlock()
			}
			if clientui.QuietIcon(c, "skills-new", newLabel, newLabel, icons.Plus,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.openSkillForm()
			}
		})
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).Padding(4, 16, 24, 16).Gap(16).FillWidth().Children(func() {
				m.settingsIntro(c, "skills")
				if len(diagnostics) > 0 {
					m.skillsDiagnosticsBanner(c, diagnostics)
				}
				// The scope select — the workspace choice reads the
				// workspace's name, so the page always names the project it
				// shows — over the search field.
				clientui.SettingsSelectTouch(c, clientui.SettingsSelectOptions{
					Key: "skill-scope", Open: &m.skillSelectOpen,
					Value: m.skillScopeLabel(c, server, workspace, scope),
					Items: m.skillScopeItems(c, server, workspace),
					OnPick: func(choice string) {
						m.mu.Lock()
						m.skillScope = choice
						m.mu.Unlock()
					},
				})
				clientui.SearchField(c, clientui.SearchFieldOptions{
					Key:         "skill-search",
					Query:       &m.skillSearch,
					Label:       msg(c, "settings.skills.searchPlaceholder", nil),
					Placeholder: msg(c, "settings.skills.searchPlaceholder", nil),
					Density:     clientui.DensityComfortable,
				})
				m.mobileProjectRootSelector(c, server, workspace, "skills")
				ui.Text(c, msg(c, "settings.skills.count", map[string]any{"count": len(filtered)})).
					FontSize(13).TextColor(t.TextMuted)
				switch {
				case search != "" && len(filtered) == 0:
					m.skillsDashedState(c, func() {
						ui.Text(c, msg(c, "settings.skills.searchEmpty", nil)).
							FontSize(14).TextColor(t.TextMuted)
					})
				case len(filtered) == 0:
					m.skillsDashedState(c, func() {
						ui.Column(c).AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
							ui.Text(c, msg(c, "settings.skills.emptyTitle", nil)).FontWeight(600)
							ui.Text(c, msg(c, "settings.skills.emptyDescription", nil)).
								FontSize(13).TextColor(t.TextMuted)
							if ui.Button(c, msg(c, "settings.skills.emptyCreate", nil)).
								Height(44).Padding(0, 12).Clicked() {
								m.openSkillForm()
							}
						})
					})
				default:
					clientui.SettingsListCard(c, func() {
						for i, skill := range filtered {
							skill := skill
							clientui.SettingsListRow(c, clientui.SettingsListRowOptions{TopDivider: i > 0}, func() {
								m.skillRow(c, server, workspace, skill)
							})
						}
					})
				}
			})
		})
	})
	m.refreshSkillDefinitions(server, workspace)
}

// settingsNotePage is a page whose server data cannot load: the muted note
// under the intro.
func (m *Mobile) settingsNotePage(c *ui.Context, category, key string) {
	ui.Scroll(c).Grow(1).FillWidth().Children(func() {
		ui.Column(c).Padding(4, 16, 24, 16).Gap(16).FillWidth().Children(func() {
			m.settingsIntro(c, category)
			ui.Text(c, msg(c, key, nil)).TextColor(c.Theme().TextMuted)
		})
	})
}

// skillWorkspaceName names the workspace the page reads, the label the scope
// select shows for the project choice and the detail sheet shows for a
// project skill's scope.
func (m *Mobile) skillWorkspaceName(c *ui.Context, server *clientcore.ServerCore, workspace string) string {
	for _, entry := range server.Workspaces() {
		if string(entry.ID) == workspace && entry.Name != "" {
			return entry.Name
		}
	}
	return msg(c, "settings.skills.scopeProject", nil)
}

// skillScopeLabel names a scope choice the way the scope select shows it.
func (m *Mobile) skillScopeLabel(c *ui.Context, server *clientcore.ServerCore, workspace, scope string) string {
	if scope == "project" {
		return m.skillWorkspaceName(c, server, workspace)
	}
	return msg(c, "settings.skills.scopeUser", nil)
}

// skillScopeItems is the scope select's two entries; the project choice
// reads the workspace's name.
func (m *Mobile) skillScopeItems(c *ui.Context, server *clientcore.ServerCore, workspace string) []clientui.SettingsSelectItem {
	return []clientui.SettingsSelectItem{
		{Value: "user", Label: msg(c, "settings.skills.scopeUser", nil)},
		{Value: "project", Label: m.skillWorkspaceName(c, server, workspace)},
	}
}

// skillsErrorBanner is the page's rounded error banner.
func (m *Mobile) skillsErrorBanner(c *ui.Context, text string) {
	t := c.Theme()
	banner := ui.Column(c).FillWidth().Radius(10).
		BorderWidth(1).BorderColor(t.Danger.Alpha(0.3)).
		Background(t.Danger.Alpha(0.1)).Padding(8, 12)
	banner.Children(func() {
		ui.Text(c, text).FontSize(14).TextColor(t.Danger)
	})
	banner.Role(ui.RoleAlert).Label(text)
}

// skillsDiagnosticsBanner is the amber collapsible findings banner: the
// summary row opens the per-finding list, as the reference's does.
// designlint:allow font-size-scale: 诊断徽章 10 号=参考 SkillsSection.tsx:769 text-ui-xs（14px−4px）原值；2026-12-23 确认
func (m *Mobile) skillsDiagnosticsBanner(c *ui.Context, diagnostics []mobileSkillDiagnostic) {
	t := c.Theme()
	errors, warnings := 0, 0
	for _, diagnostic := range diagnostics {
		if diagnostic.severity == "error" {
			errors++
			continue
		}
		warnings++
	}
	summary := msg(c, "settings.skills.diagnosticSummary",
		map[string]any{"errors": errors, "warnings": warnings})
	banner := ui.Column(c.Key("skills-diagnostics")).FillWidth().Radius(10).
		BorderWidth(1).BorderColor(t.Warning.Alpha(0.4)).
		Background(t.Warning.Alpha(0.1))
	banner.Children(func() {
		header := ui.ButtonBase(c.Key("skills-diagnostics-toggle")).FillWidth().
			AlignItems(ui.Center).Gap(8).Padding(8, 12)
		if m.skillDiagOpen || header.Hovered() {
			header.Background(t.Warning.Alpha(0.08))
		}
		header.Children(func() {
			if m.skillDiagOpen {
				ui.Icon(c, icons.ChevronDown).FontSize(16).TextColor(t.TextMuted)
			} else {
				ui.Icon(c, icons.ChevronRight).FontSize(16).TextColor(t.TextMuted)
			}
			ui.Icon(c, icons.TriangleAlert).FontSize(16).TextColor(t.Warning)
			ui.Text(c, summary).Grow(1).FontSize(14).SingleLine()
		})
		if header.Clicked() {
			m.skillDiagOpen = !m.skillDiagOpen
		}
		header.Label(summary)
	})
	if m.skillDiagOpen {
		banner.Children(func() {
			list := ui.Column(c).FillWidth().BorderWidth(1, 0, 0, 0).
				BorderColor(t.Warning.Alpha(0.3)).Padding(8, 12).Gap(4)
			list.Children(func() {
				for i, diagnostic := range diagnostics {
					diagnostic, i := diagnostic, i
					ui.Column(c).FillWidth().Gap(2).Children(func() {
						ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
							label := strings.ToUpper(diagnostic.severity)
							color := t.Warning
							if diagnostic.severity == "error" {
								color = t.Danger
							}
							ui.Text(c, label).FontSize(10).Bold().TextColor(color).Shrink(0)
							ui.Text(c, diagnostic.code).FontSize(14).SingleLine()
						})
						ui.Text(c, diagnostic.message).TextColor(t.TextMuted).
							FontSize(14).Wrap()
						if diagnostic.path != "" {
							ui.Text(c, diagnostic.path).Font("monospace").FontSize(10).
								TextColor(t.TextMuted).Wrap()
						}
					}).Label(msg(c, "settings.skills.diagnosticEntry", map[string]any{"index": i + 1}))
				}
			})
		})
	}
}

// skillsDashedState is the dashed rounded-xl state box.
func (m *Mobile) skillsDashedState(c *ui.Context, build func()) {
	t := c.Theme()
	box := ui.Column(c).FillWidth().Radius(clientui.SettingsCardRadius).
		BorderWidth(1).BorderStyle(ui.BorderDashed).BorderColor(t.Border).
		Padding(24, 16).AlignItems(ui.Center).Gap(12)
	box.Children(build)
	box.Label(msg(c, "settings.skills.emptyTitle", nil))
}

// skillRow renders one skill: the icon seat, the name and description whose
// tap opens the detail sheet, the source badge, and, for a managed skill,
// the enable switch and the delete action.
func (m *Mobile) skillRow(c *ui.Context, server *clientcore.ServerCore, workspace string, skill mobileSkillView) {
	t := c.Theme()
	writable := skill.writable()
	enableLabel := msg(c, "settings.skills.enable", nil)
	deleteLabel := msg(c, "common.delete", nil)
	ui.Row(c).FillWidth().MinHeight(44).AlignItems(ui.Center).Gap(12).Children(func() {
		ui.Box(c).Width(36).Height(36).Radius(clientui.SettingsCardRadius).
			Background(t.Background).Center().Children(func() {
			ui.Icon(c, icons.WandSparkles).FontSize(16).TextColor(t.TextMuted)
		})
		middle := ui.ButtonBase(c.Key("skill-row-" + skill.id)).Grow(1).Justify(ui.Start).
			AlignItems(ui.Center).Gap(12).Radius(6)
		switch {
		case middle.Pressed():
			middle.Background(t.SurfacePressed)
		case middle.Hovered():
			middle.Background(t.SurfaceHover)
		}
		middle.Children(func() {
			ui.Column(c).Gap(2).Children(func() {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, skill.name).FontSize(14).FontWeight(600).SingleLine().Shrink(0)
					switch skill.source {
					case "compat":
						ui.Text(c, msg(c, "settings.skills.badgeCompat", nil)).
							FontSize(12).TextColor(t.TextMuted).Shrink(0)
					case "config":
						ui.Text(c, msg(c, "settings.skills.badgeConfig", nil)).
							FontSize(12).TextColor(t.TextMuted).Shrink(0)
					}
				})
				description := skill.description
				if description == "" {
					description = msg(c, "settings.skills.noDescription", nil)
				}
				ui.Text(c, description).FontSize(13).TextColor(t.TextMuted).SingleLine()
			})
		})
		if middle.Clicked() {
			m.mu.Lock()
			m.skillDetailID = skill.id
			m.skillDetailOpen = true
			m.mu.Unlock()
		}
		middle.Label(msg(c, "settings.skills.detail.open", map[string]any{"name": skill.name}))
		if writable {
			ui.Row(c).AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
				enabled := skill.enabled
				sw := clientui.Switch(c, &enabled).Label(enableLabel)
				if sw.Changed() {
					m.setSkillEnabled(workspace, skill, enabled)
				}
				if clientui.QuietIcon(c, "skill-delete-"+skill.id, deleteLabel, deleteLabel, icons.Trash,
					clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
					m.mu.Lock()
					m.skillDeleteOpen = true
					m.skillDeleteID = skill.id
					m.mu.Unlock()
				}
			})
		}
	})
}

// skillsSheets renders the Skills page's overlays while they are open: the
// detail read-out and the delete confirmation.
func (m *Mobile) skillsSheets(c *ui.Context) {
	m.skillDetailSheet(c)
	m.skillDeleteDialog(c)
}

// skillDetail finds the listed skill a sheet names.
func (m *Mobile) skillDetail(server *clientcore.ServerCore) (string, mobileSkillView, bool) {
	workspace, has := m.settingsWorkspace(server)
	listKey := m.mobileDefListKey(workspace, "skills")
	if !has {
		return "", mobileSkillView{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, skill := range m.skillList[listKey] {
		if skill.id == m.skillDetailID {
			return workspace, skill, true
		}
	}
	for _, skill := range m.skillList[listKey] {
		if skill.id == m.skillDeleteID {
			return workspace, skill, true
		}
	}
	return "", mobileSkillView{}, false
}

// skillDetailSheet is the detail read-out: the skill's description, scope,
// status, and path, as the reference's dialog is.
func (m *Mobile) skillDetailSheet(c *ui.Context) {
	if !m.skillDetailOpen {
		return
	}
	t := c.Theme()
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	workspaceID, skill, known := m.skillDetail(server)
	if !known {
		m.skillDetailOpen = false
		return
	}
	m.settingsSheet(c, &m.skillDetailOpen, skill.name, func() {
		description := skill.description
		if description == "" {
			description = msg(c, "settings.skills.noDescription", nil)
		}
		ui.Text(c, description).FontSize(14 * clientui.TextScale(c)).TextColor(t.TextMuted).Wrap()
		scope := msg(c, "settings.skills.scopeUser", nil)
		if skill.scope == "project" {
			scope = m.skillWorkspaceName(c, server, workspaceID)
		}
		m.settingsValueRow(c, msg(c, "settings.skills.detail.scope", nil), scope)
		status := msg(c, "settings.skills.detail.enabled", nil)
		if !skill.enabled {
			status = msg(c, "settings.skills.detail.disabled", nil)
		}
		m.settingsValueRow(c, msg(c, "settings.skills.detail.status", nil), status)
		if skill.path != "" {
			m.settingsValueRow(c, msg(c, "settings.skills.detail.path", nil), skill.path)
		}
		settingsButtons(c, settingsActions{
			cancelKey: "skill-detail-close", cancelLabel: msg(c, "common.close", nil),
			onCancel: func() { m.skillDetailOpen = false },
		})
	})
}

// skillDeleteDialog confirms the delete: the skill's file — its directory
// when it is a SKILL.md directory — goes away.
func (m *Mobile) skillDeleteDialog(c *ui.Context) {
	if !m.skillDeleteOpen {
		return
	}
	name := m.skillDeleteID
	m.mu.Lock()
	busy := m.skillDeleteBusy
	m.mu.Unlock()
	action := msg(c, "common.delete", nil)
	m.settingsConfirmOverlay(c, "skills-delete",
		msg(c, "settings.skills.deleteTitle", map[string]any{"name": name}),
		msg(c, "settings.skills.deleteBody", nil), action, true,
		func() {
			if busy {
				return
			}
			if server, _, ok := m.activeServer(); ok {
				if workspace, has := m.settingsWorkspace(server); has {
					m.submitSkillDelete(server, workspace, name)
				}
			}
		},
		func() { m.skillDeleteOpen = false })
}

// openSkillForm opens the blank create form. It runs on the UI thread.
func (m *Mobile) openSkillForm() {
	m.skillForm = mobileSkillCreateForm{}
	m.skillFormTried = false
	m.mu.Lock()
	m.skillFormErr = ""
	m.mu.Unlock()
	m.pushSettingsPath(skillFormRoutePath)
}

// skillFormView is the create view, replacing the listing in place as the
// agents' form does: a back row to the list, the title with its one-line
// hint, and the skill's fields. The server revalidates everything; the
// local checks keep an invalid draft from leaving.
func (m *Mobile) skillFormView(c *ui.Context) {
	t := c.Theme()
	m.mu.Lock()
	busy := m.skillFormBusy
	formErr := m.skillFormErr
	m.mu.Unlock()
	backLabel := msg(c, "common.back", nil)
	ui.Column(c.Key("skill-form")).Fill().Background(t.Background).Children(func() {
		m.pageTitleBar(c, msg(c, "settings.skills.formTitle", nil), func() {
			if clientui.QuietIcon(c, "skill-form-back", backLabel, backLabel, icons.ArrowLeft,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.closeSettingsFormRoute()
			}
		}, nil)
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).Padding(4, 16, 24, 16).Gap(16).FillWidth().Children(func() {
				ui.Text(c, msg(c, "settings.skills.formHint", nil)).TextColor(t.TextMuted).FontSize(13)
				clientui.SettingsField(c, msg(c, "settings.skills.fieldName", nil), func() {
					ui.TextInput(c.Key("skill-name"), &m.skillForm.name).
						Label(msg(c, "settings.skills.fieldName", nil)).
						Placeholder(msg(c, "settings.skills.namePlaceholder", nil)).FillWidth()
				})
				clientui.SettingsField(c, msg(c, "settings.skills.fieldDescription", nil), func() {
					ui.TextInput(c.Key("skill-description"), &m.skillForm.description).
						Label(msg(c, "settings.skills.fieldDescription", nil)).FillWidth()
				})
				clientui.SettingsField(c, msg(c, "settings.skills.fieldBody", nil), func() {
					body := ui.TextAreaBase(c.Key("skill-body"), &m.skillForm.body).
						MinHeight(200).FillWidth().Radius(8).
						BorderWidth(1).BorderColor(t.Border).Background(t.Background).
						FontSize(clientui.SettingsIntroSize).
						Label(msg(c, "settings.skills.fieldBody", nil))
					if m.skillFormTried && strings.TrimSpace(m.skillForm.body) == "" {
						body.BorderColor(t.Danger)
					}
				})
				if formErr != "" {
					ui.Text(c, formErr).TextColor(t.Danger).Role(ui.RoleAlert).FontSize(13)
				}
				ui.Row(c).FillWidth().Gap(clientui.Space8).Children(func() {
					if ui.Button(c, msg(c, "common.save", nil)).
						Disabled(busy || !m.skillForm.valid()).Height(44).Padding(0, 12).Clicked() {
						m.skillFormTried = true
						if server, _, ok := m.activeServer(); ok {
							if workspace, has := m.settingsWorkspace(server); has {
								m.submitSkillForm(server, workspace)
							}
						}
					}
					if ui.Button(c, msg(c, "common.cancel", nil)).Height(44).Padding(0, 12).Clicked() {
						m.closeSettingsFormRoute()
					}
					ui.Spacer(c)
				})
			})
		})
	})
}

// refreshSkillDefinitions fetches the workspace's skill catalog once, the
// tried-map discipline the data pages share: the mark goes on before the
// fetch leaves, and an error takes it off so a later build retries.
func (m *Mobile) refreshSkillDefinitions(server *clientcore.ServerCore, workspace string) {
	listKey := m.mobileDefListKey(workspace, "skills")
	m.mu.Lock()
	tok, start := clientcore.BeginFetchGate(&m.skillTried, listKey, server.ConfigStamp())
	m.mu.Unlock()
	if !start {
		return
	}
	go func() {
		list, err := server.Connection().SkillDefinitions(context.Background(), workspace, m.mobileDefRootArgs(workspace, "skills")...)
		m.onMain(func() {
			m.mu.Lock()
			if !clientcore.DoneFetchGate(&m.skillTried, listKey, tok) {
				m.mu.Unlock()
				return
			}
			if err != nil {
				m.skillErr = err.Error()
				m.mu.Unlock()
				return
			}
			m.skillErr = ""
			// The wire entry is copied field by field, unnamed: the shell
			// reaches the wire through clientcore only.
			views := make([]mobileSkillView, 0, len(list.Items))
			for _, item := range list.Items {
				view := mobileSkillView{
					id:          item.ID,
					name:        item.Name,
					description: item.Description,
					scope:       string(item.Scope),
					source:      string(item.Source),
					enabled:     item.Enabled,
				}
				if item.Path.Set {
					view.path = item.Path.Value
				}
				views = append(views, view)
			}
			if m.skillList == nil {
				m.skillList = map[string][]mobileSkillView{}
			}
			m.skillList[listKey] = views
			m.skillDiagnostics = nil
			for _, diagnostic := range list.Diagnostics {
				row := mobileSkillDiagnostic{
					severity: string(diagnostic.Severity),
					code:     diagnostic.Code,
					message:  diagnostic.Message,
				}
				if diagnostic.Path.Set {
					row.path = diagnostic.Path.Value
				}
				m.skillDiagnostics = append(m.skillDiagnostics, row)
			}
			m.mu.Unlock()
		})
	}()
}

// setSkillEnabled flips one skill's enabled state at once, so the switch
// never rebounds, and lets the refetch carry the server's truth.
func (m *Mobile) setSkillEnabled(workspace string, skill mobileSkillView, enabled bool) {
	listKey := m.mobileDefListKey(workspace, "skills")
	m.mu.Lock()
	for i, listed := range m.skillList[listKey] {
		if listed.id == skill.id {
			m.skillList[listKey][i].enabled = enabled
			break
		}
	}
	m.mu.Unlock()
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	go func() {
		_, err := server.Connection().SetSkillEnabled(context.Background(), workspace, skill.id, enabled, m.mobileDefRootArgs(workspace, "skills")...)
		m.onMain(func() {
			m.mu.Lock()
			if err != nil {
				m.skillErr = err.Error()
			}
			clientcore.ResetFetchGate(&m.skillTried, listKey)
			m.mu.Unlock()
			if err == nil {
				m.invalidateSlashCatalog(workspace)
			}
		})
	}()
}

// submitSkillForm creates the skill. It runs off the UI thread.
func (m *Mobile) submitSkillForm(server *clientcore.ServerCore, workspace string) {
	listKey := m.mobileDefListKey(workspace, "skills")
	m.mu.Lock()
	busy := m.skillFormBusy
	m.mu.Unlock()
	if busy {
		return
	}
	input := clientkit.SkillInput{
		Name:        strings.TrimSpace(m.skillForm.name),
		Description: strings.TrimSpace(m.skillForm.description),
		Body:        strings.TrimSpace(m.skillForm.body),
	}
	if m.mobileDefExtraRoot(workspace, "skills") {
		input.Scope = "project"
	}
	m.mu.Lock()
	m.skillFormBusy = true
	m.skillFormErr = ""
	m.mu.Unlock()
	go func() {
		_, err := server.Connection().CreateSkillDefinition(context.Background(), workspace, input, m.mobileDefRootArgs(workspace, "skills")...)
		m.onMain(func() {
			m.mu.Lock()
			m.skillFormBusy = false
			if err != nil {
				m.skillFormErr = err.Error()
				m.mu.Unlock()
				return
			}
			clientcore.ResetFetchGate(&m.skillTried, listKey)
			m.mu.Unlock()
			m.leaveSettingsFormPath(skillFormRoutePath)
			m.invalidateSlashCatalog(workspace)
		})
	}()
}

// submitSkillDelete deletes the skill's definition. It runs off the UI
// thread.
func (m *Mobile) submitSkillDelete(server *clientcore.ServerCore, workspace, id string) {
	listKey := m.mobileDefListKey(workspace, "skills")
	m.mu.Lock()
	busy := m.skillDeleteBusy
	m.mu.Unlock()
	if busy {
		return
	}
	m.mu.Lock()
	m.skillDeleteBusy = true
	m.mu.Unlock()
	go func() {
		err := server.Connection().DeleteSkillDefinition(context.Background(), workspace, id, m.mobileDefRootArgs(workspace, "skills")...)
		m.onMain(func() {
			m.mu.Lock()
			m.skillDeleteBusy = false
			if err != nil {
				m.skillErr = err.Error()
				m.mu.Unlock()
				return
			}
			m.skillDeleteOpen = false
			m.skillDeleteID = ""
			m.skillDetailOpen = false
			m.skillDetailID = ""
			clientcore.ResetFetchGate(&m.skillTried, listKey)
			m.mu.Unlock()
			m.invalidateSlashCatalog(workspace)
		})
	}()
}
