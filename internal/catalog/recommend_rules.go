package catalog

import "regexp"

// The gap-filling rule table. The catalog is the primary source; these rules
// only describe families whose metadata the snapshot may not carry, such as a
// custom gateway exposing a model under a local ID. A rule never overrides a
// catalog match's context, output, or modalities: fillRuleGaps only supplies
// reasoning levels and the reasoning flag when the match has none. When nothing
// matches at all, applyRuleDefaults is the conservative baseline.

// recommendationRule is one ordered pattern and the fields it contributes.
type recommendationRule struct {
	pattern   *regexp.Regexp
	context   int64
	maxOutput int64
	tools     *bool
	input     []string
	reasoning *bool
	variants  []Variant
}

// effortVariants renders reasoning levels that map to reasoningEffort.
func effortVariants(levels ...string) []Variant {
	out := make([]Variant, 0, len(levels))
	for _, level := range levels {
		out = append(out, Variant{ID: level, Settings: Settings{ReasoningEffort: level}})
	}
	return out
}

var (
	trueValue = true

	// recommendRules is ordered generic to specific; a later match overlays
	// the earlier one. Every rule is a gap filler, never a catalog override.
	recommendRules = []recommendationRule{
		{
			pattern:   regexp.MustCompile(`(?i)^(?:.*/)?glm-(?:4\.[5-9]|5)(?:[.-].*)?$`),
			reasoning: &trueValue,
			variants:  effortVariants("low", "high", "max"),
		},
		{
			pattern:   regexp.MustCompile(`(?i)^(?:.*/)?gpt-5(?:[.-].*)?$`),
			reasoning: &trueValue,
			input:     []string{"text", "image"},
			variants:  effortVariants("none", "low", "medium", "high", "xhigh"),
		},
		{
			pattern:   regexp.MustCompile(`(?i)^(?:.*/)?claude-(?:opus|sonnet|haiku)-[45](?:[.-].*)?$`),
			reasoning: &trueValue,
			input:     []string{"text", "image"},
			variants:  effortVariants("low", "medium", "high", "xhigh", "max"),
		},
		{
			pattern:   regexp.MustCompile(`(?i)^(?:.*/)?deepseek-(?:r1|reasoner)(?:[.-].*)?$`),
			reasoning: &trueValue,
		},
		{
			pattern:   regexp.MustCompile(`(?i)^(?:.*/)?gemini-[234](?:[.-].*)?$`),
			reasoning: &trueValue,
			input:     []string{"text", "image"},
			variants:  effortVariants("low", "medium", "high"),
		},
		{
			pattern:   regexp.MustCompile(`(?i)^(?:.*/)?qwen3(?:[.-].*)?$`),
			reasoning: &trueValue,
			variants:  effortVariants("minimal", "low", "medium", "high"),
		},
	}
)

// applyRuleDefaults overlays every matching rule on the conservative fallback.
func applyRuleDefaults(recommendation *Recommendation, modelID string) {
	for _, rule := range recommendRules {
		if !rule.pattern.MatchString(modelID) {
			continue
		}
		if rule.context > 0 {
			recommendation.Context = rule.context
		}
		if rule.maxOutput > 0 {
			recommendation.MaxOutput = rule.maxOutput
		}
		if rule.tools != nil {
			recommendation.Tools = *rule.tools
		}
		if len(rule.input) > 0 {
			recommendation.Input = append([]string(nil), rule.input...)
		}
		if rule.reasoning != nil {
			recommendation.Reasoning = *rule.reasoning
		}
		if len(rule.variants) > 0 {
			recommendation.Variants = append([]Variant(nil), rule.variants...)
		}
		recommendation.Matched = true
		recommendation.Match = MatchRule
	}
}

// fillRuleGaps supplies reasoning metadata a catalog match did not carry.
func fillRuleGaps(recommendation *Recommendation, modelID string) {
	for _, rule := range recommendRules {
		if !rule.pattern.MatchString(modelID) {
			continue
		}
		if !recommendation.Reasoning && rule.reasoning != nil {
			recommendation.Reasoning = *rule.reasoning
		}
		if len(recommendation.Variants) == 0 && len(rule.variants) > 0 {
			recommendation.Variants = append([]Variant(nil), rule.variants...)
		}
	}
}
