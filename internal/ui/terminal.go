package ui

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The terminal panel follows the reference ZCode terminal: a resizable
// panel under the conversation that starts a terminal for the workspace
// the first time it opens, keeps one tab per PTY, and closes the panel
// with its last tab. The renderer is MyGo's terminal (a real terminal:
// keyboard, selection, copy/paste, links, scrollback), with the minimal
// VT grid when the native terminal library is unavailable. A socket that
// drops is reattached with a fresh ticket — the server replays the ring —
// and closing the panel never kills a PTY: only closing a tab does.

// TerminalWidget is one terminal renderer the panel shows.
type TerminalWidget interface {
	// View builds the renderer into c. focus puts the keyboard in it, the
	// way a click would. It runs inside the view build.
	View(c *ui.Context, focus bool)
	// Close stops the renderer and releases its socket.
	Close()
	// Done closes once the renderer's stream ended.
	Done() <-chan struct{}
}

// The panel's geometry and lifecycle constants: the reference tab strip
// (28 high, 4 apart, 144 at most), the card's p-3/pb-2 insets (12 around,
// 8 under) on the 4/8 scale, the 4 DIPs of outer breathing room around
// the card (the h-1 resize strip above and the shell's pr-1/pb-1 and
// sidebar w-1 handle gutters), a terminal that starts at 30% of the
// content column and keeps 12–80% of it, and the bounded reattach
// attempts after a socket drops.
const (
	terminalTabHeight        = 28
	terminalTabGap           = 4
	terminalTabMaxWidth      = 144
	terminalPanelPadX        = 12
	terminalPanelPadBottom   = 8
	terminalPanelGap         = 8
	terminalPanelOuterInset  = 4
	terminalBodyMinHeight    = 120
	terminalContentMinHeight = 160
	terminalPercentDefault   = 30
	terminalPercentMin       = 12
	terminalPercentMax       = 80
	terminalPrefsSettle      = 500 * time.Millisecond
	// terminalAnimation is the panel's open and close motion, in the
	// sidebar's 150–200 ms band: the panel grows to and shrinks from its
	// saved height while its renderer keeps that height, so opening a
	// terminal never resizes the shell's grid.
	terminalAnimation  = 180 * time.Millisecond
	terminalAttempts   = 5
	terminalRetryPause = 300 * time.Millisecond
)

// terminalTab is one PTY the panel shows as a tab.
type terminalTab struct {
	workspace string
	id        string
	workdir   string
	shell     string
	// index numbers the tab in its workspace the way the reference does:
	// the smallest free number, kept until the tab closes.
	index int

	// status is attaching, reconnecting, or failed; note carries the
	// failure's detail. A tab with no widget and an empty status attaches
	// on the next frame.
	status string
	note   string

	widget  TerminalWidget
	stream  *clientkit.PTYStream
	attempt int
	// seq orders the tab against list fetches: a tab this client started
	// after a fetch began is newer than the fetched list and outlives it.
	seq int64
	// closed marks a tab the panel dropped: a late attach must release
	// what it built instead of handing it a widget nobody shows.
	closed bool
}

// terminalFailure is a workspace's last list or create failure.
type terminalFailure struct {
	code   string // "create" or "list"
	detail string
}

// terminalRenderer picks the renderer for one attached socket: the
// injected factory, the MyGo terminal, then the minimal VT grid. A
// fallback is not an error — the panel renders something.
func (d *Desktop) terminalRenderer(conn io.ReadWriteCloser, factory func(io.ReadWriteCloser) (TerminalWidget, error)) (TerminalWidget, error) {
	if factory != nil {
		if widget, err := factory(conn); err == nil {
			return widget, nil
		}
		// The app's chosen renderer failed: the grid fallback renders,
		// and the panel keeps working.
		return newGridWidget(conn, 80, 24), nil
	}
	widget, err := defaultTerminalFactory(conn)
	if err != nil {
		return newGridWidget(conn, 80, 24), nil
	}
	return widget, nil
}

// defaultTerminalFactory builds the MyGo terminal over the socket with the
// reference terminal's colors and font, or the minimal VT grid when the
// native terminal library is unavailable.
func defaultTerminalFactory(conn io.ReadWriteCloser) (TerminalWidget, error) {
	if term, err := terminal.New(terminal.Options{
		Conn:       conn,
		Scrollback: 10 << 20,
		Font: terminal.Font{
			Family: terminalFontFamily,
			Size:   13,
		},
		// The reference gives every terminal the same palette in both
		// appearances, switching only the page colors; the view picks by
		// the window's appearance.
		Theme:     terminalTheme(false),
		DarkTheme: terminalTheme(true),
		// The panel already insets the grid by 12 DIPs; the terminal adds
		// no padding of its own, as the reference xterm has none.
		Padding: terminal.Padding{X: -1, Y: -1},
	}); err == nil {
		return &mygoWidget{term: term}, nil
	}
	return newGridWidget(conn, 80, 24), nil
}

// terminalFontFamily is the reference terminal's font stack: the platform
// monospaced font, then the usual fallbacks.
const terminalFontFamily = "SF Mono, Menlo, Monaco, Consolas, Cascadia Mono, monospace"

