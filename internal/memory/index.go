package memory

import (
	"path/filepath"
	"regexp"
	"strings"
)

type indexEntry struct {
	Raw    string
	Prefix string
	Title  string
	File   string
	Hook   string
}

var (
	windowsDriveRe   = regexp.MustCompile(`^[a-zA-Z]:`)
	indexLinePattern = regexp.MustCompile(`^(\s*[-*]\s+)\[([^\]]*)\]\(`)
	dashPrefixRe     = regexp.MustCompile(`^\s*(?:[—–-]+\s*)?`)
)

func parseIndexEntry(line string) (indexEntry, bool) {
	m := indexLinePattern.FindStringSubmatchIndex(line)
	if m == nil {
		return indexEntry{}, false
	}
	dest, end, ok := readLinkDestination(line, m[1])
	if !ok {
		return indexEntry{}, false
	}
	if !strings.HasSuffix(dest, ".md") || schemePrefixRe.MatchString(dest) {
		return indexEntry{}, false
	}
	return indexEntry{
		Raw:    line,
		Prefix: line[m[2]:m[3]],
		Title:  line[m[4]:m[5]],
		File:   normalizeRelSlashes(dest),
		Hook:   strings.TrimSpace(dashPrefixRe.ReplaceAllString(line[end:], "")),
	}, true
}

var schemePrefixRe = regexp.MustCompile(`^[a-z]+://`)

func readLinkDestination(s string, start int) (string, int, bool) {
	if start >= len(s) {
		return "", 0, false
	}
	if s[start] == '<' {
		end := strings.IndexByte(s[start+1:], '>')
		if end < 0 {
			return "", 0, false
		}
		closeIdx := start + 1 + end
		if closeIdx+1 >= len(s) || s[closeIdx+1] != ')' {
			return "", 0, false
		}
		return decodeAngleDestination(s[start+1 : closeIdx]), closeIdx + 2, true
	}
	depth := 0
	for i := start; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			if depth == 0 {
				return strings.TrimSpace(s[start:i]), i + 1, true
			}
			depth--
		}
	}
	return "", 0, false
}

var angleEscapes = []struct{ from, to string }{
	{"%", "%25"}, {"<", "%3C"}, {">", "%3E"}, {"\n", "%0A"}, {"\r", "%0D"},
}

func encodeAngleDestination(s string) string {
	for _, p := range angleEscapes {
		s = strings.ReplaceAll(s, p.from, p.to)
	}
	return s
}

func decodeAngleDestination(s string) string {
	for i := len(angleEscapes) - 1; i >= 0; i-- {
		s = strings.ReplaceAll(s, angleEscapes[i].to, angleEscapes[i].from)
	}
	return s
}

func normalizeRelSlashes(s string) string {
	s = filepath.ToSlash(s)
	for strings.HasPrefix(s, "./") {
		s = strings.TrimPrefix(s, "./")
	}
	return s
}

func projectIndexLine(file, title, desc string) string {
	t := cleanIndexTitle(title)
	if t == "" {
		t = cleanIndexTitle(stemOf(file))
	}
	if t == "" {
		t = "memory"
	}
	dest := file
	if strings.ContainsAny(file, " \t\r\n()<>") || strings.IndexFunc(file, isUnicodeSpace) >= 0 {
		dest = "<" + encodeAngleDestination(file) + ">"
	}
	return "- [" + t + "](" + dest + ") — " + collapseAllWhitespace(desc)
}

func isUnicodeSpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\u00a0'
}

func cleanIndexTitle(s string) string {
	s = strings.NewReplacer("[", " ", "]", " ", "\r", " ", "\n", " ").Replace(s)
	return collapseAllWhitespace(s)
}

func stemOf(rel string) string {
	base := filepath.Base(rel)
	return strings.TrimSuffix(base, ".md")
}

func collapseAllWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

type indexItem struct {
	file  string
	title string
	desc  string
}

type projOptions struct {
	removeMissing bool
	relocateNotes bool
}

type projectionResult struct {
	content string
	changes []IndexChange
	notes   []string
}

var (
	structuralHeadingRe = regexp.MustCompile(`^\s*(?:#{1,6}(?:\s|$)|(?:-{3,}|\*{3,}|_{3,})\s*$)`)
	bulletLineRe        = regexp.MustCompile(`^\s*[-*+]\s+`)
)

func isStructuralIndexLine(line string) bool {
	t := strings.TrimSpace(line)
	return t == "" || structuralHeadingRe.MatchString(line) || strings.HasPrefix(t, "<!--")
}

func isContainedTarget(target string) bool {
	return !strings.HasPrefix(target, "/") && !strings.HasPrefix(target, "../") &&
		target != ".." && !windowsDriveRe.MatchString(target)
}

