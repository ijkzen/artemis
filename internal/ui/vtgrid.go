package ui

import (
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
)

// The minimal VT grid is the terminal renderer's fallback: a fixed
// columns-by-rows grid of styled cells with a bounded scrollback, fed the
// PTY stream's bytes. It parses the escape sequences a shell session
// throws at a drawer — cursor addressing, erases, basic SGR colors — and
// renders the buffer with ui primitives. It is a renderer, not an
// emulator: what it cannot parse it drops.

// vtScrollbackLines caps the grid's scrollback, and vtMaxSequence the
// bytes an unfinished control sequence may hold before the grid gives up
// on it: a stream that never terminates one cannot hold the carry forever.
const (
	vtScrollbackLines = 1000
	vtMaxSequence     = 4096
)

// vtCell is one grid cell: its rune and basic style.
type vtCell struct {
	r    rune
	fg   int // 0-15 ANSI, -1 default
	bg   int // 0-15 ANSI, -1 default
	bold bool
}

// vtCells is one row of cells, its own type for the scrollback's slices.
type vtCells = []vtCell

// vtGrid is the minimal VT grid. Its mu guards the cells: the socket's
// pump writes them from its goroutine while the view build renders them.
type vtGrid struct {
	mu         sync.Mutex
	cols, rows int
	cells      []vtCells
	scrollback []vtCells
	x, y       int
	savedX     int
	savedY     int
	fg, bg     int
	bold       bool
	// state and carry carry the parser across Write chunks: a sequence the
	// socket split over a pump block keeps its state and its pending bytes
	// here, so its parameters are never drawn as text.
	state vtState
	// carry holds a partial trailing rune or the pending bytes of an
	// unfinished escape sequence.
	carry []byte
}

// vtState is the parser's escape state.
type vtState int

const (
	vtGround vtState = iota
	vtEscape
	vtCSI
	vtOSC
	vtCharset
)

// vtPalette is the 16-color palette the grid draws with.
var vtPalette = [16]ui.Color{
	ui.RGB(0x55, 0x55, 0x55), // 0 black
	ui.RGB(0xcc, 0x66, 0x66), // 1 red
	ui.RGB(0xb5, 0xbd, 0x68), // 2 green
	ui.RGB(0xf0, 0xc6, 0x74), // 3 yellow
	ui.RGB(0x81, 0xa2, 0xbe), // 4 blue
	ui.RGB(0xb2, 0x94, 0xbb), // 5 magenta
	ui.RGB(0x8a, 0xbe, 0xb7), // 6 cyan
	ui.RGB(0xc5, 0xc8, 0xc6), // 7 white
	ui.RGB(0x7f, 0x7f, 0x7f), // 8 bright black
	ui.RGB(0xd5, 0x4f, 0x50), // 9 bright red
	ui.RGB(0xb9, 0xca, 0x87), // 10 bright green
	ui.RGB(0xf5, 0xd7, 0x90), // 11 bright yellow
	ui.RGB(0x81, 0xa2, 0xbe), // 12 bright blue
	ui.RGB(0xc5, 0x9b, 0xd1), // 13 bright magenta
	ui.RGB(0x8a, 0xbe, 0xb7), // 14 bright cyan
	ui.RGB(0xe0, 0xe0, 0xe0), // 15 bright white
}

// newVTGrid builds an empty grid at a size.
func newVTGrid(cols, rows int) *vtGrid {
	g := &vtGrid{cols: max(cols, 1), rows: max(rows, 1), fg: -1, bg: -1}
	g.clearAll()
	return g
}

// clearAll resets the screen.
func (g *vtGrid) clearAll() {
	g.cells = make([]vtCells, g.rows)
	for i := range g.cells {
		g.cells[i] = g.blankRow()
	}
	g.x, g.y = 0, 0
}

// blankRow is one row of default cells.
func (g *vtGrid) blankRow() vtCells {
	row := make(vtCells, g.cols)
	for i := range row {
		row[i] = vtCell{r: ' ', fg: -1, bg: -1}
	}
	return row
}

