package daemon

import (
	"context"

	"github.com/ijkzen/artemis/internal/catalog"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/credential"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/registry"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// credentialedProviders lists provider IDs with a stored credential.
func credentialedProviders(store *credential.Store) func() []string {
	if store == nil {
		return nil
	}
	return func() []string { return store.Known(credential.ScopeProviders) }
}

// hasStoredCredential checks one provider's stored credential on demand.
func hasStoredCredential(store *credential.Store) func(ctx context.Context, providerID string) (bool, error) {
	if store == nil {
		return nil
	}
	return func(ctx context.Context, providerID string) (bool, error) {
		key, err := credential.NewKey(string(credential.ScopeProviders), providerID)
		if err != nil {
			return false, nil
		}
		value, err := store.Get(ctx, key)
		if err != nil {
			return false, nil
		}
		return !value.IsZero(), nil
	}
}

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

// catalogEnvFunc exposes a catalog provider's environment names to credential
// resolution, or nil when no catalog is configured.
func catalogEnvFunc(service *catalog.Service) func(string) []string {
	if service == nil {
		return nil
	}
	return service.ProviderEnv
}

// catalogProviderFunc exposes unconfigured catalog providers.
func catalogProviderFunc(service *catalog.Service) func(string) (registry.CatalogProvider, bool) {
	if service == nil {
		return nil
	}
	return func(providerID string) (registry.CatalogProvider, bool) {
		defaults, ok := service.ProviderDefaults(providerID)
		if !ok {
			return registry.CatalogProvider{}, false
		}
		return registry.CatalogProvider{
			ID: defaults.ID, Name: defaults.Name, Protocol: defaults.Protocol,
			BaseURL: defaults.BaseURL, Env: defaults.Env, NoAuth: defaults.NoAuth,
		}, true
	}
}

// catalogProvidersFunc lists the catalog providers usable without config.
func catalogProvidersFunc(service *catalog.Service) func() []registry.CatalogProvider {
	if service == nil {
		return nil
	}
	return func() []registry.CatalogProvider {
		return toRegistryCatalogProviders(service.CatalogProviders())
	}
}

// allCatalogProvidersFunc lists every catalog provider, including ones with
// no credential, for the settings search.
func allCatalogProvidersFunc(service *catalog.Service) func() []registry.CatalogProvider {
	if service == nil {
		return nil
	}
	return func() []registry.CatalogProvider {
		return toRegistryCatalogProviders(service.AllProviderDefaults())
	}
}

func toRegistryCatalogProviders(defaults []catalog.ProviderDefaults) []registry.CatalogProvider {
	out := make([]registry.CatalogProvider, 0, len(defaults))
	for _, item := range defaults {
		out = append(out, registry.CatalogProvider{
			ID: item.ID, Name: item.Name, Protocol: item.Protocol,
			BaseURL: item.BaseURL, Env: item.Env, NoAuth: item.NoAuth,
		})
	}
	return out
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

// resolveSessionModel applies the catalog selection precedence for work that
// has no turn context, such as a manual compaction.
func resolveSessionModel(ctx context.Context, store *state.Store, configs *config.Manager, service *catalog.Service, sessionID string) (catalog.Selection, error) {
	session, err := store.GetSession(ctx, sessionID)
	if err != nil {
		return catalog.Selection{}, err
	}
	workspace, err := store.GetWorkspace(ctx, session.WorkspaceID)
	if err != nil {
		return catalog.Selection{}, err
	}
	resolved := configs.Resolve(workspace.Root)
	agentModel := ""
	if profile, ok := resolved.Settings.Agents[session.AgentID]; ok {
		agentModel = profile.Model
	}
	override := ""
	sessionModel := session.Model
	if session.ModelOverride {
		override, sessionModel = session.Model, ""
	}
	if service == nil {
		raw := firstNonEmpty(override, agentModel, sessionModel, resolved.Settings.Model)
		ref, err := catalog.ParseReference(raw)
		if err != nil {
			return catalog.Selection{}, err
		}
		return catalog.Selection{Reference: ref}, nil
	}
	return service.Resolve(ctx, catalog.ResolveRequest{
		WorkspaceID:   session.WorkspaceID,
		Override:      override,
		AgentModel:    agentModel,
		SessionModel:  sessionModel,
		ConfigDefault: resolved.Settings.Model,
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
