package memory

import (
	"strings"
	"time"
	"unicode"
)

const (
	currentMarker = "[Current Memory]"
	historyMarker = "[Memory History]"
	retiredTag    = "[retired]"
	retiredPrefix = "- [retired] "
)

// RejectError is a structured memory write rejection. Code is the model-facing
// tool failure Type ("memory_write_rejected" or "memory_secret_rejected").
type RejectError struct {
	Code    string
	Message string
}

func (e *RejectError) Error() string { return e.Code + ": " + e.Message }

// PreparedFact describes a fact file content accepted for writing.
type PreparedFact struct {
	Content             string
	RelativePath        string
	Description         string
	HasDescription      bool
	WrappedNewFile      bool
	ConvertedFromLegacy bool
}

// IsGateRejectCode reports whether a tool failure code came from a memory gate
// rejection rather than an ordinary write attempt (used by extraction skip).
func IsGateRejectCode(code string) bool {
	return code == "memory_write_rejected" || code == "memory_secret_rejected"
}

// BodyOf strips BOM and optional frontmatter and returns trimmed body text.
func BodyOf(content string) string {
	t := strings.ReplaceAll(strings.TrimPrefix(content, "\uFEFF"), "\r\n", "\n")
	lines := strings.Split(t, "\n")
	if len(lines) > 0 && lines[0] == "---" {
		for i := 1; i < len(lines); i++ {
			if lines[i] == "---" {
				return strings.TrimSpace(strings.Join(lines[i+1:], "\n"))
			}
		}
	}
	return strings.TrimSpace(t)
}

func bodyLines(content string) []string {
	t := strings.ReplaceAll(strings.TrimPrefix(content, "\uFEFF"), "\r\n", "\n")
	lines := strings.Split(t, "\n")
	if len(lines) > 0 && lines[0] == "---" {
		for i := 1; i < len(lines); i++ {
			if lines[i] == "---" {
				return lines[i+1:]
			}
		}
	}
	return lines
}

func splitBodySections(body string) (current string, historyLines []string, ok bool) {
	lines := strings.Split(body, "\n")
	curIdx, histIdx := -1, -1
	for i, l := range lines {
		trim := strings.TrimSpace(l)
		if curIdx < 0 && trim == currentMarker {
			curIdx = i
		}
		if histIdx < 0 && trim == historyMarker {
			histIdx = i
		}
	}
	if curIdx < 0 || histIdx < 0 || histIdx < curIdx {
		return "", nil, false
	}
	current = strings.TrimSpace(strings.Join(lines[curIdx+1:histIdx], "\n"))
	for _, l := range lines[histIdx+1:] {
		if strings.TrimSpace(l) != "" {
			historyLines = append(historyLines, l)
		}
	}
	return current, historyLines, true
}

// IsLegacyBody reports whether the body contains neither section marker line.
func IsLegacyBody(content string) bool {
	for _, l := range bodyLines(content) {
		t := strings.TrimSpace(l)
		if t == currentMarker || t == historyMarker {
			return false
		}
	}
	return true
}

func preferredEOL(content string) string {
	if strings.Contains(content, "\r\n") {
		return "\r\n"
	}
	return "\n"
}

func wrapLegacyBody(content string) string {
	t := strings.ReplaceAll(strings.TrimPrefix(content, "\uFEFF"), "\r\n", "\n")
	lines := strings.Split(t, "\n")
	fmEnd := -1
	if len(lines) > 0 && lines[0] == "---" {
		for i := 1; i < len(lines); i++ {
			if lines[i] == "---" {
				fmEnd = i
				break
			}
		}
	}
	var fmLines, restLines []string
	if fmEnd < 0 {
		restLines = lines
	} else {
		fmLines = lines[:fmEnd+1]
		restLines = lines[fmEnd+1:]
	}
	body := strings.TrimSpace(strings.Join(restLines, "\n"))
	if body == "" {
		return content
	}
	eol := preferredEOL(content)
	out := append([]string{}, fmLines...)
	out = append(out, currentMarker)
	out = append(out, strings.Split(body, "\n")...)
	out = append(out, "", historyMarker, "")
	return strings.Join(out, eol)
}

func normalizeBody(content string) string {
	lines := strings.Split(bodyLinesNormalized(content), "\n")
	firstNonEmpty := ""
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			firstNonEmpty = strings.TrimSpace(l)
			break
		}
	}
	hasHistory := false
	currentCount := 0
	for _, l := range lines {
		switch strings.TrimSpace(l) {
		case historyMarker:
			hasHistory = true
		case currentMarker:
			currentCount++
		}
	}
	if firstNonEmpty != currentMarker || hasHistory || currentCount != 1 || strings.Contains(content, retiredTag) {
		return content
	}
	trimmed := strings.TrimRight(content, " \t\r\n")
	eol := preferredEOL(content)
	return trimmed + eol + eol + historyMarker + eol
}

