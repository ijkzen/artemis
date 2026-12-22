// The MCP settings page, aligned with the ZCode reference: a titled list of
// the workspace's servers — a status dot riding each row's icon, a
// description, a failure popover, and an enable switch — under a toolbar
// with the count and the search, and a form view that replaces the listing
// in place for creating and editing global servers.

package ui

import (
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// mcpRow is one MCP server for the page.
type mcpRow struct {
	name        string
	source      string
	state       string
	command     []string
	url         string
	err         string
	diagnostics string
	targetHash  string
	// declaredProtocolVersion and isolation are the declaration's configured
	// settings, carried for the edit form's prefill. Empty negotiates.
	declaredProtocolVersion string
	isolation               string
}

// editable reports whether the row is a global declaration the form may
// open, save, or delete. A project server is file-authored and read-only.
func (r mcpRow) editable() bool { return r.source == "global" }

// enabled reports the switch's state: a global server runs unless it was
// switched off, and a project server runs only after its recorded enable.
func (r mcpRow) enabled() bool {
	if r.source == "project" {
		return r.state != "needs_approval"
	}
	return r.state != "disabled"
}

// target returns the exact endpoint the enable decision is about: the stdio
// argv element by element, or the URL.
func (r mcpRow) target() string {
	if len(r.command) > 0 {
		return strings.Join(r.command, " ")
	}
	return r.url
}

// mcpTransport names the transport for filtering and the form's inference:
// a command is stdio, a URL is HTTP, and anything else is unknown.
func mcpTransport(row mcpRow) string {
	switch {
	case len(row.command) > 0:
		return "stdio"
	case row.url != "":
		return "http"
	}
	return "?"
}

// mcpTypeLabel is the transport's display name.
func mcpTypeLabel(c *ui.Context, row mcpRow) string {
	switch mcpTransport(row) {
	case "stdio":
		return msg(c, "settings.mcp.type.stdio", nil)
	case "http":
		return msg(c, "settings.mcp.type.http", nil)
	}
	return msg(c, "settings.mcp.type.unknown", nil)
}

// mcpNamePattern is the name the server accepts, checked locally so an
// invalid draft never leaves the form.
var mcpNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// mcpFormState is the form view's fields, owned by the UI thread. env and
// headers carry the disclosure's JSON text.
type mcpFormState struct {
	name    string
	kind    string
	command string
	args    string
	url     string
	timeout string
	env     string
	headers string
	// protocolVersion is the form's protocol choice: empty negotiates,
	// "legacy" speaks the pre-v2 era, "2026-07-28" pins it.
	protocolVersion string
	// isolation is the workspace process-sharing switch.
	isolation bool
	// enabled carries a JSON draft's explicit off switch; the form mode
	// leaves it on, and an edit follows the listing's switch instead.
	enabled bool
	tried   bool
}

// mcpFormValid reports whether the draft may leave the form: the server's
// name rule, the transport's required field, and parseable optional maps.
func (d *Desktop) mcpFormValid() bool {
	f := d.mcpForm
	if !mcpNamePattern.MatchString(strings.TrimSpace(f.name)) {
		return false
	}
	if f.kind == "stdio" {
		if strings.TrimSpace(f.command) == "" {
			return false
		}
	} else if strings.TrimSpace(f.url) == "" {
		return false
	}
	_, envOK := mcpStringMap(f.env)
	_, headerOK := mcpStringMap(f.headers)
	return envOK && headerOK
}

// mcpStringMap parses one optional JSON object of string values. Empty text
// means unset; anything else must be an object whose values are strings.
func mcpStringMap(text string) (map[string]string, bool) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil, true
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return nil, false
	}
	out := make(map[string]string, len(parsed))
	for key, value := range parsed {
		text, ok := value.(string)
		if !ok {
			return nil, false
		}
		out[key] = text
	}
	return out, true
}

// mcpInputOf renders the form as the declaration the API writes.
func mcpInputOf(f mcpFormState) clientkit.MCPServerInput {
	input := clientkit.MCPServerInput{
		Name:            strings.TrimSpace(f.name),
		Kind:            f.kind,
		ProtocolVersion: f.protocolVersion,
	}
	if f.isolation {
		input.Isolation = "workspace"
	}
	if f.kind == "stdio" {
		input.Command = append([]string{strings.TrimSpace(f.command)}, strings.Fields(f.args)...)
	} else {
		input.URL = strings.TrimSpace(f.url)
	}
	if ms, err := strconv.ParseInt(strings.TrimSpace(f.timeout), 10, 64); err == nil && ms > 0 {
		input.TimeoutMs = ms
	}
	if env, ok := mcpStringMap(f.env); ok {
		input.Env = env
	}
	if headers, ok := mcpStringMap(f.headers); ok {
		input.Headers = headers
	}
	return input
}

