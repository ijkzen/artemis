package agent

import (
	"bytes"
	"compress/zlib"
)

// Streaming repetition-loop detector parameters, verbatim from ZCode
// repetition-loop.ts:6-17 (window 4,000 chars, stride 256, deflate level 6
// ratio < 0.08, 16,000 trim to 8,000, >=5 duplicate tool calls per response).
const (
	repetitionWindowChars       = 4_000
	repetitionStepChars         = 256
	repetitionRatioThreshold    = 0.08
	repetitionTrimChars         = 16_000
	repetitionKeepChars         = 8_000
	duplicateToolsInOneResponse = 5
)

type repWindowBuffer struct {
	runes       []rune
	nextCheckAt int
}

// streamLoopDetector is instantiated once per provider stream read and is
// touched only by the stream reader goroutine.
type streamLoopDetector struct {
	buffers  map[string]*repWindowBuffer
	toolSigs map[string]int
}

func newStreamLoopDetector() *streamLoopDetector {
	return &streamLoopDetector{
		buffers:  make(map[string]*repWindowBuffer),
		toolSigs: make(map[string]int),
	}
}

// observeDelta appends one text or reasoning delta for the named stream and
// reports whether the tail window degenerated into a repetition loop.
func (d *streamLoopDetector) observeDelta(stream, delta string) bool {
	if d == nil || delta == "" {
		return false
	}
	b := d.buffers[stream]
	if b == nil {
		b = &repWindowBuffer{nextCheckAt: repetitionWindowChars}
		d.buffers[stream] = b
	}
	b.runes = append(b.runes, []rune(delta)...)
	if len(b.runes) > repetitionTrimChars {
		drop := len(b.runes) - repetitionKeepChars
		b.runes = append([]rune(nil), b.runes[drop:]...)
		b.nextCheckAt -= drop
		if b.nextCheckAt < repetitionWindowChars {
			b.nextCheckAt = repetitionWindowChars
		}
	}
	for len(b.runes) >= b.nextCheckAt {
		start := b.nextCheckAt - repetitionWindowChars
		window := string(b.runes[start:b.nextCheckAt])
		b.nextCheckAt += repetitionStepChars
		if deflateRatio(window) < repetitionRatioThreshold {
			return true
		}
	}
	return false
}

// observeToolCall records one complete tool call emitted in this response and
// reports when the same (toolName, canonicalInput) reaches 5 occurrences.
func (d *streamLoopDetector) observeToolCall(name, canonicalInput string) bool {
	if d == nil {
		return false
	}
	sig := name + "\x00" + canonicalInput
	d.toolSigs[sig]++
	return d.toolSigs[sig] >= duplicateToolsInOneResponse
}

func deflateRatio(text string) float64 {
	if text == "" {
		return 1
	}
	var buf bytes.Buffer
	w, err := zlib.NewWriterLevel(&buf, 6)
	if err != nil {
		return 1
	}
	if _, err := w.Write([]byte(text)); err != nil {
		_ = w.Close()
		return 1
	}
	if err := w.Close(); err != nil {
		return 1
	}
	return float64(buf.Len()) / float64(len(text))
}
