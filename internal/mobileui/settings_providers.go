package mobileui

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The Providers & Models page: the configured providers as a list, and the
// selected provider's detail in its place — the touch shape of the
// desktop's split view. Models live in the detail and are edited through a
// sheet. The model catalog never contributes a provider entry.

// providerDialogWidth was the desktop's modal width; the sheet takes the
// shared detents instead.

// providerIDAttempts is how many generated IDs one create may try before it
// gives up on the name: the base ID plus three numeric suffixes.
const providerIDAttempts = 3

// providerIDSeedLimit bounds the name-derived ID so a numeric collision
// suffix still fits the server's 64-character limit.
const providerIDSeedLimit = 56

// providerIdleDelay is how long typed text waits after the last keystroke
// before it saves, as the reference's idle save does.
const providerIdleDelay = 1200 * time.Millisecond

// variantIDPattern shapes a reasoning level's name.
var variantIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// mobileProviderRow is one provider summary for the page.
type mobileProviderRow struct {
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

// mobileProviderForm is the editor's fields, owned by the UI thread once the
// document lands. The credential value rides it too — it travels only
// through the write-only credential endpoint, so it never makes the form
// dirty.
type mobileProviderForm struct {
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
func (f mobileProviderForm) saveable() mobileProviderForm {
	f.credential = ""
	return f
}

// mobileProviderDocState is the selected provider's document and its form.
type mobileProviderDocState struct {
	id       string
	revision string
	source   string
	form     *mobileProviderForm
	original mobileProviderForm
}

// mobileProviderFeedback is the detail's save feedback, pinned to its bottom
// edge: a pending, success, or failure bar with an optional retry.
type mobileProviderFeedback struct {
	// state is "pending", "success", or "failure".
	state   string
	message string
	retry   func()
}

// mobileProviderCreateForm is the add-provider draft. Its fields are
// UI-thread owned; the worker only records the outcome. The provider ID and
// the credential source are derived from these fields rather than asked
// for: the ID is a slug of the name, and a non-empty key means the
// credential store.
type mobileProviderCreateForm struct {
	name     string
	protocol string
	baseURL  string
	apiKey   string
}

// dirty reports whether the draft carries a value beyond its defaults.
func (f mobileProviderCreateForm) dirty() bool {
	return f.name != "" || f.baseURL != "" || f.apiKey != "" || f.protocol != "openai-chat"
}

// mobileProviderModel is one model in the provider detail.
type mobileProviderModel struct {
	id         string
	name       string
	source     string
	configured bool
	available  bool
	reason     string
	disabled   bool
	context    int64
	maxOutput  int64
	tools      bool
	input      []string
	reasoning  bool
	variants   []mobileModelLevel
}

// mobileModelLevel is one reasoning level. The settings ride along so an
// Anthropic thinking budget survives a save.
type mobileModelLevel struct {
	id              string
	reasoningEffort string
	thinking        string
	budget          int64
}

// mobileModelForm is the sheet's editable values.
type mobileModelForm struct {
	id        string
	context   string
	maxOutput string
	tools     bool
	reasoning bool
	image     bool
	// extraInput preserves the modalities the form does not expose, such as
	// video, audio, and PDF, so an edit does not drop catalog metadata.
	extraInput []string
	levels     bool
	levelList  []mobileModelLevel
}

// mobileModelMatch is the smart match's outcome.
type mobileModelMatch struct {
	matched        bool
	kind           string
	sourceProvider string
	sourceModel    string
	name           string
}

// mobileModelDialogState is the add/edit-model sheet.
type mobileModelDialogState struct {
	creating   bool
	providerID string
	protocol   string
	revision   string
	form       mobileModelForm
	err        string
	field      string
	saving     bool
	smart      bool

	match        mobileModelMatch
	matchID      string
	matchPending bool
	matchSeq     int

	remoteOpen    bool
	remoteLoading bool
	remoteErr     string
	remote        []mobileRemoteModel
}

// mobileRemoteModel is one model ID the provider serves.
type mobileRemoteModel struct {
	id   string
	name string
}

// mobileModelConfirm is a pending model removal.
type mobileModelConfirm struct {
	providerID string
	modelID    string
	revision   string
}

// mobileProviderConfirm is a pending provider delete.
type mobileProviderConfirm struct {
	id string
}

// refreshModelCatalog re-reads the active server's catalog after a write
// that changes what the picker offers — a provider, its credential, or a
// model overlay. It forgets the server's tried mark first, so the fetch
// runs even though the server is already attached.
func (m *Mobile) refreshModelCatalog(server *clientcore.ServerCore) {
	if server == nil {
		return
	}
	m.mu.Lock()
	delete(m.modelsTried, server.ID())
	m.mu.Unlock()
	m.refreshModels()
}

// refreshProviders refetches the provider list through a single-flight gate
// on ConfigStamp+CredentialsStamp (both monotonic counters, so their sum
// advances whenever either changes). Silent and never touches editor drafts.
func (m *Mobile) refreshProviders(server *clientcore.ServerCore) {
	serverID := server.ID()
	stamp := server.ConfigStamp() + server.CredentialsStamp()
	m.mu.Lock()
	tok, start := clientcore.BeginFetchGate(&m.providersTried, serverID, stamp)
	m.mu.Unlock()
	if !start {
		return
	}
	go func() {
		list, err := server.Connection().Providers(context.Background())
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if !clientcore.DoneFetchGate(&m.providersTried, serverID, tok) {
				return
			}
			if err != nil {
				m.providersErr = err.Error()
				return
			}
			m.providersErr = ""
			rows := make([]mobileProviderRow, 0, len(list.Providers))
			for _, summary := range list.Providers {
				source := string(summary.Source.Or(""))
				rows = append(rows, mobileProviderRow{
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
			m.providers = rows
		})
	}()
}

// refreshMobileProviderDetailIfStale reloads an open provider's document and
// models after an external config edit. Only called with no field focused;
// loadProviderDocument still checks the draft is clean before applying.
func (m *Mobile) refreshMobileProviderDetailIfStale(server *clientcore.ServerCore, id string) {
	m.mu.Lock()
	doc := m.providerDoc
	docStamp := m.providerDocFetchedStamp
	modelsStamp := m.providerModelsFetchedStamp
	modelsLoaded := m.providerModels != nil
	revision := server.ConfigStamp()
	focused := m.settingsFocus != ""
	m.mu.Unlock()
	if focused || id == "" {
		return
	}
	if doc != nil && doc.id == id && docStamp != revision {
		m.loadProviderDocument(server, id)
	}
	if modelsLoaded && modelsStamp != revision {
		m.loadProviderModels(server, id)
	}
}

// providersSettingsPage is the Providers category's page: the provider list,
// or the selected provider's detail in its place.
func (m *Mobile) providersListView(c *ui.Context) {
	server, _, ok := m.activeServer()
	if !ok {
		ui.Column(c.Key("settings-providers")).Fill().Background(c.Theme().Background).Children(func() {
			m.settingsPageBar(c, "providers", nil)
			ui.Scroll(c).Grow(1).FillWidth().Children(func() {
				ui.Column(c).Padding(4, 16, 24, 16).Gap(16).FillWidth().Children(func() {
					m.settingsIntro(c, "providers")
					ui.Text(c, msg(c, "settings.servers.none", nil)).TextColor(c.Theme().TextMuted)
				})
			})
		})
		return
	}
	// List refetches are stamp-gated inside refreshProviders and never touch
	// the form or sheet drafts.
	m.refreshProviders(server)
	m.providerListPage(c, server)
}

// providerDetailRoutePage renders a provider detail route. Async loads run
// only for the foreground page; leaving detail pages still read the loaded doc.
func (m *Mobile) providerDetailRoutePage(c *ui.Context, server *clientcore.ServerCore, id string, foreground bool) {
	if foreground {
		m.mu.Lock()
		doc := m.providerDoc
		loading := m.providerDocLoading
		modelsLoading := m.providerModelsLoading
		models := m.providerModels
		m.mu.Unlock()
		if doc == nil && !loading {
			m.loadProviderDocument(server, id)
		}
		if doc != nil && models == nil && !modelsLoading {
			m.loadProviderModels(server, id)
		}
		m.refreshMobileProviderDetailIfStale(server, id)
	}
	m.providerDetailPage(c, server, false)
}
func (m *Mobile) providerListPage(c *ui.Context, server *clientcore.ServerCore) {
	t := c.Theme()
	addLabel := msg(c, "settings.providers.add", nil)
	ui.Column(c.Key("settings-providers")).Fill().Background(t.Background).Children(func() {
		m.settingsPageBar(c, "providers", func() {
			if clientui.QuietIcon(c, "provider-add", addLabel, addLabel, icons.Plus,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.requestProviderDraft(server)
			}
		})
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).Padding(4, 16, 24, 16).Gap(16).FillWidth().Children(func() {
				m.settingsIntro(c, "providers")
				clientui.SearchField(c, clientui.SearchFieldOptions{
					Key:     "provider-search",
					Query:   &m.providerSearch,
					Label:   msg(c, "settings.providers.search", nil),
					Density: clientui.DensityComfortable,
				})
				m.providerList(c, server)
			})
		})
	})
}

