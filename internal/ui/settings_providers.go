package ui

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The Providers & Models page: a ZCode-style split view. The title bar carries
// the add-provider icon; the left column lists the providers the user has
// configured or that are already usable, with a search that also reaches the
// catalog; the right column is the selected provider's detail. Models live in
// the detail and are edited through a modal.

const (
	providerDialogWidth = 560
	// providerSearchIconSize is the search glyph beside the provider list.
	providerSearchIconSize float32 = 14
)

// providerIDPattern is the accepted provider ID shape, matching the server's.
var providerIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// providerRow is one provider summary for the page.
type providerRow struct {
	id        string
	name      string
	protocol  string
	reason    string
	source    string
	available bool
	project   bool
}

// providerForm is the editor's fields, owned by the UI thread once the
// document lands. The credential value rides it too — it travels only
// through the write-only credential endpoint.
type providerForm struct {
	name       string
	protocol   string
	baseURL    string
	authType   string
	envNames   string
	disabled   bool
	credential string
}

// providerDocState is the selected provider's document and its form.
type providerDocState struct {
	id       string
	revision string
	source   string
	catalog  bool
	form     *providerForm
	original providerForm
}

// providerCreateForm is the add-provider draft. Its fields are UI-thread
// owned; the worker only records the outcome.
type providerCreateForm struct {
	id       string
	name     string
	protocol string
	baseURL  string
	authType string
	envNames string
	apiKey   string
}

// dirty reports whether the draft carries a value beyond its defaults.
func (f providerCreateForm) dirty() bool {
	return f.id != "" || f.name != "" || f.baseURL != "" || f.envNames != "" ||
		f.apiKey != "" || f.protocol != "openai-chat" || f.authType != "store"
}

// providerDiscard is a pending switch that would drop unsaved form input.
type providerDiscard struct {
	action string
	target string
}

// providerConfirm is a pending delete or reset.
type providerConfirm struct {
	id    string
	reset bool
}

// refreshProviders fetches the active server's redacted provider list once
// per server.
func (d *Desktop) refreshProviders(server *clientcore.ServerCore) {
	serverID := server.ID()
	d.mu.Lock()
	if d.providersTried == nil {
		d.providersTried = map[string]bool{}
	}
	d.providersTried[serverID] = true
	d.mu.Unlock()
	go func() {
		list, err := server.Connection().ProvidersIncludingCatalog(context.Background())
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if err != nil {
				d.providersErr = err.Error()
				delete(d.providersTried, serverID)
				return
			}
			d.providersErr = ""
			rows := make([]providerRow, 0, len(list.Providers))
			for _, summary := range list.Providers {
				source := string(summary.Source.Or(""))
				rows = append(rows, providerRow{
					id:        summary.ID,
					name:      summary.Name,
					protocol:  summary.Protocol,
					reason:    summary.Reason.Or(""),
					source:    source,
					available: summary.Available,
					project:   source == "project",
				})
			}
			d.providers = rows
		})
	}()
}

// providersPage is the settings page's split view.
func (d *Desktop) providersPage(c *ui.Context) {
	server, _, ok := d.activeServer()
	if !ok {
		settingsNote(c, "settings.servers.none", nil)
		return
	}
	d.mu.Lock()
	tried := d.providersTried[server.ID()]
	open := d.openProvider
	creating := d.providerCreating
	doc := d.providerDoc
	loading := d.providerDocLoading
	modelsLoading := d.providerModelsLoading
	models := d.providerModels
	d.mu.Unlock()

	if !tried {
		d.refreshProviders(server)
	}
	if open == "" && !creating {
		if first, ok := d.firstSelectableProvider(); ok {
			d.selectProvider(server, first)
			open = first
		}
	}
	if open != "" && doc == nil && !loading {
		d.loadProviderDocument(server, open)
	}
	if open != "" && doc != nil && models == nil && !modelsLoading {
		d.loadProviderModels(server, open)
	}

	ui.Column(c).Grow(1).FillWidth().Gap(clientui.Space16).Children(func() {
		d.providerTitleRow(c, server)
		clientui.SettingsSplit(c, clientui.SettingsSplitOptions{
			NavWidth:    clientui.ProviderNavWidth,
			NavInset:    clientui.ProviderNavInset,
			DetailInset: clientui.ProviderDetailInset,
			Nav: func() {
				ui.Column(c).Grow(1).FillHeight().Gap(clientui.ProviderNavRowGap).Children(func() {
					d.providerSearchRow(c)
					ui.Scroll(c).Grow(1).MinHeight(0).Children(func() {
						ui.Column(c).Gap(clientui.ProviderNavRowGap).FillWidth().
							Padding(0, clientui.ScrollbarGutter, 0, 0).Children(func() {
							d.providerList(c, server)
						})
					})
				})
			},
			Detail: func() {
				if creating {
					d.providerAddForm(c, server)
					return
				}
				d.providerDetail(c, server)
			},
		})
	})
}

