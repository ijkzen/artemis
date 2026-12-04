package main

import (
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"
)

func (a *app) phoneShell(c *ui.Context) {
	a.router.SystemStack = true
	ui.Column(c).Fill().Children(func() {
		a.router.View(c, func(r *ui.Route) {
			switch {
			case r.Match("/"):
				r.Title("Sessions")
				a.phoneTopBar(c)
				a.workspaceList(c)
			case r.Match("/workspaces/{id}"):
				ws := r.Param("id")
				r.Title(a.workspaceName(ws))
				a.sessionList(c, ws)
			case r.Match("/sessions/{id}"):
				sid := r.Param("id")
				r.Title(a.sessionTitle(sid))
				a.sessionPage(c, sid)
			case r.Match("/pairing"):
				r.Title("Add server")
				a.pairingView(c)
			default:
				r.Title("Not found")
				ui.Text(c, "Nothing here.").Padding(16)
			}
		})
	})
	a.serverSheet(c)
}

func (a *app) phoneTopBar(c *ui.Context) {
	t := c.Theme()
	s := a.activeServer()
	ui.Row(c).Padding(12, 12, 6, 12).Gap(8).Children(func() {
		statusDot(c, s.Status)
		ui.Text(c, s.Name).Bold()
		ui.Text(c, "· "+s.Link).TextColor(t.TextMuted).FontSize(12)
		ui.Box(c).Grow(1)
		if ui.Button(c, "Servers").Key("server-switcher").Clicked() {
			a.switchOpen = true
			log.Printf("SPIKE server-switcher opened")
		}
	})
}

func (a *app) workspaceName(id string) string {
	switch id {
	case "ws1":
		return "artemis"
	case "ws2":
		return "mygo-site"
	}
	return id
}

func (a *app) sessionTitle(id string) string {
	switch id {
	case "s1":
		return "Fix the permission gate"
	case "s2":
		return "Add relay reconnect"
	case "s3":
		return "Ship 0.2.0"
	}
	return id
}

func (a *app) workspaceList(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Fill().Gap(2).Padding(12).Children(func() {
		ui.Text(c, "Workspaces").Bold().FontSize(20)
		for _, ws := range []struct {
			id, name, path string
			sessions, pend int
			active         string
		}{
			{"ws1", "artemis", "~/Projects/GO-Project/artemis", 3, a.pending(), "2m ago"},
			{"ws2", "mygo-site", "~/dev/mygo-site", 1, 0, "yesterday"},
		} {
			w := ws
			row := ui.Row(c).Gap(10).Padding(12, 10).Radius(10).Key("ws-" + w.id).
				Role(ui.RoleButton).Label(w.name)
			if row.Clicked() {
				a.wsID = w.id
				a.router.Push("/workspaces/" + w.id)
				log.Printf("SPIKE nav workspace=%s", w.id)
			}
			row.Children(func() {
				ui.Column(c).Gap(2).Grow(1).Children(func() {
					ui.Text(c, w.name).Bold().FontSize(16)
					ui.Text(c, w.path).TextColor(t.TextMuted).FontSize(12)
				})
				ui.Column(c).Gap(2).Children(func() {
					ui.Textf(c, "%d sessions · %s", w.sessions, w.active).TextColor(t.TextMuted).FontSize(12)
					if w.pend > 0 {
						ui.Textf(c, "%d pending", w.pend).TextColor(ui.Hex("#b45309")).FontSize(12)
					}
				})
				ui.Text(c, "›").TextColor(t.TextMuted)
			})
		}
		ui.Box(c).Grow(1)
		ui.Text(c, "Status: "+a.status).TextColor(t.TextMuted).FontSize(11)
		ui.Text(c, a.logNote).TextColor(t.TextMuted).FontSize(11)
	})
}

func (a *app) sessionList(c *ui.Context, ws string) {
	t := c.Theme()
	ui.Column(c).Fill().Gap(2).Padding(12).Children(func() {
		ui.Row(c).Children(func() {
			ui.Text(c, "Sessions").Bold().FontSize(20)
			ui.Box(c).Grow(1)
			if ui.Button(c, "+").Key("new-session").Clicked() {
				a.sessionID = "s1"
				a.router.Push("/sessions/s1")
				log.Printf("SPIKE nav new-session")
			}
		})
		sessions := []struct {
			id, title, state, when string
			pend                   int
		}{
			{"s1", "Fix the permission gate", "awaiting approval", "2m ago", a.pending()},
			{"s2", "Add relay reconnect", "running", "14m ago", 0},
			{"s3", "Ship 0.2.0", "completed", "yesterday", 0},
		}
		if ws != "ws1" {
			sessions = sessions[:1]
			sessions[0] = struct {
				id, title, state, when string
				pend                   int
			}{"s4", "Landing page copy", "completed", "3d ago", 0}
		}
		for _, s := range sessions {
			sess := s
			row := ui.Row(c).Gap(10).Padding(12, 10).Radius(10).Key("sess-" + sess.id).
				Role(ui.RoleButton).Label(sess.title)
			if row.Clicked() {
				a.sessionID = sess.id
				a.router.Push("/sessions/" + sess.id)
				log.Printf("SPIKE nav session=%s", sess.id)
			}
			row.Children(func() {
				ui.Column(c).Gap(2).Grow(1).Children(func() {
					ui.Text(c, sess.title).FontSize(15)
					ui.Textf(c, "%s · %s", sess.state, sess.when).TextColor(t.TextMuted).FontSize(12)
				})
				if sess.pend > 0 {
					ui.Textf(c, "%d!", sess.pend).TextColor(ui.Hex("#b45309")).Bold().FontSize(12)
				}
				ui.Text(c, "›").TextColor(t.TextMuted)
			})
		}
	})
}