// providerList renders the draft row and the visible providers.
func (m *Mobile) providerList(c *ui.Context, server *clientcore.ServerCore) {
	t := c.Theme()
	m.mu.Lock()
	rows := append([]mobileProviderRow(nil), m.providers...)
	open := m.providerOpenID
	creating := m.providerCreating
	listErr := m.providersErr
	m.mu.Unlock()
	if listErr != "" {
		ui.Text(c, listErr).TextColor(t.Danger).FontSize(13).Role(ui.RoleAlert).Label(listErr)
		return
	}
	search := strings.ToLower(strings.TrimSpace(m.providerSearch))
	visible := make([]mobileProviderRow, 0, len(rows))
	for _, row := range rows {
		if search != "" && !strings.Contains(strings.ToLower(row.id+" "+row.name), search) {
			continue
		}
		visible = append(visible, row)
	}
	if creating {
		clientui.QuietRow(c, "provider-draft", true, func() {
			ui.Icon(c, icons.Plus).FontSize(16).TextColor(t.TextMuted)
			ui.Text(c, msg(c, "settings.providers.newProvider", nil)).Grow(1).SingleLine()
		}, clientui.QuietRowOptions{Density: clientui.DensityComfortable})
	}
	for _, row := range visible {
		row := row
		name := row.name
		if name == "" {
			name = row.id
		}
		entry := clientui.QuietRow(c, "provider-"+row.id, open == row.id && !creating, func() {
			ui.Text(c, name).FontSize(16 * clientui.TextScale(c)).Grow(1).SingleLine()
			if row.project {
				ui.Text(c, msg(c, "settings.providers.project", nil)).
					FontSize(12).TextColor(t.TextMuted)
			}
			m.providerStatusIcon(c, row)
		}, clientui.QuietRowOptions{Density: clientui.DensityComfortable})
		if entry.Clicked() {
			m.requestProviderSelect(server, row.id)
		}
	}
	if len(visible) == 0 && !creating {
		key := "settings.providers.noneConfigured"
		if search != "" {
			key = "settings.providers.noneSearch"
		}
		ui.Text(c, msg(c, key, nil)).FontSize(13).TextColor(t.TextMuted)
	}
}

// providerStatusIcon draws the availability mark: a distinct shape plus a
// label, never color alone.
func (m *Mobile) providerStatusIcon(c *ui.Context, row mobileProviderRow) {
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
	ui.Icon(c, icon).FontSize(16).TextColor(color).Label(text)
}

