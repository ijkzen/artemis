package hook

import (
	"encoding/json"
	"fmt"
)

// ModelRef is OpenCode's Model.Ref.
type ModelRef struct {
	ID         string `json:"id"`
	ProviderID string `json:"providerID"`
	Variant    string `json:"variant,omitempty"`
}

// ProviderCompaction is OpenCode's Provider.Compaction:
// { type: "summary" } | { type: "native" }.
type ProviderCompaction struct {
	Type string `json:"type"`
}

// ModelSettings is OpenCode's Model.Settings: a struct with an optional
// compaction field and arbitrary extra provider options (StructWithRest).
type ModelSettings struct {
	Compaction *ProviderCompaction
	Extra      map[string]any
}

// MarshalJSON flattens compaction and Extra into one object.
func (s ModelSettings) MarshalJSON() ([]byte, error) {
	fields := make(map[string]any, len(s.Extra)+1)
	for key, value := range s.Extra {
		if key == "compaction" {
			continue
		}
		fields[key] = value
	}
	if s.Compaction != nil {
		fields["compaction"] = s.Compaction
	}
	return json.Marshal(fields)
}

// UnmarshalJSON splits compaction from arbitrary provider settings.
func (s *ModelSettings) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	s.Compaction = nil
	s.Extra = nil
	for key, raw := range fields {
		if key == "compaction" {
			var value ProviderCompaction
			if err := json.Unmarshal(raw, &value); err != nil {
				return fmt.Errorf("hook: decode model settings compaction: %w", err)
			}
			s.Compaction = &value
			continue
		}
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			return fmt.Errorf("hook: decode model setting %s: %w", key, err)
		}
		if s.Extra == nil {
			s.Extra = map[string]any{}
		}
		s.Extra[key] = value
	}
	return nil
}

// ModelCompatibility is OpenCode's Model.Compatibility.
type ModelCompatibility struct {
	ReasoningField            string `json:"reasoningField,omitempty"`
	RequireReasoning          *bool  `json:"requireReasoning,omitempty"`
	MaxTokensField            string `json:"maxTokensField,omitempty"` // "max_completion_tokens" | "max_tokens"
	RequireFinishReason       *bool  `json:"requireFinishReason,omitempty"`
	RequireAssistantAfterTool *bool  `json:"requireAssistantAfterTool,omitempty"`
	SupportsPromptCacheKey    *bool  `json:"supportsPromptCacheKey,omitempty"`
}

// ModelCapabilities is OpenCode's Model.Capabilities.
type ModelCapabilities struct {
	Tools  bool     `json:"tools"`
	Input  []string `json:"input"`
	Output []string `json:"output"`
}

// ModelVariant is OpenCode's Model.Variant.
type ModelVariant struct {
	ID       string            `json:"id"`
	Settings *ModelSettings    `json:"settings,omitempty"`
	Headers  map[string]string `json:"headers,omitempty"`
	Body     map[string]any    `json:"body,omitempty"`
}

// ModelCostTier is the context-length tier of a Model.Cost entry.
type ModelCostTier struct {
	Type string `json:"type"` // "context"
	Size int64  `json:"size"`
}

// ModelCostCache is the cache price pair of a Model.Cost entry.
type ModelCostCache struct {
	Read  float64 `json:"read"`
	Write float64 `json:"write"`
}

// ModelCost is OpenCode's Model.Cost. Prices are USD per million tokens.
type ModelCost struct {
	Tier   *ModelCostTier `json:"tier,omitempty"`
	Input  float64        `json:"input"`
	Output float64        `json:"output"`
	Cache  ModelCostCache `json:"cache"`
}

// ModelTime is the Model.Info time block.
type ModelTime struct {
	Released float64 `json:"released"`
}

// ModelLimit is OpenCode's Model.Info limit block.
type ModelLimit struct {
	Context int64  `json:"context"`
	Input   *int64 `json:"input,omitempty"`
	Output  int64  `json:"output"`
}

// ModelInfo is OpenCode's Model.Info.
type ModelInfo struct {
	ID            string              `json:"id"`
	ModelID       string              `json:"modelID"`
	ProviderID    string              `json:"providerID"`
	Canonical     string              `json:"canonical,omitempty"`
	Family        string              `json:"family,omitempty"`
	Name          string              `json:"name"`
	Compatibility *ModelCompatibility `json:"compatibility,omitempty"`
	Package       string              `json:"package,omitempty"`
	Settings      *ModelSettings      `json:"settings,omitempty"`
	Headers       map[string]string   `json:"headers,omitempty"`
	Body          map[string]any      `json:"body,omitempty"`
	Capabilities  ModelCapabilities   `json:"capabilities"`
	Variants      []ModelVariant      `json:"variants"`
	Time          ModelTime           `json:"time"`
	Cost          []ModelCost         `json:"cost"`
	Status        string              `json:"status"` // "alpha" | "beta" | "deprecated" | "active"
	Enabled       bool                `json:"enabled"`
	Limit         ModelLimit          `json:"limit"`
}

// AISDKSDK is the aisdk.sdk hook event.
type AISDKSDK struct {
	Model   ModelInfo      `json:"model"`
	Package string         `json:"package"`
	Options map[string]any `json:"options"`
	SDK     any            `json:"sdk,omitempty"`
}

// AISDKLanguage is the aisdk.language hook event.
type AISDKLanguage struct {
	Model    ModelInfo      `json:"model"`
	SDK      any            `json:"sdk"`
	Options  map[string]any `json:"options"`
	Language any            `json:"language,omitempty"`
}
