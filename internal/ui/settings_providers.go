package ui

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
)

// The Providers & Models page: the server's redacted providers with their
// availability, the editor that reads one with its revision and writes the
// structured PUT, the write-only credential path, and the read-only merged
// model catalog.

// providerRow is one provider summary for the page.
type providerRow struct {
	id        string
	name      string
	protocol  string
	reason    string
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

// providerDocState is the open editor's document and its fetch state.
type providerDocState struct {
	id       string
	revision string
	source   string
	catalog  bool
	form     *providerForm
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
		list, err := server.Connection().Providers(context.Background())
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
				rows = append(rows, providerRow{
					id:        summary.ID,
					name:      summary.Name,
					protocol:  summary.Protocol,
					reason:    summary.Reason.Or(""),
					available: summary.Available,
					project:   summary.Auth.Source.Or("") == "project",
				})
			}
			d.providers = rows
		})
	}()
}

// openProviderEditor opens one provider's editor: the document fetch lands
// on the UI thread, which binds the form.
func (d *Desktop) openProviderEditor(server *clientcore.ServerCore, id string) {
	serverID := server.ID()
	d.mu.Lock()
	d.openProvider = id
	d.providerDoc = nil
	d.mu.Unlock()
	go func() {
		doc, err := server.Connection().ProviderDocument(context.Background(), id)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.openProvider != id {
				return // the editor moved on while the fetch ran
			}
			if err != nil {
				d.providersErr = err.Error()
				delete(d.providersTried, serverID)
				return
			}
			d.providersErr = ""
			// The editor's state is built from the document's fields alone;
			// the page never names the wire type.
			d.providerDoc = &providerDocState{
				id:       doc.ID,
				revision: doc.Revision,
				source:   string(doc.Source),
				catalog:  doc.Catalog.Or(false),
				form: &providerForm{
					name:     doc.Provider.Name.Or(""),
					protocol: doc.Provider.Protocol,
					baseURL:  doc.Provider.BaseURL,
					authType: doc.Provider.Auth.Type,
					envNames: strings.Join(doc.Provider.Auth.Env, ", "),
					disabled: doc.Provider.Disabled,
				},
			}
		})
	}()
}

// closeProviderEditor closes the editor.
func (d *Desktop) closeProviderEditor() {
	d.mu.Lock()
	d.openProvider = ""
	d.providerDoc = nil
	d.providersNote = ""
	d.mu.Unlock()
}

// providersSettings is the Providers & Models page.
func (d *Desktop) providersSettings(c *ui.Context) {
	server, _, ok := d.activeServer()
	if !ok {
		settingsNote(c, "settings.servers.none", nil)
		return
	}
	d.mu.Lock()
	open := d.openProvider
	d.mu.Unlock()
	if open != "" {
		d.providerEditor(c, server, open)
		return
	}
	d.providersList(c, server)
}

// providersList is the page's list: the providers with their availability
// and their edit, delete, or reset actions.
func (d *Desktop) providersList(c *ui.Context, server *clientcore.ServerCore) {
	t := c.Theme()
	settingsHeading(c, "settings.cat.providers")
	d.mu.Lock()
	err := d.providersErr
	note := d.providersNote
	providers := d.providers
	tried := d.providersTried[server.ID()]
	d.mu.Unlock()
	if err != "" {
		settingsError(c, err)
	}
	if note != "" {
		settingsSuccess(c, note)
	}
	if len(providers) == 0 && err == "" {
		ui.Text(c, msg(c, "settings.providers.none", nil)).TextColor(t.TextMuted)
	}
	for _, provider := range providers {
		provider := provider
		ui.Row(c.Key("provider-" + provider.id)).Gap(8).AlignItems(ui.Center).Children(func() {
			name := provider.name
			if name == "" {
				name = provider.id
			}
			ui.Text(c, name).Grow(1)
			if provider.available {
				ui.Text(c, msg(c, "settings.providers.available", nil)).TextColor(t.Success).FontSize(12)
			} else {
				ui.Text(c, msg(c, "settings.providers.unavailable", map[string]any{"reason": provider.reason})).
					TextColor(t.TextMuted).FontSize(12)
			}
			if provider.project {
				ui.Text(c, msg(c, "settings.providers.project", nil)).TextColor(t.TextMuted).FontSize(12)
			}
			if ui.Button(c, msg(c, "settings.providers.edit", nil)).Clicked() {
				d.openProviderEditor(server, provider.id)
			}
		})
	}
	if !tried {
		d.refreshProviders(server)
	}
	d.modelsList(c)
}

