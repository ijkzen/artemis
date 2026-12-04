package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"log"
	"strconv"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/mobile"
)

func statusColor(status string) ui.Color {
	switch status {
	case "live", "connected":
		return ui.Hex("#16a34a")
	case "connecting", "degraded", "reconnecting":
		return ui.Hex("#d97706")
	case "unreachable":
		return ui.Hex("#6b7280")
	default:
		return ui.Hex("#dc2626")
	}
}

func statusDot(c *ui.Context, status string) ui.Element {
	return ui.Text(c, "●").TextColor(statusColor(status)).FontSize(14).Label(status)
}

func (a *app) statusCounts() (int, int) {
	ap, q := 0, 0
	for _, x := range a.approvals {
		if !x.Pending {
			continue
		}
		if x.Kind == "question" {
			q++
		} else {
			ap++
		}
	}
	return ap, q
}

func (a *app) pendingChip(c *ui.Context) {
	ap, q := a.statusCounts()
	if ap+q == 0 {
		return
	}
	t := c.Theme()
	row := ui.Row(c).Padding(8, 12).Gap(8).Key("pending-chip").Role(ui.RoleButton).
		Background(ui.Hex("#fef3c7")).Radius(8)
	label := fmt.Sprintf("⚠ %d approval", ap)
	if ap != 1 {
		label += "s"
	}
	if q > 0 {
		label += fmt.Sprintf(" · %d question", q)
		if q != 1 {
			label += "s"
		}
	}
	if row.Clicked() {
		a.approvalOpen = true
		a.approvalIndex = a.firstPending()
		log.Printf("SPIKE pending-chip opened")
	}
	row.Children(func() {
		ui.Text(c, label).TextColor(ui.Hex("#92400e")).Bold().FontSize(13)
		ui.Text(c, "›").TextColor(t.TextMuted)
	})
}

func (a *app) firstPending() int {
	for i, x := range a.approvals {
		if x.Pending {
			return i
		}
	}
	return 0
}

func (a *app) transcript(c *ui.Context) {
	ui.Scroll(c).Grow(1).Basis(0).Padding(12, 12, 12, 4).Children(func() {
		ui.Column(c).Gap(10).Children(func() {
			for _, m := range a.messages {
				markdown.Stream(c, m, &a.md)
			}
			if a.streamText != "" {
				markdown.Stream(c, a.streamText, &a.md)
			}
			if a.syncNote != "" {
				ui.Text(c, a.syncNote).TextColor(c.Theme().TextMuted).FontSize(12)
			}
		})
	})
}

func (a *app) send() {
	if a.draft == "" {
		return
	}
	text := a.draft
	a.draft = ""
	a.messages = append(a.messages, "**You:** "+text)
	a.composerNote = fmt.Sprintf("sent %d chars", len(text))
	log.Printf("SPIKE composer submit chars=%d", len(text))
}

func (a *app) composer(c *ui.Context) {
	ui.Column(c).Gap(6).Padding(0, 12, 8, 12).Children(func() {
		ui.Row(c).Gap(8).Children(func() {
			in := ui.TextInput(c.Key("composer-input"), &a.draft).
				Placeholder("Message Artemis…").Label("Message").
				ReturnKey(ui.ReturnSend).Grow(1)
			if comp := in.Composing(); comp != a.composing {
				a.composing = comp
				log.Printf("SPIKE composer composing=%v", comp)
			}
			if in.Submitted() && !in.Composing() {
				a.send()
			}
			if ui.Button(c, "Send").Key("send").Clicked() {
				a.send()
			}
		})
		ui.Row(c).Gap(8).Children(func() {
			if ui.Button(c, "Photo").Key("pick-photo").Clicked() {
				go a.pickPhoto()
			}
			if ui.Button(c, "File").Key("pick-file").Clicked() {
				go a.pickFile()
			}
			if ui.Button(c, "Upload").Key("upload").Clicked() {
				go func() {
					p, err := a.bundledTestFile()
					if err != nil {
						a.win.Update(func() { a.uploadNote = err.Error() })
						return
					}
					a.uploadFile(p)
				}()
			}
			ui.Text(c, a.uploadNote).TextColor(c.Theme().TextMuted).FontSize(11).Grow(1)
		})
		if a.uploadPct > 0 && a.uploadPct < 1 {
			ui.Progress(c, a.uploadPct)
		}
		if a.composerNote != "" {
			ui.Text(c, a.composerNote).TextColor(c.Theme().TextMuted).FontSize(11)
		}
	})
}

