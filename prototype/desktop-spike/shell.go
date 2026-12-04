package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/command"
)

// view is the whole 1280-DIP shell: rail, sidebar, session content,
// right context panel, composer, terminal drawer, approval sheet.
func (a *app) view(c *ui.Context) {
	a.recordView()
	t := c.Theme()
	ui.Row(c).Fill().Background(t.Background).Children(func() {
		a.rail(c)
		a.sidebar(c)
		ui.Column(c).Grow(1).FillHeight().Children(func() {
			a.header(c)
			ui.Row(c).Grow(1).Children(func() {
				ui.Column(c).Grow(1).FillHeight().Children(func() {
					a.content(c)
					if a.page != 7 {
						a.composer(c)
					}
					if a.terminalOpen {
						a.drawer(c)
					}
				})
				if a.rightOpen {
					a.rightPanel(c)
				}
			})
		})
	})
	a.paletteOverlay(c)
	a.approvalSheet(c)
}

// paletteOverlay proves the MyGo ui/command palette on the default
// Cmd/Ctrl+K binding.
func (a *app) paletteOverlay(c *ui.Context) {
	if !c.FocusTakesText() && c.Shortcut(ui.Cmd, ui.KeyK) {
		a.palette.Open = true
	}
	id, chosen := command.Palette(c, &a.palette, a.commands)
	if !chosen || !strings.HasPrefix(id, "p") {
		return
	}
	n, err := strconv.Atoi(id[1:])
	if err == nil && n >= 1 && n <= len(a.commands) {
		a.page = n - 1
	}
}

func (a *app) rail(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Width(60).FillHeight().Gap(10).Padding(10, 8).
		AlignItems(ui.Center).
		BorderWidth(0, 1, 0, 0).BorderColor(t.Border).
		Children(func() {
			for i, s := range a.servers {
				i, s := i, s
				b := ui.Button(c, string(rune('A'+i))).Label("Server " + s.name).Width(34).Height(34)
				if i == a.activeServer {
					b.Background(t.Accent).TextColor(t.AccentText)
				}
				if b.Clicked() {
					a.activeServer = i
				}
				ui.Box(c).Width(7).Height(7).Radius(4).Background(statusColor(t, s.status))
			}
			ui.Spacer(c)
			if ui.Button(c, "+").Label("Add server").Width(34).Height(34).Clicked() {
				a.lastURL = "add-server"
				a.page = 4
			}
		})
}

func (a *app) sidebar(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Width(260).FillHeight().Padding(12, 12).Gap(8).
		BorderWidth(0, 1, 0, 0).BorderColor(t.Border).
		Children(func() {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "Artemis").Bold()
				ui.Spacer(c)
				ui.Text(c, a.servers[a.activeServer].name).TextColor(t.TextMuted)
			})
			ui.TextInput(c, &a.search).Placeholder("Filter sessions")
			ui.Column(c).Grow(1).Gap(10).Children(func() {
				for wi, ws := range a.workspaces {
					wi, ws := wi, ws
					ui.Text(c, strings.ToUpper(ws.name)).TextColor(t.TextMuted).FontSize(11)
					for si, s := range ws.sessions {
						if !strings.Contains(strings.ToLower(ws.name+" "+s.title), strings.ToLower(a.search)) {
							continue
						}
						label := s.title
						if s.child {
							label = "  ↳ " + label
						}
						b := ui.Button(c, label).Grow(1).Justify(ui.Start).Height(28)
						if wi == 0 && si == a.activeSession {
							b.Background(t.SurfacePressed)
						}
						if b.Clicked() {
							a.activeSession = si
						}
						ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
							ui.Box(c).Width(6).Height(6).Radius(3).Background(statusColor(t, s.status))
							ui.Text(c, statusLabel(s.status)).TextColor(t.TextMuted).FontSize(11)
						})
					}
				}
			})
			ui.Row(c).Gap(6).Children(func() {
				if ui.Button(c, "+ Session").Clicked() {
					a.page = 2
				}
				if ui.Button(c, "Spike pages").Clicked() {
					a.page = 0
				}
			})
		})
}

// si2 is gone: the loop above uses per-iteration variables (Go 1.22+).

func (a *app) header(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).Height(46).Padding(0, 14).Gap(10).AlignItems(ui.Center).
		BorderWidth(0, 0, 1, 0).BorderColor(t.Border).
		Children(func() {
			title := "P1 · Stack parity and shell"
			if a.page > 0 {
				title = fmt.Sprintf("P%d · %s", a.page+1, spikeTitles[a.page-1])
			}
			ui.Column(c).Gap(1).Children(func() {
				ui.Text(c, title).Bold()
				ui.Text(c, "local / artemis / Spike harness").TextColor(t.TextMuted).FontSize(11)
			})
			ui.Spacer(c)
			if ui.Button(c, "Palette ⌘K").Clicked() {
				a.page = 0
			}
			if ui.Button(c, "Terminal").Clicked() {
				a.terminalOpen = !a.terminalOpen
			}
			if ui.Button(c, "Panel").Clicked() {
				a.rightOpen = !a.rightOpen
			}
			if ui.Button(c, "Stop").Clicked() {
				a.stopStream()
			}
		})
}

