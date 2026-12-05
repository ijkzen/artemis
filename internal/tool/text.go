package tool

import (
	"bytes"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// utf8BOM is the UTF-8 byte order mark. Read strips it; write and edit
// re-emit exactly one BOM when the file had one or the model supplied one.
var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// splitBOM separates a leading UTF-8 BOM from text.
func splitBOM(value string) (string, bool) {
	if strings.HasPrefix(value, "\ufeff") {
		return strings.TrimPrefix(value, "\ufeff"), true
	}
	return value, false
}

// encodeText returns text's bytes with exactly one BOM when bom is set.
func encodeText(text string, bom bool) []byte {
	if !bom {
		return []byte(text)
	}
	out := make([]byte, 0, len(utf8BOM)+len(text))
	out = append(out, utf8BOM...)
	out = append(out, text...)
	return out
}

// decodeText classifies a file's bytes the same way read does and returns its
// text without the BOM. A file write or edit cannot handle is refused with the
// matching typed error.
func decodeText(data []byte, display string) (string, bool, *Error) {
	head := data
	if len(head) > mediaHeadBytes {
		head = head[:mediaHeadBytes]
	}
	kind, refusal := detectKind(head, display)
	if refusal != nil {
		return "", false, refusal
	}
	if kind != kindText {
		return "", false, binaryFileError(display)
	}
	// detectKind only saw the head. NUL is valid UTF-8, so scan the whole
	// buffer before treating the file as text.
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return "", false, binaryFileError(display)
	}
	bom := bytes.HasPrefix(data, utf8BOM)
	if bom {
		data = data[len(utf8BOM):]
	}
	return string(data), bom, nil
}

func binaryFileError(display string) *Error {
	return &Error{
		Type:     "binary_file",
		Message:  fmt.Sprintf("%s is a binary file; write and edit only handle UTF-8 text.", display),
		Metadata: pathMetadata(display),
	}
}

// dominantEnding reports the line ending a file mostly uses. A file with no
// newlines is treated as LF.
func dominantEnding(value string) string {
	crlf := strings.Count(value, "\r\n")
	lf := strings.Count(value, "\n") - crlf
	if crlf > lf {
		return "\r\n"
	}
	return "\n"
}

// normalizeEndings converts every CRLF to LF and then every LF to the file's
// ending. Edit uses it on both search strings so a model can emit LF while
// the file is CRLF.
func normalizeEndings(value, ending string) string {
	value = strings.ReplaceAll(value, "\r\n", "\n")
	if ending == "\r\n" {
		return strings.ReplaceAll(value, "\n", "\r\n")
	}
	return value
}

// countLines counts logical lines: a non-empty unterminated final line counts.
func countLines(value string) int {
	if value == "" {
		return 0
	}
	count := strings.Count(value, "\n")
	if !strings.HasSuffix(value, "\n") {
		count++
	}
	return count
}

// typographyRune maps the typographic variants a model or a document commonly
// uses onto their ASCII equivalent. Every mapping is one rune to one rune, so
// normalized offsets still line up with the original text.
func typographyRune(r rune) rune {
	switch r {
	case '\u2018', '\u2019', '\u201a', '\u201b':
		return '\''
	case '\u201c', '\u201d', '\u201e', '\u201f':
		return '"'
	case '\u2010', '\u2011', '\u2012', '\u2013', '\u2014', '\u2015', '\u2212':
		return '-'
	case '\u00a0', '\u2002', '\u2003', '\u2004', '\u2005', '\u2006',
		'\u2007', '\u2008', '\u2009', '\u200a', '\u202f', '\u205f', '\u3000':
		return ' '
	default:
		return r
	}
}

// normalizeTypography applies typographyRune to every rune of value.
func normalizeTypography(value string) string {
	runes := []rune(value)
	changed := false
	for i, r := range runes {
		if mapped := typographyRune(r); mapped != r {
			runes[i] = mapped
			changed = true
		}
	}
	if !changed {
		return value
	}
	return string(runes)
}

// trimLineEnd removes trailing whitespace, which is what edit's third
// matching pass ignores. Leading indentation still matters.
func trimLineEnd(value string) string {
	return strings.TrimRightFunc(value, unicode.IsSpace)
}

// sourceLine is one line of an edit source, with byte offsets into the
// original text.
type sourceLine struct {
	start      int
	end        int
	contentEnd int
	text       string
	newline    bool
}

// splitSourceLines returns the file's lines including their terminator
// offsets. A trailing newline does not create an extra empty line.
func splitSourceLines(value string) []sourceLine {
	if value == "" {
		return nil
	}
	var lines []sourceLine
	start := 0
	for start < len(value) {
		index := strings.IndexByte(value[start:], '\n')
		if index < 0 {
			text := value[start:]
			contentEnd := len(value)
			if strings.HasSuffix(text, "\r") {
				contentEnd--
			}
			lines = append(lines, sourceLine{
				start: start, end: len(value), contentEnd: contentEnd, text: text,
			})
			break
		}
		text := value[start : start+index]
		contentEnd := start + index
		if strings.HasSuffix(text, "\r") {
			contentEnd--
		}
		lines = append(lines, sourceLine{
			start: start, end: start + index + 1, contentEnd: contentEnd, text: text, newline: true,
		})
		start += index + 1
	}
	return lines
}
