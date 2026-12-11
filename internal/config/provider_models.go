package config

import (
	"fmt"
	"regexp"
	"strings"
)

// The provider model editor's manager seam. One model overlay lives under
// providers.<provider>.models.<modelID> in the highest-precedence global
// document. The editor owns the context and output limits, tool support, input
// modalities, reasoning support, and the reasoning-level variants; the
// entry's hand-written advanced keys (name, cost, headers, body, family,
// status, protocol, wire ID) are preserved. The variant list the editor writes
// is a complete replacement, so a catalog model's levels can be removed or
// reordered; hand-written entries without variantsMode keep the historical
// merge-by-ID behavior.

// variantIDPattern is the accepted reasoning-level ID shape. It matches the
// reference grammar's variant segment: no `#`, no spaces, and a bounded
// length.
var variantIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ModelVariantFields is one reasoning level the editor writes. The UI edits
// the ID; the matched settings ride along so an Anthropic thinking budget
// survives a save.
type ModelVariantFields struct {
	ID                   string
	ReasoningEffort      string
	Thinking             string
	ThinkingBudgetTokens int64
}

// ModelFields are the model editor's fields.
type ModelFields struct {
	Context   int64
	MaxOutput int64
	Tools     bool
	Input     []string
	Reasoning bool
	Variants  []ModelVariantFields
}

// PutProviderModel writes one model overlay and re-resolves. When the provider
// has no configuration entry, seed supplies the catalog defaults the entry is
// created with; the daemon passes them for a catalog provider and nil for a
// custom one. A project-declared provider is refused.
func (m *Manager) PutProviderModel(providerID, modelID string, fields ModelFields, baseRevision string, seed *ProviderFields) (*Resolved, error) {
	if !providerIDPattern.MatchString(providerID) {
		return nil, &InvalidPatchError{Message: "a provider ID must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$"}
	}
	modelID = strings.TrimSpace(modelID)
	if err := validateModelID(modelID); err != nil {
		return nil, err
	}
	fields, err := normalizeModelFields(fields)
	if err != nil {
		return nil, err
	}
	return m.editGlobal(baseRevision, func(resolved *Resolved, data []byte) ([]byte, error) {
		if provider, ok := resolved.Settings.Providers[providerID]; ok {
			if provider.Project {
				return nil, &ProviderManagedError{Source: "project"}
			}
		} else {
			for _, root := range m.WatchedRoots() {
				if existing, ok := m.Resolve(root).Settings.Providers[providerID]; ok && existing.Project {
					return nil, &ProviderManagedError{Source: "project"}
				}
			}
			if seed == nil {
				return nil, &ProviderNotFoundError{Provider: providerID}
			}
			if err := validateProviderFields(*seed); err != nil {
				return nil, err
			}
			created, err := EditJSONCMember(data, []string{"providers", providerID},
				editorEntry(*seed, authEntry(seed.Auth)))
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrInvalidGlobal, err)
			}
			data = created
		}

		existing, ok := modelEntryIn(data, providerID, modelID)
		if !ok || !isObjectValue(existing) {
			// A new entry, or a string alias the editor replaces with an
			// object; a string keeps its wire ID.
			entry := modelEntry(fields)
			if wireID, ok := existing.(string); ok && wireID != "" {
				entry["modelID"] = wireID
			}
			updated, err := EditJSONCMember(data, []string{"providers", providerID, "models", modelID}, entry)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrInvalidGlobal, err)
			}
			return updated, nil
		}

		// The entry exists as an object: write only the fields the editor
		// owns, so its advanced keys keep their bytes and comments.
		for _, field := range []struct {
			path  []string
			value any
		}{
			{[]string{"providers", providerID, "models", modelID, "limit", "context"}, fields.Context},
			{[]string{"providers", providerID, "models", modelID, "limit", "output"}, fields.MaxOutput},
			{[]string{"providers", providerID, "models", modelID, "tools"}, fields.Tools},
			{[]string{"providers", providerID, "models", modelID, "input"}, stringList(fields.Input)},
			{[]string{"providers", providerID, "models", modelID, "reasoning"}, fields.Reasoning},
			{[]string{"providers", providerID, "models", modelID, "variants"}, variantList(fields.Variants)},
			{[]string{"providers", providerID, "models", modelID, "variantsMode"}, "replace"},
		} {
			edited, err := EditJSONCMember(data, field.path, field.value)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrInvalidGlobal, err)
			}
			data = edited
		}
		return data, nil
	})
}