// mcpSettings is the MCP page: the toolbar, the servers' group, and the
// form view that replaces the listing in place.
func (d *Desktop) mcpSettings(c *ui.Context) {
	if d.mcpFormOpen {
		d.mcpFormPage(c)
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
	d.mu.Lock()
	list := d.mcpList
	err := d.mcpErr
	tried := d.mcpTried[workspace]
	fetched := d.mcpFetchedStamp[workspace]
	d.mu.Unlock()
	if err != "" {
		settingsError(c, err)
	}

	ui.Column(c).FillWidth().Gap(24).Children(func() {
		// The toolbar: the count, then the search the listing filters by.
		filtered := filterMCPRows(list, d.mcpQuery)
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(12).Children(func() {
			ui.Text(c, msg(c, "settings.mcp.label", nil)).FontSize(clientui.SettingsIntroSize)
			ui.Text(c, msg(c, "settings.mcp.count", map[string]any{"count": len(filtered)})).
				FontSize(12).TextColor(t.TextMuted)
			ui.Spacer(c)
			clientui.SearchField(c, clientui.SearchFieldOptions{
				Key:   "mcp-search",
				Query: &d.mcpQuery,
				Label: msg(c, "settings.mcp.search", nil),
			}).Width(256)
		})
		switch {
		case len(list) == 0 && err == "" && strings.TrimSpace(d.mcpQuery) == "":
			// The reference's empty state: a dashed centered box whose
			// action creates the first server.
			d.mcpEmptyState(c, "settings.mcp.emptyTitle", "settings.mcp.emptyDescription", true)
		case len(filtered) == 0:
			d.mcpEmptyState(c, "settings.mcp.searchEmpty", "", false)
		default:
			d.mcpGroup(c, server, workspace, filtered)
		}
	})
	if !tried {
		d.refreshMCP(server, workspace)
	} else if fetched != server.MCPStamp() {
		// A feed-driven MCP change — a background reconnect, another
		// client's edit — refetches the open page.
		d.refreshMCP(server, workspace)
	}
}

// filterMCPRows keeps the rows the query matches, by the fields the
// reference's haystack carries.
func filterMCPRows(list []mcpRow, query string) []mcpRow {
	normalized := strings.ToLower(strings.TrimSpace(query))
	if normalized == "" {
		return list
	}
	var out []mcpRow
	for _, row := range list {
		parts := []string{row.name, row.state, row.source, row.target(), mcpTransport(row)}
		if strings.Contains(strings.ToLower(strings.Join(parts, " ")), normalized) {
			out = append(out, row)
		}
	}
	return out
}

// mcpGroup renders the installed group's header — the count, the refresh,
// and the create action — and the rows' card.
func (d *Desktop) mcpGroup(c *ui.Context, server *clientcore.ServerCore, workspace string, rows []mcpRow) {
	t := c.Theme()
	installedHeader := ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Height(28).Children(func() {
		ui.Text(c, msg(c, "settings.mcp.installed", nil)).FontSize(clientui.SettingsIntroSize)
		ui.Text(c, strconv.Itoa(len(rows))).FontSize(12).TextColor(t.TextMuted)
		ui.Spacer(c)
		refresh := ui.ButtonBase(c.Key("mcp-refresh")).Width(clientui.IconControlSize).
			Height(clientui.IconControlSize).Radius(6).Center().
			BorderWidth(1).BorderColor(t.Border).
			Label(msg(c, "settings.mcp.refresh", nil))
		if refresh.Hovered() {
			refresh.Background(t.SurfaceHover)
		}
		refresh.Children(func() {
			if d.mcpRefreshing {
				ui.Spinner(c).FontSize(14).TextColor(t.TextMuted)
			} else {
				ui.Icon(c, icons.RefreshCw).FontSize(14).TextColor(t.TextMuted)
			}
		})
		if refresh.Clicked() {
			d.mu.Lock()
			delete(d.mcpTried, workspace)
			d.mu.Unlock()
			d.mcpRefreshing = true
		}
		newMCPServer := ui.PrimaryButton(c, msg(c, "settings.mcp.new", nil))
		if newMCPServer.Clicked() {
			d.openMCPForm("")
		}
		d.jumpScroll(newMCPServer, "mcp.add")
	})
	d.jumpScroll(installedHeader, "mcp.installed")
	clientui.SettingsListCard(c, func() {
		for i, row := range orderMCPRows(rows) {
			row := row
			ui.Column(c).FillWidth().Children(func() {
				if i > 0 {
					ui.Box(c).Height(clientui.Hairline).FillWidth().Background(t.Border.Alpha(0.5))
				}
				d.mcpServerRow(c, server, workspace, row)
			})
		}
	})
}

// orderMCPRows puts the rows that need a decision — failed and pending
// project servers — ahead of the rest, which keep their name order.
func orderMCPRows(rows []mcpRow) []mcpRow {
	out := make([]mcpRow, 0, len(rows))
	for _, row := range rows {
		if row.state == "failed" || row.state == "needs_approval" {
			out = append(out, row)
		}
	}
	for _, row := range rows {
		if row.state != "failed" && row.state != "needs_approval" {
			out = append(out, row)
		}
	}
	return out
}

// mcpEmptyState is the dashed centered box: a title, an optional
// description, and the create action when the page is not filtered.
func (d *Desktop) mcpEmptyState(c *ui.Context, titleKey, descriptionKey string, create bool) {
	t := c.Theme()
	box := ui.Column(c).FillWidth().Radius(clientui.SettingsCardRadius).
		BorderWidth(1).BorderColor(t.Border).BorderStyle(ui.BorderDashed).
		Padding(32, 16).AlignItems(ui.Center).Gap(8)
	box.Children(func() {
		ui.Text(c, msg(c, titleKey, nil)).FontSize(clientui.SettingsIntroSize)
		if descriptionKey != "" {
			ui.Text(c, msg(c, descriptionKey, nil)).FontSize(12).TextColor(t.TextMuted)
		}
		if create {
			if ui.PrimaryButton(c, msg(c, "settings.mcp.newServer", nil)).Clicked() {
				d.openMCPForm("")
			}
		}
	})
}

// mcpStatusBadge is the row's icon block: a 36 square with the cable, and
// the status dot riding its bottom-right corner.
func mcpStatusBadge(c *ui.Context, row mcpRow) {
	t := c.Theme()
	ui.Box(c.Key("mcp-badge-" + row.name)).Width(36).Height(36).Shrink(0).Children(func() {
		ui.Box(c).Absolute().Left(0).Top(0).Width(36).Height(36).Radius(12).
			Background(t.Background).Center().Children(func() {
			ui.Icon(c, icons.Cable).FontSize(16).TextColor(t.TextMuted)
		})
		dot := ui.Box(c).Absolute().Left(24).Top(24).Width(16).Height(16).
			Radius(8).Background(t.Background).Center()
		dot.Children(func() { mcpStatusDot(c, row) })
		clientui.Tooltip(c, dot, mcpStateReason(c, row))
	})
}

// mcpStatusDot is the dot itself: filled in the state's color, a spinner
// while connecting, and the subtlest gray when switched off.
func mcpStatusDot(c *ui.Context, row mcpRow) {
	t := c.Theme()
	color := clientui.TextSubtlest(t)
	switch row.state {
	case "ready":
		color = t.Success
	case "connecting", "needs_approval":
		color = t.Warning
	case "failed":
		color = t.Danger
	}
	if row.state == "connecting" {
		ui.Spinner(c).FontSize(12).TextColor(color)
		return
	}
	ui.Box(c).Width(10).Height(10).Radius(5).Background(color)
}

// mcpStateReason is the dot's tooltip text, the reference's per-state
// reason line.
func mcpStateReason(c *ui.Context, row mcpRow) string {
	switch row.state {
	case "ready":
		return msg(c, "settings.mcp.state.ready", nil)
	case "connecting":
		return msg(c, "settings.mcp.state.connecting", nil)
	case "failed":
		return msg(c, "settings.mcp.state.failed", nil)
	case "needs_approval":
		return msg(c, "settings.mcp.state.pending", nil)
	}
	return msg(c, "settings.mcp.state.disabled", nil)
}

// mcpServerRow is one server's row. The leading area — the icon and the
// text — is the button that opens an editable row's form; the switch and
// the approval action live outside it, so they stay their own controls,
// and the detail lines a button must not swallow run under the lead.
func (d *Desktop) mcpServerRow(c *ui.Context, server *clientcore.ServerCore, workspace string, row mcpRow) {
	t := c.Theme()
	hasDetails := row.state == "failed" ||
		(row.source == "project" && row.state == "needs_approval")
	ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
		lead := ui.Column(c).Grow(1).MinWidth(0)
		lead.Children(func() {
			if row.editable() {
				line := ui.ButtonBase(c.Key("mcp-row-"+row.name)).FillWidth().
					Justify(ui.Start).AlignItems(ui.Center).
					Padding(clientui.SettingsRowInsetY, 0, bottomLeadPad(hasDetails), clientui.SettingsRowInsetX).
					Label(msg(c, "settings.mcp.editNamed", map[string]any{"name": row.name}))
				if line.Hovered() {
					line.Background(t.SurfaceHover)
				}
				if line.Clicked() {
					d.openMCPForm(row.name)
				}
				line.Children(func() { mcpRowLead(c, row) })
			} else {
				plain := ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Center).
					Padding(clientui.SettingsRowInsetY, 0, bottomLeadPad(hasDetails), clientui.SettingsRowInsetX)
				plain.Children(func() { mcpRowLead(c, row) })
			}
			if hasDetails {
				details := ui.Column(c).FillWidth().Gap(4).
					Padding(0, clientui.SettingsRowInsetX, clientui.SettingsRowInsetY, leadDetailInset)
				details.Children(func() { d.mcpRowDetails(c, server, workspace, row) })
			}
		})
		actions := ui.Row(c).Shrink(0).Gap(clientui.Space8).AlignItems(ui.Center).
			Padding(0, clientui.SettingsRowInsetX, 0, clientui.Space8)
		actions.Children(func() {
			if row.state == "needs_approval" {
				if ui.Button(c, msg(c, "settings.mcp.enable", nil)).Clicked() {
					d.toggleMCPServer(server, workspace, row, true)
				}
			}
			if row.state == "ready" {
				if ui.Button(c, msg(c, "settings.mcp.resources.title", nil)).Clicked() {
					d.openMCPResources(server, workspace, row.name)
				}
			}
			enabled := row.enabled()
			ui.Switch(c.Key("mcp-switch-"+row.name), &enabled).
				Label(msg(c, "settings.mcp.switchNamed", map[string]any{"name": row.name}))
			if enabled != row.enabled() {
				d.toggleMCPServer(server, workspace, row, enabled)
			}
		})
	})
}