// providerTitleRow is the page title and the add-provider icon.
func (d *Desktop) providerTitleRow(c *ui.Context, server *clientcore.ServerCore) {
	t := c.Theme()
	label := msg(c, "settings.providers.add", nil)
	ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
		ui.Text(c, msg(c, "settings.cat.providers", nil)).Bold().
			Role(ui.RoleHeading).Level(2).Grow(1)
		add := ui.ButtonBase(c.Key("provider-add")).
			Width(clientui.IconControlSize).Height(clientui.IconControlSize).Radius(6).Center().
			Background(t.Accent).Label(label).Tooltip(label)
		add.Children(func() { ui.Icon(c, icons.Plus).FontSize(14).TextColor(t.AccentText) })
		if add.Clicked() {
			d.requestProviderDraft(server)
		}
	})
}

// providerSearchRow filters the list; an empty query shows configured and
// usable providers, while a query also reaches unconfigured catalog entries.
func (d *Desktop) providerSearchRow(c *ui.Context) {
	ui.Row(c).FillWidth().Gap(clientui.Space8).AlignItems(ui.Center).
		Padding(0, clientui.Space8).Children(func() {
		ui.Icon(c, icons.Search).FontSize(providerSearchIconSize).TextColor(c.Theme().TextMuted)
		ui.TextInput(c.Key("provider-search"), &d.providerSearch).
			Placeholder(msg(c, "settings.providers.search", nil)).
			Label(msg(c, "settings.providers.search", nil)).Grow(1).
			OnTextKey(func(k ui.TextKey) bool {
				if k.Key == ui.KeyEscape {
					d.providerSearch = ""
					return true
				}
				return false
			})
	})
}

// providerList renders the draft row and the visible providers.
func (d *Desktop) providerList(c *ui.Context, server *clientcore.ServerCore) {
	d.mu.Lock()
	rows := append([]providerRow(nil), d.providers...)
	open := d.openProvider
	creating := d.providerCreating
	err := d.providersErr
	d.mu.Unlock()
	if err != "" {
		ui.Text(c, err).TextColor(c.Theme().Danger).FontSize(12).Role(ui.RoleAlert).Label(err)
		return
	}
	search := strings.ToLower(strings.TrimSpace(d.providerSearch))
	visible := make([]providerRow, 0, len(rows))
	for _, row := range rows {
		if search != "" {
			if !strings.Contains(strings.ToLower(row.id+" "+row.name), search) {
				continue
			}
		} else if row.source == "catalog" && !row.available && row.id != open {
			continue
		}
		visible = append(visible, row)
	}
	if creating {
		clientui.QuietRow(c, "provider-draft", true, func() {
			ui.Icon(c, icons.Plus).FontSize(14).TextColor(c.Theme().TextMuted)
			ui.Text(c, msg(c, "settings.providers.newProvider", nil)).Grow(1).SingleLine()
		})
	}
	for _, row := range visible {
		row := row
		entry := clientui.QuietRow(c, "provider-"+row.id, open == row.id && !creating, func() {
			name := row.name
			if name == "" {
				name = row.id
			}
			ui.Text(c, name).Grow(1).SingleLine().TruncateMiddle().Tooltip(name)
			if row.project {
				ui.Text(c, msg(c, "settings.providers.project", nil)).
					FontSize(11).TextColor(c.Theme().TextMuted)
			}
			d.providerStatusIcon(c, row)
		}).Height(clientui.ControlHeight)
		if entry.Clicked() {
			d.requestProviderSelect(server, row.id)
		}
	}
	if len(visible) == 0 && !creating {
		key := "settings.providers.noneConfigured"
		if search != "" {
			key = "settings.providers.noneSearch"
		}
		ui.Text(c, msg(c, key, nil)).FontSize(12).TextColor(c.Theme().TextMuted)
	}
}

// providerStatusIcon draws the availability mark: a distinct shape plus a
// tooltip, never color alone.
func (d *Desktop) providerStatusIcon(c *ui.Context, row providerRow) {
	t := c.Theme()
	icon := icons.CircleSlash
	color := t.TextMuted
	text := providerStatusText(c, row)
	switch {
	case row.available:
		icon, color = icons.CheckCircle, t.Success
	case strings.Contains(row.reason, "disabled"):
		icon = icons.PauseCircle
	}
	ui.Icon(c, icon).FontSize(14).TextColor(color).Label(text).Tooltip(text)
}

// providerStatusText is the localized status line.
func providerStatusText(c *ui.Context, row providerRow) string {
	if row.available {
		return msg(c, "settings.providers.available", nil)
	}
	if strings.Contains(row.reason, "disabled") {
		return msg(c, "settings.providers.disabled", nil)
	}
	if row.reason == "" {
		return msg(c, "settings.providers.unavailable", map[string]any{"reason": ""})
	}
	return msg(c, "settings.providers.unavailable", map[string]any{"reason": providerReasonText(c, row.reason)})
}

// providerReasonText localizes the stable availability reason codes.
func providerReasonText(c *ui.Context, reason string) string {
	switch reason {
	case "provider_unsupported_protocol":
		return msg(c, "settings.providers.reasonProtocol", nil)
	case "provider_base_url_missing":
		return msg(c, "settings.providers.reasonBaseURL", nil)
	case "provider_base_url_invalid":
		return msg(c, "settings.providers.reasonBaseURLInvalid", nil)
	case "provider_auth_missing":
		return msg(c, "settings.providers.reasonAuth", nil)
	case "provider_disabled", "model_disabled":
		return msg(c, "settings.providers.reasonDisabled", nil)
	case "provider_not_configured":
		return msg(c, "settings.providers.reasonNotConfigured", nil)
	}
	return reason
}

