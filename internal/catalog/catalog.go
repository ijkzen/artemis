// Package catalog merges the bundled models.dev snapshot with configuration
// into the model inventory of the providers the user declared.
//
// Provider entries exist only when configured: the catalog contributes model
// metadata to a configured provider, never a provider of its own, and local
// runtimes appear only when the user adds one. Neither a catalog/env or stored
// credential nor no-auth summons an unconfigured provider (ADR-0012; user
// re-confirmation, OpenCode V2 alignment #23, 2026-12-25, independent of #22's
// three-protocol scope). The catalog is metadata, not entitlement: a model
// is visible only when its provider is enabled, speaks a supported protocol,
// and has a credential or an explicit no-auth configuration. The embedded gzipped snapshot is the offline floor; a
// validated disk cache replaces it, and a failed refresh keeps the last good
// snapshot.
package catalog

import (
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/ijkzen/artemis/internal/provider"
)

// Source names where a model entry came from.
type Source string

// Model sources.
const (
	SourceCatalog Source = "catalog"
	SourceConfig  Source = "config"
)

// Availability reasons a provider or model reports. They are stable strings a
// client may branch on.
const (
	ReasonUnsupportedProtocol = "provider_unsupported_protocol"
	ReasonBaseURLMissing      = "provider_base_url_missing"
	ReasonAuthMissing         = "provider_auth_missing"
	ReasonBaseURLInvalid      = "provider_base_url_invalid"
	ReasonDisabled            = "provider_disabled"
	ReasonNotConfigured       = "provider_not_configured"
	ReasonModelDisabled       = "model_disabled"
)

// Error codes carried by a catalog error.
const (
	CodeInvalidReference   = "model_reference_invalid"
	CodeModelUnavailable   = "model_unavailable"
	CodeVariantUnavailable = "model_variant_unavailable"
	CodeVariantInvalid     = "model_variant_invalid"
)

// Error is a typed catalog failure. Message never carries a credential.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string {
	if e.Message == "" {
		return "catalog: " + e.Code
	}
	return "catalog: " + e.Code + ": " + e.Message
}

// FailureCode is the execution.failed code a selection failure reports.
func (e *Error) FailureCode() string { return e.Code }

// FailureMessage is the sanitized message a selection failure reports.
func (e *Error) FailureMessage() string { return e.Message }

// Reference is the durable selection of a provider, a model, and an optional
// variant. Its wire form is provider/model#variant; the model may itself
// contain a slash.
type Reference struct {
	ProviderID string
	ModelID    string
	Variant    string
}

// ParseReference parses provider/model#variant. An empty variant is
// normalized to the default variant.
func ParseReference(raw string) (Reference, error) {
	providerID, rest, found := strings.Cut(raw, "/")
	if !found || providerID == "" || rest == "" {
		return Reference{}, &Error{Code: CodeInvalidReference, Message: "model reference must be provider/model#variant"}
	}
	modelID := rest
	variant := ""
	if index := strings.Index(rest, "#"); index >= 0 {
		modelID = rest[:index]
		variant = rest[index+1:]
	}
	if modelID == "" {
		return Reference{}, &Error{Code: CodeInvalidReference, Message: "model reference must name a model"}
	}
	return Reference{ProviderID: providerID, ModelID: modelID, Variant: variant}, nil
}

// String renders the reference. An empty variant is omitted.
func (r Reference) String() string {
	if r.Variant == "" || r.Variant == DefaultVariant {
		return r.ProviderID + "/" + r.ModelID
	}
	return r.ProviderID + "/" + r.ModelID + "#" + r.Variant
}

// DefaultVariant means no overlay. It is always accepted.
const DefaultVariant = "default"

// IsDefault reports whether the reference selects no variant overlay.
func (r Reference) IsDefault() bool { return r.Variant == "" || r.Variant == DefaultVariant }

// Thinking names a thinking mode a variant may request.
type Thinking string

// Thinking modes.
const (
	ThinkingOff      Thinking = "off"
	ThinkingAdaptive Thinking = "adaptive"
)

// Settings is the canonical overlay a variant applies to a request. Every
// field is optional; an unset field keeps the value the provider would send.
type Settings struct {
	ReasoningEffort      string
	Thinking             Thinking
	ThinkingBudgetTokens int64
	Temperature          *float64
	TopP                 *float64
	MaxOutputTokens      int64
	Headers              map[string]string
	Body                 map[string]any
}

// IsZero reports whether the settings change nothing.
func (s Settings) IsZero() bool {
	return s.ReasoningEffort == "" && s.Thinking == "" && s.ThinkingBudgetTokens == 0 &&
		s.Temperature == nil && s.TopP == nil && s.MaxOutputTokens == 0 &&
		len(s.Headers) == 0 && len(s.Body) == 0
}

// Variant is a named overlay of request options on a model.
type Variant struct {
	ID       string
	Settings Settings
}

// Cost is a model's per-million-token price. Known is false when the catalog
// has no price, in which case no cost is reported rather than zero.
type Cost struct {
	Known      bool
	Input      float64
	Output     float64
	CacheRead  float64
	CacheWrite float64
	Tiers      []CostTier
}

// CostTier replaces the base price above an input-token size.
type CostTier struct {
	Size       int64
	Input      float64
	Output     float64
	CacheRead  float64
	CacheWrite float64
}

