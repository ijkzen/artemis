package tool

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// Result budget from the core-tool contract (§1.5). It is the same page and
// byte budget read uses; keep the two in step.
const (
	maxResultLines = maxReadLines
	maxResultBytes = maxReadBytes
)

// captureBuffer keeps the first limit bytes of a stream and drains the rest.
// Draining matters: stopping would block the child on a full pipe.
type captureBuffer struct {
	buffer   bytes.Buffer
	limit    int
	overflow bool
}

func newCaptureBuffer(limit int) *captureBuffer {
	return &captureBuffer{limit: limit}
}

// Write implements io.Writer.
func (c *captureBuffer) Write(p []byte) (int, error) {
	remaining := c.limit - c.buffer.Len()
	if remaining <= 0 {
		c.overflow = c.overflow || len(p) > 0
		return len(p), nil
	}
	take := len(p)
	if take > remaining {
		take = remaining
	}
	if take < len(p) {
		c.overflow = true
	}
	c.buffer.Write(p[:take])
	return len(p), nil
}

// Bytes returns the captured prefix.
func (c *captureBuffer) Bytes() []byte { return c.buffer.Bytes() }

// Len returns the captured byte count.
func (c *captureBuffer) Len() int { return c.buffer.Len() }

// Overflow reports that the stream was longer than the capture limit.
func (c *captureBuffer) Overflow() bool { return c.overflow }

// normalizeShellOutput turns a terminal byte stream into model-readable text:
// UTF-8 with replacement, no NULs, no ANSI CSI/OSC sequences, LF endings,
// carriage-return progress collapsed to the last segment, and lines clamped at
// 2,000 characters.
func normalizeShellOutput(raw []byte, overflow bool) string {
	text := strings.ToValidUTF8(string(raw), "\uFFFD")
	text = strings.ReplaceAll(text, "\x00", "")
	text = stripANSI(text)
	text = strings.ReplaceAll(text, "\r\n", "\n")

	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if index := strings.LastIndexByte(line, '\r'); index >= 0 {
			line = line[index+1:]
		}
		lines[i] = clampLine(line, utf8.RuneCountInString(line) > maxReadLineRunes)
	}
	text = strings.Join(lines, "\n")
	if overflow {
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		text += fmt.Sprintf("[output truncated at %d MiB]", maxShellCapture>>20)
	}
	return text
}

// stripANSI removes CSI, OSC, and two-byte escape sequences.
func stripANSI(text string) string {
	if !strings.ContainsRune(text, 0x1b) && !strings.ContainsRune(text, 0x9b) {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); i++ {
		switch c := text[i]; c {
		case 0x1b:
			i = skipEscape(text, i)
		case 0x9b: // 8-bit CSI
			i = skipCSI(text, i+1)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// skipEscape consumes one escape sequence starting at the ESC byte and
// returns the index of its last byte.
func skipEscape(text string, esc int) int {
	if esc+1 >= len(text) {
		return esc
	}
	switch text[esc+1] {
	case '[':
		return skipCSI(text, esc+2)
	case ']':
		return skipOSC(text, esc+2)
	case 'P', 'X', '^', '_': // DCS, SOS, PM, APC
		return skipStringTerminated(text, esc+2)
	case '(', ')', '*', '+', '-', '.', '/', '#':
		// Character-set designations are ESC, a designator, and one byte.
		if esc+2 < len(text) {
			return esc + 2
		}
		return len(text) - 1
	default:
		return esc + 1
	}
}

// skipCSI consumes parameters and intermediates through the final byte in
// 0x40–0x7e.
func skipCSI(text string, start int) int {
	for i := start; i < len(text); i++ {
		if text[i] >= 0x40 && text[i] <= 0x7e {
			return i
		}
	}
	return len(text) - 1
}

// skipOSC consumes through BEL or the two-byte ST terminator.
func skipOSC(text string, start int) int {
	for i := start; i < len(text); i++ {
		if text[i] == 0x07 {
			return i
		}
		if text[i] == 0x1b && i+1 < len(text) && text[i+1] == '\\' {
			return i + 1
		}
	}
	return len(text) - 1
}

// skipStringTerminated consumes a device-control string through ST.
func skipStringTerminated(text string, start int) int {
	for i := start; i < len(text); i++ {
		if text[i] == 0x1b && i+1 < len(text) && text[i+1] == '\\' {
			return i + 1
		}
	}
	return len(text) - 1
}

// boundedText is one result after the inline cap.
type boundedText struct {
	// Prefix is the leading text that fits.
	Prefix string
	// Lines is how many lines Prefix contains.
	Lines int
	// Total is how many lines the full text contains.
	Total int
	// Truncated reports that text did not fit.
	Truncated bool
}

// boundShellOutput keeps the first 2,000 lines and 50 KiB.
func boundShellOutput(text string) boundedText {
	out := boundedText{Total: countLines(text)}
	if text == "" {
		return out
	}
	var b strings.Builder
	offset := 0
	lines := 0
	bytesWritten := 0
	for offset < len(text) {
		end := strings.IndexByte(text[offset:], '\n')
		var line string
		next := len(text)
		if end < 0 {
			line = text[offset:]
		} else {
			line = text[offset : offset+end+1]
			next = offset + end + 1
		}
		if lines >= maxResultLines || (lines > 0 && bytesWritten+len(line) > maxResultBytes) {
			out.Truncated = true
			break
		}
		b.WriteString(line)
		bytesWritten += len(line)
		lines++
		offset = next
	}
	out.Prefix = b.String()
	out.Lines = lines
	if offset < len(text) {
		out.Truncated = true
	}
	return out
}

// truncatedNotice appends the documented marker to a bounded prefix.
func truncatedNotice(bounded boundedText, outputPath string) string {
	prefix := bounded.Prefix
	if prefix != "" && !strings.HasSuffix(prefix, "\n") {
		prefix += "\n"
	}
	if outputPath == "" {
		return prefix + fmt.Sprintf("[showing lines 1-%d of %d; full output was not saved]", bounded.Lines, bounded.Total)
	}
	return prefix + fmt.Sprintf("[showing lines 1-%d of %d; full output saved to %s]", bounded.Lines, bounded.Total, outputPath)
}

// spillToolOutput writes the full normalized output under the state
// directory's tool-output root. It returns the path, or "" when spilling is
// unavailable or fails.
func spillToolOutput(dir, callID, text string) string {
	if dir == "" || callID == "" || !filepath.IsLocal(callID) {
		return ""
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ""
	}
	path := filepath.Join(dir, callID)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		_ = os.Remove(path)
		return ""
	}
	return path
}
