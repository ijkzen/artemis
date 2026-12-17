package hook

import "encoding/json"

// DecodeMetadata decodes a JSON object into the mutable map a hook event's
// metadata field carries. Empty, malformed, or non-object input yields nil,
// matching an absent optional metadata field.
func DecodeMetadata(raw json.RawMessage) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil
	}
	return value
}

// CloneMetadata returns an independent copy of a hook metadata map so a
// callback that mutates its event cannot alias the caller's stored map.
func CloneMetadata(value map[string]any) map[string]any {
	if value == nil {
		return nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	return DecodeMetadata(raw)
}