func (a *app) sessionPage(c *ui.Context, sid string) {
	t := c.Theme()
	a.sessionID = sid
	ui.Column(c).Fill().Children(func() {
		ui.Row(c).Padding(12, 12, 4, 12).Gap(8).Children(func() {
			ui.Column(c).Gap(1).Grow(1).Children(func() {
				ui.Text(c, a.sessionTitle(sid)).Bold().FontSize(15)
				ui.Textf(c, "%s · %s · %s", a.activeServer().Name, a.status, fmt.Sprintf("%d events", a.events)).
					TextColor(t.TextMuted).FontSize(11)
			})
			if ui.Button(c, "Details").Key("open-details").Clicked() {
				a.openDetails()
			}
		})
		ui.Row(c).Padding(0, 12, 4, 12).Gap(6).Children(func() {
			if ui.Button(c, "Approval").Key("sim-approval").Clicked() {
				a.addApproval(false)
			}
			if ui.Button(c, "Question").Key("sim-question").Clicked() {
				a.addQuestion()
			}
			if ui.Button(c, "Required").Key("sim-required").Clicked() {
				a.addApproval(true)
			}
		})
		a.transcript(c)
		a.pendingChip(c)
		a.composer(c)
	})
	a.approvalSheet(c)
	a.detailsSheet(c)
}

func (a *app) addApproval(required bool) {
	n := len(a.approvals) + 1
	ap := &approval{
		ID:       "ap-" + strconv.FormatInt(time.Now().UnixNano(), 10),
		Kind:     "approval",
		Tool:     "shell",
		Summary:  fmt.Sprintf("Run `go test ./...` in ~/dev/artemis? (%d)", n),
		Required: required,
		Pending:  true,
	}
	a.approvals = append(a.approvals, ap)
	a.approvalOpen = true
	a.approvalIndex = len(a.approvals) - 1
	a.createApproval(ap)
	a.syncBadges()
	mygo.Haptics.Light()
	log.Printf("SPIKE approval arrived id=%s required=%v pending=%d", ap.ID, required, a.pending())
	a.composerNote = "approval arrived"
}

func (a *app) addQuestion() {
	ap := &approval{
		ID:      "q-" + strconv.FormatInt(time.Now().UnixNano(), 10),
		Kind:    "question",
		Tool:    "question",
		Summary: "Which test target should run first?",
		Options: []string{"unit", "integration", "e2e"},
		Pending: true,
	}
	a.approvals = append(a.approvals, ap)
	a.approvalOpen = true
	a.approvalIndex = len(a.approvals) - 1
	a.createApproval(ap)
	a.syncBadges()
	mygo.Haptics.Light()
	log.Printf("SPIKE question arrived id=%s pending=%d", ap.ID, a.pending())
}

func (a *app) serverSheet(c *ui.Context) {
	if !a.switchOpen {
		return
	}
	mobile.Sheet(c, &a.switchOpen, mobile.SheetOptions{Detents: []float32{0.5, 0.92}, Label: "Servers"}, func() {
		t := c.Theme()
		ui.Column(c).Gap(8).Padding(16, 16, 16, 16).Children(func() {
			ui.Text(c, "Servers").Bold().FontSize(18)
			for i, s := range a.servers {
				idx, srv := i, s
				row := ui.Row(c).Gap(10).Padding(10, 12).Radius(8).Key("srv-" + srv.ID).
					Role(ui.RoleButton).Label(srv.Name)
				if row.Clicked() {
					a.active = idx
					a.switchOpen = false
					a.router.Push("/")
					a.logNote = "switched to " + srv.Name
					log.Printf("SPIKE server switched index=%d name=%s", idx, srv.Name)
				}
				row.Children(func() {
					statusDot(c, srv.Status)
					ui.Column(c).Gap(1).Grow(1).Children(func() {
						ui.Text(c, srv.Name).FontSize(15)
						ui.Textf(c, "%s · %s", srv.Link, srv.Status).TextColor(t.TextMuted).FontSize(12)
					})
					if srv.Pending > 0 {
						ui.Textf(c, "%d!", srv.Pending).TextColor(ui.Hex("#b45309")).Bold()
					}
				})
			}
			if ui.Button(c, "Add server").Key("add-server").Clicked() {
				a.switchOpen = false
				a.router.Push("/pairing")
				log.Printf("SPIKE nav pairing")
			}
			if ui.Button(c, "Manage servers").Key("manage-servers").Clicked() {
				a.switchOpen = false
				a.tabs.Select(1)
			}
		})
	})
}