// providerStatusText is the localized status line.
func providerStatusText(c *ui.Context, row mobileProviderRow) string {
	if row.available {
		return msg(c, "settings.providers.available", nil)
	}
	if strings.Contains(row.reason, "disabled") {
		return msg(c, "settings.providers.disabled", nil)
	}
	if row.reason == "" {
		return msg(c, "settings.providers.unavailable", map[string]any{"reason": ""})
	}
	return msg(c, "settings.providers.unavailable", map[string]any{"reason": clientui.ProviderReasonText(c, row.reason)})
}

// selectProvider selects one provider and clears the detail's fetched state.
func (m *Mobile) selectProvider(server *clientcore.ServerCore, id string) {
	m.mu.Lock()
	m.providerOpenID = id
	m.providerCreating = false
	m.providerDoc = nil
	m.providerDocErr = ""
	m.providerDocLoading = false
	m.providerDocLoadingID = ""
	m.providerModels = nil
	m.providerModelsErr = ""
	m.providerModelsRevision = ""
	m.providerModelsExpanded = false
	m.providersNote = ""
	m.providersErr = ""
	m.settingsFocus = ""
	m.providerFeedback = nil
	m.providerCredentialVisible = false
	m.providerIdleToken++
	m.mu.Unlock()
	m.pushSettingsPath(providerDetailRoutePath(id))
}

