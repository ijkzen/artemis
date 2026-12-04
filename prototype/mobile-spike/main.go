// PROTOTYPE — throwaway feasibility spike, not production code.
//
// Question (wayfinder ticket #23): can MyGo's mobile backend build and run
// the pieces Artemis needs on iOS and Android?
//
// Covered here: HTTPS SSE with reconnect, a virtualized 10k-row list,
// streaming markdown + code, an IME-backed text input, and the system file
// picker. Lifecycle events (suspend/resume) and Go heap numbers are logged
// for host-side measurement.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

var started = time.Now()

var rows = 10000

type app struct {
	streamWin *mygo.Window
	listWin   *mygo.Window
	tabs      *mygo.Tabs

	md     markdown.Options
	mdText string

	input string

	list     ui.ListState
	firstRow int
	lastRow  int

	status     string
	connected  bool
	events     int
	reconnects int
	lastEvent  string

	serverURL  string
	pickResult string
	lifecycle  string
	heapMB     float64

	firstFrameLogged bool

	mu     sync.Mutex
	cancel context.CancelFunc
}

// ---------- SSE client ----------

func (a *app) reconnect() {
	a.mu.Lock()
	if a.cancel != nil {
		a.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	a.mu.Unlock()
	go a.runSSE(ctx)
}

func (a *app) runSSE(ctx context.Context) {
	backoff := 500 * time.Millisecond
	for {
		if ctx.Err() != nil {
			return
		}
		a.setStatus("connecting")
		err := a.streamOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		msg := "error"
		if err != nil {
			msg = err.Error()
		}
		a.streamWin.Update(func() {
			a.connected = false
			a.reconnects++
			a.status = "reconnecting"
			log.Printf("SPIKE sse disconnect err=%q", msg)
		})
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return
		}
		if backoff < 8*time.Second {
			backoff *= 2
		}
	}
}

func (a *app) streamOnce(ctx context.Context) error {
	tr := &http.Transport{
		// PROTOTYPE ONLY: the dev SSE server uses a self-signed certificate.
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}
	client := &http.Client{Transport: tr}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.serverURL+"/events", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	a.streamWin.Update(func() {
		a.connected = true
		a.status = "connected"
	})
	log.Printf("SPIKE sse connected url=%s", a.serverURL)

	r := bufio.NewReader(resp.Body)
	var data strings.Builder
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return err
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "":
			if data.Len() > 0 {
				a.onEvent(data.String())
				data.Reset()
			}
		case strings.HasPrefix(line, ":"):
			// keepalive comment
		case strings.HasPrefix(line, "data:"):
			data.WriteString(strings.TrimPrefix(line, "data:"))
		}
	}
}

type sseEvent struct {
	Text string `json:"text"`
}

func (a *app) onEvent(raw string) {
	var ev sseEvent
	if err := json.Unmarshal([]byte(raw), &ev); err != nil {
		log.Printf("SPIKE bad event: %v", err)
		return
	}
	a.streamWin.Update(func() {
		a.events++
		a.lastEvent = time.Now().Format("15:04:05")
		a.mdText += ev.Text
		if len(a.mdText) > 24000 {
			a.mdText = a.mdText[len(a.mdText)-24000:]
		}
	})
}

func (a *app) setStatus(s string) {
	a.streamWin.Update(func() { a.status = s })
}

// ---------- Views ----------

func (a *app) streamView(c *ui.Context) {
	if !a.firstFrameLogged {
		a.firstFrameLogged = true
		log.Printf("SPIKE first-frame ms=%d", time.Since(started).Milliseconds())
	}
	t := c.Theme()
	ui.Column(c).Fill().Padding(12).Gap(10).Children(func() {
		ui.Row(c).Gap(8).Children(func() {
			color := ui.Hex("#dc2626")
			if a.connected {
				color = ui.Hex("#16a34a")
			}
			ui.Text(c, "●").TextColor(color)
			ui.Text(c, a.status).Bold()
			ui.Textf(c, "events %d · reconnects %d · heap %.1f MB", a.events, a.reconnects, a.heapMB).
				TextColor(t.TextMuted).FontSize(12)
		})
		ui.Text(c, a.serverURL).TextColor(t.TextMuted).FontSize(11)

		ui.Scroll(c).Grow(1).Basis(0).Children(func() {
			if a.mdText == "" {
				ui.Text(c, "Waiting for the SSE stream…").TextColor(t.TextMuted)
			} else {
				markdown.Stream(c, a.mdText, &a.md)
			}
		})

		ui.Row(c).Gap(8).Children(func() {
			ui.TextInput(c.Key("ime-input"), &a.input).Grow(1).Placeholder("输入中文 / emoji / IME 测试").Label("IME input")
			if ui.Button(c, "Clear").Clicked() {
				a.input = ""
			}
		})
		ui.Textf(c, "input: %q", a.input).TextColor(t.TextMuted).FontSize(12)

		ui.Row(c).Gap(8).Children(func() {
			if ui.Button(c.Key("pick-file"), "Pick file…").Clicked() {
				go a.pickFile()
			}
			if ui.Button(c, "Reconnect").Clicked() {
				a.reconnect()
			}
			if a.tabs != nil && ui.Button(c.Key("open-list"), "Open 10k list").Clicked() {
				a.tabs.Select(1)
			}
		})
		ui.Text(c, a.pickResult).TextColor(t.TextMuted).FontSize(12)
		ui.Text(c, a.lifecycle).TextColor(t.TextMuted).FontSize(11)
	})
}