// selectProvider selects one provider and clears the detail's fetched state.
func (d *Desktop) selectProvider(server *clientcore.ServerCore, id string) {
	d.mu.Lock()
	d.openProvider = id
	d.providerCreating = false
	d.providerDoc = nil
	d.providerDocErr = ""
	d.providerDocLoading = false
	d.providerDocLoadingID = ""
	d.providerModels = nil
	d.providerModelsErr = ""
	d.providerModelsRevision = ""
	d.providerModelsExpanded = false
	d.providersNote = ""
	d.providersErr = ""
	d.mu.Unlock()
}

// loadProviderDocument fetches the selected provider's document once.
func (d *Desktop) loadProviderDocument(server *clientcore.ServerCore, id string) {
	d.mu.Lock()
	if d.providerDocLoading && d.providerDocLoadingID == id {
		d.mu.Unlock()
		return
	}
	d.providerDocLoading = true
	d.providerDocLoadingID = id
	d.providerDocErr = ""
	d.mu.Unlock()
	go func() {
		doc, err := server.Connection().ProviderDocument(context.Background(), id)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.providerDocLoadingID == id {
				d.providerDocLoading = false
				d.providerDocLoadingID = ""
			}
			if d.openProvider != id {
				return
			}
			if err != nil {
				d.providerDocErr = providerErrorText(err.Error())
				return
			}
			form := &providerForm{
				name:     doc.Provider.Name.Or(""),
				protocol: doc.Provider.Protocol,
				baseURL:  doc.Provider.BaseURL,
				authType: doc.Provider.Auth.Type,
				envNames: strings.Join(doc.Provider.Auth.Env, ", "),
				disabled: doc.Provider.Disabled,
			}
			d.providerDoc = &providerDocState{
				id:       doc.ID,
				revision: doc.Revision,
				source:   string(doc.Source),
				catalog:  doc.Catalog.Or(false),
				form:     form,
				original: *form,
			}
		})
	}()
}

// requestProviderSelect switches the detail, confirming a dirty form first.
func (d *Desktop) requestProviderSelect(server *clientcore.ServerCore, id string) {
	if d.providerDirty() {
		d.mu.Lock()
		d.providerDiscard = &providerDiscard{action: "select", target: id}
		d.providerDiscardOpen = true
		d.mu.Unlock()
		return
	}
	d.selectProvider(server, id)
}

// requestProviderDraft opens the add draft, confirming a dirty form first.
func (d *Desktop) requestProviderDraft(server *clientcore.ServerCore) {
	if d.providerCreating {
		d.mu.Lock()
		d.providerCreateFocus = true
		d.mu.Unlock()
		return
	}
	if d.providerDirty() {
		d.mu.Lock()
		d.providerDiscard = &providerDiscard{action: "draft"}
		d.providerDiscardOpen = true
		d.mu.Unlock()
		return
	}
	d.beginProviderDraft(server)
}

// beginProviderDraft starts the add form and fetches the global revision.
func (d *Desktop) beginProviderDraft(server *clientcore.ServerCore) {
	d.mu.Lock()
	d.providerCreating = true
	d.providerReturn = d.openProvider
	d.openProvider = ""
	d.providerDoc = nil
	d.providerDocErr = ""
	d.providerDocLoading = false
	d.providerDocLoadingID = ""
	d.providerModels = nil
	d.providerModelsErr = ""
	d.providerCreate = providerCreateForm{protocol: "openai-chat", authType: "store"}
	d.providerCreateRevision = ""
	d.providerCreateErr = ""
	d.providerCreateBusy = false
	d.providerCreateFocus = true
	d.providerSearch = ""
	d.providersNote = ""
	d.providersErr = ""
	d.mu.Unlock()
	d.loadProviderCreateRevision(server)
}

// loadProviderCreateRevision reads the revision the create writes against.
func (d *Desktop) loadProviderCreateRevision(server *clientcore.ServerCore) {
	d.mu.Lock()
	d.providerCreateErr = ""
	d.mu.Unlock()
	go func() {
		revision, err := server.Connection().Config(context.Background())
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if !d.providerCreating {
				return
			}
			if err != nil {
				d.providerCreateErr = providerErrorText(err.Error())
				return
			}
			d.providerCreateRevision = revision.Revision
		})
	}()
}

// cancelProviderDraft closes the draft and restores the previous selection.
func (d *Desktop) cancelProviderDraft(server *clientcore.ServerCore) {
	d.mu.Lock()
	previous := d.providerReturn
	d.providerCreating = false
	d.providerCreate = providerCreateForm{}
	d.providerCreateErr = ""
	d.providerCreateRevision = ""
	d.mu.Unlock()
	if previous != "" {
		d.selectProvider(server, previous)
	}
}