// Write feeds one chunk of the PTY stream's bytes. The parser's state and
// its pending bytes survive the chunk: an escape sequence the pump split
// over two reads finishes across the boundary, its bytes never drawn as
// text.
func (g *vtGrid) Write(p []byte) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.carry = append(g.carry, p...)
	for len(g.carry) > 0 {
		used := g.step(&g.state, g.carry)
		if used == 0 {
			break // the pending bytes want more of the stream
		}
		g.carry = g.carry[used:]
	}
	if len(g.carry) > vtMaxSequence {
		// An unterminated sequence cannot hold the grid forever.
		g.state = vtGround
		g.carry = g.carry[:0]
	}
}

// step consumes what the carry's head holds under one parser state,
// returning the bytes it used.
func (g *vtGrid) step(state *vtState, carry []byte) int {
	switch *state {
	case vtGround:
		return g.stepGround(state, carry)
	default:
		return g.stepControl(state, carry)
	}
}

// stepGround consumes printable runes and C0 controls.
func (g *vtGrid) stepGround(state *vtState, carry []byte) int {
	used := 0
	for used < len(carry) {
		b := carry[used]
		switch {
		case b == 0x1b:
			used++
			*state = vtEscape
			return used
		case b == '\n':
			used++
			g.lineFeed(false)
		case b == '\r':
			used++
			g.x = 0
		case b == '\t':
			used++
			g.x = min(((g.x/8)+1)*8, g.cols-1)
		case b == 0x08:
			used++
			g.x = max(g.x-1, 0)
		case b < 0x20 || b == 0x7f:
			used++ // an unhandled C0 control
		default:
			size := 1
			if b >= 0x80 {
				need := runeLenFor(b)
				if need == 0 {
					size = 1 // an invalid leading byte becomes U+FFFD
				} else if used+need > len(carry) {
					return used // keep the partial rune for the next chunk
				} else {
					size = need
				}
			}
			r, sizeDecoded := utf8.DecodeRune(carry[used : used+size])
			if r == utf8.RuneError && sizeDecoded <= 1 && size > 1 {
				r = '\uFFFD'
			}
			used += size
			g.putCell(r)
		}
	}
	return used
}

// runeLenFor is the byte length a leading byte asks for, 0 when invalid.
func runeLenFor(b byte) int {
	switch {
	case b&0xE0 == 0xC0:
		return 2
	case b&0xF0 == 0xE0:
		return 3
	case b&0xF8 == 0xF0:
		return 4
	}
	return 0
}

// stepControl consumes an escape dispatch, a charset byte, an OSC
// payload, or a CSI sequence from the carry's head, returning the bytes
// it used. Zero means the sequence is unfinished and wants more of the
// stream: the state and the carry wait for the next chunk.
func (g *vtGrid) stepControl(state *vtState, carry []byte) int {
	switch *state {
	case vtEscape:
		b := carry[0]
		*state = vtGround
		switch b {
		case '[':
			*state = vtCSI
		case ']':
			*state = vtOSC
		case '(', ')':
			*state = vtCharset
		case '7':
			g.savedX, g.savedY = g.x, g.y
		case '8':
			g.x = min(g.savedX, g.cols-1)
			g.y = min(g.savedY, g.rows-1)
		case 'D', 'E':
			g.lineFeed(b == 'E')
		case 'M':
			g.reverseLineFeed()
		case 'c':
			g.reset()
		}
		return 1
	case vtCharset:
		// One designator byte ends the sequence.
		*state = vtGround
		return 1
	case vtOSC:
		for i := 0; i < len(carry); i++ {
			switch carry[i] {
			case '\a':
				*state = vtGround
				return i + 1
			case 0x1b:
				if len(carry)-i < 2 {
					return i // the ST needs its second byte
				}
				if carry[i+1] == '\\' {
					*state = vtGround
					return i + 2
				}
				// Another escape inside the payload: skip it.
				i++
			}
		}
		return 0 // the terminator has not arrived
	case vtCSI:
		for i := 0; i < len(carry); i++ {
			if b := carry[i]; b >= 0x40 && b <= 0x7e {
				g.csi(b, carry[:i])
				*state = vtGround
				return i + 1
			}
		}
		return 0 // the final byte has not arrived
	default:
		*state = vtGround
		return 1
	}
}

