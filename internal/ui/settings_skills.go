// The Skills settings page: the workspace's resolved skill catalog in two
// groups — user and project — with the skills the server owns togglable and
// deletable, the compatibility and configuration-listed skills marked
// read-only, the diagnostics banner, a detail dialog, and an in-page create
// form that writes the user skill directory.

package ui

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

// The page's measured constants, from the reference's SkillsSection and its
// support components (dist/ui-trace/skills.md carries the table):
// SettingsResourceGroup.tsx:13-15, SkillsSection.tsx:603-634,896-976,
// PluginInstallEmptyState.tsx:1,26-40, button.tsx:29,35-36.
const (
	// skillHeaderHeight is the group header's 28-DIP row.
	skillHeaderHeight float32 = 28
	// skillHeaderGap is the header title's gap to its count.
	skillHeaderGap float32 = 6
	// skillRowGap is the row's three columns' gap.
	skillRowGap float32 = 12
	// skillAvatarSize is the 36-DIP icon seat.
	skillAvatarSize float32 = 36
	// skillAvatarIcon is the 16-DIP glyph inside it.
	skillAvatarIcon float32 = 16
	// skillNameSize is the row name's 14-DIP, medium weight.
	skillNameSize float32 = 14
	// skillDescSize is the row description's 12-DIP.
	skillDescSize float32 = 12
	// skillDetailWidth is the detail dialog's outer 576-DIP width.
	skillDetailWidth float32 = 576
	// skillDeleteControl is the row delete button's 24-DIP.
	skillDeleteControl float32 = 24
	// skillDeleteIcon is its 14-DIP glyph.
	skillDeleteIcon float32 = 14
	// skillBannerRadius is the diagnostics and error banners' 8-DIP corner.
	skillBannerRadius float32 = 8
	// skillEmptyInsetY is the dashed empty state's 40-DIP vertical inset.
	skillEmptyInsetY float32 = 40
	// skillDetailGapX is the detail grid's column gap.
	skillDetailGapX float32 = 24
	// skillDetailGapY is the detail grid's row gap.
	skillDetailGapY float32 = 12
)