// providerDirty reports whether the visible form has unsaved input.
func (d *Desktop) providerDirty() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.providerCreating {
		return d.providerCreate.dirty()
	}
	if d.providerDoc == nil || d.providerDoc.form == nil {
		return false
	}
	return *d.providerDoc.form != d.providerDoc.original
}

// providerDetail renders the selected provider's editor and models.
func (d *Desktop) providerDetail(c *ui.Context, server *clientcore.ServerCore) {
	d.mu.Lock()
	doc := d.providerDoc
	err := d.providerDocErr
	pageErr := d.providersErr
	loading := d.providerDocLoading
	note := d.providersNote
	d.mu.Unlock()
	if err != "" {
		settingsError(c, err)
		if ui.Button(c, msg(c, "settings.providers.retry", nil)).Clicked() {
			d.mu.Lock()
			d.providerDocErr = ""
			d.providerDoc = nil
			d.mu.Unlock()
		}
	}
	if pageErr != "" && pageErr != err {
		settingsError(c, pageErr)
	}
	if doc == nil {
		if loading {
			ui.Text(c, "…").TextColor(c.Theme().TextMuted)
			return
		}
		if err == "" {
			_, hasSelectable := d.firstSelectableProvider()
			search := strings.TrimSpace(d.providerSearch)
			ui.Column(c).Grow(1).Center().Gap(clientui.Space12).Children(func() {
				if hasSelectable {
					ui.Text(c, msg(c, "settings.providers.selectHint", nil)).
						TextColor(c.Theme().TextMuted)
					return
				}
				if search != "" {
					ui.Text(c, msg(c, "settings.providers.noneSearch", nil)).
						TextColor(c.Theme().TextMuted)
					return
				}
				ui.Text(c, msg(c, "settings.providers.emptyTitle", nil)).
					FontSize(20).FontWeight(500)
				ui.Text(c, msg(c, "settings.providers.emptyBody", nil)).
					FontSize(12).TextColor(c.Theme().TextMuted)
				if ui.Button(c, msg(c, "settings.providers.add", nil)).Clicked() {
					d.requestProviderDraft(server)
				}
			})
		}
		return
	}
	if note != "" {
		settingsSuccess(c, note)
	}
	row, _ := d.providerRowByID(doc.id)
	readOnly := doc.source == "project"
	ui.Column(c).Grow(1).FillHeight().Gap(clientui.Space12).Children(func() {
		ui.Column(c).FillWidth().Gap(clientui.Space2).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
				name := doc.form.name
				if name == "" {
					name = doc.id
				}
				ui.Text(c, name).Bold().FontSize(16).Grow(1).SingleLine().TruncateMiddle().Tooltip(name)
				d.providerStatusIcon(c, row)
			})
			ui.Row(c).FillWidth().Gap(clientui.Space8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, doc.id).FontSize(11).TextColor(c.Theme().TextMuted).SingleLine()
				ui.Text(c, providerSourceText(c, doc.source)).FontSize(11).
					TextColor(c.Theme().TextMuted)
			})
		})
		ui.Scroll(c).Grow(1).MinHeight(0).Children(func() {
			ui.Column(c).FillWidth().Gap(clientui.Space24).
				Padding(0, clientui.ScrollbarGutter, 0, 0).Children(func() {
				if readOnly {
					settingsNote(c, "settings.providers.errManaged", nil)
				}
				// A catalog provider with no configuration is opened to set its
				// credential, so connection comes first; a configured provider is
				// opened to manage its models.
				if doc.source == "catalog" {
					d.providerConnectionForm(c, server, doc, readOnly)
					d.providerModelsSection(c, server, doc)
				} else {
					d.providerModelsSection(c, server, doc)
					d.providerConnectionForm(c, server, doc, readOnly)
				}
				if !readOnly {
					d.providerDangerSection(c, doc)
				}
			})
		})
		if !readOnly {
			d.providerFooter(c, server, doc)
		}
	})
}

// providerProtocolSelect is the compact API-format choice: a 32-high input-
// like button with a chevron, matching ZCode's select rather than three radio
// rows.
func providerProtocolSelect(c *ui.Context, key string, value *string, disabled bool) {
	t := c.Theme()
	label := providerProtocolLabel(*value)
	button := ui.ButtonBase(c.Key(key)).FillWidth().Height(clientui.ControlHeight).Radius(6).
		Padding(clientui.Space4, clientui.Space12).
		BorderWidth(1).BorderColor(t.Border).Background(clientui.InputSurface(t)).
		AlignItems(ui.Center).Disabled(disabled)
	button.Label(label)
	switch {
	case button.Pressed():
		button.Background(t.SurfacePressed)
	case button.Hovered():
		button.Background(t.SurfaceHover)
	}
	button.Children(func() {
		ui.Text(c, label).FontSize(13).Grow(1)
		ui.Icon(c, icons.ChevronDown).FontSize(14).TextColor(t.TextMuted)
	})
	button.PopoverMenuButton(func(m *ui.Menu) {
		for _, option := range []string{"openai-chat", "openai-responses", "anthropic-messages"} {
			option := option
			item := m.Item(providerProtocolLabel(option))
			if *value == option {
				item.Trailing(menuCheckMark)
			}
			if item.Chosen() {
				*value = option
			}
		}
	})
}

