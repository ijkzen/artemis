package main

import (
	"fmt"

	"github.com/egoist/mygo/ui"
)

func (a *app) tabletShell(c *ui.Context) {
	if a.settingsOpen {
		a.tabletSettings(c)
		return
	}
	t := c.Theme()
	ui.Row(c).Fill().Children(func() {
		// Server rail
		ui.Column(c).Width(62).Fill().Padding(8, 8, 8, 8).Gap(10).
			Background(t.Surface).Children(func() {
			for i, s := range a.servers {
				idx, srv := i, s
				btn := ui.Column(c).Gap(2).Padding(4).Radius(8).Key("rail-" + srv.ID).
					Role(ui.RoleButton).Label(srv.Name)
				if btn.Clicked() {
					a.active = idx
					a.logNote = "switched to " + srv.Name
				}
				btn.Children(func() {
					ui.Text(c, initials(srv.Name)).Bold().FontSize(15)
					statusDot(c, srv.Status)
				})
			}
			ui.Box(c).Grow(1)
			if ui.Button(c, "⚙").Key("tablet-settings").Clicked() {
				a.settingsOpen = true
				a.settingsSub = "root"
			}
		})

		// Sidebar
		ui.Column(c).Width(270).Fill().Padding(12, 12, 8, 8).Gap(8).Children(func() {
			ui.TextInput(c.Key("tablet-search"), &a.tabletSearch).
				Placeholder("Search sessions").Label("Search").ReturnKey(ui.ReturnDone)
			ui.Text(c, "WORKSPACES").TextColor(t.TextMuted).FontSize(11).Bold()
			for _, ws := range []struct{ id, name string }{{"ws1", "artemis"}, {"ws2", "mygo-site"}} {
				w := ws
				ui.Text(c, w.name).Bold().FontSize(14).Padding(4, 6, 0, 4)
				for _, s := range a.tabletSessions(w.id) {
					sess := s
					row := ui.Row(c).Gap(8).Padding(8, 8).Radius(8).Key("t-" + sess.id).
						Role(ui.RoleButton).Label(sess.title)
					if row.Clicked() {
						a.sessionID = sess.id
						a.logNote = "tablet selected " + sess.title
					}
					row.Children(func() {
						if sess.id == a.sessionID {
							ui.Text(c, "●").FontSize(8).TextColor(t.Accent)
						}
						ui.Column(c).Gap(1).Grow(1).Children(func() {
							ui.Text(c, sess.title).FontSize(13)
							ui.Text(c, sess.state).TextColor(t.TextMuted).FontSize(11)
						})
						if sess.pend > 0 {
							ui.Text(c, fmt.Sprintf("%d!", sess.pend)).Bold().FontSize(11).
								TextColor(ui.Hex("#b45309"))
						}
					})
				}
			}
		})

		// Content
		ui.Column(c).Grow(1).Basis(0).Fill().Children(func() {
			ui.Row(c).Padding(12, 14, 4, 14).Gap(8).Children(func() {
				ui.Column(c).Gap(1).Grow(1).Children(func() {
					ui.Text(c, a.sessionTitle(a.sessionID)).Bold().FontSize(16)
					ui.Textf(c, "%s · %s · %d events", a.activeServer().Name, a.status, a.events).
						TextColor(t.TextMuted).FontSize(11)
				})
				if ui.Button(c, "Details").Key("open-details").Clicked() {
					a.openDetails()
				}
				if ui.Button(c, "Approval").Key("sim-approval").Clicked() {
					a.addApproval(false)
				}
			})
			a.transcript(c)
			a.pendingChip(c)
			a.composer(c)
		})

		// Right context panel
		ui.Column(c).Width(320).Fill().Padding(12, 12, 12, 12).Gap(8).
			Background(t.Surface).Children(func() {
			ui.Row(c).Gap(6).Children(func() {
				for i, name := range []string{"Files", "Changes", "Todos"} {
					idx := i
					if ui.Button(c, name).Key("rp-" + name).Clicked() {
						a.detailsTab = idx
					}
				}
			})
			switch a.detailsTab {
			case 0:
				for _, f := range []string{"cmd/artemisd", "internal/session", "internal/tool", "protocol", "README.md"} {
					ui.Text(c, "▸ "+f).FontSize(13)
				}
			case 1:
				ui.Text(c, " 2 files changed  +48 −7").FontSize(13)
				ui.Text(c, " M internal/session/actor.go").FontSize(12)
				ui.Text(c, " M internal/tool/shell.go").FontSize(12)
			default:
				ui.Text(c, "☐ Verify the mobile shell").FontSize(13)
				ui.Text(c, "☑ Pair over QR").FontSize(13)
			}
			ui.Box(c).Grow(1)
			ui.Text(c, "Terminal: desktop-only (amended #16)").TextColor(t.TextMuted).FontSize(10)
		})
	})
	a.approvalSheet(c)
	a.detailsSheet(c)
}

type tabletSession struct {
	id, title, state string
	pend             int
}

func (a *app) tabletSessions(ws string) []tabletSession {
	if ws != "ws1" {
		return []tabletSession{{"s4", "Landing page copy", "completed", 0}}
	}
	return []tabletSession{
		{"s1", "Fix the permission gate", "awaiting approval", a.pending()},
		{"s2", "Add relay reconnect", "running", 0},
		{"s3", "Ship 0.2.0", "completed", 0},
	}
}

func (a *app) tabletSettings(c *ui.Context) {
	ui.Column(c).Fill().Children(func() {
		ui.Row(c).Padding(12).Gap(8).Children(func() {
			if ui.Button(c, "‹ Back").Key("tablet-settings-back").Clicked() {
				a.settingsOpen = false
			}
			ui.Text(c, "Settings").Bold().FontSize(18)
		})
		a.settingsContent(c)
	})
}

func initials(name string) string {
	if name == "" {
		return "?"
	}
	return name[:1]
}