// bottomLeadPad is the lead area's bottom inset: the row's own when no
// detail lines follow, a 4 gap to them when they do.
func bottomLeadPad(details bool) float32 {
	if details {
		return 4
	}
	return clientui.SettingsRowInsetY
}

// leadDetailInset aligns the detail lines with the name: the row's left
// inset plus the icon block and its gap.
const leadDetailInset = clientui.SettingsRowInsetX + 36 + 12

// mcpRowLead is the row's leading content: the icon block and the name
// with its description.
func mcpRowLead(c *ui.Context, row mcpRow) {
	t := c.Theme()
	mcpStatusBadge(c, row)
	ui.Column(c).Grow(1).MinWidth(0).Gap(4).Children(func() {
		ui.Text(c, row.name).FontSize(clientui.SettingsIntroSize).SingleLine()
		// The description: the transport, plus the exact target. A pending
		// project row keeps its target for the detail lines under the lead,
		// where the approval decision reads it, so it does not show twice.
		pending := row.source == "project" && row.state == "needs_approval"
		var description string
		if row.target() != "" && !pending {
			description = msg(c, "settings.mcp.describe", map[string]any{
				"type": mcpTypeLabel(c, row), "target": row.target(),
			})
		} else {
			description = mcpTypeLabel(c, row)
		}
		ui.Text(c, description).FontSize(12).TextColor(t.TextMuted).SingleLine()
	})
}

// mcpRowDetails is the content a button must not swallow: a pending
// project row's exact command or URL and its approval line, and a failed
// row's summary with the details popover.
func (d *Desktop) mcpRowDetails(c *ui.Context, server *clientcore.ServerCore, workspace string, row mcpRow) {
	t := c.Theme()
	if row.source == "project" && row.state == "needs_approval" {
		// The exact command or URL the enable's decision is about, element
		// by element, never a summary.
		if row.target() != "" {
			ui.Text(c, row.target()).FontSize(12).TextColor(t.TextMuted).SingleLine()
		}
		ui.Text(c, msg(c, "settings.mcp.needsApproval", nil)).
			FontSize(12).TextColor(t.TextMuted)
	}
	if row.state == "failed" {
		d.mcpFailureLine(c, row)
	}
}

// mcpFailureLine is a failed row's summary: the state's label beside the
// details trigger, whose popover carries the error and the stderr tail.
func (d *Desktop) mcpFailureLine(c *ui.Context, row mcpRow) {
	t := c.Theme()
	open, has := d.mcpFailureOpen[row.name]
	if !has {
		open = new(bool)
		if d.mcpFailureOpen == nil {
			d.mcpFailureOpen = map[string]*bool{}
		}
		d.mcpFailureOpen[row.name] = open
	}
	ui.Row(c).FillWidth().Gap(4).AlignItems(ui.Center).Children(func() {
		ui.Text(c, msg(c, "settings.mcp.failed", nil)).FontSize(12).TextColor(t.TextMuted)
		menu := ui.MenuBase(c.Key("mcp-failure-"+row.name), open)
		trigger := menu.Trigger
		// The trigger uses the shared icon action's compact metrics (28 with
		// a 14 icon): the hand-drawn 20×20 it replaced was under the audit's
		// 24-DIP hit side.
		trigger.Width(28).Height(28).Radius(6).Center()
		trigger.Label(msg(c, "settings.mcp.failure.details", nil))
		if trigger.Hovered() {
			trigger.Background(t.SurfaceHover)
		}
		trigger.Children(func() {
			ui.Icon(c, icons.Info).FontSize(14).TextColor(t.TextMuted)
		})
		menu.Popup(func(panel ui.Element) {
			clientui.MenuPanel(t, panel)
			panel.Width(320).Padding(12).Gap(8)
			panel.Children(func() {
				ui.Text(c, msg(c, "settings.mcp.failure.errorTitle", nil)).Bold().FontSize(12)
				ui.Text(c, row.err).FontSize(12).TextColor(t.TextMuted)
				if row.diagnostics != "" {
					ui.Text(c, msg(c, "settings.mcp.failure.diagnostics", nil)).Bold().FontSize(12)
					ui.Text(c, row.diagnostics).FontSize(12).TextColor(t.TextMuted)
				}
			})
		})
	})
}

// openMCPForm opens the form view: blank for a create, prefilled from the
// listing for an edit. It runs on the UI thread.
func (d *Desktop) openMCPForm(name string) {
	// The switch rides the draft as the reference's save does not: a create
	// starts enabled, an edit follows the listing's switch, and only an
	// explicit JSON off switch writes the field.
	form := mcpFormState{kind: "stdio", name: name, enabled: true}
	if name != "" {
		d.mu.Lock()
		for _, row := range d.mcpList {
			if row.name == name {
				if len(row.command) > 0 {
					form.kind = "stdio"
					form.command = row.command[0]
					if len(row.command) > 1 {
						form.args = strings.Join(row.command[1:], " ")
					}
				} else {
					form.kind = "http"
					form.url = row.url
				}
				form.protocolVersion = row.declaredProtocolVersion
				form.isolation = row.isolation == "workspace"
				form.enabled = row.enabled()
				break
			}
		}
		d.mu.Unlock()
	}
	d.mcpForm = form
	d.mcpFormEdit = name
	d.mcpFormOpen = true
	d.mcpFormJSON = false
	d.mcpFormAdvanced = false
	d.mcpFormErr = ""
	d.mcpFormSelectOpen = false
}

// mcpFormBar fills the panel's top bar with the form view's breadcrumb: the
// section as the parent crumb, the form's title or the edited server's name
// as the current one. The reference rides the breadcrumb in its top band and
// hides the section's own heading behind it.
func (d *Desktop) mcpFormBar(c *ui.Context) {
	editing := d.mcpFormEdit != ""
	title := msg(c, "settings.mcp.form.createTitle", nil)
	if editing {
		title = msg(c, "settings.mcp.form.editTitle", nil)
	}
	crumbs := []clientui.SettingsCrumb{
		{Label: msg(c, "settings.cat.mcp", nil), OnPress: func() { d.mcpFormOpen = false }},
	}
	if name := strings.TrimSpace(d.mcpForm.name); editing && name != "" {
		crumbs = append(crumbs, clientui.SettingsCrumb{Label: name})
	} else {
		crumbs = append(crumbs, clientui.SettingsCrumb{Label: title})
	}
	ui.Column(c).Grow(1).Children(func() {
		clientui.SettingsBreadcrumb(c, crumbs)
	})
}

