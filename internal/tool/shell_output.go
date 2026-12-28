package tool

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/ijkzen/artemis/internal/shelltext"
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

// normalizedShellOutput turns a captured foreground run into model-readable
// text and marks a capture that hit its in-memory cap.
func normalizedShellOutput(raw []byte, overflow bool) string {
	text := shelltext.Normalize(raw)
	if overflow {
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		text += fmt.Sprintf("[output truncated at %d MiB]", maxShellCapture>>20)
	}
	return text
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

// boundResultText keeps the first maxLines lines and maxBytes bytes of one
// tool result. Non-positive limits fall back to package defaults.
func boundResultText(text string, maxLines, maxBytes int) boundedText {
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
		if lines >= maxLines || (lines > 0 && bytesWritten+len(line) > maxBytes) {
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

// shellTruncationMarker builds the middle omission marker for head+tail shell
// results (mini-SWE-agent 5K+5K / ZCode truncateMiddleForModel pattern).
func shellTruncationMarker(omittedLines int, outputPath string) string {
	if outputPath == "" {
		return fmt.Sprintf("[... %d lines omitted (showing head and tail); full output was not saved]", omittedLines)
	}
	return fmt.Sprintf("[... %d lines omitted (showing head and tail); full output saved to %s. Read or grep that file for omitted lines.]", omittedLines, outputPath)
}

// boundShellHeadTail keeps both the head and tail of an oversized shell output
// within maxLines and maxBytes (reserving one line and marker bytes for the
// middle omission marker). Spilling to outputPath happens before this call so
// the marker can point at the full text. It returns the formatted text and
// whether truncation occurred.
func boundShellHeadTail(text string, maxLines, maxBytes int, outputPath string) (string, bool) {
	if maxLines <= 0 {
		maxLines = maxResultLines
	}
	if maxBytes <= 0 {
		maxBytes = maxResultBytes
	}
	if len(text) <= maxBytes && countLines(text) <= maxLines {
		return text, false
	}

	lineCap, byteCap := maxLines, maxBytes
	var out string
	for attempt := 0; attempt < 4; attempt++ {
		markerReserve := len(shellTruncationMarker(0, outputPath)) + 16
		availB := byteCap - markerReserve - 2 // surrounding newlines
		if availB < 0 {
			availB = 0
		}
		availL := lineCap - 1 // marker occupies one line
		if availL < 0 {
			availL = 0
		}
		headEnd := headByteIndex(text, availB/2, availL/2)
		tailStart := tailByteIndex(text, availB-availB/2, availL-availL/2)
		if tailStart < headEnd {
			mid := headByteIndex(text, len(text)/2, availL/2)
			headEnd = mid
			if tailStart < headEnd {
				tailStart = min(len(text), headEnd)
			}
		}

		headPart := text[:headEnd]
		tailPart := text[tailStart:]
		if headPart != "" && !strings.HasSuffix(headPart, "\n") {
			headPart += "\n"
		}
		omitted := countLines(text[headEnd:tailStart])
		marker := shellTruncationMarker(omitted, outputPath)
		switch {
		case headPart != "" && tailPart != "":
			out = headPart + marker + "\n" + tailPart
		case headPart != "":
			out = headPart + marker
		case tailPart != "":
			out = marker + "\n" + tailPart
		default:
			out = marker
		}
		if len(out) <= maxBytes && countLines(out) <= maxLines {
			return out, true
		}
		overB := len(out) - maxBytes
		if overB < 16 {
			overB = 16
		}
		byteCap -= overB
		overL := countLines(out) - maxLines
		if overL < 1 {
			overL = 1
		}
		lineCap -= overL
		if byteCap < 0 {
			byteCap = 0
		}
		if lineCap < 0 {
			lineCap = 0
		}
	}
	return out, true
}

// headByteIndex returns a byte offset <= len(text) covering at most maxB bytes
// and maxL complete lines. When the first line alone exceeds maxB it cuts at
// maxB on a rune boundary so a single giant line still yields a preview.
func headByteIndex(text string, maxB, maxL int) int {
	if maxB <= 0 || maxL <= 0 || text == "" {
		return 0
	}
	end, lines := 0, 0
	for end < len(text) && lines < maxL {
		nl := strings.IndexByte(text[end:], '\n')
		next := len(text)
		if nl >= 0 {
			next = end + nl + 1
		}
		if next > maxB {
			break
		}
		end = next
		lines++
	}
	if end == 0 {
		end = min(len(text), maxB)
		for end > 0 && end < len(text) && !utf8.RuneStart(text[end]) {
			end--
		}
	}
	return end
}

// tailByteIndex returns a byte offset >= 0 covering at most maxB bytes and
// maxL trailing lines, aligned to a rune start.
func tailByteIndex(text string, maxB, maxL int) int {
	n := len(text)
	if maxB <= 0 || maxL <= 0 {
		return n
	}
	w := n - maxB
	if w < 0 {
		w = 0
	}
	if w > 0 {
		if nl := strings.IndexByte(text[w:], '\n'); nl >= 0 {
			w = w + nl + 1
		} else {
			w = n
		}
	}
	lines := countLines(text[w:])
	for lines > maxL && w < n {
		nl := strings.IndexByte(text[w:], '\n')
		if nl < 0 {
			break
		}
		w += nl + 1
		lines--
	}
	for w < n && !utf8.RuneStart(text[w]) {
		w++
	}
	return w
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

// outputCaps resolves the effective inline tool output caps for env.
func outputCaps(env *Env) (int, int) {
	maxLines, maxBytes := maxResultLines, maxResultBytes
	if env != nil {
		if env.ToolOutputMaxLines > 0 {
			maxLines = int(env.ToolOutputMaxLines)
		}
		if env.ToolOutputMaxBytes > 0 {
			maxBytes = int(env.ToolOutputMaxBytes)
		}
	}
	if maxLines <= 0 {
		maxLines = maxResultLines
	}
	if maxBytes <= 0 {
		maxBytes = maxResultBytes
	}
	return maxLines, maxBytes
}

// shellTimeoutLimits resolves default and maximum shell timeouts for env.
func shellTimeoutLimits(env *Env) (int64, int64) {
	defMs, maxMs := int64(shellDefaultTimeout), int64(shellMaxTimeout)
	if env != nil {
		if env.ShellDefaultTimeoutMs > 0 {
			defMs = env.ShellDefaultTimeoutMs
		}
		if env.ShellMaxTimeoutMs > 0 {
			maxMs = env.ShellMaxTimeoutMs
		}
	}
	return defMs, maxMs
}
