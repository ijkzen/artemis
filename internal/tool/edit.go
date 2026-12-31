package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/ijkzen/artemis/internal/memory"
	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/protocol"
)

// maxEditStrings is the combined oldString + newString cap.
const maxEditStrings = 1 << 20

// Edit is the edit tool: one unique exact-text replacement, with typography
// and trailing-whitespace fallbacks.
type Edit struct{}

// Name implements Tool.
func (*Edit) Name() string { return "edit" }

// Description implements Tool.
func (*Edit) Description() string {
	return "Replace exact text in an existing text file, writing UTF-8 back (BOM and " +
		"line endings preserved). Non-UTF-8 bytes decode lossily to U+FFFD; NUL/binary " +
		"files are refused. oldString must match exactly once unless replaceAll is " +
		"true. When copying from read output, omit the line-number prefix."
}

// InputSchema implements Tool.
func (*Edit) InputSchema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "path":       {"type": "string", "minLength": 1, "description": "File to edit, resolved against the session directory. Absolute paths and a leading ~ are accepted."},
    "oldString":  {"type": "string", "minLength": 1, "description": "Exact text to find. Omit the line-number prefix that read adds."},
    "newString":  {"type": "string", "description": "Replacement text; must differ from oldString."},
    "replaceAll": {"type": "boolean", "description": "Replace every occurrence instead of requiring exactly one. Defaults to false."}
  },
  "required": ["path", "oldString", "newString"]
}`)
}

type editInput struct {
	Path       string `json:"path"`
	OldString  string `json:"oldString"`
	NewString  string `json:"newString"`
	ReplaceAll bool   `json:"replaceAll"`
}

type editPayload struct {
	Path       *string `json:"path"`
	OldString  *string `json:"oldString"`
	NewString  *string `json:"newString"`
	ReplaceAll bool    `json:"replaceAll"`
}

func parseEditInput(input json.RawMessage) (editInput, *Error) {
	var in editInput
	if len(input) == 0 {
		return in, invalidInput("edit", "input must be a JSON object")
	}
	var payload editPayload
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return in, invalidInput("edit", "%v", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return in, invalidInput("edit", "unexpected trailing data")
	}
	switch {
	case payload.Path == nil:
		return in, invalidInput("edit", "path is required")
	case payload.OldString == nil:
		return in, invalidInput("edit", "oldString is required")
	case payload.NewString == nil:
		return in, invalidInput("edit", "newString is required")
	}
	in = editInput{
		Path:       *payload.Path,
		OldString:  *payload.OldString,
		NewString:  *payload.NewString,
		ReplaceAll: payload.ReplaceAll,
	}
	switch {
	case in.Path == "":
		return in, invalidInput("edit", "path is required")
	case len(in.Path) > maxPathLen:
		return in, invalidInput("edit", "path is longer than %d bytes", maxPathLen)
	case strings.ContainsRune(in.Path, 0):
		return in, invalidInput("edit", "path contains a NUL byte")
	}
	if in.OldString == "" {
		return in, &Error{
			Type:    "old_string_empty",
			Message: "oldString must not be empty. Use write to create or overwrite a file.",
		}
	}
	if in.OldString == in.NewString {
		return in, &Error{
			Type:    "no_change",
			Message: "No changes to apply: oldString and newString are identical.",
		}
	}
	if len(in.OldString)+len(in.NewString) > maxEditStrings {
		return in, &Error{Type: "content_too_large", Message: "oldString and newString together are larger than 1 MiB."}
	}
	if strings.ContainsRune(in.OldString, 0) || strings.ContainsRune(in.NewString, 0) {
		return in, &Error{Type: "content_not_text", Message: "oldString and newString must not contain NUL bytes."}
	}
	return in, nil
}

// Prepare implements Tool. It validates the match against the current file
// before asking, so an impossible edit never produces an approval.
func (e *Edit) Prepare(input json.RawMessage, env *Env) (*Plan, error) {
	in, inputErr := parseEditInput(input)
	if inputErr != nil {
		return nil, inputErr
	}
	if env == nil || env.Jail == nil {
		return nil, &Error{Type: "internal_error", Message: "The edit tool has no session context."}
	}

	target, err := env.Jail.Resolve(in.Path)
	if err != nil {
		return nil, &Error{
			Type:     "invalid_path",
			Message:  fmt.Sprintf("Invalid path %s: %v", in.Path, err),
			Metadata: pathMetadata(in.Path),
		}
	}
	if target.ReadOnly {
		return nil, readOnlyRootError(in.Path)
	}
	if memoryIndexRoot(env, target.Canonical) != "" {
		return nil, &Error{Type: "memory_write_rejected", Message: memory.IndexEditMessage}
	}

	unlock := env.Locks.Lock(target.Canonical)
	outcome, editErr := prepareEdit(env, target, in.Path, in)
	unlock()
	if editErr != nil {
		return nil, editErr
	}
	previewAfter := outcome.afterText
	if memRoot := memoryFactRoot(env, target.Canonical); memRoot != "" {
		prev := outcome.beforeText
		prep, perr := prepareMemoryForTool(env, memRoot, target.Canonical, outcome.afterText, &prev)
		if perr != nil {
			return nil, perr
		}
		previewAfter = prep.Content
	}

	checks := pathPermissionChecks(env, target, permission.ActionEdit)
	metadata, metadataErr := approvalMetadata(buildFileDiff(
		target.Canonical, outcome.beforeText, previewAfter, "modified"))
	if metadataErr != nil {
		return nil, metadataErr
	}

	return &Plan{
		Checks:   checks,
		Metadata: metadata,
		Run: func(ctx context.Context) (*Result, error) {
			return runEdit(ctx, env, target, in.Path, in)
		},
	}, nil
}

// editOutcome is the result of matching one edit against the current file.
type editOutcome struct {
	info         os.FileInfo
	original     []byte
	bom          bool
	beforeText   string
	afterText    string
	final        []byte
	replacements int
	firstLine    int
	lastLine     int
}

// prepareEdit reads the file, normalizes the search strings to the file's
// line ending, and applies the first matching pass.
func prepareEdit(env *Env, target *pathjail.Target, display string, in editInput) (editOutcome, *Error) {
	var outcome editOutcome
	info, err := target.Info()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return outcome, &Error{
				Type:     "file_not_found",
				Message:  fmt.Sprintf("File not found: %s", display),
				Metadata: pathMetadata(display),
			}
		}
		return outcome, openError(display, err)
	}
	if !info.Mode().IsRegular() {
		return outcome, &Error{
			Type:     "not_a_regular_file",
			Message:  fmt.Sprintf("%s is not a regular file.", display),
			Metadata: pathMetadata(display),
		}
	}
	original, readErr := readMutationBytes(target, display)
	if readErr != nil {
		return outcome, readErr
	}
	source, bom, decodeErr := decodeText(original, display)
	if decodeErr != nil {
		return outcome, decodeErr
	}

	ending := dominantEnding(source)
	oldString := normalizeEndings(in.OldString, ending)
	newString := normalizeEndings(in.NewString, ending)
	matches := findEditMatchesForEnv(env, source, oldString, in.ReplaceAll)
	switch {
	case len(matches) == 0:
		return outcome, oldStringNotFoundError(display, in.OldString, source)
	case len(matches) > 1 && !in.ReplaceAll:
		return outcome, oldStringNotUniqueError(display, len(matches))
	}

	replacements := len(matches)
	if !in.ReplaceAll {
		matches = matches[:1]
		replacements = 1
	}
	replaced := applyEditMatches(source, matches, newString)

	return editOutcome{
		info:         info,
		original:     original,
		bom:          bom,
		beforeText:   source,
		afterText:    replaced,
		final:        encodeText(replaced, bom),
		replacements: replacements,
		firstLine:    1 + strings.Count(source[:matches[0].start], "\n"),
		lastLine:     1 + strings.Count(source[:matches[0].start], "\n") + strings.Count(newString, "\n"),
	}, nil
}

// runEdit re-runs the match against the latest content after the approval wait.
// Memory edits hold root mutex before PathLocks.
func runEdit(ctx context.Context, env *Env, target *pathjail.Target, display string, in editInput) (*Result, error) {
	memRoot := memoryFactRoot(env, target.Canonical)
	if memRoot == "" {
		return runEditInner(ctx, env, target, display, in, "")
	}
	var res *Result
	err := memoryStoreFor(env).WithRootLock(memRoot, func() error {
		var err error
		res, err = runEditInner(ctx, env, target, display, in, memRoot)
		return err
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

func runEditInner(ctx context.Context, env *Env, target *pathjail.Target, display string, in editInput, memRoot string) (*Result, error) {
	unlock := env.Locks.Lock(target.Canonical)
	defer unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	outcome, editErr := prepareEdit(env, target, display, in)
	if editErr != nil {
		return nil, editErr
	}
	var prep *memory.PreparedFact
	if memRoot != "" {
		prev := outcome.beforeText
		p, perr := prepareMemoryForTool(env, memRoot, target.Canonical, outcome.afterText, &prev)
		if perr != nil {
			return nil, perr
		}
		prep = p
		outcome.afterText, outcome.final = buildWriteContent(outcome.beforeText, outcome.bom, true, prep.Content)
		outcome.firstLine = 1
		outcome.lastLine = countLines(prep.Content)
	}

	if !bytes.Equal(outcome.final, outcome.original) {
		if _, err := target.WriteDirect(outcome.final, outcome.info.Mode().Perm(), true); err != nil {
			return nil, writeFailedError(display, err)
		}
	}

	diff := buildFileDiff(display, outcome.beforeText, outcome.afterText, "modified")
	metadata, err := json.Marshal(map[string]any{
		"path":         display,
		"replacements": outcome.replacements,
		"files":        []FileDiff{diff},
	})
	if err != nil {
		return nil, &Error{Type: "internal_error", Message: "The edit tool could not encode its metadata."}
	}
	plural := "replacement"
	if outcome.replacements != 1 {
		plural = "replacements"
	}
	textOut := fmt.Sprintf("Edited %s (%d %s)", display, outcome.replacements, plural) + formatEditContextWindow(outcome.afterText, outcome.firstLine, outcome.lastLine)
	if memRoot != "" {
		note := memoryStoreFor(env).AfterWriteLocked(ctx, memRoot, target.Canonical, outcome.beforeText, true, outcome.afterText, env.SessionID)
		textOut += "\n" + note + legacyWrapSuffix(prep)
	}
	return &Result{
		Content: []protocol.ToolContentPart{{
			Type: "text",
			Text: textOut,
		}},
		Metadata: metadata,
	}, nil
}

// editMatch is one byte range in the decoded source.
type editMatch struct {
	start int
	end   int
}

// findEditMatchesForEnv runs the ordered matcher passes for an edit call:
// exact -> typography -> line -> (optional, default on) line_number_prefix_stripped
// -> (opt-in, non-replaceAll, unique-only) line_trimmed. Broad matchers never
// rewrite multiple ambiguous sites (P1-4).
func findEditMatchesForEnv(env *Env, source, search string, replaceAll bool) []editMatch {
	if matches := findExactMatches(source, search); len(matches) > 0 {
		return matches
	}
	if matches := findTypographyMatches(source, search); len(matches) > 0 {
		return matches
	}
	if matches := findLineMatches(source, search); len(matches) > 0 {
		return matches
	}
	if editPrefixStripEnabled(env) {
		if stripped, ok := stripReadLineNumberPrefixes(search); ok && stripped != "" && stripped != search {
			if matches := findExactMatches(source, stripped); len(matches) > 0 {
				return matches
			}
		}
	}
	if editLineTrimmedEnabled(env) && !replaceAll {
		if matches := findLineTrimmedUnique(source, search); len(matches) > 0 {
			return matches
		}
	}
	return nil
}

func editPrefixStripEnabled(env *Env) bool {
	return env == nil || env.EditPrefixStrip == nil || *env.EditPrefixStrip
}

func editLineTrimmedEnabled(env *Env) bool {
	return env != nil && env.EditLineTrimmed
}

// stripReadLineNumberPrefixes strips "<digits>: " or "<digits>\t" from every
// line, mirroring ZCode edit-matchers.ts stripReadLineNumberPrefixes verbatim:
// if any line lacks both prefixes (including a trailing empty line after a
// final newline), it returns ("", false).
func stripReadLineNumberPrefixes(search string) (string, bool) {
	lines := strings.Split(search, "\n")
	for i, line := range lines {
		n := 0
		for n < len(line) && line[n] >= '0' && line[n] <= '9' {
			n++
		}
		if n == 0 {
			return "", false
		}
		rest := line[n:]
		switch {
		case strings.HasPrefix(rest, ": "):
			lines[i] = rest[2:]
		case strings.HasPrefix(rest, "\t"):
			lines[i] = rest[1:]
		default:
			return "", false
		}
	}
	return strings.Join(lines, "\n"), true
}

// findLineTrimmedUnique matches whole lines with leading AND trailing
// whitespace ignored (ZCode line_trimmed), returning a match only when
// exactly one window in the file matches.
func findLineTrimmedUnique(source, search string) []editMatch {
	lines := splitSourceLines(source)
	if len(lines) == 0 {
		return nil
	}
	trailingNewline := strings.HasSuffix(search, "\n")
	expected := strings.Split(search, "\n")
	if trailingNewline {
		expected = expected[:len(expected)-1]
	}
	if len(expected) == 0 || len(expected) > len(lines) {
		return nil
	}
	wanted := make([]string, len(expected))
	for i, line := range expected {
		wanted[i] = strings.TrimSpace(line)
	}

	var found []editMatch
	for i := 0; i+len(expected) <= len(lines); i++ {
		matched := true
		for j := range wanted {
			if strings.TrimSpace(lines[i+j].text) != wanted[j] {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		last := lines[i+len(expected)-1]
		if trailingNewline && !last.newline {
			continue
		}
		end := last.contentEnd
		if trailingNewline {
			end = last.end
		}
		found = append(found, editMatch{start: lines[i].start, end: end})
		if len(found) > 1 {
			return nil
		}
	}
	return found
}

func findExactMatches(source, search string) []editMatch {
	if search == "" {
		return nil
	}
	var matches []editMatch
	offset := 0
	for offset <= len(source)-len(search) {
		index := strings.Index(source[offset:], search)
		if index < 0 {
			break
		}
		start := offset + index
		matches = append(matches, editMatch{start: start, end: start + len(search)})
		offset = start + len(search)
	}
	return matches
}

// findTypographyMatches normalizes typographic runes on both sides. The
// mapping is one rune to one rune, so a rune index in the normalized text
// maps directly to a byte offset in the original.
func findTypographyMatches(source, search string) []editMatch {
	sourceRunes := []rune(source)
	searchRunes := []rune(search)
	if len(searchRunes) == 0 {
		return nil
	}

	byteOffsets := make([]int, len(sourceRunes)+1)
	byteIndex := 0
	for i, r := range sourceRunes {
		byteOffsets[i] = byteIndex
		byteIndex += utf8.RuneLen(r)
	}
	byteOffsets[len(sourceRunes)] = len(source)

	normalizedRunes := make([]rune, len(sourceRunes))
	for i, r := range sourceRunes {
		normalizedRunes[i] = typographyRune(r)
	}
	normalizedSearch := make([]rune, len(searchRunes))
	for i, r := range searchRunes {
		normalizedSearch[i] = typographyRune(r)
	}
	normalizedSource := string(normalizedRunes)
	needle := string(normalizedSearch)

	// Map each byte position in the normalized text to its rune index.
	byteToRune := make([]int, len(normalizedSource)+1)
	runeIndex := 0
	for offset := 0; offset < len(normalizedSource); {
		byteToRune[offset] = runeIndex
		_, size := utf8.DecodeRuneInString(normalizedSource[offset:])
		offset += size
		runeIndex++
	}
	byteToRune[len(normalizedSource)] = len(normalizedRunes)

	var matches []editMatch
	offset := 0
	for offset <= len(normalizedSource)-len(needle) {
		index := strings.Index(normalizedSource[offset:], needle)
		if index < 0 {
			break
		}
		startByte := offset + index
		startRune := byteToRune[startByte]
		endRune := startRune + len(normalizedSearch)
		matches = append(matches, editMatch{
			start: byteOffsets[startRune],
			end:   byteOffsets[endRune],
		})
		offset = startByte + len(needle)
	}
	return matches
}

// findLineMatches compares whole lines with trailing whitespace ignored.
// Leading indentation still matters. A trailing newline in the search
// requires the file's last matched line to be terminated.
func findLineMatches(source, search string) []editMatch {
	lines := splitSourceLines(source)
	if len(lines) == 0 {
		return nil
	}
	trailingNewline := strings.HasSuffix(search, "\n")
	expected := strings.Split(search, "\n")
	if trailingNewline {
		expected = expected[:len(expected)-1]
	}
	if len(expected) == 0 || len(expected) > len(lines) {
		return nil
	}
	wanted := make([]string, len(expected))
	for i, line := range expected {
		wanted[i] = trimLineEnd(normalizeTypography(line))
	}

	var matches []editMatch
	for i := 0; i+len(expected) <= len(lines); i++ {
		matched := true
		for j, want := range wanted {
			if trimLineEnd(normalizeTypography(lines[i+j].text)) != want {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		last := lines[i+len(expected)-1]
		if trailingNewline && !last.newline {
			continue
		}
		start := lines[i].start
		end := last.contentEnd
		if trailingNewline {
			end = last.end
		}
		if len(matches) > 0 && matches[len(matches)-1].end > start {
			continue
		}
		matches = append(matches, editMatch{start: start, end: end})
	}
	return matches
}

// applyEditMatches replaces the ranges from the end so earlier offsets stay
// valid.
func applyEditMatches(source string, matches []editMatch, replacement string) string {
	for i := len(matches) - 1; i >= 0; i-- {
		match := matches[i]
		source = source[:match.start] + replacement + source[match.end:]
	}
	return source
}

// readLinePrefix recognizes read's "<n>: " line prefix.
var readLinePrefix = regexp.MustCompile(`^\s*[0-9]+: `)

// looksLikeReadOutput reports whether every line starts with read's
// line-number prefix, which makes the likely mistake worth naming.
func looksLikeReadOutput(value string) bool {
	lines := strings.Split(strings.ReplaceAll(value, "\r\n", "\n"), "\n")
	for _, line := range lines {
		if !readLinePrefix.MatchString(strings.TrimSuffix(line, "\r")) {
			return false
		}
	}
	return len(lines) > 0
}

func oldStringNotFoundError(display, oldString string, sources ...string) *Error {
	message := fmt.Sprintf("Could not find oldString in %s. It must match exactly, including whitespace and indentation.", display)
	if looksLikeReadOutput(oldString) {
		message += "\nThe oldString appears to include read's line-number prefix; remove the \"<line>: \" prefix."
	}
	if len(sources) > 0 {
		if hint := nearestEditHint(sources[0], oldString); hint != "" {
			message += "\n" + hint
		}
	}
	return &Error{Type: "old_string_not_found", Message: message, Metadata: pathMetadata(display)}
}

// formatEditContextWindow renders up to 2 lines above and 2 lines below the
// replaced span [firstLine, lastLine] (1-based) after editing, bounded to 20
// lines and 2 KiB.
func formatEditContextWindow(afterText string, firstLine, lastLine int) string {
	lines := splitSourceLines(afterText)
	if len(lines) == 0 || firstLine < 1 {
		return ""
	}
	start := max(0, firstLine-1-2)
	lastIdx := min(max(firstLine-1, lastLine-1), len(lines)-1)
	end := min(len(lines)-1, lastIdx+2)
	if end-start+1 > 20 {
		end = start + 19
	}
	rendered := make([]string, 0, end-start+1)
	bytesUsed := 0
	for i := start; i <= end; i++ {
		text := trimLineEnd(lines[i].text)
		runes := []rune(text)
		if len(runes) > 160 {
			text = string(runes[:160]) + "..."
		}
		row := fmt.Sprintf("%d: %s", i+1, text)
		if bytesUsed+len(row)+1 > 2048 {
			break
		}
		bytesUsed += len(row) + 1
		rendered = append(rendered, row)
	}
	if len(rendered) == 0 {
		return ""
	}
	return "\n" + strings.Join(rendered, "\n")
}

// nearestEditHint finds the single most related line in source and returns
// its 1-based line number plus a ±2 line snippet. Read-only: never touches
// the file. Returns "" when no line scores above the resemblance floor.
func nearestEditHint(source, oldString string) string {
	probeSource := oldString
	if stripped, ok := stripReadLineNumberPrefixes(oldString); ok && stripped != "" {
		probeSource = stripped
	}
	var probes []string
	for _, raw := range strings.Split(probeSource, "\n") {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		runes := []rune(t)
		if len(runes) > 160 {
			t = string(runes[:160])
		}
		probes = append(probes, t)
		if len(probes) == 4 {
			break
		}
	}
	if len(probes) == 0 {
		return ""
	}
	lines := splitSourceLines(source)
	if len(lines) == 0 {
		return ""
	}
	bestIdx, bestScore := -1, 0
	limit := min(len(lines), 200_000)
	for i := 0; i < limit; i++ {
		fileLine := strings.TrimSpace(trimLineEnd(lines[i].text))
		if fileLine == "" {
			continue
		}
		runes := []rune(fileLine)
		if len(runes) > 200 {
			fileLine = string(runes[:200])
		}
		score := 0
		for _, probe := range probes {
			if s := lineResemblance(fileLine, probe); s > score {
				score = s
			}
		}
		if score > bestScore {
			bestScore, bestIdx = score, i
		}
	}
	if bestIdx < 0 || bestScore < 40 {
		return ""
	}
	start, end := max(0, bestIdx-2), min(len(lines)-1, bestIdx+2)
	snippet := make([]string, 0, end-start+1)
	for i := start; i <= end; i++ {
		t := trimLineEnd(lines[i].text)
		runes := []rune(t)
		if len(runes) > 140 {
			t = string(runes[:140]) + "..."
		}
		prefix := "  "
		if i == bestIdx {
			prefix = "> "
		}
		snippet = append(snippet, fmt.Sprintf("%s%d: %s", prefix, i+1, t))
	}
	return fmt.Sprintf("Closest related location in file (line %d). Compare against the actual content below and adjust oldString to match it exactly (do not guess from memory):\n%s",
		bestIdx+1, strings.Join(snippet, "\n"))
}

// lineResemblance scores two lines from 0 to 100 using exact/substring hits or
// rune-bigram Dice similarity (bounded input, no quadratic edit matrix).
func lineResemblance(a, b string) int {
	if a == b {
		return 100
	}
	if strings.Contains(a, b) || strings.Contains(b, a) {
		return 85
	}
	ra, rb := []rune(a), []rune(b)
	if len(ra) < 2 || len(rb) < 2 {
		return 0
	}
	type pair struct{ a, b rune }
	bigrams := make(map[pair]int, len(ra)-1)
	for i := 0; i+1 < len(ra); i++ {
		bigrams[pair{ra[i], ra[i+1]}]++
	}
	hits := 0
	for i := 0; i+1 < len(rb); i++ {
		k := pair{rb[i], rb[i+1]}
		if bigrams[k] > 0 {
			hits++
			bigrams[k]--
		}
	}
	return 80 * (2 * hits) / (len(ra) - 1 + len(rb) - 1)
}

func oldStringNotUniqueError(display string, matches int) *Error {
	return &Error{
		Type: "old_string_not_unique",
		Message: fmt.Sprintf("Found %d matches for oldString in %s, but expected exactly one. "+
			"Add more surrounding context to make oldString unique, or set replaceAll to true to replace every occurrence.",
			matches, display),
		Metadata: pathMetadata(display),
	}
}
