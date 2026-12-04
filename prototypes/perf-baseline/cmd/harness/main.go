// Command harness is the throwaway measurement driver of the perf-baseline
// prototype. It builds the sim binaries, measures startup, RSS, CPU, SSE,
// PTY throughput and the MyGo client, and writes results/ as JSON + Markdown.
// It is NOT production code and nothing here ships.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"artemis.local/perfbaseline/internal/measure"
)

type Measurement struct {
	Name    string    `json:"name"`
	Unit    string    `json:"unit"`
	Samples []float64 `json:"samples"`
	Median  float64   `json:"median"`
	Min     float64   `json:"min"`
	Max     float64   `json:"max"`
	Note    string    `json:"note,omitempty"`
}

type Report struct {
	Generated    time.Time         `json:"generated"`
	Machine      map[string]string `json:"machine"`
	Binaries     map[string]int64  `json:"binaries_bytes"`
	Measurements []Measurement     `json:"measurements"`
	Notes        []string          `json:"notes"`
}

func (r *Report) add(name, unit string, samples []float64, note string) {
	m := Measurement{Name: name, Unit: unit, Samples: samples, Note: note}
	m.Median = measure.Median(samples)
	m.Min, m.Max = measure.MinMax(samples)
	r.Measurements = append(r.Measurements, m)
	fmt.Fprintf(os.Stderr, "harness: %-34s %8.2f %s\n", name, m.Median, unit)
}

