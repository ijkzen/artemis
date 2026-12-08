package ui

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// gridFactory is the tests' terminal factory: the minimal VT grid over the
// attach socket, no native terminal library.
func gridFactory(conn io.ReadWriteCloser) (TerminalWidget, error) {
	return newGridWidget(conn, 80, 24), nil
}

// failingFactory refuses the MyGo renderer, forcing the drawer's fallback.
func failingFactory(conn io.ReadWriteCloser) (TerminalWidget, error) {
	return nil, errors.New("libghostty-vt is not loaded")
}

// The drawer attaches a PTY, renders the replay and live output, and keeps
// its state across a drawer close and reopen without vanishing.
func TestShellTerminalDrawerAttachesAPTY(t *testing.T) {
	h := newDesktopHarness(t)
	h.d.cfg.TerminalFactory = gridFactory
	h.fake.setPTYs(wirePTYS())
	h.fake.setPTYReplay("hello from the fake\r\n", false)
	tt := h.tt

	if err := tt.Click("Toggle terminal"); err != nil {
		t.Fatalf("open the drawer: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("zsh") },
		"the PTY list to show")
	if !tt.HasText("Attach zsh") {
		t.Errorf("the listed PTY is missing its attach button: %q", tt.Texts())
	}
	if err := tt.Click("Attach zsh"); err != nil {
		t.Fatalf("attach: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("hello from the fake") },
		"the replay to render")

	// Live output lands in the same view.
	h.fake.pushLive("live line\r\n")
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("live line") },
		"the live output to render")

	// Closing and reopening the drawer keeps the terminal and its output.
	if err := tt.Click("Close terminal"); err != nil {
		t.Fatalf("close the drawer: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.Access("Terminal drawer")
		return !ok
	}, "the drawer to close")
	if err := tt.Click("Toggle terminal"); err != nil {
		t.Fatalf("reopen the drawer: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("hello from the fake") },
		"the terminal state to survive the reopen")
}

// A socket that drops is reattached: the drawer replays the ring and keeps
// showing the terminal instead of vanishing.
func TestShellTerminalDrawerReattaches(t *testing.T) {
	h := newDesktopHarness(t)
	h.d.cfg.TerminalFactory = gridFactory
	h.fake.setPTYs(wirePTYS())
	h.fake.setPTYReplay("replayed again\r\n", true)
	tt := h.tt

	if err := tt.Click("Toggle terminal"); err != nil {
		t.Fatalf("open the drawer: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("zsh") },
		"the PTY list to show")
	if err := tt.Click("Attach zsh"); err != nil {
		t.Fatalf("attach: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("replayed again") },
		"the first replay to render")
	deadline := time.Now().Add(10 * time.Second)
	for {
		tt.Frame()
		if h.fake.ptyAttachCount() >= 2 && tt.HasText("replayed again") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the drawer never reattached: attaches %d, texts %q",
				h.fake.ptyAttachCount(), tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A factory the shell cannot use falls back to the minimal VT grid, which
// renders the stream's ANSI output.
func TestShellTerminalDrawerFallsBackToTheGrid(t *testing.T) {
	h := newDesktopHarness(t)
	h.d.cfg.TerminalFactory = failingFactory
	h.fake.setPTYs(wirePTYS())
	h.fake.setPTYReplay("grid fallback\r\n", false)
	tt := h.tt

	if err := tt.Click("Toggle terminal"); err != nil {
		t.Fatalf("open the drawer: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("zsh") },
		"the PTY list to show")
	if err := tt.Click("Attach zsh"); err != nil {
		t.Fatalf("attach: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("grid fallback") },
		"the grid fallback to render")
}

// The renderer seam: an injected factory wins, and a factory the shell
// cannot use falls back to the built-in renderer instead of an error —
// the drawer always has something to render.
func TestTerminalRendererPrefersTheInjectedFactory(t *testing.T) {
	d, err := NewDesktop(DesktopConfig{
		RegistryPath:  t.TempDir() + "/registry.json",
		SaveStatePath: t.TempDir() + "/savestate.json",
	})
	if err != nil {
		t.Fatalf("NewDesktop: %v", err)
	}
	t.Cleanup(func() { _ = d.Core().Close() })
	widget, err := d.terminalRenderer(nil, gridFactory)
	if err != nil {
		t.Fatalf("terminalRenderer: %v", err)
	}
	if _, ok := widget.(*gridWidget); !ok {
		t.Fatalf("the injected factory's widget = %T, want the grid", widget)
	}
	fallback, err := d.terminalRenderer(nil, failingFactory)
	if err != nil {
		t.Fatalf("a failed factory left the drawer nothing: %v", err)
	}
	if _, ok := fallback.(*gridWidget); !ok {
		t.Fatalf("the fallback widget = %T, want the grid", fallback)
	}
}

// fmt2PTYS is one workspace PTY the list returns.
func wirePTYS() string {
	return `{"items":[{"id":"pty_0192f3a0-7b1c-7d2e-8f3a-123456789abc","workspaceID":"` +
		wireWorkspace + `","title":"zsh","shell":"/bin/zsh","workdir":"/repo",` +
		`"status":"running","cols":80,"rows":24,"created":5}]}`
}

func TestShellTerminalDrawerCreatesAPTY(t *testing.T) {
	h := newDesktopHarness(t)
	h.d.cfg.TerminalFactory = gridFactory
	h.fake.setPTYs(`{"items":[]}`)
	tt := h.tt

	if err := tt.Click("Toggle terminal"); err != nil {
		t.Fatalf("open the drawer: %v", err)
	}
	tt.Frame()
	if err := tt.Click("New terminal"); err != nil {
		t.Fatalf("create a terminal: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("Attach zsh") },
		"the created PTY to show")
}

// The drawer's input reaches the PTY as the user types.
func TestShellTerminalDrawerCarriesInput(t *testing.T) {
	h := newDesktopHarness(t)
	h.d.cfg.TerminalFactory = gridFactory
	h.fake.setPTYs(wirePTYS())
	h.fake.setPTYReplay("ready\r\n", false)
	tt := h.tt

	if err := tt.Click("Toggle terminal"); err != nil {
		t.Fatalf("open the drawer: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("zsh") },
		"the PTY list to show")
	if err := tt.Click("Attach zsh"); err != nil {
		t.Fatalf("attach: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("ready") },
		"the replay to render")
	if err := tt.Click("Send to terminal"); err != nil {
		t.Fatalf("focus the send line: %v", err)
	}
	tt.Type("echo hi")
	tt.Key(0, ui.KeyEnter)
	deadline := time.Now().Add(5 * time.Second)
	for {
		tt.Frame()
		if strings.Contains(strings.Join(h.fake.ptyInputs(), ""), "echo hi") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the typed input never reached the PTY: %v", h.fake.ptyInputs())
		}
		time.Sleep(5 * time.Millisecond)
	}
}
