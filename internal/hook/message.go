package hook

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// ProviderMetadata is OpenCode's LLM.ProviderMetadata:
// Record<string, Record<string, unknown>>.
type ProviderMetadata map[string]map[string]any

// CacheHint is OpenCode's LLM.CacheHint.
type CacheHint struct {
	Type       string   `json:"type"` // "ephemeral" | "persistent"
	TTLSeconds *float64 `json:"ttlSeconds,omitempty"`
}

// SystemPart is OpenCode's LLM.SystemPart.
type SystemPart struct {
	Type     string         `json:"type"` // "text"
	Text     string         `json:"text"`
	Cache    *CacheHint     `json:"cache,omitempty"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

// NewTextSystemPart builds a text system part.
func NewTextSystemPart(text string) SystemPart {
	return SystemPart{Type: "text", Text: text}
}

// MediaSource is OpenCode's Media.Source union: bytes, base64, url, or ref.
type MediaSource interface {
	mediaSourceType() string
}

// BytesMediaSource is the bytes variant of Media.Source. Its Data is the
// base64 JSON encoding of the byte payload, matching Asset.toJSON.
type BytesMediaSource struct {
	Type      string `json:"type"`
	Data      string `json:"data"`
	MediaType string `json:"mediaType"`
}

func (*BytesMediaSource) mediaSourceType() string { return "bytes" }

// Base64MediaSource is the base64 variant of Media.Source.
type Base64MediaSource struct {
	Type      string `json:"type"`
	Data      string `json:"data"`
	MediaType string `json:"mediaType"`
}

func (*Base64MediaSource) mediaSourceType() string { return "base64" }

// URLMediaSource is the url variant of Media.Source.
type URLMediaSource struct {
	Type      string   `json:"type"`
	URL       string   `json:"url"`
	MediaType string   `json:"mediaType,omitempty"`
	ExpiresAt *float64 `json:"expiresAt,omitempty"`
}

func (*URLMediaSource) mediaSourceType() string { return "url" }

// RefMediaSource is the provider-reference variant of Media.Source.
type RefMediaSource struct {
	Type      string `json:"type"`
	Provider  string `json:"provider"`
	ID        string `json:"id"`
	MediaType string `json:"mediaType,omitempty"`
}

func (*RefMediaSource) mediaSourceType() string { return "ref" }

// MediaInfo is OpenCode's Media.Info.
type MediaInfo struct {
	Width           *float64 `json:"width,omitempty"`
	Height          *float64 `json:"height,omitempty"`
	DurationSeconds *float64 `json:"durationSeconds,omitempty"`
	SampleRate      *float64 `json:"sampleRate,omitempty"`
	Channels        *float64 `json:"channels,omitempty"`
	Encoding        string   `json:"encoding,omitempty"`
	Format          string   `json:"format,omitempty"`
}

// MediaAsset is OpenCode's Media.Asset (AssetEncoded on the wire).
type MediaAsset struct {
	Source           MediaSource      `json:"source"`
	Info             *MediaInfo       `json:"info,omitempty"`
	ProviderMetadata ProviderMetadata `json:"providerMetadata,omitempty"`
}

// UnmarshalJSON decodes the tagged Media.Source union.
func (a *MediaAsset) UnmarshalJSON(data []byte) error {
	var raw struct {
		Source           json.RawMessage  `json:"source"`
		Info             *MediaInfo       `json:"info,omitempty"`
		ProviderMetadata ProviderMetadata `json:"providerMetadata,omitempty"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	source, err := unmarshalMediaSource(raw.Source)
	if err != nil {
		return err
	}
	a.Source = source
	a.Info = raw.Info
	a.ProviderMetadata = raw.ProviderMetadata
	return nil
}

func unmarshalMediaSource(data []byte) (MediaSource, error) {
	var probe struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return nil, err
	}
	switch probe.Type {
	case "bytes":
		var value BytesMediaSource
		err := json.Unmarshal(data, &value)
		return &value, err
	case "base64":
		var value Base64MediaSource
		err := json.Unmarshal(data, &value)
		return &value, err
	case "url":
		var value URLMediaSource
		err := json.Unmarshal(data, &value)
		return &value, err
	case "ref":
		var value RefMediaSource
		err := json.Unmarshal(data, &value)
		return &value, err
	default:
		return nil, fmt.Errorf("hook: unknown media source type %q", probe.Type)
	}
}

