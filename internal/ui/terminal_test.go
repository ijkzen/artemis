package ui

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// openTerminalPanel opens the panel and runs its animation out, so the
// controls under it are laid out where the user sees them.
func openTerminalPanel(t *testing.T, h *desktopHarness) {
	t.Helper()
	if err := h.tt.Click("Toggle terminal"); err != nil {
		t.Fatalf("open the panel: %v", err)
	}
	settleTerminalAnimation(h.tt)
}

// settleTerminalAnimation runs the panel's open or close motion to its end.
func settleTerminalAnimation(tt *ui.Tester) {
	tt.Advance(terminalAnimation + 20*time.Millisecond)
	tt.Frame()
}

// gridFactory is the tests' terminal factory: the minimal VT grid over the
// attach socket, no native terminal library.
func gridFactory(conn io.ReadWriteCloser) (TerminalWidget, error) {
	return newGridWidget(conn, 80, 24), nil
}

// failingFactory refuses the MyGo renderer, forcing the panel's fallback.
func failingFactory(conn io.ReadWriteCloser) (TerminalWidget, error) {
	return nil, errors.New("libghostty-vt is not loaded")
}

// Opening the panel starts no terminal when the workspace has one: it
// lists the PTY, attaches it by itself, and keeps the tab and its output
// across a panel close and reopen.
func TestShellTerminalPanelAttachesAPTY(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setPTYs(wirePTYS())
	h.fake.setPTYReplay("hello from the fake\r\n", false)
	tt := h.tt

	openTerminalPanel(t, h)
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("hello from the fake") },
		"the replay to render")
	// The tab carries the working directory's leaf, the header the shell's
	// name, as the reference does.
	if !tt.HasText("repo") {
		t.Errorf("the tab is missing its title: %q", tt.Texts())
	}
	if !tt.HasText("zsh") {
		t.Errorf("the header is missing the shell label: %q", tt.Texts())
	}
	if h.fake.ptyCreateCount() != 0 {
		t.Errorf("the panel started %d terminals over a running one", h.fake.ptyCreateCount())
	}
	// Opening the panel puts the keyboard in the terminal.
	if active, _ := tt.TextInputActive(); !active {
		t.Errorf("the terminal did not take the keyboard")
	}

	// Live output lands in the same view.
	h.fake.pushLive("live line\r\n")
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("live line") },
		"the live output to render")

	// Closing and reopening keeps the terminal and its output.
	if err := tt.Click("Close terminal"); err != nil {
		t.Fatalf("close the panel: %v", err)
	}
	settleTerminalAnimation(tt)
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.Access("Terminal panel")
		return !ok
	}, "the panel to close")
	openTerminalPanel(t, h)
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("hello from the fake") },
		"the terminal state to survive the reopen")
}

// A workspace with no terminal starts one when the panel opens, in the
// workspace directory as the reference does, and the tab is its first.
func TestShellTerminalPanelStartsATerminal(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setPTYs(`{"items":[]}`)
	h.fake.setPTYReplay("fresh shell\r\n", false)
	tt := h.tt

	openTerminalPanel(t, h)
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("fresh shell") },
		"the started terminal to render")
	if h.fake.ptyCreateCount() != 1 {
		t.Fatalf("the panel started %d terminals, want one", h.fake.ptyCreateCount())
	}
	if !tt.HasText("repo") {
		t.Errorf("the first tab is missing its title: %q", tt.Texts())
	}

	// The plus starts a second tab, numbered as the reference does.
	if err := tt.Click("New terminal"); err != nil {
		t.Fatalf("start another terminal: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return h.fake.ptyCreateCount() == 2 && tt.HasText("repo 2")
	}, "the second tab")
}

