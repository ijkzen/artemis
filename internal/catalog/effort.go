package catalog

import "strings"

// effortRanks orders canonical reasoning effort labels from least to most
// thinking. Variant slices themselves cannot be trusted to be ordered (config
// map keys are sorted alphabetically), so maximum thinking must be chosen by
// strength, never by last slice element.
var effortRanks = map[string]int{
	"off":     0,
	"none":    0,
	"minimal": 1,
	"low":     2,
	"medium":  3,
	"high":    4,
	"xhigh":   5,
	"max":     6,
	"ultra":   7,
}

// variantThinkingScore maps a variant's thinking parameters onto a comparable
// tier and budget. Effort-labelled variants use their effort tier; non-effort
// thinking variants (toggle adaptive or token budgets) share one tier broken
// by their token budget, and thinking-off sits at the bottom.
func variantThinkingScore(v Variant) (tier int, budget int64) {
	if effort := strings.ToLower(strings.TrimSpace(v.Settings.ReasoningEffort)); effort != "" {
		rank, ok := effortRanks[effort]
		if !ok {
			return 15, v.Settings.ThinkingBudgetTokens
		}
		return 10 + rank*10, v.Settings.ThinkingBudgetTokens
	}
	if v.Settings.Thinking == ThinkingOff {
		return 0, 0
	}
	return 40, v.Settings.ThinkingBudgetTokens
}

// highestThinkingVariant returns the variant offering the greatest reasoning
// effort/thinking budget, or false when the model offers no variants. Ties on
// tier and budget keep the first listed variant for determinism.
func highestThinkingVariant(variants []Variant) (Variant, bool) {
	if len(variants) == 0 {
		return Variant{}, false
	}
	best := 0
	for i := 1; i < len(variants); i++ {
		ti, bi := variantThinkingScore(variants[i])
		tb, bb := variantThinkingScore(variants[best])
		if ti > tb || (ti == tb && bi > bb) {
			best = i
		}
	}
	return variants[best], true
}
