package daemon

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/catalog"
	"github.com/ijkzen/artemis/internal/contextsnapshot"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/registry"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// catalogStatuses converts the registry's redacted provider views into the
// catalog's availability input.
func catalogStatuses(views []registry.ProviderView) []catalog.Status {
	out := make([]catalog.Status, 0, len(views))
	for _, view := range views {
		out = append(out, catalog.Status{
			ID:        view.ID,
			Name:      view.Name,
			Protocol:  view.Protocol,
			BaseURL:   view.BaseURL,
			Available: view.Available,
			Reason:    view.Reason,
		})
	}
	return out
}

// catalogEnvFunc exposes a catalog entry's environment names to credential
// resolution, or nil when no catalog is configured.
func catalogEnvFunc(service *catalog.Service) func(string) []string {
	if service == nil {
		return nil
	}
	return service.ProviderEnv
}

// catalogModelFunc resolves a model's protocol override, wire ID, and variant
// overlay for the provider registry.
func catalogModelFunc(service *catalog.Service) func(ctx context.Context, workspaceID, providerID, modelID, variant string) (registry.ModelConfig, error) {
	if service == nil {
		return nil
	}
	return func(ctx context.Context, workspaceID, providerID, modelID, variant string) (registry.ModelConfig, error) {
		ref := catalog.Reference{ProviderID: providerID, ModelID: modelID, Variant: variant}
		model, resolvedVariant, err := service.Lookup(ctx, workspaceID, ref)
		if err != nil {
			return registry.ModelConfig{}, err
		}
		options := provider.RequestOptions{
			Temperature:          resolvedVariant.Settings.Temperature,
			TopP:                 resolvedVariant.Settings.TopP,
			ReasoningEffort:      resolvedVariant.Settings.ReasoningEffort,
			Thinking:             string(resolvedVariant.Settings.Thinking),
			ThinkingBudgetTokens: resolvedVariant.Settings.ThinkingBudgetTokens,
			Headers:              mergeStringMaps(model.Headers, resolvedVariant.Settings.Headers),
			Body:                 mergeAnyMaps(model.Body, resolvedVariant.Settings.Body),
		}
		return registry.ModelConfig{
			WireID:          model.WireID,
			Protocol:        model.Protocol,
			Options:         options,
			MaxOutputTokens: resolvedVariant.Settings.MaxOutputTokens,
		}, nil
	}
}

// resolveSessionModel applies the same pair and precedence rules as the turn
// resolver for work that has no turn context, such as manual compaction or
// parent-model fallback. The returned Reference carries the winning pair's
// variant (`provider/model#variant`) so callers reading Reference.String()
// receive the model and its thought level together.
func resolveSessionModel(ctx context.Context, store *state.Store, contexts *contextsnapshot.Manager, service *catalog.Service, sessionID string) (catalog.Selection, error) {
	session, err := store.GetSession(ctx, sessionID)
	if err != nil {
		return catalog.Selection{}, err
	}
	mr, err := contexts.SessionModelRequest(ctx, sessionID, session.WorkspaceID)
	if err != nil {
		return catalog.Selection{}, err
	}
	if service == nil {
		raw := firstNonEmpty(mr.Override, mr.AgentModel, mr.SessionModel, mr.DefaultModel)
		ref, err := catalog.ParseReference(raw)
		if err != nil {
			return catalog.Selection{}, err
		}
		return catalog.Selection{Reference: ref}, nil
	}
	return service.Resolve(ctx, catalog.ResolveRequest{
		WorkspaceID:               mr.WorkspaceID,
		Override:                  mr.Override,
		AgentModel:                mr.AgentModel,
		SessionModel:              mr.SessionModel,
		ConfigDefault:             mr.DefaultModel,
		PreferMaxEffortOnFallback: mr.HighestDefaultEffort,
	})
}

