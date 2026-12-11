package catalog

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/provider"
)

// mergeDiagnosticCode is the code a malformed config model reports.
const mergeDiagnosticCode = "model_config_invalid"

// merged builds the inventory for one workspace: bundled catalog, then global
// and project configuration field by field, then local discovery. Config-only
// providers and models are allowed. Availability is decided last from the
// protocol, the enabled state, and a credential, explicit no-auth, or a
// discovered local inventory.
func (s *Service) merged(ctx context.Context, workspaceID, probeProvider string) (map[string]Provider, []Diagnostic, error) {
	resolved, err := s.config(ctx, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	statuses, err := s.statuses(ctx, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	providers := cloneProviders(s.store.current().Providers)
	diagnostics := mergeConfigProviders(providers, resolved.Settings)
	discovered := map[string]bool{}
	s.mergeDiscovery(providers, discovered)
	stored := s.storedProviders()
	if probeProvider != "" && !stored[probeProvider] && s.opts.Credential != nil {
		if ok, err := s.opts.Credential(ctx, probeProvider); err == nil && ok {
			stored[probeProvider] = true
		}
	}

	ids := make([]string, 0, len(providers))
	for id := range providers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		entry := providers[id]
		status, hasStatus := statuses[id]
		available, reason := s.providerAvailability(entry, status, hasStatus, discovered[id], stored[id])
		if entry.Protocol == "" && hasStatus {
			entry.Protocol = canonicalProtocol(status.Protocol)
		}
		if entry.BaseURL == "" && hasStatus {
			entry.BaseURL = status.BaseURL
		}
		if entry.Protocol == "" {
			available, reason = false, ReasonUnsupportedProtocol
		} else if entry.BaseURL == "" {
			available, reason = false, ReasonBaseURLMissing
		}
		entry.Available = available
		entry.Reason = reason
		for modelID, model := range entry.Models {
			if model.Protocol == "" {
				model.Protocol = entry.Protocol
			}
			model.Available = available
			model.Reason = reason
			if model.Available && model.Disabled {
				model.Available, model.Reason = false, ReasonModelDisabled
			}
			if model.Available && model.Protocol == "" {
				model.Available, model.Reason = false, ReasonUnsupportedProtocol
			}
			entry.Models[modelID] = model
		}
		providers[id] = entry
	}
	return providers, diagnostics, nil
}

// storedProviders returns the provider IDs with a stored credential.
func (s *Service) storedProviders() map[string]bool {
	out := map[string]bool{}
	if s.opts.Credentialed == nil {
		return out
	}
	for _, id := range s.opts.Credentialed() {
		out[id] = true
	}
	return out
}

// providerAvailability resolves one provider's availability. A registry
// status wins because it knows the credential source; without one, a local
// inventory or a catalog env credential makes the provider available.
func (s *Service) providerAvailability(entry Provider, status Status, hasStatus, discovered, stored bool) (bool, string) {
	if entry.Disabled || (hasStatus && status.Disabled) {
		return false, ReasonDisabled
	}
	if hasStatus {
		if status.Available {
			return true, ""
		}
		if status.Reason != "" {
			return false, status.Reason
		}
		return false, ReasonNotConfigured
	}
	if discovered || stored {
		return true, ""
	}
	for _, name := range entry.Env {
		if s.opts.Getenv(name) != "" {
			return true, ""
		}
	}
	return false, ReasonNotConfigured
}

// mergeConfigProviders overlays config providers and models over the catalog.
// Config wins field by field; a config-only entry is added.
func mergeConfigProviders(providers map[string]Provider, settings config.Settings) []Diagnostic {
	var diagnostics []Diagnostic
	ids := make([]string, 0, len(settings.Providers))
	for id := range settings.Providers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		configured := settings.Providers[id]
		if id == "" {
			continue
		}
		entry, ok := providers[id]
		if !ok {
			entry = Provider{ID: id, Name: id, Source: SourceConfig, Models: map[string]Model{}}
		}
		if configured.Name != "" {
			entry.Name = configured.Name
		}
		if configured.Protocol != "" {
			entry.Protocol = canonicalProtocol(configured.Protocol)
			if entry.Protocol == "" {
				diagnostics = append(diagnostics, Diagnostic{
					Code: mergeDiagnosticCode, ProviderID: id,
					Message: "provider protocol is not supported",
				})
			}
		} else if entry.Protocol == "" {
			entry.Protocol = protocolForNPM("")
		}
		if configured.BaseURL != "" {
			entry.BaseURL = configured.BaseURL
		}
		entry.Disabled = configured.Disabled
		entry.Source = SourceConfig
		modelIDs := make([]string, 0, len(configured.Models))
		for modelID := range configured.Models {
			modelIDs = append(modelIDs, modelID)
		}
		sort.Strings(modelIDs)
		for _, modelID := range modelIDs {
			model, modelDiagnostics := mergeConfigModel(entry, id, modelID, configured.Models[modelID])
			diagnostics = append(diagnostics, modelDiagnostics...)
			if model == nil {
				delete(entry.Models, modelID)
				continue
			}
			entry.Models[modelID] = *model
		}
		providers[id] = entry
	}
	return diagnostics
}