// loadProviderDocument fetches the selected provider's document once.
func (m *Mobile) loadProviderDocument(server *clientcore.ServerCore, id string) {
	m.mu.Lock()
	if m.providerDocLoading && m.providerDocLoadingID == id {
		m.mu.Unlock()
		return
	}
	m.providerDocLoading = true
	m.providerDocLoadingID = id
	m.providerDocFetchedStamp = server.ConfigStamp()
	m.providerDocErr = ""
	m.mu.Unlock()
	go func() {
		doc, err := server.Connection().ProviderDocument(context.Background(), id)
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.providerDocLoadingID == id {
				m.providerDocLoading = false
				m.providerDocLoadingID = ""
			}
			if m.providerOpenID != id {
				return
			}
			if err != nil {
				m.providerDocErr = providerErrorText(err.Error())
				return
			}
			form := &mobileProviderForm{
				name:     doc.Provider.Name.Or(""),
				protocol: doc.Provider.Protocol,
				baseURL:  doc.Provider.BaseURL,
				authType: doc.Provider.Auth.Type,
				envNames: strings.Join(doc.Provider.Auth.Env, ", "),
				enabled:  !doc.Provider.Disabled,
			}
			if m.providerDoc != nil && m.providerDoc.id == id && m.providerDoc.form != nil {
				if m.settingsFocus != "" || *m.providerDoc.form != m.providerDoc.original {
					return // never overwrite an unsaved draft typed mid-read
				}
			}
			m.providerDoc = &mobileProviderDocState{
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
func (m *Mobile) requestProviderSelect(server *clientcore.ServerCore, id string) {
	m.flushProviderEdits(server)
	m.selectProvider(server, id)
}

// requestProviderDraft opens the add draft, flushing pending edits first.
func (m *Mobile) requestProviderDraft(server *clientcore.ServerCore) {
	m.mu.Lock()
	creating := m.providerCreating
	m.mu.Unlock()
	if creating {
		return
	}
	m.flushProviderEdits(server)
	m.beginProviderDraft(server)
}

// flushProviderEdits writes input that is still focused, so a switch or a new
// draft never drops text the user cannot see is unsaved. A typed credential
// goes to its own endpoint first, which may also switch the provider's source.
func (m *Mobile) flushProviderEdits(server *clientcore.ServerCore) {
	m.mu.Lock()
	doc := m.providerDoc
	credential := ""
	if doc != nil {
		credential = strings.TrimSpace(doc.form.credential)
	}
	m.mu.Unlock()
	if doc == nil {
		return
	}
	if credential != "" {
		m.storeProviderCredential(server, doc, credential)
		return
	}
	m.saveProviderDocument(server, doc)
}

// beginProviderDraft starts the add form and fetches the global revision.
func (m *Mobile) beginProviderDraft(server *clientcore.ServerCore) {
	m.mu.Lock()
	m.providerCreating = true
	m.providerReturn = m.providerOpenID
	m.providerOpenID = ""
	m.providerDoc = nil
	m.providerDocErr = ""
	m.providerDocLoading = false
	m.providerDocLoadingID = ""
	m.providerModels = nil
	m.providerModelsErr = ""
	m.providerCreate = mobileProviderCreateForm{protocol: "openai-chat"}
	m.providerCreateRevision = ""
	m.providerCreateErr = ""
	m.providerCreateBusy = false
	m.providerSearch = ""
	m.providersNote = ""
	m.providersErr = ""
	m.settingsFocus = ""
	m.providerFeedback = nil
	m.providerCredentialVisible = false
	m.mu.Unlock()
	m.pushSettingsPath(providerNewRoutePath)
	m.loadProviderCreateRevision(server)
}

// loadProviderCreateRevision reads the revision the create writes against.
func (m *Mobile) loadProviderCreateRevision(server *clientcore.ServerCore) {
	m.mu.Lock()
	m.providerCreateErr = ""
	m.mu.Unlock()
	go func() {
		revision, err := server.Connection().Config(context.Background())
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if !m.providerCreating {
				return
			}
			if err != nil {
				m.providerCreateErr = providerErrorText(err.Error())
				return
			}
			m.providerCreateRevision = revision.Revision
		})
	}()
}

// cancelProviderDraft closes the draft and returns to the page beneath it on
// the router (its provider detail when opened from one, else the list).
func (m *Mobile) cancelProviderDraft(server *clientcore.ServerCore) {
	m.mu.Lock()
	m.providerCreating = false
	m.providerCreate = mobileProviderCreateForm{}
	m.providerCreateErr = ""
	m.providerCreateRevision = ""
	m.mu.Unlock()
	m.backSettingsTo(settingsCategoryPath("providers"))
	if m.providerOpenID != "" {
		m.selectProviderStateOnly(m.providerOpenID)
	}
}

// providerDetailPage is the detail view: the header, the models, the
// connection fields, and the floating save feedback.
func (m *Mobile) providerDetailPage(c *ui.Context, server *clientcore.ServerCore, creating bool) {
	t := c.Theme()
	m.mu.Lock()
	doc := m.providerDoc
	docErr := m.providerDocErr
	pageErr := m.providersErr
	loading := m.providerDocLoading
	note := m.providersNote
	m.mu.Unlock()
	title := msg(c, "settings.providers.newProvider", nil)
	if !creating {
		title = msg(c, "settings.cat.providers", nil)
		if doc != nil {
			name := doc.form.name
			if name == "" {
				name = doc.id
			}
			title = name
		}
	}
	backLabel := msg(c, "common.back", nil)
	ui.Column(c.Key("provider-detail")).Fill().Background(t.Background).Children(func() {
		m.pageTitleBar(c, title, func() {
			if clientui.QuietIcon(c, "provider-detail-back", backLabel, backLabel, icons.ArrowLeft,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.closeProviderDetail(server, creating)
			}
		}, nil)
		if creating {
			m.providerAddForm(c, server)
			return
		}
		if doc == nil {
			ui.Scroll(c).Grow(1).FillWidth().Children(func() {
				ui.Column(c).Padding(4, 16, 24, 16).Gap(16).FillWidth().Children(func() {
					m.settingsIntro(c, "providers")
					if docErr != "" {
						ui.Text(c, docErr).TextColor(t.Danger).Role(ui.RoleAlert).FontSize(13)
						if ui.Button(c, msg(c, "settings.providers.retry", nil)).
							Height(44).Padding(0, 12).Clicked() {
							m.mu.Lock()
							m.providerDocErr = ""
							m.providerDoc = nil
							m.mu.Unlock()
						}
					} else if loading {
						ui.Text(c, "…").TextColor(t.TextMuted)
					}
					if pageErr != "" && pageErr != docErr {
						ui.Text(c, pageErr).TextColor(t.Danger).Role(ui.RoleAlert).FontSize(13)
					}
				})
			})
			return
		}
		row, _ := m.providerRowByID(doc.id)
		readOnly := doc.source == "project"
		ui.Column(c).Grow(1).FillWidth().Children(func() {
			ui.Scroll(c).Grow(1).MinHeight(0).FillWidth().Children(func() {
				ui.Column(c).Padding(4, 16, 24, 16).Gap(24).FillWidth().Children(func() {
					m.providerHeader(c, server, doc, row, readOnly)
					if note != "" {
						ui.Text(c, note).TextColor(t.Success).FontSize(13).Role(ui.RoleStatus).Label(note)
					}
					if readOnly {
						ui.Text(c, msg(c, "settings.providers.errManaged", nil)).
							TextColor(t.TextMuted).FontSize(13)
					}
					// A configured provider is opened to manage its models, so
					// the models come before the connection fields.
					m.providerModelsSection(c, server, doc)
					m.providerConnectionForm(c, server, doc, readOnly, row.credential)
				})
			})
			m.providerFeedbackBar(c)
		})
	})
}

// providerHeader is the detail's title rows: the name and status, then the
// enable switch and the actions menu, then the identity line.
func (m *Mobile) providerHeader(c *ui.Context, server *clientcore.ServerCore, doc *mobileProviderDocState, row mobileProviderRow, readOnly bool) {
	t := c.Theme()
	form := doc.form
	m.mu.Lock()
	saving := m.providerSaving
	m.mu.Unlock()
	enableLabel := msg(c, "settings.providers.enable", nil)
	if form.enabled {
		enableLabel = msg(c, "settings.providers.disable", nil)
	}
	ui.Column(c).FillWidth().Gap(2).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			name := form.name
			if name == "" {
				name = doc.id
			}
			ui.Text(c, name).FontWeight(600).FontSize(17).Grow(1).SingleLine()
			m.providerStatusIcon(c, row)
			if !readOnly {
				sw := clientui.Switch(c, &form.enabled).Label(enableLabel)
				sw.Disabled(saving)
				if sw.Changed() {
					m.requestProviderSave(server, doc)
				}
				m.providerMenu(c, server, doc)
			}
		})
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, doc.id).FontSize(12).TextColor(t.TextMuted).SingleLine()
			ui.Text(c, providerSourceText(c, doc.source)).FontSize(12).TextColor(t.TextMuted)
		})
	})
}

// providerMenu is the header's actions menu: the provider's only destructive
// action lives here, as in the reference.
func (m *Mobile) providerMenu(c *ui.Context, server *clientcore.ServerCore, doc *mobileProviderDocState) {
	t := c.Theme()
	label := msg(c, "settings.providers.more", nil)
	button := ui.ButtonBase(c.Key("provider-more")).Width(44).Height(44).Radius(8).
		Center().Label(label)
	clientui.Tooltip(c, button, label)
	switch {
	case button.Pressed():
		button.Background(t.SurfacePressed)
	case button.Hovered():
		button.Background(t.SurfaceHover)
	}
	button.Children(func() { ui.Icon(c, icons.Ellipsis).FontSize(20).TextColor(t.TextMuted) })
	button.PopoverMenuButton(func(menu *ui.Menu) {
		if menu.Item(msg(c, "settings.providers.delete", nil)).Chosen() {
			m.mu.Lock()
			m.providerConfirm = &mobileProviderConfirm{id: doc.id}
			m.providerConfirmOpen = true
			m.mu.Unlock()
		}
	}, ui.PopoverMenuButtonOptions{Panel: func(panel ui.Element) {
		clientui.MenuPanel(t, panel)
	}})
}