func (a *app) pickPhoto() {
	path, err := pickImage()
	a.win.Update(func() {
		if err != nil {
			a.uploadNote = "photo: " + err.Error()
			return
		}
		a.lastPick = path
		a.uploadNote = "photo picked: " + path
	})
	if err == nil && path != "" {
		log.Printf("SPIKE photo picked path=%s", path)
		a.uploadFile(path)
	}
}

func (a *app) pickFile() {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Title: "Pick a file", Multiple: false})
	a.win.Update(func() {
		if err != nil {
			a.uploadNote = "file: " + err.Error()
			return
		}
		if len(paths) == 0 {
			a.uploadNote = "file: cancelled"
			return
		}
		a.lastPick = paths[0]
		a.uploadNote = "file picked: " + paths[0]
	})
	if err == nil && len(paths) > 0 {
		log.Printf("SPIKE file picked path=%s", paths[0])
		a.uploadFile(paths[0])
	}
}

// ---------------- approval / question sheet ----------------

func (a *app) approvalSheet(c *ui.Context) {
	if !a.approvalOpen {
		return
	}
	var cur *approval
	if a.approvalIndex >= 0 && a.approvalIndex < len(a.approvals) {
		cur = a.approvals[a.approvalIndex]
	}
	opts := mobile.SheetOptions{Detents: []float32{0.5, 0.92}, Label: "Approval request"}
	if cur != nil && cur.Required {
		opts.NoDismiss = true
	}
	mobile.Sheet(c, &a.approvalOpen, opts, func() {
		t := c.Theme()
		if cur == nil {
			ui.Text(c, "Nothing pending.").TextColor(t.TextMuted)
			return
		}
		ui.Column(c).Gap(10).Padding(16, 16, 16, 16).Children(func() {
			ui.Row(c).Gap(8).Children(func() {
				ui.Text(c, "Approval").Bold().FontSize(18)
				ui.Box(c).Grow(1)
				ui.Textf(c, "%d/%d", a.approvalIndex+1, len(a.approvals)).TextColor(t.TextMuted).FontSize(12)
			})
			ui.Text(c, cur.Tool).FontSize(13).TextColor(t.TextMuted)
			ui.Text(c, cur.Summary).FontSize(14)
			if cur.Required {
				ui.Text(c, "Required — this cannot be dismissed.").TextColor(ui.Hex("#dc2626")).FontSize(12)
			}
			if cur.Kind == "question" {
				ui.Text(c, "Choose an answer").Bold()
				for i, o := range cur.Options {
					opt := o
					if ui.Button(c, opt).Key("ap-opt-" + strconv.Itoa(i)).Clicked() {
						a.resolveApproval(cur, "answer:"+opt)
					}
				}
				if ui.Button(c, "Skip").Key("ap-skip").Clicked() {
					a.resolveApproval(cur, "skip")
				}
			} else {
				ui.Row(c).Gap(8).Children(func() {
					if ui.Button(c, "Allow once").Key("ap-once").Clicked() {
						a.resolveApproval(cur, "once")
					}
					always := ui.Button(c, "Always").Key("ap-always")
					if cur.Required {
						always.Disabled(true)
					}
					if always.Clicked() {
						a.resolveApproval(cur, "always")
					}
					if ui.Button(c, "Reject").Key("ap-reject").Clicked() {
						a.resolveApproval(cur, "reject")
					}
				})
			}
			ui.Row(c).Gap(8).Children(func() {
				if a.approvalIndex > 0 && ui.Button(c, "Previous").Key("ap-prev").Clicked() {
					a.approvalIndex--
				}
				if a.approvalIndex+1 < len(a.approvals) && ui.Button(c, "Next").Key("ap-next").Clicked() {
					a.approvalIndex++
				}
				ui.Box(c).Grow(1)
				if ui.Button(c, "Another device replies").Key("ap-elsewhere").Clicked() {
					go a.replyElsewhere(cur)
				}
			})
			ui.Text(c, a.composerNote).TextColor(t.TextMuted).FontSize(12)
		})
	})
}