func main() {
	dir, err := os.Getwd()
	if err != nil {
		fatal(err)
	}
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		fatal(err)
	}

	buildAll(dir, binDir)

	bin := func(name string) string { return filepath.Join(binDir, name) }
	r := &Report{
		Generated: time.Now(),
		Machine:   measure.MachineInfo(),
		Binaries:  binarySizes(binDir),
		Notes: []string{
			"Throwaway prototype: in-memory sessions, no SQLite, no TLS, no auth.",
			"RSS from ps, so it covers resident memory, not GPU resources or compressed memory.",
			"Server session overhead excludes SQLite page cache; add a storage allowance in budgets.",
			"Client numbers exclude Onevra wrappers and the real transcript/markdown pipeline.",
			"Single macOS/arm64 machine; treat as an indicative baseline, not a guarantee.",
		},
	}

	logStep("server startup")
	r.add("server.startup_ms", "ms", measureStartup(bin("simserver")), "process start to LISTENING")

	logStep("server idle")
	rss, cpu := measureServerIdle(bin("simserver"))
	r.add("server.idle_rss_mib", "MiB", []float64{rss}, "5 samples, median")
	r.add("server.idle_cpu_pct", "%", []float64{cpu}, "8s cputime delta; ps resolution 10ms")

	logStep("session overhead")
	withEvents, empty := measureSessions(bin("simserver"))
	r.add("server.session_bytes", "B", []float64{withEvents}, "per session, 100 events x 200 B")
	r.add("server.empty_session_bytes", "B", []float64{empty}, "per session, no events")

	logStep("SSE per-connection cost")
	srvPerConn, clientPerConn := measureSSE(bin("simserver"), bin("loadgen"))
	r.add("server.sse_conn_bytes", "B", []float64{srvPerConn}, "500 idle SSE connections")
	r.add("loadgen.sse_conn_bytes", "B", []float64{clientPerConn}, "headless client, 500 idle SSE connections")

	logStep("streaming CPU (1 connection)")
	cpu1, us1 := measureStreamingCPU(bin("simserver"), bin("loadgen"), 1, 50)
	r.add("server.stream_cpu_pct_1conn", "%", []float64{cpu1}, "50 events/s, 48 B events")
	r.add("server.stream_us_per_event_1conn", "us", []float64{us1}, "50 events/s")

	logStep("streaming CPU (20 connections)")
	cpu20, us20 := measureStreamingCPU(bin("simserver"), bin("loadgen"), 20, 50)
	r.add("server.stream_cpu_pct_20conn", "%", []float64{cpu20}, "1000 events/s aggregate")
	r.add("server.stream_us_per_event_20conn", "us", []float64{us20}, "1000 events/s aggregate")

	logStep("client startup")
	r.add("client.startup_ms", "ms", measureClientStartup(bin("simclient")), "exec to first native frame")

	logStep("client blank")
	crss, ccpu, err := runClient(bin("simclient"), clientOpts{mode: "blank", seconds: 40})
	if err != nil {
		fatal(err)
	}
	r.add("client.blank_rss_mib", "MiB", []float64{crss}, "window only, no network")
	r.add("client.blank_cpu_pct", "%", []float64{ccpu}, "idle window, 8s")

	logStep("client idle SSE")
	srv, err := startServer(bin("simserver"))
	if err != nil {
		fatal(err)
	}
	crss, ccpu, err = runClient(bin("simclient"), clientOpts{mode: "idle", server: srv.base, seconds: 40})
	stop(srv.cmd)
	if err != nil {
		fatal(err)
	}
	r.add("client.idle_rss_mib", "MiB", []float64{crss}, "window + global SSE heartbeat")
	r.add("client.idle_cpu_pct", "%", []float64{ccpu}, "idle window, 8s")

	logStep("client streaming")
	srv, err = startServer(bin("simserver"))
	if err != nil {
		fatal(err)
	}
	crss, ccpu, err = runClient(bin("simclient"), clientOpts{mode: "stream", server: srv.base, seconds: 40})
	stop(srv.cmd)
	if err != nil {
		fatal(err)
	}
	r.add("client.stream_rss_mib", "MiB", []float64{crss}, "50 tokens/s markdown stream")
	r.add("client.stream_cpu_pct", "%", []float64{ccpu}, "50 tokens/s markdown stream, 8s")

	logStep("client streaming variants")
	variants := []struct {
		name   string
		env    map[string]string
		settle time.Duration
	}{
		{"client.stream_plain", map[string]string{"PERF_RENDER": "plain"}, 2 * time.Second},
		{"client.stream_atonce", map[string]string{"PERF_REVEAL": "atonce"}, 2 * time.Second},
		{"client.stream_coalesced", map[string]string{"PERF_COALESCE_MS": "16"}, 2 * time.Second},
		{"client.stream_done", map[string]string{"PERF_STREAM_COUNT": "100", "PERF_COALESCE_MS": "16"}, 3 * time.Second},
	}
	for _, v := range variants {
		srv, err = startServer(bin("simserver"))
		if err != nil {
			fatal(err)
		}
		vrss, vcpu, err := runClient(bin("simclient"), clientOpts{
			mode:    "stream",
			server:  srv.base,
			seconds: 40,
			extra:   v.env,
			settle:  v.settle,
		})
		stop(srv.cmd)
		if err != nil {
			fatal(err)
		}
		r.add(v.name+"_rss_mib", "MiB", []float64{vrss}, "50 tokens/s stream")
		r.add(v.name+"_cpu_pct", "%", []float64{vcpu}, "8s sample after settle")
	}

	logStep("client 1000-turn transcript")
	crss, ccpu, err = runClient(bin("simclient"), clientOpts{mode: "blank", prefill: 1000, seconds: 40})
	if err != nil {
		fatal(err)
	}
	r.add("client.transcript1000_rss_mib", "MiB", []float64{crss}, "1000 done turns x 1 KiB markdown")
	r.add("client.transcript1000_cpu_pct", "%", []float64{ccpu}, "settled, 8s")

	logStep("PTY throughput")
	mbps, spawn := measurePTY(bin("ptytest"))
	r.add("pty.read_mbps", "MB/s", mbps, "8 MiB drained from a PTY, 3 reps")
	r.add("pty.spawn_ms", "ms", spawn, "PTY + child process spawn")

	if err := writeReport(dir, r); err != nil {
		fatal(err)
	}
}

func logStep(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "harness: "+format+"\n", args...)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "harness:", err)
	os.Exit(1)
}

