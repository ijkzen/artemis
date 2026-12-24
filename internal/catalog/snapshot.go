package catalog

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"unicode"

	"github.com/ijkzen/artemis/internal/provider"
)

// DefaultURL is the models.dev catalog endpoint.
const DefaultURL = "https://models.dev/api.json"

// Snapshot is one parsed catalog snapshot.
type Snapshot struct {
	Providers map[string]Provider
}

// embeddedSnapshot is the gzipped models.dev snapshot pinned at build time. It
// is the offline floor: startup never depends on the network or the cache.
//
//go:embed models.dev.json.gz
var embeddedSnapshot []byte

var (
	embeddedOnce     sync.Once
	embeddedParsed   *Snapshot
	embeddedParseErr error
)

// Embedded returns the parsed bundled snapshot for callers that explicitly
// want a full in-memory snapshot (the parse runs once per process and the
// result is immutable). Service never calls it: Service reads providers on
// demand from indexed byte ranges so no catalog tree stays resident.
func Embedded() (*Snapshot, error) {
	embeddedOnce.Do(func() {
		embeddedParsed, embeddedParseErr = parseEmbedded()
	})
	return embeddedParsed, embeddedParseErr
}

func parseEmbedded() (*Snapshot, error) {
	reader, err := gzip.NewReader(bytes.NewReader(embeddedSnapshot))
	if err != nil {
		return nil, fmt.Errorf("catalog: embedded snapshot is unreadable: %w", err)
	}
	defer func() { _ = reader.Close() }()
	raw, err := io.ReadAll(io.LimitReader(reader, maxCatalogBytes))
	if err != nil {
		return nil, fmt.Errorf("catalog: embedded snapshot is unreadable: %w", err)
	}
	return parseSnapshot(raw)
}

// Catalog bounds. A snapshot above maxCatalogBytes is refused; counts and
// string lengths keep untrusted data from exhausting memory.
const (
	maxCatalogBytes      = 64 << 20
	maxCatalogProviders  = 4096
	maxModelsPerProvider = 50_000
	maxCatalogNameBytes  = 1024
	maxCatalogHeaders    = 16
)

// Fallbacks for a model the catalog does not describe. They are deliberately
// conservative: a large context, modest output, tools on, and no price.
const (
	defaultContext     int64 = 200_000
	defaultOutputLimit int64 = 32_000
)

type rawProvider struct {
	ID     string              `json:"id"`
	Env    []string            `json:"env"`
	NPM    string              `json:"npm"`
	Name   string              `json:"name"`
	API    string              `json:"api"`
	Models map[string]rawModel `json:"models"`
}

type rawModel struct {
	ID               string               `json:"id"`
	Name             string               `json:"name"`
	Family           string               `json:"family"`
	Status           string               `json:"status"`
	ReleaseDate      string               `json:"release_date"`
	ToolCall         *bool                `json:"tool_call"`
	Attachment       *bool                `json:"attachment"`
	Reasoning        *bool                `json:"reasoning"`
	ReasoningOptions []rawReasoningOption `json:"reasoning_options"`
	Modalities       struct {
		Input  []string `json:"input"`
		Output []string `json:"output"`
	} `json:"modalities"`
	Limit struct {
		Context int64 `json:"context"`
		Input   int64 `json:"input"`
		Output  int64 `json:"output"`
	} `json:"limit"`
	Cost         *rawCost        `json:"cost"`
	Experimental rawExperimental `json:"experimental"`
}

type rawReasoningOption struct {
	Type   string   `json:"type"`
	Values []string `json:"values"`
	Min    int64    `json:"min"`
	Max    int64    `json:"max"`
}

type rawCost struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cache_read"`
	CacheWrite float64 `json:"cache_write"`
	Tiers      []struct {
		Input      float64 `json:"input"`
		Output     float64 `json:"output"`
		CacheRead  float64 `json:"cache_read"`
		CacheWrite float64 `json:"cache_write"`
		Tier       struct {
			Type string `json:"type"`
			Size int64  `json:"size"`
		} `json:"tier"`
	} `json:"tiers"`
	ContextOver200k *rawCost `json:"context_over_200k"`
}

type rawExperimental struct {
	Modes map[string]rawMode `json:"modes"`
}

type rawMode struct {
	Cost     *rawCost       `json:"cost"`
	Provider map[string]any `json:"provider"`
}

