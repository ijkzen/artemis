package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
)

// The JSONC member editor. It splices one member of a document while keeping
// every other byte — the comments around it included — where it was, so a
// hand-annotated configuration file never loses its notes. The provider
// editor writes through it.
//
// The editor works on spans of the raw bytes: it lexes and parses the
// document into a value tree that records where each member's key, value,
// and trailing comma sit, and replaces or removes exactly those spans. Each
// splice re-lexes the result, which keeps every step independent of the
// offsets the one before it shifted.

// EditJSONCMember replaces or inserts the member path names in the JSONC
// document data, preserving every byte outside the edited member: comments
// outside the edited subtree, its layout, and its key order all stay.
// Missing intermediate objects are created, and an empty or absent document
// starts a fresh one. value may be any JSON value.
func EditJSONCMember(data []byte, path []string, value any) ([]byte, error) {
	if len(path) == 0 {
		return nil, fmt.Errorf("jsonc: empty member path")
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return freshDocument(path, value), nil
	}
	// Walk the path, creating every missing intermediate object on the way.
	for depth := 0; depth < len(path)-1; depth++ {
		var err error
		if data, err = insertIfAbsent(data, path[:depth+1]); err != nil {
			return nil, err
		}
	}
	return setMember(data, path, value)
}

// RemoveJSONCMember deletes the member path names from the JSONC document
// data, preserving every other byte. A member that is not there changes
// nothing; an absent or empty document changes nothing.
func RemoveJSONCMember(data []byte, path []string) ([]byte, error) {
	if len(path) == 0 {
		return nil, fmt.Errorf("jsonc: empty member path")
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return data, nil
	}
	tokens, root, err := lexParse(data)
	if err != nil {
		return nil, err
	}
	member, ok := findMember(root, path)
	if !ok {
		return data, nil // nothing to remove
	}
	// The span covers the key through the value, plus the member's own
	// comma when one directly follows: a later member keeps its comma.
	start := tokens[member.keyTok].start
	end := member.value.end
	if next := nextSignificant(tokens, member.valueTok+1); next < len(tokens) &&
		tokens[next].kind == tokenPunct && tokens[next].value == "," {
		end = tokens[next].end
	}
	return replaceSpan(data, start, end, ""), nil
}

// insertIfAbsent inserts an empty object at path when nothing is there, so
// the next step can descend into it.
func insertIfAbsent(data []byte, path []string) ([]byte, error) {
	tokens, root, err := lexParse(data)
	if err != nil {
		return nil, err
	}
	if member, ok := findMember(root, path); ok {
		if !member.value.object {
			return nil, fmt.Errorf("jsonc: %s is not an object", jsoncPath(path))
		}
		return data, nil
	}
	return insertMember(data, tokens, root, path, map[string]any{})
}

// setMember replaces the member path names in data, whose ancestors exist,
// or inserts the member when nothing is there.
func setMember(data []byte, path []string, value any) ([]byte, error) {
	tokens, root, err := lexParse(data)
	if err != nil {
		return nil, err
	}
	member, ok := findMember(root, path)
	if ok {
		rendered, err := renderValue(data, member.value.start, value)
		if err != nil {
			return nil, err
		}
		return replaceSpan(data, member.value.start, member.value.end, rendered), nil
	}
	return insertMember(data, tokens, root, path, value)
}

// jsoncPath joins path segments for an error message.
func jsoncPath(path []string) string {
	out := ""
	for i, key := range path {
		if i > 0 {
			out += "."
		}
		out += key
	}
	return out
}

// freshDocument builds the nested objects path names carry and writes the
// leaf member, two-space indented.
func freshDocument(path []string, leaf any) []byte {
	root := map[string]any{}
	node := root
	for _, key := range path[:len(path)-1] {
		child := map[string]any{}
		node[key] = child
		node = child
	}
	node[path[len(path)-1]] = leaf
	data, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		// Marshal of a plain tree cannot fail.
		panic("jsonc: " + err.Error())
	}
	return append(data, '\n')
}

