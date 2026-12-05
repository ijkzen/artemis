package definition

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/go-faster/yaml"
)

// splitFrontmatter splits a Markdown document into its YAML frontmatter and
// body. A document without frontmatter returns a nil map and the whole body.
// The closing delimiter may be "---" or "...".
func splitFrontmatter(data []byte) (map[string]any, string, error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	text := string(data)
	if !strings.HasPrefix(text, "---\n") && !strings.HasPrefix(text, "---\r\n") {
		return nil, text, nil
	}
	lines := strings.SplitAfter(text, "\n")
	// lines[0] is the opening delimiter.
	offset := len(lines[0])
	rest := text[offset:]
	end := -1
	var endLength int
	for index := 0; index < len(rest); {
		lineEnd := strings.IndexByte(rest[index:], '\n')
		if lineEnd < 0 {
			lineEnd = len(rest)
		} else {
			lineEnd += index
		}
		line := strings.TrimSpace(rest[index:lineEnd])
		if line == "---" || line == "..." {
			end = index
			endLength = lineEnd - index
			if lineEnd < len(rest) {
				endLength++
			}
			break
		}
		if lineEnd >= len(rest) {
			break
		}
		index = lineEnd + 1
	}
	if end < 0 {
		return nil, "", fmt.Errorf("unterminated frontmatter")
	}
	front := rest[:end]
	body := rest[end+endLength:]
	meta := map[string]any{}
	if strings.TrimSpace(front) != "" {
		if err := yaml.Unmarshal([]byte(front), &meta); err != nil {
			return nil, "", fmt.Errorf("invalid frontmatter: %w", err)
		}
	}
	return meta, body, nil
}

// scalarString reads a string from a decoded YAML or JSONC value.
func scalarString(value any) string {
	switch value := value.(type) {
	case string:
		return value
	case []byte:
		return string(value)
	default:
		return ""
	}
}

// scalarInt reads an integer from a decoded YAML or JSONC value.
func scalarInt(value any) (int64, bool) {
	switch value := value.(type) {
	case int:
		return int64(value), true
	case int64:
		return value, true
	case uint64:
		return int64(value), true
	case float64:
		if value != float64(int64(value)) {
			return 0, false
		}
		return int64(value), true
	case json.Number:
		parsed, err := value.Int64()
		if err != nil {
			return 0, false
		}
		return parsed, true
	default:
		return 0, false
	}
}

// scalarBool reads a boolean from a decoded YAML or JSONC value.
func scalarBool(value any) (bool, bool) {
	switch value := value.(type) {
	case bool:
		return value, true
	case string:
		switch strings.ToLower(value) {
		case "true":
			return true, true
		case "false":
			return false, true
		}
	}
	return false, false
}

// stringList reads a list of strings, accepting []any as YAML produces.
func stringList(value any) ([]string, bool) {
	switch value := value.(type) {
	case []string:
		return value, true
	case []any:
		out := make([]string, 0, len(value))
		for _, item := range value {
			text := scalarString(item)
			if text == "" {
				return nil, false
			}
			out = append(out, text)
		}
		return out, true
	default:
		return nil, false
	}
}

// objectMap normalizes a decoded YAML or JSONC object.
func objectMap(value any) (map[string]any, bool) {
	switch value := value.(type) {
	case map[string]any:
		return value, true
	case map[any]any:
		out := make(map[string]any, len(value))
		for key, item := range value {
			text := scalarString(key)
			if text == "" {
				return nil, false
			}
			out[text] = item
		}
		return out, true
	default:
		return nil, false
	}
}