func (a *app) content(c *ui.Context) {
	switch a.page {
	case 0:
		a.p1Page(c)
	case 1:
		a.p2Page(c)
	case 2:
		a.p3Page(c)
	case 3:
		a.p4Page(c)
	case 4:
		a.p5Page(c)
	case 5:
		a.p6Page(c)
	case 6:
		a.p7Page(c)
	case 7:
		a.p8Page(c)
	}
}

func (a *app) composer(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Padding(8, 12).Gap(6).
		BorderWidth(1, 0, 0, 0).BorderColor(t.Border).
		Children(func() {
			if a.approvalOpen || a.approvalResult != "" {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					msg := "⚠ 1 approval pending"
					if a.approvalResult != "" {
						msg = "Approval: " + a.approvalResult
					}
					if ui.Button(c, msg).Clicked() {
						a.approvalOpen = true
						a.setKeepRunning(true)
					}
				})
			}
			ui.Row(c).Gap(8).AlignItems(ui.End).Children(func() {
				ui.TextArea(c, &a.draft).Lines(1, 6).Grow(1).Placeholder("Message the agent…").
					OnTextKey(func(k ui.TextKey) bool {
						if k.Key == ui.KeyEnter && k.Mods == 0 {
							a.sendDraft(k.Text())
							k.SetText("")
							return true
						}
						return false
					})
				label := "Send"
				if a.streaming {
					label = "Steer"
				}
				if ui.PrimaryButton(c, label).Disabled(strings.TrimSpace(a.draft) == "").Clicked() {
					a.sendDraft(a.draft)
					a.draft = ""
				}
				if ui.Button(c, "Queue").Disabled(!a.streaming || strings.TrimSpace(a.draft) == "").Clicked() {
					a.sent = append(a.sent, "queued: "+a.draft)
					a.draft = ""
				}
			})
			if a.composing {
				ui.Text(c, "IME composition in progress — Enter does not send").TextColor(t.Warning).FontSize(11)
			}
		})
}

func (a *app) sendDraft(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	a.sent = append(a.sent, text)
}

func (a *app) drawer(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Height(240).Gap(6).Padding(8, 12).
		BorderWidth(1, 0, 0, 0).BorderColor(t.Border).
		Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "Terminal").Bold()
				ui.Text(c, "workspace terminal · PTY ws").TextColor(t.TextMuted).FontSize(11)
				ui.Spacer(c)
				if ui.Button(c, "Close").Clicked() {
					a.terminalOpen = false
				}
			})
			a.terminalView(c)
		})
}

func (a *app) rightPanel(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Width(330).FillHeight().Padding(10, 12).Gap(8).
		BorderWidth(0, 0, 0, 1).BorderColor(t.Border).
		Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Tabs(c, &a.rightTab, "Files", "Changes", "Todos")
				ui.Spacer(c)
				if ui.Button(c, "×").Label("Close panel").Clicked() {
					a.rightOpen = false
				}
			})
			switch a.rightTab {
			case 0:
				ui.Text(c, "artemis/").Bold()
				for _, name := range []string{"cmd/artemis", "internal/ui", "internal/clientcore", "protocol/", "docs/spec"} {
					ui.Text(c, "  "+name).TextColor(t.TextMuted)
				}
			case 1:
				ui.Text(c, "M internal/ui/shell.go").TextColor(t.Success)
				ui.Text(c, "M internal/ui/pages.go").TextColor(t.Success)
				ui.Text(c, "+ internal/ui/icons/icons.go").TextColor(t.Success)
			case 2:
				ui.Text(c, "✓ P1 shell composition")
				ui.Text(c, "● P2 transcript")
				ui.Text(c, "○ P3–P8")
			}
			ui.Spacer(c)
			ui.Text(c, "Read-only context panel (spike)").TextColor(t.TextMuted).FontSize(11)
		})
}

func (a *app) approvalSheet(c *ui.Context) {
	if !a.approvalOpen {
		return
	}
	ui.Modal(c, &a.approvalOpen, func() {
		ui.Column(c).Gap(10).MinWidth(460).Children(func() {
			ui.Text(c, "Approval required").Bold()
			ui.Text(c, a.approvalTool+" · shell")
			ui.Text(c, a.approvalDetail).TextColor(c.Theme().TextMuted)
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, "Reject").Clicked() {
					a.approvalResult = "rejected"
					a.approvalOpen = false
					a.setKeepRunning(false)
				}
				if ui.Button(c, "Always allow").Clicked() {
					a.approvalResult = "always allowed (spike)"
					a.approvalOpen = false
					a.setKeepRunning(false)
				}
				if ui.PrimaryButton(c, "Allow once").Clicked() {
					a.approvalResult = "allowed once (spike)"
					a.approvalOpen = false
					a.setKeepRunning(false)
				}
			})
		})
	})
}