// jsoncTokenKind is one token's kind.
type jsoncTokenKind uint8

const (
	tokenPunct        jsoncTokenKind = iota // { } [ ] , :
	tokenString                             // "…"
	tokenNumber                             // -0.5e2
	tokenLiteral                            // true, false, null
	tokenSpace                              // a whitespace run
	tokenLineComment                        // // …
	tokenBlockComment                       // /* … */
)

// tokenJSONC is one lexed token with its byte span.
type tokenJSONC struct {
	kind       jsoncTokenKind
	start, end int
	value      string // the string decoded, the number raw, the literal raw, or the punctuation mark
}

// jsoncMember is one object member with the token indexes the edits splice.
type jsoncMember struct {
	key      string
	keyTok   int
	value    *jsoncNode
	valueTok int // the value's last token
	commaTok int // the trailing comma token, -1 when absent
}

// jsoncNode is one parsed value with its full byte span, interior comments
// and whitespace included.
type jsoncNode struct {
	start, end int
	startTok   int // the opening brace, or the scalar's only token
	endTok     int // the closing brace, or the scalar's only token
	object     bool
	members    []jsoncMember
}

// lexParse lexes and parses the document.
func lexParse(data []byte) ([]tokenJSONC, *jsoncNode, error) {
	tokens, err := lexJSONC(data)
	if err != nil {
		return nil, nil, err
	}
	root, err := parseJSONCTree(tokens)
	if err != nil {
		return nil, nil, err
	}
	if root == nil {
		return nil, nil, fmt.Errorf("jsonc: the document has no value")
	}
	return tokens, root, nil
}

// utf8BOM is the byte-order mark a JSONC document may open with; the
// loader accepts one, so the editor does too, keeping the bytes in place.
var utf8BOM = []byte{0xef, 0xbb, 0xbf}

// lexJSONC scans the document into tokens. Comments and whitespace are
// tokens, so the parser can skip them without losing their spans. A leading
// UTF-8 BOM is not a token: it stays where it is, untouched by any edit.
func lexJSONC(data []byte) ([]tokenJSONC, error) {
	var tokens []tokenJSONC
	i := 0
	if bytes.HasPrefix(data, utf8BOM) {
		i = len(utf8BOM)
	}
	for i < len(data) {
		c := data[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f':
			start := i
			for i < len(data) && (data[i] == ' ' || data[i] == '\t' || data[i] == '\r' || data[i] == '\n' || data[i] == '\f') {
				i++
			}
			tokens = append(tokens, tokenJSONC{kind: tokenSpace, start: start, end: i})
		case c == '/' && i+1 < len(data) && data[i+1] == '/':
			start := i
			i += 2
			for i < len(data) && data[i] != '\n' {
				i++
			}
			tokens = append(tokens, tokenJSONC{kind: tokenLineComment, start: start, end: i})
		case c == '/' && i+1 < len(data) && data[i+1] == '*':
			start := i
			i += 2
			for i+1 < len(data) && (data[i] != '*' || data[i+1] != '/') {
				i++
			}
			if i+1 >= len(data) {
				return nil, fmt.Errorf("jsonc: unterminated block comment")
			}
			i += 2
			tokens = append(tokens, tokenJSONC{kind: tokenBlockComment, start: start, end: i})
		case c == '"':
			start := i
			i++
			for i < len(data) && data[i] != '"' {
				if data[i] == '\\' && i+1 < len(data) {
					i++
				}
				i++
			}
			if i >= len(data) {
				return nil, fmt.Errorf("jsonc: unterminated string")
			}
			i++
			decoded, err := strconv.Unquote(string(data[start:i]))
			if err != nil {
				return nil, fmt.Errorf("jsonc: invalid string: %w", err)
			}
			tokens = append(tokens, tokenJSONC{kind: tokenString, start: start, end: i, value: decoded})
		case c == '-' || (c >= '0' && c <= '9'):
			start := i
			i++
			for i < len(data) && (data[i] == '-' || data[i] == '+' || data[i] == '.' ||
				(data[i] >= '0' && data[i] <= '9') || data[i] == 'e' || data[i] == 'E') {
				i++
			}
			raw := string(data[start:i])
			if _, err := strconv.ParseFloat(raw, 64); err != nil {
				return nil, fmt.Errorf("jsonc: invalid number %q", raw)
			}
			tokens = append(tokens, tokenJSONC{kind: tokenNumber, start: start, end: i, value: raw})
		case c == 't' || c == 'f' || c == 'n':
			start := i
			for i < len(data) && data[i] >= 'a' && data[i] <= 'z' {
				i++
			}
			raw := string(data[start:i])
			if raw != "true" && raw != "false" && raw != "null" {
				return nil, fmt.Errorf("jsonc: invalid literal %q", raw)
			}
			tokens = append(tokens, tokenJSONC{kind: tokenLiteral, start: start, end: i, value: raw})
		case c == '{' || c == '}' || c == '[' || c == ']' || c == ',' || c == ':':
			tokens = append(tokens, tokenJSONC{kind: tokenPunct, start: i, end: i + 1, value: string(c)})
			i++
		default:
			return nil, fmt.Errorf("jsonc: unexpected character %q", string(rune(c)))
		}
	}
	return tokens, nil
}

