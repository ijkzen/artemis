package ui

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The Providers & Models page: a ZCode-style split view. The title bar carries
// the add-provider icon; the left column lists the providers the user
// configured, with a search over them; the right column is the selected
// provider's detail. Models live in the detail and are edited through a modal.
// The model catalog never contributes a provider entry.

const providerDialogWidth = 560

// providerIDAttempts is how many generated IDs one create may try before it
// gives up on the name: the base ID plus three numeric suffixes.
const providerIDAttempts = 3

// providerIDSeedLimit bounds the name-derived ID so a numeric collision
// suffix still fits the server's 64-character limit.
const providerIDSeedLimit = 56

// providerIdleDelay is how long typed text waits after the last keystroke
// before it saves, as the reference's idle save does.
const providerIdleDelay = 1200 * time.Millisecond

// providerRow is one provider summary for the page.
type providerRow struct {
	id        string
	name      string
	protocol  string
	reason    string
	source    string
	available bool
	project   bool
	// credential reports that the credential store holds a value for the
	// provider, which gives the editor something to clear.
	credential bool
}

// providerForm is the editor's fields, owned by the UI thread once the
// document lands. The credential value rides it too — it travels only
// through the write-only credential endpoint, so it never makes the form
// dirty.
type providerForm struct {
	name     string
	protocol string
	baseURL  string
	authType string
	envNames string
	enabled  bool
	// credential is the value typed into the write-only field, never the
	// stored one: the server does not return credentials.
	credential string
}

// saveable is the form state a provider write carries. The credential has
// its own endpoint and does not move with the document write.
func (f providerForm) saveable() providerForm {
	f.credential = ""
	return f
}

// providerFeedback is the detail pane's save feedback, pinned to the pane's
// bottom edge: a pending, success, or failure bar with an optional retry.
type providerFeedback struct {
	// state is "pending", "success", or "failure".
	state   string
	message string
	retry   func()
}

// providerDocState is the selected provider's document and its form.
type providerDocState struct {
	id       string
	revision string
	source   string
	form     *providerForm
	original providerForm
}

// providerCreateForm is the add-provider draft. Its fields are UI-thread
// owned; the worker only records the outcome. The provider ID and the
// credential source are derived from these fields rather than asked for: the
// ID is a slug of the name, and a non-empty key means the credential store.
type providerCreateForm struct {
	name     string
	protocol string
	baseURL  string
	apiKey   string
}

// dirty reports whether the draft carries a value beyond its defaults.
func (f providerCreateForm) dirty() bool {
	return f.name != "" || f.baseURL != "" || f.apiKey != "" || f.protocol != "openai-chat"
}

// providerConfirm is a pending delete.
type providerConfirm struct {
	id string
}

// refreshProviders refetches the provider list through a single-flight gate
// on ConfigStamp+CredentialsStamp (both monotonic counters, so their sum
// advances whenever either domain changes). It runs silently in the
// background without clearing the shown list or touching editor drafts.
func (d *Desktop) refreshProviders(server *clientcore.ServerCore) {
	serverID := server.ID()
	stamp := server.ConfigStamp() + server.CredentialsStamp()
	d.mu.Lock()
	tok, start := clientcore.BeginFetchGate(&d.providersTried, serverID, stamp)
	d.mu.Unlock()
	if !start {
		return
	}
	go func() {
		list, err := server.Connection().Providers(context.Background())
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if !clientcore.DoneFetchGate(&d.providersTried, serverID, tok) {
				return
			}
			if err != nil {
				d.providersErr = err.Error()
				return
			}
			d.providersErr = ""
			rows := make([]providerRow, 0, len(list.Providers))
			for _, summary := range list.Providers {
				source := string(summary.Source.Or(""))
				rows = append(rows, providerRow{
					id:         summary.ID,
					name:       summary.Name,
					protocol:   summary.Protocol,
					reason:     summary.Reason.Or(""),
					source:     source,
					available:  summary.Available,
					project:    source == "project",
					credential: summary.Auth.Configured && summary.Auth.Source.Or("") == "store",
				})
			}
			d.providers = rows
		})
	}()
}

// refreshProviderDetailIfStale reloads the open provider's document and
// models when an external config edit bumped ConfigStamp. The caller only
// calls it with no inline field focused; loadProviderDocument re-checks the
// draft is still clean before applying so an unsaved keystroke is never lost.
func (d *Desktop) refreshProviderDetailIfStale(server *clientcore.ServerCore) {
	d.mu.Lock()
	open := d.openProvider
	doc := d.providerDoc
	docStamp := d.providerDocFetchedStamp
	modelsStamp := d.providerModelsFetchedStamp
	modelsLoaded := d.providerModels != nil
	revision := server.ConfigStamp()
	d.mu.Unlock()
	if open == "" {
		return
	}
	if doc != nil && doc.id == open && docStamp != revision {
		d.loadProviderDocument(server, open)
	}
	if modelsLoaded && modelsStamp != revision {
		d.loadProviderModels(server, open)
	}
}

