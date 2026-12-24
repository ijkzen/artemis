package tool

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// V2 patch envelope operations and hunks, ported from OpenCode V2's
// packages/util/src/patch.ts.

type patchHunk struct {
	kind     string // "add", "delete", or "update"
	path     string
	contents string
	movePath string
	hasMove  bool
	chunks   []patchChunk
}

type patchChunk struct {
	oldLines      []string
	newLines      []string
	changeContext string
	hasContext    bool
	endOfFile     bool
}

func parsePatchText(patchText string) ([]patchHunk, error) {
	lines := strings.Split(stripPatchHeredoc(strings.TrimSpace(patchText)), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSuffix(line, "\r")
	}
	begin, end := -1, -1
	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "*** Begin Patch" {
		begin = 0
	}
	if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "*** End Patch" {
		end = len(lines) - 1
	}
	if begin == -1 {
		return nil, errors.New("the first line of the patch must be '*** Begin Patch'")
	}
	if end == -1 || begin >= end {
		return nil, errors.New("the last line of the patch must be '*** End Patch'")
	}

	hunks := make([]patchHunk, 0, 4)
	for index := begin + 1; index < end; {
		line := lines[index]
		header := strings.TrimSpace(line)
		if index == begin+1 && strings.HasPrefix(header, "*** Environment ID:") &&
			strings.TrimSpace(strings.TrimPrefix(header, "*** Environment ID:")) != "" {
			index++
			continue
		}
		switch {
		case strings.HasPrefix(header, "*** Add File: "):
			path := strings.TrimSpace(strings.TrimPrefix(header, "*** Add File: "))
			contents, next, err := parsePatchAdd(lines, index+1, end, path)
			if err != nil {
				return nil, err
			}
			hunks = append(hunks, patchHunk{kind: "add", path: path, contents: contents})
			index = next
		case strings.HasPrefix(header, "*** Delete File: "):
			path := strings.TrimSpace(strings.TrimPrefix(header, "*** Delete File: "))
			if index+1 < end {
				nextLine := strings.TrimSpace(lines[index+1])
				if !isPatchBoundary(nextLine) {
					if strings.HasPrefix(nextLine, "*** ") {
						return nil, patchInvalidHeader(lines[index+1], index+2)
					}
					return nil, patchInvalidHunkReason(index+2, fmt.Sprintf(
						"Unexpected line after Delete File '%s': '%s'. Delete hunks do not contain body lines", path, nextLine))
				}
			}
			hunks = append(hunks, patchHunk{kind: "delete", path: path})
			index++
		case strings.HasPrefix(header, "*** Update File: "):
			path := strings.TrimSpace(strings.TrimPrefix(header, "*** Update File: "))
			next := index + 1
			for next < len(lines) && strings.TrimRightFunc(lines[next], unicode.IsSpace) == "*** End of File" {
				next++
			}
			var movePath string
			hasMove := false
			if next < len(lines) {
				moveLine := strings.TrimRightFunc(lines[next], unicode.IsSpace)
				if moveLine == "*** Move to:" || strings.HasPrefix(moveLine, "*** Move to: ") {
					movePath = strings.TrimSpace(moveLine[len("*** Move to:"):])
					if movePath == "" {
						return nil, patchInvalidHunkReason(next+1, fmt.Sprintf("Move destination for '%s' must not be empty", path))
					}
					hasMove = true
					next++
				}
			}
			chunks, after, err := parsePatchUpdate(lines, next, end, path, index)
			if err != nil {
				return nil, err
			}
			hunks = append(hunks, patchHunk{
				kind: "update", path: path, movePath: movePath, hasMove: hasMove, chunks: chunks,
			})
			index = after
		default:
			return nil, patchInvalidHeader(line, index+1)
		}
	}
	return hunks, nil
}

func parsePatchAdd(lines []string, start, end int, path string) (string, int, error) {
	content := make([]string, 0, end-start)
	index := start
	for index < end && !isPatchBoundary(strings.TrimSpace(lines[index])) {
		if !strings.HasPrefix(lines[index], "+") {
			trimmed := strings.TrimSpace(lines[index])
			return "", 0, patchInvalidHunkReason(index+1, fmt.Sprintf(
				"Invalid Add File line for '%s': expected a line starting with '+', got '%s'", path, trimmed))
		}
		content = append(content, lines[index][1:])
		index++
	}
	return strings.Join(content, "\n"), index, nil
}

