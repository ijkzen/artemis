package daemon

import (
	"context"
	"errors"
	"net/http"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/catalog"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/provider/registry"
	"github.com/ijkzen/artemis/protocol"
)

// The provider model editor's endpoints. The model list is the merged catalog
// filtered to one provider; the write owns the context and output limits,
// tool support, input modalities, reasoning support, and the reasoning-level
// variants. A catalog provider's entry is seeded with its catalog defaults
// when the first overlay is written.

// CreateProviderDocument implements POST /api/v1/providers.
func (h *Handler) CreateProviderDocument(ctx context.Context, req *protocol.ProviderCreate) (*protocol.ProviderDocument, error) {
	if h.config == nil {
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"config_unavailable", "configuration manager unavailable")
	}
	if req == nil {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_body", "invalid request body")
	}
	if _, known := h.catalogProvider(req.ID); known {
		return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
			"provider_exists", "the ID names a catalog provider; configure it through its own document")
	}
	if req.Provider.Auth.Type == string(config.AuthValue) {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"provider_credential", "a literal credential value is not accepted through the provider editor")
	}
	resolved, err := h.config.CreateProvider(req.ID, providerFieldsOf(req.Provider), req.BaseRevision)
	if err != nil {
		return nil, providerEditorError(err)
	}
	written, _ := h.config.GetProvider(req.ID)
	return providerDocumentOf(req.ID, resolved.Revision,
		protocol.ProviderDocumentSourceConfigured, false, written), nil
}

// ListProviderModels implements GET /api/v1/providers/{id}/models.
func (h *Handler) ListProviderModels(ctx context.Context, params protocol.ListProviderModelsParams) (*protocol.ProviderModelList, error) {
	if h.config == nil {
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"config_unavailable", "configuration manager unavailable")
	}
	if h.models == nil {
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"catalog_unavailable", "model catalog unavailable")
	}
	if _, err := h.providerDocument(ctx, params.ID); err != nil {
		return nil, err
	}
	list, err := h.models.Models(ctx, catalog.ListRequest{
		ProviderID:         params.ID,
		IncludeUnavailable: true,
	})
	if err != nil {
		return nil, err
	}
	configured, hasConfig := h.config.GetProvider(params.ID)
	configuredModels := map[string]bool{}
	if hasConfig {
		for modelID := range configured.Models {
			configuredModels[modelID] = true
		}
	}
	out := &protocol.ProviderModelList{
		ProviderID:  params.ID,
		Revision:    h.config.Revision(""),
		Models:      make([]protocol.ProviderModel, 0, len(list.Models)),
		Diagnostics: []protocol.ModelDiagnostic{},
	}
	for _, model := range list.Models {
		out.Models = append(out.Models, toProviderModel(model, configuredModels[model.Reference.ModelID]))
	}
	for _, diagnostic := range list.Diagnostics {
		if diagnostic.ProviderID != "" && diagnostic.ProviderID != params.ID {
			continue
		}
		item := protocol.ModelDiagnostic{Code: diagnostic.Code, Message: diagnostic.Message}
		if diagnostic.ProviderID != "" {
			item.ProviderID = protocol.NewOptString(diagnostic.ProviderID)
		}
		if diagnostic.ModelID != "" {
			item.ModelID = protocol.NewOptString(diagnostic.ModelID)
		}
		if diagnostic.VariantID != "" {
			item.VariantID = protocol.NewOptString(diagnostic.VariantID)
		}
		out.Diagnostics = append(out.Diagnostics, item)
	}
	return out, nil
}

// PutProviderModel implements PUT /api/v1/providers/{id}/models.
func (h *Handler) PutProviderModel(ctx context.Context, req *protocol.ProviderModelWrite, params protocol.PutProviderModelParams) (*protocol.ProviderModelList, error) {
	if h.config == nil {
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"config_unavailable", "configuration manager unavailable")
	}
	if req == nil {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_body", "invalid request body")
	}
	var seed *config.ProviderFields
	if _, ok := h.config.GetProvider(params.ID); !ok {
		defaults, known := h.catalogProvider(params.ID)
		if !known {
			return nil, apierr.New(http.StatusNotFound, apierr.TypeNotFound,
				"provider_not_found", "provider not found")
		}
		fields := config.ProviderFields{
			Name:     defaults.Name,
			Protocol: defaults.Protocol,
			BaseURL:  defaults.BaseURL,
			Auth:     config.Auth{Env: append([]string(nil), defaults.Env...)},
		}
		if defaults.NoAuth {
			fields.Auth.Type = config.AuthNone
		}
		seed = &fields
	}
	if _, err := h.config.PutProviderModel(params.ID, req.ModelID, modelFieldsOf(req.Model), req.BaseRevision, seed); err != nil {
		return nil, providerEditorError(err)
	}
	return h.ListProviderModels(ctx, protocol.ListProviderModelsParams(params))
}