// providerProtocolLabel is the display name for one wire protocol.
func providerProtocolLabel(protocol string) string {
	switch protocol {
	case "openai-responses":
		return "OpenAI Responses"
	case "anthropic-messages":
		return "Anthropic Messages"
	default:
		return "OpenAI Chat"
	}
}

// providerSourceText localizes the document source.
func providerSourceText(c *ui.Context, source string) string {
	switch source {
	case "catalog":
		return msg(c, "settings.providers.sourceCatalog", nil)
	case "project":
		return msg(c, "settings.providers.sourceProject", nil)
	default:
		return msg(c, "settings.providers.sourceConfigured", nil)
	}
}

// providerConnectionForm renders the provider fields. The shared field
// primitive owns the label-to-control gap; fields sit twelve DIPs apart.
func (d *Desktop) providerConnectionForm(c *ui.Context, server *clientcore.ServerCore, doc *providerDocState, readOnly bool) {
	form := doc.form
	field := func(labelKey string, build func()) {
		clientui.SettingsField(c, msg(c, labelKey, nil), build)
	}
	ui.Column(c).FillWidth().Gap(clientui.Space12).Children(func() {
		ui.Text(c, msg(c, "settings.providers.connection", nil)).Bold().
			Role(ui.RoleHeading).Level(3)
		field("settings.providers.name", func() {
			ui.TextInput(c.Key("prov-name"), &form.name).
				Label(msg(c, "settings.providers.name", nil)).Disabled(readOnly)
		})
		field("settings.providers.protocol", func() {
			providerProtocolSelect(c, "prov-protocol", &form.protocol, readOnly)
		})
		field("settings.providers.baseURL", func() {
			ui.TextInput(c.Key("prov-url"), &form.baseURL).
				Label(msg(c, "settings.providers.baseURL", nil)).Disabled(readOnly)
		})
		if !readOnly {
			field("settings.providers.authentication", func() {
				auth := form.authType
				ui.RadioGroup(c, func() {
					ui.Row(c).Gap(clientui.Space12).Wrap().Children(func() {
						ui.Radio(c, &auth, "none", msg(c, "settings.providers.authNone", nil))
						ui.Radio(c, &auth, "env", msg(c, "settings.providers.authEnv", nil))
						ui.Radio(c, &auth, "store", msg(c, "settings.providers.authStore", nil))
					})
				})
				form.authType = auth
			})
			if form.authType == "env" {
				field("settings.providers.envNames", func() {
					ui.TextInput(c.Key("prov-env"), &form.envNames).
						Label(msg(c, "settings.providers.envNames", nil)).Placeholder("OPENAI_API_KEY")
				})
			}
			ui.Checkbox(c, &form.disabled, msg(c, "settings.providers.disabled", nil))

			ui.Column(c).FillWidth().Gap(clientui.Space4).Children(func() {
				ui.Text(c, msg(c, "settings.providers.auth", nil)).Bold().Role(ui.RoleHeading).Level(3)
				settingsNote(c, "settings.providers.credentialHint", nil)
			})
			d.mu.Lock()
			if d.providerCredReset {
				d.providerCredReset = false
				form.credential = ""
			}
			d.mu.Unlock()
			field("settings.providers.credential", func() {
				ui.TextInput(c.Key("prov-credential"), &form.credential).
					Label(msg(c, "settings.providers.credential", nil)).Password()
			})
			ui.Row(c).Gap(clientui.Space8).Wrap().Children(func() {
				if ui.Button(c, msg(c, "settings.providers.credentialSave", nil)).
					Height(clientui.ControlHeight).
					Disabled(strings.TrimSpace(form.credential) == "").Clicked() {
					d.storeProviderCredential(server, doc.id, strings.TrimSpace(form.credential))
				}
				if ui.Button(c, msg(c, "settings.providers.credentialRemove", nil)).
					Height(clientui.ControlHeight).Clicked() {
					d.removeProviderCredential(server, doc.id)
				}
			})
		}
	})
}

// providerFooter is the fixed save bar.
func (d *Desktop) providerFooter(c *ui.Context, server *clientcore.ServerCore, doc *providerDocState) {
	d.mu.Lock()
	saving := d.providerSaving
	d.mu.Unlock()
	dirty := doc.form != nil && *doc.form != doc.original
	ui.Row(c).FillWidth().Gap(clientui.Space8).AlignItems(ui.Center).
		Padding(clientui.Space12, 0, 0, 0).
		BorderWidth(1, 0, 0, 0).BorderColor(c.Theme().Border).Children(func() {
		if ui.Button(c, msg(c, "settings.providers.revert", nil)).
			Height(clientui.ControlHeight).Disabled(!dirty).Clicked() {
			d.mu.Lock()
			*doc.form = doc.original
			d.mu.Unlock()
		}
		ui.Spacer(c)
		if ui.PrimaryButton(c, msg(c, "settings.providers.save", nil)).
			Height(clientui.ControlHeight).Disabled(!dirty || saving).Clicked() {
			d.saveProvider(server, doc)
		}
	})
}