// mcpFormPage is the create and edit view, replacing the listing in place:
// the title with its one-line hint, the form/JSON mode switch, and the
// declaration's fields. The breadcrumb lives in the panel's top bar.
func (d *Desktop) mcpFormPage(c *ui.Context) {
	editing := d.mcpFormEdit != ""
	title := msg(c, "settings.mcp.form.createTitle", nil)
	hintKey := "settings.mcp.form.createDescription"
	if editing {
		title = msg(c, "settings.mcp.form.editTitle", nil)
		hintKey = "settings.mcp.form.editDescription"
	}
	ui.Column(c).FillWidth().Gap(16).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.End).Gap(12).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(4).Children(func() {
				ui.Text(c, title).Bold().FontSize(18).Role(ui.RoleHeading).Level(3)
				ui.Text(c, msg(c, hintKey, nil)).FontSize(clientui.SettingsIntroSize).
					TextColor(c.Theme().TextMuted)
			})
			d.mcpModeSwitch(c)
		})
		if d.mcpFormJSON {
			d.mcpJSONForm(c, editing)
			return
		}
		d.mcpFieldsForm(c, editing)
	})
}

// mcpModeSwitch is the segmented form/JSON control: a capsule on the card
// surface whose active segment is the page's own background.
func (d *Desktop) mcpModeSwitch(c *ui.Context) {
	t := c.Theme()
	modes := []struct {
		key   string
		label string
		json  bool
	}{
		{"form", msg(c, "settings.mcp.form.modeForm", nil), false},
		{"json", msg(c, "settings.mcp.form.modeJSON", nil), true},
	}
	ui.Row(c).Height(32).Padding(2).Gap(2).Radius(16).Background(t.Surface).
		AlignItems(ui.Center).Shrink(0).Children(func() {
		for _, mode := range modes {
			active := mode.json == d.mcpFormJSON
			segment := ui.ButtonBase(c.Key("mcp-mode-"+mode.key)).Height(28).
				Radius(14).Padding(0, 10).Justify(ui.Center).Label(mode.label)
			text := t.TextMuted
			if active {
				segment.Background(t.Background)
				text = t.Text
			} else if segment.Hovered() {
				text = t.Text
			}
			segment.Children(func() {
				ui.Text(c, mode.label).FontSize(clientui.SettingsIntroSize).TextColor(text)
			})
			if segment.Clicked() {
				d.switchMCPFormMode(mode.json)
			}
		}
	})
}

// switchMCPFormMode changes the editor's mode. Moving to JSON serializes
// the draft; moving back keeps the form only when the draft parses into
// one, as the reference does.
func (d *Desktop) switchMCPFormMode(to bool) {
	if to == d.mcpFormJSON {
		return
	}
	if to {
		d.mcpFormJSONText = mcpFormToJSON(d.mcpForm)
	} else if form, errKey, _ := mcpJSONToForm(d.mcpFormJSONText); errKey != "" {
		return
	} else {
		form.tried = d.mcpForm.tried
		d.mcpForm = form
	}
	d.mcpFormJSON = to
	d.mcpFormErr = ""
}

// mcpGhostButton is a borderless text button: the reference's ghost variant,
// plain text that only gains a hover face.
func mcpGhostButton(c *ui.Context, key, label string) ui.Element {
	t := c.Theme()
	button := ui.ButtonBase(c.Key(key)).Radius(t.Radius).
		Padding(t.Space(1.5), t.Space(3.5)).Label(label)
	if button.Hovered() {
		button.Background(t.SurfaceHover)
	}
	button.Children(func() {
		ui.Text(c, label).FontSize(clientui.SettingsIntroSize).TextColor(t.Text)
	})
	return button
}

// mcpFormActions is the form's footer: the edit view's destructive delete
// on the left, the save and cancel on the right.
func (d *Desktop) mcpFormActions(c *ui.Context, editing bool) {
	if d.mcpFormErr != "" {
		settingsError(c, d.mcpFormErr)
	}
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
		if editing {
			deleteBtn := ui.ButtonBase(c.Key("mcp-form-delete")).Radius(c.Theme().Radius).
				Padding(c.Theme().Space(1.5), c.Theme().Space(3.5)).
				Label(msg(c, "common.delete", nil))
			if deleteBtn.Hovered() {
				deleteBtn.Background(c.Theme().SurfaceHover)
			}
			deleteBtn.Children(func() {
				ui.Icon(c, icons.Trash).FontSize(14).TextColor(c.Theme().Danger)
				ui.Text(c, msg(c, "common.delete", nil)).FontSize(clientui.SettingsIntroSize).
					TextColor(c.Theme().Danger)
			})
			if deleteBtn.Clicked() {
				d.mcpDeleteOpen = true
				d.mcpDeleteName = d.mcpFormEdit
			}
		}
		ui.Spacer(c)
		if ui.PrimaryButton(c, msg(c, "common.save", nil)).
			Disabled(d.mcpFormBusy || !d.mcpFormValid()).Clicked() {
			d.mcpForm.tried = true
			if server, _, ok := d.activeServer(); ok {
				if workspace, has := d.settingsWorkspaceString(server); has {
					d.submitMCPForm(server, workspace)
				}
			}
		}
		if mcpGhostButton(c, "mcp-form-cancel", msg(c, "common.cancel", nil)).Clicked() {
			d.mcpFormOpen = false
		}
	})
}

// mcpFieldLabel is the form's field caption: the reference draws the form's
// labels at 14 medium subtle, one step above the shared settings field's
// 12 (McpServerForm.tsx McpFormFieldLabel), four DIPs above the control.
func mcpFieldLabel(c *ui.Context, label string, build func()) {
	ui.Column(c).FillWidth().Gap(4).Children(func() {
		ui.Text(c, label).FontSize(clientui.SettingsIntroSize).FontWeight(500).
			TextColor(c.Theme().TextMuted)
		build()
	})
}