// mergeConfigModel merges one configured model over its catalog entry. A
// config-only model gets the conservative fallback metadata.
func mergeConfigModel(entry Provider, providerID, modelID string, raw any) (*Model, []Diagnostic) {
	var diagnostics []Diagnostic
	values := map[string]any{}
	switch value := raw.(type) {
	case nil:
	case map[string]any:
		values = value
	case string:
		values = map[string]any{"modelID": value}
	default:
		diagnostics = append(diagnostics, Diagnostic{
			Code: mergeDiagnosticCode, ProviderID: providerID, ModelID: modelID,
			Message: "model must be an object",
		})
		return nil, diagnostics
	}
	model, ok := entry.Models[modelID]
	if !ok {
		model = Model{
			Reference:   Reference{ProviderID: providerID, ModelID: modelID},
			WireID:      modelID,
			Name:        modelID,
			Status:      "active",
			Protocol:    entry.Protocol,
			Tools:       true,
			Input:       []string{"text", "image"},
			Output:      []string{"text"},
			Context:     defaultContext,
			OutputLimit: defaultOutputLimit,
			Source:      SourceConfig,
		}
	}
	model.Source = SourceConfig
	disabled := model.Disabled
	variantsMode := "merge"
	var variants []Variant
	variantsSet := false
	for key, value := range values {
		switch key {
		case "modelID", "wireID":
			if text, ok := asString(value); ok && text != "" {
				model.WireID = text
			}
		case "name":
			if text, ok := asString(value); ok {
				model.Name = text
			}
		case "family":
			if text, ok := asString(value); ok {
				model.Family = text
			}
		case "status":
			if text, ok := asString(value); ok {
				model.Status = text
			}
		case "protocol":
			text, _ := asString(value)
			if protocol := canonicalProtocol(text); protocol != "" {
				model.Protocol = protocol
			} else {
				diagnostics = append(diagnostics, Diagnostic{
					Code: mergeDiagnosticCode, ProviderID: providerID, ModelID: modelID,
					Message: "model protocol is not supported",
				})
			}
		case "tools":
			if flag, ok := asBool(value); ok {
				model.Tools = flag
			}
		case "reasoning":
			if flag, ok := asBool(value); ok {
				model.Reasoning = flag
			}
		case "input":
			if list, ok := stringList(value); ok {
				model.Input = list
			}
		case "output":
			if list, ok := stringList(value); ok {
				model.Output = list
			}
		case "limit", "limits":
			applyLimits(&model, value)
		case "cost":
			applyCost(&model, value)
		case "headers":
			if headers, ok := stringMapValue(value); ok {
				model.Headers = headers
			}
		case "body":
			if body, ok := asMap(value); ok {
				model.Body = cloneMap(body)
			}
		case "disabled":
			if flag, ok := asBool(value); ok {
				disabled = flag
			}
		case "variants":
			parsed, variantDiagnostics := configVariants(value, providerID, modelID)
			diagnostics = append(diagnostics, variantDiagnostics...)
			variants = parsed
			variantsSet = true
		case "variantsMode":
			text, _ := asString(value)
			switch text {
			case "merge", "replace":
				variantsMode = text
			default:
				diagnostics = append(diagnostics, Diagnostic{
					Code: mergeDiagnosticCode, ProviderID: providerID, ModelID: modelID,
					Message: "variantsMode must be merge or replace",
				})
			}
		default:
			diagnostics = append(diagnostics, Diagnostic{
				Code: mergeDiagnosticCode, ProviderID: providerID, ModelID: modelID,
				Message: fmt.Sprintf("unknown model setting %q", key),
			})
		}
	}
	model.Disabled = disabled
	if variantsSet {
		if variantsMode == "replace" {
			model.Variants = variants
		} else {
			model.Variants = mergeVariants(model.Variants, variants)
		}
	}
	return &model, diagnostics
}