// ToolContent is OpenCode's Tool.Content union.
type ToolContent interface {
	toolContentType() string
}

// ToolTextContent is OpenCode's Tool.TextContent.
type ToolTextContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func (*ToolTextContent) toolContentType() string { return "text" }

// ToolFileContent is OpenCode's Tool.FileContent.
type ToolFileContent struct {
	Type string `json:"type"`
	URI  string `json:"uri"`
	MIME string `json:"mime"`
	Name string `json:"name,omitempty"`
}

func (*ToolFileContent) toolContentType() string { return "file" }

func unmarshalToolContent(data []byte) (ToolContent, error) {
	var probe struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return nil, err
	}
	switch probe.Type {
	case "text":
		var value ToolTextContent
		err := json.Unmarshal(data, &value)
		return &value, err
	case "file":
		var value ToolFileContent
		err := json.Unmarshal(data, &value)
		return &value, err
	default:
		return nil, fmt.Errorf("hook: unknown tool content type %q", probe.Type)
	}
}

// unmarshalToolContents decodes a JSON array of Tool.Content.
func unmarshalToolContents(data []byte) ([]ToolContent, error) {
	var raw []json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	out := make([]ToolContent, 0, len(raw))
	for _, item := range raw {
		part, err := unmarshalToolContent(item)
		if err != nil {
			return nil, err
		}
		out = append(out, part)
	}
	return out, nil
}

// ToolResultValue is OpenCode's LLM.ToolResult union. Value holds []ToolContent
// when Type is "content"; otherwise it holds the decoded JSON value.
type ToolResultValue struct {
	Type  string `json:"type"` // "json" | "text" | "error" | "content"
	Value any    `json:"value"`
}

// UnmarshalJSON decodes the content variant's Tool.Content[] value.
func (v *ToolResultValue) UnmarshalJSON(data []byte) error {
	var raw struct {
		Type  string          `json:"type"`
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	v.Type = raw.Type
	if raw.Type == "content" {
		parts, err := unmarshalToolContents(raw.Value)
		if err != nil {
			return err
		}
		v.Value = parts
		return nil
	}
	if len(raw.Value) == 0 {
		return nil
	}
	return json.Unmarshal(raw.Value, &v.Value)
}

// ContentPart is OpenCode's LLM.ContentPart union.
type ContentPart interface {
	contentPartType() string
}

// TextPart is OpenCode's LLM.Content.Text.
type TextPart struct {
	Type             string           `json:"type"`
	Text             string           `json:"text"`
	Cache            *CacheHint       `json:"cache,omitempty"`
	Metadata         map[string]any   `json:"metadata,omitempty"`
	ProviderMetadata ProviderMetadata `json:"providerMetadata,omitempty"`
}

func (*TextPart) contentPartType() string { return "text" }

// MediaPart is OpenCode's LLM.Content.Media.
type MediaPart struct {
	Type             string           `json:"type"`
	Media            MediaAsset       `json:"media"`
	Filename         string           `json:"filename,omitempty"`
	Cache            *CacheHint       `json:"cache,omitempty"`
	Metadata         map[string]any   `json:"metadata,omitempty"`
	ProviderMetadata ProviderMetadata `json:"providerMetadata,omitempty"`
}

func (*MediaPart) contentPartType() string { return "media" }

// ToolCallPart is OpenCode's LLM.Content.ToolCall.
type ToolCallPart struct {
	Type             string           `json:"type"`
	ID               string           `json:"id"`
	Name             string           `json:"name"`
	Namespace        string           `json:"namespace,omitempty"`
	Input            any              `json:"input"`
	ProviderExecuted *bool            `json:"providerExecuted,omitempty"`
	Cache            *CacheHint       `json:"cache,omitempty"`
	Metadata         map[string]any   `json:"metadata,omitempty"`
	ProviderMetadata ProviderMetadata `json:"providerMetadata,omitempty"`
}

func (*ToolCallPart) contentPartType() string { return "tool-call" }

// ToolResultPart is OpenCode's LLM.Content.ToolResult.
type ToolResultPart struct {
	Type             string           `json:"type"`
	ID               string           `json:"id"`
	Name             string           `json:"name"`
	Namespace        string           `json:"namespace,omitempty"`
	Result           ToolResultValue  `json:"result"`
	ProviderExecuted *bool            `json:"providerExecuted,omitempty"`
	Cache            *CacheHint       `json:"cache,omitempty"`
	Metadata         map[string]any   `json:"metadata,omitempty"`
	ProviderMetadata ProviderMetadata `json:"providerMetadata,omitempty"`
}

func (*ToolResultPart) contentPartType() string { return "tool-result" }

// ReasoningPart is OpenCode's LLM.Content.Reasoning.
type ReasoningPart struct {
	Type             string           `json:"type"`
	Text             string           `json:"text"`
	Encrypted        string           `json:"encrypted,omitempty"`
	Cache            *CacheHint       `json:"cache,omitempty"`
	Metadata         map[string]any   `json:"metadata,omitempty"`
	ProviderMetadata ProviderMetadata `json:"providerMetadata,omitempty"`
}

func (*ReasoningPart) contentPartType() string { return "reasoning" }

// CompactionPart is OpenCode's LLM.Content.Compaction. Exactly one of
// Encrypted and Text is present; a nil Text omits the field, matching the
// serializable union.
type CompactionPart struct {
	Type      string  `json:"type"`
	Provider  string  `json:"provider"`
	ID        string  `json:"id,omitempty"`
	Encrypted string  `json:"encrypted,omitempty"`
	Text      *string `json:"text,omitempty"`
}

func (*CompactionPart) contentPartType() string { return "compaction" }

// EffortPart is OpenCode's LLM.Content.Effort.
type EffortPart struct {
	Type     string `json:"type"`
	Effort   string `json:"effort,omitempty"`
	Previous string `json:"previous,omitempty"`
}

func (*EffortPart) contentPartType() string { return "effort" }

// UnmarshalContentPart decodes the tagged LLM.ContentPart union.
func UnmarshalContentPart(data []byte) (ContentPart, error) {
	var probe struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return nil, err
	}
	switch probe.Type {
	case "text":
		var value TextPart
		err := json.Unmarshal(data, &value)
		return &value, err
	case "media":
		var value MediaPart
		err := json.Unmarshal(data, &value)
		return &value, err
	case "tool-call":
		var value ToolCallPart
		err := json.Unmarshal(data, &value)
		return &value, err
	case "tool-result":
		var value ToolResultPart
		err := json.Unmarshal(data, &value)
		return &value, err
	case "reasoning":
		var value ReasoningPart
		err := json.Unmarshal(data, &value)
		return &value, err
	case "compaction":
		var value CompactionPart
		err := json.Unmarshal(data, &value)
		return &value, err
	case "effort":
		var value EffortPart
		err := json.Unmarshal(data, &value)
		return &value, err
	default:
		return nil, fmt.Errorf("hook: unknown content part type %q", probe.Type)
	}
}