// mcpFieldsForm is the form mode's body: the bordered root with the
// declaration's fields. The reference spaces the field groups 12 apart and
// rides the actions 16 below them.
func (d *Desktop) mcpFieldsForm(c *ui.Context, editing bool) {
	t := c.Theme()
	f := &d.mcpForm
	kindItems := []clientui.SettingsSelectItem{
		{Value: "stdio", Label: msg(c, "settings.mcp.form.typeStdio", nil)},
		{Value: "http", Label: msg(c, "settings.mcp.form.typeHTTP", nil)},
	}
	versionItems := []clientui.SettingsSelectItem{
		{Value: "", Label: msg(c, "settings.mcp.form.protocolVersionAuto", nil)},
		{Value: "legacy", Label: msg(c, "settings.mcp.form.protocolVersionLegacy", nil)},
		{Value: "2026-07-28", Label: msg(c, "settings.mcp.form.protocolVersionModern", nil)},
	}
	ui.Column(c).FillWidth().Radius(clientui.SettingsCardRadius).
		BorderWidth(1).BorderColor(t.Border).Padding(16).Gap(16).Children(func() {
		if editing {
			settingsNote(c, "settings.mcp.form.replaceNote", nil)
		}
		ui.Column(c).FillWidth().Gap(12).Children(func() {
			// The name on the left, the fixed scope on the right.
			ui.Row(c).FillWidth().AlignItems(ui.Start).Gap(12).Children(func() {
				mcpFieldLabel(c, msg(c, "settings.mcp.name", nil), func() {
					name := ui.TextInput(c.Key("mcp-form-name"), &f.name).
						Label(msg(c, "settings.mcp.name", nil)).
						Placeholder(msg(c, "settings.mcp.form.namePlaceholder", nil)).
						Width(192).Disabled(editing)
					if f.tried && !mcpNamePattern.MatchString(strings.TrimSpace(f.name)) {
						name.BorderColor(t.Danger)
					}
				})
				ui.Spacer(c)
				ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Text(c, msg(c, "settings.mcp.form.scope", nil)).
						FontSize(clientui.SettingsIntroSize).TextColor(t.TextMuted)
					ui.Text(c, msg(c, "settings.mcp.form.scopeGlobal", nil)).
						FontSize(clientui.SettingsIntroSize)
				})
			})
			mcpFieldLabel(c, msg(c, "settings.mcp.type", nil), func() {
				clientui.SettingsSelect(c, "mcp-form-kind", &d.mcpFormSelectOpen, 192,
					f.kind, kindItems, func(choice string) { f.kind = choice })
			})
			mcpFieldLabel(c, msg(c, "settings.mcp.form.timeout", nil), func() {
				ui.TextInput(c.Key("mcp-form-timeout"), &f.timeout).
					Label(msg(c, "settings.mcp.form.timeout", nil)).
					Placeholder("30000").Width(192)
			})
			mcpFieldLabel(c, msg(c, "settings.mcp.form.protocolVersion", nil), func() {
				clientui.SettingsSelect(c, "mcp-form-version", &d.mcpFormVersionOpen, 192,
					f.protocolVersion, versionItems, func(choice string) { f.protocolVersion = choice })
			})
			// The workspace process-sharing switch with its hint line.
			ui.Column(c).FillWidth().Gap(4).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Switch(c.Key("mcp-form-isolation"), &f.isolation).
						Label(msg(c, "settings.mcp.form.shareProcess", nil))
					ui.Text(c, msg(c, "settings.mcp.form.shareProcess", nil)).
						FontSize(clientui.SettingsIntroSize).FontWeight(500).TextColor(t.TextMuted)
				})
				ui.Text(c, msg(c, "settings.mcp.form.shareProcessHint", nil)).
					FontSize(12).TextColor(t.TextMuted)
			})
			if f.kind == "stdio" {
				mcpFieldLabel(c, msg(c, "settings.mcp.command", nil), func() {
					ui.TextInput(c.Key("mcp-form-command"), &f.command).
						Label(msg(c, "settings.mcp.command", nil)).
						Placeholder(msg(c, "settings.mcp.form.commandPlaceholder", nil)).FillWidth()
				})
				mcpFieldLabel(c, msg(c, "settings.mcp.form.args", nil), func() {
					ui.TextInput(c.Key("mcp-form-args"), &f.args).
						Label(msg(c, "settings.mcp.form.args", nil)).
						Placeholder(msg(c, "settings.mcp.form.argsPlaceholder", nil)).FillWidth()
				})
			} else {
				mcpFieldLabel(c, msg(c, "settings.mcp.url", nil), func() {
					ui.TextInput(c.Key("mcp-form-url"), &f.url).
						Label(msg(c, "settings.mcp.url", nil)).
						Placeholder(msg(c, "settings.mcp.form.urlPlaceholder", nil)).FillWidth()
				})
			}
			d.mcpDisclosure(c)
		})
		if d.mcpFormErr != "" {
			settingsError(c, d.mcpFormErr)
		}
		d.mcpFormActions(c, editing)
	})
}

// mcpDisclosure is the collapsed optional section: a stdio server's
// environment values, or an HTTP server's headers, as a JSON object. The
// reference keeps the toggle, then rides the textarea eight below it with
// no second label.
func (d *Desktop) mcpDisclosure(c *ui.Context) {
	t := c.Theme()
	f := &d.mcpForm
	labelKey, textKey, binding, placeholder := "settings.mcp.form.envOptional", "mcp-form-env", &f.env, mcpEnvPlaceholder
	if f.kind != "stdio" {
		labelKey, textKey, binding, placeholder = "settings.mcp.form.headersOptional", "mcp-form-headers", &f.headers, mcpHeadersPlaceholder
	}
	ui.Column(c).FillWidth().Gap(8).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(4).Children(func() {
			toggle := ui.ButtonBase(c.Key("mcp-disclosure")).Justify(ui.Start).
				AlignItems(ui.Center).Gap(4).Label(msg(c, labelKey, nil))
			toggle.Children(func() {
				ui.Icon(c, icons.ChevronDown).FontSize(14).TextColor(t.TextMuted)
				ui.Text(c, msg(c, labelKey, nil)).FontSize(clientui.SettingsIntroSize).
					TextColor(t.TextMuted)
			})
			if toggle.Clicked() {
				d.mcpFormAdvanced = !d.mcpFormAdvanced
			}
		})
		if d.mcpFormAdvanced {
			ui.TextAreaBase(c.Key(textKey), binding).
				Height(96).FillWidth().Radius(8).
				BorderWidth(1).BorderColor(t.Border).Background(t.Background).
				FontSize(clientui.SettingsIntroSize).Font("monospace").
				Placeholder(placeholder).
				Label(msg(c, labelKey, nil))
			if _, ok := mcpStringMap(*binding); !ok {
				ui.Text(c, msg(c, "settings.mcp.form.envInvalid", nil)).
					FontSize(12).TextColor(t.Danger).Role(ui.RoleAlert)
			}
			return
		}
		if _, ok := mcpStringMap(*binding); !ok {
			ui.Text(c, msg(c, "settings.mcp.form.envInvalid", nil)).
				FontSize(12).TextColor(t.Danger).Role(ui.RoleAlert)
		}
	})
}

// The JSON snippets are code literals, not catalog copy: the reference keeps
// them out of its message catalogs too (McpServerForm.tsx envPlaceholder and
// the full-config placeholder).
const (
	mcpEnvPlaceholder     = "{\n  \"MY_API_KEY\": \"your-key\"\n}"
	mcpHeadersPlaceholder = "{\n  \"Authorization\": \"Bearer your-token\"\n}"
	mcpJSONPlaceholder    = "{\n  \"my-mcp-server\": {\n    \"type\": \"http\",\n    \"url\": \"https://example.com/mcp\"\n  }\n}"
)

// mcpJSONForm is the JSON mode's body: the full configuration textarea with
// its paste hint and parse errors.
func (d *Desktop) mcpJSONForm(c *ui.Context, editing bool) {
	t := c.Theme()
	ui.Column(c).FillWidth().Radius(clientui.SettingsCardRadius).
		BorderWidth(1).BorderColor(t.Border).Padding(16).Gap(16).Children(func() {
		mcpFieldLabel(c, msg(c, "settings.mcp.form.fullConfig", nil), func() {
			ui.TextAreaBase(c.Key("mcp-form-json"), &d.mcpFormJSONText).
				Height(336).FillWidth().Radius(8).
				BorderWidth(1).BorderColor(t.Border).Background(t.Background).
				FontSize(clientui.SettingsIntroSize).Font("monospace").
				Placeholder(mcpJSONPlaceholder).
				Label(msg(c, "settings.mcp.form.fullConfig", nil))
		})
		ui.Text(c, msg(c, "settings.mcp.form.pasteHint", map[string]any{
			"single":  `{"server-name": {…}}`,
			"wrapped": `{"mcpServers": {"server-name": {…}}}`,
		})).FontSize(clientui.SettingsIntroSize).TextColor(t.TextMuted)
		if _, errKey, errArgs := mcpJSONToForm(d.mcpFormJSONText); errKey != "" {
			ui.Text(c, msg(c, errKey, errArgs)).FontSize(clientui.SettingsIntroSize).
				TextColor(t.Danger).Role(ui.RoleAlert)
		}
		d.mcpFormActions(c, editing)
	})
}