// skillNamePattern is the name the server accepts, checked locally so an
// invalid draft never leaves the form.
var skillNamePattern = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// skillView is one resolved skill's listing state, the wire entry the page
// groups and renders.
type skillView struct {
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
func (s skillView) writable() bool {
	return s.source == "file"
}

// skillDiagnostic is one listing finding, the banner's entry.
type skillDiagnostic struct {
	severity string
	code     string
	message  string
	path     string
}

// skillCreateForm is the create form's fields, owned by the UI thread.
type skillCreateForm struct {
	name        string
	description string
	body        string
}

// valid reports whether the draft may leave the form, by the server's name
// rules.
func (f skillCreateForm) valid() bool {
	length := len([]rune(strings.TrimSpace(f.name)))
	return length >= 3 && length <= 50 && skillNamePattern.MatchString(strings.TrimSpace(f.name)) &&
		strings.TrimSpace(f.description) != "" && strings.TrimSpace(f.body) != ""
}

// skillsSettings is the Skills page: one scope at a time behind the header's
// scope select — the user scope or the workspace's, whose choice carries the
// workspace's name — the diagnostics banner, and the create form that
// replaces the listing in place, as the reference's scope menu and the
// commands page do.
func (d *Desktop) skillsSettings(c *ui.Context) {
	if d.skillFormOpen {
		d.skillFormPage(c)
		return
	}
	t := c.Theme()
	server, _, ok := d.activeServer()
	if !ok {
		settingsNote(c, "settings.servers.none", nil)
		return
	}
	workspace, hasWorkspace := d.settingsWorkspaceString(server)
	if !hasWorkspace {
		settingsNote(c, "settings.servers.none", nil)
		return
	}
	if d.skillScope == "" {
		d.skillScope = "user"
	}
	listKey := d.defListKey(workspace, "skills")
	d.mu.Lock()
	list := d.skillList[listKey]
	diagnostics := d.skillDiagnostics
	err := d.skillErr
	scope := d.skillScope
	search := strings.ToLower(strings.TrimSpace(d.skillSearch))
	d.mu.Unlock()
	if err != "" {
		d.skillsErrorBanner(c, err)
	}
	filtered := make([]skillView, 0, len(list))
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
	if len(diagnostics) > 0 {
		d.skillsDiagnosticsBanner(c, diagnostics)
	}

	// The header row: the scope select — the workspace choice reads the
	// workspace's name, so the page always names the project it shows — the
	// filtered count, and the search field.
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
		clientui.SettingsSelect(c, "skill-scope", &d.skillSelectOpen, 200,
			d.skillScopeLabel(c, server, workspace, scope), d.skillScopeItems(c, server, workspace), func(choice string) {
				d.mu.Lock()
				d.skillScope = choice
				d.mu.Unlock()
			})
		d.projectRootSelector(c, server, workspace, "skills")
		ui.Text(c, msg(c, "settings.skills.count", map[string]any{"count": len(filtered)})).
			FontSize(clientui.SettingsIntroSize).TextColor(t.TextMuted)
		ui.Spacer(c)
		clientui.SearchField(c, clientui.SearchFieldOptions{
			Key:         "skill-search",
			Query:       &d.skillSearch,
			Label:       msg(c, "settings.skills.searchPlaceholder", nil),
			Placeholder: msg(c, "settings.skills.searchPlaceholder", nil),
		}).Width(256)
	})

	switch {
	case search != "" && len(filtered) == 0:
		d.skillsDashedState(c, func() {
			ui.Text(c, msg(c, "settings.skills.searchEmpty", nil)).
				FontSize(clientui.SettingsIntroSize).TextColor(t.TextMuted)
		})
	case len(filtered) == 0:
		d.skillsDashedState(c, func() {
			ui.Column(c).AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
				ui.Text(c, msg(c, "settings.skills.emptyTitle", nil)).Bold().
					FontSize(clientui.SettingsIntroSize)
				ui.Text(c, msg(c, "settings.skills.emptyDescription", nil)).
					FontSize(12).TextColor(t.TextMuted)
				if ui.PrimaryButton(c, msg(c, "settings.skills.emptyCreate", nil)).Clicked() {
					d.openSkillForm()
				}
			})
		})
	default:
		// The group header carries the title, the count, and the refresh and
		// create actions, as the reference's installed header does.
		ui.Row(c).FillWidth().Height(skillHeaderHeight).AlignItems(ui.Center).
			Gap(skillHeaderGap).Children(func() {
			ui.Text(c, msg(c, "settings.skills.installed", nil)).
				FontSize(clientui.SettingsIntroSize).FontWeight(500)
			ui.Text(c, itoa(len(filtered))).FontSize(skillDescSize).TextColor(t.TextMuted)
			ui.Spacer(c)
			ui.Row(c).AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
				d.skillsRefreshButton(c)
				newSkill := ui.PrimaryButton(c, msg(c, "settings.skills.new", nil)).Height(skillHeaderHeight)
				if newSkill.Clicked() {
					d.openSkillForm()
				}
				d.jumpScroll(newSkill, "skills.new")
			})
		})
		clientui.SettingsListCard(c, func() {
			for i, skill := range filtered {
				skill := skill
				clientui.SettingsListRow(c, clientui.SettingsListRowOptions{TopDivider: i > 0}, func() {
					d.skillRow(c, skill)
				})
			}
		})
	}
	d.refreshSkillDefinitions(server, workspace)
}

// skillWorkspaceName names the workspace the page reads, the label the
// scope select shows for the project choice and the detail dialog shows for
// a project skill's scope.
func (d *Desktop) skillWorkspaceName(c *ui.Context, server *clientcore.ServerCore, workspace string) string {
	for _, entry := range server.Workspaces() {
		if string(entry.ID) == workspace && entry.Name != "" {
			return entry.Name
		}
	}
	return msg(c, "settings.skills.scopeProject", nil)
}