// terminalTheme is the reference terminal palette. The Zai theme points
// --color-terminal-bg at --color-background (styles.css .theme-zai-dark /
// .theme-zai-light), so the terminal canvas paints the same page color as
// the card around it and never draws a darker inner rectangle; ANSI hues
// and the sky selection stay on the terminal's own palette.
func terminalTheme(dark bool) *terminal.Theme {
	if dark {
		return &terminal.Theme{
			Foreground: ui.Hex("#fafafa"),
			Background: clientui.DarkTheme().Background,
			Cursor:     ui.Hex("#fafafa"),
			CursorText: ui.Hex("#0a0a0a"),
			Selection:  ui.RGBA(0x0e, 0xa5, 0xe9, 0.26),
			Palette: [16]ui.Color{
				ui.Hex("#262626"), ui.Hex("#dc2626"), ui.Hex("#16a34a"), ui.Hex("#ca8a04"),
				ui.Hex("#0284c7"), ui.Hex("#c026d3"), ui.Hex("#0891b2"), ui.Hex("#e5e5e5"),
				ui.Hex("#737373"), ui.Hex("#dc2626"), ui.Hex("#16a34a"), ui.Hex("#ca8a04"),
				ui.Hex("#0284c7"), ui.Hex("#c026d3"), ui.Hex("#0891b2"), ui.Hex("#fafafa"),
			},
		}
	}
	return &terminal.Theme{
		Foreground: ui.Hex("#0a0a0a"),
		Background: clientui.LightTheme().Background,
		Cursor:     ui.Hex("#0a0a0a"),
		CursorText: ui.Hex("#fafafa"),
		Selection:  ui.RGBA(0x0e, 0xa5, 0xe9, 0.32),
		Palette: [16]ui.Color{
			ui.Hex("#404040"), ui.Hex("#ef4444"), ui.Hex("#22c55e"), ui.Hex("#eab308"),
			ui.Hex("#0ea5e9"), ui.Hex("#d946ef"), ui.Hex("#06b6d4"), ui.Hex("#737373"),
			ui.Hex("#737373"), ui.Hex("#ef4444"), ui.Hex("#22c55e"), ui.Hex("#eab308"),
			ui.Hex("#0ea5e9"), ui.Hex("#d946ef"), ui.Hex("#06b6d4"), ui.Hex("#0a0a0a"),
		},
	}
}

// formatShellLabel names the shell the reference way: the executable's
// base name, PowerShell spelled out.
func formatShellLabel(shell string) string {
	if shell == "" {
		return ""
	}
	name := pathLeaf(shell)
	name = strings.TrimSuffix(name, ".exe")
	name = strings.TrimSuffix(name, ".EXE")
	if name == "" {
		return shell
	}
	lower := strings.ToLower(name)
	if lower == "powershell" || lower == "pwsh" {
		return "PowerShell"
	}
	return lower
}