// providersPage is the settings page's split view.
func (d *Desktop) providersPage(c *ui.Context) {
	server, _, ok := d.activeServer()
	if !ok {
		settingsNote(c, "settings.servers.none", nil)
		return
	}
	d.mu.Lock()
	open := d.openProvider
	creating := d.providerCreating
	doc := d.providerDoc
	loading := d.providerDocLoading
	modelsLoading := d.providerModelsLoading
	models := d.providerModels
	d.mu.Unlock()

	// List refetches are stamp-gated inside refreshProviders and never touch
	// the form; the open detail refreshes only when no field is focused, and
	// its loader still refuses to overwrite a dirty draft.
	d.refreshProviders(server)
	if d.settingsFocus == "" && !creating {
		d.refreshProviderDetailIfStale(server)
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
}

// providersBar fills the panel's top bar: the section as the parent crumb,
// the open provider's name as the current one, and the add action at the
// trailing edge (the reference's header actions).
func (d *Desktop) providersBar(c *ui.Context) {
	t := c.Theme()
	d.mu.Lock()
	name := ""
	if doc := d.providerDoc; doc != nil {
		name = doc.form.name
	}
	creating := d.providerCreating
	d.mu.Unlock()
	crumbs := []clientui.SettingsCrumb{
		{Label: msg(c, "settings.cat.providers", nil)},
	}
	if creating {
		crumbs = append(crumbs, clientui.SettingsCrumb{Label: msg(c, "settings.providers.newProvider", nil)})
	} else if name != "" {
		crumbs = append(crumbs, clientui.SettingsCrumb{Label: name})
	}
	ui.Column(c).Grow(1).Children(func() {
		clientui.SettingsBreadcrumb(c, crumbs)
	})
	add := ui.ButtonBase(c.Key("provider-add")).
		Width(clientui.IconControlSize).Height(clientui.IconControlSize).Radius(6).Center().
		Background(t.Accent).Label(msg(c, "settings.providers.add", nil))
	add.Children(func() { ui.Icon(c, icons.Plus).FontSize(14).TextColor(t.AccentText) })
	if add.Clicked() {
		if server, _, ok := d.activeServer(); ok {
			d.requestProviderDraft(server)
		}
	}
	d.jumpScroll(add, "providers.add")
}

// providerSearchRow filters the configured provider list. The field is one
// box across the list: its magnifier sits inside the leading edge, and the
// scroll's gutter keeps its right edge on the provider rows below.
func (d *Desktop) providerSearchRow(c *ui.Context) {
	ui.Column(c).Padding(0, clientui.ScrollbarGutter, 0, 0).Children(func() {
		clientui.SearchField(c, clientui.SearchFieldOptions{
			Key:   "provider-search",
			Query: &d.providerSearch,
			Label: msg(c, "settings.providers.search", nil),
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
		if search != "" && !strings.Contains(strings.ToLower(row.id+" "+row.name), search) {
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
			clientui.Tooltip(c, ui.Text(c, name).Grow(1).SingleLine().TruncateMiddle(), name)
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
	clientui.Tooltip(c, ui.Icon(c, icon).FontSize(14).TextColor(color).Label(text), text)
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
	return clientui.ProviderReasonText(c, reason)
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
	d.settingsFocus = ""
	d.providerFeedback = nil
	d.providerCredentialVisible = false
	d.providerIdleToken++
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
	d.providerDocFetchedStamp = server.ConfigStamp()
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
				enabled:  !doc.Provider.Disabled,
			}
			if d.providerDoc != nil && d.providerDoc.id == id && d.providerDoc.form != nil {
				if d.settingsFocus != "" || *d.providerDoc.form != d.providerDoc.original {
					return // a draft started or gained focus mid-read: never clobber it
				}
			}
			d.providerDoc = &providerDocState{
				id:       doc.ID,
				revision: doc.Revision,
				source:   string(doc.Source),
				form:     form,
				original: *form,
			}
		})
	}()
}

// requestProviderSelect switches the detail. The editor saves itself, so any
// text the user typed but did not leave is flushed before the switch instead
// of being thrown away by a discard dialog.
func (d *Desktop) requestProviderSelect(server *clientcore.ServerCore, id string) {
	d.flushProviderEdits(server)
	d.selectProvider(server, id)
}

// requestProviderDraft opens the add draft, flushing pending edits first.
func (d *Desktop) requestProviderDraft(server *clientcore.ServerCore) {
	if d.providerCreating {
		d.mu.Lock()
		d.providerCreateFocus = true
		d.mu.Unlock()
		return
	}
	d.flushProviderEdits(server)
	d.beginProviderDraft(server)
}

// flushProviderEdits writes input that is still focused, so a switch or a new
// draft never drops text the user cannot see is unsaved. A typed credential
// goes to its own endpoint first, which may also switch the provider's source.
func (d *Desktop) flushProviderEdits(server *clientcore.ServerCore) {
	d.mu.Lock()
	doc := d.providerDoc
	credential := ""
	if doc != nil {
		credential = strings.TrimSpace(doc.form.credential)
	}
	d.mu.Unlock()
	if doc == nil {
		return
	}
	if credential != "" {
		d.storeProviderCredential(server, doc, credential)
		return
	}
	d.saveProviderDocument(server, doc)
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
	d.providerCreate = providerCreateForm{protocol: "openai-chat"}
	d.providerCreateRevision = ""
	d.providerCreateErr = ""
	d.providerCreateBusy = false
	d.providerCreateFocus = true
	d.providerSearch = ""
	d.providersNote = ""
	d.providersErr = ""
	d.settingsFocus = ""
	d.providerFeedback = nil
	d.providerCredentialVisible = false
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
		d.providerHeader(c, server, doc, row, readOnly)
		ui.Scroll(c).Grow(1).MinHeight(0).Children(func() {
			ui.Column(c).FillWidth().Gap(clientui.Space24).
				Padding(0, clientui.ScrollbarGutter, 0, 0).Children(func() {
				if readOnly {
					settingsNote(c, "settings.providers.errManaged", nil)
				}
				// A configured provider is opened to manage its models, so the
				// models come before the connection fields.
				d.providerModelsSection(c, server, doc)
				d.providerConnectionForm(c, server, doc, readOnly, row.credential)
			})
		})
		// The save feedback floats over the pane's bottom edge, as the
		// reference's sticky bar does, so it never pushes the content.
		d.providerFeedbackBar(c)
	})
}