// rawUsage preserves the pre-catalog conversion when a selection does not
// name a catalog reference (the server runs without any model source).
func rawUsage(usage *provider.Usage) *protocol.UsageData {
	if usage == nil {
		return &protocol.UsageData{Source: "unavailable"}
	}
	return &protocol.UsageData{
		InputTokens: usage.InputTokens, OutputTokens: usage.OutputTokens,
		ReasoningTokens: usage.ReasoningTokens, CacheReadTokens: usage.CacheReadTokens,
		CacheWriteTokens: usage.CacheWriteTokens, TotalTokens: usage.TotalTokens,
		NonCachedInputTokens: usage.NonCachedInputTokens, Source: "provider",
	}
}

// validateModelSelection validates one `provider/model[#variant]` pair
// reference against the merged catalog (when a catalog service is attached).
// Variant lookup goes through model.Variant, so a level the model does not
// offer fails with model_variant_unavailable rather than reaching a request.
func (h *Handler) validateModelSelection(ctx context.Context, workspaceID, raw string) error {
	if raw == "" {
		return nil
	}
	ref, err := catalog.ParseReference(raw)
	if err != nil {
		return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_model_reference", "model must be provider/model#variant")
	}
	return h.validateModelRef(ctx, workspaceID, ref)
}

func (h *Handler) validateModelRef(ctx context.Context, workspaceID string, ref catalog.Reference) error {
	if h.models == nil {
		return nil
	}
	if _, _, err := h.models.Lookup(ctx, workspaceID, ref); err != nil {
		return modelCatalogAPIError(err)
	}
	return nil
}

func modelCatalogAPIError(err error) error {
	var catalogErr *catalog.Error
	if errors.As(err, &catalogErr) {
		switch catalogErr.Code {
		case catalog.CodeModelUnavailable:
			return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
				"model_unavailable", catalogErr.Message)
		case catalog.CodeVariantUnavailable:
			return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
				"model_variant_unavailable", catalogErr.Message)
		}
	}
	return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
		"model_unavailable", "model is unavailable")
}

// GetResolvedModel implements GET /api/v1/workspaces/{id}/resolved-model.
// Returns the exact model pair reference a non-command turn would request,
// computed through contextsnapshot.EffectiveModel (the same resolution core
// Resolve uses). The composer chip reads it so display equals execution.
func (h *Handler) GetResolvedModel(ctx context.Context, params protocol.GetResolvedModelParams) (*protocol.ResolvedModelResponse, error) {
	workspaceID := string(params.ID)
	workspace, err := h.store.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	sessionID := params.SessionID.Or("")
	if sessionID != "" {
		sess, sErr := h.store.GetSession(ctx, sessionID)
		if sErr != nil || sess.WorkspaceID != workspaceID {
			return nil, apierr.New(http.StatusNotFound, apierr.TypeNotFound, "session_not_found", "session not found")
		}
	}
	if h.contexts == nil {
		fallback := h.resolveConfig(workspace.Root).Settings.Model
		if sessionID != "" {
			sess, _ := h.store.GetSession(ctx, sessionID)
			if sess.Model != "" {
				fallback = sess.Model
			}
		}
		return &protocol.ResolvedModelResponse{Model: fallback}, nil
	}
	model, err := h.contexts.EffectiveModel(ctx, sessionID, workspaceID, params.Agent.Or(""))
	if err != nil {
		if errors.Is(err, state.ErrNotFound) {
			return nil, apierr.New(http.StatusNotFound, apierr.TypeNotFound, "session_not_found", "session not found")
		}
		return nil, modelCatalogAPIError(err)
	}
	return &protocol.ResolvedModelResponse{Model: model}, nil
}