func parsePatchUpdate(lines []string, start, end int, path string, hunkHeader int) ([]patchChunk, int, error) {
	chunks := make([]patchChunk, 0, 4)
	index := start
	afterEndOfFile := false
	for index < end {
		line := lines[index]
		updateLine := strings.TrimRightFunc(line, unicode.IsSpace)
		if afterEndOfFile {
			switch {
			case updateLine == "":
				index++
				continue
			case updateLine == "@@" || strings.HasPrefix(updateLine, "@@ "):
				afterEndOfFile = false
			case isPatchBoundary(updateLine):
			default:
				return nil, 0, patchInvalidHunkReason(index+1, fmt.Sprintf(
					"Expected update hunk to start with a @@ context marker, got: '%s'", line))
			}
		}
		if updateLine == "*** End of File" {
			if len(chunks) == 0 {
				return nil, 0, patchInvalidHunkReason(index+1, "Update hunk does not contain any lines")
			}
			last := &chunks[len(chunks)-1]
			if len(last.oldLines) == 0 && len(last.newLines) == 0 {
				return nil, 0, patchInvalidHunkReason(index+1, "Update hunk does not contain any lines")
			}
			last.endOfFile = true
			afterEndOfFile = true
			index++
			continue
		}
		if isPatchBoundary(updateLine) {
			break
		}
		if updateLine == "@@" || strings.HasPrefix(updateLine, "@@ ") {
			if len(chunks) > 0 {
				previous := chunks[len(chunks)-1]
				if len(previous.oldLines) == 0 && len(previous.newLines) == 0 {
					return nil, 0, patchInvalidHunkReason(index+1, fmt.Sprintf(
						"Unexpected line found in update hunk: '%s'. Every line should start with ' ' (context line), '+' (added line), or '-' (removed line)", line))
				}
			}
			chunk := patchChunk{}
			if updateLine != "@@" {
				chunk.changeContext = updateLine[3:]
				chunk.hasContext = true
			}
			chunks = append(chunks, chunk)
			index++
			continue
		}
		if len(chunks) == 0 {
			chunks = append(chunks, patchChunk{})
		}
		chunk := &chunks[len(chunks)-1]
		switch {
		case line == "":
			chunk.oldLines = append(chunk.oldLines, "")
			chunk.newLines = append(chunk.newLines, "")
		case strings.HasPrefix(line, " "):
			chunk.oldLines = append(chunk.oldLines, line[1:])
			chunk.newLines = append(chunk.newLines, line[1:])
		case strings.HasPrefix(line, "-"):
			chunk.oldLines = append(chunk.oldLines, line[1:])
		case strings.HasPrefix(line, "+"):
			chunk.newLines = append(chunk.newLines, line[1:])
		default:
			populated := len(chunk.oldLines) > 0 || len(chunk.newLines) > 0
			if populated {
				return nil, 0, patchInvalidHunkReason(index+1, fmt.Sprintf(
					"Expected update hunk to start with a @@ context marker, got: '%s'", line))
			}
			return nil, 0, patchInvalidHunkReason(index+1, fmt.Sprintf(
				"Unexpected line found in update hunk: '%s'. Every line should start with ' ' (context line), '+' (added line), or '-' (removed line)", line))
		}
		index++
	}
	if len(chunks) == 0 {
		return nil, 0, patchInvalidHunkReason(hunkHeader+1, fmt.Sprintf("Update file hunk for path '%s' is empty", path))
	}
	last := chunks[len(chunks)-1]
	if len(last.oldLines) == 0 && len(last.newLines) == 0 {
		nextLine := ""
		if index < len(lines) {
			nextLine = strings.TrimSpace(lines[index])
		}
		if nextLine == "*** End Patch" {
			return nil, 0, patchInvalidHunkReason(index+1, "Update hunk does not contain any lines")
		}
		return nil, 0, patchInvalidHunkReason(index+1, fmt.Sprintf(
			"Unexpected line found in update hunk: '%s'. Every line should start with ' ' (context line), '+' (added line), or '-' (removed line)", nextLine))
	}
	return chunks, index, nil
}

func isPatchBoundary(trimmedLine string) bool {
	return trimmedLine == "*** End Patch" ||
		strings.HasPrefix(trimmedLine, "*** Add File: ") ||
		strings.HasPrefix(trimmedLine, "*** Delete File: ") ||
		strings.HasPrefix(trimmedLine, "*** Update File: ")
}

func patchInvalidHeader(line string, lineNumber int) error {
	return fmt.Errorf(
		"invalid hunk at line %d: '%s' is not a valid hunk header. Valid hunk headers: '*** Add File: {path}', '*** Delete File: {path}', '*** Update File: {path}'",
		lineNumber, line)
}

func patchInvalidHunkReason(lineNumber int, reason string) error {
	return fmt.Errorf("invalid hunk at line %d: %s", lineNumber, reason)
}

func stripPatchHeredoc(trimmed string) string {
	orig := trimmed
	rest := trimmed
	if strings.HasPrefix(rest, "cat") && len(rest) > 3 && isPatchSpace(rest[3]) {
		i := 3
		for i < len(rest) && isPatchSpace(rest[i]) {
			i++
		}
		rest = rest[i:]
	}
	if !strings.HasPrefix(rest, "<<") {
		return orig
	}
	rest = rest[2:]
	quote := byte(0)
	if len(rest) > 0 && (rest[0] == '\'' || rest[0] == '"') {
		quote = rest[0]
		rest = rest[1:]
	}
	start := 0
	for start < len(rest) && isPatchWordByte(rest[start]) {
		start++
	}
	tag := rest[:start]
	if tag == "" {
		return orig
	}
	remainder := rest[start:]
	if quote != 0 {
		if len(remainder) == 0 || remainder[0] != quote {
			return orig
		}
		remainder = remainder[1:]
	}
	nl := strings.IndexByte(remainder, '\n')
	if nl < 0 || strings.TrimSpace(remainder[:nl]) != "" {
		return orig
	}
	body := remainder[nl+1:]
	lastNL := strings.LastIndexByte(body, '\n')
	if lastNL < 0 {
		return orig
	}
	lastLine := body[lastNL+1:]
	if !strings.HasPrefix(lastLine, tag) || strings.TrimSpace(lastLine[len(tag):]) != "" {
		return orig
	}
	return body[:lastNL]
}

func isPatchSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

func isPatchWordByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_'
}

type patchReplacement struct {
	start  int
	remove int
	insert []string
}

// derivePatch applies update chunks to original (BOM-free text with LF line
// endings) using V2's exact -> rstrip -> trim -> typography-normalized seek.
func derivePatch(path string, chunks []patchChunk, original string) (string, error) {
	lines := strings.Split(original, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	replacements, err := computePatchReplacements(lines, path, chunks)
	if err != nil {
		return "", err
	}
	for i := len(replacements) - 1; i >= 0; i-- {
		r := replacements[i]
		tail := append([]string(nil), lines[r.start+r.remove:]...)
		lines = append(lines[:r.start], r.insert...)
		lines = append(lines, tail...)
	}
	if len(lines) == 0 || lines[len(lines)-1] != "" {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n"), nil
}

func computePatchReplacements(lines []string, path string, chunks []patchChunk) ([]patchReplacement, error) {
	replacements := make([]patchReplacement, 0, len(chunks))
	lineIndex := 0
	for _, chunk := range chunks {
		if chunk.hasContext && chunk.changeContext != "" {
			contextIdx := seekPatchLines(lines, []string{chunk.changeContext}, lineIndex, false)
			if contextIdx == -1 {
				return nil, fmt.Errorf("failed to find context '%s' in %s", chunk.changeContext, path)
			}
			lineIndex = contextIdx + 1
		}
		if len(chunk.oldLines) == 0 {
			replacements = append(replacements, patchReplacement{start: len(lines), insert: chunk.newLines})
			continue
		}
		oldLines := chunk.oldLines
		newLines := chunk.newLines
		found := seekPatchLines(lines, oldLines, lineIndex, chunk.endOfFile)
		if found == -1 && oldLines[len(oldLines)-1] == "" {
			oldLines = oldLines[:len(oldLines)-1]
			if len(newLines) > 0 && newLines[len(newLines)-1] == "" {
				newLines = newLines[:len(newLines)-1]
			}
			found = seekPatchLines(lines, oldLines, lineIndex, chunk.endOfFile)
		}
		if found == -1 && allBlankLines(chunk.oldLines) {
			expected := "an expected blank line"
			if len(chunk.oldLines) != 1 {
				expected = fmt.Sprintf("%d consecutive blank lines", len(chunk.oldLines))
			}
			return nil, fmt.Errorf("failed to find %s in %s", expected, path)
		}
		if found == -1 {
			return nil, fmt.Errorf("failed to find expected lines in %s:\n%s", path, strings.Join(chunk.oldLines, "\n"))
		}
		replacements = append(replacements, patchReplacement{start: found, remove: len(oldLines), insert: newLines})
		lineIndex = found + len(oldLines)
	}
	sort.SliceStable(replacements, func(i, j int) bool { return replacements[i].start < replacements[j].start })
	return replacements, nil
}

func allBlankLines(lines []string) bool {
	for _, line := range lines {
		if line != "" {
			return false
		}
	}
	return true
}

type patchCompare func(string, string) bool

func seekPatchLines(lines, pattern []string, start int, eof bool) int {
	if len(pattern) == 0 {
		return -1
	}
	compares := []patchCompare{
		func(a, b string) bool { return a == b },
		func(a, b string) bool {
			return strings.TrimRightFunc(a, unicode.IsSpace) == strings.TrimRightFunc(b, unicode.IsSpace)
		},
		func(a, b string) bool { return strings.TrimSpace(a) == strings.TrimSpace(b) },
		func(a, b string) bool {
			return strings.Map(typographyRune, strings.TrimSpace(a)) == strings.Map(typographyRune, strings.TrimSpace(b))
		},
	}
	if eof {
		offset := len(lines) - len(pattern)
		if offset < start {
			return -1
		}
		for _, compare := range compares {
			if patchLinesMatch(lines, pattern, offset, compare) {
				return offset
			}
		}
		return -1
	}
	for _, compare := range compares {
		for offset := start; offset <= len(lines)-len(pattern); offset++ {
			if patchLinesMatch(lines, pattern, offset, compare) {
				return offset
			}
		}
	}
	return -1
}

func patchLinesMatch(lines, pattern []string, offset int, compare patchCompare) bool {
	for i, want := range pattern {
		if !compare(lines[offset+i], want) {
			return false
		}
	}
	return true
}