// providerHeader is the pane's title row: the name and status, then the
// enable switch and the actions menu the reference keeps there.
func (d *Desktop) providerHeader(c *ui.Context, server *clientcore.ServerCore, doc *providerDocState, row providerRow, readOnly bool) {
	t := c.Theme()
	ui.Column(c).FillWidth().Gap(clientui.Space2).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(clientui.Space8).Children(func() {
			name := doc.form.name
			if name == "" {
				name = doc.id
			}
			clientui.Tooltip(c, ui.Text(c, name).Bold().FontSize(16).Grow(1).SingleLine().TruncateMiddle(), name)
			d.providerStatusIcon(c, row)
			if !readOnly {
				d.providerEnabledSwitch(c, server, doc)
				d.providerMenu(c, server, doc)
			}
		})
		ui.Row(c).FillWidth().Gap(clientui.Space8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, doc.id).FontSize(11).TextColor(t.TextMuted).SingleLine()
			ui.Text(c, providerSourceText(c, doc.source)).FontSize(11).
				TextColor(t.TextMuted)
		})
	})
}

// providerEnabledSwitch is the header switch that enables or disables the
// provider at once, as the reference's header switch does.
func (d *Desktop) providerEnabledSwitch(c *ui.Context, server *clientcore.ServerCore, doc *providerDocState) {
	form := doc.form
	label := msg(c, "settings.providers.enable", nil)
	if form.enabled {
		label = msg(c, "settings.providers.disable", nil)
	}
	sw := clientui.Switch(c, &form.enabled).Label(label)
	clientui.Tooltip(c, sw, label)
	d.mu.Lock()
	saving := d.providerSaving
	d.mu.Unlock()
	sw.Disabled(saving)
	if sw.Changed() {
		d.requestProviderSave(server, doc)
	}
}

// providerMenu is the header's actions menu: the provider's only destructive
// action lives here, as in the reference.
func (d *Desktop) providerMenu(c *ui.Context, server *clientcore.ServerCore, doc *providerDocState) {
	t := c.Theme()
	label := msg(c, "settings.providers.more", nil)
	button := ui.ButtonBase(c.Key("provider-more")).
		Width(clientui.IconControlSize).Height(clientui.IconControlSize).Radius(6).
		Center().Label(label)
	clientui.Tooltip(c, button, label)
	switch {
	case button.Pressed():
		button.Background(t.SurfacePressed)
	case button.Hovered():
		button.Background(t.SurfaceHover)
	}
	button.Children(func() { ui.Icon(c, icons.Ellipsis).FontSize(16).TextColor(t.TextMuted) })
	button.PopoverMenuButton(func(m *ui.Menu) {
		if m.Item(msg(c, "settings.providers.delete", nil)).Chosen() {
			d.mu.Lock()
			d.providerConfirm = &providerConfirm{id: doc.id}
			d.providerConfirmOpen = true
			d.mu.Unlock()
		}
	}, ui.PopoverMenuButtonOptions{Panel: func(panel ui.Element) {
		clientui.AnimateMenuPanel(panel)
	}})
}

