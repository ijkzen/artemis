package agent_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// BenchmarkRuntimeToolScheduling is the final §4.2 matrix suite (P2-2, ADR-0037):
// readonly/mutation/shell combinations at batches 1/4/16/64 measuring max
// concurrency, tool start wait (batch wake -> Prepare), parallel-group overlap
// vs cross-safety-class interval overlap, model-facing verification stale-read
// rate (real built-in write+read), and throughput. Only public
// Options.ToolMaxConcurrency is used (off = -1 legacy immediate fan-out;
// on = 0 -> default 10 with safety barriers).

type tsIntervalRec struct {
	par        bool // true = parallel-safe class; false = barrier class
	start, end int64
}

type tsBenchTracker struct {
	mu        sync.Mutex
	intervals []tsIntervalRec
	waitsMs   []float64
	emitNano  atomic.Int64
	active    atomic.Int32
	maxPeak   atomic.Int32
}

func (t *tsBenchTracker) resetPerOp(emitUnixNano int64) {
	t.mu.Lock()
	t.intervals = t.intervals[:0]
	t.waitsMs = t.waitsMs[:0]
	t.mu.Unlock()
	t.active.Store(0)
	t.maxPeak.Store(0)
	t.emitNano.Store(emitUnixNano)
}

func (t *tsBenchTracker) recordPrepare() {
	emit := t.emitNano.Load()
	if emit <= 0 {
		return
	}
	waitMs := float64(time.Now().UnixNano()-emit) / 1e6
	if waitMs < 0 {
		waitMs = 0
	}
	t.mu.Lock()
	t.waitsMs = append(t.waitsMs, waitMs)
	t.mu.Unlock()
}

// begin marks Run start (after simulated work caller records end via returned func).
func (t *tsBenchTracker) begin(par bool) func() {
	cur := t.active.Add(1)
	for {
		old := t.maxPeak.Load()
		if cur <= old || t.maxPeak.CompareAndSwap(old, cur) {
			break
		}
	}
	start := time.Now().UnixNano()
	return func() {
		end := time.Now().UnixNano()
		t.active.Add(-1)
		t.mu.Lock()
		t.intervals = append(t.intervals, tsIntervalRec{par: par, start: start, end: end})
		t.mu.Unlock()
	}
}

// computeOverlapTotals returns (parallel-safe pair overlaps, cross-class pair overlaps).
func (t *tsBenchTracker) computeOverlapTotals() (int64, int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var parPairs, crossPairs int64
	for i := 0; i < len(t.intervals); i++ {
		for j := i + 1; j < len(t.intervals); j++ {
			a, b := t.intervals[i], t.intervals[j]
			if a.start < b.end && b.start < a.end {
				if a.par == b.par {
					parPairs++
				} else {
					crossPairs++
				}
			}
		}
	}
	return parPairs, crossPairs
}

type tsBenchTool struct {
	name    string
	safety  tool.SafetyInfo
	workDur time.Duration
	mode    string // "read" or "write"
	tracker *tsBenchTracker
}

func (b *tsBenchTool) Name() string                 { return b.name }
func (b *tsBenchTool) Description() string          { return "ts bench " + b.name }
func (b *tsBenchTool) InputSchema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (b *tsBenchTool) ToolSafety() tool.SafetyInfo  { return b.safety }