// providerFeedbackBar is the floating save feedback at the detail's bottom
// edge: pending, success, or failure, the failure carrying a retry and a
// close action.
func (m *Mobile) providerFeedbackBar(c *ui.Context) {
	m.mu.Lock()
	fb := m.providerFeedback
	m.mu.Unlock()
	if fb == nil {
		return
	}
	t := c.Theme()
	bar := ui.Row(c).Absolute().Left(16).Right(16).Bottom(12).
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
				Height(32).Padding(0, 12).Clicked() {
				retry := fb.retry
				m.showProviderFeedback(nil, 0)
				retry()
			}
		}
		if fb.state != "pending" {
			closeLabel := msg(c, "settings.providers.closeFeedback", nil)
			if clientui.QuietIcon(c, "provider-feedback-close", closeLabel, closeLabel, icons.Close).Clicked() {
				m.showProviderFeedback(nil, 0)
			}
		}
	})
}

// showProviderFeedback replaces the detail's feedback bar and clears it
// after ttl unless a newer bar replaced it first.
func (m *Mobile) showProviderFeedback(fb *mobileProviderFeedback, ttl time.Duration) {
	m.mu.Lock()
	m.providerFeedbackToken++
	token := m.providerFeedbackToken
	m.providerFeedback = fb
	m.mu.Unlock()
	if ttl <= 0 {
		return
	}
	time.AfterFunc(ttl, func() {
		m.onMain(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.providerFeedbackToken == token {
				m.providerFeedback = nil
			}
		})
	})
}

// providerProtocolOptions are the wire protocols the select offers, in menu
// order.
var providerProtocolOptions = []string{"openai-chat", "openai-responses", "anthropic-messages"}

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

// providerConnectionForm renders the provider fields. Fields sit twelve DIPs
// apart, stacked over their labels. Every field saves itself: leaving a text
// field writes the document, and the protocol and credential source write at
// once.
func (m *Mobile) providerConnectionForm(c *ui.Context, server *clientcore.ServerCore, doc *mobileProviderDocState, readOnly, credentialStored bool) {
	form := doc.form
	ui.Column(c).FillWidth().Gap(clientui.Space12).Children(func() {
		ui.Text(c, msg(c, "settings.providers.connection", nil)).FontWeight(600).
			Role(ui.RoleHeading).Level(3)
		clientui.SettingsField(c, msg(c, "settings.providers.name", nil), func() {
			name := ui.TextInput(c.Key("prov-name"), &form.name).
				Label(msg(c, "settings.providers.name", nil)).Disabled(readOnly).FillWidth()
			m.providerTextCommit(name, "name", server, doc, readOnly)
		})
		clientui.SettingsField(c, msg(c, "settings.providers.protocol", nil), func() {
			if clientui.SettingsSelectTouch(c, clientui.SettingsSelectOptions{
				Key: "prov-protocol", Open: &m.providerProtocolOpen,
				Value: form.protocol,
				Items: func() (items []clientui.SettingsSelectItem) {
					for _, option := range providerProtocolOptions {
						items = append(items, clientui.SettingsSelectItem{Value: option, Label: providerProtocolLabel(option)})
					}
					return items
				}(),
				OnPick: func(choice string) { form.protocol = choice },
			}) && !readOnly {
				m.requestProviderSave(server, doc)
			}
		})
		clientui.SettingsField(c, msg(c, "settings.providers.baseURL", nil), func() {
			baseURL := ui.TextInput(c.Key("prov-url"), &form.baseURL).
				Label(msg(c, "settings.providers.baseURL", nil)).Disabled(readOnly).FillWidth()
			m.providerTextCommit(baseURL, "baseURL", server, doc, readOnly)
		})
		if readOnly {
			return
		}
		// The credential source is not a choice: a stored key, or none. A
		// provider whose config names environment variables reports them
		// read-only, because the editor never writes that source.
		if form.authType == "env" {
			ui.Column(c).FillWidth().Gap(clientui.Space4).Children(func() {
				ui.Text(c, msg(c, "settings.providers.auth", nil)).FontWeight(600).Role(ui.RoleHeading).Level(3)
				if names := strings.TrimSpace(form.envNames); names != "" {
					ui.Text(c, msg(c, "settings.providers.authEnvNote", map[string]any{"names": names})).
						TextColor(c.Theme().TextMuted).FontSize(13)
				} else {
					ui.Text(c, msg(c, "settings.providers.authEnvNoteNoNames", nil)).
						TextColor(c.Theme().TextMuted).FontSize(13)
				}
			})
			return
		}
		m.providerCredentialField(c, server, doc, credentialStored)
	})
}

// providerTextCommit saves a text field when the focus leaves it: the
// gesture the touch editor commits on.
func (m *Mobile) providerTextCommit(field ui.Element, key string, server *clientcore.ServerCore, doc *mobileProviderDocState, readOnly bool) {
	if readOnly {
		return
	}
	if field.Changed() {
		m.scheduleProviderSave(server, doc)
	}
	lost := m.settingsFieldLostFocus(key, field.Focused())
	if field.Submitted() || lost {
		m.requestProviderSave(server, doc)
	}
}

// scheduleProviderSave writes the form once typing stops, so input that never
// loses the focus — the app backgrounds, another surface takes it — is not
// lost.
func (m *Mobile) scheduleProviderSave(server *clientcore.ServerCore, doc *mobileProviderDocState) {
	m.mu.Lock()
	m.providerIdleToken++
	token := m.providerIdleToken
	m.mu.Unlock()
	time.AfterFunc(providerIdleDelay, func() {
		m.onMain(func() {
			m.mu.Lock()
			current := m.providerIdleToken == token
			m.mu.Unlock()
			if current {
				m.saveProviderDocument(server, doc)
			}
		})
	})
}

