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

	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/protocol"
)

// maxEditStrings is the combined oldString + newString cap.
const maxEditStrings = 1 << 20

// Edit is the edit tool: one unique exact-text replacement, with typography
// and trailing-whitespace fallbacks, behind read-before-edit.
type Edit struct{}

// Name implements Tool.
func (*Edit) Name() string { return "edit" }

// Description implements Tool.
func (*Edit) Description() string {
	return "Replace exact text in an existing UTF-8 text file. The file must have " +
		"been read in this session first. oldString must match exactly once unless " +
		"replaceAll is true. When copying from read output, omit the line-number " +
		"prefix."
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

// Prepare implements Tool. It enforces read-before-edit and validates the
// match before asking, so an impossible edit never produces an approval.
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

	outcome, editErr := prepareEdit(env, target, in.Path, in)
	if editErr != nil {
		return nil, editErr
	}

	checks := pathPermissionChecks(env, target, permission.ActionEdit)
	metadata, metadataErr := approvalMetadata(buildFileDiff(
		target.Canonical, outcome.beforeText, outcome.afterText, "modified"))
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
	beforeText   string
	afterText    string
	final        []byte
	replacements int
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
	if _, read := env.Tracker.Lookup(env.SessionID, target.Canonical); !read {
		return outcome, readBeforeWriteError(display)
	}

	original, readErr := readMutationBytes(target, info, display)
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
	matches := findEditMatches(source, oldString)
	switch {
	case len(matches) == 0:
		return outcome, oldStringNotFoundError(display, in.OldString)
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
		beforeText:   source,
		afterText:    replaced,
		final:        encodeText(replaced, bom),
		replacements: replacements,
	}, nil
}

// runEdit re-runs the match under the path lock after the approval wait and
// then performs the atomic replacement.
func runEdit(ctx context.Context, env *Env, target *pathjail.Target, display string, in editInput) (*Result, error) {
	unlock := env.Locks.Lock(target.Canonical)
	defer unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	outcome, editErr := prepareEdit(env, target, display, in)
	if editErr != nil {
		switch editErr.Type {
		case "old_string_not_found", "old_string_not_unique":
			// The file moved while the approval waited and the edit no longer
			// has exactly one deterministic replacement.
			return nil, fileChangedError(display)
		default:
			return nil, editErr
		}
	}

	if !bytes.Equal(outcome.final, outcome.original) {
		written, err := target.WriteDirect(outcome.final, outcome.info.Mode().Perm(), true)
		if err != nil {
			return nil, writeFailedError(display, err)
		}
		env.Tracker.Record(env.SessionID, target.Canonical, written)
	} else {
		env.Tracker.Record(env.SessionID, target.Canonical, outcome.info)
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
	return &Result{
		Content: []protocol.ToolContentPart{{
			Type: "text",
			Text: fmt.Sprintf("Edited %s (%d %s)", display, outcome.replacements, plural),
		}},
		Metadata: metadata,
	}, nil
}

// editMatch is one byte range in the decoded source.
type editMatch struct {
	start int
	end   int
}

// findEditMatches runs the three passes in order and returns the first one
// with a non-empty result: exact bytes, typography-normalized, then
// line-by-line with trailing whitespace ignored. Matches within one pass are
// non-overlapping.
func findEditMatches(source, search string) []editMatch {
	if matches := findExactMatches(source, search); len(matches) > 0 {
		return matches
	}
	if matches := findTypographyMatches(source, search); len(matches) > 0 {
		return matches
	}
	return findLineMatches(source, search)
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

func oldStringNotFoundError(display, oldString string) *Error {
	message := fmt.Sprintf("Could not find oldString in %s. It must match exactly, including whitespace and indentation.", display)
	if looksLikeReadOutput(oldString) {
		message += "\nThe oldString appears to include read's line-number prefix; remove the \"<line>: \" prefix."
	}
	return &Error{Type: "old_string_not_found", Message: message, Metadata: pathMetadata(display)}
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