// DeleteProviderModel implements DELETE /api/v1/providers/{id}/models.
func (h *Handler) DeleteProviderModel(ctx context.Context, params protocol.DeleteProviderModelParams) error {
	if h.config == nil {
		return apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"config_unavailable", "configuration manager unavailable")
	}
	if _, err := h.providerDocument(ctx, params.ID); err != nil {
		return err
	}
	if _, err := h.config.DeleteProviderModel(params.ID, params.ModelID, params.BaseRevision); err != nil {
		return providerEditorError(err)
	}
	return nil
}

// ListRemoteProviderModels implements GET /api/v1/providers/{id}/models/remote.
func (h *Handler) ListRemoteProviderModels(ctx context.Context, params protocol.ListRemoteProviderModelsParams) (*protocol.RemoteModelList, error) {
	if h.providers == nil {
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"provider_unavailable", "provider registry unavailable")
	}
	if _, err := h.providerDocument(ctx, params.ID); err != nil {
		return nil, err
	}
	models, err := h.providers.RemoteModels(ctx, params.ID)
	if err != nil {
		switch {
		case errors.Is(err, registry.ErrProviderNotReady):
			return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
				"provider_not_ready", "the provider has no usable endpoint or credential")
		case errors.Is(err, registry.ErrRemoteModels):
			return nil, apierr.New(http.StatusBadGateway, apierr.TypeUnavailable,
				"provider_request_failed", "the provider model list could not be read")
		default:
			return nil, err
		}
	}
	out := &protocol.RemoteModelList{Models: make([]protocol.RemoteModel, 0, len(models))}
	for _, model := range models {
		item := protocol.RemoteModel{ID: model.ID}
		if model.Name != "" {
			item.Name = protocol.NewOptString(model.Name)
		}
		out.Models = append(out.Models, item)
	}
	return out, nil
}

// RecommendModel implements GET /api/v1/models/recommendation.
func (h *Handler) RecommendModel(ctx context.Context, params protocol.RecommendModelParams) (*protocol.ModelRecommendation, error) {
	if h.models == nil {
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"catalog_unavailable", "model catalog unavailable")
	}
	recommendation := h.models.Recommend(params.ModelID, params.ProviderID.Or(""), params.Protocol.Or(""))
	out := &protocol.ModelRecommendation{
		Matched:   recommendation.Matched,
		Context:   recommendation.Context,
		MaxOutput: recommendation.MaxOutput,
		Tools:     recommendation.Tools,
		Input:     append([]string(nil), recommendation.Input...),
		Reasoning: recommendation.Reasoning,
		Variants:  toModelVariants(recommendation.Variants),
	}
	if recommendation.Match != "" {
		out.Match = protocol.NewOptModelRecommendationMatch(
			protocol.ModelRecommendationMatch(recommendation.Match))
	}
	if recommendation.SourceProviderID != "" {
		out.SourceProviderID = protocol.NewOptString(recommendation.SourceProviderID)
	}
	if recommendation.SourceModelID != "" {
		out.SourceModelID = protocol.NewOptString(recommendation.SourceModelID)
	}
	if recommendation.Name != "" {
		out.Name = protocol.NewOptString(recommendation.Name)
	}
	return out, nil
}

// toProviderModel renders one merged model for the editor.
func toProviderModel(model catalog.Model, configured bool) protocol.ProviderModel {
	out := protocol.ProviderModel{
		ID:         model.Reference.ModelID,
		Source:     protocol.ProviderModelSource(model.Source),
		Configured: configured,
		Available:  model.Available,
		Disabled:   protocol.NewOptBool(model.Disabled),
		Context:    model.Context,
		MaxOutput:  model.OutputLimit,
		Tools:      model.Tools,
		Input:      append([]string(nil), model.Input...),
		Reasoning:  model.Reasoning,
		Variants:   toModelVariants(model.Variants),
	}
	if model.Name != "" {
		out.Name = protocol.NewOptString(model.Name)
	}
	if model.Reason != "" {
		out.Reason = protocol.NewOptString(model.Reason)
	}
	return out
}

// modelFieldsOf renders the wire write as the manager's model fields.
func modelFieldsOf(fields protocol.ProviderModelFields) config.ModelFields {
	out := config.ModelFields{
		Context:   fields.Context,
		MaxOutput: fields.MaxOutput,
		Tools:     fields.Tools,
		Input:     append([]string(nil), fields.Input...),
		Reasoning: fields.Reasoning,
	}
	for _, variant := range fields.Variants {
		settings := variant.Settings.Or(protocol.ModelVariantSettings{})
		out.Variants = append(out.Variants, config.ModelVariantFields{
			ID:                   variant.ID,
			ReasoningEffort:      settings.ReasoningEffort.Or(""),
			Thinking:             string(settings.Thinking.Or("")),
			ThinkingBudgetTokens: settings.ThinkingBudgetTokens.Or(0),
		})
	}
	return out
}