// skillScopeLabel names a scope choice the way the scope select shows it.
func (d *Desktop) skillScopeLabel(c *ui.Context, server *clientcore.ServerCore, workspace, scope string) string {
	if scope == "project" {
		return d.skillWorkspaceName(c, server, workspace)
	}
	return msg(c, "settings.skills.scopeUser", nil)
}

// skillScopeItems is the scope select's two entries; the project choice
// reads the workspace's name.
func (d *Desktop) skillScopeItems(c *ui.Context, server *clientcore.ServerCore, workspace string) []clientui.SettingsSelectItem {
	return []clientui.SettingsSelectItem{
		{Value: "user", Label: msg(c, "settings.skills.scopeUser", nil)},
		{Value: "project", Label: d.skillWorkspaceName(c, server, workspace)},
	}
}

// skillsErrorBanner is the page's rounded error banner, the reference's
// destructive box.
func (d *Desktop) skillsErrorBanner(c *ui.Context, text string) {
	t := c.Theme()
	banner := ui.Column(c).FillWidth().Radius(skillBannerRadius).
		BorderWidth(1).BorderColor(t.Danger.Alpha(0.3)).
		Background(t.Danger.Alpha(0.1)).Padding(8, 12)
	banner.Children(func() {
		ui.Text(c, text).FontSize(clientui.SettingsIntroSize).TextColor(t.Danger)
	})
	banner.Role(ui.RoleAlert).Label(text)
}

// skillsDiagnosticsBanner is the amber collapsible findings banner: the
// summary row opens the per-finding list, as the reference's does.
// designlint:allow font-size-scale: 诊断徽章 10 号=参考 SkillsSection.tsx:769 text-ui-xs（14px−4px）原值；2026-12-23 确认
func (d *Desktop) skillsDiagnosticsBanner(c *ui.Context, diagnostics []skillDiagnostic) {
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
	banner := ui.Column(c.Key("skills-diagnostics")).FillWidth().Radius(skillBannerRadius).
		BorderWidth(1).BorderColor(t.Warning.Alpha(0.4)).
		Background(t.Warning.Alpha(0.1))
	banner.Children(func() {
		header := ui.ButtonBase(c.Key("skills-diagnostics-toggle")).FillWidth().
			AlignItems(ui.Center).Gap(8).Padding(8, 12)
		if d.skillDiagOpen || header.Hovered() {
			header.Background(t.Warning.Alpha(0.08))
		}
		header.Children(func() {
			if d.skillDiagOpen {
				ui.Icon(c, icons.ChevronDown).FontSize(skillDeleteIcon).TextColor(t.TextMuted)
			} else {
				ui.Icon(c, icons.ChevronRight).FontSize(skillDeleteIcon).TextColor(t.TextMuted)
			}
			ui.Icon(c, icons.TriangleAlert).FontSize(skillDeleteIcon).TextColor(t.Warning)
			ui.Text(c, summary).Grow(1).FontSize(clientui.SettingsIntroSize).SingleLine()
		})
		if header.Clicked() {
			d.skillDiagOpen = !d.skillDiagOpen
		}
		header.Label(summary)
	})
	if d.skillDiagOpen {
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
							ui.Text(c, diagnostic.code).FontSize(clientui.SettingsIntroSize).SingleLine()
						})
						ui.Text(c, diagnostic.message).TextColor(t.TextMuted).
							FontSize(clientui.SettingsIntroSize).Wrap()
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

// skillsRefreshButton is the header's 28-DIP outline refresh trigger, the
// reference's icon-md button.
func (d *Desktop) skillsRefreshButton(c *ui.Context) {
	t := c.Theme()
	label := msg(c, "settings.skills.refresh", nil)
	button := ui.ButtonBase(c.Key("skills-refresh")).
		Width(clientui.IconControlSize).Height(clientui.IconControlSize).Radius(skillBannerRadius).
		Center().Label(label)
	clientui.Tooltip(c, button, label)
	switch {
	case button.Pressed():
		button.Background(t.SurfacePressed)
	case button.Hovered():
		button.Background(t.SurfaceHover)
	}
	button.Children(func() { ui.Icon(c, icons.RefreshCw).FontSize(skillAvatarIcon).TextColor(t.TextMuted) })
	if button.Clicked() {
		if server, _, ok := d.activeServer(); ok {
			if workspace, has := d.settingsWorkspaceString(server); has {
				key := d.defListKey(workspace, "skills")
				d.mu.Lock()
				clientcore.ResetFetchGate(&d.skillTried, key)
				d.mu.Unlock()
			}
		}
	}
}