// Tabs switch the shown terminal, and closing one ends its PTY: the last
// tab closes the panel, as the reference does.
func TestShellTerminalPanelClosesTabs(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setPTYs(wirePTYS())
	h.fake.setPTYReplay("first tab output\r\n", false)
	tt := h.tt

	openTerminalPanel(t, h)
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("first tab output") },
		"the first tab to render")
	// The next tab's terminal says something else, so a switch shows.
	h.fake.setNextCreateReplay("second tab output\r\n")
	if err := tt.Click("New terminal"); err != nil {
		t.Fatalf("start another terminal: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return tt.HasText("repo 2") && tt.HasText("second tab output")
	}, "the second tab")

	// Activating the first tab shows its own terminal again.
	if err := tt.Click("Terminal tab: repo"); err != nil {
		t.Fatalf("activate the first tab: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return tt.HasText("first tab output") && !tt.HasText("second tab output")
	}, "the first tab's terminal")

	// Closing the active tab ends its PTY and leaves the other in place.
	if err := tt.Click("Close repo"); err != nil {
		t.Fatalf("close the first tab: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		_, firstTab := tt.Access("Terminal tab: repo")
		return !firstTab && tt.HasText("repo 2") && len(h.fake.ptyDeletes()) == 1
	}, "the first tab to close")
	if got := len(h.fake.ptyDeletes()); got != 1 {
		t.Errorf("closing one tab deleted %d PTYs", got)
	}

	// Closing the last tab closes the panel.
	if err := tt.Click("Close repo 2"); err != nil {
		t.Fatalf("close the last tab: %v", err)
	}
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.Access("Terminal panel")
		return !ok
	}, "the panel to close with its last tab")
	if got := len(h.fake.ptyDeletes()); got != 2 {
		t.Errorf("the closes deleted %d PTYs, want two: %v", got, h.fake.ptyDeletes())
	}
}

// A socket that drops is reattached while its PTY runs: the panel replays
// the ring and keeps showing the terminal instead of vanishing.
func TestShellTerminalPanelReattaches(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setPTYs(wirePTYS())
	h.fake.setPTYReplay("replayed again\r\n", true)
	tt := h.tt

	openTerminalPanel(t, h)
	deadline := time.Now().Add(10 * time.Second)
	for {
		tt.Frame()
		if h.fake.ptyAttachCount() >= 2 && tt.HasText("replayed again") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the panel never reattached: attaches %d, texts %q",
				h.fake.ptyAttachCount(), tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A process that exits closes its tab, and the panel with it when it was
// the last; its PTY is deleted rather than left to decay.
func TestShellTerminalPanelClosesOnExit(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setPTYs(wirePTYS())
	h.fake.setPTYReplay("about to exit\r\n", false)

	openTerminalPanel(t, h)
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("about to exit") },
		"the terminal to render")

	// The process exits: the socket ends and the list reports it gone.
	h.fake.setPTYs(wirePTYSExited())
	h.fake.closePTY()
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.Access("Terminal panel")
		return !ok
	}, "the panel to close with the exit")
	deadline := time.Now().Add(5 * time.Second)
	for len(h.fake.ptyDeletes()) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the exited PTY was never deleted: %v", h.fake.ptyDeletes())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A factory the shell cannot use falls back to the minimal VT grid, which
// renders the stream's ANSI output.
func TestShellTerminalPanelFallsBackToTheGrid(t *testing.T) {
	h := newDesktopHarness(t)
	h.d.cfg.TerminalFactory = failingFactory
	h.fake.setPTYs(wirePTYS())
	h.fake.setPTYReplay("grid fallback\r\n", false)

	openTerminalPanel(t, h)
	awaitPanel(t, h, func(tt *ui.Tester) bool { return tt.HasText("grid fallback") },
		"the grid fallback to render")
}

// The renderer seam: an injected factory wins, and a factory the shell
// cannot use falls back to the built-in renderer instead of an error —
// the panel always has something to render.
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
		t.Fatalf("a failed factory left the panel nothing: %v", err)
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

// wirePTYSExited is the same PTY after its process ended.
func wirePTYSExited() string {
	return `{"items":[{"id":"pty_0192f3a0-7b1c-7d2e-8f3a-123456789abc","workspaceID":"` +
		wireWorkspace + `","title":"zsh","shell":"/bin/zsh","workdir":"/repo",` +
		`"status":"exited","cols":80,"rows":24,"created":5,"exited":6,"exitCode":0}]}`
}

