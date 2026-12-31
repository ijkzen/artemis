package memory

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	indexLineLimit = 200
	indexCharLimit = 25_000
)

var leadingFrontmatterRe = regexp.MustCompile(`^---\s*\n[\s\S]*?---\s*\n?`)

// FormatIndexForPrompt cleans MEMORY.md like ZCode RIe and caps it at 200 lines
// or 25,000 UTF-16 code units with the generated-index shrink warning.
func FormatIndexForPrompt(content string) string {
	noFM := leadingFrontmatterRe.ReplaceAllString(content, "")
	return formatMemoryIndex(stripTopLevelHTMLComments(noFM))
}

func stripTopLevelHTMLComments(content string) string {
	if !strings.Contains(content, "<!--") {
		return content
	}
	lines := strings.Split(content, "\n")
	var out []string
	inFence := false
	fenceMarker := ""
	inComment := false
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~") {
			marker := trim[:3]
			if !inFence {
				inFence = true
				fenceMarker = marker
			} else if marker == fenceMarker {
				inFence = false
				fenceMarker = ""
			}
			out = append(out, line)
			continue
		}
		if inFence {
			out = append(out, line)
			continue
		}
		// Only standalone HTML comment tokens at top-level (line starts with
		// <!-- after spaces) are removed; inline comments stay verbatim.
		if inComment {
			if idx := strings.Index(line, "-->"); idx >= 0 {
				inComment = false
				rest := line[idx+3:]
				if strings.TrimSpace(rest) != "" {
					out = append(out, rest)
				}
			}
			continue
		}
		if strings.HasPrefix(trim, "<!--") {
			if idx := strings.Index(line, "-->"); idx >= 0 {
				rest := line[idx+3:]
				if strings.TrimSpace(rest) != "" {
					out = append(out, rest)
				}
			} else {
				inComment = true
			}
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func formatMemoryIndex(content string) string {
	t := strings.TrimSpace(content)
	if t == "" {
		return ""
	}
	lines := strings.Split(t, "\n")
	lineCount := len(lines)
	charCount := utf16CodeUnits(t)
	lineTrunc := lineCount > indexLineLimit
	charTrunc := charCount > indexCharLimit
	if !lineTrunc && !charTrunc {
		return t
	}

	cut := t
	if lineTrunc {
		cut = strings.Join(lines[:indexLineLimit], "\n")
	}
	if utf16CodeUnits(cut) > indexCharLimit {
		units := 0
		limitByte := 0
		for i, r := range cut {
			w := 1
			if r > 0xFFFF {
				w = 2
			}
			if units+w > indexCharLimit {
				break
			}
			units += w
			limitByte = i + utf8.RuneLen(r)
		}
		prefix := cut[:limitByte]
		if lastNL := strings.LastIndexByte(prefix, '\n'); lastNL > 0 {
			cut = prefix[:lastNL]
		} else {
			cut = prefix
		}
	}

	sizeDesc := ""
	switch {
	case charTrunc && !lineTrunc:
		sizeDesc = formatIndexBytes(charCount) + " (limit: " + formatIndexBytes(indexCharLimit) + ") — index entries are too long"
	case lineTrunc && !charTrunc:
		sizeDesc = fmt.Sprintf("%d lines (limit: %d)", lineCount, indexLineLimit)
	default:
		sizeDesc = fmt.Sprintf("%d lines and %s", lineCount, formatIndexBytes(charCount))
	}

	// retainedLines mirrors ZCode's trimmed[truncated.length] === "\n" check.
	retainedLines := 0
	if len(cut) < len(t) && t[len(cut)] == '\n' {
		retainedLines = len(strings.Split(cut, "\n"))
	}
	omittedLine := ""
	restAfter := strings.TrimPrefix(t[len(cut):], "\n")
	if idx := strings.IndexByte(restAfter, '\n'); idx >= 0 {
		omittedLine = strings.TrimSpace(restAfter[:idx])
	} else {
		omittedLine = strings.TrimSpace(restAfter)
	}
	preview := previewOmittedLine(omittedLine)
	var omittedDesc string
	if retainedLines == 0 {
		omittedDesc = fmt.Sprintf("everything after the first %d characters of line 1 was cut off", utf16CodeUnits(cut))
	} else {
		omittedDesc = fmt.Sprintf("%d of %d lines were cut off, starting at line %d", lineCount-retainedLines, lineCount, retainedLines+1)
		if preview != "" {
			omittedDesc += ` ("` + preview + `")`
		}
	}
	return cut + "\n\n> WARNING: MEMORY.md is " + sizeDesc + ". Only part of it was loaded: " + omittedDesc + ". MEMORY.md is generated from the memory files: to shrink it, shorten their descriptions or merge related memory files."
}

func utf16CodeUnits(s string) int { return len(utf16.Encode([]rune(s))) }

func takeUTF16Units(s string, maxUnits int) string {
	units := 0
	byteEnd := 0
	for i, r := range s {
		w := 1
		if r > 0xFFFF {
			w = 2
		}
		if units+w > maxUnits {
			break
		}
		units += w
		byteEnd = i + len(string(r))
	}
	return s[:byteEnd]
}

func previewOmittedLine(line string) string {
	if utf16CodeUnits(line) <= 80 {
		return line
	}
	prefix := takeUTF16Units(line, 79)
	// Drop trailing unpaired high surrogate is unnecessary because takeUTF16Units
	// never splits a rune; find last whitespace boundary like ZCode.
	trimmedPrefix := strings.TrimRight(prefix, " \t\n")
	words := ""
	if idx := strings.LastIndexAny(trimmedPrefix, " \t\n"); idx >= 0 {
		words = strings.TrimRight(trimmedPrefix[:idx], " \t\n")
	}
	if utf16CodeUnits(words) > 40 {
		return words + "…"
	}
	return trimmedPrefix + "…"
}

func formatIndexBytes(n int) string {
	kb := float64(n) / 1024
	if kb < 1 {
		return fmt.Sprintf("%d bytes", n)
	}
	if kb < 1024 {
		return strings.TrimSuffix(fmt.Sprintf("%.1f", kb), ".0") + "KB"
	}
	mb := kb / 1024
	if mb < 1024 {
		return strings.TrimSuffix(fmt.Sprintf("%.1f", mb), ".0") + "MB"
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", mb/1024), ".0") + "GB"
}