// jsoncParser walks the tokens into a value tree.
type jsoncParser struct {
	tokens []tokenJSONC
	i      int
}

// parseJSONCTree parses the document into a value tree. It records every
// member's key token, value node, and trailing comma, so the edits can
// splice precisely.
func parseJSONCTree(tokens []tokenJSONC) (*jsoncNode, error) {
	parser := &jsoncParser{tokens: tokens}
	node, err := parser.value()
	if err != nil {
		return nil, err
	}
	parser.skipInsignificant()
	if parser.i < len(tokens) {
		return nil, fmt.Errorf("jsonc: trailing content after the document")
	}
	return node, nil
}

func (p *jsoncParser) skipInsignificant() {
	for p.i < len(p.tokens) && (p.tokens[p.i].kind == tokenSpace ||
		p.tokens[p.i].kind == tokenLineComment || p.tokens[p.i].kind == tokenBlockComment) {
		p.i++
	}
}

// value parses one value: object, array, or scalar.
func (p *jsoncParser) value() (*jsoncNode, error) {
	p.skipInsignificant()
	if p.i >= len(p.tokens) {
		return nil, fmt.Errorf("jsonc: the document ends where a value was expected")
	}
	token := p.tokens[p.i]
	switch token.kind {
	case tokenPunct:
		switch token.value {
		case "{":
			return p.object()
		case "[":
			return p.array()
		default:
			return nil, fmt.Errorf("jsonc: unexpected %q", token.value)
		}
	case tokenString, tokenNumber, tokenLiteral:
		p.i++
		return &jsoncNode{start: token.start, end: token.end, startTok: p.i - 1, endTok: p.i - 1}, nil
	default:
		return nil, fmt.Errorf("jsonc: unexpected token at %d", token.start)
	}
}

// object parses one object with its members.
func (p *jsoncParser) object() (*jsoncNode, error) {
	open := p.tokens[p.i]
	node := &jsoncNode{start: open.start, startTok: p.i, object: true}
	p.i++
	for {
		p.skipInsignificant()
		if p.i >= len(p.tokens) {
			return nil, fmt.Errorf("jsonc: the object is not closed")
		}
		if p.tokens[p.i].kind == tokenPunct && p.tokens[p.i].value == "}" {
			node.end = p.tokens[p.i].end
			node.endTok = p.i
			p.i++
			return node, nil
		}
		keyIndex := p.i
		key := p.tokens[p.i]
		if key.kind != tokenString {
			return nil, fmt.Errorf("jsonc: a member's name must be a string")
		}
		p.i++
		p.skipInsignificant()
		if p.i >= len(p.tokens) || p.tokens[p.i].kind != tokenPunct || p.tokens[p.i].value != ":" {
			return nil, fmt.Errorf("jsonc: a member's name is not followed by a colon")
		}
		p.i++
		value, err := p.value()
		if err != nil {
			return nil, err
		}
		member := jsoncMember{
			key:      key.value,
			keyTok:   keyIndex,
			value:    value,
			valueTok: value.endTok,
			commaTok: -1,
		}
		p.skipInsignificant()
		if p.i < len(p.tokens) && p.tokens[p.i].kind == tokenPunct && p.tokens[p.i].value == "," {
			member.commaTok = p.i
			p.i++
		}
		node.members = append(node.members, member)
	}
}