// providerFeedbackBar is the floating save feedback at the pane's bottom
// edge: pending, success, or failure, the failure carrying a retry and a
// close action.
func (d *Desktop) providerFeedbackBar(c *ui.Context) {
	d.mu.Lock()
	fb := d.providerFeedback
	d.mu.Unlock()
	if fb == nil {
		return
	}
	t := c.Theme()
	bar := ui.Row(c).Absolute().Left(0).Right(0).Bottom(clientui.Space12).
		FillWidth().MinHeight(clientui.ProviderFeedbackHeight).
		AlignItems(ui.Center).Gap(clientui.Space8).
		Padding(clientui.Space8, clientui.Space12).Radius(12).
		BorderWidth(1).BorderColor(t.Border).Background(t.Surface)
	role := ui.RoleStatus
	if fb.state == "failure" {
		bar.BorderColor(t.Danger.Alpha(0.3)).Background(t.Danger.Alpha(0.08))
		role = ui.RoleAlert
	}
	bar.Role(role).Label(fb.message)
	bar.Children(func() {
		switch fb.state {
		case "pending":
			ui.Spinner(c).Label(fb.message)
		case "success":
			ui.Icon(c, icons.CheckCircle).FontSize(14).TextColor(t.Success)
		default:
			ui.Icon(c, icons.CircleAlert).FontSize(14).TextColor(t.Danger)
		}
		ui.Text(c, fb.message).FontSize(12).Grow(1).TextColor(t.Text)
		if fb.retry != nil {
			if ui.Button(c, msg(c, "settings.providers.retry", nil)).
				Height(clientui.IconControlSize).Clicked() {
				retry := fb.retry
				d.showProviderFeedback(nil, 0)
				retry()
			}
		}
		if fb.state != "pending" {
			if clientui.QuietIcon(c, "provider-feedback-close",
				msg(c, "settings.providers.closeFeedback", nil),
				msg(c, "settings.providers.closeFeedback", nil), icons.Close).Clicked() {
				d.showProviderFeedback(nil, 0)
			}
		}
	})
}

// showProviderFeedback replaces the pane's feedback bar and clears it after
// ttl unless a newer bar replaced it first.
func (d *Desktop) showProviderFeedback(fb *providerFeedback, ttl time.Duration) {
	d.mu.Lock()
	d.providerFeedbackToken++
	token := d.providerFeedbackToken
	d.providerFeedback = fb
	d.mu.Unlock()
	if ttl <= 0 {
		return
	}
	time.AfterFunc(ttl, func() {
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.providerFeedbackToken == token {
				d.providerFeedback = nil
			}
		})
	})
}

// providerProtocolOptions are the wire protocols the select offers, in menu
// order.
var providerProtocolOptions = []string{"openai-chat", "openai-responses", "anthropic-messages"}

// providerProtocolSelect is the compact API-format choice: a 32-high input-
// like button with a chevron, whose menu takes the button's width so the list
// lines up with the field it edits instead of shrinking to its labels. It
// reports whether the choice changed this frame, which saves at once.
func (d *Desktop) providerProtocolSelect(c *ui.Context, key string, value *string, disabled bool) bool {
	t := c.Theme()
	label := providerProtocolLabel(*value)
	menu := ui.MenuBase(c.Key(key), &d.providerProtocolOpen)
	trigger := menu.Trigger
	trigger.FillWidth().Height(clientui.ControlHeight).Radius(6).
		Padding(clientui.Space4, clientui.Space12).
		BorderWidth(1).BorderColor(t.Border).Background(clientui.InputSurface(t)).
		AlignItems(ui.Center).Disabled(disabled)
	trigger.Label(label)
	switch {
	case trigger.Pressed():
		trigger.Background(t.SurfacePressed)
	case trigger.Hovered():
		trigger.Background(t.SurfaceHover)
	}
	trigger.Children(func() {
		ui.Text(c, label).FontSize(13).Grow(1)
		ui.Icon(c, icons.ChevronDown).FontSize(14).TextColor(t.TextMuted)
	})
	width := trigger.Bounds().W
	changed := false
	menu.Popup(func(panel ui.Element) {
		clientui.MenuPanel(t, panel)
		clientui.DropdownPanelGap(panel)
		panel.Padding(clientui.Space4)
		if width > 0 {
			panel.Width(width)
		}
		for _, option := range providerProtocolOptions {
			option := option
			item := menu.Item().Height(clientui.ControlHeight).Padding(0, clientui.Space8).
				Radius(6).Gap(clientui.Space8).AlignItems(ui.Center).
				Label(providerProtocolLabel(option))
			text := t.Text
			if item.Highlighted() {
				item.Background(t.Accent)
				text = t.AccentText
			}
			item.Children(func() {
				ui.Text(c, providerProtocolLabel(option)).FontSize(13).Grow(1).TextColor(text)
				if *value == option {
					ui.Text(c, menuCheckMark).FontSize(13).TextColor(text)
				}
			})
			if item.Clicked() {
				*value = option
				changed = true
			}
		}
	})
	return changed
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
	if source == "project" {
		return msg(c, "settings.providers.sourceProject", nil)
	}
	return msg(c, "settings.providers.sourceConfigured", nil)
}