// providerDangerSection is the delete or reset area. A catalog provider with
// no configuration entry has nothing to remove.
func (d *Desktop) providerDangerSection(c *ui.Context, doc *providerDocState) {
	if doc.source == "catalog" {
		return
	}
	clientui.SettingsSection(c, msg(c, "settings.providers.danger", nil), func() {
		ui.Row(c).Gap(clientui.Space8).Wrap().Children(func() {
			if doc.catalog {
				if ui.Button(c, msg(c, "settings.providers.reset", nil)).
					Height(clientui.ControlHeight).Clicked() {
					d.mu.Lock()
					d.providerConfirm = &providerConfirm{id: doc.id, reset: true}
					d.providerConfirmOpen = true
					d.mu.Unlock()
				}
			}
			if ui.Button(c, msg(c, "settings.providers.delete", nil)).
				Height(clientui.ControlHeight).
				TextColor(c.Theme().Danger).Clicked() {
				d.mu.Lock()
				d.providerConfirm = &providerConfirm{id: doc.id}
				d.providerConfirmOpen = true
				d.mu.Unlock()
			}
		})
	})
}

// firstSelectableProvider is the first row the current list shows: the first
// search match, or the first configured or usable provider when the search is
// empty.
func (d *Desktop) firstSelectableProvider() (string, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	search := strings.ToLower(strings.TrimSpace(d.providerSearch))
	for _, row := range d.providers {
		if search != "" {
			if strings.Contains(strings.ToLower(row.id+" "+row.name), search) {
				return row.id, true
			}
			continue
		}
		if row.source != "catalog" || row.available {
			return row.id, true
		}
	}
	return "", false
}

// providerRowByID reads one row's summary.
func (d *Desktop) providerRowByID(id string) (providerRow, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, row := range d.providers {
		if row.id == id {
			return row, true
		}
	}
	return providerRow{}, false
}

// providerAddForm renders the new-provider draft in the detail column.
func (d *Desktop) providerAddForm(c *ui.Context, server *clientcore.ServerCore) {
	d.mu.Lock()
	form := d.providerCreate
	err := d.providerCreateErr
	revision := d.providerCreateRevision
	busy := d.providerCreateBusy
	focus := d.providerCreateFocus
	field := d.providerCreateField
	d.providerCreateFocus = false
	d.providerCreateField = ""
	d.mu.Unlock()
	ui.Column(c).Grow(1).FillHeight().Children(func() {
		ui.Column(c).Grow(1).FillHeight().Gap(clientui.Space12).Children(func() {
			ui.Text(c, msg(c, "settings.providers.newProvider", nil)).Bold().
				Role(ui.RoleHeading).Level(2)
			if err != "" {
				settingsError(c, err)
				if revision == "" && ui.Button(c, msg(c, "settings.providers.retry", nil)).Clicked() {
					d.loadProviderCreateRevision(server)
				}
			}
			ui.Scroll(c).Grow(1).MinHeight(0).Children(func() {
				ui.Column(c).FillWidth().Gap(clientui.Space12).
					Padding(0, clientui.ScrollbarGutter, 0, 0).Children(func() {
					clientui.SettingsField(c, msg(c, "settings.providers.id", nil), func() {
						id := ui.TextInput(c.Key("prov-new-id"), &d.providerCreate.id).
							Label(msg(c, "settings.providers.id", nil)).
							Placeholder(msg(c, "settings.providers.idPlaceholder", nil))
						if focus || field == "id" {
							id.AutoFocus()
						}
						settingsNote(c, "settings.providers.idHint", nil)
					})
					clientui.SettingsField(c, msg(c, "settings.providers.name", nil), func() {
						ui.TextInput(c.Key("prov-new-name"), &d.providerCreate.name).
							Label(msg(c, "settings.providers.name", nil))
					})
					clientui.SettingsField(c, msg(c, "settings.providers.protocol", nil), func() {
						providerProtocolSelect(c, "prov-new-protocol", &d.providerCreate.protocol, false)
					})
					clientui.SettingsField(c, msg(c, "settings.providers.baseURL", nil), func() {
						baseURL := ui.TextInput(c.Key("prov-new-url"), &d.providerCreate.baseURL).
							Label(msg(c, "settings.providers.baseURL", nil)).
							Placeholder(msg(c, "settings.providers.baseURLPlaceholder", nil))
						if field == "baseURL" {
							baseURL.AutoFocus()
						}
						settingsNote(c, "settings.providers.baseURLHint", nil)
					})
					clientui.SettingsField(c, msg(c, "settings.providers.authentication", nil), func() {
						auth := d.providerCreate.authType
						ui.RadioGroup(c, func() {
							ui.Row(c).Gap(clientui.Space12).Wrap().Children(func() {
								ui.Radio(c, &auth, "store", msg(c, "settings.providers.authStore", nil))
								ui.Radio(c, &auth, "env", msg(c, "settings.providers.authEnv", nil))
								ui.Radio(c, &auth, "none", msg(c, "settings.providers.authNone", nil))
							})
						})
						d.providerCreate.authType = auth
					})
					if d.providerCreate.authType == "env" {
						clientui.SettingsField(c, msg(c, "settings.providers.envNames", nil), func() {
							env := ui.TextInput(c.Key("prov-new-env"), &d.providerCreate.envNames).
								Label(msg(c, "settings.providers.envNames", nil)).Placeholder("OPENAI_API_KEY")
							if field == "env" {
								env.AutoFocus()
							}
						})
					}
					if d.providerCreate.authType == "store" {
						clientui.SettingsField(c, msg(c, "settings.providers.apiKey", nil), func() {
							ui.TextInput(c.Key("prov-new-key"), &d.providerCreate.apiKey).
								Label(msg(c, "settings.providers.apiKey", nil)).Password()
							settingsNote(c, "settings.providers.credentialHint", nil)
						})
					}
				})
			})
		})
		ui.Row(c).FillWidth().Gap(clientui.Space8).AlignItems(ui.Center).
			Padding(clientui.Space12, 0, 0, 0).
			BorderWidth(1, 0, 0, 0).BorderColor(c.Theme().Border).Children(func() {
			if ui.Button(c, msg(c, "common.cancel", nil)).
				Height(clientui.ControlHeight).Clicked() {
				d.requestCancelDraft(server)
			}
			ui.Spacer(c)
			disabled := busy || revision == "" || form.id == "" || form.baseURL == ""
			if ui.PrimaryButton(c, msg(c, "settings.providers.createAction", nil)).
				Height(clientui.ControlHeight).Disabled(disabled).Clicked() {
				d.submitProviderDraft(server)
			}
		})
	})
}

