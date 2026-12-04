package main

import (
	"fmt"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

var spikeTitles = []string{
	"Virtualized transcript",
	"Composer and IME",
	"OS integration",
	"Managed artemisd",
	"Provider editor",
	"Terminal",
	"A11y, theme, locale",
}

type turn struct {
	id   int
	mine bool
	text string
	done bool
}

// ---------- P1: stack parity and shell ----------

func (a *app) p1Page(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Grow(1).Padding(16, 20).Gap(10).Children(func() {
		ui.Text(c, "P1 · MyGo standard-component shell").Bold().FontSize(20)
		ui.Text(c,
			"Desktop chrome is app-owned. This shell composes MyGo v0.11.1 ui primitives only: rail, sidebar, "+
				"session content, right context panel, composer, terminal drawer, approval sheet. No Onevra.").
			TextColor(t.TextMuted).MaxWidth(760)
		ui.Text(c, fmt.Sprintf("Build: %s/%s · Go %s · MyGo v0.11.1", runtime.GOOS, runtime.GOARCH, runtime.Version())).
			TextColor(t.TextMuted).FontSize(12)

		ui.Text(c, "Spike pages").Bold().MarginTop(8)
		ui.Row(c).Gap(8).Wrap().Children(func() {
			for i, title := range spikeTitles {
				page := i + 1
				if ui.Button(c, fmt.Sprintf("P%d · %s", page+1, title)).Clicked() {
					a.page = page
				}
			}
		})

		ui.Text(c, "APIs exercised by the shell").Bold()
		for _, check := range []string{
			"ui.Row / ui.Column / ui.Box / ui.Spacer — shell, rail, sidebar, panels",
			"ui.List with Key, FollowEnd, FollowAnimation=&ui.Smooth — transcript",
			"ui.markdown.Stream / View — assistant content",
			"ui.TextArea Lines() + OnTextKey — composer, IME-safe Enter",
			"ui.TextInput — session filter, forms",
			"ui.Tabs — Files / Changes / Todos",
			"ui.Modal — approval bottom sheet",
			"ui.editor.View / DiffView — Files and Changes panels (P1 stub)",
			"ui.command.Palette — Cmd/Ctrl+K palette (P1 stub)",
			"ui.SVG / ui.Icon — vendored Lucide icons (P1 stub)",
		} {
			ui.Text(c, "✓ "+check).TextColor(t.TextMuted)
		}
		ui.Spacer(c)
		ui.Text(c, "Pass criteria: every API above compiles on MyGo v0.11.1 and the shell builds on macOS, Windows, and Linux. "+
			"Results: RESULTS.md on the prototype/desktop-spike branch.").TextColor(t.TextMuted).FontSize(12)
	})
}

// ---------- P2: virtualized transcript ----------

func (a *app) resetTranscript() {
	a.turns = make([]*turn, 0, 200)
	for i := 0; i < 200; i++ {
		mine := i%2 == 0
		text := fmt.Sprintf("Turn %d — user prompt: review the current diff and tighten the permission rules.", i)
		if !mine {
			text = markdownReply(i)
		}
		a.turns = append(a.turns, &turn{id: i, mine: mine, text: text, done: true})
	}
	a.turnSeq = 200
	a.list = ui.ListState{FollowEnd: true, FollowAnimation: &ui.Smooth}
	a.streaming = false
	a.frameTimes = nil
	a.streamStop = nil
}

func markdownReply(i int) string {
	body := "### Reply " + fmt.Sprint(i) + "\n\n" +
		"Short paragraph with **bold**, `code`, and a [link](https://example.com).\n\n" +
		"- first item\n- second item\n\n" +
		"```go\nfunc check() bool { return true }\n```\n"
	if i%20 == 0 {
		body += "\n| col | value |\n|---|---|\n| a | 1 |\n| b | 2 |\n"
	}
	return body
}

func (a *app) p2Page(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Grow(1).Padding(12, 16).Gap(8).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "P2 · virtualized transcript").Bold()
			ui.Spacer(c)
			if ui.Button(c, "Stream 50 KB").Clicked() {
				a.streamReply()
			}
			if ui.Button(c, "Prepend 100 older").Clicked() {
				a.prependOlder()
			}
			if ui.Button(c, "Reset 200").Clicked() {
				a.resetTranscript()
			}
		})
		first, last := a.list.Visible()
		ui.Text(c, fmt.Sprintf("%d turns · visible %d–%d · following=%v · view-interval p95 %s",
			len(a.turns), first, last, a.list.AtEnd(), a.p95())).TextColor(t.TextMuted).FontSize(12)

		a.list.Key = func(i int) any { return a.turns[i].id }
		ui.List(c, &a.list, len(a.turns), func(i int) {
			a.turnRow(c, a.turns[i])
		}).Grow(1).Gap(14)
	})
}