// MessageRole is OpenCode's LLM.MessageRole.
type MessageRole string

// Message roles.
const (
	MessageRoleSystem    MessageRole = "system"
	MessageRoleUser      MessageRole = "user"
	MessageRoleAssistant MessageRole = "assistant"
	MessageRoleTool      MessageRole = "tool"
)

// Message is OpenCode's LLM.Message.
type Message struct {
	ID               string           `json:"id,omitempty"`
	Role             MessageRole      `json:"role"`
	Content          []ContentPart    `json:"content"`
	Metadata         map[string]any   `json:"metadata,omitempty"`
	ProviderMetadata ProviderMetadata `json:"providerMetadata,omitempty"`
	Native           map[string]any   `json:"native,omitempty"`
}

// UnmarshalJSON decodes the tagged content union elements.
func (m *Message) UnmarshalJSON(data []byte) error {
	var raw struct {
		ID               string            `json:"id,omitempty"`
		Role             MessageRole       `json:"role"`
		Content          []json.RawMessage `json:"content"`
		Metadata         map[string]any    `json:"metadata,omitempty"`
		ProviderMetadata ProviderMetadata  `json:"providerMetadata,omitempty"`
		Native           map[string]any    `json:"native,omitempty"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parts := make([]ContentPart, 0, len(raw.Content))
	for _, item := range raw.Content {
		part, err := UnmarshalContentPart(item)
		if err != nil {
			return err
		}
		parts = append(parts, part)
	}
	m.ID = raw.ID
	m.Role = raw.Role
	m.Content = parts
	m.Metadata = raw.Metadata
	m.ProviderMetadata = raw.ProviderMetadata
	m.Native = raw.Native
	return nil
}

// GenerationOptionsFields is OpenCode's GenerationOptionsFields.
type GenerationOptionsFields struct {
	MaxTokens        *float64 `json:"maxTokens,omitempty"`
	Temperature      *float64 `json:"temperature,omitempty"`
	TopP             *float64 `json:"topP,omitempty"`
	TopK             *float64 `json:"topK,omitempty"`
	FrequencyPenalty *float64 `json:"frequencyPenalty,omitempty"`
	PresencePenalty  *float64 `json:"presencePenalty,omitempty"`
	Seed             *float64 `json:"seed,omitempty"`
	Stop             []string `json:"stop,omitempty"`
}

// SessionRequestOptions is OpenCode's SessionRequestOptions:
// GenerationOptionsFields & Record<string, unknown>. Known generation keys
// live in the embedded fields; every other key is kept in Extra and encoded
// as a sibling JSON property.
type SessionRequestOptions struct {
	GenerationOptionsFields
	Extra map[string]any `json:"-"`
}

var generationOptionKeys = map[string]bool{
	"maxTokens": true, "temperature": true, "topP": true, "topK": true,
	"frequencyPenalty": true, "presencePenalty": true, "seed": true, "stop": true,
}

// MarshalJSON flattens the generation fields and Extra into one object.
func (o SessionRequestOptions) MarshalJSON() ([]byte, error) {
	fields := make(map[string]any, len(o.Extra)+8)
	for key, value := range o.Extra {
		if generationOptionKeys[key] {
			continue
		}
		fields[key] = value
	}
	g := o.GenerationOptionsFields
	if g.MaxTokens != nil {
		fields["maxTokens"] = *g.MaxTokens
	}
	if g.Temperature != nil {
		fields["temperature"] = *g.Temperature
	}
	if g.TopP != nil {
		fields["topP"] = *g.TopP
	}
	if g.TopK != nil {
		fields["topK"] = *g.TopK
	}
	if g.FrequencyPenalty != nil {
		fields["frequencyPenalty"] = *g.FrequencyPenalty
	}
	if g.PresencePenalty != nil {
		fields["presencePenalty"] = *g.PresencePenalty
	}
	if g.Seed != nil {
		fields["seed"] = *g.Seed
	}
	if g.Stop != nil {
		fields["stop"] = g.Stop
	}
	return json.Marshal(fields)
}

// UnmarshalJSON splits known generation keys from provider options.
func (o *SessionRequestOptions) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	o.GenerationOptionsFields = GenerationOptionsFields{}
	o.Extra = nil
	for key, raw := range fields {
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			continue
		}
		switch key {
		case "maxTokens":
			if err := json.Unmarshal(raw, &o.MaxTokens); err != nil {
				return fmt.Errorf("hook: decode %s: %w", key, err)
			}
		case "temperature":
			if err := json.Unmarshal(raw, &o.Temperature); err != nil {
				return fmt.Errorf("hook: decode %s: %w", key, err)
			}
		case "topP":
			if err := json.Unmarshal(raw, &o.TopP); err != nil {
				return fmt.Errorf("hook: decode %s: %w", key, err)
			}
		case "topK":
			if err := json.Unmarshal(raw, &o.TopK); err != nil {
				return fmt.Errorf("hook: decode %s: %w", key, err)
			}
		case "frequencyPenalty":
			if err := json.Unmarshal(raw, &o.FrequencyPenalty); err != nil {
				return fmt.Errorf("hook: decode %s: %w", key, err)
			}
		case "presencePenalty":
			if err := json.Unmarshal(raw, &o.PresencePenalty); err != nil {
				return fmt.Errorf("hook: decode %s: %w", key, err)
			}
		case "seed":
			if err := json.Unmarshal(raw, &o.Seed); err != nil {
				return fmt.Errorf("hook: decode %s: %w", key, err)
			}
		case "stop":
			if err := json.Unmarshal(raw, &o.Stop); err != nil {
				return fmt.Errorf("hook: decode %s: %w", key, err)
			}
		default:
			var value any
			if err := json.Unmarshal(raw, &value); err != nil {
				return fmt.Errorf("hook: decode %s: %w", key, err)
			}
			if o.Extra == nil {
				o.Extra = map[string]any{}
			}
			o.Extra[key] = value
		}
	}
	return nil
}

// JsonSchema is OpenCode's LLM.JsonSchema: Record<string, unknown>.
type JsonSchema = map[string]any