// requestCancelDraft cancels the add form, confirming dirty input.
func (d *Desktop) requestCancelDraft(server *clientcore.ServerCore) {
	if d.providerCreate.dirty() {
		d.mu.Lock()
		d.providerDiscard = &providerDiscard{action: "cancel-draft"}
		d.providerDiscardOpen = true
		d.mu.Unlock()
		return
	}
	d.cancelProviderDraft(server)
}

// submitProviderDraft validates and creates the provider, then stores the key.
func (d *Desktop) submitProviderDraft(server *clientcore.ServerCore) {
	d.mu.Lock()
	form := d.providerCreate
	revision := d.providerCreateRevision
	if field, key := validateProviderDraft(form); key != "" {
		d.providerCreateErr = msgNow(key, nil)
		d.providerCreateField = field
		d.mu.Unlock()
		return
	}
	for _, row := range d.providers {
		if row.id == form.id && row.source == "catalog" {
			d.providerCreateErr = msgNow("settings.providers.errCatalogID", nil)
			d.providerCreateField = "id"
			d.mu.Unlock()
			return
		}
	}
	d.providerCreateBusy = true
	d.providerCreateErr = ""
	d.mu.Unlock()
	go func() {
		doc, err := server.Connection().CreateProviderInput(context.Background(), form.id, clientkit.ProviderWriteInput{
			BaseRevision: revision,
			Name:         strings.TrimSpace(form.name),
			Protocol:     form.protocol,
			BaseURL:      strings.TrimSpace(form.baseURL),
			AuthType:     form.authType,
			AuthEnv:      envNamesOf(form.envNames),
		})
		if err != nil {
			d.onMain(func() {
				d.mu.Lock()
				d.providerCreateBusy = false
				d.providerCreateErr = providerErrorText(err.Error())
				if strings.Contains(err.Error(), "provider_exists") {
					d.providerCreateField = "id"
				}
				d.mu.Unlock()
			})
			return
		}
		var credentialErr error
		if form.authType == "store" && strings.TrimSpace(form.apiKey) != "" {
			credentialErr = server.Connection().StoreProviderCredential(context.Background(), form.id, strings.TrimSpace(form.apiKey))
		}
		d.onMain(func() {
			d.mu.Lock()
			d.providerCreateBusy = false
			d.providerCreating = false
			d.providerCreate = providerCreateForm{}
			d.providerCreateErr = ""
			d.providerCreateRevision = ""
			d.openProvider = doc.ID
			d.providerDoc = nil
			d.providerDocErr = ""
			d.providerDocLoading = false
			d.providerDocLoadingID = ""
			d.providerModels = nil
			d.providerModelsErr = ""
			d.providerModelsRevision = ""
			d.providerModelsExpanded = false
			d.providersNote = msgNow("settings.providers.added", nil)
			if credentialErr != nil {
				d.providersNote = ""
				d.providersErr = providerErrorText(credentialErr.Error())
			}
			if d.providersTried == nil {
				d.providersTried = map[string]bool{}
			}
			delete(d.providersTried, server.ID())
			if d.modelsTried != nil {
				delete(d.modelsTried, server.ID())
			}
			d.mu.Unlock()
		})
	}()
}

// validateProviderDraft checks the fields the add form owns.
func validateProviderDraft(form providerCreateForm) (field, key string) {
	if !providerIDPattern.MatchString(strings.TrimSpace(form.id)) {
		return "id", "settings.providers.errID"
	}
	if !validProviderBaseURL(form.baseURL) {
		return "baseURL", "settings.providers.errBaseURL"
	}
	if form.authType == "env" && len(envNamesOf(form.envNames)) == 0 {
		return "env", "settings.providers.errEnv"
	}
	return "", ""
}

