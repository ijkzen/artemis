package ui

import (
	"context"
	"io"
	"sync"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The terminal drawer attaches workspace PTYs and renders them: MyGo's
// terminal renderer first, the minimal VT grid when the native terminal
// library is unavailable. A socket that drops is reattached with a fresh
// ticket — the server replays the ring — and the drawer never silently
// disappears: an attached terminal keeps its place, its state surviving a
// drawer close and reopen.

// TerminalWidget is one terminal renderer the drawer shows.
type TerminalWidget interface {
	// View builds the renderer into c. It runs inside the view build.
	View(c *ui.Context)
	// Close stops the renderer and releases its socket.
	Close()
	// Done closes once the renderer's stream ended.
	Done() <-chan struct{}
}

// terminalAttempts bounds one session's reattach attempts after its socket
// dropped, and terminalRetryPause waits between them.
const (
	terminalAttempts   = 5
	terminalRetryPause = 300 * time.Millisecond
)

// terminalSession is one attached PTY in the drawer.
type terminalSession struct {
	workspace string
	id        string
	title     string

	// status is attaching, attached, reconnecting, exited, or failed; note
	// is what the status line says when the terminal is not rendering.
	status string
	note   string

	widget  TerminalWidget
	stream  *clientkit.PTYStream
	attempt int
}

// terminalRenderer picks the renderer for one attached socket: the
// injected factory, the MyGo terminal, then the minimal VT grid. A
// fallback is not an error — the drawer renders something.
func (d *Desktop) terminalRenderer(conn io.ReadWriteCloser, factory func(io.ReadWriteCloser) (TerminalWidget, error)) (TerminalWidget, error) {
	if factory != nil {
		if widget, err := factory(conn); err == nil {
			return widget, nil
		}
		// The app's chosen renderer failed: the grid fallback renders,
		// and the drawer keeps working.
		return newGridWidget(conn, 80, 24), nil
	}
	widget, err := defaultTerminalFactory(conn)
	if err != nil {
		return newGridWidget(conn, 80, 24), nil
	}
	return widget, nil
}

// defaultTerminalFactory builds the MyGo terminal over the socket, or the
// minimal VT grid when the native terminal library is unavailable.
func defaultTerminalFactory(conn io.ReadWriteCloser) (TerminalWidget, error) {
	if term, err := terminal.New(terminal.Options{
		Conn:       conn,
		Scrollback: 10 << 20,
	}); err == nil {
		return &mygoWidget{term: term}, nil
	}
	return newGridWidget(conn, 80, 24), nil
}

// mygoWidget adapts MyGo's terminal to the widget seam.
type mygoWidget struct {
	term *terminal.Terminal
}

// View builds the terminal into c.
func (w *mygoWidget) View(c *ui.Context) { terminal.View(c, w.term) }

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
func (w *gridWidget) View(c *ui.Context) {
	t := c.Theme()
	ui.Scroll(c.Key("grid-scroll")).Grow(1).Children(func() {
		ui.Column(c).Gap(0).Padding(4, 8).Children(func() {
			w.grid.render(c, t)
		})
	})
	ui.Row(c.Key("grid-input-row")).Gap(6).AlignItems(ui.Center).Children(func() {
		ui.TextInput(c.Key("grid-input"), &w.input).Grow(1).
			Label(msg(c, "terminal.inputLabel", nil)).Placeholder(msg(c, "terminal.inputHint", nil)).
			OnTextKey(w.onTextKey)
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

// Desktop fields the drawer owns, all under mu:
//
//	(mu) terminals []*terminalSession  the attached PTYs, attach order
//	(mu) terminalsTried map[string]bool one list fetch per workspace
//	(mu) terminalCreating bool          a create in flight

// syncDrawer fetches the workspace's PTY list once per workspace while the
// drawer is open. It runs on the UI thread every frame.
func (d *Desktop) syncDrawer() {
	if !d.terminalOpen {
		return
	}
	_, proj, ok := d.activeSession()
	workspace := ""
	if ok {
		workspace = string(proj.Session.WorkspaceID)
	} else if d.draftWorkspace != "" {
		// The draft's terminal is the project's: PTYs are workspace-owned,
		// so the drawer works before the first message creates a session.
		workspace = d.draftWorkspace
	}
	d.mu.Lock()
	tried := d.terminalsTried[workspace] && workspace != ""
	d.mu.Unlock()
	if tried || workspace == "" {
		return
	}
	d.mu.Lock()
	if d.terminalsTried == nil {
		d.terminalsTried = map[string]bool{}
	}
	d.terminalsTried[workspace] = true
	d.mu.Unlock()
	server, _, okServer := d.activeServer()
	if !okServer || server == nil {
		d.mu.Lock()
		delete(d.terminalsTried, workspace)
		d.mu.Unlock()
		return
	}
	go func() {
		list, err := server.Connection().ListPTYs(context.Background(),
			clientcore.ParseID(workspace), "")
		d.onMain(func() {
			d.mu.Lock()
			d.terminalListLocked(workspace, list, err)
			d.mu.Unlock()
		})
	}()
}

// terminalList lands one fetched PTY list: new PTYs join the drawer's
// rows, gone ones leave, attached sessions keep their widgets.
// terminalListLocked is terminalList with the store lock held.
func (d *Desktop) terminalListLocked(workspace string, list *clientcore.PTYList, err error) {
	if err != nil {
		delete(d.terminalsTried, workspace)
		return
	}
	seen := map[string]bool{}
	for _, pty := range list.Items {
		id := string(pty.ID)
		seen[id] = true
		d.terminalRowLocked(workspace, id, pty.Title, string(pty.Status))
	}
	kept := d.terminals[:0]
	for _, session := range d.terminals {
		if session.workspace == workspace && !seen[session.id] {
			// The PTY was deleted: the socket ends, the widget goes.
			if session.widget != nil {
				session.widget.Close()
			}
			continue
		}
		kept = append(kept, session)
	}
	d.terminals = kept
}

// terminalRowLocked records one listed PTY the drawer can attach; an
// already attached session keeps its row. The caller holds the lock.
func (d *Desktop) terminalRowLocked(workspace, id, title, status string) {
	for _, session := range d.terminals {
		if session.workspace == workspace && session.id == id {
			return
		}
	}
	session := &terminalSession{workspace: workspace, id: id, title: title, status: status}
	d.terminals = append(d.terminals, session)
}

// attachTerminal attaches one listed PTY: the ticket, the socket, the
// renderer, and the reattach watch. It runs off the view build.
func (d *Desktop) attachTerminal(workspace, id, title string) {
	d.mu.Lock()
	for _, session := range d.terminals {
		if session.workspace == workspace && session.id == id && session.widget != nil {
			d.mu.Unlock()
			return
		}
	}
	d.mu.Unlock()
	server, _, ok := d.activeServer()
	if !ok || server == nil {
		return
	}
	session := &terminalSession{workspace: workspace, id: id, title: title, status: "attaching"}
	d.mu.Lock()
	replaced := false
	for i, existing := range d.terminals {
		if existing.workspace == workspace && existing.id == id {
			d.terminals[i] = session
			replaced = true
		}
	}
	if !replaced {
		d.terminals = append(d.terminals, session)
	}
	d.mu.Unlock()
	go d.attachOnce(server, session)
}

// attachOnce exchanges the ticket, opens the socket, builds the renderer,
// and watches its end for the reattach.
func (d *Desktop) attachOnce(server *clientcore.ServerCore, session *terminalSession) {
	stream, err := server.Connection().AttachPTYStream(context.Background(),
		clientcore.ParseID(session.workspace), clientcore.ParseID(session.id))
	if err != nil {
		d.onMain(func() { d.terminalFailed(session, "Attach failed — "+err.Error()) })
		return
	}
	widget, err := d.terminalRenderer(stream, d.cfg.TerminalFactory)
	if err != nil {
		_ = stream.Close()
		d.onMain(func() { d.terminalFailed(session, "The terminal renderer failed") })
		return
	}
	d.onMain(func() {
		d.mu.Lock()
		session.stream = stream
		session.widget = widget
		session.status = "attached"
		session.note = ""
		d.mu.Unlock()
	})
	<-widget.Done()
	d.onMain(func() { d.terminalEnded(session) })
}

// terminalEnded handles one renderer's stream end: a session the user
// detached drops; anything else is a dropped socket the drawer reattaches,
// bounded by the attempts, while the PTY still runs.
func (d *Desktop) terminalEnded(session *terminalSession) {
	d.mu.Lock()
	if session.widget != nil {
		session.widget.Close()
		session.widget = nil
	}
	session.stream = nil
	session.attempt++
	if session.attempt > terminalAttempts {
		session.status = "failed"
		session.note = "The connection kept dropping. Attach again to retry."
		d.mu.Unlock()
		return
	}
	session.status = "reconnecting"
	session.note = "Reconnecting…"
	d.mu.Unlock()
	server, _, ok := d.activeServer()
	if !ok || server == nil {
		d.mu.Lock()
		session.status = "failed"
		session.note = "No server attached"
		d.mu.Unlock()
		return
	}
	go func() {
		running := d.ptyStillRunning(server, session.workspace, session.id)
		d.onMain(func() {
			d.mu.Lock()
			if running {
				d.mu.Unlock()
				go d.reattachLater(server, session)
				return
			}
			session.status = "exited"
			session.note = "The terminal's process exited."
			d.mu.Unlock()
		})
	}()
}

// reattachLater waits out one retry pause and attaches again.
func (d *Desktop) reattachLater(server *clientcore.ServerCore, session *terminalSession) {
	time.Sleep(terminalRetryPause)
	d.attachOnce(server, session)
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

// terminalFailed marks a session whose attach or renderer failed.
func (d *Desktop) terminalFailed(session *terminalSession, note string) {
	d.mu.Lock()
	session.status = "failed"
	session.note = note
	d.mu.Unlock()
}

// createTerminal starts a new workspace PTY and refreshes the list.
func (d *Desktop) createTerminal(workspace string) {
	d.mu.Lock()
	if d.terminalCreating {
		d.mu.Unlock()
		return
	}
	d.terminalCreating = true
	d.mu.Unlock()
	server, _, ok := d.activeServer()
	if !ok || server == nil {
		d.mu.Lock()
		d.terminalCreating = false
		d.mu.Unlock()
		return
	}
	go func() {
		pty, err := server.Connection().CreatePTY(context.Background(),
			clientcore.ParseID(workspace), "", "", "", 0, 0)
		d.onMain(func() {
			d.mu.Lock()
			d.terminalCreating = false
			if err != nil {
				d.mu.Unlock()
				return
			}
			d.terminalRowLocked(workspace, string(pty.ID), pty.Title, string(pty.Status))
			d.mu.Unlock()
		})
	}()
}

// terminalDrawer is the terminal area at the bottom of the content column.
func (d *Desktop) terminalDrawer(c *ui.Context) {
	t := c.Theme()
	_, proj, ok := d.activeSession()
	workspace := ""
	if ok {
		workspace = string(proj.Session.WorkspaceID)
	} else if d.draftWorkspace != "" {
		workspace = d.draftWorkspace
	}
	ui.Column(c.Key("terminal-drawer")).Height(terminalHeight).Gap(6).Padding(8, 12).
		Label(msg(c, "terminal.drawerLabel", nil)).
		BorderWidth(1, 0, 0, 0).BorderColor(t.Border).
		Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, icons.Terminal)
				ui.Text(c, msg(c, "terminal.title", nil)).Bold()
				ui.Spacer(c)
				if workspace != "" {
					if ui.Button(c.Key("new-terminal"), msg(c, "terminal.new", nil)).Clicked() {
						d.createTerminal(workspace)
					}
				}
				if ui.Button(c, "").Label(msg(c, "terminal.close", nil)).Children(func() {
					ui.Icon(c, icons.Close)
				}).Clicked() {
					d.terminalOpen = false
				}
			})
			d.drawerBody(c, workspace)
		})
}

