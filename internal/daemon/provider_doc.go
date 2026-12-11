package daemon

import (
	"context"
	"errors"
	"net/http"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/protocol"
)

// The provider editor's document endpoints. The settings UI reads a redacted
// provider with the revision to write against, writes the editor's fields
// through a structured PUT whose base revision the server enforces, and
// deletes — or resets, for a catalog provider — with a revision. Credential
// values never travel here: they go through the write-only credential
// endpoint.

// GetProviderDocument implements GET /api/v1/providers/{id}.
func (h *Handler) GetProviderDocument(ctx context.Context, params protocol.GetProviderDocumentParams) (*protocol.ProviderDocument, error) {
	return h.providerDocument(ctx, params.ID)
}

// providerDocument builds the redacted document one provider shows in the
// editor: the configured declaration, else the catalog defaults, else
// nothing.
func (h *Handler) providerDocument(ctx context.Context, id string) (*protocol.ProviderDocument, error) {
	if h.config == nil {
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"config_unavailable", "configuration manager unavailable")
	}
	revision := h.config.Revision("")
	source := protocol.ProviderDocumentSourceConfigured
	catalog := false
	configured, ok := h.config.GetProvider(id)
	if !ok {
		defaults, known := h.catalogProvider(id)
		if !known {
			return nil, apierr.New(http.StatusNotFound, apierr.TypeNotFound,
				"provider_not_found", "provider not found")
		}
		source = protocol.ProviderDocumentSourceCatalog
		catalog = true
		configured = config.Provider{
			ID:       defaults.ID,
			Name:     defaults.Name,
			Protocol: defaults.Protocol,
			BaseURL:  defaults.BaseURL,
			Auth:     config.Auth{Env: append([]string(nil), defaults.Env...)},
		}
		if defaults.NoAuth {
			configured.Auth.Type = config.AuthNone
		}
	} else if configured.Project {
		source = protocol.ProviderDocumentSourceProject
	}
	return providerDocumentOf(id, revision, source, catalog, configured), nil
}

// catalogProvider looks one ID's catalog defaults up, or reports that the ID
// names no catalog provider.
func (h *Handler) catalogProvider(id string) (catalogDefaults, bool) {
	if h.models == nil {
		return catalogDefaults{}, false
	}
	defaults, ok := h.models.ProviderDefaults(id)
	if !ok {
		return catalogDefaults{}, false
	}
	return catalogDefaults{
		ID: defaults.ID, Name: defaults.Name, Protocol: defaults.Protocol,
		BaseURL: defaults.BaseURL, Env: defaults.Env, NoAuth: defaults.NoAuth,
	}, true
}

// catalogDefaults is the handler's view of the catalog's provider defaults.
type catalogDefaults struct {
	ID       string
	Name     string
	Protocol string
	BaseURL  string
	Env      []string
	NoAuth   bool
}

// providerDocumentOf renders one provider for the wire. A literal credential
// value never leaves the process: the auth view carries the source and the
// environment names alone.
func providerDocumentOf(id, revision string, source protocol.ProviderDocumentSource, catalog bool, provider config.Provider) *protocol.ProviderDocument {
	doc := &protocol.ProviderDocument{
		ID:       id,
		Revision: revision,
		Source:   source,
		Provider: protocol.ProviderDetail{
			Name:     protocol.NewOptString(provider.Name),
			Protocol: canonicalProtocolName(provider.Protocol),
			BaseURL:  redactedBaseURL(provider.BaseURL),
			Auth: protocol.ProviderDetailAuth{
				Type: authTypeName(provider.Auth.Type),
				Env:  append([]string(nil), provider.Auth.Env...),
			},
			Disabled: provider.Disabled,
		},
	}
	if catalog {
		doc.Catalog = protocol.NewOptBool(true)
	}
	return doc
}

// redactedBaseURL is a baseURL as the document carries it: without
// userinfo, query values, or a fragment (SEC-12).
func redactedBaseURL(raw string) string {
	return provider.RedactedBaseURL(raw)
}