// csi applies one CSI sequence. The carry holds the whole sequence with
// the final byte last.
func (g *vtGrid) csi(final byte, params []byte) {
	if strings.HasPrefix(string(params), "?") {
		return // private modes: the fallback leaves them alone
	}
	parsed := parseCSIParams(string(params))
	switch final {
	case 'H', 'f':
		row, col := 1, 1
		if len(parsed) > 0 && parsed[0] > 0 {
			row = parsed[0]
		}
		if len(parsed) > 1 && parsed[1] > 0 {
			col = parsed[1]
		}
		g.y = min(row-1, g.rows-1)
		g.x = min(col-1, g.cols-1)
	case 'A':
		g.y = max(g.y-paramAt(parsed, 1), 0)
	case 'B', 'e':
		g.y = min(g.y+paramAt(parsed, 1), g.rows-1)
	case 'C', 'a':
		g.x = min(g.x+paramAt(parsed, 1), g.cols-1)
	case 'D':
		g.x = max(g.x-paramAt(parsed, 1), 0)
	case 'G':
		col := paramAt(parsed, 1)
		g.x = min(max(col-1, 0), g.cols-1)
	case 'd':
		row := paramAt(parsed, 1)
		g.y = min(max(row-1, 0), g.rows-1)
	case 'J':
		switch rawParam(parsed, 0) {
		case 0:
			for row := g.y + 1; row < g.rows; row++ {
				g.cells[row] = g.blankRow()
			}
			g.clearFrom()
		case 1:
			for row := 0; row < g.y; row++ {
				g.cells[row] = g.blankRow()
			}
			g.clearTo()
		default:
			g.clearAll()
			g.scrollback = nil
		}
	case 'K':
		switch rawParam(parsed, 0) {
		case 0:
			g.clearFrom()
		case 1:
			g.clearTo()
		default:
			g.cells[g.y] = g.blankRow()
		}
	case 'm':
		g.sgr(parsed)
	case 's':
		g.savedX, g.savedY = g.x, g.y
	case 'u':
		g.x, g.y = min(g.savedX, g.cols-1), min(g.savedY, g.rows-1)
	}
}

// parseCSIParams splits a CSI head's parameter string.
func parseCSIParams(head string) []int {
	fields := strings.FieldsFunc(head, func(r rune) bool { return r == ';' })
	params := make([]int, 0, len(fields))
	for _, field := range fields {
		value := 0
		for _, r := range field {
			if r < '0' || r > '9' {
				value = -1
				break
			}
			value = value*10 + int(r-'0')
		}
		params = append(params, value)
	}
	return params
}

// paramAt reads the i-th parameter, one when absent or zero, as the
// movement sequences' defaults are.
func paramAt(params []int, i int) int {
	if i < len(params) && params[i] > 0 {
		return params[i]
	}
	return 1
}

// rawParam reads the i-th parameter, zero when absent or invalid, as the
// erase sequences' zero is meaningful.
func rawParam(params []int, i int) int {
	if i < len(params) && params[i] >= 0 {
		return params[i]
	}
	return 0
}

// clearFrom erases from the cursor to the line's end.
func (g *vtGrid) clearFrom() {
	for col := g.x; col < g.cols; col++ {
		g.cells[g.y][col] = vtCell{r: ' ', fg: -1, bg: -1}
	}
}

// clearTo erases from the line's start to the cursor, inclusive.
func (g *vtGrid) clearTo() {
	for col := 0; col <= g.x && col < g.cols; col++ {
		g.cells[g.y][col] = vtCell{r: ' ', fg: -1, bg: -1}
	}
}

// sgr applies one SGR parameter list.
func (g *vtGrid) sgr(params []int) {
	if len(params) == 0 {
		params = []int{0}
	}
	for i := 0; i < len(params); i++ {
		switch {
		case params[i] == 0:
			g.fg, g.bg, g.bold = -1, -1, false
		case params[i] == 1:
			g.bold = true
		case params[i] == 22:
			g.bold = false
		case params[i] == 39:
			g.fg = -1
		case params[i] == 49:
			g.bg = -1
		case params[i] >= 30 && params[i] <= 37:
			g.fg = params[i] - 30
		case params[i] >= 40 && params[i] <= 47:
			g.bg = params[i] - 40
		case params[i] >= 90 && params[i] <= 97:
			g.fg = params[i] - 90 + 8
		case params[i] >= 100 && params[i] <= 107:
			g.bg = params[i] - 100 + 8
		case params[i] == 38 || params[i] == 48:
			// Extended color: skip its arguments.
			if i+1 < len(params) && params[i+1] == 5 {
				i += 2
			} else {
				i += 4
			}
		}
	}
}