// pathLeaf is a path's last segment for either separator, as a workspace
// path from any server.
func pathLeaf(path string) string {
	path = strings.TrimRight(path, `/\`)
	if i := strings.LastIndexAny(path, `/\`); i >= 0 {
		path = path[i+1:]
	}
	return path
}

// terminalTabTitle is one tab's label, the reference's: the working
// directory's leaf, numbered from the second tab on.
func terminalTabTitle(c *ui.Context, tab *terminalTab) string {
	leaf := pathLeaf(tab.workdir)
	if leaf == "" || leaf == "." {
		leaf = msg(c, "terminal.title", nil)
	}
	if tab.index <= 1 {
		return leaf
	}
	return fmt.Sprintf("%s %d", leaf, tab.index)
}

// mygoWidget adapts MyGo's terminal to the widget seam.
type mygoWidget struct {
	term *terminal.Terminal
}

// View builds the terminal into c and puts the keyboard in it when asked.
// The terminal sizes to the element around it, so the element fills the
// panel's body: the reference xterm does the same.
func (w *mygoWidget) View(c *ui.Context, focus bool) {
	el := terminal.View(c, w.term).Fill()
	if focus {
		el.Focus()
	}
}

// Close stops the terminal and its socket.
func (w *mygoWidget) Close() { _ = w.term.Close() }

// Done closes once the terminal's stream ended.
func (w *mygoWidget) Done() <-chan struct{} { return w.term.Done() }

// gridWidget is the fallback renderer over one socket.
type gridWidget struct {
	grid   *vtGrid
	stream io.ReadWriteCloser
	done   chan struct{}
	once   sync.Once
	// input is the send-to-terminal line's draft, memory-only.
	input string
}

// newGridWidget builds the grid and starts pumping the socket into it.
func newGridWidget(stream io.ReadWriteCloser, cols, rows int) *gridWidget {
	w := &gridWidget{grid: newVTGrid(cols, rows), stream: stream, done: make(chan struct{})}
	go w.pump()
	return w
}

// pump reads the socket until it ends, feeding the grid.
func (w *gridWidget) pump() {
	if w.stream == nil {
		w.once.Do(func() { close(w.done) })
		return
	}
	buf := make([]byte, 16<<10)
	for {
		n, err := w.stream.Read(buf)
		if n > 0 {
			w.grid.Write(buf[:n])
		}
		if err != nil {
			break
		}
	}
	w.once.Do(func() { close(w.done) })
}

// View builds the grid and its input line into c. The grid fallback takes
// its input through a send line, the one piece of terminal input a
// non-editor element cannot take; the MyGo renderer takes the keyboard
// natively.
func (w *gridWidget) View(c *ui.Context, focus bool) {
	t := c.Theme()
	ui.Scroll(c.Key("grid-scroll")).Grow(1).Children(func() {
		ui.Column(c).Gap(0).Padding(4, 8).Children(func() {
			w.grid.render(c, t)
		})
	})
	ui.Row(c.Key("grid-input-row")).Gap(8).AlignItems(ui.Center).Children(func() {
		input := ui.TextInput(c.Key("grid-input"), &w.input).Grow(1).
			Label(msg(c, "terminal.inputLabel", nil)).Placeholder(msg(c, "terminal.inputHint", nil)).
			OnTextKey(w.onTextKey)
		if focus {
			// The fallback has no terminal element to focus: the send
			// line is where its input goes.
			input.Focus()
		}
	})
}

// onTextKey sends the line and a carriage return to the PTY, the way a
// line-disciplined shell reads it.
func (w *gridWidget) onTextKey(k ui.TextKey) bool {
	switch {
	case k.Key == ui.KeyEnter && k.Mods == 0:
		line := w.input + "\r"
		w.input = ""
		_, _ = w.stream.Write([]byte(line))
		return true
	case k.Key == ui.KeyEnter && k.Mods&(ui.Cmd|ui.Ctrl) != 0:
		_, _ = w.stream.Write([]byte("\x03")) // Ctrl-C
		return true
	}
	return false
}

// Close closes the socket and ends the pump.
func (w *gridWidget) Close() { _ = w.stream.Close() }

// Done closes once the socket ended.
func (w *gridWidget) Done() <-chan struct{} { return w.done }

// terminalWorkspace is the workspace whose terminals the panel shows: the
// open session's, or the open draft's. PTYs are workspace-owned, so the
// panel works before the first message creates a session.
func (d *Desktop) terminalWorkspace() string {
	if _, proj, ok := d.activeSession(); ok {
		return string(proj.Session.WorkspaceID)
	}
	return d.draftWorkspace
}

// terminalFractionTarget is where the open and close animation heads.
func (d *Desktop) terminalFractionTarget() float32 {
	if d.terminalIsOpen() {
		return 1
	}
	return 0
}

// terminalVisible reports whether the panel shows or is still animating
// out. The fraction is UI-thread state, read while the view builds.
func (d *Desktop) terminalVisible() bool {
	return d.terminalIsOpen() || d.terminalFraction > 0
}

// terminalPanelHeight is the panel's height at rest, a share of the
// content column measured the frame before.
func (d *Desktop) terminalPanelHeight() float32 {
	if d.terminalColumnH <= 0 {
		return 0
	}
	return d.terminalColumnH * d.terminalPercent / 100
}

// terminalIsOpen reports whether the panel shows. It is read from the
// view and from menu callbacks, so it takes the store lock.
func (d *Desktop) terminalIsOpen() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.terminalOpen
}

// setTerminalOpen opens or closes the panel. Closing keeps every PTY and
// its renderer, so the state survives the reopen; the next open lists the
// workspace again. Opening asks for the keyboard.
func (d *Desktop) setTerminalOpen(open bool) {
	workspace := d.terminalWorkspace()
	d.mu.Lock()
	d.terminalOpen = open
	if !open && workspace != "" {
		// A reopen lists the workspace again: another client may have
		// deleted a tab in between.
		delete(d.terminalsTried, workspace)
	}
	d.mu.Unlock()
	if open {
		d.requestTerminalFocus()
	}
}

// toggleTerminalPanel is the toolbar and menu action.
func (d *Desktop) toggleTerminalPanel() {
	d.setTerminalOpen(!d.terminalIsOpen())
}

// requestTerminalFocus asks the next terminal frame to put the keyboard
// in the active renderer.
func (d *Desktop) requestTerminalFocus() {
	d.mu.Lock()
	d.terminalFocus = true
	d.mu.Unlock()
}

// takeTerminalFocus consumes a pending focus request.
func (d *Desktop) takeTerminalFocus() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	focus := d.terminalFocus
	d.terminalFocus = false
	return focus
}

// syncTerminals starts the workspace's list fetch the first time the
// panel shows it, and attaches the active tab. It runs on the UI thread
// every frame.
func (d *Desktop) syncTerminals() {
	if !d.terminalIsOpen() {
		return
	}
	workspace := d.terminalWorkspace()
	if workspace == "" {
		return
	}
	server, _, ok := d.activeServer()
	if !ok || server == nil {
		return
	}
	d.mu.Lock()
	if d.terminalsTried[workspace] {
		tab := d.activeTabLocked(workspace)
		attach := tab != nil && tab.widget == nil && tab.status == ""
		if attach {
			tab.status = "attaching"
		}
		d.mu.Unlock()
		if attach {
			go d.attachOnce(server, tab)
		}
		return
	}
	if d.terminalsTried == nil {
		d.terminalsTried = map[string]bool{}
	}
	d.terminalsTried[workspace] = true
	startSeq := d.terminalSeq
	d.mu.Unlock()
	go func() {
		list, err := server.Connection().ListPTYs(context.Background(),
			clientcore.ParseID(workspace), "")
		d.onMain(func() { d.terminalList(server, workspace, startSeq, list, err) })
	}()
}

// terminalList lands one fetched PTY list: running PTYs join the tab
// strip, gone or exited ones leave it, cleared PTYs are deleted on the
// server, and a workspace with none starts a terminal, as the reference
// does when its panel opens.
func (d *Desktop) terminalList(server *clientcore.ServerCore, workspace string, startSeq int64, list *clientcore.PTYList, err error) {
	if err != nil {
		d.mu.Lock()
		if d.terminalsFailed == nil {
			d.terminalsFailed = map[string]terminalFailure{}
		}
		// The mark stays: a failing list must not refetch every frame.
		// Closing and reopening the panel lists again.
		d.terminalsFailed[workspace] = terminalFailure{code: "list", detail: err.Error()}
		d.mu.Unlock()
		return
	}
	d.mu.Lock()
	delete(d.terminalsFailed, workspace)
	running := make(map[string]bool, len(list.Items))
	var exited []clientcore.ID
	for i := range list.Items {
		pty := &list.Items[i]
		if string(pty.Status) != "running" {
			exited = append(exited, pty.ID)
			continue
		}
		running[string(pty.ID)] = true
	}
	kept := d.terminals[:0]
	for _, tab := range d.terminals {
		if tab.workspace != workspace {
			kept = append(kept, tab)
			continue
		}
		if !running[tab.id] && tab.seq <= startSeq {
			tab.closed = true
			if tab.widget != nil {
				tab.widget.Close()
				tab.widget = nil
			}
			continue
		}
		kept = append(kept, tab)
	}
	d.terminals = kept
	// The list is newest first; tabs read oldest first, as the reference
	// numbers them.
	for i := len(list.Items) - 1; i >= 0; i-- {
		pty := &list.Items[i]
		if string(pty.Status) != "running" {
			continue
		}
		d.terminalAddLocked(workspace, string(pty.ID), pty.Workdir, pty.Shell)
	}
	d.terminalChooseActiveLocked(workspace)
	needCreate := len(d.workspaceTabsLocked(workspace)) == 0
	d.mu.Unlock()
	for _, id := range exited {
		go func(id clientcore.ID) {
			_ = server.Connection().DeletePTY(context.Background(),
				clientcore.ParseID(workspace), id)
		}(id)
	}
	if needCreate {
		d.createTerminal(workspace)
	}
}

// terminalAddLocked records one running PTY the panel can show; an
// already known tab keeps its number and renderer. The caller holds the
// lock.
func (d *Desktop) terminalAddLocked(workspace, id, workdir, shell string) *terminalTab {
	for _, tab := range d.terminals {
		if tab.workspace == workspace && tab.id == id {
			return tab
		}
	}
	used := map[int]bool{}
	for _, tab := range d.terminals {
		if tab.workspace == workspace {
			used[tab.index] = true
		}
	}
	index := 1
	for used[index] {
		index++
	}
	d.terminalSeq++
	tab := &terminalTab{
		workspace: workspace, id: id, workdir: workdir, shell: shell,
		index: index, seq: d.terminalSeq,
	}
	d.terminals = append(d.terminals, tab)
	return tab
}

// workspaceTabsLocked copies one workspace's tabs in tab order. The
// caller holds the lock.
func (d *Desktop) workspaceTabsLocked(workspace string) []*terminalTab {
	var tabs []*terminalTab
	for _, tab := range d.terminals {
		if tab.workspace == workspace {
			tabs = append(tabs, tab)
		}
	}
	for i := 1; i < len(tabs); i++ {
		for j := i; j > 0 && tabs[j-1].index > tabs[j].index; j-- {
			tabs[j-1], tabs[j] = tabs[j], tabs[j-1]
		}
	}
	return tabs
}

// terminalChooseActiveLocked makes a workspace's active tab one that
// still exists: the current one, else the first. The caller holds the
// lock.
func (d *Desktop) terminalChooseActiveLocked(workspace string) {
	tabs := d.workspaceTabsLocked(workspace)
	if len(tabs) == 0 {
		delete(d.terminalsActive, workspace)
		return
	}
	if d.terminalsActive == nil {
		d.terminalsActive = map[string]string{}
	}
	active := d.terminalsActive[workspace]
	for _, tab := range tabs {
		if tab.id == active {
			return
		}
	}
	d.terminalsActive[workspace] = tabs[0].id
}

// activeTabLocked returns a workspace's active tab. The caller holds the
// lock.
func (d *Desktop) activeTabLocked(workspace string) *terminalTab {
	active := d.terminalsActive[workspace]
	for _, tab := range d.terminals {
		if tab.workspace == workspace && tab.id == active {
			return tab
		}
	}
	tabs := d.workspaceTabsLocked(workspace)
	if len(tabs) > 0 {
		return tabs[0]
	}
	return nil
}

// activateTerminal makes one tab the workspace's active one, retries one
// that failed, and gives it the keyboard.
func (d *Desktop) activateTerminal(workspace, id string) {
	d.mu.Lock()
	if d.terminalsActive == nil {
		d.terminalsActive = map[string]string{}
	}
	d.terminalsActive[workspace] = id
	for _, tab := range d.terminals {
		if tab.workspace == workspace && tab.id == id && tab.status == "failed" {
			tab.status = ""
			tab.note = ""
			tab.attempt = 0
		}
	}
	d.mu.Unlock()
	d.requestTerminalFocus()
}

// createTerminal starts a new workspace PTY, in the workspace directory
// as the reference does, and makes it the active tab. A failure keeps the
// panel's empty state with its New terminal button.
func (d *Desktop) createTerminal(workspace string) {
	if workspace == "" {
		return
	}
	d.mu.Lock()
	if d.terminalsCreating[workspace] {
		d.mu.Unlock()
		return
	}
	if d.terminalsCreating == nil {
		d.terminalsCreating = map[string]bool{}
	}
	d.terminalsCreating[workspace] = true
	if d.terminalsFailed != nil {
		delete(d.terminalsFailed, workspace)
	}
	d.mu.Unlock()
	server, _, ok := d.activeServer()
	if !ok || server == nil {
		d.mu.Lock()
		d.terminalsCreating[workspace] = false
		d.mu.Unlock()
		return
	}
	go func() {
		pty, err := server.Connection().CreatePTY(context.Background(),
			clientcore.ParseID(workspace), "", "", "", 0, 0)
		d.onMain(func() {
			d.mu.Lock()
			d.terminalsCreating[workspace] = false
			if err != nil {
				if d.terminalsFailed == nil {
					d.terminalsFailed = map[string]terminalFailure{}
				}
				d.terminalsFailed[workspace] = terminalFailure{code: "create", detail: err.Error()}
				d.mu.Unlock()
				return
			}
			d.terminalAddLocked(workspace, string(pty.ID), pty.Workdir, pty.Shell)
			if d.terminalsActive == nil {
				d.terminalsActive = map[string]string{}
			}
			d.terminalsActive[workspace] = string(pty.ID)
			d.mu.Unlock()
			if d.terminalWorkspace() == workspace {
				d.requestTerminalFocus()
			}
		})
	}()
}

// retryTerminal tries one failed tab again.
func (d *Desktop) retryTerminal(workspace, id string) {
	d.activateTerminal(workspace, id)
}

// attachOnce exchanges the ticket, opens the socket, builds the renderer,
// and watches its end for the reattach.
func (d *Desktop) attachOnce(server *clientcore.ServerCore, tab *terminalTab) {
	stream, err := server.Connection().AttachPTYStream(context.Background(),
		clientcore.ParseID(tab.workspace), clientcore.ParseID(tab.id))
	if err != nil {
		d.onMain(func() { d.terminalRetry(tab, err.Error()) })
		return
	}
	widget, err := d.terminalRenderer(stream, d.cfg.TerminalFactory)
	if err != nil {
		_ = stream.Close()
		d.onMain(func() { d.terminalRetry(tab, "the terminal renderer failed") })
		return
	}
	d.onMain(func() {
		d.mu.Lock()
		if tab.closed {
			d.mu.Unlock()
			_ = stream.Close()
			widget.Close()
			return
		}
		tab.stream = stream
		tab.widget = widget
		tab.status = ""
		tab.note = ""
		tab.attempt = 0
		d.mu.Unlock()
	})
	<-widget.Done()
	d.onMain(func() { d.terminalEnded(tab) })
}

// terminalEnded handles one renderer's stream end: a dropped socket for a
// PTY that still runs is reattached, bounded by the attempts; a process
// that exited closes its tab, and the last tab closes the panel, as the
// reference does.
func (d *Desktop) terminalEnded(tab *terminalTab) {
	d.mu.Lock()
	if tab.closed {
		d.mu.Unlock()
		return
	}
	if tab.widget != nil {
		tab.widget.Close()
		tab.widget = nil
	}
	tab.stream = nil
	d.mu.Unlock()
	server, _, ok := d.activeServer()
	if !ok || server == nil {
		d.mu.Lock()
		tab.status = "failed"
		tab.note = ""
		d.mu.Unlock()
		return
	}
	go func() {
		running := d.ptyStillRunning(server, tab.workspace, tab.id)
		d.onMain(func() {
			if !running {
				d.removeTerminalTab(tab.workspace, tab.id)
				go func() {
					_ = server.Connection().DeletePTY(context.Background(),
						clientcore.ParseID(tab.workspace), clientcore.ParseID(tab.id))
				}()
				return
			}
			d.terminalRetry(tab, "")
		})
	}()
}

// terminalRetry schedules one reattach after the retry pause, bounded by
// the attempts; past them the tab keeps its failure and the user retries.
func (d *Desktop) terminalRetry(tab *terminalTab, detail string) {
	d.mu.Lock()
	if tab.closed {
		d.mu.Unlock()
		return
	}
	tab.attempt++
	if tab.attempt > terminalAttempts {
		tab.status = "failed"
		tab.note = detail
		d.mu.Unlock()
		return
	}
	tab.status = "reconnecting"
	tab.note = detail
	d.mu.Unlock()
	server, _, ok := d.activeServer()
	if !ok || server == nil {
		d.mu.Lock()
		tab.status = "failed"
		tab.note = ""
		d.mu.Unlock()
		return
	}
	go func() {
		time.Sleep(terminalRetryPause)
		d.mu.Lock()
		closed := tab.closed
		if !closed {
			tab.status = "attaching"
		}
		d.mu.Unlock()
		if closed {
			return
		}
		d.attachOnce(server, tab)
	}()
}

// ptyStillRunning reports whether the PTY is still listed and running.
func (d *Desktop) ptyStillRunning(server *clientcore.ServerCore, workspace, id string) bool {
	list, err := server.Connection().ListPTYs(context.Background(),
		clientcore.ParseID(workspace), "")
	if err != nil {
		return true // the answer is unknown; try the socket again
	}
	for _, pty := range list.Items {
		if string(pty.ID) == id {
			return string(pty.Status) == "running"
		}
	}
	return false
}

// closeTerminalTab closes one tab: its PTY ends, the tab leaves the
// strip, and the last one closes the panel. The reference's tab close is
// the only action that kills a terminal.
func (d *Desktop) closeTerminalTab(workspace, id string) {
	server, _, ok := d.activeServer()
	d.removeTerminalTab(workspace, id)
	if ok && server != nil {
		go func() {
			_ = server.Connection().DeletePTY(context.Background(),
				clientcore.ParseID(workspace), clientcore.ParseID(id))
		}()
	}
}

// removeTerminalTab drops one tab from the strip, closes its renderer,
// moves the active tab to the one before it, and closes the panel when it
// was the workspace's last, as the reference does.
func (d *Desktop) removeTerminalTab(workspace, id string) {
	// The view asks whether this workspace still shows the panel; the
	// question locks, so ask it before the store lock, never under it.
	current := d.terminalWorkspace() == workspace
	d.mu.Lock()
	var widget TerminalWidget
	closedIndex := 0
	removed := false
	kept := d.terminals[:0]
	for _, tab := range d.terminals {
		if tab.workspace == workspace && tab.id == id {
			tab.closed = true
			widget = tab.widget
			tab.widget = nil
			closedIndex = tab.index
			removed = true
			continue
		}
		kept = append(kept, tab)
	}
	if !removed {
		d.mu.Unlock()
		return
	}
	d.terminals = kept
	if d.terminalsActive[workspace] == id {
		tabs := d.workspaceTabsLocked(workspace)
		if len(tabs) == 0 {
			delete(d.terminalsActive, workspace)
		} else {
			// The reference falls back to the tab before the closed one.
			fallback := tabs[0]
			for _, tab := range tabs {
				if tab.index < closedIndex {
					fallback = tab
				}
			}
			d.terminalsActive[workspace] = fallback.id
		}
	}
	empty := len(d.workspaceTabsLocked(workspace)) == 0
	d.mu.Unlock()
	if widget != nil {
		widget.Close()
	}
	if empty && current {
		// The reference closes the panel with its last tab.
		d.setTerminalOpen(false)
	}
}

// terminalPanel is the reference's terminal card floating with a 4 DIP
// gutter on its left, right and bottom (and a 4 DIP resize strip above it
// when docked): inside sits the rounded, 1px-bordered bg-background card
// with the p-3/pb-2 header and the terminal grid sharing its background.
func (d *Desktop) terminalPanel(c *ui.Context) {
	ui.Column(c.Key("terminal-panel-outer")).FillWidth().FillHeight().
		Padding(terminalPanelOuterInset).PaddingTop(0).Children(func() {
		d.terminalPanelCard(c)
	})
}

func (d *Desktop) terminalPanelCard(c *ui.Context) {
	t := c.Theme()
	workspace := d.terminalWorkspace()
	d.mu.Lock()
	tabs := d.workspaceTabsLocked(workspace)
	activeID := d.terminalsActive[workspace]
	var active *terminalTab
	for _, tab := range tabs {
		if tab.id == activeID {
			active = tab
		}
	}
	creating := d.terminalsCreating[workspace]
	failure, failed := d.terminalsFailed[workspace]
	var widget TerminalWidget
	var status, note, shell string
	if active != nil {
		widget, status, note, shell = active.widget, active.status, active.note, active.shell
	}
	d.mu.Unlock()

	ui.Column(c.Key("terminal-panel")).FillWidth().FillHeight().
		Padding(terminalPanelPadX).PaddingBottom(terminalPanelPadBottom).
		Gap(terminalPanelGap).
		Background(t.Background).
		Radius(terminalPanelRadius()).
		BorderWidth(1).BorderColor(t.Border).
		Clip().
		Label(msg(c, "terminal.drawerLabel", nil)).
		Children(func() {
			ui.Row(c.Key("terminal-header")).Gap(terminalPanelGap).AlignItems(ui.Center).
				Children(func() {
					ui.Text(c, msg(c, "terminal.title", nil)).FontSize(13).FontWeight(500)
					if label := formatShellLabel(shell); label != "" {
						ui.Text(c, label).FontSize(13).TextColor(t.TextMuted)
					}
					d.terminalTabStrip(c, workspace, tabs, activeID)
					// With no tab the body carries the action (or the
					// panel is already starting one): a second plus would
					// only duplicate it.
					if workspace != "" && len(tabs) > 0 {
						headerAction(c, "new-terminal", msg(c, "terminal.new", nil),
							icons.Plus, false, func() { d.createTerminal(workspace) })
					}
					headerAction(c, "terminal-close", msg(c, "terminal.close", nil),
						icons.Close, false, func() { d.setTerminalOpen(false) })
				})
			switch {
			case widget != nil:
				ui.Column(c.Key("terminal-body")).Grow(1).Clip().Children(func() {
					widget.View(c, d.takeTerminalFocus())
				})
			case active != nil:
				d.terminalStatusView(c, workspace, active.id, status,
					terminalStatusText(c, status, note))
			case failed:
				d.terminalEmptyView(c, workspace, failure)
			case !d.terminalIsOpen():
				// The last tab ended and the panel is animating out: there
				// is nothing left to show under the header.
				ui.Box(c)
			case creating || len(tabs) == 0:
				ui.Column(c.Key("terminal-body")).Grow(1).Justify(ui.Center).
					AlignItems(ui.Center).Children(func() {
					ui.Text(c, msg(c, "terminal.starting", nil)).TextColor(t.TextMuted).FontSize(12)
				})
			default:
				d.terminalEmptyView(c, workspace, terminalFailure{code: "create"})
			}
		})
}

// terminalTabStrip is the reference's tab list: the selected tab carries
// its background, an inactive tab its hover, and the close button shows
// on the selected or hovered tab.
func (d *Desktop) terminalTabStrip(c *ui.Context, workspace string, tabs []*terminalTab, activeID string) {
	t := c.Theme()
	area := ui.Row(c.Key("terminal-tabs")).Grow(1).Clip().AlignItems(ui.Center)
	area.Children(func() {
		if len(tabs) == 0 {
			return
		}
		activeIndex := 0
		for i, tab := range tabs {
			if tab.id == activeID {
				activeIndex = i
			}
		}
		// The keys and the pointer write the choice as the input passes,
		// between builds: a value that moved since the last build is a
		// choice to apply, anything else is this frame's snapshot.
		if choice := d.terminalTabChoice; choice != d.terminalTabChoiceSeen {
			if choice >= 0 && choice < len(tabs) {
				d.activateTerminal(workspace, tabs[choice].id)
				activeID = tabs[choice].id
				activeIndex = choice
			}
		}
		d.terminalTabChoice = activeIndex
		d.terminalTabChoiceSeen = activeIndex
		list := ui.TabsBase(c, &d.terminalTabChoice, len(tabs))
		list.List.Label(msg(c, "terminal.tabs", nil))
		list.List.Gap(terminalTabGap).AlignItems(ui.Center).Children(func() {
			for i, tab := range tabs {
				i, tab := i, tab
				el := list.Tab(i).Height(terminalTabHeight).Radius(8).
					PaddingLeft(8).PaddingRight(4).Gap(terminalTabGap).
					MaxWidth(terminalTabMaxWidth).Clip()
				el.Label(msg(c, "terminal.tabLabel", map[string]any{"title": terminalTabTitle(c, tab)}))
				selected := i == activeIndex
				switch {
				case el.Pressed():
					el.Background(t.SurfacePressed)
				case selected:
					el.Background(t.SurfacePressed)
				case el.Hovered():
					el.Background(t.SurfaceHover)
				}
				title := t.TextMuted
				if selected {
					title = t.Text
				}
				el.Children(func() {
					ui.Text(c, terminalTabTitle(c, tab)).FontSize(13).FontWeight(500).
						TextColor(title).SingleLine().MaxWidth(terminalTabMaxWidth - 40)
					if selected || el.Hovered() {
						close := ui.ButtonBase(c.Key("terminal-tab-close-" + tab.id)).
							Width(16).Height(16).Radius(4).Center().
							Label(msg(c, "terminal.closeTab",
								map[string]any{"title": terminalTabTitle(c, tab)}))
						if close.Hovered() {
							close.Background(t.SurfacePressed)
						}
						close.Children(func() {
							ui.Icon(c, icons.Close).FontSize(12).TextColor(t.TextMuted)
						})
						if close.Clicked() {
							d.closeTerminalTab(workspace, tab.id)
						}
					}
				})
			}
		})
	})
}

// terminalStatusView is a tab that has no renderer yet: attaching,
// reconnecting, or failed, the last with its retry.
func (d *Desktop) terminalStatusView(c *ui.Context, workspace, id, status, text string) {
	t := c.Theme()
	ui.Column(c.Key("terminal-body")).Grow(1).Justify(ui.Center).AlignItems(ui.Center).
		Gap(terminalPanelGap).Children(func() {
		ui.Text(c, text).TextColor(t.TextMuted).FontSize(12).TextAlign(ui.Center)
		if status != "failed" {
			return
		}
		if ui.Button(c.Key("terminal-retry"), msg(c, "terminal.retry", nil)).Clicked() {
			d.retryTerminal(workspace, id)
		}
	})
}

// terminalEmptyView is a workspace the panel could not start a terminal
// for: the failure, and the New terminal primary action.
func (d *Desktop) terminalEmptyView(c *ui.Context, workspace string, failure terminalFailure) {
	t := c.Theme()
	ui.Column(c.Key("terminal-body")).Grow(1).Justify(ui.Center).AlignItems(ui.Center).
		Gap(terminalPanelGap).Children(func() {
		ui.Text(c, msg(c, "terminal.empty", nil)).Bold()
		key, detail := "terminal.createFailed", failure.detail
		if failure.code == "list" {
			key = "terminal.listFailed"
		}
		if detail != "" {
			ui.Text(c, msg(c, key, map[string]any{"detail": detail})).
				TextColor(t.TextMuted).FontSize(12).TextAlign(ui.Center)
		}
		ui.Text(c, msg(c, "terminal.empty.hint", nil)).TextColor(t.TextMuted).FontSize(12)
		if workspace != "" {
			if ui.PrimaryButton(c.Key("empty-new-terminal"),
				msg(c, "terminal.create", nil)).Clicked() {
				d.createTerminal(workspace)
			}
		}
	})
}

// terminalStatusText is a rendererless tab's line.
func terminalStatusText(c *ui.Context, status, note string) string {
	switch status {
	case "reconnecting":
		return msg(c, "terminal.reconnecting", nil)
	case "failed":
		if note != "" {
			return msg(c, "terminal.failed", map[string]any{"detail": note})
		}
		return msg(c, "terminal.failed.generic", nil)
	}
	return msg(c, "terminal.attaching", nil)
}

// clearTerminals drops the panel's state: a server or session change
// carries nothing over, and the sockets close. The PTYs themselves are
// workspace-owned and keep running.
func (d *Desktop) clearTerminals() {
	d.mu.Lock()
	tabs := d.terminals
	d.terminals = nil
	d.terminalsTried = nil
	d.terminalsActive = nil
	d.terminalsCreating = nil
	d.terminalsFailed = nil
	d.terminalFocus = false
	d.mu.Unlock()
	for _, tab := range tabs {
		tab.closed = true
		if tab.widget != nil {
			tab.widget.Close()
		}
	}
}

// splitTerminal builds the content column with the panel under it: the
// resizable split at rest, sized by the saved percentage, and a clipped
// slot at its share of the height while the panel opens or closes. The
// slot measures the panel at its final height, so the animation grows the
// panel without resizing the shell's grid frame by frame.
func (d *Desktop) splitTerminal(c *ui.Context, content func()) {
	if !d.terminalIsOpen() || d.terminalFraction < 1 {
		d.animatingTerminal(c, content)
		return
	}
	if d.terminalSettling {
		// The panel moved from its animated slot into the split, so its
		// terminal element is new: give it the keyboard again.
		d.terminalSettling = false
		d.requestTerminalFocus()
	}
	ui.SplitVerticalPercent(c, &d.terminalPercent, content, func() {
		d.terminalPanel(c)
	}).
		SplitSecond().
		SplitGap(terminalPanelOuterInset).
		SplitLimits(ui.SplitLimits{
			FirstMin:  terminalContentMinHeight,
			SecondMin: terminalBodyMinHeight,
		}).
		SplitReset(terminalPercentDefault).
		Grow(1).FillWidth()
	d.persistTerminalPercent(c)
}

// animatingTerminal lays the content over the panel's clipped share of the
// column: the slot's height follows the animation, the panel inside it
// keeps the height it rests at.
func (d *Desktop) animatingTerminal(c *ui.Context, content func()) {
	if d.terminalIsOpen() {
		d.terminalSettling = true
	}
	content()
	height := d.terminalPanelHeight()
	ui.Column(c.Key("terminal-slot")).Height(height * d.terminalFraction).Clip().
		Children(func() {
			if height <= 0 {
				return
			}
			ui.Column(c).Height(height).Clip().Children(func() {
				d.terminalPanel(c)
			})
		})
}

// persistTerminalPercent saves a dragged height once it settles: every
// change asks for one frame after the drag's pause, and that frame writes
// the preference.
func (d *Desktop) persistTerminalPercent(c *ui.Context) {
	now := c.Now()
	if d.terminalPercent != d.terminalPercentShown {
		d.terminalPercentShown = d.terminalPercent
		d.terminalPercentAt = now
		c.After(terminalPrefsSettle)
		return
	}
	d.mu.Lock()
	stored := d.prefs.TerminalPercent
	d.mu.Unlock()
	if d.terminalPercent == stored || now.Sub(d.terminalPercentAt) < terminalPrefsSettle {
		return
	}
	percent := d.terminalPercent
	d.mu.Lock()
	prefs := d.prefs
	prefs.TerminalPercent = percent
	d.prefs = prefs
	d.mu.Unlock()
	go savePrefs(d.prefsPath, prefs)
}