// canonicalProtocolName is the canonical wire protocol name for display, or
// the configured text when it names none.
func canonicalProtocolName(raw string) string {
	switch raw {
	case "openai-chat", "openai", "chat":
		return "openai-chat"
	case "openai-responses", "responses":
		return "openai-responses"
	case "anthropic-messages", "anthropic":
		return "anthropic-messages"
	}
	return raw
}

// authTypeName is the auth type for the editor, or "store" where the
// document does not name one — the credential store is the default source
// the editor shows.
func authTypeName(authType config.AuthType) string {
	switch authType {
	case config.AuthNone:
		return string(config.AuthNone)
	case config.AuthEnv:
		return string(config.AuthEnv)
	case config.AuthValue:
		return string(config.AuthStore)
	}
	return string(config.AuthStore)
}

// PutProviderDocument implements PUT /api/v1/providers/{id}.
func (h *Handler) PutProviderDocument(ctx context.Context, req *protocol.ProviderWrite, params protocol.PutProviderDocumentParams) (*protocol.ProviderDocument, error) {
	if h.config == nil {
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"config_unavailable", "configuration manager unavailable")
	}
	if req == nil {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_body", "invalid request body")
	}
	fields := providerFieldsOf(req.Provider)
	// The editor's wire document has no credential value field, so a literal
	// credential can only arrive as the auth type it is named by. Refuse it
	// before any write: credentials travel only through the write-only
	// credential endpoint.
	if req.Provider.Auth.Type == string(config.AuthValue) {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"provider_credential", "a literal credential value is not accepted through the provider editor")
	}
	resolved, err := h.config.PutProvider(params.ID, fields, req.BaseRevision)
	if err != nil {
		return nil, providerEditorError(err)
	}
	// The document the editor continues from: the written entry with the new
	// revision. The credential is never in it.
	written, _ := h.config.GetProvider(params.ID)
	return providerDocumentOf(params.ID, resolved.Revision,
		protocol.ProviderDocumentSourceConfigured, false, written), nil
}

// DeleteProviderDocument implements DELETE /api/v1/providers/{id}.
func (h *Handler) DeleteProviderDocument(ctx context.Context, params protocol.DeleteProviderDocumentParams) error {
	if h.config == nil {
		return apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"config_unavailable", "configuration manager unavailable")
	}
	_, err := h.config.DeleteProvider(params.ID, params.BaseRevision)
	if err != nil {
		return providerEditorError(err)
	}
	return nil
}

// providerFieldsOf renders the wire document as the manager's editor fields.
func providerFieldsOf(detail protocol.ProviderDetail) config.ProviderFields {
	return config.ProviderFields{
		Name:     detail.Name.Or(""),
		Protocol: detail.Protocol,
		BaseURL:  detail.BaseURL,
		Auth: config.Auth{
			Type: config.AuthType(detail.Auth.Type),
			Env:  append([]string(nil), detail.Auth.Env...),
		},
		Disabled: detail.Disabled,
	}
}

// providerEditorError maps the manager's editor refusals to the wire
// envelope.
func providerEditorError(err error) error {
	var revision *config.ProviderRevisionError
	var managed *config.ProviderManagedError
	var refused *config.ProviderDefaultError
	var exists *config.ProviderExistsError
	var missing *config.ProviderNotFoundError
	var modelDefault *config.ModelDefaultError
	var invalid *config.InvalidPatchError
	switch {
	case errors.As(err, &revision):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"provider_conflict", "the provider moved since it was read; reload it")
	case errors.As(err, &managed):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"provider_managed", "the provider is managed by "+managed.Source+" configuration")
	case errors.As(err, &refused):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"provider_default", "the provider carries the default model")
	case errors.As(err, &exists):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"provider_exists", "a provider with this ID already exists")
	case errors.As(err, &missing):
		return apierr.New(http.StatusNotFound, apierr.TypeNotFound,
			"provider_not_found", "provider not found")
	case errors.As(err, &modelDefault):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"model_default", "the model is selected by the default, an agent, or a command")
	case errors.As(err, &invalid):
		return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"provider_invalid", invalid.Message)
	case errors.Is(err, config.ErrInvalidGlobal):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"config_invalid", "the existing global configuration cannot be parsed")
	default:
		return err
	}
}
