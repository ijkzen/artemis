// Package shelltext turns a terminal byte stream into model-readable text. It
// serves foreground shell capture, background job logs, and similar
// non-interactive children: UTF-8 with replacement, no NULs, no ANSI escapes,
// LF endings, carriage-return progress collapsed to the last segment, and
// lines clamped at 2,000 characters.
package shelltext

import (
	"io"
	"strings"
	"unicode/utf8"
)

// MaxLineRunes is the per-line clamp shared by shell output and read.
const MaxLineRunes = 2000

// clampMarker ends a clamped line.
const clampMarker = "... (line truncated to 2000 chars)"

// Normalize applies the terminal-to-text rules to a complete stream.
func Normalize(raw []byte) string {
	var text strings.Builder
	writer := NewWriter(&text)
	_, _ = writer.Write(raw)
	_ = writer.Flush()
	return text.String()
}

// ClampLine truncates line to MaxLineRunes, appending the documented marker.
// longer forces the marker even when the rune count fits, which the read path
// uses when it already measured the rune count.
func ClampLine(line string, longer bool) string {
	if !longer && utf8.RuneCountInString(line) <= MaxLineRunes {
		return line
	}
	index := 0
	for n := 0; n < MaxLineRunes; n++ {
		if index >= len(line) {
			return line
		}
		_, size := utf8.DecodeRuneInString(line[index:])
		index += size
	}
	return line[:index] + clampMarker
}

// escapeState is the ANSI parser state.
type escapeState int

const (
	stateNormal escapeState = iota
	stateEsc
	stateCSI
	stateOSC
	stateOSCEsc
	stateString
	stateStringEsc
	stateCharset
)

// Writer normalizes a stream incrementally into dst. It is not safe for
// concurrent use; one child's output has one writer.
type Writer struct {
	dst io.Writer

	state   escapeState
	pending []byte // incomplete UTF-8 sequence

	line          strings.Builder
	lineRunes     int
	lineTruncated bool
	pendingCR     bool
}

// NewWriter returns a normalizer writing to dst.
func NewWriter(dst io.Writer) *Writer {
	return &Writer{dst: dst}
}

// Write implements io.Writer. It consumes all of p; an error from dst is
// returned so a full disk stops the caller.
func (w *Writer) Write(p []byte) (int, error) {
	for _, b := range p {
		if err := w.byte(b); err != nil {
			return len(p), err
		}
	}
	return len(p), nil
}

// Flush emits the final line and replaces an incomplete trailing rune.
func (w *Writer) Flush() error {
	if len(w.pending) > 0 {
		w.pending = nil
		if err := w.appendRune(utf8.RuneError); err != nil {
			return err
		}
	}
	if w.pendingCR {
		// A bare CR at the end leaves the segment after it, which is empty.
		w.line.Reset()
		w.lineRunes, w.lineTruncated, w.pendingCR = 0, false, false
	}
	if w.line.Len() == 0 {
		return nil
	}
	return w.emit(false)
}

// byte advances the ANSI state machine by one byte.
func (w *Writer) byte(b byte) error {
	switch w.state {
	case stateEsc:
		switch b {
		case '[':
			w.state = stateCSI
		case ']':
			w.state = stateOSC
		case 'P', 'X', '^', '_':
			w.state = stateString
		case '(', ')', '*', '+', '-', '.', '/', '#':
			w.state = stateCharset
		default:
			w.state = stateNormal
		}
		return nil
	case stateCSI:
		if b >= 0x40 && b <= 0x7e {
			w.state = stateNormal
		}
		return nil
	case stateOSC:
		switch b {
		case 0x07:
			w.state = stateNormal
		case 0x1b:
			w.state = stateOSCEsc
		}
		return nil
	case stateOSCEsc:
		if b == '\\' {
			w.state = stateNormal
		} else {
			w.state = stateOSC
		}
		return nil
	case stateString:
		if b == 0x1b {
			w.state = stateStringEsc
		}
		return nil
	case stateStringEsc:
		if b == '\\' {
			w.state = stateNormal
		} else {
			w.state = stateString
		}
		return nil
	case stateCharset:
		w.state = stateNormal
		return nil
	}

	// Normal text.
	switch b {
	case 0x1b:
		w.state = stateEsc
		return nil
	case 0x9b:
		w.state = stateCSI
		return nil
	case 0:
		return nil
	case '\r':
		w.pendingCR = true
		return nil
	case '\n':
		// CRLF is one newline; a bare CR collapses the line to its tail.
		return w.emit(true)
	}
	if b < utf8.RuneSelf {
		if w.pendingCR {
			w.line.Reset()
			w.lineRunes, w.lineTruncated, w.pendingCR = 0, false, false
		}
		return w.appendRune(rune(b))
	}

	w.pending = append(w.pending, b)
	if !utf8.FullRune(w.pending) {
		return nil
	}
	r, size := utf8.DecodeRune(w.pending)
	if !w.validRune(r, size) {
		return nil
	}
	w.pending = w.pending[size:]
	if w.pendingCR {
		w.line.Reset()
		w.lineRunes, w.lineTruncated, w.pendingCR = 0, false, false
	}
	return w.appendRune(r)
}

// validRune reports whether a decode produced a complete rune. An invalid
// single byte is replaced immediately; an incomplete tail waits for more.
func (w *Writer) validRune(r rune, size int) bool {
	if r != utf8.RuneError {
		return true
	}
	if size > 1 {
		return true
	}
	if len(w.pending) < utf8.UTFMax && !utf8.FullRune(w.pending) {
		return false
	}
	return true
}

// appendRune adds one rune to the current line, clamping after MaxLineRunes.
func (w *Writer) appendRune(r rune) error {
	if w.lineTruncated {
		return nil
	}
	if w.lineRunes >= MaxLineRunes {
		w.lineTruncated = true
		return nil
	}
	w.line.WriteRune(r)
	w.lineRunes++
	return nil
}

// emit writes the current line, with a newline when requested, and resets it.
func (w *Writer) emit(newline bool) error {
	w.pendingCR = false
	if w.line.Len() > 0 {
		if _, err := io.WriteString(w.dst, w.line.String()); err != nil {
			return err
		}
	}
	if w.lineTruncated {
		if _, err := io.WriteString(w.dst, clampMarker); err != nil {
			return err
		}
	}
	if newline {
		if _, err := io.WriteString(w.dst, "\n"); err != nil {
			return err
		}
	}
	w.line.Reset()
	w.lineRunes, w.lineTruncated = 0, false
	return nil
}