// providerConnectionForm renders the provider fields. The shared field
// primitive owns the label-to-control gap; fields sit twelve DIPs apart.
// Every field saves itself, as the reference does: Enter or leaving a text
// field writes the document, and the protocol and credential source write
// at once.
func (d *Desktop) providerConnectionForm(c *ui.Context, server *clientcore.ServerCore, doc *providerDocState, readOnly, credentialStored bool) {
	form := doc.form
	field := func(labelKey string, build func()) {
		clientui.SettingsField(c, msg(c, labelKey, nil), build)
	}
	ui.Column(c).FillWidth().Gap(clientui.Space12).Children(func() {
		ui.Text(c, msg(c, "settings.providers.connection", nil)).Bold().
			Role(ui.RoleHeading).Level(3)
		field("settings.providers.name", func() {
			name := ui.TextInput(c.Key("prov-name"), &form.name).
				Label(msg(c, "settings.providers.name", nil)).Disabled(readOnly)
			d.providerTextCommit(name, "name", server, doc, readOnly)
		})
		field("settings.providers.protocol", func() {
			if d.providerProtocolSelect(c, "prov-protocol", &form.protocol, readOnly) {
				d.requestProviderSave(server, doc)
			}
		})
		field("settings.providers.baseURL", func() {
			baseURL := ui.TextInput(c.Key("prov-url"), &form.baseURL).
				Label(msg(c, "settings.providers.baseURL", nil)).Disabled(readOnly)
			d.providerTextCommit(baseURL, "baseURL", server, doc, readOnly)
		})
		if readOnly {
			return
		}
		// The credential source is not a choice: a stored key, or none. A
		// provider whose config names environment variables reports them
		// read-only, because the editor never writes that source.
		if form.authType == "env" {
			ui.Column(c).FillWidth().Gap(clientui.Space4).Children(func() {
				ui.Text(c, msg(c, "settings.providers.auth", nil)).Bold().Role(ui.RoleHeading).Level(3)
				if names := strings.TrimSpace(form.envNames); names != "" {
					settingsNote(c, "settings.providers.authEnvNote", map[string]any{"names": names})
				} else {
					settingsNote(c, "settings.providers.authEnvNoteNoNames", nil)
				}
			})
			return
		}
		d.providerCredentialField(c, server, doc, credentialStored)
	})
}

// providerTextCommit saves a text field when Enter is pressed or the focus
// leaves it: the two gestures the reference commits on.
func (d *Desktop) providerTextCommit(field ui.Element, key string, server *clientcore.ServerCore, doc *providerDocState, readOnly bool) {
	if readOnly {
		return
	}
	if field.Changed() {
		d.scheduleProviderSave(server, doc)
	}
	lost := d.settingsFieldLostFocus(key, field.Focused())
	if field.Submitted() || lost {
		d.requestProviderSave(server, doc)
	}
}

// scheduleProviderSave writes the form once typing stops, so input that never
// loses the focus — the window closes, another app takes it — is not lost.
func (d *Desktop) scheduleProviderSave(server *clientcore.ServerCore, doc *providerDocState) {
	d.mu.Lock()
	d.providerIdleToken++
	token := d.providerIdleToken
	d.mu.Unlock()
	time.AfterFunc(providerIdleDelay, func() {
		d.onMain(func() {
			d.mu.Lock()
			current := d.providerIdleToken == token
			d.mu.Unlock()
			if current {
				d.saveProviderDocument(server, doc)
			}
		})
	})
}

// settingsFieldLostFocus reports whether the field key lost the focus it
// held last frame. MyGo reports focus, not its loss, so the editor tracks
// the one text field that held it.
func (d *Desktop) settingsFieldLostFocus(key string, focused bool) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if focused {
		d.settingsFocus = key
		return false
	}
	if d.settingsFocus == key {
		d.settingsFocus = ""
		return true
	}
	return false
}

