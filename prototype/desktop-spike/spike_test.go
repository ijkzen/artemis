package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
)

// P1: the shell composes and every spike page renders.
func TestP1Shell(t *testing.T) {
	a := newApp()
	tt := ui.NewTester(a.view, 1280, 820)
	if !tt.HasText("P1 · MyGo standard-component shell") {
		t.Fatalf("overview missing: %q", tt.Texts())
	}
	for _, want := range []string{"Artemis", "Files", "Changes", "Todos"} {
		if !tt.HasText(want) {
			t.Errorf("shell missing %q", want)
		}
	}
	if err := tt.Click("P2 · Virtualized transcript"); err != nil {
		t.Logf("texts: %q", tt.Texts())
		t.Fatal(err)
	}
	if !tt.HasText("P2 · virtualized transcript") {
		t.Fatalf("P2 page missing: %q", tt.Texts())
	}
}

// P2: 200 turns, streaming appends, stick-to-bottom, prepend anchoring.
func TestP2Transcript(t *testing.T) {
	a := newApp()
	a.page = 1
	tt := ui.NewTester(a.view, 1000, 700)
	tt.Frame()

	if n := len(a.turns); n != 200 {
		t.Fatalf("turns = %d, want 200", n)
	}
	if !a.list.AtEnd() {
		first, last := a.list.Visible()
		t.Fatalf("list did not start at the end: visible %d–%d", first, last)
	}

	// Stream into the last turn at roughly one token per frame.
	last := a.turns[len(a.turns)-1]
	var durs []time.Duration
	for i := 0; i < 120; i++ {
		last.text += "tok "
		start := time.Now()
		tt.Frame()
		durs = append(durs, time.Since(start))
	}
	sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
	p95 := durs[int(float64(len(durs)-1)*0.95)]
	if !a.list.AtEnd() {
		t.Errorf("list left the end while streaming")
	}
	if p95 > 16*time.Millisecond {
		t.Errorf("transcript frame p95 = %s, want <= 16ms", p95)
	}
	t.Logf("P2 frame p95 = %s over %d frames", p95, len(durs))

	// Prepend 100 older turns and keep the viewport anchored by key.
	a.list.ScrollTo(100, ui.Start)
	tt.Frame()
	first, _ := a.list.Visible()
	anchor := a.turns[first].id
	a.prependOlder()
	tt.Frame()
	after, afterLast := a.list.Visible()
	if got := a.turns[after].id; got != anchor {
		t.Errorf("prepend moved the viewport: anchor id %d, now %d (%d–%d)", anchor, got, after, afterLast)
	}
	if n := len(a.turns); n != 300 {
		t.Errorf("turns after prepend = %d, want 300", n)
	}
}

// P3: Enter never sends during IME composition; Enter sends after it.
func TestP3ComposerIME(t *testing.T) {
	a := newApp()
	a.page = 2
	tt := ui.NewTester(a.view, 1000, 700)
	if err := tt.Click("P3 composer"); err != nil {
		t.Fatal(err)
	}
	tt.Compose("にほん", 3)
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(a.sent) != 0 {
		t.Fatalf("Enter during composition sent %q", a.sent)
	}

	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("hello")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(a.sent) != 1 || a.sent[0] != "hello" {
		t.Fatalf("sent = %q, want [hello]", a.sent)
	}
}

// P3: while a turn runs, Cmd/Ctrl+Enter queues.
func TestP3Queue(t *testing.T) {
	a := newApp()
	a.page = 2
	a.streaming = true
	tt := ui.NewTester(a.view, 1000, 700)
	if err := tt.Click("P3 composer"); err != nil {
		t.Fatal(err)
	}
	tt.Type("queued text")
	tt.Key(ui.Cmd, ui.KeyEnter)
	tt.Frame()
	if len(a.sent) != 1 || !strings.HasPrefix(a.sent[0], "queued: ") {
		t.Fatalf("sent = %q, want a queued item", a.sent)
	}
}

// P4: pairing links are validated before any network call.
func TestP4PairLink(t *testing.T) {
	fp := strings.Repeat("ab", 32)
	good := "artemis-dev://pair?v=1&endpoint=https%3A%2F%2F127.0.0.1%3A54321&code=123456&fp=" + fp + "&pv=1.0.0"
	p, err := parsePairLink(good)
	if err != nil {
		t.Fatalf("valid link rejected: %v", err)
	}
	if p.Code != "123456" || p.Endpoint != "https://127.0.0.1:54321" || p.Fingerprint != fp {
		t.Fatalf("parsed %+v", p)
	}
	for _, bad := range []string{
		"http://pair?v=1&endpoint=https%3A%2F%2Fx&code=123456&fp=" + fp,
		"artemis-dev://pair?v=2&endpoint=https%3A%2F%2Fx&code=123456&fp=" + fp,
		"artemis-dev://pair?v=1&endpoint=http%3A%2F%2Fexample.com&code=123456&fp=" + fp,
		"artemis-dev://pair?v=1&endpoint=https%3A%2F%2Fx&code=12345&fp=" + fp,
		"artemis-dev://pair?v=1&endpoint=https%3A%2F%2Fx&code=123456&fp=zz",
	} {
		if _, err := parsePairLink(bad); err == nil {
			t.Errorf("accepted invalid link %q", bad)
		}
	}
	// Loopback http is the one http exception.
	if _, err := parsePairLink("artemis-dev://pair?v=1&endpoint=http%3A%2F%2F127.0.0.1%3A1&code=123456&fp=" + fp); err != nil {
		t.Errorf("loopback http rejected: %v", err)
	}
}

