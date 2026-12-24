package catalog

import (
	"regexp"
	"sort"
	"strings"
)

// The model editor's smart-match resolver. It reads the active catalog source
// on demand without retaining a snapshot tree: no credentials, availability,
// or configuration. The match layers
// are, in order, the same provider's exact model ID, an exact model ID under
// any provider, a normalized ID, a family or prefix match, and a small rule
// table that fills what the catalog does not describe. A miss falls back to
// the conservative defaults the catalog uses for unknown models.

// MatchKind names how a recommendation was found.
type MatchKind string

// Match kinds.
const (
	MatchProvider   MatchKind = "provider"
	MatchCatalog    MatchKind = "catalog"
	MatchNormalized MatchKind = "normalized"
	MatchFamily     MatchKind = "family"
	MatchRule       MatchKind = "rule"
	MatchNone       MatchKind = "none"
)

// Recommendation is the metadata the model editor starts from.
type Recommendation struct {
	Matched          bool
	Match            MatchKind
	SourceProviderID string
	SourceModelID    string
	Name             string
	Context          int64
	MaxOutput        int64
	Tools            bool
	Input            []string
	Reasoning        bool
	Variants         []Variant
}

// Recommend resolves the metadata for one model ID. protocol filters the
// reasoning levels to what the target wire protocol can express.
func (s *Service) Recommend(modelID, providerID, protocol string) Recommendation {
	modelID = strings.TrimSpace(modelID)
	recommendation := Recommendation{
		Match:     MatchNone,
		Context:   defaultContext,
		MaxOutput: defaultOutputLimit,
		Tools:     true,
		Input:     []string{"text", "image"},
	}
	if modelID == "" {
		return recommendation
	}
	snapshot := s.store.activeSnapshotForMatch()
	if snapshot != nil {
		if model, kind, ok := matchModel(snapshot, providerID, modelID); ok {
			recommendation.Matched = true
			recommendation.Match = kind
			recommendation.SourceProviderID = model.Reference.ProviderID
			recommendation.SourceModelID = model.Reference.ModelID
			recommendation.Name = model.Name
			recommendation.Context = model.Context
			recommendation.MaxOutput = model.OutputLimit
			recommendation.Tools = model.Tools
			recommendation.Input = append([]string(nil), model.Input...)
			recommendation.Reasoning = model.Reasoning || len(model.Variants) > 0
			recommendation.Variants = append([]Variant(nil), model.Variants...)
		}
	}
	if recommendation.Matched {
		fillRuleGaps(&recommendation, modelID)
	} else {
		applyRuleDefaults(&recommendation, modelID)
	}
	recommendation.Variants = filterVariants(recommendation.Variants, protocol)
	if len(recommendation.Variants) > 0 {
		recommendation.Reasoning = true
	}
	if len(recommendation.Input) == 0 {
		recommendation.Input = []string{"text"}
	}
	return recommendation
}

// matchModel tries the layers in order.
func matchModel(snapshot *Snapshot, providerID, modelID string) (Model, MatchKind, bool) {
	if providerID != "" {
		if provider, ok := snapshot.Providers[providerID]; ok {
			if model, ok := provider.Models[modelID]; ok {
				return model, MatchProvider, true
			}
		}
	}
	if model, ok := bestExact(snapshot, modelID); ok {
		return model, MatchCatalog, true
	}
	if model, ok := bestNormalized(snapshot, modelID); ok {
		return model, MatchNormalized, true
	}
	if model, ok := bestFamily(snapshot, modelID); ok {
		return model, MatchFamily, true
	}
	if model, ok := bestPrefix(snapshot, modelID); ok {
		return model, MatchFamily, true
	}
	return Model{}, MatchNone, false
}

// bestExact picks the highest-priority provider carrying the exact ID.
func bestExact(snapshot *Snapshot, modelID string) (Model, bool) {
	var candidates []Model
	for _, provider := range snapshot.Providers {
		if model, ok := provider.Models[modelID]; ok {
			candidates = append(candidates, model)
		}
	}
	return bestCandidate(candidates)
}

// bestNormalized compares normalized forms, including the last path segment.
func bestNormalized(snapshot *Snapshot, modelID string) (Model, bool) {
	targets := normalizedForms(modelID)
	var candidates []Model
	for _, provider := range snapshot.Providers {
		for _, model := range provider.Models {
			for _, target := range targets {
				for _, form := range normalizedForms(model.Reference.ModelID) {
					if target != "" && target == form {
						candidates = append(candidates, model)
					}
				}
			}
		}
	}
	return bestCandidate(candidates)
}

