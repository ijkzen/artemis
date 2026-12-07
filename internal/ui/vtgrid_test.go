package ui

import (
	"strings"
	"testing"
)

// The grid renders plain text, wrapping at the width and scrolling when
// the screen fills.
func TestVTGridWrapsAndScrolls(t *testing.T) {
	g := newVTGrid(10, 3)
	g.Write([]byte("0123456789abcdefghij"))
	if got := g.Text(); got != "0123456789\nabcdefghij" {
		t.Fatalf("screen = %q", got)
	}
	if len(g.scrollback) != 0 {
		t.Fatalf("scrollback = %d rows, want 0: the screen still holds the rows", len(g.scrollback))
	}
}

// Newlines, carriage returns, and tabs behave as a terminal's do.
func TestVTGridControls(t *testing.T) {
	g := newVTGrid(20, 4)
	g.Write([]byte("first\r\nsecond\tx"))
	if got := g.Text(); got != "first\nsecond  x" {
		t.Fatalf("screen = %q", got)
	}
	g.Write([]byte("\b!"))
	if got := g.Text(); got != "first\nsecond  !" {
		t.Errorf("after backspace = %q", got)
	}
}

// Cursor addressing (CUP) and erase (ED, EL) place and clear text.
func TestVTGridCursorAndErase(t *testing.T) {
	g := newVTGrid(20, 4)
	g.Write([]byte("zero\r\none\r\n\r\ntwo"))
	g.Write([]byte("\x1b[4;1Hreset"))
	if got := g.Text(); got != "zero\none\n\nreset" {
		t.Fatalf("after CUP = %q", got)
	}
	g.Write([]byte("\x1b[1;1Hzero\r\none\r\n\r\ntwo\x1b[4;1Hreset"))
	g.Write([]byte("\x1b[2J"))
	if got := g.Text(); got != "" {
		t.Fatalf("after ED 2 = %q", got)
	}
	// Erase to the end of the line clears it before what writes next.
	g.Write([]byte("keep\x1b[1;5H\x1b[Kdrop"))
	if got := g.Text(); got != "keepdrop" {
		t.Fatalf("after EL 0 = %q", got)
	}
}

// Basic SGR colors style the runs the renderer draws.
func TestVTGridSGR(t *testing.T) {
	g := newVTGrid(20, 2)
	g.Write([]byte("\x1b[31mred\x1b[0m plain"))
	runs := runsOf(g.cells[0])
	if len(runs) != 2 {
		t.Fatalf("runs = %d (%+v), want 2", len(runs), runs)
	}
	if runs[0].text != "red" || runs[0].fg != 1 {
		t.Fatalf("first run = %+v", runs[0])
	}
	if runs[1].text != " plain" || runs[1].fg != -1 {
		t.Fatalf("second run = %+v", runs[1])
	}
}

// OSC and private-mode sequences are skipped whole, and a multibyte rune
// split across chunks renders whole.
func TestVTGridSkipsOSCAndSplitsRunes(t *testing.T) {
	g := newVTGrid(20, 2)
	g.Write([]byte("\x1b]0;title\x07visible"))
	if got := g.Text(); got != "visible" {
		t.Fatalf("after OSC = %q", got)
	}
	g.Write([]byte("\x1b[?25hmore"))
	if got := g.Text(); got != "visiblemore" {
		t.Fatalf("after private mode = %q", got)
	}
	// A two-byte rune split across writes.
	g2 := newVTGrid(20, 2)
	g2.Write([]byte("h"))
	g2.Write([]byte{0xC3, 0xA9})
	if got := g2.Text(); got != "h\u00e9" {
		t.Fatalf("split rune = %q", got)
	}
}

// Text is the scrollback and screen's plain text, oldest first.
func (g *vtGrid) Text() string {
	var lines []string
	for _, row := range g.allRows() {
		var line strings.Builder
		for _, cell := range row {
			line.WriteRune(cell.r)
		}
		lines = append(lines, strings.TrimRight(line.String(), " "))
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines, "\n")
}

// A sequence split across Write chunks keeps its state: the parser holds
// the state and the pending bytes across the boundary, so colors, cursor
// addressing, and skipped OSC payloads survive a 16 KiB pump block.
func TestVTGridSequencesSpanChunks(t *testing.T) {
	sequence := []byte("\x1b[31mred\x1b[0m plain")
	for split := 1; split < len(sequence); split++ {
		g := newVTGrid(20, 2)
		g.Write(sequence[:split])
		g.Write(sequence[split:])
		runs := runsOf(g.cells[0])
		if len(runs) != 2 || runs[0].text != "red" || runs[0].fg != 1 || runs[1].text != " plain" {
			t.Fatalf("split %d: runs = %+v, want red(1) then plain", split, runs)
		}
	}

	// Cursor addressing split across chunks lands the text at the row the
	// sequence named.
	addressing := []byte("\x1b[4;1Hreset")
	for split := 1; split < len(addressing); split++ {
		g := newVTGrid(20, 4)
		g.Write([]byte("zero\r\none\r\n\r\ntwo"))
		g.Write(addressing[:split])
		g.Write(addressing[split:])
		if got := g.Text(); got != "zero\none\n\nreset" {
			t.Fatalf("split %d: after CUP = %q", split, got)
		}
	}

	// An OSC payload split across chunks is skipped whole.
	payload := []byte("\x1b]0;title\x07visible")
	for split := 1; split < len(payload); split++ {
		g := newVTGrid(20, 2)
		g.Write(payload[:split])
		g.Write(payload[split:])
		if got := g.Text(); got != "visible" {
			t.Fatalf("split %d: after OSC = %q", split, got)
		}
	}

	// The ESC-backslash OSC terminator splits too.
	terminated := []byte("\x1b]0;title\x1b\\visible")
	for split := 1; split < len(terminated); split++ {
		g := newVTGrid(20, 2)
		g.Write(terminated[:split])
		g.Write(terminated[split:])
		if got := g.Text(); got != "visible" {
			t.Fatalf("split %d: after ST = %q", split, got)
		}
	}
}

// An unterminated control sequence cannot hold the grid's carry forever.
func TestVTGridBoundsAnUnterminatedSequence(t *testing.T) {
	g := newVTGrid(20, 2)
	g.Write([]byte("\x1b]0;"))
	g.Write(make([]byte, 8192)) // an OSC that never terminates
	g.Write([]byte("after"))
	if got := g.Text(); got != "after" {
		t.Fatalf("after the unterminated OSC = %q", got)
	}
}