// modelsList is the merged model catalog, read-only.
func (d *Desktop) modelsList(c *ui.Context) {
	t := c.Theme()
	ui.Text(c, msg(c, "settings.providers.models", nil)).Bold().Role(ui.RoleHeading).Level(3)
	d.mu.Lock()
	models := d.models
	d.mu.Unlock()
	if len(models) == 0 {
		ui.Text(c, msg(c, "settings.providers.modelsEmpty", nil)).TextColor(t.TextMuted)
	}
	for _, model := range models {
		ui.Text(c, model.Reference+" — "+model.Title).FontSize(12)
	}
}

// providerEditor is one provider's editor: the document with its revision,
// the form, the credential path, and the actions.
func (d *Desktop) providerEditor(c *ui.Context, server *clientcore.ServerCore, id string) {
	t := c.Theme()
	d.mu.Lock()
	err := d.providersErr
	note := d.providersNote
	doc := d.providerDoc
	d.mu.Unlock()
	settingsHeading(c, "settings.providers.editor")
	if err != "" {
		settingsError(c, providerErrorText(err))
	}
	if note != "" {
		settingsSuccess(c, note)
	}
	if doc == nil {
		ui.Text(c, "…").TextColor(t.TextMuted)
		if ui.Button(c, msg(c, "pair.cancel", nil)).Clicked() {
			d.closeProviderEditor()
		}
		return
	}
	// A stored credential clears the field, and the view applies it before
	// the input binds: the worker never touches the form.
	d.mu.Lock()
	if d.providerCredReset {
		d.providerCredReset = false
		if doc.form != nil {
			doc.form.credential = ""
		}
	}
	d.mu.Unlock()
	if doc.source == "project" {
		settingsNote(c, "settings.providers.errManaged", nil)
	}
	ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
		ui.Text(c, doc.id).Bold()
		if doc.catalog {
			ui.Text(c, msg(c, "settings.providers.catalog", nil)).TextColor(t.TextMuted).FontSize(12)
		}
		ui.Text(c, msg(c, "settings.config.revision", nil)).TextColor(t.TextMuted).FontSize(12)
		ui.Text(c, doc.revision).FontSize(12)
	})

	form := doc.form
	ui.TextInput(c.Key("prov-name"), &form.name).Label(msg(c, "settings.providers.name", nil))
	protocol := form.protocol
	ui.RadioGroup(c, func() {
		ui.Row(c).Gap(12).Children(func() {
			ui.Radio(c, &protocol, "openai-chat", "openai-chat")
			ui.Radio(c, &protocol, "openai-responses", "openai-responses")
			ui.Radio(c, &protocol, "anthropic-messages", "anthropic-messages")
		})
	})
	form.protocol = protocol
	ui.TextInput(c.Key("prov-url"), &form.baseURL).Label(msg(c, "settings.providers.baseURL", nil))
	if doc.source != "project" {
		auth := form.authType
		ui.RadioGroup(c, func() {
			ui.Row(c).Gap(12).Children(func() {
				ui.Radio(c, &auth, string(protocolAuthNone), msg(c, "settings.providers.authNone", nil))
				ui.Radio(c, &auth, string(protocolAuthEnv), msg(c, "settings.providers.authEnv", nil))
				ui.Radio(c, &auth, string(protocolAuthStore), msg(c, "settings.providers.authStore", nil))
			})
		})
		form.authType = auth
		if form.authType == string(protocolAuthEnv) {
			ui.TextInput(c.Key("prov-env"), &form.envNames).
				Label(msg(c, "settings.providers.envNames", nil)).Placeholder("OPENAI_API_KEY")
		}
		ui.Checkbox(c, &form.disabled, msg(c, "settings.providers.disabled", nil))

		// The credential path: write-only. The value goes to the secret
		// store and never comes back.
		ui.Text(c, msg(c, "settings.providers.auth", nil)).Bold().Role(ui.RoleHeading).Level(3)
		settingsNote(c, "settings.providers.credentialHint", nil)
		ui.TextInput(c.Key("prov-credential"), &form.credential).
			Label(msg(c, "settings.providers.credential", nil)).Password()
		ui.Row(c).Gap(8).Children(func() {
			if ui.Button(c, msg(c, "settings.providers.credentialSave", nil)).
				Disabled(strings.TrimSpace(form.credential) == "").Clicked() {
				d.storeProviderCredential(server, doc.id, strings.TrimSpace(form.credential))
			}
			if ui.Button(c, msg(c, "settings.providers.credentialRemove", nil)).Clicked() {
				d.removeProviderCredential(server, doc.id)
			}
		})
	}

	ui.Row(c).Gap(8).Children(func() {
		if ui.Button(c, msg(c, "pair.cancel", nil)).Clicked() {
			d.closeProviderEditor()
		}
		ui.Spacer(c)
		if doc.catalog && doc.source != "project" {
			if ui.Button(c, msg(c, "settings.providers.reset", nil)).Clicked() {
				d.deleteProvider(server, doc.id, doc.revision)
			}
		}
		if doc.source != "project" {
			if ui.Button(c, msg(c, "settings.providers.delete", nil)).Clicked() {
				d.deleteProvider(server, doc.id, doc.revision)
			}
		}
		if doc.source != "project" {
			if ui.PrimaryButton(c, msg(c, "settings.providers.save", nil)).Clicked() {
				d.saveProvider(server, doc)
			}
		}
	})
}