// validateModelPair normalizes and validates a profile's coupled model and
// thought level. An empty model clears the level so the pair never outlives
// its model; a non-empty level must be a variant of that exact model. It
// returns the base `provider/model` string and the level for separate config
// storage.
func (h *Handler) validateModelPair(ctx context.Context, workspaceID, model, thoughtLevel string) (string, string, error) {
	model = strings.TrimSpace(model)
	thoughtLevel = strings.TrimSpace(thoughtLevel)
	if model == "" {
		return "", "", nil
	}
	ref, err := catalog.ParseReference(model)
	if err != nil {
		return "", "", apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_model_reference", "model must be provider/model#variant")
	}
	base := catalog.Reference{ProviderID: ref.ProviderID, ModelID: ref.ModelID}.String()
	lookupRef := ref
	if thoughtLevel != "" {
		lookupRef.Variant = thoughtLevel
	}
	if err := h.validateModelRef(ctx, workspaceID, lookupRef); err != nil {
		return "", "", err
	}
	return base, thoughtLevel, nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func mergeStringMaps(base, overlay map[string]string) map[string]string {
	if len(base) == 0 && len(overlay) == 0 {
		return nil
	}
	out := make(map[string]string, len(base)+len(overlay))
	for key, value := range base {
		out[key] = value
	}
	for key, value := range overlay {
		out[key] = value
	}
	return out
}

func mergeAnyMaps(base, overlay map[string]any) map[string]any {
	if len(base) == 0 && len(overlay) == 0 {
		return nil
	}
	out := make(map[string]any, len(base)+len(overlay))
	for key, value := range base {
		out[key] = value
	}
	for key, value := range overlay {
		out[key] = value
	}
	return out
}

// ListModels implements GET /api/v1/models.
func (h *Handler) ListModels(ctx context.Context, params protocol.ListModelsParams) (*protocol.ModelList, error) {
	workspaceID := ""
	if params.WorkspaceID.Set {
		workspace, err := h.store.GetWorkspace(ctx, string(params.WorkspaceID.Value))
		if err != nil {
			return nil, notFound(err, "workspace_not_found", "workspace not found")
		}
		workspaceID = workspace.ID
	}
	if h.models == nil {
		return &protocol.ModelList{Models: []protocol.ModelSummary{}, Diagnostics: []protocol.ModelDiagnostic{}}, nil
	}
	list, err := h.models.Models(ctx, catalog.ListRequest{
		WorkspaceID:        workspaceID,
		IncludeUnavailable: params.IncludeUnavailable.Set && params.IncludeUnavailable.Value,
	})
	if err != nil {
		return nil, err
	}
	out := &protocol.ModelList{
		Models:      make([]protocol.ModelSummary, 0, len(list.Models)),
		Diagnostics: make([]protocol.ModelDiagnostic, 0, len(list.Diagnostics)),
	}
	for _, model := range list.Models {
		out.Models = append(out.Models, toModelSummary(model))
	}
	for _, diagnostic := range list.Diagnostics {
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

func toModelSummary(model catalog.Model) protocol.ModelSummary {
	summary := protocol.ModelSummary{
		ID:         model.ModelID(),
		ProviderID: model.Reference.ProviderID,
		ModelID:    model.Reference.ModelID,
		Name:       model.Name,
		Protocol:   string(model.Protocol),
		Available:  model.Available,
		Capabilities: protocol.ModelCapabilities{
			Tools:     model.Tools,
			Reasoning: protocol.NewOptBool(model.Reasoning),
			Input:     append([]string(nil), model.Input...),
			Output:    append([]string(nil), model.Output...),
		},
		Limits: protocol.ModelLimits{
			Context: model.Context, Input: model.InputLimit, Output: model.OutputLimit,
		},
		Variants: toModelVariants(model.Variants),
	}
	if summary.Capabilities.Input == nil {
		summary.Capabilities.Input = []string{}
	}
	if summary.Capabilities.Output == nil {
		summary.Capabilities.Output = []string{}
	}
	if model.Family != "" {
		summary.Family = protocol.NewOptString(model.Family)
	}
	if model.Status != "" {
		summary.Status = protocol.NewOptString(model.Status)
	}
	if model.Source != "" {
		summary.Source = protocol.NewOptModelSummarySource(protocol.ModelSummarySource(model.Source))
	}
	if model.Reason != "" {
		summary.Reason = protocol.NewOptString(model.Reason)
	}
	if model.Cost.Known {
		cost := protocol.ModelCost{
			Known:      true,
			Input:      protocol.NewOptFloat64(model.Cost.Input),
			Output:     protocol.NewOptFloat64(model.Cost.Output),
			CacheRead:  protocol.NewOptFloat64(model.Cost.CacheRead),
			CacheWrite: protocol.NewOptFloat64(model.Cost.CacheWrite),
		}
		summary.Cost = protocol.NewOptModelCost(cost)
	}
	return summary
}

// toModelVariants renders catalog variants for the wire.
func toModelVariants(variants []catalog.Variant) []protocol.ModelVariant {
	out := make([]protocol.ModelVariant, 0, len(variants))
	for _, variant := range variants {
		item := protocol.ModelVariant{ID: variant.ID}
		settings := protocol.ModelVariantSettings{}
		any := false
		if variant.Settings.ReasoningEffort != "" {
			settings.ReasoningEffort = protocol.NewOptString(variant.Settings.ReasoningEffort)
			any = true
		}
		if variant.Settings.Thinking != "" {
			settings.Thinking = protocol.NewOptModelVariantSettingsThinking(
				protocol.ModelVariantSettingsThinking(variant.Settings.Thinking))
			any = true
		}
		if variant.Settings.ThinkingBudgetTokens > 0 {
			settings.ThinkingBudgetTokens = protocol.NewOptInt64(variant.Settings.ThinkingBudgetTokens)
			any = true
		}
		if variant.Settings.Temperature != nil {
			settings.Temperature = protocol.NewOptFloat64(*variant.Settings.Temperature)
			any = true
		}
		if variant.Settings.TopP != nil {
			settings.TopP = protocol.NewOptFloat64(*variant.Settings.TopP)
			any = true
		}
		if variant.Settings.MaxOutputTokens > 0 {
			settings.MaxOutputTokens = protocol.NewOptInt64(variant.Settings.MaxOutputTokens)
			any = true
		}
		if any {
			item.Settings = protocol.NewOptModelVariantSettings(settings)
		}
		out = append(out, item)
	}
	return out
}

// memoryModelOptionsFunc resolves the lowest declared reasoning variant for a
// turn's model pair and caps auxiliary maxOutputTokens at min(5000, model limit),
// mirroring ZCode auxiliaryModelOptions while keeping Artemis variant mechanics.
func memoryModelOptionsFunc(service *catalog.Service) func(ctx context.Context, workspaceID, modelRef string) (string, int64) {
	return func(ctx context.Context, workspaceID, modelRef string) (string, int64) {
		capOut := func(n int64) int64 {
			if n <= 0 || n > 5000 {
				return 5000
			}
			return n
		}
		baseModel, err := catalog.ParseReference(modelRef)
		if err != nil || service == nil {
			if i := strings.IndexByte(modelRef, '#'); i >= 0 {
				modelRef = modelRef[:i]
			}
			return modelRef, 5000
		}
		baseRef := baseModel
		baseRef.Variant = ""
		model, _, lerr := service.Lookup(ctx, workspaceID, baseRef)
		if lerr != nil {
			return baseRef.String(), 5000
		}
		if len(model.Variants) > 0 {
			v := model.Variants[0]
			lim := model.OutputLimit
			if v.Settings.MaxOutputTokens > 0 && (lim <= 0 || v.Settings.MaxOutputTokens < lim) {
				lim = v.Settings.MaxOutputTokens
			}
			ref := catalog.Reference{ProviderID: baseRef.ProviderID, ModelID: baseRef.ModelID, Variant: v.ID}
			return ref.String(), capOut(lim)
		}
		return baseRef.String(), capOut(model.OutputLimit)
	}
}