// The panel's input reaches the PTY as the user types, through the send
// line of the fallback renderer when no native terminal is available.
func TestShellTerminalPanelCarriesInput(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setPTYs(wirePTYS())
	h.fake.setPTYReplay("ready\r\n", false)
	tt := h.tt

	openTerminalPanel(t, h)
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

// The reference's shell label and terminal palette: the executable's base
// name with PowerShell spelled out, and the Zai --color-terminal-bg equal
// to the page background (#161616 dark / #f8f8f8 light) so the canvas never
// draws a darker rectangle inside the terminal card.
func TestTerminalReferenceChrome(t *testing.T) {
	for _, tc := range []struct{ shell, want string }{
		{"/bin/zsh", "zsh"},
		{"/usr/local/bin/bash", "bash"},
		{`C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`, "PowerShell"},
		{"/opt/homebrew/bin/pwsh", "PowerShell"},
		{"", ""},
	} {
		if got := formatShellLabel(tc.shell); got != tc.want {
			t.Errorf("formatShellLabel(%q) = %q, want %q", tc.shell, got, tc.want)
		}
	}
	if got := terminalTheme(true).Background; got != ui.Hex("#161616") {
		t.Errorf("the dark terminal page = %v, want the Zai background #161616", got)
	}
	if got := terminalTheme(false).Background; got != ui.Hex("#f8f8f8") {
		t.Errorf("the light terminal page = %v, want the Zai background #f8f8f8", got)
	}
	if got := terminalTheme(true).Selection; got != ui.RGBA(0x0e, 0xa5, 0xe9, 0.26) {
		t.Errorf("the dark selection = %v, want the sky at 26%%", got)
	}
	if r := terminalPanelRadius(); r != 6 && r != 12 {
		t.Errorf("terminalPanelRadius = %v, want the reference's 6 or 12", r)
	}
}

// The terminal card matches ZCode's frame geometry and background: a 4 DIP
// transparent resize strip above it (no resting divider line), 4 DIP
// gutters left, right and bottom, a 1px border on all four sides with
// rounded corners, and the terminal canvas painted in the same page color
// as the card so no inner rectangle stands out in either appearance.
func TestTerminalPanelBackgroundMatchesReferenceCard(t *testing.T) {
	for _, tc := range []struct {
		name       string
		appearance string
		r, g, b    uint8
	}{
		{"light", appearanceLight, 0xf8, 0xf8, 0xf8},
		{"dark", appearanceDark, 0x16, 0x16, 0x16},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newDesktopHarness(t)
			h.fake.setPTYs(wirePTYS())
			h.d.setAppearance(tc.appearance)
			tt := h.tt

			openTerminalPanel(t, h)
			tt.Move(2, 2)
			tt.Frame()

			card, ok := tt.Access("Terminal panel")
			if !ok {
				t.Fatal("the terminal card is missing")
			}
			divider, ok := tt.Access("Divider")
			if !ok {
				t.Fatal("the terminal resize strip is missing")
			}
			input, ok := tt.Access("Send to terminal")
			if !ok {
				t.Fatalf("the fallback terminal input is missing: %v", tt.Texts())
			}

			cardB := card.Bounds
			divB := divider.Bounds
			cardBottom := cardB.Y + cardB.H
			midY := cardB.Y + cardB.H/2
			midX := cardB.X + cardB.W/2
			near := func(got, want float32) bool {
				return got >= want-1 && got <= want+1
			}
			// Access("Divider") reports the 6 DIP drag handle's box, which is
			// centered on the 4 DIP visual strip: the strip's midpoint sits
			// 2 DIPs above the card top (leaving 4 DIPs from content to card).
			if !near((divB.Y+divB.H/2)-cardB.Y, -2) {
				t.Errorf("resize strip center is %v above card top, want 2 (4 DIP visual strip)", cardB.Y-(divB.Y+divB.H/2))
			}
			if !near(cardB.X-divB.X, terminalPanelOuterInset) {
				t.Errorf("left outer gutter = %v, want 4", cardB.X-divB.X)
			}
			if !near((divB.X+divB.W)-(cardB.X+cardB.W), terminalPanelOuterInset) {
				t.Errorf("right outer gutter = %v, want 4", (divB.X+divB.W)-(cardB.X+cardB.W))
			}
			if !near(cardB.Y-(divB.Y+divB.H), 0) {
				t.Errorf("card top sits at %v, want right below the 4 DIP strip at %v", cardB.Y, divB.Y+divB.H)
			}
			if !near(cardBottom+terminalPanelOuterInset, 820) {
				t.Errorf("card bottom + 4 = %v, want the 820 window bottom", cardBottom+terminalPanelOuterInset)
			}
			// 1 DIP border + 8 DIP bottom padding puts the terminal body 9 DIPs
			// above the card's outer bottom edge.
			if got := cardBottom - (input.Bounds.Y + input.Bounds.H); !near(got, 9) {
				t.Errorf("inner terminal bottom inset from card bottom = %v, want 9 (1 border + 8 padding)", got)
			}

			wantRGB := func(x, y float32) (uint8, uint8, uint8) { return px(tt, x, y) }
			assertBG := func(label string, x, y float32) {
				t.Helper()
				r, g, b := wantRGB(x, y)
				if r != tc.r || g != tc.g || b != tc.b {
					t.Errorf("%s pixel at (%.1f, %.1f) = (%d,%d,%d), want background (%d,%d,%d)",
						label, x, y, r, g, b, tc.r, tc.g, tc.b)
				}
			}
			assertBorder := func(label string, x, y float32) {
				t.Helper()
				r, g, b := wantRGB(x, y)
				if r == tc.r && g == tc.g && b == tc.b {
					t.Errorf("%s pixel at (%.1f, %.1f) = pure background (%d,%d,%d), want a visible 1px border",
						label, x, y, r, g, b)
				}
			}

			assertBG("card left inner band", cardB.X+6, midY)
			assertBG("card bottom inner band", midX, cardBottom-5)
			assertBG("terminal grid blank area", cardB.X+cardB.W-30, cardB.Y+48)
			assertBorder("left border", cardB.X+0.5, midY)
			assertBorder("right border", cardB.X+cardB.W-0.5, midY)
			assertBorder("top border", midX, cardB.Y+0.5)
			assertBorder("bottom border", midX, cardBottom-0.5)
			// Outside the bottom-left rounded corner arc the window's page
			// color shows through; a square corner would paint border here.
			assertBG("bottom-left rounded corner outside the arc", cardB.X+0.5, cardBottom-0.5)
			for i := 1; i <= 4; i++ {
				assertBG("resize strip without resting divider line", cardB.X+cardB.W-30, cardB.Y-float32(i)+0.5)
			}
		})
	}
}