// settingsFieldLostFocus reports whether the field key lost the focus it
// held last frame. MyGo reports focus, not its loss, so the editor tracks
// the one text field that held it.
func (m *Mobile) settingsFieldLostFocus(key string, focused bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if focused {
		m.settingsFocus = key
		return false
	}
	if m.settingsFocus == key {
		m.settingsFocus = ""
		return true
	}
	return false
}

// providerCredentialField is the write-only credential input: one box with
// the reveal toggle and, while the store holds a value, a clear action
// inside its trailing edge. It saves on focus loss.
func (m *Mobile) providerCredentialField(c *ui.Context, server *clientcore.ServerCore, doc *mobileProviderDocState, stored bool) {
	t := c.Theme()
	form := doc.form
	ui.Column(c).FillWidth().Gap(clientui.Space4).Children(func() {
		ui.Text(c, msg(c, "settings.providers.auth", nil)).FontWeight(600).Role(ui.RoleHeading).Level(3)
		if form.authType == "none" {
			ui.Text(c, msg(c, "settings.providers.authNoneNote", nil)).
				TextColor(t.TextMuted).FontSize(13)
		} else {
			ui.Text(c, msg(c, "settings.providers.credentialHint", nil)).
				TextColor(t.TextMuted).FontSize(13)
		}
	})
	placeholder := msg(c, "settings.providers.apiKeyPlaceholder", nil)
	if stored {
		placeholder = msg(c, "settings.providers.apiKeyStored", nil)
	}
	m.mu.Lock()
	if m.providerCredReset {
		m.providerCredReset = false
		form.credential = ""
	}
	visible := m.providerCredentialVisible
	m.mu.Unlock()
	box := ui.Row(c).FillWidth().MinHeight(44).Radius(6).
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
			clearLabel := msg(c, "settings.providers.clearCredential", nil)
			if clientui.QuietIcon(c, "prov-credential-clear", clearLabel, clearLabel, icons.Trash,
				clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
				m.removeProviderCredential(server, doc.id)
			}
		}
		revealLabel := msg(c, "settings.providers.showKey", nil)
		revealIcon := icons.Eye
		if visible {
			revealLabel = msg(c, "settings.providers.hideKey", nil)
			revealIcon = icons.EyeOff
		}
		if clientui.QuietIcon(c, "prov-credential-reveal", revealLabel, revealLabel, revealIcon,
			clientui.QuietIconOptions{Density: clientui.DensityComfortable}).Clicked() {
			m.mu.Lock()
			m.providerCredentialVisible = !m.providerCredentialVisible
			m.mu.Unlock()
		}
		// The box carries the border the plain inputs draw, from the same
		// focus and hover states.
		switch {
		case input.Focused():
			box.BorderColor(clientui.InputBorderFocused(t))
		case box.Hovered():
			box.BorderColor(t.Border.Mix(t.Text, 0.25))
		}
		lost := m.settingsFieldLostFocus("credential", input.Focused())
		if (input.Submitted() || lost) && strings.TrimSpace(form.credential) != "" {
			m.storeProviderCredential(server, doc, strings.TrimSpace(form.credential))
		}
	})
}

// providerRowByID reads one row's summary.
func (m *Mobile) providerRowByID(id string) (mobileProviderRow, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, row := range m.providers {
		if row.id == id {
			return row, true
		}
	}
	return mobileProviderRow{}, false
}

// providerAddForm renders the new-provider draft in the detail's place.
func (m *Mobile) providerAddForm(c *ui.Context, server *clientcore.ServerCore) {
	t := c.Theme()
	m.mu.Lock()
	err := m.providerCreateErr
	revision := m.providerCreateRevision
	busy := m.providerCreateBusy
	m.mu.Unlock()
	ui.Column(c).Grow(1).FillWidth().Children(func() {
		ui.Scroll(c).Grow(1).MinHeight(0).FillWidth().Children(func() {
			ui.Column(c).Padding(4, 16, 24, 16).Gap(16).FillWidth().Children(func() {
				if err != "" {
					ui.Text(c, err).TextColor(t.Danger).Role(ui.RoleAlert).FontSize(13)
					if revision == "" && ui.Button(c, msg(c, "settings.providers.retry", nil)).
						Height(44).Padding(0, 12).Clicked() {
						m.loadProviderCreateRevision(server)
					}
				}
				clientui.SettingsField(c, msg(c, "settings.providers.name", nil), func() {
					ui.TextInput(c.Key("prov-new-name"), &m.providerCreate.name).
						Label(msg(c, "settings.providers.name", nil)).FillWidth()
				})
				clientui.SettingsField(c, msg(c, "settings.providers.protocol", nil), func() {
					clientui.SettingsSelectTouch(c, clientui.SettingsSelectOptions{
						Key: "prov-new-protocol", Open: &m.providerProtocolOpen,
						Value: m.providerCreate.protocol,
						Items: func() (items []clientui.SettingsSelectItem) {
							for _, option := range providerProtocolOptions {
								items = append(items, clientui.SettingsSelectItem{Value: option, Label: providerProtocolLabel(option)})
							}
							return items
						}(),
						OnPick: func(choice string) { m.providerCreate.protocol = choice },
					})
				})
				clientui.SettingsField(c, msg(c, "settings.providers.baseURL", nil), func() {
					ui.TextInput(c.Key("prov-new-url"), &m.providerCreate.baseURL).
						Label(msg(c, "settings.providers.baseURL", nil)).
						Placeholder(msg(c, "settings.providers.baseURLPlaceholder", nil)).FillWidth()
					ui.Text(c, msg(c, "settings.providers.baseURLHint", nil)).
						TextColor(c.Theme().TextMuted).FontSize(13)
				})
				clientui.SettingsField(c, msg(c, "settings.providers.apiKey", nil), func() {
					ui.TextInput(c.Key("prov-new-key"), &m.providerCreate.apiKey).
						Label(msg(c, "settings.providers.apiKey", nil)).Password().FillWidth()
					ui.Text(c, msg(c, "settings.providers.apiKeyHint", nil)).
						TextColor(c.Theme().TextMuted).FontSize(13)
				})
			})
		})
		// The draft's footer: cancel asks a dirty draft first, create runs
		// when the revision and the two required fields are in.
		ui.Row(c).FillWidth().Gap(clientui.Space8).AlignItems(ui.Center).
			Padding(clientui.Space12, 16).
			BorderWidth(1, 0, 0, 0).BorderColor(c.Theme().Border).Children(func() {
			if ui.Button(c, msg(c, "common.cancel", nil)).Height(44).Padding(0, 12).Clicked() {
				m.requestCancelDraft(server)
			}
			ui.Spacer(c)
			disabled := busy || revision == "" || strings.TrimSpace(m.providerCreate.name) == "" ||
				strings.TrimSpace(m.providerCreate.baseURL) == ""
			if ui.Button(c, msg(c, "settings.providers.createAction", nil)).
				Height(44).Padding(0, 12).Disabled(disabled).Clicked() {
				m.submitProviderDraft(server)
			}
		})
	})
}