func (a *app) listView(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Fill().Children(func() {
		ui.Column(c).Padding(12).Gap(4).Children(func() {
			ui.Text(c, "10,000 virtualized rows").Bold()
			last := a.lastRow + 1
			if last < a.firstRow+1 {
				last = a.firstRow + 1
			}
			ui.Textf(c, "built rows %d–%d (of %d)", a.firstRow+1, last, rows).
				TextColor(t.TextMuted).FontSize(12)
		})
		ui.Row(c).Padding(0, 12, 8, 12).Gap(8).Children(func() {
			if ui.Button(c, "Jump to 9,500").Clicked() {
				a.list.ScrollTo(9499, ui.Start)
			}
			if ui.Button(c, "Back to top").Clicked() {
				a.list.ScrollTo(0, ui.Start)
			}
			if a.tabs != nil && ui.Button(c.Key("open-stream"), "Stream").Clicked() {
				a.tabs.Select(0)
			}
		})
		a.list.Key = func(i int) any { return i }
		ui.List(c, &a.list, rows, func(i int) {
			ui.Textf(c, "%d  ·  Row %d — virtualized item", i+1, i+1).Padding(10, 12)
		}).Grow(1)
		a.firstRow, a.lastRow = a.list.Visible()
	})
}

// ---------- Actions ----------

func (a *app) pickFile() {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Title:    "Pick a file",
		Multiple: false,
	})
	if err != nil {
		a.streamWin.Update(func() { a.pickResult = "picker error: " + err.Error() })
		return
	}
	if len(paths) == 0 {
		a.streamWin.Update(func() { a.pickResult = "picker: cancelled" })
		return
	}
	p := paths[0]
	info, statErr := os.Stat(p)
	head := make([]byte, 16)
	f, openErr := os.Open(p)
	if openErr == nil {
		_, _ = f.Read(head)
		_ = f.Close()
	}
	a.streamWin.Update(func() {
		if statErr != nil {
			a.pickResult = fmt.Sprintf("picked %s (stat error: %v)", filepath.Base(p), statErr)
			return
		}
		a.pickResult = fmt.Sprintf("picked %s · %d bytes · head %q", filepath.Base(p), info.Size(), head)
	})
	log.Printf("SPIKE picked path=%s size=%d", p, info.Size())
}

func (a *app) noteLifecycle(s string) {
	log.Printf("SPIKE lifecycle %s", s)
	a.streamWin.Update(func() { a.lifecycle = "lifecycle: " + s })
}

// ---------- Icons ----------

// tabIcon draws a 72×72 template PNG: a text bubble or list rows.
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
		// Speech bubble with three lines.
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

// ---------- Main ----------

func defaultServerURL() string {
	if runtime.GOOS == "android" {
		return "https://10.0.2.2:8443"
	}
	return "https://127.0.0.1:8443"
}

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	log.Printf("SPIKE main start goos=%s goarch=%s", runtime.GOOS, runtime.GOARCH)

	a := &app{serverURL: defaultServerURL(), status: "starting"}

	mygo.App.WhenReady(func() {
		a.streamWin = mygo.NewWindow(mygo.WindowOptions{
			Title:   "Stream",
			Content: ui.View(a.streamView),
			Hidden:  true,
		})
		a.listWin = mygo.NewWindow(mygo.WindowOptions{
			Title:   "10k List",
			Content: ui.View(a.listView),
			Hidden:  true,
		})
		tabs, err := mygo.NewTabs(
			mygo.TabItem{Title: "Stream", Symbol: "text.bubble", Icon: tabIcon(false), Window: a.streamWin},
			mygo.TabItem{Title: "10k List", Symbol: "list.number", Icon: tabIcon(true), Window: a.listWin},
		)
		if err != nil {
			log.Fatalf("SPIKE tabs: %v", err)
		}
		a.tabs = tabs
		log.Printf("SPIKE ready ms=%d", time.Since(started).Milliseconds())

		a.reconnect()

		mygo.Power.OnSuspend(func() { a.noteLifecycle("suspend") })
		mygo.Power.OnResume(func() {
			a.noteLifecycle("resume")
			a.reconnect()
		})
		mygo.App.OnActivate(func(visible bool) {
			a.noteLifecycle(fmt.Sprintf("activate visible=%v", visible))
		})
	})

	// Heap sampler for the idle-number in the UI and the log.
	go func() {
		var ms runtime.MemStats
		for {
			time.Sleep(5 * time.Second)
			runtime.ReadMemStats(&ms)
			if a.streamWin != nil {
				a.streamWin.Update(func() { a.heapMB = float64(ms.HeapAlloc) / (1 << 20) })
			}
			log.Printf("SPIKE heap alloc=%dKB sys=%dKB goroutines=%d", ms.HeapAlloc/1024, ms.Sys/1024, runtime.NumGoroutine())
		}
	}()

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