// bestFamily picks the longest family token the ID contains.
func bestFamily(snapshot *Snapshot, modelID string) (Model, bool) {
	target := normalizeModelID(modelID)
	best := ""
	var candidates []Model
	for _, provider := range snapshot.Providers {
		for _, model := range provider.Models {
			family := normalizeModelID(model.Family)
			if len(family) < 4 || !strings.Contains(target, family) {
				continue
			}
			switch {
			case len(family) > len(best):
				best = family
				candidates = []Model{model}
			case len(family) == len(best):
				candidates = append(candidates, model)
			}
		}
	}
	return bestCandidate(candidates)
}

// bestPrefix picks the longest common prefix that ends on a model-ID boundary.
func bestPrefix(snapshot *Snapshot, modelID string) (Model, bool) {
	target := normalizeModelID(modelID)
	best := 0
	var candidates []Model
	for _, provider := range snapshot.Providers {
		for _, model := range provider.Models {
			form := normalizeModelID(model.Reference.ModelID)
			prefix := commonPrefix(target, form)
			if prefix < 8 || !boundaryPrefix(target, form, prefix) {
				continue
			}
			switch {
			case prefix > best:
				best = prefix
				candidates = []Model{model}
			case prefix == best:
				candidates = append(candidates, model)
			}
		}
	}
	return bestCandidate(candidates)
}

// bestCandidate sorts candidates by provider priority, release date, and
// reference.
func bestCandidate(candidates []Model) (Model, bool) {
	if len(candidates) == 0 {
		return Model{}, false
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		left, right := candidates[i], candidates[j]
		lp, rp := providerRank(left.Reference.ProviderID), providerRank(right.Reference.ProviderID)
		if lp != rp {
			return lp < rp
		}
		if left.ReleaseDate != right.ReleaseDate {
			return left.ReleaseDate > right.ReleaseDate
		}
		return left.Reference.String() < right.Reference.String()
	})
	return candidates[0], true
}

// providerPriority is the tie-break order for cross-provider matches. Unknown
// providers sort after the named ones.
var providerPriority = []string{
	"openai", "anthropic", "google", "deepseek", "openrouter", "xai",
	"mistral", "groq", "togetherai", "fireworks", "cerebras", "cohere",
	"perplexity", "deepinfra", "zai", "zai-org",
}

func providerRank(id string) int {
	for i, name := range providerPriority {
		if id == name {
			return i
		}
	}
	return len(providerPriority)
}

// normalizedForms returns the whole ID and its last path segment, normalized.
func normalizedForms(id string) []string {
	id = strings.TrimSpace(id)
	forms := []string{normalizeModelID(id)}
	if index := strings.LastIndex(id, "/"); index >= 0 {
		forms = append(forms, normalizeModelID(id[index+1:]))
	}
	return forms
}

var (
	dateSuffix = regexp.MustCompile(`[-._]?(?:20\d{2}[-._]?\d{2}[-._]?\d{2}|\d{8})$`)
	versionTag = regexp.MustCompile(`[-._](?:latest|preview)$`)
)

// normalizeModelID lowercases, strips the models/ prefix, a date suffix, and
// the common latest/preview tags. It is used for matching only; the wire ID is
// never rewritten.
func normalizeModelID(id string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	id = strings.TrimPrefix(id, "models/")
	id = strings.ReplaceAll(id, "_", "-")
	id = dateSuffix.ReplaceAllString(id, "")
	id = versionTag.ReplaceAllString(id, "")
	id = strings.TrimSuffix(id, ":latest")
	return strings.TrimSpace(id)
}

// commonPrefix returns the byte length of the common prefix.
func commonPrefix(left, right string) int {
	limit := len(left)
	if len(right) < limit {
		limit = len(right)
	}
	i := 0
	for i < limit && left[i] == right[i] {
		i++
	}
	return i
}

// boundaryPrefix reports whether the common prefix ends at a token boundary
// in both IDs, so claude-sonnet-4 does not match claude-sonnet-45.
func boundaryPrefix(left, right string, prefix int) bool {
	boundary := func(value string) bool {
		if prefix == len(value) {
			return true
		}
		switch value[prefix] {
		case '-', '.', ':':
			return true
		}
		return false
	}
	return boundary(left) && boundary(right)
}

// filterVariants drops levels the target protocol cannot express. OpenAI
// protocols speak reasoningEffort; Anthropic also speaks thinking and budget
// tokens.
func filterVariants(variants []Variant, protocol string) []Variant {
	if protocol == "" {
		return variants
	}
	out := make([]Variant, 0, len(variants))
	for _, variant := range variants {
		if protocol == "anthropic-messages" {
			out = append(out, variant)
			continue
		}
		if variant.Settings.ReasoningEffort != "" {
			out = append(out, variant)
		}
	}
	return out
}