// selectProviderStateOnly refreshes a detail's fetched state for an already
// selected provider id without pushing another route entry.
func (m *Mobile) selectProviderStateOnly(id string) {
	m.mu.Lock()
	m.providerOpenID = id
	m.providerCreating = false
	m.providerDoc = nil
	m.providerDocErr = ""
	m.providerDocLoading = false
	m.providerDocLoadingID = ""
	m.providerModels = nil
	m.providerModelsErr = ""
	m.mu.Unlock()
}

// closeProviderDetail runs the provider detail's back action: a create draft
// confirms its discard when dirty, an existing provider flushes pending edits
// and closes back to the list. The top-bar arrow calls it; system back goes
// straight through the router.
func (m *Mobile) closeProviderDetail(server *clientcore.ServerCore, creating bool) {
	if creating {
		// A dirty draft confirms its own discard first.
		m.requestCancelDraft(server)
		return
	}
	m.flushProviderEdits(server)
	m.backSettingsTo(settingsCategoryPath("providers"))
}

// requestCancelDraft cancels the add form, confirming dirty input.
func (m *Mobile) requestCancelDraft(server *clientcore.ServerCore) {
	m.mu.Lock()
	dirty := m.providerCreate.dirty()
	m.mu.Unlock()
	if dirty {
		m.mu.Lock()
		m.providerDraftDiscardOpen = true
		m.mu.Unlock()
		return
	}
	m.cancelProviderDraft(server)
}