func applyLimits(model *Model, raw any) {
	limits, ok := asMap(raw)
	if !ok {
		return
	}
	if value, ok := asInt(limits["context"]); ok && value > 0 {
		model.Context = value
	}
	if value, ok := asInt(limits["input"]); ok && value > 0 {
		model.InputLimit = value
	}
	if value, ok := asInt(limits["output"]); ok && value > 0 {
		model.OutputLimit = value
	}
}

func applyCost(model *Model, raw any) {
	cost, ok := asMap(raw)
	if !ok {
		return
	}
	out := Cost{Known: true}
	out.Input, _ = asFloat(cost["input"])
	out.Output, _ = asFloat(cost["output"])
	out.CacheRead, _ = asFloat(cost["cache_read"])
	if value, ok := asFloat(cost["cacheRead"]); ok {
		out.CacheRead = value
	}
	out.CacheWrite, _ = asFloat(cost["cache_write"])
	if value, ok := asFloat(cost["cacheWrite"]); ok {
		out.CacheWrite = value
	}
	model.Cost = out
}

// configVariants parses config variants as either [{id, settings}] or
// {id: settings}. Settings are strict: an unknown setting is a validation
// error and the variant is dropped.
func configVariants(raw any, providerID, modelID string) ([]Variant, []Diagnostic) {
	var diagnostics []Diagnostic
	switch value := raw.(type) {
	case []any:
		out := make([]Variant, 0, len(value))
		for _, item := range value {
			entry, ok := asMap(item)
			if !ok {
				diagnostics = append(diagnostics, badVariant(providerID, modelID, "", "variant must be an object"))
				continue
			}
			id, _ := asString(entry["id"])
			settingsRaw := entry["settings"]
			if settingsRaw == nil {
				settings := cloneMap(entry)
				delete(settings, "id")
				settingsRaw = settings
			}
			settings, err := ParseSettings(settingsRaw)
			if err != nil {
				diagnostics = append(diagnostics, badVariant(providerID, modelID, id, err.Error()))
				continue
			}
			if id == "" || id == DefaultVariant {
				diagnostics = append(diagnostics, badVariant(providerID, modelID, id, "variant ID must be a non-default name"))
				continue
			}
			out = append(out, Variant{ID: id, Settings: settings})
		}
		return out, diagnostics
	case map[string]any:
		ids := make([]string, 0, len(value))
		for id := range value {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		out := make([]Variant, 0, len(ids))
		for _, id := range ids {
			settings, err := ParseSettings(value[id])
			if err != nil {
				diagnostics = append(diagnostics, badVariant(providerID, modelID, id, err.Error()))
				continue
			}
			if id == "" || id == DefaultVariant {
				diagnostics = append(diagnostics, badVariant(providerID, modelID, id, "variant ID must be a non-default name"))
				continue
			}
			out = append(out, Variant{ID: id, Settings: settings})
		}
		return out, diagnostics
	default:
		return nil, []Diagnostic{badVariant(providerID, modelID, "", "variants must be an object or array")}
	}
}

func badVariant(providerID, modelID, variantID, message string) Diagnostic {
	return Diagnostic{
		Code: CodeVariantInvalid, ProviderID: providerID, ModelID: modelID,
		VariantID: variantID, Message: message,
	}
}

// mergeVariants replaces config variants over catalog variants by ID and
// appends new IDs after the catalog order. The order is semantic: the snapshot
// lists effort levels low to high, and a config array is the editor's chosen
// order. Only the map form's keys are sorted by the parser.
func mergeVariants(catalogVariants, configVariants []Variant) []Variant {
	out := append([]Variant(nil), catalogVariants...)
	index := map[string]int{}
	for i, variant := range out {
		index[variant.ID] = i
	}
	for _, variant := range configVariants {
		if at, ok := index[variant.ID]; ok {
			out[at] = variant
			continue
		}
		index[variant.ID] = len(out)
		out = append(out, variant)
	}
	return out
}

// mergeDiscovery overlays the local inventory. Server-reported limits and
// capabilities win over catalog guesses; failures keep the last inventory.
func (s *Service) mergeDiscovery(providers map[string]Provider, discovered map[string]bool) {
	inventory := s.discovery.Inventory()
	for _, entry := range inventory {
		if len(entry.Models) == 0 {
			continue
		}
		base, ok := providers[entry.ProviderID]
		if !ok {
			base = Provider{
				ID:       entry.ProviderID,
				Name:     entry.Name,
				Protocol: provider.ProtocolOpenAIChat,
				BaseURL:  openAIBaseURL(entry.BaseURL),
				Source:   SourceDiscovery,
				Models:   map[string]Model{},
			}
		}
		discovered[entry.ProviderID] = true
		if entry.Name != "" {
			base.Name = entry.Name
		}
		for _, found := range entry.Models {
			model, exists := base.Models[found.ID]
			if !exists {
				model = Model{
					Reference:   Reference{ProviderID: entry.ProviderID, ModelID: found.ID},
					WireID:      found.ID,
					Name:        found.ID,
					Status:      "active",
					Protocol:    provider.ProtocolOpenAIChat,
					Context:     defaultContext,
					OutputLimit: defaultOutputLimit,
					Source:      SourceDiscovery,
				}
			}
			model.Source = SourceDiscovery
			if found.Name != "" {
				model.Name = bounded(found.Name)
			}
			if found.Context > 0 {
				model.Context = found.Context
			}
			if found.OutputLimit > 0 {
				model.OutputLimit = found.OutputLimit
			}
			model.Tools = found.Tools
			model.Reasoning = found.Thinking
			model.Input = []string{"text"}
			if found.Vision {
				model.Input = []string{"text", "image"}
			}
			model.Output = []string{"text"}
			model.Protocol = provider.ProtocolOpenAIChat
			if !model.Cost.Known {
				model.Cost = Cost{Known: true}
			}
			if found.Thinking {
				model.Variants = mergeVariants(model.Variants, []Variant{{
					ID:       "thinking",
					Settings: Settings{ReasoningEffort: "medium"},
				}})
			}
			base.Models[found.ID] = model
		}
		providers[entry.ProviderID] = base
	}
}

// modelFor returns the named model. A model absent from the catalog but named
// under a known provider resolves to conservative fallback metadata, which is
// how a configured provider serves a model the catalog does not list.
func modelFor(entry Provider, modelID string) (Model, bool) {
	if model, ok := entry.Models[modelID]; ok {
		return model, true
	}
	if entry.ID == "" {
		return Model{}, false
	}
	model := Model{
		Reference:   Reference{ProviderID: entry.ID, ModelID: modelID},
		WireID:      modelID,
		Name:        modelID,
		Status:      "active",
		Protocol:    entry.Protocol,
		Tools:       true,
		Input:       []string{"text", "image"},
		Output:      []string{"text"},
		Context:     defaultContext,
		OutputLimit: defaultOutputLimit,
		Source:      entry.Source,
		Available:   entry.Available,
		Reason:      entry.Reason,
	}
	if model.Available && entry.Disabled {
		model.Available, model.Reason = false, ReasonDisabled
	}
	return model, true
}

// cloneProviders deep-copies the provider map so merging never mutates the
// active snapshot.
func cloneProviders(src map[string]Provider) map[string]Provider {
	out := make(map[string]Provider, len(src))
	for id, entry := range src {
		clone := entry
		clone.Env = append([]string(nil), entry.Env...)
		clone.Models = make(map[string]Model, len(entry.Models))
		for modelID, model := range entry.Models {
			modelCopy := model
			modelCopy.Input = append([]string(nil), model.Input...)
			modelCopy.Output = append([]string(nil), model.Output...)
			modelCopy.Variants = append([]Variant(nil), model.Variants...)
			for i := range modelCopy.Variants {
				modelCopy.Variants[i].Settings.Headers = cloneStringMap(model.Variants[i].Settings.Headers)
				modelCopy.Variants[i].Settings.Body = cloneMap(model.Variants[i].Settings.Body)
			}
			modelCopy.Headers = cloneStringMap(model.Headers)
			modelCopy.Body = cloneMap(model.Body)
			clone.Models[modelID] = modelCopy
		}
		out[id] = clone
	}
	return out
}

func canonicalProtocol(raw string) provider.Protocol {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "openai-chat", "openai", "chat":
		return provider.ProtocolOpenAIChat
	case "openai-responses", "responses":
		return provider.ProtocolOpenAIResponses
	case "anthropic-messages", "anthropic":
		return provider.ProtocolAnthropicMessages
	default:
		return ""
	}
}

func asMap(value any) (map[string]any, bool) {
	object, ok := value.(map[string]any)
	return object, ok
}

func stringList(value any) ([]string, bool) {
	list, ok := value.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		text, ok := asString(item)
		if !ok {
			return nil, false
		}
		out = append(out, text)
	}
	return out, true
}

func stringMapValue(value any) (map[string]string, bool) {
	object, ok := asMap(value)
	if !ok {
		return nil, false
	}
	out := make(map[string]string, len(object))
	for key, item := range object {
		text, ok := asString(item)
		if !ok {
			return nil, false
		}
		out[key] = text
	}
	return out, true
}