// parseSnapshot validates and normalizes one models.dev payload. Malformed
// entries are dropped, never executed or interpolated; a payload with no
// usable provider is an error so a bad cache cannot empty the catalog.
func parseSnapshot(raw []byte) (*Snapshot, error) {
	if len(raw) == 0 || len(raw) > maxCatalogBytes {
		return nil, &Error{Code: "catalog_invalid", Message: "catalog payload has an invalid size"}
	}
	var providers map[string]rawProvider
	if err := json.Unmarshal(raw, &providers); err != nil {
		return nil, &Error{Code: "catalog_invalid", Message: "catalog payload is not valid JSON"}
	}
	if len(providers) > maxCatalogProviders {
		return nil, &Error{Code: "catalog_invalid", Message: "catalog carries too many providers"}
	}
	snapshot := &Snapshot{Providers: make(map[string]Provider, len(providers))}
	for _, rawID := range sortedKeys(providers) {
		entry, ok := normalizeProvider(rawID, providers[rawID])
		if !ok {
			continue
		}
		snapshot.Providers[entry.ID] = entry
	}
	if len(snapshot.Providers) == 0 {
		return nil, &Error{Code: "catalog_invalid", Message: "catalog carries no usable provider"}
	}
	return snapshot, nil
}

// normalizeProvider validates and normalizes one raw provider entry. It is the
// single per-provider implementation shared by full snapshot parsing and
// on-demand streaming reads, so both produce identical Provider values.
func normalizeProvider(rawID string, rawProvider rawProvider) (Provider, bool) {
	id := sanitizeText(rawID)
	if id == "" || len(id) > maxCatalogNameBytes || rawProvider.Name == "" && len(rawProvider.Models) == 0 {
		return Provider{}, false
	}
	entry := Provider{
		ID:     id,
		Name:   bounded(rawProvider.Name),
		Env:    boundedStrings(rawProvider.Env, 64),
		Source: SourceCatalog,
		Models: make(map[string]Model, len(rawProvider.Models)),
	}
	if entry.Name == "" {
		entry.Name = id
	}
	entry.Protocol = protocolForNPM(rawProvider.NPM)
	entry.BaseURL = rawProvider.API
	if entry.BaseURL == "" {
		entry.BaseURL = builtinBaseURL(id)
	}
	models := rawProvider.Models
	if len(models) > maxModelsPerProvider {
		return Provider{}, false
	}
	for modelID, rawModel := range models {
		modelID = sanitizeText(modelID)
		if modelID == "" || len(modelID) > maxCatalogNameBytes {
			continue
		}
		model := normalizeModel(id, modelID, rawModel)
		entry.Models[modelID] = model
		for modeID, mode := range rawModel.Experimental.Modes {
			modeID = sanitizeText(modeID)
			modeModelID := modelID + "-" + modeID
			if modeID == "" || len(modeModelID) > maxCatalogNameBytes {
				continue
			}
			modeModel := model
			modeModel.Reference = Reference{ProviderID: id, ModelID: modeModelID}
			modeModel.WireID = modeModelID
			modeModel.Name = bounded(model.Name + " (" + modeID + ")")
			// Variants are immutable once built: mergeVariants copies before
			// merging config, so mode models share the header instead of
			// allocating a duplicate backing array per mode.
			modeModel.Variants = model.Variants
			if mode.Cost != nil {
				modeModel.Cost = normalizeCost(mode.Cost)
			}
			if providerSettings, ok := mode.Provider["body"].(map[string]any); ok {
				modeModel.Body = cloneMap(model.Body)
				for key, value := range providerSettings {
					if modeModel.Body == nil {
						modeModel.Body = map[string]any{}
					}
					modeModel.Body[key] = value
				}
			}
			if headers, ok := mode.Provider["headers"].(map[string]any); ok {
				modeModel.Headers = modeHeaders(model.Headers, headers)
			}
			entry.Models[modeModelID] = modeModel
		}
	}
	if len(entry.Models) == 0 {
		return Provider{}, false
	}
	return entry, true
}

func normalizeModel(providerID, modelID string, raw rawModel) Model {
	model := Model{
		Reference:   Reference{ProviderID: providerID, ModelID: modelID},
		WireID:      modelID,
		Name:        bounded(raw.Name),
		Family:      bounded(raw.Family),
		Status:      bounded(raw.Status),
		ReleaseDate: bounded(raw.ReleaseDate),
		Protocol:    "",
		Tools:       true,
		Input:       []string{"text", "image"},
		Output:      []string{"text"},
		Context:     defaultContext,
		OutputLimit: defaultOutputLimit,
		Source:      SourceCatalog,
	}
	if model.Name == "" {
		model.Name = modelID
	}
	if model.Status == "" {
		model.Status = "active"
	}
	if raw.ToolCall != nil {
		model.Tools = *raw.ToolCall
	}
	if raw.Reasoning != nil {
		model.Reasoning = *raw.Reasoning
	}
	if len(raw.Modalities.Input) > 0 {
		model.Input = boundedStrings(raw.Modalities.Input, 16)
	}
	if len(raw.Modalities.Output) > 0 {
		model.Output = boundedStrings(raw.Modalities.Output, 16)
	}
	if raw.Limit.Context > 0 {
		model.Context = raw.Limit.Context
	}
	if raw.Limit.Input > 0 {
		model.InputLimit = raw.Limit.Input
	}
	if raw.Limit.Output > 0 {
		model.OutputLimit = raw.Limit.Output
	}
	if raw.Cost != nil {
		model.Cost = normalizeCost(raw.Cost)
	}
	model.Variants = catalogVariants(raw)
	if len(model.Variants) > 0 {
		model.Reasoning = true
	}
	return model
}