// validProviderBaseURL mirrors the server's base URL shape: absolute http or
// https without userinfo or a fragment, and https on a public host.
func validProviderBaseURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
		return false
	}
	switch parsed.Scheme {
	case "https":
		return true
	case "http":
		host := parsed.Hostname()
		if strings.EqualFold(host, "localhost") {
			return true
		}
		ip := net.ParseIP(host)
		return ip != nil && (ip.IsLoopback() || ip.IsPrivate())
	default:
		return false
	}
}

// saveProvider writes the editor's fields through the structured PUT.
func (d *Desktop) saveProvider(server *clientcore.ServerCore, doc *providerDocState) {
	form := *doc.form
	d.mu.Lock()
	d.providerSaving = true
	d.providerDocErr = ""
	d.mu.Unlock()
	go func() {
		written, err := server.Connection().PutProviderInput(context.Background(), doc.id, clientkit.ProviderWriteInput{
			BaseRevision: doc.revision,
			Name:         strings.TrimSpace(form.name),
			Protocol:     form.protocol,
			BaseURL:      strings.TrimSpace(form.baseURL),
			AuthType:     form.authType,
			AuthEnv:      envNamesOf(form.envNames),
			Disabled:     form.disabled,
		})
		d.onMain(func() {
			d.mu.Lock()
			d.providerSaving = false
			if err != nil {
				d.providerDocErr = providerErrorText(err.Error())
				d.mu.Unlock()
				return
			}
			d.providerDocErr = ""
			d.providersNote = msgNow("settings.providers.saved", nil)
			if written != nil && d.providerDoc != nil && d.providerDoc.id == doc.id {
				d.providerDoc.revision = written.Revision
				d.providerDoc.source = "configured"
				d.providerDoc.original = *d.providerDoc.form
			}
			if d.providersTried == nil {
				d.providersTried = map[string]bool{}
			}
			delete(d.providersTried, server.ID())
			if d.modelsTried != nil {
				delete(d.modelsTried, server.ID())
			}
			d.mu.Unlock()
		})
	}()
}

// deleteProvider removes the entry or resets a catalog provider, after the
// confirmation dialog.
func (d *Desktop) deleteProvider(server *clientcore.ServerCore, id, baseRevision string) {
	go func() {
		err := server.Connection().DeleteProviderDocument(context.Background(), id, baseRevision)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if err != nil {
				d.providerDocErr = providerErrorText(err.Error())
				return
			}
			d.openProvider = ""
			d.providerDoc = nil
			d.providerDocErr = ""
			d.providerDocLoading = false
			d.providerDocLoadingID = ""
			d.providerModels = nil
			d.providerModelsErr = ""
			d.providerModelsRevision = ""
			d.providersNote = ""
			if d.providersTried == nil {
				d.providersTried = map[string]bool{}
			}
			delete(d.providersTried, server.ID())
			if d.modelsTried != nil {
				delete(d.modelsTried, server.ID())
			}
		})
	}()
}

// storeProviderCredential writes the credential value through the write-only
// endpoint. It runs off the UI thread; the view clears the field.
func (d *Desktop) storeProviderCredential(server *clientcore.ServerCore, id, value string) {
	go func() {
		err := server.Connection().StoreProviderCredential(context.Background(), id, value)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if err != nil {
				d.providersErr = providerErrorText(err.Error())
				d.providersNote = ""
				return
			}
			d.providersErr = ""
			d.providersNote = msgNow("settings.providers.stored", nil)
			d.providerCredReset = true
		})
	}()
}

// removeProviderCredential deletes the stored credential.
func (d *Desktop) removeProviderCredential(server *clientcore.ServerCore, id string) {
	go func() {
		err := server.Connection().DeleteProviderCredential(context.Background(), id)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if err != nil && !clientkitIsNotFound(err) {
				d.providersErr = providerErrorText(err.Error())
				return
			}
			d.providersErr = ""
			d.providersNote = msgNow("settings.providers.removed", nil)
		})
	}()
}

// envNamesOf splits the editor's environment names, on commas and spaces.
func envNamesOf(text string) []string {
	var names []string
	for _, name := range strings.FieldsFunc(text, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\n' || r == '\t'
	}) {
		if name != "" {
			names = append(names, name)
		}
	}
	return names
}

// clientkitIsNotFound reports whether err is the credential endpoint's 404.
func clientkitIsNotFound(err error) bool {
	var apiErr *clientkit.APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound
}

// providerErrorText is the editor's localized answer to a refused write.
func providerErrorText(err string) string {
	for code, key := range map[string]string{
		"provider_conflict":       "settings.providers.errConflict",
		"provider_default":        "settings.providers.errDefault",
		"provider_managed":        "settings.providers.errManaged",
		"provider_not_found":      "settings.providers.errUnknown",
		"provider_exists":         "settings.providers.errExists",
		"model_default":           "settings.providers.errModelDefault",
		"provider_not_ready":      "settings.providers.errNotReady",
		"provider_request_failed": "settings.providers.errRequestFailed",
		"model_invalid":           "settings.providers.errModelInvalid",
		"invalid_body":            "settings.providers.errInvalid",
	} {
		if strings.Contains(err, code) {
			return msgNow(key, nil)
		}
	}
	return err
}
