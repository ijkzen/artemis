package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// Pure byte-level JSON object member scanner for building a provider offset
// index and reading pin metadata without materializing rawModel maps or
// json.RawMessage copies. Full JSON syntax is verified separately by json.Valid
// where untrusted input is involved; this walker locates exact top-level
// member spans inside a JSON object.

var errNotObject = errors.New("catalog: JSON value is not an object")

func skipJSONSpace(data []byte, i int) int {
	for i < len(data) {
		switch data[i] {
		case ' ', '\t', '\n', '\r':
			i++
		default:
			return i
		}
	}
	return i
}

// scanJSONString returns the index just after the closing quote of the string
// literal starting at data[start] == '"'.
func scanJSONString(data []byte, start int) (int, error) {
	for i := start + 1; i < len(data); i++ {
		switch data[i] {
		case '\\':
			i++ // skip escaped byte
		case '"':
			return i + 1, nil
		}
	}
	return 0, fmt.Errorf("catalog: unterminated JSON string")
}

// unquoteJSONKey decodes one member key (including surrounding quotes) with a
// fast path for keys without backslash escapes.
func unquoteJSONKey(rawKey []byte) (string, error) {
	inner := rawKey[1 : len(rawKey)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		return string(inner), nil
	}
	var s string
	if err := json.Unmarshal(rawKey, &s); err != nil {
		return "", err
	}
	return s, nil
}

// skipJSONValueEnd returns the index just after the JSON value starting at
// data[start] (already past leading whitespace).
func skipJSONValueEnd(data []byte, start int) (int, error) {
	if start >= len(data) {
		return 0, fmt.Errorf("catalog: missing JSON value")
	}
	switch data[start] {
	case '"':
		return scanJSONString(data, start)
	case '{', '[':
		var buf [64]byte
		stack := buf[:0]
		stack = append(stack, data[start])
		for i := start + 1; i < len(data); i++ {
			switch data[i] {
			case '"':
				next, err := scanJSONString(data, i)
				if err != nil {
					return 0, err
				}
				i = next - 1
			case '{', '[':
				stack = append(stack, data[i])
			case '}', ']':
				if len(stack) == 0 {
					return 0, fmt.Errorf("catalog: mismatched JSON brackets")
				}
				top := stack[len(stack)-1]
				if (top == '{' && data[i] != '}') || (top == '[' && data[i] != ']') {
					return 0, fmt.Errorf("catalog: mismatched JSON brackets")
				}
				stack = stack[:len(stack)-1]
				if len(stack) == 0 {
					return i + 1, nil
				}
			}
		}
		return 0, fmt.Errorf("catalog: unterminated JSON composite value")
	default:
		i := start
		for i < len(data) {
			switch data[i] {
			case ',', '}', ']', ' ', '\t', '\n', '\r':
				return i, nil
			}
			i++
		}
		return i, nil
	}
}

// scanObjectMembersRaw iterates top-level members passing the raw quoted key
// slice (no allocation unless visit itself copies it). errStopWalk stops
// iteration cleanly and returns nil.
func scanObjectMembersRaw(data []byte, visit func(rawKey []byte, valStart, valEnd int) error) error {
	i := skipJSONSpace(data, 0)
	if i >= len(data) || data[i] != '{' {
		return errNotObject
	}
	i = skipJSONSpace(data, i+1)
	if i >= len(data) {
		return fmt.Errorf("catalog: truncated JSON object")
	}
	if data[i] == '}' {
		return nil
	}
	for i < len(data) {
		i = skipJSONSpace(data, i)
		if i >= len(data) || data[i] != '"' {
			return fmt.Errorf("catalog: expected JSON object key string")
		}
		keyEnd, err := scanJSONString(data, i)
		if err != nil {
			return err
		}
		rawKey := data[i:keyEnd]
		i = skipJSONSpace(data, keyEnd)
		if i >= len(data) || data[i] != ':' {
			return fmt.Errorf("catalog: expected ':' after JSON object key")
		}
		i = skipJSONSpace(data, i+1)
		valStart := i
		valEnd, err := skipJSONValueEnd(data, valStart)
		if err != nil {
			return err
		}
		if valEnd <= valStart {
			return fmt.Errorf("catalog: empty JSON value")
		}
		if err := visit(rawKey, valStart, valEnd); err != nil {
			if errors.Is(err, errStopWalk) {
				return nil
			}
			return err
		}
		i = skipJSONSpace(data, valEnd)
		if i >= len(data) {
			return fmt.Errorf("catalog: truncated JSON object after member")
		}
		if data[i] == ',' {
			i++
			continue
		}
		if data[i] == '}' {
			return nil
		}
		return fmt.Errorf("catalog: expected ',' or '}' after JSON member")
	}
	return fmt.Errorf("catalog: unterminated JSON object")
}

// scanObjectMembers is the string-key convenience wrapper of
// scanObjectMembersRaw. Offsets are relative to data.
func scanObjectMembers(data []byte, visit func(key string, valStart, valEnd int) error) error {
	return scanObjectMembersRaw(data, func(rawKey []byte, valStart, valEnd int) error {
		key, err := unquoteJSONKey(rawKey)
		if err != nil {
			return err
		}
		return visit(key, valStart, valEnd)
	})
}