func (a *app) turnRow(c *ui.Context, tr *turn) {
	t := c.Theme()
	if tr.mine {
		ui.Row(c).Children(func() {
			ui.Spacer(c)
			ui.Text(c, tr.text).Selectable().Padding(8, 12).Radius(12).
				Background(t.Surface).MaxWidth(560)
		})
		return
	}
	ui.Column(c).MaxWidth(760).Children(func() {
		if tr.done {
			markdown.View(c, tr.text, &a.md)
		} else {
			markdown.Stream(c, tr.text, &a.md)
		}
	})
}

func (a *app) recordView() {
	now := time.Now()
	if !a.lastView.IsZero() {
		a.frameTimes = append(a.frameTimes, now.Sub(a.lastView))
		if len(a.frameTimes) > 600 {
			a.frameTimes = a.frameTimes[len(a.frameTimes)-600:]
		}
	}
	a.lastView = now
}

func (a *app) p95() time.Duration {
	if len(a.frameTimes) == 0 {
		return 0
	}
	cp := append([]time.Duration(nil), a.frameTimes...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	return cp[int(float64(len(cp)-1)*0.95)]
}

func (a *app) prependOlder() {
	older := make([]*turn, 0, 100)
	for i := 0; i < 100; i++ {
		older = append(older, &turn{
			id:   a.turnSeq,
			mine: i%2 == 0,
			text: fmt.Sprintf("Older turn %d — loaded from the next history page.", i),
			done: true,
		})
		a.turnSeq++
	}
	a.turns = append(older, a.turns...)
}

// streamReply appends a 50 KB markdown reply at 100 tokens/s. Tokens are
// 40 bytes on average, so the stream lasts about 12.5 seconds.
func (a *app) streamReply() {
	if a.streaming {
		return
	}
	tr := &turn{id: a.turnSeq, text: ""}
	a.turnSeq++
	a.turns = append(a.turns, tr)
	a.streaming = true
	a.streamStop = make(chan struct{})
	a.setKeepRunning(true)
	src := bigReply()
	stop := a.streamStop
	go func() {
		defer func() {
			if a.win != nil {
				a.win.Update(func() {
					a.streaming = false
					a.setKeepRunning(false)
				})
			}
		}()
		for i := 0; i < len(src); {
			select {
			case <-stop:
				if a.win != nil {
					a.win.Update(func() { tr.done = true })
				}
				return
			default:
			}
			n := 40
			if n > len(src)-i {
				n = len(src) - i
			}
			for n < len(src)-i && src[i+n]&0xC0 == 0x80 {
				n++
			}
			i += n
			text := src[:i]
			time.Sleep(10 * time.Millisecond)
			if a.win != nil {
				a.win.Update(func() { tr.text = text })
			}
		}
		if a.win != nil {
			a.win.Update(func() { tr.done = true })
		}
	}()
}

func (a *app) stopStream() {
	if a.streamStop != nil {
		close(a.streamStop)
		a.streamStop = nil
	}
	a.streaming = false
	a.setKeepRunning(false)
	if n := len(a.turns); n > 0 {
		a.turns[n-1].done = true
	}
}

func bigReply() string {
	var b strings.Builder
	for i := 0; b.Len() < 50*1024; i++ {
		fmt.Fprintf(&b, "## Block %d\n\nA streamed paragraph with **bold** and `code` so the markdown parser has real work. "+
			"Selection must survive appends and the list must stay pinned to the end.\n\n"+
			"```go\nfunc block%d() string { return \"streamed\" }\n```\n\n", i, i)
	}
	return b.String()
}

// ---------- P3: composer and IME ----------

func (a *app) p3Page(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Grow(1).Padding(16, 20).Gap(12).Children(func() {
		ui.Text(c, "P3 · composer, IME, steer/queue").Bold().FontSize(20)
		ui.Text(c, "Type CJK with the system IME: Enter during composition must never send. Enter sends; Shift+Enter inserts a newline; "+
			"Cmd/Ctrl+Enter queues while a turn runs.").TextColor(t.TextMuted).MaxWidth(760)
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, fmt.Sprintf("Running: %v", a.streaming))
			if ui.Button(c, "Toggle running").Clicked() {
				a.streaming = !a.streaming
				a.setKeepRunning(a.streaming)
			}
			ui.Text(c, "Enter sends · Shift+Enter newline · Cmd/Ctrl+Enter queue").TextColor(t.TextMuted).FontSize(12)
		})
		ui.TextArea(c, &a.draft).Lines(2, 8).Height(140).Placeholder("Compose with an IME…").
			Label("P3 composer").AutoFocus().
			OnTextKey(func(k ui.TextKey) bool {
				switch {
				case k.Key == ui.KeyEnter && k.Mods == 0:
					a.sendDraft(k.Text())
					k.SetText("")
					return true
				case k.Key == ui.KeyEnter && k.Mods&(ui.Cmd|ui.Ctrl) != 0:
					a.sent = append(a.sent, "queued: "+k.Text())
					k.SetText("")
					return true
				}
				return false
			})
		ui.Text(c, "Sent / queued").Bold()
		for _, s := range a.sent {
			ui.Text(c, "• "+s).TextColor(t.TextMuted)
		}
		ui.Spacer(c)
		ui.Text(c, "Attachments: image paste and file drop are MyGo ui.TextArea/Clipboard capabilities; the spike records API presence. "+
			"20 MiB upload is a server concern (#22).").TextColor(t.TextMuted).FontSize(12)
	})
}

