package tool

import (
	"bytes"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// utf8BOM is the UTF-8 byte order mark. Read strips it; write, edit, and patch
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
// lossily decoded text without the BOM. Non-UTF-8 byte sequences become U+FFFD
// (WHATWG TextDecoder replacement, like OpenCode V2), not transcoding; media
// and NUL-containing files are refused with binary_file.
func decodeText(data []byte, display string) (string, bool, *Error) {
	head := data
	if len(head) > mediaHeadBytes {
		head = head[:mediaHeadBytes]
	}
	if detectKind(head) != kindText {
		return "", false, binaryFileError(display)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return "", false, binaryFileError(display)
	}
	bom := bytes.HasPrefix(data, utf8BOM)
	if bom {
		data = data[len(utf8BOM):]
	}
	return decodeLossyUTF8(data), bom, nil
}

func binaryFileError(display string) *Error {
	return &Error{
		Type:     "binary_file",
		Message:  fmt.Sprintf("%s is a binary file (or contains NUL bytes); file text tools only handle text without NUL bytes.", display),
		Metadata: pathMetadata(display),
	}
}

// decodeLossyUTF8 decodes b the way JavaScript's non-fatal TextDecoder decodes
// UTF-8: each maximal ill-formed subsequence is replaced by one U+FFFD. Go's
// string(b) keeps invalid bytes and utf8.DecodeRune steps one byte per error,
// both of which differ from TextDecoder on truncated multi-byte sequences.
func decodeLossyUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	out := make([]byte, 0, len(b))
	decoder := lossyDecoder{}
	decoder.reset()
	for _, c := range b {
		out = decoder.push(c, out)
	}
	out = decoder.flush(out)
	return string(out)
}

// lossyDecoder is the incremental WHATWG UTF-8 decoding state machine. A zero
// decoder is ready after reset.
type lossyDecoder struct {
	remaining int
	codePoint rune
	lower     byte
	upper     byte
}

func (d *lossyDecoder) reset() {
	d.remaining = 0
	d.codePoint = 0
	d.lower = 0x80
	d.upper = 0xBF
}

func (d *lossyDecoder) push(b byte, dst []byte) []byte {
	if d.remaining == 0 {
		return d.lead(b, dst)
	}
	if b < d.lower || b > d.upper {
		d.reset()
		dst = utf8.AppendRune(dst, utf8.RuneError)
		return d.lead(b, dst)
	}
	d.lower, d.upper = 0x80, 0xBF
	d.codePoint = (d.codePoint << 6) | rune(b&0x3F)
	d.remaining--
	if d.remaining == 0 {
		dst = utf8.AppendRune(dst, d.codePoint)
		d.codePoint = 0
	}
	return dst
}

func (d *lossyDecoder) lead(b byte, dst []byte) []byte {
	d.lower, d.upper = 0x80, 0xBF
	switch {
	case b < 0x80:
		return append(dst, b)
	case b >= 0xC2 && b <= 0xDF:
		d.remaining = 1
		d.codePoint = rune(b & 0x1F)
	case b >= 0xE0 && b <= 0xEF:
		d.remaining = 2
		d.codePoint = rune(b & 0x0F)
		switch b {
		case 0xE0:
			d.lower = 0xA0
		case 0xED:
			d.upper = 0x9F
		}
	case b >= 0xF0 && b <= 0xF4:
		d.remaining = 3
		d.codePoint = rune(b & 0x07)
		switch b {
		case 0xF0:
			d.lower = 0x90
		case 0xF4:
			d.upper = 0x8F
		}
	default:
		return utf8.AppendRune(dst, utf8.RuneError)
	}
	return dst
}

func (d *lossyDecoder) flush(dst []byte) []byte {
	if d.remaining > 0 {
		dst = utf8.AppendRune(dst, utf8.RuneError)
		d.reset()
	}
	return dst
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