// Auth types are the provider credential sources the editor offers, as the
// wire spells them.
const (
	protocolAuthNone  = "none"
	protocolAuthEnv   = "env"
	protocolAuthStore = "store"
)

// saveProvider writes the editor's fields through the structured PUT. It
// runs off the UI thread; a conflict reloads the document.
func (d *Desktop) saveProvider(server *clientcore.ServerCore, doc *providerDocState) {
	form := doc.form
	input := clientkit.ProviderWriteInput{
		BaseRevision: doc.revision,
		Name:         strings.TrimSpace(form.name),
		Protocol:     form.protocol,
		BaseURL:      strings.TrimSpace(form.baseURL),
		AuthType:     form.authType,
		AuthEnv:      envNamesOf(form.envNames),
		Disabled:     form.disabled,
	}
	go func() {
		written, err := server.Connection().PutProviderInput(context.Background(), doc.id, input)
		d.onMain(func() {
			d.mu.Lock()
			if err != nil {
				d.providersErr = err.Error()
				d.providersNote = ""
				d.mu.Unlock()
				return
			}
			d.providersErr = ""
			d.providersNote = msgNow("settings.providers.saved", nil)
			// The document is replaced whole, so the view's copy never sees
			// a half-written revision.
			if written != nil {
				d.providerDoc = &providerDocState{
					id:       doc.id,
					revision: written.Revision,
					source:   doc.source,
					catalog:  doc.catalog,
					form:     doc.form,
				}
			}
			delete(d.providersTried, server.ID())
			d.mu.Unlock()
		})
	}()
}

// deleteProvider removes the entry — a catalog provider's reset. It runs
// off the UI thread; a conflict reloads the document.
func (d *Desktop) deleteProvider(server *clientcore.ServerCore, id, baseRevision string) {
	go func() {
		err := server.Connection().DeleteProviderDocument(context.Background(), id, baseRevision)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if err != nil {
				d.providersErr = err.Error()
				return
			}
			d.openProvider = ""
			d.providerDoc = nil
			d.providersNote = ""
			delete(d.providersTried, server.ID())
		})
	}()
}

// storeProviderCredential writes the credential value through the
// write-only endpoint. It runs off the UI thread; the form's cleared field
// is applied by the view, which owns it.
func (d *Desktop) storeProviderCredential(server *clientcore.ServerCore, id, value string) {
	go func() {
		err := server.Connection().StoreProviderCredential(context.Background(), id, value)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if err != nil {
				d.providersErr = err.Error()
				d.providersNote = ""
				return
			}
			d.providersErr = ""
			d.providersNote = msgNow("settings.providers.stored", nil)
			d.providerCredReset = true
		})
	}()
}

// removeProviderCredential deletes the stored credential. It runs off the
// UI thread; a missing credential is already the removed state.
func (d *Desktop) removeProviderCredential(server *clientcore.ServerCore, id string) {
	go func() {
		err := server.Connection().DeleteProviderCredential(context.Background(), id)
		d.onMain(func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			if err != nil && !clientkitIsNotFound(err) {
				d.providersErr = err.Error()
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

// clientkitIsNotFound reports whether err is the credential endpoint's
// 404: removing a credential that is not there is the removed state.
func clientkitIsNotFound(err error) bool {
	var apiErr *clientkit.APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound
}

// providerErrorText is the editor's localized answer to a refused write.
func providerErrorText(err string) string {
	for code, key := range map[string]string{
		"provider_conflict":  "settings.providers.errConflict",
		"provider_default":   "settings.providers.errDefault",
		"provider_managed":   "settings.providers.errManaged",
		"provider_not_found": "settings.providers.errUnknown",
	} {
		if strings.Contains(err, code) {
			return msgNow(key, nil)
		}
	}
	return err
}
