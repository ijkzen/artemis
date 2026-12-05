package catalog

import (
	"fmt"
	"strings"

	"github.com/ijkzen/artemis/internal/provider"
)

// ParseSettings validates one variant's canonical settings. Every key is
// checked: an unknown setting is an error rather than a silent request field.
func ParseSettings(raw any) (Settings, error) {
	var settings Settings
	switch value := raw.(type) {
	case nil:
		return settings, nil
	case Settings:
		return value, nil
	case map[string]any:
		for key, item := range value {
			switch key {
			case "reasoningEffort":
				text, ok := asString(item)
				if !ok || strings.TrimSpace(text) == "" {
					return Settings{}, fmt.Errorf("reasoningEffort must be a non-empty string")
				}
				settings.ReasoningEffort = text
			case "thinking":
				text, ok := asString(item)
				if !ok {
					return Settings{}, fmt.Errorf("thinking must be %q or %q", ThinkingOff, ThinkingAdaptive)
				}
				mode := Thinking(text)
				if mode != ThinkingOff && mode != ThinkingAdaptive {
					return Settings{}, fmt.Errorf("thinking must be %q or %q", ThinkingOff, ThinkingAdaptive)
				}
				settings.Thinking = mode
			case "thinkingBudgetTokens":
				number, ok := asInt(item)
				if !ok || number <= 0 {
					return Settings{}, fmt.Errorf("thinkingBudgetTokens must be a positive integer")
				}
				settings.ThinkingBudgetTokens = number
			case "temperature":
				number, ok := asFloat(item)
				if !ok || number < 0 || number > 2 {
					return Settings{}, fmt.Errorf("temperature must be between 0 and 2")
				}
				settings.Temperature = &number
			case "topP":
				number, ok := asFloat(item)
				if !ok || number < 0 || number > 1 {
					return Settings{}, fmt.Errorf("topP must be between 0 and 1")
				}
				settings.TopP = &number
			case "maxOutputTokens":
				number, ok := asInt(item)
				if !ok || number <= 0 {
					return Settings{}, fmt.Errorf("maxOutputTokens must be a positive integer")
				}
				settings.MaxOutputTokens = number
			case "headers":
				headers, ok := stringMapValue(item)
				if !ok {
					return Settings{}, fmt.Errorf("headers must map names to string values")
				}
				settings.Headers = headers
			case "body":
				body, ok := asMap(item)
				if !ok {
					return Settings{}, fmt.Errorf("body must be an object")
				}
				settings.Body = body
			default:
				return Settings{}, fmt.Errorf("unknown variant setting %q", key)
			}
		}
		return settings, nil
	default:
		return Settings{}, fmt.Errorf("variant settings must be an object")
	}
}

// validateSettingsForProtocol rejects a variant the selected protocol cannot
// express, so it fails at resolution instead of becoming a silently dropped
// request field.
func validateSettingsForProtocol(protocol string, settings Settings) error {
	if settings.Thinking != "" || settings.ThinkingBudgetTokens > 0 {
		if protocol != string(provider.ProtocolAnthropicMessages) {
			return fmt.Errorf("thinking settings require the anthropic-messages protocol")
		}
	}
	if protocol == string(provider.ProtocolAnthropicMessages) && settings.Thinking != "" {
		if settings.Temperature != nil || settings.TopP != nil {
			return fmt.Errorf("temperature and topP cannot be combined with thinking on anthropic-messages")
		}
	}
	return nil
}