// mcpFormToJSON renders the form as the paste-format draft the reference's
// form mode serializes to.
func mcpFormToJSON(f mcpFormState) string {
	name := strings.TrimSpace(f.name)
	if name == "" {
		name = "my-mcp-server"
	}
	config := map[string]any{"type": f.kind}
	if f.kind == "stdio" {
		config["command"] = strings.TrimSpace(f.command)
		if args := strings.Fields(f.args); len(args) > 0 {
			config["args"] = args
		}
	} else {
		config["url"] = strings.TrimSpace(f.url)
	}
	if env, ok := mcpStringMap(f.env); ok && len(env) > 0 {
		config["env"] = env
	}
	if headers, ok := mcpStringMap(f.headers); ok && len(headers) > 0 {
		config["headers"] = headers
	}
	if ms, err := strconv.ParseInt(strings.TrimSpace(f.timeout), 10, 64); err == nil && ms > 0 {
		config["timeoutMs"] = ms
	}
	if f.protocolVersion != "" {
		config["protocolVersion"] = f.protocolVersion
	}
	if f.isolation {
		config["isolation"] = "workspace"
	}
	if !f.enabled {
		config["enabled"] = false
	}
	data, err := json.MarshalIndent(map[string]any{name: config}, "", "  ")
	if err != nil {
		return "{}"
	}
	return string(data)
}

// mcpJSONToForm parses a JSON draft into the form. It accepts the three
// shapes the reference does — an mcpServers wrapper, a single-server map,
// and a bare configuration — and refuses a draft it cannot write back.
func mcpJSONToForm(text string) (mcpFormState, string, map[string]any) {
	form := mcpFormState{kind: "stdio"}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return form, "settings.mcp.form.jsonParseError", nil
	}
	var root map[string]any
	if err := json.Unmarshal([]byte(trimmed), &root); err != nil {
		return form, "settings.mcp.form.jsonParseError", nil
	}
	// An mcpServers wrapper must carry exactly one server and nothing else.
	if wrapped, has := root["mcpServers"]; has {
		servers, ok := wrapped.(map[string]any)
		if !ok || len(root) > 1 || len(servers) != 1 {
			return form, "settings.mcp.form.jsonMultipleServers", nil
		}
		for name, config := range servers {
			return mcpConfigToForm(name, config)
		}
	}
	// A single-server map: one entry whose value is an object, with no
	// configuration keys at the top level. Anything else without
	// configuration keys carries more than one server.
	configKeys := 0
	for _, key := range []string{"type", "url", "command", "args", "env", "headers", "timeoutMs",
		"enabled", "protocolVersion", "isolation"} {
		if _, has := root[key]; has {
			configKeys++
		}
	}
	if configKeys == 0 && len(root) == 1 {
		for name, config := range root {
			if _, ok := config.(map[string]any); ok {
				return mcpConfigToForm(name, config)
			}
		}
	}
	if configKeys == 0 {
		return form, "settings.mcp.form.jsonMultipleServers", nil
	}
	return mcpConfigToForm("", root)
}

// mcpConfigToForm reads one server's configuration object into the form.
func mcpConfigToForm(name string, raw any) (mcpFormState, string, map[string]any) {
	form := mcpFormState{kind: "stdio", enabled: true}
	config, ok := raw.(map[string]any)
	if !ok {
		return form, "settings.mcp.form.jsonInvalidServerConfig", nil
	}
	allowed := map[string]bool{
		"type": true, "url": true, "command": true, "args": true,
		"env": true, "headers": true, "timeoutMs": true, "enabled": true,
		"protocolVersion": true, "isolation": true,
	}
	for key := range config {
		if !allowed[key] {
			return form, "settings.mcp.form.jsonUnsupportedKey", map[string]any{"key": key}
		}
	}
	if name == "" {
		if text, _ := config["name"].(string); strings.TrimSpace(text) != "" {
			name = text
		}
	}
	form.name = strings.TrimSpace(name)
	if form.name == "" {
		return form, "settings.mcp.form.jsonMissingServerName", nil
	}
	// A bare configuration's transport follows the reference's inference: a
	// command is stdio, anything else is HTTP; an explicit sse cannot be
	// written back by this client.
	switch kind, _ := config["type"].(string); kind {
	case "stdio":
		form.kind = "stdio"
	case "http":
		form.kind = "http"
	case "", "sse":
		if kind == "sse" {
			return form, "settings.mcp.form.jsonUnsupportedType", nil
		}
		if _, hasCommand := config["command"]; hasCommand {
			form.kind = "stdio"
		} else {
			form.kind = "http"
		}
	default:
		return form, "settings.mcp.form.jsonUnsupportedType", nil
	}
	if command, ok := config["command"].(string); ok {
		form.command = command
	}
	if args := config["args"]; args != nil {
		list, ok := args.([]any)
		if !ok {
			return form, "settings.mcp.form.jsonInvalidServerConfig", nil
		}
		var texts []string
		for _, item := range list {
			text, ok := item.(string)
			if !ok {
				return form, "settings.mcp.form.jsonInvalidServerConfig", nil
			}
			texts = append(texts, text)
		}
		form.args = strings.Join(texts, " ")
	}
	if url, ok := config["url"].(string); ok {
		form.url = url
	}
	if env, ok := config["env"].(map[string]any); ok {
		form.env = mcpMapJSON(env)
	}
	if headers, ok := config["headers"].(map[string]any); ok {
		form.headers = mcpMapJSON(headers)
	}
	if ms, ok := config["timeoutMs"].(float64); ok && ms > 0 {
		form.timeout = strconv.FormatInt(int64(ms), 10)
	}
	// The protocol choice reads back through the same normalization the
	// config documents use: `auto` is empty, an unknown value is ignored.
	if version, ok := config["protocolVersion"].(string); ok {
		switch version {
		case "legacy", "2026-07-28":
			form.protocolVersion = version
		}
	}
	if isolation, ok := config["isolation"].(string); ok {
		form.isolation = isolation == "workspace"
	}
	if enabled, ok := config["enabled"].(bool); ok {
		form.enabled = enabled
	}
	return form, "", nil
}

// mcpMapJSON renders one string-valued object as the disclosure's text.
func mcpMapJSON(values map[string]any) string {
	out := make(map[string]string, len(values))
	for key, value := range values {
		if text, ok := value.(string); ok {
			out[key] = text
		}
	}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return ""
	}
	return string(data)
}

// mcpDialogs renders the page's dialogs while the MCP page is showing; the
// form is in-page, only the delete confirmation is a dialog.
func (d *Desktop) mcpDialogs(c *ui.Context) {
	if d.settingsNav != settingsPage("mcp") {
		return
	}
	d.mcpDeleteDialog(c)
	d.mcpResourcesDialog(c)
}

// mcpResourceRow is one listed resource, the wire entry copied field by
// field: the shell reaches the wire through clientkit only.
type mcpResourceRow struct {
	uri         string
	name        string
	description string
	mime        string
}

// mcpResourceContent is one read's first content item: the inline text, or
// the stored attachment's ID when the content was too large or binary.
type mcpResourceContent struct {
	uri          string
	mime         string
	text         string
	attachmentID string
}