// DeleteProviderModel removes one model overlay and re-resolves. A catalog
// model with no overlay is a no-op. A model the default, an agent, or a
// command still selects is refused.
func (m *Manager) DeleteProviderModel(providerID, modelID, baseRevision string) (*Resolved, error) {
	if !providerIDPattern.MatchString(providerID) {
		return nil, &InvalidPatchError{Message: "a provider ID must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$"}
	}
	modelID = strings.TrimSpace(modelID)
	if err := validateModelID(modelID); err != nil {
		return nil, err
	}
	return m.editGlobal(baseRevision, func(resolved *Resolved, data []byte) ([]byte, error) {
		if provider, ok := resolved.Settings.Providers[providerID]; ok && provider.Project {
			return nil, &ProviderManagedError{Source: "project"}
		}
		for _, root := range m.WatchedRoots() {
			if existing, ok := m.Resolve(root).Settings.Providers[providerID]; ok && existing.Project {
				return nil, &ProviderManagedError{Source: "project"}
			}
		}
		if modelCarriesDefault(resolved, providerID, modelID) {
			return nil, &ModelDefaultError{Reference: providerID + "/" + modelID}
		}
		if _, ok := modelEntryIn(data, providerID, modelID); !ok {
			return nil, nil
		}
		cleaned, err := RemoveJSONCMember(data, []string{"providers", providerID, "models", modelID})
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidGlobal, err)
		}
		return cleaned, nil
	})
}

// modelEntry is the object a create writes, with every editor field.
func modelEntry(fields ModelFields) map[string]any {
	return map[string]any{
		"limit": map[string]any{
			"context": fields.Context,
			"output":  fields.MaxOutput,
		},
		"tools":        fields.Tools,
		"input":        stringList(fields.Input),
		"reasoning":    fields.Reasoning,
		"variants":     variantList(fields.Variants),
		"variantsMode": "replace",
	}
}

// modelEntryIn reads the raw model entry the document carries.
func modelEntryIn(data []byte, providerID, modelID string) (any, bool) {
	if len(data) == 0 {
		return nil, false
	}
	tree, err := parseDocument(data)
	if err != nil {
		return nil, false
	}
	providers, ok := asMap(tree["providers"])
	if !ok {
		return nil, false
	}
	providerEntry, ok := asMap(providers[providerID])
	if !ok {
		return nil, false
	}
	models, ok := asMap(providerEntry["models"])
	if !ok {
		return nil, false
	}
	entry, ok := models[modelID]
	return entry, ok
}

// isObjectValue reports whether a decoded JSON value is an object.
func isObjectValue(value any) bool {
	_, ok := asMap(value)
	return ok
}

// modelCarriesDefault reports whether any selection reference names the
// provider/model pair. The variant is ignored: removing the model removes
// every level.
func modelCarriesDefault(resolved *Resolved, providerID, modelID string) bool {
	matches := func(reference string) bool {
		p, m, _, ok := splitModelReference(reference)
		return ok && p == providerID && m == modelID
	}
	if matches(resolved.Settings.Model) {
		return true
	}
	for _, agent := range resolved.Settings.Agents {
		if matches(agent.Model) {
			return true
		}
	}
	for _, command := range resolved.Settings.Commands {
		if matches(command.Model) {
			return true
		}
	}
	return false
}

