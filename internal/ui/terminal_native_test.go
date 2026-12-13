package ui

import (
	"net"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
)

// The MyGo renderer fills the panel's body and takes the keyboard: a
// terminal element that is left unsized has no area to click and no input,
// which is what "the terminal does not react" looks like. The test needs
// the native terminal library, so it runs where the library is available
// and skips where it is not, as on CI.
func TestMyGoTerminalFillsThePanelAndTakesTyping(t *testing.T) {
	if err := terminal.Load(); err != nil {
		t.Skipf("the native terminal library is unavailable: %v", err)
	}
	// The app end of the socket: what the user types arrives here.
	app, term := net.Pipe()
	defer func() { _ = app.Close() }()
	defer func() { _ = term.Close() }()
	widget, err := defaultTerminalFactory(term)
	if err != nil {
		t.Fatalf("defaultTerminalFactory: %v", err)
	}
	mygo, ok := widget.(*mygoWidget)
	if !ok {
		t.Fatalf("the factory fell back to %T", widget)
	}
	defer mygo.Close()

	var focus bool
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Grow(1).Children(func() {
			ui.Column(c.Key("terminal-body")).Grow(1).Clip().Children(func() {
				mygo.View(c, focus)
				focus = false
			})
		})
	}, 640, 400)
	tt.Frame()
	info, ok := tt.Access("Terminal")
	if !ok {
		t.Fatalf("the terminal element is missing")
	}
	if info.Bounds.W <= 0 || info.Bounds.H <= 0 {
		t.Fatalf("the terminal's area is %v×%v, want the panel's body",
			info.Bounds.W, info.Bounds.H)
	}

	// A click in the grid gives the terminal the keyboard, and what is
	// typed reaches the socket.
	tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
	tt.Frame()
	tt.Type("hi")
	awaitTerminalInput(t, app, "hi")

	// Opening the panel asks the view to put the keyboard in the terminal
	// itself: the same typing goes through without a click.
	focus = true
	tt.Frame()
	tt.Type("ok")
	awaitTerminalInput(t, app, "ok")
}

// awaitTerminalInput reads the app end of the terminal's socket until it
// sees want.
func awaitTerminalInput(t *testing.T, app net.Conn, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	got := make([]byte, 0, 64)
	for time.Now().Before(deadline) {
		buf := make([]byte, 64)
		_ = app.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
		n, _ := app.Read(buf)
		if n > 0 {
			got = append(got, buf[:n]...)
			if string(got) == want {
				return
			}
		}
	}
	t.Fatalf("the terminal received %q, want %q", got, want)
}