// applyIndexProjection ports ZCode N1t: preserves structure/comments/order and
// existing titles, updates hooks, dedupes, and collects non-entry notes.
func applyIndexProjection(existing string, items []indexItem, opts projOptions) projectionResult {
	byFile := make(map[string]indexItem, len(items))
	var order []string
	for _, it := range items {
		if _, seen := byFile[it.file]; !seen {
			order = append(order, it.file)
		}
		byFile[it.file] = it
	}
	sortedKeys := append([]string(nil), order...)
	// Longer keys first for loose pointer matching.
	for i := 0; i < len(sortedKeys); i++ {
		for j := i + 1; j < len(sortedKeys); j++ {
			if len(sortedKeys[j]) > len(sortedKeys[i]) {
				sortedKeys[i], sortedKeys[j] = sortedKeys[j], sortedKeys[i]
			}
		}
	}

	var outLines []string
	var changes []IndexChange
	var looseNotes []string
	seen := map[string]bool{}
	lineCountWritten := 0
	inComment := false

	emitEntry := func(file, title, oldLine string) {
		it := byFile[file]
		usedTitle := strings.TrimSpace(title)
		if usedTitle == "" {
			usedTitle = it.title
		}
		newLine := projectIndexLine(file, usedTitle, it.desc)
		seen[file] = true
		outLines = append(outLines, newLine)
		lineCountWritten++
		if newLine != oldLine {
			changes = append(changes, IndexChange{Kind: "updated", File: file, OldLine: oldLine, NewLine: newLine})
		}
	}

	lines := strings.Split(existing, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	fmEnd := -1
	if len(lines) > 0 && strings.TrimPrefix(lines[0], "\uFEFF") == "---" {
		for i := 1; i < len(lines); i++ {
			if lines[i] == "---" {
				fmEnd = i
				break
			}
		}
	}
	startIdx := 0
	if fmEnd >= 0 {
		outLines = append(outLines, lines[:fmEnd+1]...)
		startIdx = fmEnd + 1
	}

	for idx := startIdx; idx < len(lines); idx++ {
		line := lines[idx]
		if inComment {
			outLines = append(outLines, line)
			if strings.Contains(line, "-->") {
				inComment = false
			}
			continue
		}
		if entry, ok := parseIndexEntry(line); ok && hasItem(byFile, entry.File) {
			if seen[entry.File] {
				changes = append(changes, IndexChange{Kind: "removed", File: entry.File, OldLine: line})
				continue
			}
			emitEntry(entry.File, entry.Title, line)
			continue
		}
		if entry, ok := parseIndexEntry(line); ok && isContainedTarget(entry.File) {
			if opts.removeMissing {
				changes = append(changes, IndexChange{Kind: "removed", File: entry.File, OldLine: line})
			} else {
				outLines = append(outLines, line)
				lineCountWritten++
			}
			continue
		}
		if _, isEntry := parseIndexEntry(line); !isEntry && isStructuralIndexLine(line) {
			outLines = append(outLines, line)
			if strings.Contains(line, "<!--") && !strings.Contains(line[strings.LastIndex(line, "<!--"):], "-->") &&
				containsCommentClose(lines[idx+1:]) {
				inComment = true
			}
			continue
		}
		if !opts.relocateNotes {
			outLines = append(outLines, line)
			lineCountWritten++
			continue
		}
		if match := loosePointerFile(line, sortedKeys); match != "" {
			emitEntry(match, "", line)
		} else {
			looseNotes = append(looseNotes, line)
		}
	}

	for _, f := range order {
		if seen[f] {
			continue
		}
		it := byFile[f]
		seen[f] = true
		newLine := projectIndexLine(f, it.title, it.desc)
		outLines = append(outLines, newLine)
		lineCountWritten++
		changes = append(changes, IndexChange{Kind: "added", File: f, NewLine: newLine})
	}

	res := projectionResult{content: existing, changes: changes, notes: looseNotes}
	if len(changes) == 0 && len(looseNotes) == 0 {
		return res
	}
	joined := ""
	if lineCountWritten > 0 {
		joined = strings.Join(outLines, "\n") + "\n"
	}
	res.content = joined
	return res
}

func hasItem(m map[string]indexItem, key string) bool { _, ok := m[key]; return ok }

func containsCommentClose(lines []string) bool {
	for _, l := range lines {
		if strings.Contains(l, "-->") {
			return true
		}
	}
	return false
}

// loosePointerFile mirrors ZCode cec for bullets mentioning a known filename.
func loosePointerFile(line string, keys []string) string {
	bm := bulletLineRe.FindStringIndex(line)
	if bm == nil {
		return ""
	}
	rest := line[bm[1]:]
	for _, key := range keys {
		if !strings.HasPrefix(rest, key) {
			continue
		}
		after := strings.TrimLeft(rest[len(key):], " \t")
		if after == "" || strings.HasPrefix(after, ":") || strings.HasPrefix(after, "：") ||
			strings.HasPrefix(after, "—") || strings.HasPrefix(after, "–") || strings.HasPrefix(after, "-") {
			return key
		}
	}
	return ""
}