// skillsDashedState is the dashed rounded-xl state box: centered content on
// the reference's 40px vertical inset.
func (d *Desktop) skillsDashedState(c *ui.Context, build func()) {
	t := c.Theme()
	box := ui.Column(c).FillWidth().Radius(clientui.SettingsCardRadius).
		BorderWidth(1).BorderStyle(ui.BorderDashed).BorderColor(t.Border).
		Padding(skillEmptyInsetY, 16).AlignItems(ui.Center).Gap(12)
	box.Children(build)
	box.Label(msg(c, "settings.skills.emptyTitle", nil))
}

// skillRow renders one skill: the 36-DIP glyph seat, the clickable name and
// description that open the detail dialog, the source badge, and, for a
// managed skill, the enable switch and the delete action.
func (d *Desktop) skillRow(c *ui.Context, skill skillView) {
	t := c.Theme()
	server, _, ok := d.activeServer()
	workspace, hasWorkspace := "", false
	if ok {
		workspace, hasWorkspace = d.settingsWorkspaceString(server)
	}
	writable := skill.writable() && ok && hasWorkspace
	clientui.SettingsListHoverRow(c, true, func() bool {
		ui.Box(c).Width(skillAvatarSize).Height(skillAvatarSize).Radius(clientui.SettingsCardRadius).
			Background(t.Background).Center().Children(func() {
			ui.Icon(c, icons.WandSparkles).FontSize(skillAvatarIcon).TextColor(t.TextMuted)
		})
		// The name and description are the row's click region, as the
		// reference's middle cell is; the hover and pressed fills paint on
		// the whole row's inset surface rather than flush on this text box.
		middle := ui.ButtonBase(c.Key("skill-row-" + skill.id)).Grow(1).Justify(ui.Start).
			AlignItems(ui.Center).Gap(skillRowGap).Radius(6)
		middle.Children(func() {
			ui.Column(c).Gap(2).Children(func() {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, skill.name).FontSize(skillNameSize).FontWeight(500).SingleLine().Shrink(0)
					switch skill.source {
					case "compat":
						ui.Text(c, msg(c, "settings.skills.badgeCompat", nil)).
							FontSize(skillDescSize).TextColor(t.TextMuted).Shrink(0)
					case "config":
						ui.Text(c, msg(c, "settings.skills.badgeConfig", nil)).
							FontSize(skillDescSize).TextColor(t.TextMuted).Shrink(0)
					}
				})
				description := skill.description
				if description == "" {
					description = msg(c, "settings.skills.noDescription", nil)
				}
				ui.Text(c, description).FontSize(skillDescSize).TextColor(t.TextMuted).SingleLine()
			})
		})
		if middle.Clicked() && ok && hasWorkspace {
			d.mu.Lock()
			d.skillDetailID = skill.id
			d.skillDetailOpen = true
			d.mu.Unlock()
		}
		middle.Label(msg(c, "settings.skills.detail.open", map[string]any{"name": skill.name}))
		if writable {
			// The controls carry their own 8 gap, as the reference's action
			// group does.
			ui.Row(c).AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
				enabled := skill.enabled
				clientui.Switch(c, &enabled).Label(msg(c, "settings.skills.enable", nil))
				if enabled != skill.enabled {
					d.setSkillEnabled(workspace, skill, enabled)
				}
				d.skillDeleteButton(c, skill)
			})
		}
		return middle.Pressed()
	})
}