// The divider above the panel resizes it, and the height settles into the
// preferences file, as the reference remembers its expanded size.
func TestShellTerminalPanelResizesAndRemembers(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setPTYs(wirePTYS())
	tt := h.tt

	openTerminalPanel(t, h)
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		_, ok := tt.Access("Terminal panel")
		return ok
	}, "the panel")
	divider, ok := tt.Access("Divider")
	if !ok {
		t.Fatalf("the panel divider is missing: %v", tt.Texts())
	}
	before := h.d.terminalPercent
	x := divider.Bounds.X + divider.Bounds.W/2
	y := divider.Bounds.Y + divider.Bounds.H/2
	tt.Press(x, y)
	tt.Move(x, y-120)
	tt.Frame()
	tt.Release(x, y-120)
	tt.Frame()
	after := h.d.terminalPercent
	if after <= before {
		t.Fatalf("the drag left the panel at %v%%, from %v%%", after, before)
	}

	// The size settles into the preferences after the drag's pause.
	tt.Advance(time.Second)
	tt.Frame()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got := loadPrefs(h.d.prefsPath).TerminalPercent; got == after {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the saved terminal height = %v, want %v",
				loadPrefs(h.d.prefsPath).TerminalPercent, after)
		}
		tt.Advance(time.Second)
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
}