// submitProviderDraft validates and creates the provider, then stores the
// key. The provider ID is derived from the name: a taken ID moves to the
// next numeric suffix instead of asking the user to invent one.
func (m *Mobile) submitProviderDraft(server *clientcore.ServerCore) {
	m.mu.Lock()
	form := m.providerCreate
	revision := m.providerCreateRevision
	if field, key := validateProviderDraft(form); key != "" {
		m.providerCreateErr = msgNow(key, nil)
		m.providerCreateField = field
		m.mu.Unlock()
		return
	}
	base := providerIDBase(form.name)
	taken := make(map[string]bool, len(m.providers))
	for _, row := range m.providers {
		taken[row.id] = true
	}
	m.providerCreateBusy = true
	m.providerCreateErr = ""
	m.mu.Unlock()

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
				m.onMain(func() {
					m.mu.Lock()
					m.providerCreateBusy = false
					if strings.Contains(err.Error(), "provider_exists") {
						m.providerCreateErr = msgNow("settings.providers.errNameTaken", nil)
						m.providerCreateField = "name"
					} else {
						m.providerCreateErr = providerErrorText(err.Error())
					}
					m.mu.Unlock()
				})
				return
			}
			var credentialErr error
			if authType == "store" {
				credentialErr = server.Connection().StoreProviderCredential(context.Background(), id, apiKey)
			}
			m.onMain(func() {
				m.mu.Lock()
				m.providerCreateBusy = false
				m.providerCreate = mobileProviderCreateForm{}
				m.providerCreateErr = ""
				m.providerCreateRevision = ""
				m.providerDoc = nil
				m.providerDocErr = ""
				m.providerDocLoading = false
				m.providerDocLoadingID = ""
				m.providerModels = nil
				m.providerModelsErr = ""
				m.providerModelsRevision = ""
				m.providerModelsExpanded = false
				m.providersNote = msgNow("settings.providers.added", nil)
				if credentialErr != nil {
					m.providersNote = ""
					m.providersErr = providerErrorText(credentialErr.Error())
				}
				clientcore.ResetFetchGate(&m.providersTried, server.ID())
				m.mu.Unlock()
				m.queueSettingsNav("replace", providerDetailRoutePath(doc.ID))
				m.refreshModelCatalog(server)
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
func validateProviderDraft(form mobileProviderCreateForm) (field, key string) {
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
func (m *Mobile) requestProviderSave(server *clientcore.ServerCore, doc *mobileProviderDocState) {
	m.saveProviderDocument(server, doc)
}

// saveProviderDocument writes the editor's fields through the structured
// PUT and reports the outcome in the detail's feedback bar.
func (m *Mobile) saveProviderDocument(server *clientcore.ServerCore, doc *mobileProviderDocState) {
	m.mu.Lock()
	if m.providerDoc == nil || m.providerDoc.id != doc.id {
		m.mu.Unlock()
		return
	}
	form := *doc.form
	saved := form.saveable()
	if saved == doc.original.saveable() {
		m.mu.Unlock()
		return
	}
	if m.providerSaving {
		if saved != m.providerSent.saveable() {
			m.providerSaveQueued = true
		}
		m.mu.Unlock()
		return
	}
	revision := doc.revision
	id := doc.id
	name := providerFormName(&form, id)
	m.providerSaving = true
	m.providerSent = form
	m.mu.Unlock()

	m.showProviderFeedback(&mobileProviderFeedback{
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
		m.onMain(func() {
			m.mu.Lock()
			m.providerSaving = false
			queued := m.providerSaveQueued
			m.providerSaveQueued = false
			if m.providerDoc == nil || m.providerDoc.id != id {
				m.mu.Unlock()
				return
			}
			if err != nil {
				// The two switches snap back to the saved state; text the
				// user typed stays where it is.
				m.providerDoc.form.enabled = m.providerDoc.original.enabled
				m.providerDoc.form.protocol = m.providerDoc.original.protocol
				m.mu.Unlock()
				m.showProviderFailure(name, providerErrorText(err.Error()),
					func() { m.saveProviderDocument(server, doc) })
				return
			}
			m.providerDoc.revision = written.Revision
			m.providerDoc.source = "configured"
			m.providerDoc.original = saved
			clientcore.ResetFetchGate(&m.providersTried, server.ID())
			m.mu.Unlock()
			if queued {
				m.saveProviderDocument(server, doc)
				m.refreshProviders(server)
				return
			}
			m.showProviderSuccess(name)
			m.refreshProviders(server)
			m.refreshModelCatalog(server)
		})
	}()
}

// providerFormName is the name the page shows for a form, or its ID.
func providerFormName(form *mobileProviderForm, id string) string {
	if name := strings.TrimSpace(form.name); name != "" {
		return name
	}
	return id
}

// showProviderSuccess reports a completed write in the detail's feedback bar.
func (m *Mobile) showProviderSuccess(name string) {
	m.showProviderFeedback(&mobileProviderFeedback{
		state:   "success",
		message: msgNow("settings.providers.saved", map[string]any{"provider": name}),
	}, 3500*time.Millisecond)
}

// showProviderFailure reports a refused write, with a retry and a close
// action, for longer than a success.
func (m *Mobile) showProviderFailure(name, reason string, retry func()) {
	m.showProviderFeedback(&mobileProviderFeedback{
		state: "failure",
		message: msgNow("settings.providers.saveFailed",
			map[string]any{"provider": name, "error": reason}),
		retry: retry,
	}, 8000*time.Millisecond)
}

// deleteProvider removes the entry, after the confirmation overlay.
func (m *Mobile) deleteProvider(server *clientcore.ServerCore, id, baseRevision string) {
	go func() {
		err := server.Connection().DeleteProviderDocument(context.Background(), id, baseRevision)
		m.onMain(func() {
			m.mu.Lock()
			if err != nil {
				m.providerDocErr = providerErrorText(err.Error())
				m.mu.Unlock()
				return
			}
			m.providerDoc = nil
			m.providerDocErr = ""
			m.providerDocLoading = false
			m.providerDocLoadingID = ""
			m.providerModels = nil
			m.providerModelsErr = ""
			m.providerModelsRevision = ""
			m.providersNote = ""
			m.providerFeedback = nil
			clientcore.ResetFetchGate(&m.providersTried, server.ID())
			m.mu.Unlock()
			if strings.HasPrefix(m.settingsRouterPath(), providerDetailPrefix) {
				m.queueSettingsNav("back", settingsCategoryPath("providers"))
			}
			m.refreshModelCatalog(server)
		})
	}()
}

// storeProviderCredential writes the credential value through the
// write-only endpoint. A provider in no-auth mode never reads a stored
// credential, so saving a key there first switches the saved provider to the
// store.
func (m *Mobile) storeProviderCredential(server *clientcore.ServerCore, doc *mobileProviderDocState, value string) {
	m.mu.Lock()
	if m.providerDoc == nil || m.providerDoc.id != doc.id {
		m.mu.Unlock()
		return
	}
	id := doc.id
	flip := doc.form.authType == "none"
	name := providerFormName(doc.form, id)
	m.mu.Unlock()

	m.showProviderFeedback(&mobileProviderFeedback{
		state:   "pending",
		message: msgNow("settings.providers.saving", map[string]any{"provider": name}),
	}, 0)
	go func() {
		err := server.Connection().StoreProviderCredential(context.Background(), id, value)
		m.onMain(func() {
			if err != nil {
				m.showProviderFailure(name, providerErrorText(err.Error()),
					func() { m.storeProviderCredential(server, doc, value) })
				return
			}
			m.mu.Lock()
			m.providerCredReset = true
			if flip && m.providerDoc != nil && m.providerDoc.id == id {
				m.providerDoc.form.authType = "store"
			}
			m.mu.Unlock()
			if flip {
				// The document write flips the provider to store auth and
				// refreshes the catalog when it lands.
				m.saveProviderDocument(server, doc)
				return
			}
			m.showProviderSuccess(name)
			m.refreshProviders(server)
			m.refreshModelCatalog(server)
		})
	}()
}

// removeProviderCredential deletes the stored credential.
func (m *Mobile) removeProviderCredential(server *clientcore.ServerCore, id string) {
	m.mu.Lock()
	name := id
	if m.providerDoc != nil && m.providerDoc.id == id {
		name = providerFormName(m.providerDoc.form, id)
	}
	m.mu.Unlock()
	go func() {
		err := server.Connection().DeleteProviderCredential(context.Background(), id)
		m.onMain(func() {
			if err != nil && !isCredentialNotFound(err) {
				m.showProviderFailure(name, providerErrorText(err.Error()),
					func() { m.removeProviderCredential(server, id) })
				return
			}
			m.showProviderSuccess(name)
			m.refreshProviders(server)
			m.refreshModelCatalog(server)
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

// isCredentialNotFound reports whether err is the credential endpoint's 404.
func isCredentialNotFound(err error) bool {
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