// providerCredentialField is the write-only credential input: one box with
// the reveal toggle and, while the store holds a value, a clear action
// inside its trailing edge. It saves on Enter or focus loss.
func (d *Desktop) providerCredentialField(c *ui.Context, server *clientcore.ServerCore, doc *providerDocState, stored bool) {
	t := c.Theme()
	form := doc.form
	ui.Column(c).FillWidth().Gap(clientui.Space4).Children(func() {
		ui.Text(c, msg(c, "settings.providers.auth", nil)).Bold().Role(ui.RoleHeading).Level(3)
		if form.authType == "none" {
			settingsNote(c, "settings.providers.authNoneNote", nil)
		} else {
			settingsNote(c, "settings.providers.credentialHint", nil)
		}
	})
	placeholder := msg(c, "settings.providers.apiKeyPlaceholder", nil)
	if stored {
		placeholder = msg(c, "settings.providers.apiKeyStored", nil)
	}
	d.mu.Lock()
	if d.providerCredReset {
		d.providerCredReset = false
		form.credential = ""
	}
	visible := d.providerCredentialVisible
	d.mu.Unlock()
	box := ui.Row(c).FillWidth().Height(clientui.SearchFieldHeight).Radius(6).
		Padding(0, clientui.Space4).Gap(clientui.Space4).
		BorderWidth(1).BorderColor(t.Border).Background(clientui.InputSurface(t)).
		AlignItems(ui.Center)
	box.Children(func() {
		input := ui.TextInputBase(c.Key("prov-credential"), &form.credential).Grow(1).
			Padding(0, clientui.Space8).
			Label(msg(c, "settings.providers.apiKey", nil)).Placeholder(placeholder)
		if !visible {
			input.Password()
		}
		if stored {
			label := msg(c, "settings.providers.clearCredential", nil)
			if clientui.QuietIcon(c, "prov-credential-clear", label, label, icons.Trash).Clicked() {
				d.removeProviderCredential(server, doc.id)
			}
		}
		revealLabel := msg(c, "settings.providers.showKey", nil)
		revealIcon := icons.Eye
		if visible {
			revealLabel = msg(c, "settings.providers.hideKey", nil)
			revealIcon = icons.EyeOff
		}
		if clientui.QuietIcon(c, "prov-credential-reveal", revealLabel, revealLabel, revealIcon).Clicked() {
			d.mu.Lock()
			d.providerCredentialVisible = !d.providerCredentialVisible
			d.mu.Unlock()
		}
		// The box carries the border the plain inputs draw, from the same
		// focus and hover states.
		switch {
		case input.Focused():
			box.BorderColor(clientui.InputBorderFocused(t))
		case box.Hovered():
			box.BorderColor(t.Border.Mix(t.Text, 0.25))
		}
		lost := d.settingsFieldLostFocus("credential", input.Focused())
		if (input.Submitted() || lost) && strings.TrimSpace(form.credential) != "" {
			d.storeProviderCredential(server, doc, strings.TrimSpace(form.credential))
		}
	})
}

// firstSelectableProvider is the first row the current list shows: the first
// search match, or the first provider when the search is empty.
func (d *Desktop) firstSelectableProvider() (string, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	search := strings.ToLower(strings.TrimSpace(d.providerSearch))
	for _, row := range d.providers {
		if search != "" && !strings.Contains(strings.ToLower(row.id+" "+row.name), search) {
			continue
		}
		return row.id, true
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
					clientui.SettingsField(c, msg(c, "settings.providers.name", nil), func() {
						name := ui.TextInput(c.Key("prov-new-name"), &d.providerCreate.name).
							Label(msg(c, "settings.providers.name", nil))
						if focus || field == "name" {
							name.AutoFocus()
						}
					})
					clientui.SettingsField(c, msg(c, "settings.providers.protocol", nil), func() {
						d.providerProtocolSelect(c, "prov-new-protocol", &d.providerCreate.protocol, false)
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
					clientui.SettingsField(c, msg(c, "settings.providers.apiKey", nil), func() {
						key := ui.TextInput(c.Key("prov-new-key"), &d.providerCreate.apiKey).
							Label(msg(c, "settings.providers.apiKey", nil)).Password()
						if field == "apiKey" {
							key.AutoFocus()
						}
						settingsNote(c, "settings.providers.apiKeyHint", nil)
					})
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
			disabled := busy || revision == "" || strings.TrimSpace(d.providerCreate.name) == "" ||
				strings.TrimSpace(d.providerCreate.baseURL) == ""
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
		d.providerDraftDiscardOpen = true
		d.mu.Unlock()
		return
	}
	d.cancelProviderDraft(server)
}

// submitProviderDraft validates and creates the provider, then stores the key.
// The provider ID is derived from the name: a taken ID moves to the next
// numeric suffix instead of asking the user to invent one.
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
	base := providerIDBase(form.name)
	taken := make(map[string]bool, len(d.providers))
	for _, row := range d.providers {
		taken[row.id] = true
	}
	d.providerCreateBusy = true
	d.providerCreateErr = ""
	d.mu.Unlock()

	// A key means the credential store; a blank key means the provider needs
	// no authentication (local runtimes). The editor never asks.
	apiKey := strings.TrimSpace(form.apiKey)
	authType := "none"
	if apiKey != "" {
		authType = "store"
	}
	go func() {
		for attempt := 0; ; attempt++ {
			id := providerIDCandidate(base, taken, attempt)
			doc, err := server.Connection().CreateProviderInput(context.Background(), id, clientkit.ProviderWriteInput{
				BaseRevision: revision,
				Name:         strings.TrimSpace(form.name),
				Protocol:     form.protocol,
				BaseURL:      strings.TrimSpace(form.baseURL),
				AuthType:     authType,
			})
			if err != nil {
				if strings.Contains(err.Error(), "provider_exists") && attempt < providerIDAttempts {
					// The list snapshot missed a provider another client
					// created; the next candidate has to skip this ID too.
					taken[id] = true
					continue
				}
				d.onMain(func() {
					d.mu.Lock()
					d.providerCreateBusy = false
					if strings.Contains(err.Error(), "provider_exists") {
						d.providerCreateErr = msgNow("settings.providers.errNameTaken", nil)
						d.providerCreateField = "name"
					} else {
						d.providerCreateErr = providerErrorText(err.Error())
					}
					d.mu.Unlock()
				})
				return
			}
			var credentialErr error
			if authType == "store" {
				credentialErr = server.Connection().StoreProviderCredential(context.Background(), id, apiKey)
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
				clientcore.ResetFetchGate(&d.providersTried, server.ID())
				d.mu.Unlock()
				d.refreshModelCatalog(server)
			})
			return
		}
	}()
}