// openMCPResources opens the resources dialog on one server and starts its
// listing fetch. It runs on the UI thread.
func (d *Desktop) openMCPResources(server *clientcore.ServerCore, workspace, name string) {
	d.mu.Lock()
	d.mcpResourcesOpen = name
	d.mcpResourcesServer = server
	d.mcpResourcesWS = workspace
	d.mcpResources = nil
	d.mcpResourcesErr = ""
	d.mcpResourcesTried = false
	d.mcpResourceRead = nil
	d.mcpResourceReadErr = ""
	d.mcpResourceReading = ""
	d.mu.Unlock()
	d.refreshMCPResources()
}

// refreshMCPResources fetches the open server's resource listing once per
// open: the tried mark gates it, and a failed fetch takes the mark back off.
func (d *Desktop) refreshMCPResources() {
	d.mu.Lock()
	server := d.mcpResourcesServer
	workspace := d.mcpResourcesWS
	name := d.mcpResourcesOpen
	if d.mcpResourcesTried || server == nil || name == "" {
		d.mu.Unlock()
		return
	}
	d.mcpResourcesTried = true
	d.mu.Unlock()
	go func() {
		list, err := server.Connection().ListMCPResources(context.Background(), workspace, name)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.mcpResourcesOpen != name {
				return // the dialog closed before the answer landed
			}
			if err != nil {
				d.mcpResourcesErr = err.Error()
				d.mcpResourcesTried = false
				return
			}
			rows := make([]mcpResourceRow, 0, len(list.Items))
			for _, resource := range list.Items {
				rows = append(rows, mcpResourceRow{
					uri:         resource.URI,
					name:        resource.Name,
					description: resource.Description.Or(""),
					mime:        resource.MimeType.Or(""),
				})
			}
			d.mcpResources = rows
			d.mcpResourcesErr = ""
		})
	}()
}

// readMCPResource reads one listed resource: the result's first content
// item lands in the dialog, text inline or a stored attachment's ID.
func (d *Desktop) readMCPResource(server *clientcore.ServerCore, workspace, name, uri string) {
	d.mu.Lock()
	d.mcpResourceReading = uri
	d.mcpResourceReadErr = ""
	d.mu.Unlock()
	go func() {
		contents, err := server.Connection().ReadMCPResource(context.Background(), workspace, name, uri)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.mcpResourcesOpen != name {
				return // the dialog closed before the answer landed
			}
			d.mcpResourceReading = ""
			if err != nil {
				d.mcpResourceReadErr = err.Error()
				return
			}
			if len(contents.Contents) == 0 {
				d.mcpResourceRead = nil
				d.mcpResourceReadErr = msgNow("settings.mcp.resources.empty", nil)
				return
			}
			item := contents.Contents[0]
			d.mcpResourceRead = &mcpResourceContent{
				uri:          item.URI,
				mime:         item.MimeType.Or(""),
				text:         item.Text.Or(""),
				attachmentID: string(item.AttachmentID.Or("")),
			}
		})
	}()
}

// mcpResourcesDialog is one server's resources: the listing with a read
// action per entry, and the read's text or attachment reference under it.
func (d *Desktop) mcpResourcesDialog(c *ui.Context) {
	d.mu.Lock()
	name := d.mcpResourcesOpen
	server := d.mcpResourcesServer
	workspace := d.mcpResourcesWS
	list := append([]mcpResourceRow(nil), d.mcpResources...)
	listErr := d.mcpResourcesErr
	tried := d.mcpResourcesTried
	read := d.mcpResourceRead
	readErr := d.mcpResourceReadErr
	reading := d.mcpResourceReading
	d.mu.Unlock()
	if name == "" {
		return
	}
	open := true
	clientui.Modal(c, "mcp-resources", &open, func() {
		if !open {
			d.mu.Lock()
			d.mcpResourcesOpen = ""
			d.mu.Unlock()
			return
		}
		t := c.Theme()
		ui.Column(c).Width(clientui.SettingsSearchDialogWidth).Padding(clientui.Space8).
			Gap(clientui.Space8).Children(func() {
			ui.Text(c, msg(c, "settings.mcp.resources.named", map[string]any{"name": name})).
				Bold().FontSize(clientui.SettingsIntroSize)
			if !tried {
				d.refreshMCPResources()
			}
			ui.Scroll(c).MaxHeight(320).Children(func() {
				ui.Column(c).FillWidth().Gap(clientui.Space4).Children(func() {
					switch {
					case listErr != "":
						ui.Text(c, listErr).FontSize(12).TextColor(t.Danger)
					case len(list) == 0:
						ui.Text(c, msg(c, "settings.mcp.resources.none", nil)).
							FontSize(12).TextColor(t.TextMuted)
					default:
						for i, resource := range list {
							resource := resource
							d.mcpResourceRowView(c, server, workspace, name, resource, i > 0, reading)
						}
					}
				})
			})
			d.mcpResourceReadView(c, read, readErr)
		})
	})
}

// mcpResourceRowView is one listed resource: the name and URI with its read
// action, and the description under them.
func (d *Desktop) mcpResourceRowView(c *ui.Context, server *clientcore.ServerCore, workspace, name string, resource mcpResourceRow, divider bool, reading string) {
	t := c.Theme()
	ui.Column(c.Key("mcp-resource-" + resource.uri)).FillWidth().Children(func() {
		if divider {
			ui.Box(c).Height(clientui.Hairline).FillWidth().Background(t.Border)
		}
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(clientui.Space8).
			Padding(clientui.Space4, 0).Children(func() {
			lead := ui.Column(c).Grow(1).MinWidth(0).Gap(2)
			lead.Children(func() {
				title := resource.name
				if title == "" {
					title = resource.uri
				}
				ui.Text(c, title).FontSize(clientui.SettingsIntroSize).SingleLine()
				ui.Text(c, resource.uri).FontSize(12).TextColor(t.TextMuted).SingleLine()
				if resource.description != "" {
					ui.Text(c, resource.description).FontSize(12).TextColor(t.TextMuted).SingleLine()
				}
			})
			readLabel := msg(c, "settings.mcp.resources.read", nil)
			if reading == resource.uri {
				readLabel = msg(c, "settings.mcp.resources.reading", nil)
			}
			if ui.Button(c.Key("mcp-read-"+resource.uri), readLabel).
				Disabled(reading != "").Clicked() {
				d.readMCPResource(server, workspace, name, resource.uri)
			}
		})
	})
}

// mcpResourceReadView is the read's outcome under the listing: the inline
// text in a capped scroll, the stored attachment's note with its open
// action, or the read's error.
func (d *Desktop) mcpResourceReadView(c *ui.Context, read *mcpResourceContent, readErr string) {
	if readErr != "" {
		ui.Text(c, readErr).FontSize(12).TextColor(c.Theme().Danger)
		return
	}
	if read == nil {
		return
	}
	t := c.Theme()
	if read.text != "" {
		ui.Box(c).FillWidth().Radius(6).BorderWidth(1).BorderColor(t.Border).
			Background(t.Surface).Children(func() {
			ui.Scroll(c).MaxHeight(220).Children(func() {
				ui.Text(c, read.text).FontSize(12).FillWidth()
			})
		})
		return
	}
	if read.attachmentID != "" {
		att := attachmentRef{name: read.uri, mime: read.mime, id: read.attachmentID}
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
			ui.Text(c, msg(c, "settings.mcp.resources.attachment", map[string]any{"id": read.attachmentID})).
				FontSize(12).TextColor(t.TextMuted).Grow(1).SingleLine()
			if ui.Button(c, msg(c, "settings.mcp.resources.open", nil)).Clicked() {
				d.openTextPane(att)
			}
		})
		return
	}
	ui.Text(c, msg(c, "settings.mcp.resources.empty", nil)).FontSize(12).TextColor(t.TextMuted)
}