func catalogVariants(raw rawModel) []Variant {
	budget := false
	toggle := false
	for _, option := range raw.ReasoningOptions {
		switch option.Type {
		case "budget_tokens":
			budget = true
		case "toggle":
			toggle = true
		}
	}

	// effortAt mirrors boundedStrings(option.Values, 32) without allocating
	// any intermediate slice: only the first 32 raw values are considered.
	effortAt := func(opt rawReasoningOption, j int) string {
		if opt.Type != "effort" || j >= 32 || j >= len(opt.Values) {
			return ""
		}
		value := sanitizeText(opt.Values[j])
		if value == "" || len(value) > maxCatalogNameBytes {
			return ""
		}
		return value
	}
	seenEffortBefore := func(optIndex, valIndex int, value string) bool {
		for o := 0; o <= optIndex && o < len(raw.ReasoningOptions); o++ {
			opt := raw.ReasoningOptions[o]
			limit := len(opt.Values)
			if limit > 32 {
				limit = 32
			}
			if o == optIndex && valIndex < limit {
				limit = valIndex
			}
			for j := 0; j < limit; j++ {
				if effortAt(opt, j) == value {
					return true
				}
			}
		}
		return false
	}

	// Count exact distinct IDs in output order using only index scans (no
	// intermediate effort slice and no per-model `seen` map).
	count := 0
	if toggle {
		count += 2 // "none" and "thinking" are distinct fixed IDs
	}
	hasEfforts := false
	for o := range raw.ReasoningOptions {
		opt := raw.ReasoningOptions[o]
		limit := min(len(opt.Values), 32)
		for j := 0; j < limit; j++ {
			value := effortAt(opt, j)
			if value == "" {
				continue
			}
			hasEfforts = true
			if toggle && (value == "none" || value == "thinking") {
				continue
			}
			if !seenEffortBefore(o, j, value) {
				count++
			}
		}
	}
	if !hasEfforts && budget {
		// "high" and "max" never collide with toggle's fixed IDs.
		count += 2
	}
	if count == 0 {
		return nil // no variants: return nil, never a non-nil cap=3 empty array
	}

	// Allocate once with exact capacity; every slot is filled below so
	// len == cap == number of variants and there is zero slice slack.
	out := make([]Variant, count)
	idx := 0
	put := func(id string, settings Settings) {
		for i := 0; i < idx; i++ {
			if out[i].ID == id {
				return // first-wins dedup against the written prefix
			}
		}
		out[idx] = Variant{ID: id, Settings: settings}
		idx++
	}
	if toggle {
		put("none", Settings{Thinking: ThinkingOff})
		put("thinking", Settings{Thinking: ThinkingAdaptive})
	}
	if hasEfforts {
		for _, opt := range raw.ReasoningOptions {
			limit := min(len(opt.Values), 32)
			for j := 0; j < limit; j++ {
				if value := effortAt(opt, j); value != "" {
					put(value, Settings{ReasoningEffort: value})
				}
			}
		}
	} else if budget {
		put("high", Settings{ThinkingBudgetTokens: 16_000})
		max := defaultOutputLimit - 1
		if raw.Limit.Output > 0 && raw.Limit.Output-1 < max {
			max = raw.Limit.Output - 1
		}
		if max < 1_024 {
			max = 1_024
		}
		put("max", Settings{ThinkingBudgetTokens: max})
	}
	return out[:idx:idx]
}

func normalizeCost(raw *rawCost) Cost {
	cost := Cost{
		Known:      true,
		Input:      raw.Input,
		Output:     raw.Output,
		CacheRead:  raw.CacheRead,
		CacheWrite: raw.CacheWrite,
	}
	for _, tier := range raw.Tiers {
		if tier.Tier.Type != "context" || tier.Tier.Size <= 0 {
			continue
		}
		cost.Tiers = append(cost.Tiers, CostTier{
			Size: tier.Tier.Size, Input: tier.Input, Output: tier.Output,
			CacheRead: tier.CacheRead, CacheWrite: tier.CacheWrite,
		})
	}
	if raw.ContextOver200k != nil {
		cost.Tiers = append(cost.Tiers, CostTier{
			Size: 200_000, Input: raw.ContextOver200k.Input, Output: raw.ContextOver200k.Output,
			CacheRead: raw.ContextOver200k.CacheRead, CacheWrite: raw.ContextOver200k.CacheWrite,
		})
	}
	sortTiers(cost.Tiers)
	return cost
}