// Price returns the advisory cost in USD for one usage, rounded half-up to six
// decimal places, or nil when the model has no known price.
func (c Cost) Price(input, output, cacheRead, cacheWrite int64) *float64 {
	if !c.Known {
		return nil
	}
	rates := c
	for _, tier := range c.Tiers {
		if input >= tier.Size {
			rates = Cost{Known: true, Input: tier.Input, Output: tier.Output,
				CacheRead: tier.CacheRead, CacheWrite: tier.CacheWrite}
		}
	}
	nonCached := input - cacheRead
	if nonCached < 0 {
		nonCached = 0
	}
	total := float64(nonCached)/1_000_000*rates.Input +
		float64(output)/1_000_000*rates.Output +
		float64(cacheRead)/1_000_000*rates.CacheRead +
		float64(cacheWrite)/1_000_000*rates.CacheWrite
	rounded := math.Floor(total*1_000_000+0.5) / 1_000_000
	return &rounded
}

// FormatCost renders an advisory cost as the protocol's decimal string.
func FormatCost(value float64) string {
	return strconv.FormatFloat(value, 'f', 6, 64)
}

// Model is one selectable model entry, after catalog, configuration, and
// discovery are merged.
type Model struct {
	Reference Reference
	// WireID is the model identifier sent on the wire. It may differ from the
	// reference when configuration aliases a deployment.
	WireID      string
	Name        string
	Family      string
	Status      string
	ReleaseDate string
	Protocol    provider.Protocol
	Tools       bool
	Reasoning   bool
	Input       []string
	Output      []string
	Context     int64
	InputLimit  int64
	OutputLimit int64
	Cost        Cost
	Variants    []Variant
	Headers     map[string]string
	Body        map[string]any
	Source      Source
	Available   bool
	// Disabled records a config model removed from selection. The default
	// listing omits it; includeUnavailable shows it with its reason.
	Disabled bool
	// Reason is why the model is unavailable; empty when available.
	Reason string
}

// ModelID is the catalog identity without a variant.
func (m Model) ModelID() string { return m.Reference.String() }

// Variant returns the named variant. An empty or default variant resolves to
// an empty overlay and is always accepted.
func (m Model) Variant(id string) (Variant, bool) {
	if id == "" || id == DefaultVariant {
		return Variant{ID: DefaultVariant}, true
	}
	for _, variant := range m.Variants {
		if variant.ID == id {
			return variant, true
		}
	}
	return Variant{}, false
}

// SupportsTextAndTools reports whether the model is a suitable automatic
// default: it emits text and can call tools.
func (m Model) SupportsTextAndTools() bool {
	if !m.Tools {
		return false
	}
	for _, modality := range m.Output {
		if modality == "text" {
			return true
		}
	}
	return false
}

// Provider is one merged provider entry.
type Provider struct {
	ID       string
	Name     string
	Protocol provider.Protocol
	BaseURL  string
	Env      []string
	Disabled bool
	Source   Source
	// Available and Reason are the provider-level availability the merged
	// models inherit. A model absent from the catalog but named under an
	// available provider resolves to the conservative fallback metadata.
	Available bool
	Reason    string
	Models    map[string]Model
}

// Status is a provider's resolved availability, reported by the provider
// registry without any credential value.
type Status struct {
	ID        string
	Name      string
	Protocol  string
	BaseURL   string
	Available bool
	Disabled  bool
	Reason    string
}

// Diagnostic is one catalog validation finding. It never carries a
// credential.
type Diagnostic struct {
	Code       string `json:"code"`
	ProviderID string `json:"providerID,omitempty"`
	ModelID    string `json:"modelID,omitempty"`
	VariantID  string `json:"variantID,omitempty"`
	Message    string `json:"message"`
}

// ListRequest names the view a client asks for.
type ListRequest struct {
	WorkspaceID        string
	IncludeUnavailable bool
	ProviderID         string
}

// List is one merged model listing plus its validation findings.
type List struct {
	Models      []Model
	Diagnostics []Diagnostic
}

// ResolveRequest names the inputs of a model selection. The first non-empty
// value wins in the order Override, AgentModel, SessionModel, ConfigDefault;
// when all are empty the newest available text-and-tools model is chosen.
// PreferMaxEffortOnFallback additionally selects that fallback model's
// highest reasoning variant instead of its default variant; explicit
// candidate references are never affected by it.
type ResolveRequest struct {
	WorkspaceID               string
	Override                  string
	AgentModel                string
	SessionModel              string
	ConfigDefault             string
	PreferMaxEffortOnFallback bool
}

// Selection is one resolved model and the overlay its variant applies.
type Selection struct {
	Reference Reference
	Model     Model
	Variant   Variant
}

// SortModels orders models newest first, then by reference. It is stable for
// catalog entries that carry no release date.
func SortModels(models []Model) {
	sort.SliceStable(models, func(i, j int) bool {
		if models[i].ReleaseDate != models[j].ReleaseDate {
			return models[i].ReleaseDate > models[j].ReleaseDate
		}
		return models[i].Reference.String() < models[j].Reference.String()
	})
}

// asString maps a JSON value to a string.
func asString(value any) (string, bool) {
	text, ok := value.(string)
	return text, ok
}

// asFloat maps a JSON value to a float.
func asFloat(value any) (float64, bool) {
	switch number := value.(type) {
	case float64:
		return number, true
	case int64:
		return float64(number), true
	case int:
		return float64(number), true
	case json.Number:
		parsed, err := strconv.ParseFloat(string(number), 64)
		return parsed, err == nil
	case jsonNumber:
		parsed, err := strconv.ParseFloat(string(number), 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}

// jsonNumber is the raw number shape a decoder may hand back.
type jsonNumber string

// asInt maps a JSON value to an integer.
func asInt(value any) (int64, bool) {
	number, ok := asFloat(value)
	if !ok || math.Trunc(number) != number {
		return 0, false
	}
	return int64(number), true
}

// asBool maps a JSON value to a boolean.
func asBool(value any) (bool, bool) {
	flag, ok := value.(bool)
	return flag, ok
}