// skillDeleteButton is the row's 24-DIP delete trigger.
func (d *Desktop) skillDeleteButton(c *ui.Context, skill skillView) {
	t := c.Theme()
	label := msg(c, "common.delete", nil)
	button := ui.ButtonBase(c.Key("skill-delete-" + skill.id)).
		Width(skillDeleteControl).Height(skillDeleteControl).Radius(6).
		Center().Label(label)
	clientui.Tooltip(c, button, label)
	switch {
	case button.Pressed():
		button.Background(t.SurfacePressed)
	case button.Hovered():
		button.Background(t.SurfaceHover)
	}
	button.Children(func() {
		ui.Icon(c, icons.Trash).FontSize(skillDeleteIcon).TextColor(t.TextMuted)
	})
	if button.Clicked() {
		d.mu.Lock()
		d.skillDeleteOpen = true
		d.skillDeleteID = skill.id
		d.mu.Unlock()
	}
}

// skillsDialogs renders the page's dialogs while the Skills page is
// showing: the detail read-out and the delete confirmation.
func (d *Desktop) skillsDialogs(c *ui.Context) {
	if d.settingsNav != settingsPage("skills") {
		return
	}
	d.skillDetailDialog(c)
	d.skillDeleteDialog(c)
}

// skillDetail finds the listed skill a dialog names.
func (d *Desktop) skillDetail(server *clientcore.ServerCore) (string, skillView, bool) {
	workspace, has := d.settingsWorkspaceString(server)
	if !has {
		return "", skillView{}, false
	}
	listKey := d.defListKey(workspace, "skills")
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, skill := range d.skillList[listKey] {
		if skill.id == d.skillDetailID {
			return workspace, skill, true
		}
	}
	for _, skill := range d.skillList[listKey] {
		if skill.id == d.skillDeleteID {
			return workspace, skill, true
		}
	}
	return "", skillView{}, false
}

// skillDetailDialog is the detail read-out: the skill's description, scope,
// status, and path, as the reference's dialog is.
func (d *Desktop) skillDetailDialog(c *ui.Context) {
	d.mu.Lock()
	open := d.skillDetailOpen
	d.mu.Unlock()
	if !open {
		return
	}
	t := c.Theme()
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	workspaceID, skill, known := d.skillDetail(server)
	if !known {
		d.mu.Lock()
		d.skillDetailOpen = false
		d.mu.Unlock()
		return
	}
	panel, dismissed := clientui.Modal(c, "skills-detail", open, func() {
		settingsDialogFrame(c, func() {
			// The header: the skill's name over the hairline.
			ui.Column(c).FillWidth().Padding(16, 16, 12, 16).Children(func() {
				ui.Text(c, skill.name).FontSize(16).FontWeight(500).SingleLine()
			})
			ui.Box(c).Height(clientui.Hairline).FillWidth().Background(t.Border)
			ui.Column(c).FillWidth().Padding(20, 16).Gap(16).Children(func() {
				d.skillDetailField(c, msg(c, "settings.skills.detail.description", nil), func() {
					description := skill.description
					if description == "" {
						description = msg(c, "settings.skills.noDescription", nil)
					}
					ui.Text(c, description).FontSize(clientui.SettingsIntroSize).
						TextColor(t.TextMuted).Wrap()
				})
				ui.Row(c).FillWidth().Gap(skillDetailGapX).Children(func() {
					ui.Column(c).Width(0.5).Grow(1).Gap(skillDetailGapY).Children(func() {
						d.skillDetailLabel(c, msg(c, "settings.skills.detail.scope", nil))
						scope := msg(c, "settings.skills.scopeUser", nil)
						if skill.scope == "project" {
							scope = d.skillWorkspaceName(c, server, workspaceID)
						}
						d.skillDetailValue(c, scope, false)
					})
					ui.Column(c).Width(0.5).Grow(1).Gap(skillDetailGapY).Children(func() {
						d.skillDetailLabel(c, msg(c, "settings.skills.detail.status", nil))
						status := msg(c, "settings.skills.detail.enabled", nil)
						if !skill.enabled {
							status = msg(c, "settings.skills.detail.disabled", nil)
						}
						d.skillDetailValue(c, status, false)
					})
				})
				if skill.path != "" {
					ui.Column(c).FillWidth().Gap(skillDetailGapY).Children(func() {
						d.skillDetailLabel(c, msg(c, "settings.skills.detail.path", nil))
						d.skillDetailValue(c, skill.path, true)
					})
				}
			})
		})
	})
	if dismissed {
		d.mu.Lock()
		d.skillDetailOpen = false
		d.mu.Unlock()
	}
	panel.Width(skillDetailWidth).Label(msg(c, "settings.skills.detail.open", map[string]any{"name": skill.name}))
}