func (a *app) resolveApproval(ap *approval, decision string) {
	ap.Pending = false
	ap.Winner = decision
	a.approvalOpen = false
	a.composerNote = "Decision: " + decision
	a.syncBadges()
	log.Printf("SPIKE approval resolved id=%s decision=%s", ap.ID, decision)
	mygo.Haptics.Light()
	go func() {
		code, winner, err := a.replyApproval(ap.ID, decision, "this-device")
		a.win.Update(func() {
			switch {
			case err != nil:
				a.composerNote = "reply failed: " + err.Error()
				log.Printf("SPIKE approval reply error=%v", err)
			case code == 409:
				a.composerNote = "Handled on another device"
				log.Printf("SPIKE approval 409 id=%s winner=%s", ap.ID, winner)
			default:
				a.composerNote = "Decision accepted: " + winner
				log.Printf("SPIKE approval accepted id=%s winner=%s", ap.ID, winner)
			}
		})
	}()
}

func (a *app) replyElsewhere(ap *approval) {
	code, winner, err := a.replyApproval(ap.ID, "allow", "other-device")
	a.win.Update(func() {
		if err != nil {
			a.composerNote = "other device failed: " + err.Error()
			return
		}
		a.composerNote = fmt.Sprintf("Another device replied (%d, %s) — decide here to see 409", code, winner)
		log.Printf("SPIKE approval other-device code=%d winner=%s", code, winner)
	})
}

// ---------------- details sheet ----------------

func (a *app) detailsSheet(c *ui.Context) {
	if !a.detailsOpen {
		return
	}
	mobile.Sheet(c, &a.detailsOpen, mobile.SheetOptions{Detents: []float32{0.5, 0.92}, Label: "Session details"}, func() {
		ui.Column(c).Gap(8).Padding(16, 16, 16, 16).Children(func() {
			ui.Row(c).Gap(8).Children(func() {
				for i, name := range []string{"Files", "Changes", "Todos"} {
					idx := i
					if ui.Button(c, name).Key("dt-" + name).Clicked() {
						a.detailsTab = idx
					}
				}
			})
			switch a.detailsTab {
			case 0:
				for _, f := range []string{"cmd/artemisd/main.go", "internal/session/actor.go", "internal/tool/shell.go", "README.md"} {
					ui.Text(c, "▸ "+f).FontSize(14)
				}
			case 1:
				ui.Text(c, " 2 files changed  +48 −7").FontSize(14)
				ui.Text(c, " M internal/session/actor.go").FontSize(13)
				ui.Text(c, " M internal/tool/shell.go").FontSize(13)
			default:
				ui.Text(c, "☐ Verify the mobile shell").FontSize(14)
				ui.Text(c, "☑ Pair over QR").FontSize(14).TextColor(c.Theme().TextMuted)
			}
		})
	})
}

func (a *app) openDetails() {
	a.detailsOpen = true
	log.Printf("SPIKE details opened")
}

// ---------------- icons ----------------

// tabIcon draws a 72×72 template PNG: a text bubble or gears/list rows.
func tabIcon(list bool) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 72, 72))
	fg := color.RGBA{0xff, 0xff, 0xff, 0xff}
	fill := func(x0, y0, x1, y1 int) {
		for y := y0; y < y1; y++ {
			for x := x0; x < x1; x++ {
				img.Set(x, y, fg)
			}
		}
	}
	if list {
		for i := 0; i < 4; i++ {
			y := 16 + i*12
			fill(14, y, 22, y+6)
			fill(28, y, 58, y+6)
		}
	} else {
		fill(14, 14, 58, 48)
		fill(24, 48, 34, 58)
		for i := 0; i < 3; i++ {
			fill(22, 22+i*8, 50-i*6, 26+i*8)
		}
		for y := 14; y < 48; y++ {
			for x := 14; x < 58; x++ {
				if (x < 20 || x >= 52) && (y < 20 || y >= 42) {
					img.Set(x, y, color.RGBA{})
				}
			}
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}
