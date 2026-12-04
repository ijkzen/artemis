// Command simclient is a throwaway MyGo native-UI client for the perf-baseline
// prototype. It shows a window with a virtualized transcript and streams SSE
// tokens into the last turn, so the harness can measure idle and streaming
// RSS/CPU of the real UI stack. It is NOT production code.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

type turn struct {
	prompt string
	text   string
	done   bool
}

type app struct {
	mu        sync.Mutex
	turns     []turn
	list      ui.ListState
	md        markdown.Options
	mode      string
	render    string
	coalesce  time.Duration
	events    atomic.Int64
	readyFile string
	readyOnce sync.Once
	win       *mygo.Window
	dirty     atomic.Bool
}

func (a *app) view(c *ui.Context) {
	a.readyOnce.Do(func() {
		if a.readyFile != "" {
			_ = os.WriteFile(a.readyFile, []byte(strconv.FormatInt(time.Now().UnixNano(), 10)), 0o644)
		}
	})

	a.mu.Lock()
	turns := make([]turn, len(a.turns))
	copy(turns, a.turns)
	a.mu.Unlock()

	theme := c.Theme()
	ui.Column(c).Fill().Padding(16).Gap(10).Children(func() {
		ui.Row(c).Gap(12).Children(func() {
			ui.Textf(c, "perf-baseline · %s", a.mode).FontSize(14).Bold()
			ui.Textf(c, "events %d · turns %d", a.events.Load(), len(turns)).FontSize(12).TextColor(theme.TextMuted)
		})
		if len(turns) == 0 {
			ui.Text(c, "no session content").TextColor(theme.TextMuted)
			return
		}
		ui.List(c, &a.list, len(turns), func(i int) {
			t := turns[i]
			ui.Column(c).Gap(4).Padding(8).Children(func() {
				ui.Textf(c, "user · %s", t.prompt).FontSize(12).TextColor(theme.TextMuted)
				if a.render == "plain" {
					ui.Text(c, t.text)
					return
				}
				if t.done {
					markdown.View(c, t.text, &a.md)
				} else {
					markdown.Stream(c, t.text, &a.md)
				}
			})
		}).Grow(1)
	})
}

func (a *app) startStream(server string) {
	a.mu.Lock()
	a.turns = append(a.turns, turn{prompt: "explain the runtime", done: false})
	a.mu.Unlock()

	id, err := createSession(server)
	if err != nil {
		log.Printf("simclient: create session: %v", err)
		return
	}
	url := fmt.Sprintf("%s/api/v1/sessions/%s/stream?rate=%s&size=%d",
		server, id, envStr("PERF_RATE", "50"), envInt("PERF_SIZE", 48))
	if n := envInt("PERF_STREAM_COUNT", 0); n > 0 {
		url += "&count=" + strconv.Itoa(n)
	}
	go a.readSSE(url)
}

func (a *app) readSSE(url string) {
	resp, err := http.Get(url)
	if err != nil {
		log.Printf("simclient: sse: %v", err)
		return
	}
	defer resp.Body.Close()

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if !bytes.HasPrefix(line, []byte("data: ")) {
			continue
		}
		var ev struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(line[len("data: "):], &ev); err != nil {
			continue
		}
		a.mu.Lock()
		if n := len(a.turns); n > 0 {
			a.turns[n-1].text += ev.Text
		}
		a.mu.Unlock()
		a.events.Add(1)
		a.requestFrame()
	}
	a.mu.Lock()
	if n := len(a.turns); n > 0 {
		a.turns[n-1].done = true
	}
	a.mu.Unlock()
	a.requestFrame()
}

// requestFrame invalidates per token, or marks the state dirty and lets a
// 60 Hz ticker coalesce tokens into frames, the way a real client should.
func (a *app) requestFrame() {
	if a.win == nil {
		return
	}
	if a.coalesce <= 0 {
		a.win.Invalidate()
		return
	}
	a.dirty.Store(true)
}

func (a *app) prefill(n, size int) {
	if n <= 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := 0; i < n; i++ {
		a.turns = append(a.turns, turn{
			prompt: fmt.Sprintf("turn %d", i),
			text:   sampleMarkdown(size, i),
			done:   true,
		})
	}
}

func sampleMarkdown(size, seed int) string {
	if size <= 0 {
		return ""
	}
	var b strings.Builder
	for b.Len() < size {
		fmt.Fprintf(&b, "## Section %d\n\nA paragraph with **bold**, `code`, and a [link](https://example.com).\n\n- item one\n- item two\n\n```go\nfunc f%d() int { return %d }\n```\n\n", seed, seed, seed)
	}
	return b.String()
}

func main() {
	mode := envStr("PERF_MODE", "blank")
	a := &app{
		mode:      mode,
		render:    envStr("PERF_RENDER", "markdown"),
		coalesce:  time.Duration(envInt("PERF_COALESCE_MS", 0)) * time.Millisecond,
		readyFile: os.Getenv("PERF_READY_FILE"),
	}
	a.list.FollowEnd = true
	if envStr("PERF_REVEAL", "default") == "atonce" {
		a.md.Reveal = &markdown.Reveal{Unit: markdown.AtOnce, Fade: -1}
	}
	a.prefill(envInt("PERF_PREFILL", 0), envInt("PERF_TURN_SIZE", 1024))

	server := os.Getenv("PERF_SERVER")
	seconds := envInt("PERF_SECONDS", 30)

	mygo.App.WhenReady(func() {
		a.win = mygo.NewWindow(mygo.WindowOptions{
			Title:   "Artemis perf-baseline client",
			Width:   760,
			Height:  560,
			Content: ui.View(a.view),
		})
		if a.coalesce > 0 {
			go func() {
				t := time.NewTicker(a.coalesce)
				defer t.Stop()
				for range t.C {
					if a.dirty.Swap(false) && a.win != nil {
						a.win.Invalidate()
					}
				}
			}()
		}
		switch mode {
		case "idle":
			go holdIdle(server)
		case "stream":
			a.startStream(server)
		}
		if seconds > 0 {
			time.AfterFunc(time.Duration(seconds)*time.Second, func() { mygo.App.Quit() })
		}
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

// holdIdle keeps the global SSE connection open with nothing happening.
func holdIdle(server string) {
	resp, err := http.Get(server + "/api/v1/global/stream")
	if err != nil {
		log.Printf("simclient: idle stream: %v", err)
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
}

func createSession(base string) (string, error) {
	resp, err := http.Post(base+"/api/v1/sessions", "application/json", bytes.NewReader([]byte("{}")))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	return out.ID, nil
}

func envStr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}