// skillDetailLabel is a detail field's 14-DIP medium label.
func (d *Desktop) skillDetailLabel(c *ui.Context, label string) {
	ui.Text(c, label).FontSize(clientui.SettingsIntroSize).FontWeight(500)
}

// skillDetailValue is a detail field's muted value, mono for paths.
func (d *Desktop) skillDetailValue(c *ui.Context, value string, mono bool) {
	t := c.Theme()
	text := ui.Text(c, value).FontSize(clientui.SettingsIntroSize).TextColor(t.TextMuted).Wrap()
	if mono {
		text.Font("monospace")
	}
}

// skillDetailField is the description block: its label over its value.
func (d *Desktop) skillDetailField(c *ui.Context, label string, build func()) {
	ui.Column(c).FillWidth().Gap(6).Children(func() {
		d.skillDetailLabel(c, label)
		build()
	})
}

// skillDeleteDialog confirms the delete: the skill's file — its directory
// when it is a SKILL.md directory — goes away.
func (d *Desktop) skillDeleteDialog(c *ui.Context) {
	d.mu.Lock()
	open := d.skillDeleteOpen
	busy := d.skillDeleteBusy
	d.mu.Unlock()
	if !open {
		return
	}
	t := c.Theme()
	name := d.skillDeleteID
	panel, dismissed := clientui.Modal(c, "skills-delete", open, func() {
		settingsDialogFrame(c, func() {
			ui.Text(c, msg(c, "settings.skills.deleteTitle", map[string]any{"name": name})).
				Bold().FontSize(clientui.SettingsTitleSize - 6)
			ui.Text(c, msg(c, "settings.skills.deleteBody", nil)).
				FontSize(clientui.SettingsIntroSize).TextColor(t.TextMuted).LineHeight(24.0 / 14.0)
			if busy {
				ui.Text(c, msg(c, "settings.skills.deleting", nil)).TextColor(t.TextMuted).FontSize(12)
			}
			ui.Row(c).Gap(clientui.Space8).Children(func() {
				deleting := ui.PrimaryButton(c, msg(c, "common.delete", nil)).Disabled(busy)
				deleting.TextColor(t.Danger)
				if deleting.Clicked() {
					if server, _, ok := d.activeServer(); ok {
						if workspace, has := d.settingsWorkspaceString(server); has {
							d.submitSkillDelete(server, workspace, name)
						}
					}
				}
				if ui.Button(c, msg(c, "common.cancel", nil)).AutoFocus().Clicked() {
					d.mu.Lock()
					d.skillDeleteOpen = false
					d.mu.Unlock()
				}
				ui.Spacer(c)
			})
		})
	})
	if dismissed {
		d.mu.Lock()
		d.skillDeleteOpen = false
		d.mu.Unlock()
	}
	panel.Width(420).Label(msg(c, "settings.skills.deleteTitle", map[string]any{"name": name}))
}

// openSkillForm opens the blank create form. It runs on the UI thread.
func (d *Desktop) openSkillForm() {
	d.skillForm = skillCreateForm{}
	d.skillFormOpen = true
	d.skillFormTried = false
	d.mu.Lock()
	d.skillFormErr = ""
	d.mu.Unlock()
}