// ---------- P4: OS integration ----------

func (a *app) p4Page(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Grow(1).Padding(16, 20).Gap(10).Children(func() {
		ui.Text(c, "P4 · tray, notifications, deep links, lifecycle").Bold().FontSize(20)
		ui.Text(c, "Manual checks on macOS: tray icon states/menu, close-to-tray, Dock activate, notification click, "+
			"artemis-dev://pair warm/cold, single-instance forwarding, KeepRunning while hidden.").TextColor(t.TextMuted).MaxWidth(780)
		ui.Text(c, fmt.Sprintf("tray created: %v", a.tray != nil))
		ui.Text(c, fmt.Sprintf("notifications supported: %v", a.notifOK))
		ui.Text(c, fmt.Sprintf("last deep link: %q", a.lastURL))
		if a.pair != nil {
			ui.Text(c, fmt.Sprintf("parsed pair: %s · code %s · fp %s… · pv %q",
				a.pair.Endpoint, a.pair.Code, a.pair.Fingerprint[:8], a.pair.Protocol)).TextColor(t.Success)
		}
		if a.pairErr != "" {
			ui.Text(c, "pair link rejected: "+a.pairErr).TextColor(t.Danger)
		}
		ui.Text(c, fmt.Sprintf("KeepRunning held: %v", a.keepRunning != nil))
		if a.notifResult != "" {
			ui.Text(c, "notification result: "+a.notifResult).TextColor(t.Warning)
		}
		ui.Row(c).Gap(8).Wrap().Children(func() {
			if ui.Button(c, "Test notification").Clicked() {
				n := mygo.NewNotification(mygo.NotificationOptions{
					ID:     "spike-test",
					Title:  "Spike harness",
					Body:   "Approval needed",
					Group:  "spike/session",
					Silent: false,
				})
				if err := n.Show(); err != nil {
					a.notifResult = err.Error()
				} else {
					a.notifResult = "shown"
				}
			}
			if ui.Button(c, "Simulate pair link").Clicked() {
				a.handleURL("artemis-dev://pair?v=1&endpoint=https%3A%2F%2F127.0.0.1%3A54321&code=123456&fp=" + strings.Repeat("a", 64) + "&pv=1.0.0")
			}
			if ui.Button(c, "Toggle KeepRunning").Clicked() {
				a.setKeepRunning(a.keepRunning == nil)
			}
			if ui.Button(c, "Hide to tray").Clicked() {
				a.win.Hide()
			}
			if ui.Button(c, "Open approval sheet").Clicked() {
				a.approvalTool = "shell"
				a.approvalDetail = "go test ./internal/... (exact program text shown in monospace)"
				a.approvalOpen = true
				a.setKeepRunning(true)
			}
		})
		ui.Text(c, "Close the window: it must hide, not quit. Click the Dock icon: it must reappear. "+
			"With the window hidden, stream in P2 and check the app is not App-Napped.").TextColor(t.TextMuted).FontSize(12)
	})
}