// validateModelID checks the shape the reference grammar accepts: a bounded,
// non-empty ID with no `#` separator and no control characters.
func validateModelID(id string) error {
	if id == "" {
		return &InvalidPatchError{Message: "a model needs an ID"}
	}
	if len(id) > 256 {
		return &InvalidPatchError{Message: "a model ID must be at most 256 bytes"}
	}
	if strings.Contains(id, "#") {
		return &InvalidPatchError{Message: "a model ID must not contain #"}
	}
	for _, r := range id {
		if r < 0x20 || r == 0x7f {
			return &InvalidPatchError{Message: "a model ID must not contain control characters"}
		}
	}
	return nil
}

// normalizeModelFields validates the editor's values and normalizes the
// derived shapes.
func normalizeModelFields(fields ModelFields) (ModelFields, error) {
	if fields.Context <= 0 {
		return ModelFields{}, &InvalidPatchError{Message: "the context window must be a positive integer"}
	}
	if fields.MaxOutput <= 0 {
		return ModelFields{}, &InvalidPatchError{Message: "the max output must be a positive integer"}
	}
	if fields.MaxOutput > fields.Context {
		return ModelFields{}, &InvalidPatchError{Message: "the max output must not exceed the context window"}
	}
	fields.Input = normalizeInput(fields.Input)
	if len(fields.Variants) > 16 {
		return ModelFields{}, &InvalidPatchError{Message: "a model may carry at most 16 reasoning levels"}
	}
	seen := map[string]bool{}
	for i := range fields.Variants {
		variant := &fields.Variants[i]
		variant.ID = strings.TrimSpace(variant.ID)
		if !variantIDPattern.MatchString(variant.ID) || variant.ID == "default" {
			return ModelFields{}, &InvalidPatchError{Message: "a reasoning level needs a non-default ID of letters, digits, dots, dashes, or underscores"}
		}
		if seen[variant.ID] {
			return ModelFields{}, &InvalidPatchError{Message: "reasoning level IDs must be unique"}
		}
		seen[variant.ID] = true
		switch variant.Thinking {
		case "", "off", "adaptive":
		default:
			return ModelFields{}, &InvalidPatchError{Message: "thinking must be off or adaptive"}
		}
		if variant.ThinkingBudgetTokens < 0 {
			return ModelFields{}, &InvalidPatchError{Message: "a thinking budget must be a positive integer"}
		}
		if variant.ReasoningEffort == "" && variant.Thinking == "" && variant.ThinkingBudgetTokens == 0 {
			variant.ReasoningEffort = variant.ID
		}
	}
	return fields, nil
}

// normalizeInput keeps text first and removes duplicates.
func normalizeInput(input []string) []string {
	out := []string{"text"}
	seen := map[string]bool{"text": true}
	for _, modality := range input {
		modality = strings.TrimSpace(modality)
		if modality == "" || seen[modality] {
			continue
		}
		seen[modality] = true
		out = append(out, modality)
	}
	return out
}

// stringList renders a string slice as the JSON value the editor writes.
func stringList(values []string) []any {
	out := make([]any, len(values))
	for i, value := range values {
		out[i] = value
	}
	return out
}

// variantList renders the reasoning levels as the editor's array shape.
func variantList(variants []ModelVariantFields) []any {
	out := make([]any, 0, len(variants))
	for _, variant := range variants {
		settings := map[string]any{}
		if variant.ReasoningEffort != "" {
			settings["reasoningEffort"] = variant.ReasoningEffort
		}
		if variant.Thinking != "" {
			settings["thinking"] = variant.Thinking
		}
		if variant.ThinkingBudgetTokens > 0 {
			settings["thinkingBudgetTokens"] = variant.ThinkingBudgetTokens
		}
		out = append(out, map[string]any{"id": variant.ID, "settings": settings})
	}
	return out
}