func (b *tsBenchTool) Prepare(input json.RawMessage, _ *tool.Env) (*tool.Plan, error) {
	b.tracker.recordPrepare()
	var in struct {
		F string `json:"f"`
		V string `json:"v"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, err
	}
	mode := b.mode
	par := b.safety.ParallelSafe()
	work := b.workDur
	tr := b.tracker
	return &tool.Plan{
		Run: func(ctx context.Context) (*tool.Result, error) {
			done := tr.begin(par)
			defer done()
			if work > 0 {
				timer := time.NewTimer(work)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return nil, ctx.Err()
				}
			}
			if mode == "write" {
				if err := os.WriteFile(in.F, []byte(in.V), 0o600); err != nil {
					return nil, err
				}
				return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: "wrote:" + in.V}}}, nil
			}
			raw, err := os.ReadFile(in.F)
			if err != nil {
				return nil, err
			}
			return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: string(raw)}}}, nil
		},
	}, nil
}

type tsBenchCellCfg struct {
	name   string
	kind   string // "readonly" | "read-mut" | "read-shell" | "stale-write-read"
	batch  int
	capOpt int // -1 off; 0 default on (10)
}

func toolSchedulingCells() []tsBenchCellCfg {
	var out []tsBenchCellCfg
	for _, b := range []int{1, 4, 16, 64} {
		out = append(out,
			tsBenchCellCfg{name: fmt.Sprintf("readonly/b%d/off", b), kind: "readonly", batch: b, capOpt: -1},
			tsBenchCellCfg{name: fmt.Sprintf("readonly/b%d/on", b), kind: "readonly", batch: b, capOpt: 0},
		)
	}
	// Cap sweep on pure read-only b64 to validate default cap choice from data:
	for _, capVal := range []int{4, 8, 16} {
		out = append(out, tsBenchCellCfg{
			name: fmt.Sprintf("readonly/b64/cap%d", capVal), kind: "readonly", batch: 64, capOpt: capVal,
		})
	}
	for _, kind := range []string{"read-mut", "read-shell"} {
		for _, b := range []int{4, 16} {
			out = append(out,
				tsBenchCellCfg{name: fmt.Sprintf("mix/%s/b%d/off", kind, b), kind: kind, batch: b, capOpt: -1},
				tsBenchCellCfg{name: fmt.Sprintf("mix/%s/b%d/on", kind, b), kind: kind, batch: b, capOpt: 0},
			)
		}
	}
	for _, b := range []int{4, 16} {
		out = append(out,
			tsBenchCellCfg{name: fmt.Sprintf("stale/write-read/b%d/off", b), kind: "stale-write-read", batch: b, capOpt: -1},
			tsBenchCellCfg{name: fmt.Sprintf("stale/write-read/b%d/on", b), kind: "stale-write-read", batch: b, capOpt: 0},
		)
	}
	return out
}

func runToolSchedulingBenchmarkCell(b *testing.B, c tsBenchCellCfg) {
	ctx := context.Background()
	store, err := state.Open(ctx, b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = store.Close() })
	ws, err := store.RegisterWorkspace(ctx, b.TempDir())
	if err != nil {
		b.Fatal(err)
	}

	tracker := &tsBenchTracker{}
	parSafety := tool.SafetyInfo{ConcurrentSafe: true, ConcurrentSafeSet: true, SideEffectScope: tool.ScopeNone}
	barSafety := tool.SafetyInfo{ConcurrentSafe: false, ConcurrentSafeSet: true, SideEffectScope: tool.ScopeWorkspace}
	shSafety := tool.SafetyInfo{ConcurrentSafe: false, ConcurrentSafeSet: true, SideEffectScope: tool.ScopeSystem}

	toolsList := []tool.Tool{}
	calls := make([]provider.ToolCall, 0, c.batch)

	switch c.kind {
	case "readonly":
		for i := 0; i < c.batch; i++ {
			path := fmt.Sprintf("%s/ro_%d.txt", ws.Root, i)
			if err := os.WriteFile(path, []byte(fmt.Sprintf("ro-content-%d", i)), 0o600); err != nil {
				b.Fatal(err)
			}
			toolsList = append(toolsList, &tsBenchTool{
				name: "sim_read", safety: parSafety, workDur: 2 * time.Millisecond, mode: "read", tracker: tracker,
			})
			calls = append(calls, provider.ToolCall{
				ID: fmt.Sprintf("p%d", i), Name: "sim_read",
				Input: fmt.Sprintf(`{"f":%q}`, path),
			})
		}
	case "read-mut", "read-shell":
		// First half parallel reads (one read cluster G0), second half barriers
		// (mutations or shell-like system tools) each a singleton barrier group.
		readHalf := c.batch / 2
		for i := 0; i < readHalf; i++ {
			path := fmt.Sprintf("%s/shared_%d.txt", ws.Root, i)
			if err := os.WriteFile(path, []byte("base"), 0o600); err != nil {
				b.Fatal(err)
			}
			toolsList = append(toolsList, &tsBenchTool{
				name: "sim_read", safety: parSafety, workDur: 2 * time.Millisecond, mode: "read", tracker: tracker,
			})
			calls = append(calls, provider.ToolCall{
				ID: fmt.Sprintf("pr%d", i), Name: "sim_read", Input: fmt.Sprintf(`{"f":%q}`, path),
			})
		}
		for i := 0; i < c.batch-readHalf; i++ {
			path := fmt.Sprintf("%s/shared_%d.txt", ws.Root, i%readHalf)
			if c.kind == "read-mut" {
				toolsList = append(toolsList, &tsBenchTool{
					name: "sim_mut", safety: barSafety, workDur: 2 * time.Millisecond, mode: "write", tracker: tracker,
				})
				calls = append(calls, provider.ToolCall{
					ID: fmt.Sprintf("pm%d", i), Name: "sim_mut",
					Input: fmt.Sprintf(`{"f":%q,"v":"mut-%d"}`, path, i),
				})
			} else {
				toolsList = append(toolsList, &tsBenchTool{
					name: "sim_shell", safety: shSafety, workDur: 2 * time.Millisecond, mode: "write", tracker: tracker,
				})
				calls = append(calls, provider.ToolCall{
					ID: fmt.Sprintf("ps%d", i), Name: "sim_shell",
					Input: fmt.Sprintf(`{"f":%q,"v":"sh-%d"}`, path, i),
				})
			}
		}
	case "stale-write-read":
		// Real built-in write and read on the same file in provider pairs.
		toolsList = tool.Builtins()
		for k := 0; k < c.batch/2; k++ {
			calls = append(calls,
				provider.ToolCall{ID: fmt.Sprintf("w%d", k), Name: "write", Input: fmt.Sprintf(`{"path":"sf_%d.txt","content":"NEW-%d"}`, k, k)},
				provider.ToolCall{ID: fmt.Sprintf("r%d", k), Name: "read", Input: fmt.Sprintf(`{"path":"sf_%d.txt"}`, k)},
			)
		}
	}

	toolRT := tool.NewRuntime(tool.Options{Gate: allowAll{}, Tools: toolsList})

	var modelMu sync.Mutex
	perSessCalls := make(map[string]int)
	prov := &providerFuncBench{fn: func(ctx context.Context, req provider.Request) (provider.Stream, error) {
		scope, _ := provider.HTTPHookScopeFromContext(ctx)
		modelMu.Lock()
		n := perSessCalls[scope.SessionID]
		perSessCalls[scope.SessionID] = n + 1
		modelMu.Unlock()
		if n == 0 {
			// Emit prebuilt ToolCalls slice (read-only, never mutated by runtime).
			return &benchFixedStream{events: []provider.Event{
				&provider.ToolCalls{Calls: calls},
				&provider.Finish{Reason: "tool_calls"},
			}}, nil
		}
		return &benchFixedStream{events: []provider.Event{
			&provider.TextDelta{Text: "batch-done"},
			&provider.Finish{Reason: "stop"},
		}}, nil
	}}

	rt := agent.New(store, agent.Options{
		Provider:           prov,
		Tools:              toolRT,
		ToolMaxConcurrency: c.capOpt,
		MaxRetries:         -1,
		Logger:             slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	rt.Start(ctx)
	b.Cleanup(func() {
		sctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = rt.Shutdown(sctx)
	})

	sub := store.SubscribeAll()
	defer sub.Close()
	termCh := make(chan state.Event, 4096)
	go func() {
		for {
			ev, ok := sub.Recv(ctx)
			if !ok {
				return
			}
			if ev.Type == protocol.EventExecutionSucceeded || ev.Type == protocol.EventExecutionFailed || ev.Type == protocol.EventExecutionInterrupted {
				termCh <- ev
			}
		}
	}()

	b.StopTimer()
	b.ResetTimer()

	var allWaits []float64
	var parOverlapTotal, crossOverlapTotal int64
	maxPeakOverall := int32(0)
	staleTotal, verifyTotal := 0, 0

	for i := 0; i < b.N; i++ {
		b.StopTimer()
		sess, err := store.CreateSession(ctx, ws.ID, "")
		if err != nil {
			b.Fatal(err)
		}
		if c.kind == "stale-write-read" {
			for k := 0; k < c.batch/2; k++ {
				if err := os.WriteFile(fmt.Sprintf("%s/sf_%d.txt", ws.Root, k), []byte(fmt.Sprintf("OLD-%d", k)), 0o600); err != nil {
					b.Fatal(err)
				}
			}
		}
		emitNs := time.Now().UnixNano()
		tracker.resetPerOp(emitNs)

		b.StartTimer()
		if _, _, err := store.AdmitPrompt(ctx, sess.ID, state.Prompt{Text: "run batch", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
			b.Fatalf("AdmitPrompt: %v", err)
		}
		rt.Wake(ctx, sess.ID, ws.ID)
		var termEv state.Event
		select {
		case termEv = <-termCh:
		case <-sub.Dropped():
			b.Fatal("subscription dropped in tool scheduling benchmark")
		case <-time.After(30 * time.Second):
			b.Fatalf("op %d timed out waiting for execution terminal (batch=%d kind=%s)", i, c.batch, c.kind)
		}
		b.StopTimer()

		if termEv.Type != protocol.EventExecutionSucceeded {
			b.Fatalf("op %d execution ended with %s (want execution.succeeded; cap/stale check failed?)", i, termEv.Type)
		}
		if termEv.SessionID != sess.ID {
			b.Fatalf("terminal session mismatch got %s want %s", termEv.SessionID, sess.ID)
		}
		parO, crossO := tracker.computeOverlapTotals()
		parOverlapTotal += parO
		crossOverlapTotal += crossO
		if pk := tracker.maxPeak.Load(); pk > maxPeakOverall {
			maxPeakOverall = pk
		}
		tracker.mu.Lock()
		allWaits = append(allWaits, tracker.waitsMs...)
		tracker.mu.Unlock()

		if c.kind == "stale-write-read" {
			// Read last request of this session from durable provider-visible log:
			// use store.ToolExchanges or decode tool.success via events.
			evs, err := store.ReadEvents(ctx, sess.ID, 0, 1<<62, 10000)
			if err != nil {
				b.Fatal(err)
			}
			// Map providerCallID -> text of tool.success for read calls ("r<k>").
			internalByProvider := make(map[string]string)
			textByInternal := make(map[string]string)
			for _, ev := range evs {
				switch ev.Type {
				case protocol.EventToolCalled:
					d, err := protocol.DecodeEventData(ev.Type, ev.Version, ev.Data)
					if err == nil {
						cd := d.(*protocol.ToolCalledData)
						internalByProvider[cd.ProviderCallID] = cd.ToolCallID
					}
				case protocol.EventToolSuccess:
					d, err := protocol.DecodeEventData(ev.Type, ev.Version, ev.Data)
					if err == nil {
						sd := d.(*protocol.ToolSuccessData)
						var sb []byte
						for _, p := range sd.Content {
							sb = append(sb, p.Text...)
						}
						textByInternal[sd.ToolCallID] = string(sb)
					}
				}
			}
			for k := 0; k < c.batch/2; k++ {
				iid, ok := internalByProvider[fmt.Sprintf("r%d", k)]
				if !ok {
					b.Fatalf("missing tool.called for r%d in op %d", k, i)
				}
				body, ok := textByInternal[iid]
				if !ok {
					b.Fatalf("missing tool.success for r%d in op %d (all %d tools must produce results)", k, i, c.batch)
				}
				verifyTotal++
				// Stale if result still contains OLD-k (pre-write content) rather than NEW-k.
				containsNew := false
				containsOld := false
				if len(body) > 0 {
					containsNew = strings.Contains(body, fmt.Sprintf("NEW-%d", k))
					containsOld = strings.Contains(body, fmt.Sprintf("OLD-%d", k))
				}
				if containsOld || !containsNew {
					staleTotal++
				}
			}
		}
	}
	b.StopTimer()

	// Contract invariants (outside timer).
	if c.kind != "stale-write-read" && maxPeakOverall < 1 {
		b.Fatalf("no tool executions recorded (maxPeakOverall=0) — fixture non-vacuous failure")
	}
	if c.kind == "stale-write-read" {
		wantVer := (c.batch / 2) * b.N
		if verifyTotal != wantVer {
			b.Fatalf("verified reads = %d, want exact %d (all read calls must execute and return tool.success)", verifyTotal, wantVer)
		}
	}
	nf := float64(b.N)
	if c.capOpt >= 0 {
		capVal := c.capOpt
		if capVal == 0 {
			capVal = agent.DefaultToolMaxConcurrency
		}
		if int(maxPeakOverall) > capVal {
			b.Fatalf("maxConcurrency cap breached: peak=%d > cap=%d", maxPeakOverall, capVal)
		}
		switch c.kind {
		case "readonly":
			// batch=1 degenerate case has 0 parallel pairs by definition; assert
			// maxConcurrency exact 1 instead. Larger batches must overlap.
			if c.batch == 1 {
				if maxPeakOverall != 1 {
					b.Fatalf("readonly b1 maxPeak = %d, want exact 1", maxPeakOverall)
				}
			} else if parOverlapTotal < 1 {
				b.Fatalf("readonly parallel overlap missing for b>=2: parOverlaps/op=%v", float64(parOverlapTotal)/nf)
			}
		case "read-mut", "read-shell":
			if crossOverlapTotal != 0 {
				b.Fatalf("cross-class interval overlaps = %d, want 0 on scheduled safety barriers", crossOverlapTotal)
			}
			if parOverlapTotal < 1 {
				b.Fatalf("parallel read cluster did not overlap in %s (parallel benefit lost)", c.kind)
			}
		case "stale-write-read":
			if staleTotal != 0 {
				b.Fatalf("stale verification reads on `on` = %d/%d, want 0 (barrier order failed)", staleTotal, verifyTotal)
			}
		}
	}

	sort.Float64s(allWaits)
	pct := func(p float64) float64 {
		if len(allWaits) == 0 {
			return -1
		}
		idx := int(float64(len(allWaits)-1)*p + 0.5)
		if idx >= len(allWaits) {
			idx = len(allWaits) - 1
		}
		return allWaits[idx]
	}

	elapsedS := b.Elapsed().Seconds()
	if elapsedS <= 0 {
		elapsedS = 1e-9
	}
	staleRate := -1.0
	if verifyTotal > 0 {
		staleRate = float64(staleTotal) / float64(verifyTotal)
	}

	b.ReportMetric(nf/elapsedS, "batches/s")
	b.ReportMetric(elapsedS*1000/nf, "ms/batch")
	maxConcMetric := float64(maxPeakOverall)
	if c.kind == "stale-write-read" {
		maxConcMetric = -1 // real uninstrumented built-ins; non-vacuity proven by verifyTotal
	}
	b.ReportMetric(maxConcMetric, "max_concurrency")
	b.ReportMetric(pct(0.50), "tool_wait_p50_ms")
	b.ReportMetric(pct(0.95), "tool_wait_p95_ms")
	b.ReportMetric(pct(0.99), "tool_wait_p99_ms")
	b.ReportMetric(float64(parOverlapTotal)/nf, "parallel_overlap_pairs")
	b.ReportMetric(float64(crossOverlapTotal)/nf, "cross_class_overlaps")
	b.ReportMetric(staleRate, "stale_verify_rate")
}

type providerFuncBench struct {
	fn func(context.Context, provider.Request) (provider.Stream, error)
}

func (p *providerFuncBench) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	return p.fn(ctx, req)
}

type benchFixedStream struct {
	events []provider.Event
	idx    int
}

func (s *benchFixedStream) Next(context.Context) (provider.Event, error) {
	if s.idx >= len(s.events) {
		return nil, io.EOF
	}
	e := s.events[s.idx]
	s.idx++
	return e, nil
}

func (s *benchFixedStream) Close() error { return nil }

func BenchmarkRuntimeToolScheduling(b *testing.B) {
	for _, c := range toolSchedulingCells() {
		c := c
		b.Run(c.name, func(b *testing.B) {
			runToolSchedulingBenchmarkCell(b, c)
		})
	}
}