// ---------- P8: theme, locale, accessibility ----------

func (a *app) p8Page(c *ui.Context) {
	t := c.Theme()
	prefs := c.Preferences()
	ui.Column(c).Grow(1).Padding(16, 20).Gap(10).Children(func() {
		ui.Text(c, "P8 · theme, locale, accessibility").Bold().FontSize(20)
		ui.Text(c, fmt.Sprintf("Theme dark: %v · source: %s · locale: %s", t.Dark, a.themeSource, a.locale)).TextColor(t.TextMuted)
		ui.Text(c, fmt.Sprintf("Preferences: text scale %.2f · reduce motion %v · high contrast %v · reduce transparency %v",
			prefs.TextScale, prefs.ReduceMotion, prefs.HighContrast, prefs.ReduceTransparency)).TextColor(t.TextMuted)
		ui.Row(c).Gap(8).Children(func() {
			if ui.Button(c, "System").Clicked() {
				a.themeSource = mygo.ThemeSystem
				mygo.Theme.SetSource(a.themeSource)
			}
			if ui.Button(c, "Light").Clicked() {
				a.themeSource = mygo.ThemeLight
				mygo.Theme.SetSource(a.themeSource)
			}
			if ui.Button(c, "Dark").Clicked() {
				a.themeSource = mygo.ThemeDark
				mygo.Theme.SetSource(a.themeSource)
			}
			if ui.Button(c, "English").Clicked() {
				a.locale = "en"
				mygo.App.SetLocale("en")
			}
			if ui.Button(c, "简体中文").Clicked() {
				a.locale = "zh-Hans"
				mygo.App.SetLocale("zh-Hans")
			}
		})
		ui.Text(c, "Accessibility: every icon-only control has Label/Role; the approval sheet traps and restores focus; "+
			"announcements are app-owned. Run a manual VoiceOver pass on this shell.").TextColor(t.TextMuted).MaxWidth(760)
		ui.Row(c).Gap(8).Children(func() {
			if ui.Button(c, "Icon-only: ×").Label("Close panel").Clicked() {
				a.rightOpen = false
			}
			ui.Text(c, "← has Label(\"Close panel\") for assistive technology").TextColor(t.TextMuted)
		})
	})
}

// ---------- status helpers ----------

func statusColor(t *ui.Theme, status string) ui.Color {
	switch status {
	case "live", "running", "idle":
		return t.Success
	case "connecting", "approval":
		return t.Warning
	case "unreachable", "failed":
		return t.Danger
	}
	return t.TextMuted
}

func statusLabel(status string) string {
	switch status {
	case "approval":
		return "needs approval"
	case "running":
		return "running"
	case "failed":
		return "failed"
	case "idle":
		return "idle"
	case "live":
		return "live"
	case "connecting":
		return "connecting"
	case "unreachable":
		return "unreachable"
	}
	return status
}