// skillFormPage is the create view, replacing the listing in place as the
// agents' form does: a breadcrumb back to the list, the title with its
// one-line hint, and the skill's fields. The server revalidates everything;
// the local checks keep an invalid draft from leaving.
func (d *Desktop) skillFormPage(c *ui.Context) {
	t := c.Theme()
	d.mu.Lock()
	busy := d.skillFormBusy
	err := d.skillFormErr
	d.mu.Unlock()
	clientui.SettingsBreadcrumb(c, []clientui.SettingsCrumb{
		{Label: msg(c, "settings.cat.skills", nil), OnPress: func() { d.skillFormOpen = false }},
		{Label: msg(c, "settings.skills.formTitle", nil)},
	})
	ui.Column(c).FillWidth().Gap(clientui.SettingsTitleToIntro).Children(func() {
		clientui.SettingsTitle(c, msg(c, "settings.skills.formTitle", nil))
		clientui.SettingsIntro(c, msg(c, "settings.skills.formHint", nil))
	})
	ui.Column(c).FillWidth().Gap(8).Children(func() {
		clientui.SettingsField(c, msg(c, "settings.skills.fieldName", nil), func() {
			ui.TextInput(c.Key("skill-name"), &d.skillForm.name).
				Label(msg(c, "settings.skills.fieldName", nil)).
				Placeholder(msg(c, "settings.skills.namePlaceholder", nil)).FillWidth()
		})
		clientui.SettingsField(c, msg(c, "settings.skills.fieldDescription", nil), func() {
			ui.TextInput(c.Key("skill-description"), &d.skillForm.description).
				Label(msg(c, "settings.skills.fieldDescription", nil)).FillWidth()
		})
		clientui.SettingsField(c, msg(c, "settings.skills.fieldBody", nil), func() {
			body := ui.TextAreaBase(c.Key("skill-body"), &d.skillForm.body).
				Height(200).FillWidth().Radius(8).
				BorderWidth(1).BorderColor(t.Border).Background(t.Background).
				FontSize(clientui.SettingsIntroSize).
				Label(msg(c, "settings.skills.fieldBody", nil))
			if d.skillFormTried && strings.TrimSpace(d.skillForm.body) == "" {
				body.BorderColor(t.Danger)
			}
		})
		if err != "" {
			settingsError(c, err)
		}
		ui.Row(c).FillWidth().Gap(clientui.Space8).Children(func() {
			if ui.PrimaryButton(c, msg(c, "common.save", nil)).
				Disabled(busy || !d.skillForm.valid()).Clicked() {
				d.skillFormTried = true
				if server, _, ok := d.activeServer(); ok {
					if workspace, has := d.settingsWorkspaceString(server); has {
						d.submitSkillForm(server, workspace)
					}
				}
			}
			if ui.Button(c, msg(c, "common.cancel", nil)).Clicked() {
				d.skillFormOpen = false
			}
			ui.Spacer(c)
		})
	})
}

