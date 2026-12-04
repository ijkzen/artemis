package main

import (
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/mobile"
)

var (
	m1Editor = editor.State{Buffer: editor.NewBuffer("func main() {\n\tfmt.Println(\"pinned MyGo widgets\")\n}\n")}
	m1Zoom   mobile.ZoomState
)

func (a *app) settingsView(c *ui.Context) {
	ui.Column(c).Fill().Children(func() {
		ui.Text(c, "Settings").Bold().FontSize(20).Padding(16, 16, 8, 16)
		a.settingsContent(c)
	})
}

func (a *app) settingsContent(c *ui.Context) {
	t := c.Theme()
	ui.Scroll(c).Grow(1).Basis(0).Children(func() {
		ui.Column(c).Gap(10).Padding(16, 16, 16, 16).Children(func() {
			ui.Text(c, "Server").Bold()
			ui.Textf(c, "%s · %s · %s", a.activeServer().Name, a.activeServer().Link, a.status).FontSize(13)
			ui.Textf(c, "SSE events %d · reconnects %d · lastID %d", a.events, a.reconnects, a.lastID).
				TextColor(t.TextMuted).FontSize(12)
			ui.Text(c, a.syncNote).TextColor(t.TextMuted).FontSize(12)

			ui.Text(c, "Pairing").Bold()
			if ui.Button(c, "Scan a pairing QR").Key("settings-pair").Clicked() {
				a.tabs.Select(0)
				a.router.Push("/pairing")
			}
			ui.Text(c, a.registryNote).TextColor(t.TextMuted).FontSize(12)

			ui.Text(c, "Secrets (M6)").Bold()
			ui.Row(c).Gap(8).Children(func() {
				if ui.Button(c, "Write secret").Key("secret-set").Clicked() {
					a.writeSecret()
				}
				if ui.Button(c, "Read secret").Key("secret-get").Clicked() {
					a.readSecret()
				}
				if ui.Button(c, "Delete secret").Key("secret-del").Clicked() {
					a.deleteSecret()
				}
			})
			ui.Text(c, a.secretNote).TextColor(t.TextMuted).FontSize(12)

			ui.Text(c, "Notifications (M7)").Bold()
			if ui.Button(c, "Test notification").Key("notif-test").Clicked() {
				a.testNotification()
			}
			ui.Text(c, a.notifNote).TextColor(t.TextMuted).FontSize(12)

			ui.Text(c, "Lifecycle (M7)").Bold()
			ui.Textf(c, "last: %s", a.lifecycle).FontSize(13)
			if ui.Button(c, "Save state now (debug)").Key("save-state").Clicked() {
				b := a.onSaveState()
				a.logNote = fmt.Sprintf("saved %d bytes", len(b))
			}

			ui.Text(c, "Budgets (M9)").Bold()
			ui.Textf(c, "Go heap %.1f MB · %d events · width %.0f DIP", a.heapMB, a.events, a.width).FontSize(13)
			ui.Text(c, a.logNote).TextColor(t.TextMuted).FontSize(12)

			ui.Text(c, "Pinned widgets (M1)").Bold()
			mobile.Zoomable(c, &m1Zoom, mobile.ZoomOptions{Max: 4}, func() {
				ui.Text(c, "Pinch or double-tap to zoom").Padding(24)
			}).Height(110)
			editor.View(c, &m1Editor).Height(150)
			if ui.Button(c, "Push a window").Key("push-window").Clicked() {
				a.pushWindow()
			}

			ui.Text(c, "Build").Bold()
			ui.Textf(c, "MyGo v0.11.1 · shell %s · identifier dev.artemis.mobileui", a.shell).FontSize(13)
		})
	})
}

func (a *app) writeSecret() {
	val := []byte("tok-" + strconv.FormatInt(time.Now().UnixNano(), 36))
	err := mygo.Secrets.Set(secretKey, val)
	if err != nil {
		a.secretNote = "set error: " + err.Error()
		log.Printf("SPIKE secret set-error=%v", err)
		return
	}
	a.secretNote = fmt.Sprintf("wrote %d bytes; relaunch to verify persistence", len(val))
	log.Printf("SPIKE secret wrote bytes=%d", len(val))
}

func (a *app) readSecret() {
	v, err := mygo.Secrets.Get(secretKey)
	if err != nil {
		a.secretNote = "get: " + err.Error()
		log.Printf("SPIKE secret get-error=%v", err)
		return
	}
	a.secretNote = fmt.Sprintf("read %d bytes: %s…", len(v), string(v[:min(6, len(v))]))
	log.Printf("SPIKE secret read bytes=%d", len(v))
}

func (a *app) deleteSecret() {
	err := mygo.Secrets.Delete(secretKey)
	if err != nil {
		a.secretNote = "delete: " + err.Error()
		return
	}
	a.secretNote = "deleted"
	log.Printf("SPIKE secret deleted")
}

func (a *app) testNotification() {
	n := mygo.NewNotification(mygo.NotificationOptions{
		ID:    "spike-approval",
		Title: "Needs approval",
		Body:  "shell wants to run go test ./...",
	})
	n.OnClick(func() {
		log.Printf("SPIKE notification click id=%s", n.ID())
		a.win.Update(func() {
			a.notifNote = "notification tapped"
			a.tabs.Select(0)
			a.router.Push("/sessions/s1")
			a.addApproval(false)
		})
	})
	go func() {
		if err := n.Show(); err != nil {
			log.Printf("SPIKE notification error=%v", err)
			a.win.Update(func() { a.notifNote = "show: " + err.Error() })
			return
		}
		log.Printf("SPIKE notification shown id=%s", n.ID())
		a.win.Update(func() { a.notifNote = "notification shown" })
	}()
}

// pushWindow exercises Window.Push/Pop, the other navigation primitive in
// the M1 pin parity list.
func (a *app) pushWindow() {
	if a.pushedWin != nil {
		return
	}
	w := mygo.NewWindow(mygo.WindowOptions{
		Title: "Pushed page",
		Content: ui.View(func(c *ui.Context) {
			ui.Column(c).Fill().Padding(16).Gap(10).Children(func() {
				ui.Text(c, "Window.Push works").Bold().FontSize(18)
				ui.Text(c, "This page was pushed by Window.Push and closes with Window.Pop.").FontSize(13)
				if ui.Button(c, "Pop").Key("pop-window").Clicked() {
					a.pushedWin.Pop()
					a.pushedWin = nil
					log.Printf("SPIKE window pop")
				}
			})
		}),
		Hidden: true,
	})
	a.pushedWin = w
	a.settingsWin.Push(w)
	log.Printf("SPIKE window push")
}