// A terminal the server refuses leaves the failure and a visible New
// terminal primary action, the panel's documented empty state.
func TestShellTerminalPanelShowsACreateFailure(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setPTYs(`{"items":[]}`)
	h.fake.setRoute("POST", "/api/v1/workspaces/"+wireWorkspace+"/ptys", 429,
		`{"code":"pty_limit","message":"the workspace or server PTY limit is reached"}`)
	tt := h.tt

	openTerminalPanel(t, h)
	awaitPanel(t, h, func(tt *ui.Tester) bool {
		return tt.HasText("No terminal running") && tt.HasText("New terminal")
	}, "the failed panel's empty state")
	// The server's refusal rides the empty state as its detail.
	if !tt.HasText("Could not start a terminal") {
		t.Errorf("the failure detail is missing: %q", tt.Texts())
	}
}

// The panel opens and closes with motion: it starts clipped at nothing,
// grows to its saved share, and on close it stays until that share is
// gone. Opening a terminal must not resize the shell's grid frame by
// frame, so the panel inside the slot keeps its resting height.
func TestShellTerminalPanelAnimates(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setPTYs(wirePTYS())
	tt := h.tt

	if err := tt.Click("Toggle terminal"); err != nil {
		t.Fatalf("open the panel: %v", err)
	}
	tt.Frame()
	panel, ok := tt.Access("Terminal panel")
	if !ok {
		t.Fatalf("the panel is not built during its open: %v", tt.Texts())
	}
	if panel.Bounds.H != 0 {
		t.Fatalf("the panel opened at %v high at once, want the animation", panel.Bounds.H)
	}
	tt.Advance(terminalAnimation / 2)
	tt.Frame()
	mid, ok := tt.Access("Terminal panel")
	if !ok || mid.Bounds.H <= 0 {
		t.Fatalf("the panel did not grow mid-open: %+v (found %v)", mid.Bounds, ok)
	}
	settleTerminalAnimation(tt)
	full, ok := tt.Access("Terminal panel")
	if !ok || full.Bounds.H <= mid.Bounds.H {
		t.Fatalf("the panel did not reach its share: %+v (mid %v)", full.Bounds, mid.Bounds.H)
	}
	if full.Bounds.H < 150 || full.Bounds.H > 320 {
		t.Errorf("the settled panel is %v high, want about 30%% of the column", full.Bounds.H)
	}

	// Closing keeps the panel until its share is gone, then drops it.
	if err := tt.Click("Close terminal"); err != nil {
		t.Fatalf("close the panel: %v", err)
	}
	tt.Frame()
	if _, ok := tt.Access("Terminal panel"); !ok {
		t.Fatalf("the panel vanished instead of animating out")
	}
	tt.Advance(terminalAnimation / 2)
	tt.Frame()
	closing, ok := tt.Access("Terminal panel")
	if !ok || closing.Bounds.H <= 0 || closing.Bounds.H >= full.Bounds.H {
		t.Fatalf("the panel mid-close = %+v (found %v), want it shorter than %v",
			closing.Bounds, ok, full.Bounds.H)
	}
	settleTerminalAnimation(tt)
	if _, ok := tt.Access("Terminal panel"); ok {
		t.Fatalf("the panel stayed after its close")
	}
}

// Reduce motion opens and closes the panel at once, as every animation
// does.
func TestShellTerminalPanelHonorsReducedMotion(t *testing.T) {
	h := newDesktopHarness(t)
	h.fake.setPTYs(wirePTYS())
	tt := h.tt
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})

	if err := tt.Click("Toggle terminal"); err != nil {
		t.Fatalf("open the panel: %v", err)
	}
	tt.Frame()
	panel, ok := tt.Access("Terminal panel")
	if !ok || panel.Bounds.H < 150 {
		t.Fatalf("the panel with reduce motion = %+v (found %v), want its full share", panel.Bounds, ok)
	}
	if err := tt.Click("Close terminal"); err != nil {
		t.Fatalf("close the panel: %v", err)
	}
	tt.Frame()
	if _, ok := tt.Access("Terminal panel"); ok {
		t.Fatalf("the panel with reduce motion stayed after its close")
	}
}
