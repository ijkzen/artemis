package catalog

import (
	"context"

	"github.com/ijkzen/artemis/internal/provider"
)

// Usage source values.
const (
	// UsageSourceProvider reports counts the provider actually sent.
	UsageSourceProvider = "provider"
	// UsageSourceUnavailable reports that the provider sent no usage. Counts
	// stay zero; they are never estimated from text.
	UsageSourceUnavailable = "unavailable"
)

// Usage is the normalized token accounting for one request. CostUSD is an
// advisory decimal string, nil when the price is unknown; it is never a
// billing figure.
type Usage struct {
	InputTokens          int64
	OutputTokens         int64
	ReasoningTokens      int64
	CacheReadTokens      int64
	CacheWriteTokens     int64
	TotalTokens          int64
	NonCachedInputTokens int64
	CostUSD              *string
	Source               string
	ProviderID           string
	ModelID              string
	Variant              string
}

// NormalizeUsage turns one provider usage report into the protocol shape.
// A nil usage marks the request unavailable with zero counts. A catalog price
// is advisory and takes precedence over a provider-reported cost; when the
// catalog has no price, the provider's advisory cost is kept, never invented.
func (s *Service) NormalizeUsage(ctx context.Context, workspaceID string, ref Reference, usage *provider.Usage) Usage {
	normalized := Usage{
		ProviderID: ref.ProviderID,
		ModelID:    ref.ModelID,
		Variant:    ref.Variant,
		Source:     UsageSourceUnavailable,
	}
	model, variant, err := s.Lookup(ctx, workspaceID, ref)
	if err != nil {
		// Usage must never fail a completed step. The ref may name a model the
		// current catalog no longer lists; counts and provenance still stand.
		model = Model{}
	} else if variant.ID != "" && variant.ID != DefaultVariant {
		normalized.Variant = variant.ID
	}
	if usage == nil {
		// A local runtime that reports no usage is known to be free; a remote
		// model's missing usage leaves the cost unknown rather than zero.
		if model.Source == SourceDiscovery {
			zero := FormatCost(0)
			normalized.CostUSD = &zero
		}
		return normalized
	}
	normalized.Source = UsageSourceProvider
	normalized.InputTokens = usage.InputTokens
	normalized.OutputTokens = usage.OutputTokens
	normalized.ReasoningTokens = usage.ReasoningTokens
	normalized.CacheReadTokens = usage.CacheReadTokens
	normalized.CacheWriteTokens = usage.CacheWriteTokens
	normalized.TotalTokens = usage.TotalTokens
	if normalized.TotalTokens == 0 {
		normalized.TotalTokens = usage.InputTokens + usage.OutputTokens
	}
	normalized.NonCachedInputTokens = usage.NonCachedInputTokens
	if normalized.NonCachedInputTokens == 0 && usage.InputTokens > 0 {
		normalized.NonCachedInputTokens = usage.InputTokens - usage.CacheReadTokens
		if normalized.NonCachedInputTokens < 0 {
			normalized.NonCachedInputTokens = 0
		}
	}
	if price := model.Cost.Price(usage.InputTokens, usage.OutputTokens, usage.CacheReadTokens, usage.CacheWriteTokens); price != nil {
		formatted := FormatCost(*price)
		normalized.CostUSD = &formatted
	} else if usage.CostUSD != nil {
		formatted := FormatCost(*usage.CostUSD)
		normalized.CostUSD = &formatted
	}
	return normalized
}

// FitOutputBudget fits the output allowance to the remaining context window.
// It returns zero when the model has no limit metadata, letting the adapter
// use its protocol default. The result is at least 1024 and at most 262,144.
func FitOutputBudget(model Model, estimatedInput int64) int64 {
	limit := model.OutputLimit
	if limit <= 0 || limit > 262_144 {
		limit = 32_000
	}
	context := model.Context
	if context <= 0 {
		return limit
	}
	remaining := context - estimatedInput - 1_024
	if remaining < 1_024 {
		remaining = 1_024
	}
	if limit > remaining {
		limit = remaining
	}
	if limit < 1_024 {
		limit = 1_024
	}
	if limit > 262_144 {
		limit = 262_144
	}
	return limit
}