// refreshSkills fetches the workspace's skill catalog once, the tried-map
// discipline the data pages share: the mark goes on before the fetch leaves,
// and an error takes it off so a later build retries.
func (d *Desktop) refreshSkillDefinitions(server *clientcore.ServerCore, workspace string) {
	listKey := d.defListKey(workspace, "skills")
	d.mu.Lock()
	tok, start := clientcore.BeginFetchGate(&d.skillTried, listKey, server.ConfigStamp())
	d.mu.Unlock()
	if !start {
		return
	}
	go func() {
		list, err := server.Connection().SkillDefinitions(context.Background(), workspace, d.defRootArgs(workspace, "skills")...)
		d.onMain(func() {
			d.mu.Lock()
			if !clientcore.DoneFetchGate(&d.skillTried, listKey, tok) {
				d.mu.Unlock()
				return
			}
			if err != nil {
				d.skillErr = err.Error()
				d.mu.Unlock()
				return
			}
			d.skillErr = ""
			// The wire entry is copied field by field, unnamed: the shell
			// reaches the wire through clientcore only.
			views := make([]skillView, 0, len(list.Items))
			for _, item := range list.Items {
				view := skillView{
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
			if d.skillList == nil {
				d.skillList = map[string][]skillView{}
			}
			d.skillList[listKey] = views
			d.skillDiagnostics = nil
			for _, diagnostic := range list.Diagnostics {
				row := skillDiagnostic{
					severity: string(diagnostic.Severity),
					code:     diagnostic.Code,
					message:  diagnostic.Message,
				}
				if diagnostic.Path.Set {
					row.path = diagnostic.Path.Value
				}
				d.skillDiagnostics = append(d.skillDiagnostics, row)
			}
			d.mu.Unlock()
		})
	}()
}

// setSkillEnabled flips one skill's enabled state at once, so the switch
// never rebounds, and lets the refetch carry the server's truth.
func (d *Desktop) setSkillEnabled(workspace string, skill skillView, enabled bool) {
	listKey := d.defListKey(workspace, "skills")
	d.mu.Lock()
	for i, listed := range d.skillList[listKey] {
		if listed.id == skill.id {
			d.skillList[listKey][i].enabled = enabled
			break
		}
	}
	d.mu.Unlock()
	server, _, ok := d.activeServer()
	if !ok {
		return
	}
	go func() {
		_, err := server.Connection().SetSkillEnabled(context.Background(), workspace, skill.id, enabled, d.defRootArgs(workspace, "skills")...)
		d.onMain(func() {
			d.mu.Lock()
			if err != nil {
				d.skillErr = err.Error()
			}
			clientcore.ResetFetchGate(&d.skillTried, listKey)
			d.mu.Unlock()
			if err == nil {
				d.invalidateSlashCatalog(workspace)
			}
		})
	}()
}

// submitSkillForm creates the skill. It runs off the UI thread.
func (d *Desktop) submitSkillForm(server *clientcore.ServerCore, workspace string) {
	listKey := d.defListKey(workspace, "skills")
	d.mu.Lock()
	busy := d.skillFormBusy
	d.mu.Unlock()
	if busy {
		return
	}
	input := clientkit.SkillInput{
		Name:        strings.TrimSpace(d.skillForm.name),
		Description: strings.TrimSpace(d.skillForm.description),
		Body:        strings.TrimSpace(d.skillForm.body),
	}
	if d.defExtraRoot(workspace, "skills") {
		input.Scope = "project"
	}
	d.mu.Lock()
	d.skillFormBusy = true
	d.skillFormErr = ""
	d.mu.Unlock()
	go func() {
		_, err := server.Connection().CreateSkillDefinition(context.Background(), workspace, input, d.defRootArgs(workspace, "skills")...)
		d.onMain(func() {
			d.mu.Lock()
			d.skillFormBusy = false
			if err != nil {
				d.skillFormErr = err.Error()
				d.mu.Unlock()
				return
			}
			d.skillFormOpen = false
			clientcore.ResetFetchGate(&d.skillTried, listKey)
			d.mu.Unlock()
			if err == nil {
				d.invalidateSlashCatalog(workspace)
			}
		})
	}()
}

// submitSkillDelete deletes the skill's definition. It runs off the UI
// thread.
func (d *Desktop) submitSkillDelete(server *clientcore.ServerCore, workspace, id string) {
	listKey := d.defListKey(workspace, "skills")
	d.mu.Lock()
	busy := d.skillDeleteBusy
	d.mu.Unlock()
	if busy {
		return
	}
	d.mu.Lock()
	d.skillDeleteBusy = true
	d.mu.Unlock()
	go func() {
		err := server.Connection().DeleteSkillDefinition(context.Background(), workspace, id, d.defRootArgs(workspace, "skills")...)
		d.onMain(func() {
			d.mu.Lock()
			d.skillDeleteBusy = false
			if err != nil {
				d.skillErr = err.Error()
				d.mu.Unlock()
				return
			}
			d.skillDeleteOpen = false
			d.skillDeleteID = ""
			d.skillDetailOpen = false
			d.skillDetailID = ""
			clientcore.ResetFetchGate(&d.skillTried, listKey)
			d.mu.Unlock()
			if err == nil {
				d.invalidateSlashCatalog(workspace)
			}
		})
	}()
}