func bodyLinesNormalized(content string) string {
	return strings.ReplaceAll(strings.TrimPrefix(content, "\uFEFF"), "\r\n", "\n")
}

// CheckBodyFormat returns "" when valid or the specific reason string.
func CheckBodyFormat(content, description string) string {
	body := BodyOf(content)
	lines := strings.Split(body, "\n")
	firstNonEmpty := ""
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			firstNonEmpty = strings.TrimSpace(l)
			break
		}
	}
	if firstNonEmpty != currentMarker {
		return "the body must start with the line [Current Memory], followed by the current rule"
	}
	currentCount, historyCount := 0, 0
	for _, l := range lines {
		switch strings.TrimSpace(l) {
		case currentMarker:
			currentCount++
		case historyMarker:
			historyCount++
		}
	}
	if currentCount != 1 || historyCount != 1 {
		return "the body must contain exactly one [Current Memory] section followed by exactly one [Memory History] section"
	}
	current, historyLines, ok := splitBodySections(body)
	if !ok {
		return "the body must contain exactly one [Current Memory] section followed by exactly one [Memory History] section"
	}
	if current == "" {
		return "[Current Memory] is empty; write the current rule under it"
	}
	for _, l := range historyLines {
		t := strings.TrimLeftFunc(l, unicode.IsSpace)
		if !strings.HasPrefix(t, retiredPrefix) || strings.TrimSpace(t[len(retiredPrefix):]) == "" {
			return "every line under [Memory History] must start with `- [retired] ` followed by the old rule"
		}
	}
	if strings.Contains(current, retiredTag) || strings.Contains(description, retiredTag) {
		return "`[retired]` belongs only under [Memory History]; remove it from [Current Memory] and description"
	}
	return ""
}

func contentFingerprint(content string) string {
	fm := parseFrontmatter(content)
	body := BodyOf(content)
	if c, _, ok := splitBodySections(body); ok {
		body = c
	}
	return collapseWhitespace(fm.Description + "\n" + body)
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// PrepareFact applies index protection, YAML/body validation, legacy wrapping,
// metadata stamping, and the high-confidence secret gate to one candidate path.
// Non-fact paths other than MEMORY.md pass through unchanged.
func PrepareFact(root, filePath, content string, prevContent *string, sessionID string, now time.Time) (PreparedFact, *RejectError) {
	if IsIndexPath(root, filePath) {
		return PreparedFact{}, &RejectError{Code: "memory_write_rejected", Message: IndexEditMessage}
	}
	if !IsFactPath(root, filePath) {
		return PreparedFact{Content: content}, nil
	}
	rel := RelativeSlashPath(root, filePath)
	fm := parseFrontmatter(content)
	if fm.YAMLProblem != "" {
		msg := fm.YAMLProblem
		if idx := strings.IndexByte(msg, '\n'); idx >= 0 {
			msg = strings.TrimSpace(msg[:idx])
		}
		return PreparedFact{}, &RejectError{
			Code: "memory_write_rejected",
			Message: "Your edit to " + rel + " was rolled back: the frontmatter is not valid YAML (" + msg + "). " +
				`Quote any value that contains ": " or starts with a quote or backtick, e.g. description: "…". Fix it and write the file again.`,
		}
	}

	prevLegacy := prevContent != nil && IsLegacyBody(*prevContent)
	curLegacy := IsLegacyBody(content)
	wrap := (prevContent == nil || prevLegacy) && curLegacy && BodyOf(content) != ""
	prepared := PreparedFact{
		WrappedNewFile:      wrap && prevContent == nil,
		ConvertedFromLegacy: wrap && prevContent != nil,
	}
	var out string
	if wrap {
		out = wrapLegacyBody(content)
	} else {
		out = normalizeBody(content)
	}
	if reason := CheckBodyFormat(out, fm.Description); reason != "" {
		return PreparedFact{}, &RejectError{
			Code:    "memory_write_rejected",
			Message: "Your edit to " + rel + " was rejected: " + reason + ". The body of a memory file is `[Current Memory]` + the current rule, then `[Memory History]` + zero or more `- [retired] old rule` lines. Fix it and write the file again.",
		}
	}
	out, _ = stampMetadata(out, prevContent, sessionID, now)
	if containsSecret(out) {
		return PreparedFact{}, &RejectError{
			Code:    "memory_secret_rejected",
			Message: "Memory files must never contain passwords, private keys, API tokens, or password-bearing proxy URLs. Store the secret in a git-ignored config/.env file or credential store, and write only its location or host:port in memory.",
		}
	}
	finalFM := parseFrontmatter(out)
	prepared.Content = out
	prepared.RelativePath = rel
	prepared.Description = finalFM.Description
	prepared.HasDescription = finalFM.HasDescription
	return prepared, nil
}