// array parses one array. Its items are kept only for their spans.
func (p *jsoncParser) array() (*jsoncNode, error) {
	open := p.tokens[p.i]
	node := &jsoncNode{start: open.start, startTok: p.i}
	p.i++
	for {
		p.skipInsignificant()
		if p.i >= len(p.tokens) {
			return nil, fmt.Errorf("jsonc: the array is not closed")
		}
		if p.tokens[p.i].kind == tokenPunct && p.tokens[p.i].value == "]" {
			node.end = p.tokens[p.i].end
			node.endTok = p.i
			p.i++
			return node, nil
		}
		if _, err := p.value(); err != nil {
			return nil, err
		}
		p.skipInsignificant()
		if p.i < len(p.tokens) && p.tokens[p.i].kind == tokenPunct && p.tokens[p.i].value == "," {
			p.i++
		}
	}
}

// nodeMember finds one object's member by key.
func nodeMember(node *jsoncNode, key string) (jsoncMember, bool) {
	for _, member := range node.members {
		if member.key == key {
			return member, true
		}
	}
	return jsoncMember{}, false
}

// findMember walks path from the root and returns the last member. Every
// ancestor must exist and be an object.
func findMember(root *jsoncNode, path []string) (jsoncMember, bool) {
	if len(path) == 0 {
		return jsoncMember{}, false
	}
	node := root
	for _, key := range path[:len(path)-1] {
		if !node.object {
			return jsoncMember{}, false
		}
		member, ok := nodeMember(node, key)
		if !ok {
			return jsoncMember{}, false
		}
		node = member.value
	}
	if !node.object {
		return jsoncMember{}, false
	}
	return nodeMember(node, path[len(path)-1])
}

// nextSignificant returns the next token that is not whitespace or a
// comment, or len(tokens).
func nextSignificant(tokens []tokenJSONC, from int) int {
	for i := from; i < len(tokens); i++ {
		switch tokens[i].kind {
		case tokenSpace, tokenLineComment, tokenBlockComment:
			continue
		}
		return i
	}
	return len(tokens)
}

// replaceSpan replaces data[start:end] with text.
func replaceSpan(data []byte, start, end int, text string) []byte {
	out := make([]byte, 0, len(data)+len(text))
	out = append(out, data[:start]...)
	out = append(out, text...)
	out = append(out, data[end:]...)
	return out
}

// renderValue writes value at the line indentation of at: two-space steps
// under it, compact where the document has no newline after at.
func renderValue(data []byte, at int, value any) (string, error) {
	if !bytes.Contains(data[at:], []byte("\n")) {
		compact, err := json.Marshal(value)
		if err != nil {
			return "", fmt.Errorf("jsonc: encode value: %w", err)
		}
		return string(compact), nil
	}
	body, err := json.MarshalIndent(value, lineIndent(data, at), "  ")
	if err != nil {
		return "", fmt.Errorf("jsonc: encode value: %w", err)
	}
	return string(body), nil
}

// lineIndent is the leading whitespace of the line containing position.
func lineIndent(data []byte, at int) string {
	lineStart := 0
	for i := at - 1; i >= 0; i-- {
		if data[i] == '\n' {
			lineStart = i + 1
			break
		}
	}
	indent := make([]byte, 0, 16)
	for i := lineStart; i < len(data) && i < at; i++ {
		if data[i] != ' ' && data[i] != '\t' {
			break
		}
		indent = append(indent, data[i])
	}
	return string(indent)
}