// providerIDBase turns the provider name into the ID seed: lowercase ASCII
// letters and digits, with every other run collapsed to one hyphen. A name
// with no such characters seeds "provider"; callers add a suffix when taken.
func providerIDBase(name string) string {
	var b strings.Builder
	hyphen := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			hyphen = false
		case !hyphen && b.Len() > 0:
			b.WriteByte('-')
			hyphen = true
		}
	}
	seed := strings.Trim(b.String(), "-")
	if len(seed) > providerIDSeedLimit {
		seed = strings.TrimRight(seed[:providerIDSeedLimit], "-")
	}
	if seed == "" {
		return "provider"
	}
	return seed
}

// providerIDCandidate is the attempt-th ID for a seed: the seed itself, then
// the seed with -2, -3, … skipping every ID the caller already knows is taken.
func providerIDCandidate(base string, taken map[string]bool, attempt int) string {
	if attempt == 0 && !taken[base] {
		return base
	}
	suffix := attempt + 1
	if attempt == 0 {
		suffix = 2
	}
	for ; ; suffix++ {
		candidate := base + "-" + strconv.Itoa(suffix)
		if !taken[candidate] {
			return candidate
		}
	}
}

// validateProviderDraft checks the fields the add form owns.
func validateProviderDraft(form providerCreateForm) (field, key string) {
	if strings.TrimSpace(form.name) == "" {
		return "name", "settings.providers.errName"
	}
	if !validProviderBaseURL(form.baseURL) {
		return "baseURL", "settings.providers.errBaseURL"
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

// requestProviderSave writes the editor's fields after an auto-save trigger.
// Saves serialize: a write that arrives while another is in flight is queued
// and runs against the revision the first one returns.
func (d *Desktop) requestProviderSave(server *clientcore.ServerCore, doc *providerDocState) {
	d.saveProviderDocument(server, doc)
}

// saveProviderDocument writes the editor's fields through the structured
// PUT and reports the outcome in the pane's feedback bar.
func (d *Desktop) saveProviderDocument(server *clientcore.ServerCore, doc *providerDocState) {
	d.mu.Lock()
	if d.providerDoc == nil || d.providerDoc.id != doc.id {
		d.mu.Unlock()
		return
	}
	form := *doc.form
	saved := form.saveable()
	if saved == doc.original.saveable() {
		d.mu.Unlock()
		return
	}
	if d.providerSaving {
		if saved != d.providerSent.saveable() {
			d.providerSaveQueued = true
		}
		d.mu.Unlock()
		return
	}
	revision := doc.revision
	id := doc.id
	name := providerFormName(&form, id)
	d.providerSaving = true
	d.providerSent = form
	d.mu.Unlock()

	d.showProviderFeedback(&providerFeedback{
		state:   "pending",
		message: msgNow("settings.providers.saving", map[string]any{"provider": name}),
	}, 0)
	go func() {
		written, err := server.Connection().PutProviderInput(context.Background(), id, clientkit.ProviderWriteInput{
			BaseRevision: revision,
			Name:         strings.TrimSpace(form.name),
			Protocol:     form.protocol,
			BaseURL:      strings.TrimSpace(form.baseURL),
			AuthType:     form.authType,
			AuthEnv:      envNamesOf(form.envNames),
			Disabled:     !form.enabled,
		})
		d.onMain(func() {
			d.mu.Lock()
			d.providerSaving = false
			queued := d.providerSaveQueued
			d.providerSaveQueued = false
			if d.providerDoc == nil || d.providerDoc.id != id {
				d.mu.Unlock()
				return
			}
			if err != nil {
				// The two switches snap back to the saved state; text the
				// user typed stays where it is.
				d.providerDoc.form.enabled = d.providerDoc.original.enabled
				d.providerDoc.form.protocol = d.providerDoc.original.protocol
				d.mu.Unlock()
				d.showProviderFailure(name, providerErrorText(err.Error()),
					func() { d.saveProviderDocument(server, doc) })
				return
			}
			d.providerDoc.revision = written.Revision
			d.providerDoc.source = "configured"
			d.providerDoc.original = saved
			clientcore.ResetFetchGate(&d.providersTried, server.ID())
			d.mu.Unlock()
			if queued {
				d.saveProviderDocument(server, doc)
				d.refreshProviders(server)
				return
			}
			d.showProviderSuccess(name)
			d.refreshProviders(server)
			d.refreshModelCatalog(server)
		})
	}()
}

// providerFormName is the name the page shows for a form, or its ID.
func providerFormName(form *providerForm, id string) string {
	if name := strings.TrimSpace(form.name); name != "" {
		return name
	}
	return id
}

// showProviderSuccess reports a completed write in the pane's feedback bar.
func (d *Desktop) showProviderSuccess(name string) {
	d.showProviderFeedback(&providerFeedback{
		state:   "success",
		message: msgNow("settings.providers.saved", map[string]any{"provider": name}),
	}, 3500*time.Millisecond)
}

// showProviderFailure reports a refused write, with a retry and a close
// action, for longer than a success.
func (d *Desktop) showProviderFailure(name, reason string, retry func()) {
	d.showProviderFeedback(&providerFeedback{
		state: "failure",
		message: msgNow("settings.providers.saveFailed",
			map[string]any{"provider": name, "error": reason}),
		retry: retry,
	}, 8000*time.Millisecond)
}

// deleteProvider removes the entry, after the confirmation dialog.
func (d *Desktop) deleteProvider(server *clientcore.ServerCore, id, baseRevision string) {
	go func() {
		err := server.Connection().DeleteProviderDocument(context.Background(), id, baseRevision)
		d.onMain(func() {
			d.mu.Lock()
			if err != nil {
				d.providerDocErr = providerErrorText(err.Error())
				d.mu.Unlock()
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
			d.providerFeedback = nil
			clientcore.ResetFetchGate(&d.providersTried, server.ID())
			d.mu.Unlock()
			d.refreshModelCatalog(server)
		})
	}()
}

// storeProviderCredential writes the credential value through the write-only
// endpoint. A provider in no-auth mode never reads a stored credential, so
// saving a key there first switches the saved provider to the store.
func (d *Desktop) storeProviderCredential(server *clientcore.ServerCore, doc *providerDocState, value string) {
	d.mu.Lock()
	if d.providerDoc == nil || d.providerDoc.id != doc.id {
		d.mu.Unlock()
		return
	}
	id := doc.id
	flip := doc.form.authType == "none"
	name := providerFormName(doc.form, id)
	d.mu.Unlock()

	d.showProviderFeedback(&providerFeedback{
		state:   "pending",
		message: msgNow("settings.providers.saving", map[string]any{"provider": name}),
	}, 0)
	go func() {
		err := server.Connection().StoreProviderCredential(context.Background(), id, value)
		d.onMain(func() {
			if err != nil {
				d.showProviderFailure(name, providerErrorText(err.Error()),
					func() { d.storeProviderCredential(server, doc, value) })
				return
			}
			d.mu.Lock()
			d.providerCredReset = true
			if flip && d.providerDoc != nil && d.providerDoc.id == id {
				d.providerDoc.form.authType = "store"
			}
			d.mu.Unlock()
			if flip {
				// The document write flips the provider to store auth and
				// refreshes the catalog when it lands.
				d.saveProviderDocument(server, doc)
				return
			}
			d.showProviderSuccess(name)
			d.refreshProviders(server)
			d.refreshModelCatalog(server)
		})
	}()
}

// removeProviderCredential deletes the stored credential.
func (d *Desktop) removeProviderCredential(server *clientcore.ServerCore, id string) {
	d.mu.Lock()
	name := id
	if d.providerDoc != nil && d.providerDoc.id == id {
		name = providerFormName(d.providerDoc.form, id)
	}
	d.mu.Unlock()
	go func() {
		err := server.Connection().DeleteProviderCredential(context.Background(), id)
		d.onMain(func() {
			if err != nil && !clientkitIsNotFound(err) {
				d.showProviderFailure(name, providerErrorText(err.Error()),
					func() { d.removeProviderCredential(server, id) })
				return
			}
			d.showProviderSuccess(name)
			d.refreshProviders(server)
			d.refreshModelCatalog(server)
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
