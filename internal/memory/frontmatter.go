package memory

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/go-faster/yaml"
)

var dateOnlyPattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

type frontmatterInfo struct {
	YAMLProblem    string
	Name           string
	Description    string
	HasDescription bool
	Type           string
	Updated        string
}

// fmSpan locates frontmatter byte ranges in the original string so stamping can
// splice a re-marshaled YAML body without touching the body or delimiter bytes.
type fmSpan struct {
	openEnd    int // byte index just after the opening "---\n" line
	closeStart int
	closeEnd   int // byte index just after the closing "---\n" line
	hasFM      bool
	closed     bool
	eol        string
}

func scanFrontmatter(content string) fmSpan {
	rest := strings.TrimPrefix(content, "\uFEFF")
	base := len(content) - len(rest)
	eol := "\n"
	if idx := strings.IndexByte(rest, '\n'); idx >= 0 && idx > 0 && rest[idx-1] == '\r' {
		eol = "\r\n"
	}
	firstEnd := strings.IndexByte(rest, '\n')
	firstLine := rest
	next := len(rest) + base
	if firstEnd >= 0 {
		firstLine = strings.TrimSuffix(rest[:firstEnd], "\r")
		next = base + firstEnd + 1
	}
	if firstLine != "---" {
		return fmSpan{}
	}
	s := fmSpan{hasFM: true, eol: eol, openEnd: next, closeStart: -1}
	pos := next
	for pos <= len(content) {
		if pos == len(content) {
			// Empty last line only occurs after trailing newline; no marker there.
			break
		}
		nl := strings.IndexByte(content[pos:], '\n')
		var line string
		var lineNext int
		if nl < 0 {
			line = strings.TrimSuffix(content[pos:], "\r")
			lineNext = len(content)
		} else {
			line = strings.TrimSuffix(content[pos:pos+nl], "\r")
			lineNext = pos + nl + 1
		}
		if line == "---" {
			s.closeStart = pos
			s.closeEnd = lineNext
			s.closed = true
			return s
		}
		if nl < 0 {
			break
		}
		pos = lineNext
	}
	return s
}

func (s fmSpan) yamlBytes(content string) []byte {
	if !s.closed {
		return nil
	}
	raw := strings.TrimRight(content[s.openEnd:s.closeStart], "\r\n")
	return []byte(raw)
}

func validTypes(t string) bool {
	switch t {
	case "user", "feedback", "project", "reference":
		return true
	default:
		return false
	}
}

func mapStringMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func stringField(m map[string]any, key string) (string, bool) {
	if m == nil {
		return "", false
	}
	v, ok := m[key]
	if !ok || v == nil {
		return "", false
	}
	s, ok := v.(string)
	return s, ok && s != ""
}

func validDateValue(v any) string {
	switch d := v.(type) {
	case time.Time:
		return d.UTC().Format("2006-01-02")
	case string:
		if dateOnlyPattern.MatchString(d) {
			return d
		}
	}
	return ""
}

func parseFrontmatter(content string) frontmatterInfo {
	s := scanFrontmatter(content)
	if !s.hasFM {
		return frontmatterInfo{}
	}
	if !s.closed {
		return frontmatterInfo{YAMLProblem: "the frontmatter has no closing --- line"}
	}
	data := s.yamlBytes(content)
	var decoded any
	if err := yaml.Unmarshal(data, &decoded); err != nil {
		msg := strings.TrimSpace(strings.SplitN(err.Error(), "\n", 2)[0])
		return frontmatterInfo{YAMLProblem: msg}
	}
	m := mapStringMap(decoded)
	if m == nil {
		return frontmatterInfo{}
	}
	meta := mapStringMap(m["metadata"])
	name, _ := stringField(m, "name")
	desc, hasDesc := stringField(m, "description")
	if hasDesc {
		desc = restoreDescriptionCut(desc, data)
	}
	tRaw := any(nil)
	if meta != nil {
		tRaw = meta["type"]
	}
	if tRaw == nil {
		tRaw = m["type"]
	}
	typ, _ := tRaw.(string)
	if !validTypes(typ) {
		typ = ""
	}
	var updated string
	if meta != nil {
		updated = validDateValue(meta["updated"])
	}
	return frontmatterInfo{
		Name:           name,
		Description:    desc,
		HasDescription: hasDesc && desc != "",
		Type:           typ,
		Updated:        updated,
	}
}

// restoreDescriptionCut mirrors ZCode zoc: an unquoted `description: text # note`
// parses as `text` because YAML treats ` #` as a comment, so restore the raw text
// so the `#` portion stays in the index hook.
func restoreDescriptionCut(parsed string, yamlBytes []byte) string {
	if parsed == "" {
		return parsed
	}
	for _, line := range strings.Split(string(yamlBytes), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if !strings.HasPrefix(line, "description:") || len(line) <= len("description:") {
			continue
		}
		afterColon := line[len("description:"):]
		if len(afterColon) == 0 || (afterColon[0] != ' ' && afterColon[0] != '\t') {
			continue
		}
		raw := strings.TrimRight(afterColon, " \t")
		raw = strings.TrimLeft(raw, " \t")
		if raw == "" || strings.ContainsRune(`"'|>&!`, rune(raw[0])) || !strings.HasPrefix(raw, parsed) {
			return parsed
		}
		rest := raw[len(parsed):]
		i := 0
		for i < len(rest) && (rest[i] == ' ' || rest[i] == '\t') {
			i++
		}
		if i > 0 && i < len(rest) && rest[i] == '#' {
			return raw
		}
		return parsed
	}
	return parsed
}