func buildAll(dir, binDir string) {
	pkgs := []struct {
		name string
		pkg  string
	}{
		{"simserver", "./cmd/simserver"},
		{"loadgen", "./cmd/loadgen"},
		{"simclient", "./cmd/simclient"},
		{"ptytest", "./cmd/ptytest"},
	}
	for _, p := range pkgs {
		logStep("build %s", p.name)
		if err := build(dir, p.pkg, filepath.Join(binDir, p.name), true); err != nil {
			fatal(err)
		}
	}
	// Unstripped builds only for the size comparison, then removed.
	for _, p := range pkgs[:1] {
		_ = build(dir, p.pkg, filepath.Join(binDir, "unstripped-"+p.name), false)
	}
	_ = build(dir, "./cmd/simclient", filepath.Join(binDir, "unstripped-simclient"), false)
}

func build(dir, pkg, out string, stripped bool) error {
	args := []string{"build", "-trimpath", "-o", out}
	if stripped {
		args = append(args, "-ldflags=-s -w")
	}
	args = append(args, pkg)
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func binarySizes(binDir string) map[string]int64 {
	sizes := make(map[string]int64)
	entries, err := os.ReadDir(binDir)
	if err != nil {
		return sizes
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if info, err := e.Info(); err == nil {
			sizes[e.Name()] = info.Size()
		}
	}
	return sizes
}

type serverProc struct {
	cmd  *exec.Cmd
	base string
}

func startServer(bin string) (*serverProc, error) {
	cmd := exec.Command(bin, "-addr", "127.0.0.1:0")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	lines := make(chan string, 4)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	select {
	case line, ok := <-lines:
		if ok && strings.HasPrefix(line, "LISTENING ") {
			return &serverProc{
				cmd:  cmd,
				base: strings.TrimSpace(strings.TrimPrefix(line, "LISTENING ")),
			}, nil
		}
	case <-time.After(10 * time.Second):
	}
	stop(cmd)
	return nil, fmt.Errorf("simserver did not report LISTENING (stderr: %s)", stderr.String())
}

func waitHealth(base string) error {
	for i := 0; i < 100; i++ {
		resp, err := http.Get(base + "/healthz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("healthz never became ready at %s", base)
}

func stop(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill()
		<-done
	}
}

func measureStartup(bin string) []float64 {
	var out []float64
	for i := 0; i < 5; i++ {
		start := time.Now()
		sp, err := startServer(bin)
		if err != nil {
			fatal(err)
		}
		elapsed := time.Since(start)
		if err := waitHealth(sp.base); err != nil {
			fatal(err)
		}
		stop(sp.cmd)
		out = append(out, float64(elapsed.Microseconds())/1000)
	}
	return out
}

func measureServerIdle(bin string) (rssMB, cpuPct float64) {
	sp, err := startServer(bin)
	if err != nil {
		fatal(err)
	}
	defer stop(sp.cmd)
	if err := waitHealth(sp.base); err != nil {
		fatal(err)
	}
	time.Sleep(2 * time.Second)
	pid := sp.cmd.Process.Pid
	rssMB, err = measure.SampleRSSMB(pid, 5, 500*time.Millisecond)
	if err != nil {
		fatal(err)
	}
	cpuPct, err = measure.CPUPercent(pid, 8*time.Second)
	if err != nil {
		fatal(err)
	}
	return rssMB, cpuPct
}

func measureSessions(bin string) (withEvents, empty float64) {
	run := func(n, events, size int) float64 {
		sp, err := startServer(bin)
		if err != nil {
			fatal(err)
		}
		defer stop(sp.cmd)
		if err := waitHealth(sp.base); err != nil {
			fatal(err)
		}
		time.Sleep(1 * time.Second)
		pid := sp.cmd.Process.Pid
		before, err := measure.RSS(pid)
		if err != nil {
			fatal(err)
		}
		u := fmt.Sprintf("%s/admin/sessions?n=%d&events=%d&size=%d", sp.base, n, events, size)
		resp, err := http.Post(u, "application/json", nil)
		if err != nil {
			fatal(err)
		}
		_ = resp.Body.Close()
		time.Sleep(2 * time.Second)
		after, err := measure.RSS(pid)
		if err != nil {
			fatal(err)
		}
		return float64(after-before) / float64(n)
	}
	return run(2000, 100, 200), run(5000, 0, 0)
}

func startLoadgen(bin, base string, conns int, mode string, rate float64, size int) (*exec.Cmd, error) {
	cmd := exec.Command(bin,
		"-base", base,
		"-conns", strconv.Itoa(conns),
		"-mode", mode,
		"-rate", strconv.FormatFloat(rate, 'g', -1, 64),
		"-size", strconv.Itoa(size),
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	lines := make(chan string, 4)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	select {
	case line, ok := <-lines:
		if ok && strings.HasPrefix(line, "READY ") {
			return cmd, nil
		}
	case <-time.After(15 * time.Second):
	}
	stop(cmd)
	return nil, fmt.Errorf("loadgen did not become ready")
}

func measureSSE(serverBin, loadgenBin string) (serverPerConn, clientPerConn float64) {
	const big = 500
	var serverRSS, lgRSS [2]float64
	for i, k := range []int{1, big} {
		sp, err := startServer(serverBin)
		if err != nil {
			fatal(err)
		}
		if err := waitHealth(sp.base); err != nil {
			fatal(err)
		}
		time.Sleep(1 * time.Second)
		pid := sp.cmd.Process.Pid
		serverBefore, err := measure.RSS(pid)
		if err != nil {
			fatal(err)
		}
		lg, err := startLoadgen(loadgenBin, sp.base, k, "idle", 50, 48)
		if err != nil {
			stop(sp.cmd)
			fatal(err)
		}
		time.Sleep(3 * time.Second)
		serverAfter, err := measure.RSS(pid)
		if err != nil {
			stop(lg)
			stop(sp.cmd)
			fatal(err)
		}
		lgBytes, err := measure.RSS(lg.Process.Pid)
		if err != nil {
			stop(lg)
			stop(sp.cmd)
			fatal(err)
		}
		lgRSS[i] = float64(lgBytes)
		serverRSS[i] = float64(serverAfter-serverBefore) / float64(k)
		stop(lg)
		stop(sp.cmd)
	}
	clientPerConn = (lgRSS[1] - lgRSS[0]) / float64(big-1)
	return serverRSS[1], clientPerConn
}

func measureStreamingCPU(serverBin, loadgenBin string, conns int, rate float64) (cpuPct, usPerEvent float64) {
	sp, err := startServer(serverBin)
	if err != nil {
		fatal(err)
	}
	defer stop(sp.cmd)
	if err := waitHealth(sp.base); err != nil {
		fatal(err)
	}
	lg, err := startLoadgen(loadgenBin, sp.base, conns, "stream", rate, 48)
	if err != nil {
		fatal(err)
	}
	defer stop(lg)
	time.Sleep(2 * time.Second)
	cpuPct, err = measure.CPUPercent(sp.cmd.Process.Pid, 8*time.Second)
	if err != nil {
		fatal(err)
	}
	eventsPerSec := rate * float64(conns)
	if eventsPerSec > 0 {
		usPerEvent = (cpuPct / 100) * 1e6 / eventsPerSec
	}
	return cpuPct, usPerEvent
}

type clientOpts struct {
	mode    string
	server  string
	prefill int
	seconds int
	extra   map[string]string
	settle  time.Duration
}

func runClient(bin string, o clientOpts) (rssMB, cpuPct float64, err error) {
	ready := filepath.Join(os.TempDir(), fmt.Sprintf("artemis-perf-ready-%d", time.Now().UnixNano()))
	defer os.Remove(ready)

	cmd := exec.Command(bin)
	env := []string{
		"PERF_MODE=" + o.mode,
		"PERF_READY_FILE=" + ready,
		"PERF_SECONDS=" + strconv.Itoa(o.seconds),
		"PERF_PREFILL=" + strconv.Itoa(o.prefill),
	}
	if o.server != "" {
		env = append(env, "PERF_SERVER="+o.server)
	}
	for k, v := range o.extra {
		env = append(env, k+"="+v)
	}
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout = io.Discard
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return 0, 0, err
	}
	defer stop(cmd)

	if _, err := measure.WaitForFile(ready, 30*time.Second); err != nil {
		return 0, 0, err
	}
	settle := o.settle
	if settle <= 0 {
		settle = 2 * time.Second
	}
	time.Sleep(settle)
	rssMB, err = measure.SampleRSSMB(cmd.Process.Pid, 5, 500*time.Millisecond)
	if err != nil {
		return 0, 0, err
	}
	cpuPct, err = measure.CPUPercent(cmd.Process.Pid, 8*time.Second)
	return rssMB, cpuPct, err
}

func measureClientStartup(bin string) []float64 {
	var out []float64
	for i := 0; i < 5; i++ {
		ready := filepath.Join(os.TempDir(), fmt.Sprintf("artemis-perf-start-%d", time.Now().UnixNano()))
		cmd := exec.Command(bin)
		cmd.Env = append(os.Environ(),
			"PERF_MODE=blank",
			"PERF_READY_FILE="+ready,
			"PERF_SECONDS=5",
		)
		cmd.Stdout = io.Discard
		cmd.Stderr = os.Stderr
		start := time.Now()
		if err := cmd.Start(); err != nil {
			fatal(err)
		}
		_, err := measure.WaitForFile(ready, 20*time.Second)
		elapsed := time.Since(start)
		stop(cmd)
		os.Remove(ready)
		if err != nil {
			fatal(err)
		}
		out = append(out, float64(elapsed.Microseconds())/1000)
	}
	return out
}

func measurePTY(bin string) (readMBps, spawnMs []float64) {
	out, err := exec.Command(bin, "-reps", "3", "-bytes", "8388608").Output()
	if err != nil {
		fatal(err)
	}
	var res struct {
		SpawnMs  []float64 `json:"spawnMs"`
		ReadMBps []float64 `json:"readMBps"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		fatal(fmt.Errorf("ptytest output %q: %w", out, err))
	}
	return res.ReadMBps, res.SpawnMs
}

func writeReport(dir string, r *Report) error {
	results := filepath.Join(dir, "results")
	if err := os.MkdirAll(results, 0o755); err != nil {
		return err
	}
	body, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	stamp := time.Now().Format("20060102-150405")
	for _, name := range []string{"run-" + stamp + ".json", "latest.json"} {
		if err := os.WriteFile(filepath.Join(results, name), body, 0o644); err != nil {
			return err
		}
	}
	md := renderMarkdown(r)
	if err := os.WriteFile(filepath.Join(results, "latest.md"), []byte(md), 0o644); err != nil {
		return err
	}
	fmt.Println(md)
	return nil
}

func renderMarkdown(r *Report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# perf-baseline run\n\nGenerated: %s\n\n", r.Generated.Format(time.RFC3339))
	fmt.Fprintf(&b, "Machine: %s %s, %s, %s CPUs, %s\n\n",
		r.Machine["goos"], r.Machine["goarch"], r.Machine["cpu"],
		r.Machine["cpus"], r.Machine["uname"])
	fmt.Fprintf(&b, "Go: %s · OS: %s · memory: %s bytes\n\n",
		r.Machine["goversion"], r.Machine["os_version"], r.Machine["mem_bytes"])

	fmt.Fprintf(&b, "## Binaries\n\n| binary | bytes | MiB |\n|---|---:|---:|\n")
	names := make([]string, 0, len(r.Binaries))
	for name := range r.Binaries {
		names = append(names, name)
	}
	sortStrings(names)
	for _, name := range names {
		size := r.Binaries[name]
		fmt.Fprintf(&b, "| %s | %d | %.1f |\n", name, size, float64(size)/(1<<20))
	}

	fmt.Fprintf(&b, "\n## Measurements\n\n| measurement | median | min | max | unit | note |\n|---|---:|---:|---:|---|---|\n")
	for _, m := range r.Measurements {
		fmt.Fprintf(&b, "| %s | %.2f | %.2f | %.2f | %s | %s |\n",
			m.Name, m.Median, m.Min, m.Max, m.Unit, m.Note)
	}

	if len(r.Notes) > 0 {
		fmt.Fprintf(&b, "\n## Notes\n\n")
		for _, n := range r.Notes {
			fmt.Fprintf(&b, "- %s\n", n)
		}
	}
	return b.String()
}

func sortStrings(xs []string) {
	for i := 1; i < len(xs); i++ {
		for j := i; j > 0 && xs[j] < xs[j-1]; j-- {
			xs[j], xs[j-1] = xs[j-1], xs[j]
		}
	}
}