func sortTiers(tiers []CostTier) {
	for i := 1; i < len(tiers); i++ {
		for j := i; j > 0 && tiers[j].Size < tiers[j-1].Size; j-- {
			tiers[j], tiers[j-1] = tiers[j-1], tiers[j]
		}
	}
}

// protocolForNPM maps a models.dev package name to one of the three supported
// wire protocols. An unknown package has no default protocol and requires
// explicit configuration.
func protocolForNPM(npm string) provider.Protocol {
	switch npm {
	case "@ai-sdk/anthropic", "@ai-sdk/google-vertex/anthropic":
		return provider.ProtocolAnthropicMessages
	case "@ai-sdk/openai", "@ai-sdk/openai-compatible", "@openrouter/ai-sdk-provider",
		"@ai-sdk/azure", "@ai-sdk/groq", "@ai-sdk/cerebras", "@ai-sdk/cohere",
		"@ai-sdk/deepinfra", "@ai-sdk/togetherai", "@ai-sdk/xai", "@ai-sdk/mistral",
		"@ai-sdk/perplexity":
		return provider.ProtocolOpenAIChat
	default:
		return ""
	}
}

// builtinBaseURL is the endpoint for a provider models.dev leaves without an
// api field. A provider absent here needs explicit configuration.
func builtinBaseURL(providerID string) string {
	return builtinBaseURLs[providerID]
}

var builtinBaseURLs = map[string]string{
	"openai":     "https://api.openai.com/v1",
	"anthropic":  "https://api.anthropic.com/v1",
	"openrouter": "https://openrouter.ai/api/v1",
	"groq":       "https://api.groq.com/openai/v1",
	"mistral":    "https://api.mistral.ai/v1",
	"deepseek":   "https://api.deepseek.com/v1",
	"xai":        "https://api.x.ai/v1",
	"togetherai": "https://api.together.xyz/v1",
	"fireworks":  "https://api.fireworks.ai/inference/v1",
	"cerebras":   "https://api.cerebras.ai/v1",
	"cohere":     "https://api.cohere.ai/compatibility/v1",
	"perplexity": "https://api.perplexity.ai",
	"deepinfra":  "https://api.deepinfra.com/v1/openai",
	"google":     "https://generativelanguage.googleapis.com/v1beta/openai/",
}

// sanitizeText flattens control characters the way provider error text is
// flattened: a newline, a carriage return, or a tab becomes a space and every
// other control character is dropped. Catalog and discovery text comes from
// untrusted runtime data and is always plain data (INJ-8), never a prompt or
// an instruction.
func sanitizeText(value string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case unicode.IsControl(r):
			return -1
		default:
			return r
		}
	}, value)
}

// bounded sanitizes and truncates one piece of catalog text.
func bounded(value string) string {
	value = sanitizeText(value)
	if len(value) <= maxCatalogNameBytes {
		return value
	}
	return value[:maxCatalogNameBytes]
}

func boundedStrings(values []string, max int) []string {
	if len(values) > max {
		values = values[:max]
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = sanitizeText(value)
		if value == "" || len(value) > maxCatalogNameBytes {
			continue
		}
		out = append(out, value)
	}
	return out
}

// modeHeaders overlays the headers a mode's provider block sets on the model's
// headers. The block is runtime refresh data (INJ-8, ST-29): names and values
// are sanitized, a name that is empty or oversized after sanitizing is dropped,
// values are sanitized and truncated, non-string values are ignored, and the
// count is capped so a poisoned mode cannot bloat or steer provider requests.
func modeHeaders(base map[string]string, raw map[string]any) map[string]string {
	out := cloneStringMap(base)
	for _, key := range sortedKeys(raw) {
		if len(out) >= maxCatalogHeaders {
			break
		}
		value, ok := raw[key].(string)
		if !ok {
			continue
		}
		name := sanitizeText(key)
		if name == "" || len(name) > maxCatalogNameBytes {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[name] = bounded(value)
	}
	return out
}

func cloneMap(value map[string]any) map[string]any {
	if value == nil {
		return nil
	}
	out := make(map[string]any, len(value))
	for key, item := range value {
		out[key] = item
	}
	return out
}

func cloneStringMap(value map[string]string) map[string]string {
	if value == nil {
		return nil
	}
	out := make(map[string]string, len(value))
	for key, item := range value {
		out[key] = item
	}
	return out
}

func sortedKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sortStrings(keys)
	return keys
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && strings.Compare(values[j], values[j-1]) < 0; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}
