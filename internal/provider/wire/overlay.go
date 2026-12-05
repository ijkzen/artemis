package wire

import "encoding/json"

// reservedOverlayKeys cannot be overridden by a provider body overlay.
var reservedOverlayKeys = map[string]bool{
	"host":           true,
	"content-length": true,
	"connection":     true,
}

// MarshalRequest applies the provider body overlay to a base request and
// encodes the result. Object values merge recursively, arrays and scalars
// replace, and reserved transport headers are ignored. The adapter passes its
// protocol request struct as base.
func MarshalRequest(base any, overlay map[string]any) ([]byte, error) {
	if len(overlay) == 0 {
		return json.Marshal(base)
	}
	raw, err := json.Marshal(base)
	if err != nil {
		return nil, err
	}
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, err
	}
	merged := mergeObjects(object, overlay)
	return json.Marshal(merged)
}

// MergeOverlays merges body overlays in order: later layers win, objects
// merge recursively, and reserved transport keys are ignored.
func MergeOverlays(overlays ...map[string]any) map[string]any {
	var out map[string]any
	for _, overlay := range overlays {
		if len(overlay) == 0 {
			continue
		}
		out = mergeObjects(out, overlay)
	}
	return out
}

func mergeObjects(base, overlay map[string]any) map[string]any {
	out := base
	if out == nil {
		out = map[string]any{}
	}
	for key, value := range overlay {
		if reservedOverlayKeys[lower(key)] {
			continue
		}
		if nested, ok := value.(map[string]any); ok {
			if existing, ok := out[key].(map[string]any); ok {
				out[key] = mergeObjects(existing, nested)
				continue
			}
		}
		out[key] = value
	}
	return out
}

func lower(s string) string {
	bytes := []byte(s)
	for i, b := range bytes {
		if b >= 'A' && b <= 'Z' {
			bytes[i] = b + ('a' - 'A')
		}
	}
	return string(bytes)
}
