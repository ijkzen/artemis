package tool

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/ijkzen/artemis/protocol"
)

// maxOutputSchemaErrorBytes bounds the validator detail echoed back to the
// model in one tool error.
const maxOutputSchemaErrorBytes = 600

// outputSchemaOf returns the tool's declared non-empty JSON Schema, or nil.
func outputSchemaOf(tool Tool) json.RawMessage {
	provider, ok := tool.(OutputSchemaProvider)
	if !ok {
		return nil
	}
	raw := provider.OutputSchema()
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	return raw
}

// validateResultOutput enforces the V2 output contract before and after
// tool.execute.after hooks: declared schema requires Output, undeclared schema
// forbids Output, and present Output must satisfy the real JSON Schema.
func validateResultOutput(tool Tool, output json.RawMessage) *Failure {
	schemaRaw := outputSchemaOf(tool)
	hasSchema := len(schemaRaw) > 0
	trimmed := bytes.TrimSpace(output)
	hasOutput := len(trimmed) > 0
	if !hasSchema && hasOutput {
		return newFailure("tool_error", "Tool result declared output without an output schema.")
	}
	if hasSchema && !hasOutput {
		return newFailure("tool_error", "Tool did not return its declared output.")
	}
	if !hasSchema {
		return nil
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(schemaRaw, &schema); err != nil {
		return newFailure("tool_error", "Tool has an invalid output schema and cannot validate its output.")
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		return newFailure("tool_error", "Tool has an unresolvable output schema: "+boundOutputError(err.Error()))
	}
	var decoded any
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	if err := decoder.Decode(&decoded); err != nil {
		return newFailure("tool_error", "Tool returned a non-JSON value for its output schema.")
	}
	instance, err := outputValidationValue(decoded)
	if err != nil {
		return newFailure("tool_error", "Tool returned a non-JSON value for its output schema: "+boundOutputError(err.Error()))
	}
	if err := resolved.Validate(instance); err != nil {
		return newFailure("tool_error", "Tool returned an invalid value for its output schema: "+boundOutputError(err.Error()))
	}
	return nil
}

// outputValidationValue converts json.Number values into exact integer or
// float64 values because jsonschema treats json.Number as a string.
func outputValidationValue(value any) (any, error) {
	switch typed := value.(type) {
	case json.Number:
		if i, err := typed.Int64(); err == nil {
			return i, nil
		}
		if u, err := strconv.ParseUint(typed.String(), 10, 64); err == nil {
			return u, nil
		}
		f, err := typed.Float64()
		if err != nil {
			return nil, fmt.Errorf("number %s cannot be represented as a float64", typed)
		}
		return f, nil
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			converted, err := outputValidationValue(item)
			if err != nil {
				return nil, err
			}
			out[key] = converted
		}
		return out, nil
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			converted, err := outputValidationValue(item)
			if err != nil {
				return nil, err
			}
			out[i] = converted
		}
		return out, nil
	default:
		return value, nil
	}
}

// normalizeToolContent follows V2 normalizeContent: non-empty Content is kept
// verbatim; when Content is empty and Output is present, Output becomes one
// text part (strings unquoted, other JSON values compactly encoded).
func normalizeToolContent(content []protocol.ToolContentPart, output json.RawMessage) []protocol.ToolContentPart {
	if len(content) > 0 {
		return content
	}
	trimmed := bytes.TrimSpace(output)
	if len(trimmed) == 0 {
		return content
	}
	var text string
	if err := json.Unmarshal(trimmed, &text); err != nil {
		var compact bytes.Buffer
		if err := json.Compact(&compact, trimmed); err != nil {
			return content
		}
		text = compact.String()
	}
	return []protocol.ToolContentPart{{Type: "text", Text: text}}
}

func boundOutputError(message string) string {
	message = strings.TrimSpace(message)
	if len(message) <= maxOutputSchemaErrorBytes {
		return message
	}
	cut := maxOutputSchemaErrorBytes
	for cut > 0 && !utf8.RuneStart(message[cut]) {
		cut--
	}
	return message[:cut]
}
