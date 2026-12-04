package main

import (
	"fmt"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
)

// terminalPane owns the one spike terminal. The real app has at most four
// attached PTYs (#14); P7 only proves the plugin and its packaging.
type terminalPane struct {
	term   *terminal.Terminal
	err    error
	loaded bool
}

func (a *app) loadTerminalAsync() {
	if a.term != nil && a.term.loaded {
		return
	}
	a.term = &terminalPane{loaded: true}
	go func() {
		term, err := terminal.New(terminal.Options{})
		if a.win != nil {
			a.win.Update(func() {
				a.term.term = term
				a.term.err = err
			})
		}
	}()
}

func (a *app) terminalView(c *ui.Context) {
	t := c.Theme()
	if a.term == nil || !a.term.loaded {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "Terminal not loaded (throwaway panel).").TextColor(t.TextMuted)
			if ui.Button(c, "Load libghostty-vt").Clicked() {
				a.loadTerminalAsync()
			}
		})
		return
	}
	if a.term.err != nil {
		ui.Text(c, "terminal unavailable: "+a.term.err.Error()).TextColor(t.Danger)
		return
	}
	if a.term.term == nil {
		ui.Text(c, "loading terminal…").TextColor(t.TextMuted)
		return
	}
	terminal.View(c, a.term.term).Fill()
}

func (a *app) p7Page(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Grow(1).Gap(8).Padding(12, 16).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "P7 · terminal").Bold().FontSize(20)
			ui.Spacer(c)
			if a.term != nil && a.term.term != nil {
				cols, rows := a.term.term.Size()
				ui.Text(c, fmt.Sprintf("%d×%d · exit %d", cols, rows, a.term.term.ExitCode())).TextColor(t.TextMuted)
			}
			if ui.Button(c, "Load").Clicked() {
				a.loadTerminalAsync()
			}
			if a.term != nil && a.term.term != nil {
				if ui.Button(c, "Send test line").Clicked() {
					a.term.term.Send([]byte("echo terminal-spike-ok\n"))
				}
			}
		})
		ui.Text(c, "MyGo plugins/terminal v0.11.1 ships libghostty-vt for darwin/linux/windows amd64+arm64 "+
			"(no cgo; the CLI installs the library into the app, go run/test downloads it to the user cache). "+
			"Windows/Linux runtime remains a manual check on those OSes; the spec's VT-grid fallback stays available.").
			TextColor(t.TextMuted).MaxWidth(860).FontSize(12)
		ui.Box(c).Grow(1).BorderWidth(1).BorderColor(t.Border).Radius(6).Children(func() {
			a.terminalView(c)
		})
	})
}