// drawerSessionView is one drawer row's copied fields: the view reads the
// copy, so the attach goroutine's writes and the view's reads never share
// a field.
type drawerSessionView struct {
	id, title string
	// workspace and status drive the row's actions and note.
	workspace, status, note string
	widget                  TerminalWidget
}

// drawerBody is the drawer's body: the attached sessions' renderers, or
// the workspace's listed PTYs, or the empty state.
func (d *Desktop) drawerBody(c *ui.Context, workspace string) {
	t := c.Theme()
	var attached, listed []drawerSessionView
	d.mu.Lock()
	for _, session := range d.terminals {
		view := drawerSessionView{
			id: session.id, title: session.title,
			workspace: session.workspace, status: session.status, note: session.note,
			widget: session.widget,
		}
		if view.widget != nil {
			attached = append(attached, view)
		} else {
			listed = append(listed, view)
		}
	}
	d.mu.Unlock()
	if len(attached) == 0 && len(listed) == 0 {
		ui.Column(c).Grow(1).Justify(ui.Center).AlignItems(ui.Center).Gap(6).
			Children(func() {
				ui.Text(c, msg(c, "terminal.empty", nil)).Bold()
				ui.Text(c, msg(c, "terminal.empty.hint", nil)).TextColor(t.TextMuted).FontSize(12)
				if workspace != "" {
					if ui.Button(c.Key("empty-new-terminal"), msg(c, "terminal.create", nil)).Clicked() {
						d.createTerminal(workspace)
					}
				}
			})
		return
	}
	for _, session := range attached {
		session := session
		ui.Column(c.Key("terminal-" + session.id)).Grow(1).Gap(2).Children(func() {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, session.title).FontSize(12)
				ui.Text(c, terminalStatusNote(c, session.status, session.note)).TextColor(t.TextMuted).FontSize(11)
				ui.Spacer(c)
				if ui.Button(c, "").Label(msg(c, "terminal.detach",
					map[string]any{"label": session.title})).Children(func() {
					ui.Icon(c, icons.Close).FontSize(12)
				}).Clicked() {
					d.detachTerminal(session.id, session.workspace)
				}
			})
			ui.Column(c.Key("terminal-view")).Grow(1).Children(func() {
				session.widget.View(c)
			})
		})
	}
	if len(attached) == 0 && len(listed) > 0 {
		ui.Scroll(c.Key("pty-list")).Grow(1).Children(func() {
			ui.Column(c).Gap(4).Children(func() {
				for _, session := range listed {
					session := session
					label := session.title
					if label == "" {
						label = session.id
					}
					if ui.Button(c.Key("attach-"+session.id), msg(c, "terminal.attach",
						map[string]any{"label": label})).
						Justify(ui.Start).Clicked() {
						d.attachTerminal(session.workspace, session.id, session.title)
					}
				}
			})
		})
	}
}

// terminalStatusNote is one attached session's status line.
func terminalStatusNote(c *ui.Context, status, note string) string {
	switch status {
	case "reconnecting":
		return msg(c, "terminal.reconnecting", nil)
	case "failed", "exited":
		return note
	}
	return ""
}

// detachTerminal stops one session's renderer and drops it from the
// drawer. The PTY itself survives: it is workspace-owned.
func (d *Desktop) detachTerminal(id, workspace string) {
	d.mu.Lock()
	var widget TerminalWidget
	kept := d.terminals[:0]
	for _, existing := range d.terminals {
		if existing.workspace == workspace && existing.id == id {
			widget = existing.widget
			continue
		}
		kept = append(kept, existing)
	}
	d.terminals = kept
	d.mu.Unlock()
	if widget != nil {
		widget.Close()
	}
}

// clearTerminals drops the drawer's state: a server or session change
// carries nothing over, and the sockets close.
func (d *Desktop) clearTerminals() {
	d.mu.Lock()
	sessions := d.terminals
	d.terminals = nil
	d.terminalsTried = nil
	d.mu.Unlock()
	for _, session := range sessions {
		if session.widget != nil {
			session.widget.Close()
		}
	}
}
