package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// parseDocument decodes one JSONC document into a generic tree. Comments and
// trailing commas are accepted, $schema is an ordinary key that is never
// fetched, and an empty or comment-only document is an empty object.
func parseDocument(data []byte) (map[string]any, error) {
	cleaned, err := stripJSONC(data)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(cleaned)) == 0 {
		return map[string]any{}, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(cleaned))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("trailing content after the document")
	}
	tree, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("invalid document: the top level must be an object")
	}
	return tree, nil
}

// stripJSONC removes comments and trailing commas while preserving byte
// offsets and newlines, so decoder errors still point at the original layout.
func stripJSONC(data []byte) ([]byte, error) {
	if bytes.HasPrefix(data, []byte("\xef\xbb\xbf")) {
		data = append([]byte("   "), data[3:]...)
	}
	out := make([]byte, len(data))
	state := jsoncNormal
	for i := 0; i < len(data); i++ {
		c := data[i]
		switch state {
		case jsoncNormal:
			switch c {
			case '"':
				state = jsoncString
				out[i] = c
			case '/':
				if i+1 < len(data) && data[i+1] == '/' {
					out[i], out[i+1] = ' ', ' '
					i++
					state = jsoncLineComment
					continue
				}
				if i+1 < len(data) && data[i+1] == '*' {
					out[i], out[i+1] = ' ', ' '
					i++
					state = jsoncBlockComment
					continue
				}
				out[i] = c
			default:
				out[i] = c
			}
		case jsoncString:
			out[i] = c
			if c == '\\' && i+1 < len(data) {
				out[i+1] = data[i+1]
				i++
				continue
			}
			if c == '"' {
				state = jsoncNormal
			}
		case jsoncLineComment:
			if c == '\n' {
				out[i] = c
				state = jsoncNormal
				continue
			}
			out[i] = ' '
		case jsoncBlockComment:
			if c == '*' && i+1 < len(data) && data[i+1] == '/' {
				out[i], out[i+1] = ' ', ' '
				i++
				state = jsoncNormal
				continue
			}
			if c == '\n' {
				out[i] = '\n'
				continue
			}
			out[i] = ' '
		}
	}
	switch state {
	case jsoncString:
		return nil, fmt.Errorf("invalid JSONC: unterminated string")
	case jsoncBlockComment:
		return nil, fmt.Errorf("invalid JSONC: unterminated block comment")
	}
	return removeTrailingCommas(out)
}

type jsoncState int

const (
	jsoncNormal jsoncState = iota
	jsoncString
	jsoncLineComment
	jsoncBlockComment
)

// removeTrailingCommas replaces a comma that is followed only by whitespace
// and a closing brace or bracket with a space.
func removeTrailingCommas(data []byte) ([]byte, error) {
	out := make([]byte, len(data))
	copy(out, data)
	inString := false
	for i := 0; i < len(out); i++ {
		switch {
		case inString:
			if out[i] == '\\' {
				i++
				continue
			}
			if out[i] == '"' {
				inString = false
			}
		case out[i] == '"':
			inString = true
		case out[i] == ',':
			next := i + 1
			for next < len(out) && isJSONSpace(out[next]) {
				next++
			}
			if next < len(out) && (out[next] == '}' || out[next] == ']') {
				out[i] = ' '
			}
		}
	}
	return out, nil
}

func isJSONSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

// normalizeKeys is the OpenCode V1 alias table. It renames keys in place and
// reports out-of-scope keys, so a caller never has to know OpenCode's names.
var openCodeAliases = map[string]string{
	"agent":          "agents",
	"mode":           "agents",
	"command":        "commands",
	"permission":     "permissions",
	"tools":          "permissions",
	"provider":       "providers",
	"small_model":    "smallModel",
	"subagent_depth": "subagentDepth",
	"autoupdate":     "autoupdate",
}

// normalizeKey maps one top-level key to its Artemis name. The second result
// reports whether the key is recognized at all.
func normalizeKey(key string) (string, bool) {
	if canonical, ok := openCodeAliases[key]; ok {
		return canonical, true
	}
	switch key {
	case "$schema", "model", "defaultAgent", "default_agent", "smallModel",
		"updateChannel", "shell", "permissions", "policies", "experimental",
		"providers", "agents", "commands", "skills", "instructions", "limits",
		"snapshot", "retention", "toolOutput", "server", "relay", "catalog",
		"secrets", "credentials", "mcp", "worktree", "disabled", "autoupdate", "compaction", "harness",
		"promptPrediction":
		return key, true
	}
	return "", false
}

// normalizeAction maps an OpenCode permission action to the Artemis action.
// bash and task are canonical Artemis action names; legacy shell/subagent
// action names are not aliased onto them.
func normalizeAction(action string) string {
	switch action {
	case "write", "patch":
		return "edit"
	case "webfetch":
		// OpenCode's web fetch has no v1 permission action; it is dropped by
		// the permission normalizer.
		return ""
	}
	return action
}

// actionAliasNote reports an alias rename for diagnostics.
func actionAliasNote(action, normalized string) string {
	if action == normalized {
		return ""
	}
	return fmt.Sprintf("normalized OpenCode action %q to %q", action, normalized)
}

// splitPath formats a JSON path segment.
func joinPath(base, segment string) string {
	if base == "" {
		return segment
	}
	return base + "." + segment
}

func indexPath(base string, index int) string {
	return fmt.Sprintf("%s[%d]", base, index)
}

// asMap reports a JSON object.
func asMap(value any) (map[string]any, bool) {
	object, ok := value.(map[string]any)
	return object, ok
}

// asArray reports a JSON array. A []string is converted so callers see one
// array shape whichever decoder produced the value.
func asArray(value any) ([]any, bool) {
	switch typed := value.(type) {
	case []any:
		return typed, true
	case []string:
		array := make([]any, len(typed))
		for i, entry := range typed {
			array[i] = entry
		}
		return array, true
	}
	return nil, false
}

func asString(value any) (string, bool) {
	text, ok := value.(string)
	return text, ok
}

func asBool(value any) (bool, bool) {
	boolean, ok := value.(bool)
	return boolean, ok
}

// asInt64 accepts a JSON number and returns its integer value. An in-process
// caller such as PATCH /config passes the typed protocol field, so a Go
// integer is accepted as well.
func asInt64(value any) (int64, bool) {
	switch number := value.(type) {
	case json.Number:
		integer, err := number.Int64()
		return integer, err == nil
	case float64:
		return int64(number), number == float64(int64(number))
	case int:
		return int64(number), true
	case int64:
		return number, true
	}
	return 0, false
}

// asStringSlice accepts an array of strings.
func asStringSlice(value any) ([]string, bool) {
	array, ok := asArray(value)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(array))
	for _, entry := range array {
		text, ok := asString(entry)
		if !ok {
			return nil, false
		}
		out = append(out, text)
	}
	return out, true
}

// hasSubstitution reports whether text contains a global-only substitution
// form. Project config is literal-only, so any occurrence is rejected.
func hasSubstitution(text string) bool {
	return strings.Contains(text, "{env:") ||
		strings.Contains(text, "{file:") ||
		strings.Contains(text, "${")
}

// ParseDocument decodes one JSONC document into a generic tree. Definitions
// and other JSONC files outside configuration use it so the comment and
// trailing-comma rules stay in one place.
func ParseDocument(data []byte) (map[string]any, error) {
	return parseDocument(data)
}