func formatLocalDate(t time.Time) string {
	return fmt.Sprintf("%04d-%02d-%02d", t.Year(), t.Month(), t.Day())
}

// stampMetadata updates node_type, originSessionId, and local created/updated
// using a YAML node tree so comments, key order, and extra keys are preserved.
func stampMetadata(content string, prevContent *string, sessionID string, now time.Time) (string, bool) {
	s := scanFrontmatter(content)
	if !s.hasFM || !s.closed {
		return content, false
	}
	var doc yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(s.yamlBytes(content)))
	if err := dec.Decode(&doc); err != nil || len(doc.Content) == 0 {
		return content, false
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return content, false
	}

	findKey := func(m *yaml.Node, key string) int {
		for i := 0; i+1 < len(m.Content); i += 2 {
			if m.Content[i].Value == key {
				return i
			}
		}
		return -1
	}
	setStringPair := func(m *yaml.Node, key, val string) bool {
		idx := findKey(m, key)
		if idx >= 0 {
			n := m.Content[idx+1]
			if n.Kind == yaml.ScalarNode && n.Tag == "!!str" && n.Value == val {
				return false
			}
			m.Content[idx+1] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: val}
			return true
		}
		m.Content = append(m.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: val},
		)
		return true
	}

	changed := false
	metaIdx := findKey(root, "metadata")
	var meta *yaml.Node
	if metaIdx < 0 {
		meta = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		root.Content = append(root.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "metadata"}, meta)
		changed = true
	} else {
		meta = root.Content[metaIdx+1]
		if meta.Kind != yaml.MappingNode {
			// ZCode leaves non-map metadata untouched rather than rewriting it.
			return content, false
		}
	}

	originIdx := findKey(meta, "originSessionId")
	originMissing := true
	if originIdx >= 0 {
		n := meta.Content[originIdx+1]
		originMissing = n.Kind != yaml.ScalarNode || n.Tag != "!!str" || n.Value == ""
	}
	if originMissing {
		if ntIdx := findKey(meta, "node_type"); ntIdx >= 0 {
			meta.Content = append(meta.Content[:ntIdx], meta.Content[ntIdx+2:]...)
		}
		meta.Content = append([]*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "node_type"},
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "memory"},
		}, meta.Content...)
		changed = true
		changed = setStringPair(meta, "originSessionId", sessionID) || changed
	}

	// Date semantics from ZCode NRt/KGo.
	nowDate := formatLocalDate(now)
	createdVal := nowDate
	updatedVal := nowDate
	if prevContent != nil {
		// Read previous raw node tree to distinguish valid existing created/updated.
		prevCreated, prevUpdated := "", ""
		if ps := scanFrontmatter(*prevContent); ps.hasFM && ps.closed {
			var pdoc yaml.Node
			if err := yaml.NewDecoder(bytes.NewReader(ps.yamlBytes(*prevContent))).Decode(&pdoc); err == nil && len(pdoc.Content) > 0 {
				proot := pdoc.Content[0]
				for i := 0; i+1 < len(proot.Content); i += 2 {
					if proot.Content[i].Value == "metadata" && proot.Content[i+1].Kind == yaml.MappingNode {
						pm := proot.Content[i+1]
						for j := 0; j+1 < len(pm.Content); j += 2 {
							if pm.Content[j].Value == "created" {
								prevCreated = validDateNode(pm.Content[j+1])
							}
							if pm.Content[j].Value == "updated" {
								prevUpdated = validDateNode(pm.Content[j+1])
							}
						}
					}
				}
			}
		}
		createdVal = prevCreated // "" deletes a stray created, matching KGo(…, undefined)
		prevFingerprint := contentFingerprint(*prevContent)
		curFingerprint := contentFingerprint(content)
		if prevFingerprint != curFingerprint {
			updatedVal = nowDate
		} else {
			updatedVal = prevUpdated
		}
	}

	setDate := func(key, want string) {
		idx := findKey(meta, key)
		if want == "" {
			if idx >= 0 {
				meta.Content = append(meta.Content[:idx], meta.Content[idx+2:]...)
				changed = true
			}
			return
		}
		if idx >= 0 {
			n := meta.Content[idx+1]
			if n.Kind == yaml.ScalarNode && n.Value == want && (n.Tag == "!!str" || n.Tag == "!!timestamp") {
				return
			}
			meta.Content[idx+1] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: want}
			changed = true
			return
		}
		meta.Content = append(meta.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: want})
		changed = true
	}
	setDate("created", createdVal)
	setDate("updated", updatedVal)

	if !changed {
		return content, false
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(root); err != nil {
		_ = enc.Close()
		return content, false
	}
	if err := enc.Close(); err != nil {
		return content, false
	}
	encoded := buf.Bytes()
	yamlBody := strings.TrimRight(string(encoded), "\n")
	if s.eol != "\n" {
		yamlBody = strings.ReplaceAll(yamlBody, "\n", s.eol)
	}
	out := content[:s.openEnd] + yamlBody + s.eol + content[s.closeStart:]
	if out == content {
		return content, false
	}
	return out, true
}

func validDateNode(n *yaml.Node) string {
	if n == nil {
		return ""
	}
	if n.Tag == "!!timestamp" {
		if t, err := time.Parse("2006-01-02", n.Value); err == nil {
			return t.Format("2006-01-02")
		}
	}
	return validDateValue(n.Value)
}
