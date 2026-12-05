package tool

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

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

// boundResultText keeps the first 2,000 lines and 50 KiB of one tool result.
func boundResultText(text string) boundedText {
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
