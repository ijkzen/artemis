package catalog

import (
	"context"
	"fmt"
	"sort"
)

// Models returns the merged inventory for one workspace. A default listing
// carries only enabled, available models; includeUnavailable adds disabled and
// uncredentialed entries with their reasons.
func (s *Service) Models(ctx context.Context, req ListRequest) (List, error) {
	providers, diagnostics, err := s.merged(ctx, req.WorkspaceID)
	if err != nil {
		return List{}, err
	}
	models := make([]Model, 0, len(providers))
	for _, provider := range providers {
		if req.ProviderID != "" && provider.ID != req.ProviderID {
			continue
		}
		for _, model := range provider.Models {
			if !req.IncludeUnavailable && (!model.Available || model.Disabled) {
				continue
			}
			models = append(models, model)
		}
	}
	sort.SliceStable(models, func(i, j int) bool {
		return models[i].Reference.String() < models[j].Reference.String()
	})
	if diagnostics == nil {
		diagnostics = []Diagnostic{}
	}
	return List{Models: models, Diagnostics: diagnostics}, nil
}

// Lookup returns one merged model and the resolved variant overlay. It fails
// for a model that is absent or unavailable and for an unknown variant.
func (s *Service) Lookup(ctx context.Context, workspaceID string, ref Reference) (Model, Variant, error) {
	providers, _, err := s.merged(ctx, workspaceID)
	if err != nil {
		return Model{}, Variant{}, err
	}
	providerEntry, ok := providers[ref.ProviderID]
	if !ok {
		return Model{}, Variant{}, &Error{Code: CodeModelUnavailable,
			Message: fmt.Sprintf("%s/%s is not in the catalog", ref.ProviderID, ref.ModelID)}
	}
	model, ok := modelFor(providerEntry, ref.ModelID)
	if !ok {
		return Model{}, Variant{}, &Error{Code: CodeModelUnavailable,
			Message: fmt.Sprintf("%s/%s is not in the catalog", ref.ProviderID, ref.ModelID)}
	}
	if !model.Available {
		reason := model.Reason
		if reason == "" {
			reason = ReasonNotConfigured
		}
		return Model{}, Variant{}, &Error{Code: CodeModelUnavailable,
			Message: fmt.Sprintf("%s is unavailable: %s", ref.ProviderID+"/"+ref.ModelID, reason)}
	}
	variant, ok := model.Variant(ref.Variant)
	if !ok {
		return Model{}, Variant{}, &Error{Code: CodeVariantUnavailable,
			Message: fmt.Sprintf("%s/%s has no variant %q", ref.ProviderID, ref.ModelID, ref.Variant)}
	}
	if err := validateSettingsForProtocol(string(model.Protocol), variant.Settings); err != nil {
		return Model{}, Variant{}, &Error{Code: CodeVariantUnavailable,
			Message: fmt.Sprintf("variant %q: %v", variant.ID, err)}
	}
	return model, variant, nil
}

// Resolve applies the selection precedence: command or subagent override,
// agent profile, session, config default, then the newest available
// text-and-tools model. An explicit unavailable selection fails; it never
// falls back silently.
func (s *Service) Resolve(ctx context.Context, req ResolveRequest) (Selection, error) {
	candidates := []string{req.Override, req.AgentModel, req.SessionModel, req.ConfigDefault}
	providers, _, err := s.merged(ctx, req.WorkspaceID)
	if err != nil {
		return Selection{}, err
	}
	for _, raw := range candidates {
		if raw == "" {
			continue
		}
		ref, err := ParseReference(raw)
		if err != nil {
			return Selection{}, err
		}
		providerEntry, ok := providers[ref.ProviderID]
		if !ok {
			return Selection{}, &Error{Code: CodeModelUnavailable,
				Message: fmt.Sprintf("%s/%s is not in the catalog", ref.ProviderID, ref.ModelID)}
		}
		model, ok := modelFor(providerEntry, ref.ModelID)
		if !ok {
			return Selection{}, &Error{Code: CodeModelUnavailable,
				Message: fmt.Sprintf("%s/%s is not in the catalog", ref.ProviderID, ref.ModelID)}
		}
		if !model.Available {
			reason := model.Reason
			if reason == "" {
				reason = ReasonNotConfigured
			}
			return Selection{}, &Error{Code: CodeModelUnavailable,
				Message: fmt.Sprintf("%s is unavailable: %s", model.ModelID(), reason)}
		}
		variant, ok := model.Variant(ref.Variant)
		if !ok {
			return Selection{}, &Error{Code: CodeVariantUnavailable,
				Message: fmt.Sprintf("%s has no variant %q", model.ModelID(), ref.Variant)}
		}
		if err := validateSettingsForProtocol(string(model.Protocol), variant.Settings); err != nil {
			return Selection{}, &Error{Code: CodeVariantUnavailable,
				Message: fmt.Sprintf("variant %q: %v", variant.ID, err)}
		}
		return Selection{Reference: ref, Model: model, Variant: variant}, nil
	}
	models := make([]Model, 0)
	for _, provider := range providers {
		for _, model := range provider.Models {
			if model.Available && !model.Disabled && model.SupportsTextAndTools() {
				models = append(models, model)
			}
		}
	}
	if len(models) == 0 {
		return Selection{}, &Error{Code: CodeModelUnavailable,
			Message: "no enabled model with text output and tool calls is available"}
	}
	SortModels(models)
	model := models[0]
	ref := Reference{ProviderID: model.Reference.ProviderID, ModelID: model.Reference.ModelID}
	variant := Variant{ID: DefaultVariant}
	if req.PreferMaxEffortOnFallback {
		if top, ok := highestThinkingVariant(model.Variants); ok {
			if err := validateSettingsForProtocol(string(model.Protocol), top.Settings); err != nil {
				return Selection{}, &Error{Code: CodeVariantUnavailable,
					Message: fmt.Sprintf("%s variant %q: %v", model.ModelID(), top.ID, err)}
			}
			ref.Variant = top.ID
			variant = top
		}
	}
	return Selection{Reference: ref, Model: model, Variant: variant}, nil
}