// mcpDeleteDialog confirms the delete: the declaration goes away and the
// server stops running everywhere.
func (d *Desktop) mcpDeleteDialog(c *ui.Context) {
	if !d.mcpDeleteOpen {
		return
	}
	t := c.Theme()
	name := d.mcpDeleteName
	panel, _ := clientui.Modal(c, "mcp-delete", &d.mcpDeleteOpen, func() {
		settingsDialogFrame(c, 420, func() {
			ui.Text(c, msg(c, "settings.mcp.deleteConfirmTitle", map[string]any{"name": name})).
				Bold().FontSize(clientui.SettingsTitleSize - 6)
			ui.Text(c, msg(c, "settings.mcp.deleteConfirmBody", nil)).
				FontSize(clientui.SettingsIntroSize).TextColor(t.TextMuted).
				LineHeight(24.0 / 14.0)
			if d.mcpDeleteBusy {
				ui.Text(c, msg(c, "settings.mcp.deleting", nil)).FontSize(12).
					TextColor(t.TextMuted)
			}
			ui.Row(c).Gap(clientui.Space8).Children(func() {
				deleting := ui.PrimaryButton(c, msg(c, "settings.mcp.deleteConfirmAction", nil)).
					Disabled(d.mcpDeleteBusy)
				deleting.TextColor(t.Danger)
				if deleting.Clicked() {
					if server, _, ok := d.activeServer(); ok {
						if workspace, has := d.settingsWorkspaceString(server); has {
							d.submitMCPDelete(server, workspace, name)
						}
					}
				}
				if ui.Button(c, msg(c, "common.cancel", nil)).AutoFocus().Clicked() {
					d.mcpDeleteOpen = false
				}
				ui.Spacer(c)
			})
		})
	})
	panel.Width(420).Label(msg(c, "settings.mcp.deleteConfirmTitle", map[string]any{"name": name}))
}

// refreshMCP fetches the workspace's MCP servers once per workspace, the
// tried-map discipline the data pages share: the mark goes on before the
// fetch leaves, and an error takes it off so a later build retries.
func (d *Desktop) refreshMCP(server *clientcore.ServerCore, workspace string) {
	d.mu.Lock()
	if d.mcpTried == nil {
		d.mcpTried = map[string]bool{}
	}
	d.mcpTried[workspace] = true
	if d.mcpFetchedStamp == nil {
		d.mcpFetchedStamp = map[string]int64{}
	}
	d.mcpFetchedStamp[workspace] = server.MCPStamp()
	d.mu.Unlock()
	go func() {
		list, err := server.Connection().MCPServers(context.Background(), workspace)
		d.onMain(func() {
			d.mcpRefreshing = false
			d.mu.Lock()
			defer d.mu.Unlock()
			if err != nil {
				d.mcpErr = err.Error()
				delete(d.mcpTried, workspace)
				return
			}
			d.mcpErr = ""
			rows := make([]mcpRow, 0, len(list.Servers))
			for _, entry := range list.Servers {
				row := mcpRow{
					name:                    entry.Name,
					source:                  string(entry.Source),
					state:                   string(entry.State),
					targetHash:              entry.TargetHash.Or(""),
					err:                     entry.Error.Or(""),
					diagnostics:             entry.Diagnostics.Or(""),
					declaredProtocolVersion: string(entry.DeclaredProtocolVersion.Or("")),
					isolation:               string(entry.Isolation.Or("")),
				}
				if len(entry.Command) > 0 {
					row.command = append([]string(nil), entry.Command...)
				}
				if url := entry.URL.Or(""); url != "" {
					row.url = url
				}
				rows = append(rows, row)
			}
			d.mcpList = rows
		})
	}()
}

// toggleMCPServer applies one switch flip. The listing's state flips at
// once — connecting on enable, off or pending on disable — so the switch
// never rebounds, and the refetch carries the server's truth. It runs off
// the UI thread; the connect endpoint approves a pending project server
// when the state asks for it, so one call covers both directions.
func (d *Desktop) toggleMCPServer(server *clientcore.ServerCore, workspace string, row mcpRow, enable bool) {
	d.mu.Lock()
	for i := range d.mcpList {
		if d.mcpList[i].name == row.name {
			switch {
			case enable:
				d.mcpList[i].state = "connecting"
			case row.source == "project":
				d.mcpList[i].state = "needs_approval"
			default:
				d.mcpList[i].state = "disabled"
			}
			break
		}
	}
	d.mu.Unlock()
	go func() {
		var err error
		if enable {
			err = server.Connection().EnableMCPServer(context.Background(), workspace, row.name, row.targetHash)
		} else {
			err = server.Connection().DisableMCPServer(context.Background(), workspace, row.name)
		}
		d.onMain(func() {
			d.mu.Lock()
			if err != nil {
				d.mcpErr = err.Error()
				d.mu.Unlock()
				return
			}
			d.mcpErr = ""
			delete(d.mcpTried, workspace)
			d.mu.Unlock()
		})
	}()
}

// submitMCPForm creates or replaces the declaration. An edit replaces the
// existing declaration explicitly and preserves its off switch. It runs
// off the UI thread.
func (d *Desktop) submitMCPForm(server *clientcore.ServerCore, workspace string) {
	if d.mcpFormBusy {
		return
	}
	form := d.mcpForm
	if d.mcpFormJSON {
		parsed, errKey, _ := mcpJSONToForm(d.mcpFormJSONText)
		if errKey != "" {
			return
		}
		form = parsed
	}
	editing := d.mcpFormEdit
	input := mcpInputOf(form)
	input.Replace = editing != ""
	if editing != "" {
		// An edit preserves the listing's switch: a disabled server stays
		// disabled through a replaced declaration.
		d.mu.Lock()
		for _, row := range d.mcpList {
			if row.name == editing {
				input.Disabled = row.state == "disabled"
				break
			}
		}
		d.mu.Unlock()
	} else if d.mcpFormJSON {
		// A JSON draft's explicit off switch carries into a new declaration.
		input.Disabled = !form.enabled
	}
	d.mcpFormBusy = true
	d.mcpFormErr = ""
	go func() {
		err := server.Connection().CreateMCPServer(context.Background(), workspace, input)
		d.onMain(func() {
			d.mcpFormBusy = false
			if err != nil {
				d.mcpFormErr = err.Error()
				return
			}
			d.mcpFormOpen = false
			d.mu.Lock()
			delete(d.mcpTried, workspace)
			d.mu.Unlock()
		})
	}()
}

// submitMCPDelete removes one global declaration. It runs off the UI thread.
func (d *Desktop) submitMCPDelete(server *clientcore.ServerCore, workspace, name string) {
	if d.mcpDeleteBusy {
		return
	}
	d.mcpDeleteBusy = true
	go func() {
		err := server.Connection().DeleteMCPServer(context.Background(), workspace, name)
		d.onMain(func() {
			d.mcpDeleteBusy = false
			if err != nil {
				d.mcpFormErr = err.Error()
				return
			}
			d.mcpDeleteOpen = false
			d.mcpDeleteName = ""
			d.mcpFormOpen = false
			d.mcpFormEdit = ""
			d.mu.Lock()
			delete(d.mcpTried, workspace)
			d.mu.Unlock()
		})
	}()
}