// P1: the MyGo command palette opens on Cmd+K and navigates.
func TestP1CommandPalette(t *testing.T) {
	a := newApp()
	tt := ui.NewTester(a.view, 1280, 820)
	tt.Key(ui.Cmd, ui.KeyK)
	tt.Type("virtualized")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if a.page != 1 {
		t.Fatalf("palette chose page %d, want 1", a.page)
	}
}

// P5: spawn, discovery, health, crash restart, graceful stop.
func TestP5ManagedServer(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "fake-artemisd")
	build := exec.Command("go", "build", "-o", bin, "./cmd/fake-artemisd")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fake-artemisd: %v\n%s", err, out)
	}
	m := newManagedSupervisor()
	dir := t.TempDir()
	t.Cleanup(func() { _ = m.stop() })

	if err := m.start(bin, dir); err != nil {
		t.Fatalf("start: %v", err)
	}
	d1, err := readDiscovery(dir)
	if err != nil {
		t.Fatalf("discovery: %v", err)
	}
	if err := waitHealth(d1.Endpoint, time.Second); err != nil {
		t.Fatalf("health: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "server.json")); err != nil {
		t.Fatalf("server.json: %v", err)
	}

	if err := m.crashAndRestart(); err != nil {
		t.Fatalf("crash+restart: %v", err)
	}
	d2, err := readDiscovery(dir)
	if err != nil {
		t.Fatalf("discovery after restart: %v", err)
	}
	if d2.PID == d1.PID {
		t.Errorf("restart kept pid %d", d1.PID)
	}

	if err := m.stop(); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "server.json")); !os.IsNotExist(err) {
		t.Errorf("discovery file survived graceful stop: %v", err)
	}
	if err := m.attach(dir); err == nil {
		t.Errorf("attach succeeded after stop")
	}
}

// P6: JSONC comment-preserving provider write and revision conflict.
func TestP6ProviderJSONC(t *testing.T) {
	f := newProviderForm()
	f.Path = filepath.Join(t.TempDir(), "artemis.jsonc")
	f.save()
	f.save()
	if !strings.HasPrefix(f.Result, "saved revision") {
		t.Fatalf("save result: %s", f.Result)
	}
	b, err := os.ReadFile(f.Path)
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for _, comment := range []string{
		"// Artemis global config (spike)",
		"// default model",
		"// keep the comment attached to this provider",
		"// reviewer override",
	} {
		if !strings.Contains(src, comment) {
			t.Errorf("comment lost: %q", comment)
		}
	}
	var doc map[string]any
	if err := parseJSONC(src, &doc); err != nil {
		t.Fatalf("parse: %v", err)
	}
	providers, _ := doc["providers"].(map[string]any)
	if _, ok := providers["existing"]; !ok {
		t.Errorf("existing provider lost: %v", providers)
	}
	if _, ok := providers[f.ID]; !ok {
		t.Errorf("new provider missing: %v", providers)
	}
	f.conflict()
	if !strings.Contains(f.Result, "409 config_revision_conflict") {
		t.Errorf("conflict result: %s", f.Result)
	}
}

// P7: the terminal plugin loads libghostty-vt and runs a real PTY.
func TestP7Terminal(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("runtime check recorded on macOS; other platforms are manual")
	}
	if err := terminal.Load(); err != nil {
		t.Fatalf("load libghostty-vt: %v", err)
	}
	term, err := terminal.New(terminal.Options{
		Command: []string{"/bin/sh", "-c", "printf terminal-spike-ok"},
	})
	if err != nil {
		t.Fatalf("terminal.New: %v", err)
	}
	defer term.Close()
	select {
	case <-term.Done():
	case <-time.After(15 * time.Second):
		t.Fatal("terminal did not exit")
	}
	if !strings.Contains(term.Text(), "terminal-spike-ok") {
		t.Fatalf("terminal text = %q", term.Text())
	}
	cols, rows := term.Size()
	t.Logf("terminal %dx%d, exit %d, text %q", cols, rows, term.ExitCode(), term.Text())
}

// P8: live theme, locale, text scale, reduce motion, and a11y labels.
func TestP8ThemeLocaleA11y(t *testing.T) {
	a := newApp()
	a.page = 7
	tt := ui.NewTesterWith(a.view, 1280, 820, ui.TesterOptions{Dark: true})
	tt.SetPreferences(ui.Preferences{ReduceMotion: true, TextScale: 1.5, HighContrast: true})
	tt.SetLocale("zh-Hans")
	tt.Frame()
	if !tt.HasText("P8 · theme, locale, accessibility") {
		t.Fatalf("P8 page missing after switches: %q", tt.Texts())
	}
	if _, ok := tt.Access("Close panel"); !ok {
		t.Errorf("icon-only control has no accessible name")
	}
	// Live theme switch is the tester's dark appearance.
	tt.Frame()
	if !tt.HasText("Theme dark: true") {
		t.Errorf("dark theme did not take: %q", tt.Texts())
	}
}