// putCell writes one rune at the cursor and advances, wrapping at the
// line's end.
func (g *vtGrid) putCell(r rune) {
	g.cells[g.y][g.x] = vtCell{r: r, fg: g.fg, bg: g.bg, bold: g.bold}
	g.x++
	if g.x >= g.cols {
		// A wrap moves to the next line at column zero; the shell's line
		// discipline handles what its own CRLF does.
		g.lineFeed(false)
		g.x = 0
	}
}

// lineFeed moves down a row, scrolling when the screen is full. A carriage
// return with it goes back to column zero.
func (g *vtGrid) lineFeed(returnColumn bool) {
	if returnColumn {
		g.x = 0
	}
	g.y++
	if g.y >= g.rows {
		g.y = g.rows - 1
		g.scrollRow()
	}
}

// scrollRow pushes the top row into the scrollback and blanks the bottom.
func (g *vtGrid) scrollRow() {
	g.scrollback = append(g.scrollback, g.cells[0])
	if len(g.scrollback) > vtScrollbackLines {
		g.scrollback = g.scrollback[1:]
	}
	copy(g.cells, g.cells[1:])
	g.cells[g.rows-1] = g.blankRow()
}

// reverseLineFeed inserts a blank row above the cursor.
func (g *vtGrid) reverseLineFeed() {
	g.cells = append(g.cells[:g.y+1], g.cells[g.y:g.rows-1]...)
	g.cells[g.y] = g.blankRow()
}

// reset restores the parser and screen to their start.
func (g *vtGrid) reset() {
	g.fg, g.bg, g.bold = -1, -1, false
	g.savedX, g.savedY = 0, 0
	g.clearAll()
}

// renderRows is the run list the view draws: the scrollback and the
// screen, each merged into styled runs under the lock.
func (g *vtGrid) renderRows() [][]vtRun {
	g.mu.Lock()
	defer g.mu.Unlock()
	all := g.allRows()
	out := make([][]vtRun, len(all))
	for i, row := range all {
		out[i] = runsOf(row)
	}
	return out
}

// allRows returns the scrollback and the screen, oldest first. The caller
// holds the lock.
func (g *vtGrid) allRows() []vtCells {
	all := make([]vtCells, 0, len(g.scrollback)+g.rows)
	all = append(all, g.scrollback...)
	all = append(all, g.cells...)
	return all
}

// render builds the grid into c: one run of same-styled cells per Text,
// one row per line. The runs are built under the lock, so the pump's
// writes and the view's reads never touch the same cells.
func (g *vtGrid) render(c *ui.Context, t *ui.Theme) {
	rows := g.renderRows()
	for ri, runs := range rows {
		ri := ri
		if len(runs) == 0 {
			continue
		}
		ui.Row(c.Key("vt-row-" + itoa(ri))).AlignItems(ui.Center).Children(func() {
			for _, run := range runs {
				text := ui.Text(c, run.text).FontSize(12)
				if run.bold {
					text.Bold()
				}
				if run.fg >= 0 {
					text.TextColor(vtPalette[run.fg])
				}
				if run.bg >= 0 {
					text.Background(vtPalette[run.bg])
				}
				if run.text == "" {
					text.TextColor(t.TextMuted)
				}
			}
		})
	}
}

// vtRun is one same-styled run of a row.
type vtRun struct {
	text string
	fg   int
	bg   int
	bold bool
}

// runsOf merges a row into runs of the same style, dropping trailing
// blanks.
func runsOf(row vtCells) []vtRun {
	end := len(row)
	for end > 0 && (row[end-1].r == ' ' || row[end-1].r == 0) {
		end--
	}
	if end == 0 {
		return nil
	}
	var runs []vtRun
	var current vtRun
	var builder strings.Builder
	flush := func() {
		current.text = builder.String()
		runs = append(runs, current)
		builder.Reset()
	}
	for i := 0; i < end; i++ {
		cell := row[i]
		if i > 0 && (cell.fg != current.fg || cell.bg != current.bg || cell.bold != current.bold) {
			flush()
		}
		current = vtRun{fg: cell.fg, bg: cell.bg, bold: cell.bold}
		builder.WriteRune(cell.r)
	}
	flush()
	return runs
}