// insertMember adds one member named the path's last key, with value,
// before the target object's closing brace, on its own line when the object
// spans lines and inline when it does not. The previous member gains its
// comma when it lacks one. A comma splice re-lexes before the member is
// placed, so each step starts from fresh spans.
func insertMember(data []byte, tokens []tokenJSONC, root *jsoncNode, path []string, value any) ([]byte, error) {
	node := root
	for _, key := range path[:len(path)-1] {
		if !node.object {
			return nil, fmt.Errorf("jsonc: %s is not an object", jsoncPath(path))
		}
		member, ok := nodeMember(node, key)
		if !ok {
			return nil, fmt.Errorf("jsonc: %s is not there", jsoncPath(path))
		}
		node = member.value
	}
	if !node.object {
		return nil, fmt.Errorf("jsonc: %s is not an object", jsoncPath(path))
	}
	rendered, err := renderValue(data, node.start, value)
	if err != nil {
		return nil, err
	}
	keyText := strconv.Quote(path[len(path)-1])
	closing := tokens[node.endTok]
	if !bytes.Contains(data[node.start:node.end], []byte("\n")) {
		// Inline: {"a": 1} gains "b": 2 as {"a": 1, "b": 2}.
		text := keyText + ": " + rendered
		if len(node.members) > 0 {
			last := node.members[len(node.members)-1]
			if last.commaTok < 0 {
				// Add the comma, then re-lex and place the member after it.
				data = replaceSpan(data, tokens[last.valueTok].end, tokens[last.valueTok].end, ",")
				last, err = reFindLast(data, node.start)
				if err != nil {
					return nil, err
				}
				reTokens, _, err := lexParse(data)
				if err != nil {
					return nil, err
				}
				return replaceSpan(data, reTokens[last.commaTok].end, reTokens[last.commaTok].end, " "+text), nil
			}
			text = " " + text
		}
		return replaceSpan(data, closing.start, closing.start, text), nil
	}
	indent := lineIndent(data, tokens[node.startTok].start)
	text := keyText + ": " + rendered + "\n"
	if len(node.members) > 0 {
		last := node.members[len(node.members)-1]
		if last.commaTok >= 0 {
			// Right after the existing comma, before any comment that
			// dangles before the closing brace.
			return replaceSpan(data, tokens[last.commaTok].end, tokens[last.commaTok].end, "\n"+indent+text), nil
		}
		// Add the comma to the previous member, then place the member.
		data = replaceSpan(data, tokens[last.valueTok].end, tokens[last.valueTok].end, ",")
		last, err = reFindLast(data, node.start)
		if err != nil {
			return nil, err
		}
		tokens, _, err = lexParse(data)
		if err != nil {
			return nil, err
		}
		return replaceSpan(data, tokens[last.commaTok].end, tokens[last.commaTok].end, "\n"+indent+text), nil
	}
	// The object is empty: the member joins the brace's own line.
	return replaceSpan(data, closing.start, closing.start, "\n"+indent+text+indent), nil
}

// reFindLast lexes data again and returns the last member of the object
// whose span starts at parentStart — the object an insertion is adding to.
// Its start position does not move under a splice that starts at or after
// it.
func reFindLast(data []byte, parentStart int) (jsoncMember, error) {
	_, root, err := lexParse(data)
	if err != nil {
		return jsoncMember{}, err
	}
	node := findNodeAt(root, parentStart)
	if node == nil {
		return jsoncMember{}, fmt.Errorf("jsonc: the document changed shape under the edit")
	}
	if len(node.members) == 0 {
		return jsoncMember{}, fmt.Errorf("jsonc: the object has no members")
	}
	return node.members[len(node.members)-1], nil
}

// findNodeAt walks the tree for the node whose span starts at start.
func findNodeAt(node *jsoncNode, start int) *jsoncNode {
	if node.start == start {
		return node
	}
	for _, member := range node.members {
		if found := findNodeAt(member.value, start); found != nil {
			return found
		}
	}
	return nil
}
