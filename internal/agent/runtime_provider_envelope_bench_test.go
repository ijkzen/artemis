package agent

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/jobs"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// BenchmarkRuntimeProviderEnvelope measures P1-4 resource governance on a real
// Runtime + SQLite state store + broker subscription (never polling SQLite in
// the timer), a prebuilt fake provider retaining no requests, and explicit
// off / ablation / cap cells. Unexported ablation knobs (providerDisableAIMD,
// providerDisableCooldown) exist only in package-agent tests/benchmarks and are
// never set by production. Process CPU/RSS external runs use this prebuilt
// binary under /usr/bin/time -l with -test.benchtime=Nx.

type envBenchGate struct{}

func (envBenchGate) Authorize(context.Context, permission.Request) error { return nil }

type envBenchProvider struct {
	workDur    time.Duration // simulated backend generation time before Finish
	serverCap  int           // >0: backend returns 429 when concurrent active streams exceed this
	retryAfter time.Duration
	toolBatch  int // >0: first model call per session emits this many shell `sleep` calls

	backendActive atomic.Int64
	backendPeak   atomic.Int64
	calls         atomic.Int64
	rejected429   atomic.Int64
	usageEvents   atomic.Int64

	mu      sync.Mutex
	perSess map[string]int
}

func (p *envBenchProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	scope, _ := provider.HTTPHookScopeFromContext(ctx)
	p.calls.Add(1)

	cur := p.backendActive.Add(1)
	p.updateBackendPeak(cur)
	if p.serverCap > 0 && cur > int64(p.serverCap) {
		p.backendActive.Add(-1)
		p.rejected429.Add(1)
		return nil, &provider.Error{
			Code: provider.CodeRateLimited, Message: "benchmark backend overload 429",
			Retryable: true, StatusCode: 429, RetryAfter: p.retryAfter,
		}
	}

	steps := make([]provider.Event, 0, 24)
	waitDurs := make([]time.Duration, 0, 24)
	var tools []provider.ToolCall
	toolCallTurn := false

	if p.toolBatch > 0 {
		p.mu.Lock()
		if p.perSess == nil {
			p.perSess = make(map[string]int)
		}
		p.perSess[scope.SessionID]++
		callNum := p.perSess[scope.SessionID]
		p.mu.Unlock()
		if callNum%2 == 1 {
			toolCallTurn = true
			// Fixed prebuilt-style JSON (no per-call fmt allocation for command).
			for i := 0; i < p.toolBatch; i++ {
				tools = append(tools, provider.ToolCall{ID: fmt.Sprintf("b_%d_%d", callNum, i), Name: "shell", Input: `{"command":"sleep 0.03"}`})
			}
		}
	}

	if toolCallTurn {
		steps = append(steps, &provider.ToolCalls{Calls: tools}, &provider.Finish{Reason: "tool_calls"})
		waitDurs = append(waitDurs, 0, 0)
	} else {
		steps = append(steps, &provider.TextDelta{Text: "ok"})
		waitDurs = append(waitDurs, 0)
		if p.workDur > 0 {
			waitDurs[len(waitDurs)-1] = p.workDur
		}
		steps = append(steps, &provider.Usage{InputTokens: 16, OutputTokens: 8}, &provider.Finish{Reason: "stop"})
		waitDurs = append(waitDurs, 0, 0)
	}
	return &envBenchStream{p: p, steps: steps, waits: waitDurs}, nil
}

func (p *envBenchProvider) updateBackendPeak(cur int64) {
	for {
		old := p.backendPeak.Load()
		if cur <= old || p.backendPeak.CompareAndSwap(old, cur) {
			return
		}
	}
}

type envBenchStream struct {
	p       *envBenchProvider
	steps   []provider.Event
	waits   []time.Duration
	idx     int
	relOnce sync.Once
}

func (s *envBenchStream) releaseBackend() {
	s.relOnce.Do(func() {
		s.p.backendActive.Add(-1)
	})
}

func (s *envBenchStream) Next(ctx context.Context) (provider.Event, error) {
	if s.idx >= len(s.steps) {
		s.releaseBackend()
		return nil, io.EOF
	}
	idx := s.idx
	s.idx++
	if w := s.waits[idx]; w > 0 {
		t := time.NewTimer(w)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			s.releaseBackend()
			return nil, ctx.Err()
		}
	}
	ev := s.steps[idx]
	if _, ok := ev.(*provider.Usage); ok {
		s.p.usageEvents.Add(1)
	}
	if _, ok := ev.(*provider.Finish); ok {
		s.releaseBackend()
	}
	return ev, nil
}

func (s *envBenchStream) Close() error {
	s.releaseBackend()
	return nil
}

type envBenchCell struct {
	name              string
	sessions          int
	fanout            int
	executionsProv    int  // -1 = limiter off
	headless          bool // true -> strict root turns; false -> interactive observer root turns
	workDur           time.Duration
	serverCap         int
	retryAfter        time.Duration
	disableAIMD       bool
	disableCooldown   bool
	toolBatch         int // >0 -> shell process batch scenario
	modelCallsPerTurn int
}

func envelopeBenchCells() []envBenchCell {
	cells := []envBenchCell{
		// Contract cells (3): strict cap=2 at 8 sessions; interactive observer
		// unthrottled at 12 sessions; process envelope 16 foreground shells.
		{name: "contract/cap2-strict8", sessions: 8, executionsProv: 2, headless: true, workDur: 2 * time.Millisecond, modelCallsPerTurn: 1},
		{name: "contract/observer-interactive12", sessions: 12, executionsProv: 2, headless: false, workDur: 40 * time.Millisecond, modelCallsPerTurn: 1},
		{name: "contract/toolbatch-shell-barrier", sessions: 1, executionsProv: 2, headless: true, toolBatch: 16, modelCallsPerTurn: 2},
	}
	// Rate-limit overload cells (9): 32 concurrent strict sessions hammer a
	// backend with physical capacity 4 that answers 429 above 4.
	cells = append(cells,
		envBenchCell{name: "ratelimit/ra5ms/off", sessions: 32, executionsProv: -1, headless: true, workDur: 2 * time.Millisecond, serverCap: 4, retryAfter: 5 * time.Millisecond, modelCallsPerTurn: 1},
		envBenchCell{name: "ratelimit/ra5ms/cap2-full", sessions: 32, executionsProv: 2, headless: true, workDur: 2 * time.Millisecond, serverCap: 4, retryAfter: 5 * time.Millisecond, modelCallsPerTurn: 1},
		envBenchCell{name: "ratelimit/ra5ms/cap4-caponly", sessions: 32, executionsProv: 4, headless: true, workDur: 2 * time.Millisecond, serverCap: 4, retryAfter: 5 * time.Millisecond, disableAIMD: true, disableCooldown: true, modelCallsPerTurn: 1},
		envBenchCell{name: "ratelimit/ra5ms/cap4-capcool", sessions: 32, executionsProv: 4, headless: true, workDur: 2 * time.Millisecond, serverCap: 4, retryAfter: 5 * time.Millisecond, disableAIMD: true, modelCallsPerTurn: 1},
		envBenchCell{name: "ratelimit/ra5ms/cap4-full", sessions: 32, executionsProv: 4, headless: true, workDur: 2 * time.Millisecond, serverCap: 4, retryAfter: 5 * time.Millisecond, modelCallsPerTurn: 1},
		envBenchCell{name: "ratelimit/ra5ms/cap8-full", sessions: 32, executionsProv: 8, headless: true, workDur: 2 * time.Millisecond, serverCap: 4, retryAfter: 5 * time.Millisecond, modelCallsPerTurn: 1},
		envBenchCell{name: "ratelimit/ra5ms/cap16-full", sessions: 32, executionsProv: 16, headless: true, workDur: 2 * time.Millisecond, serverCap: 4, retryAfter: 5 * time.Millisecond, modelCallsPerTurn: 1},
		envBenchCell{name: "ratelimit/ra0ms/off", sessions: 32, executionsProv: -1, headless: true, workDur: 2 * time.Millisecond, serverCap: 4, retryAfter: 0, modelCallsPerTurn: 1},
		envBenchCell{name: "ratelimit/ra0ms/cap4-full", sessions: 32, executionsProv: 4, headless: true, workDur: 2 * time.Millisecond, serverCap: 4, retryAfter: 0, modelCallsPerTurn: 1},
	)
	// Scale matrix (18): 9 (sessions, fanout) combinations x {off, cap4}.
	scaleShapes := []struct{ s, f int }{
		{1, 0}, {8, 0}, {8, 4}, {8, 16},
		{32, 0}, {32, 4}, {32, 16}, {128, 0}, {128, 4},
	}
	for _, sh := range scaleShapes {
		cells = append(cells, envBenchCell{
			name: fmt.Sprintf("scale/s%d-f%d/off", sh.s, sh.f), sessions: sh.s, fanout: sh.f,
			executionsProv: -1, headless: true, workDur: 2 * time.Millisecond, modelCallsPerTurn: 1,
		})
		cells = append(cells, envBenchCell{
			name: fmt.Sprintf("scale/s%d-f%d/cap4", sh.s, sh.f), sessions: sh.s, fanout: sh.f,
			executionsProv: 4, headless: true, workDur: 2 * time.Millisecond, modelCallsPerTurn: 1,
		})
	}
	return cells
}

func runEnvelopeBenchmarkCell(b *testing.B, c envBenchCell) {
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
	roots := make([]*state.Session, 0, c.sessions)
	allSessions := make([]*state.Session, 0, c.sessions*(1+c.fanout))
	for i := 0; i < c.sessions; i++ {
		r, err := store.CreateSession(ctx, ws.ID, fmt.Sprintf("r%d", i))
		if err != nil {
			b.Fatal(err)
		}
		roots = append(roots, r)
		allSessions = append(allSessions, r)
	}
	// Pre-create real depth-1 child sessions OUTSIDE timer so each timed op
	// measures real turns without session-creation noise.
	for _, r := range roots {
		for f := 0; f < c.fanout; f++ {
			ch, err := store.CreateChildSession(ctx, r.ID, fmt.Sprintf("c-%d-%d", f, iHash(r.ID)), "")
			if err != nil {
				b.Fatal(err)
			}
			allSessions = append(allSessions, ch)
		}
	}
	sessIdx := make(map[string]int, len(allSessions))
	for i, s := range allSessions {
		sessIdx[s.ID] = i
	}

	// toolBatch fixture needs a jobs.Manager attached to tools & ForegroundJobs.
	var jobsMgr *jobs.Manager
	var toolRT *tool.Runtime
	if c.toolBatch > 0 {
		jobsMgr = jobs.New(jobs.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		b.Cleanup(func() {
			sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = jobsMgr.Shutdown(sctx)
		})
		toolRT = tool.NewRuntime(tool.Options{Gate: envBenchGate{}, Jobs: jobsMgr})
	} else {
		toolRT = tool.NewRuntime(tool.Options{Gate: envBenchGate{}})
	}

	fakeProv := &envBenchProvider{
		workDur: c.workDur, serverCap: c.serverCap, retryAfter: c.retryAfter, toolBatch: c.toolBatch,
	}
	opts := Options{
		Provider:                fakeProv,
		Tools:                   toolRT,
		ExecutionsProvider:      c.executionsProv,
		Headless:                c.headless,
		MaxRetries:              25,
		RetryDelay:              func(int) time.Duration { return 2 * time.Millisecond },
		Logger:                  slog.New(slog.NewTextHandler(io.Discard, nil)),
		providerDisableAIMD:     c.disableAIMD,
		providerDisableCooldown: c.disableCooldown,
	}
	if jobsMgr != nil {
		opts.ForegroundJobs = jobsMgr
	}
	rt := New(store, opts)

	// Exact queue wait samples via internal hook (nil-safe, set before Start).
	var qmu sync.Mutex
	qSamples := make([]float64, 0, 4096)
	qAborted := 0
	if rt.limiter != nil {
		rt.limiter.onQueueWait = func(d time.Duration, granted bool) {
			qmu.Lock()
			if granted {
				qSamples = append(qSamples, float64(d.Nanoseconds())/1e6)
			} else {
				qAborted++
			}
			qmu.Unlock()
		}
	}

	rctx, rcancel := context.WithCancel(context.Background())
	rt.Start(rctx)
	b.Cleanup(func() {
		rcancel()
		sctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = rt.Shutdown(sctx)
	})

	sub := store.SubscribeAll()
	defer sub.Close()

	type termItem struct {
		sid    string
		failed bool
		atNano int64
	}
	termCh := make(chan termItem, 262144)
	go func() {
		for {
			ev, ok := sub.Recv(rctx)
			if !ok {
				return
			}
			switch ev.Type {
			case protocol.EventExecutionSucceeded:
				termCh <- termItem{sid: ev.SessionID, atNano: time.Now().UnixNano()}
			case protocol.EventExecutionFailed, protocol.EventExecutionInterrupted:
				termCh <- termItem{sid: ev.SessionID, failed: true, atNano: time.Now().UnixNano()}
			}
		}
	}()

	// Background low-frequency sampler for process envelope and peak goroutines
	// (runs off the benchmark goroutine; zero polling inside benchmark timing).
	samplerCtx, stopSampler := context.WithCancel(context.Background())
	var goroutinePeak atomic.Int64
	goroutinePeak.Store(int64(runtime.NumGoroutine()))
	var fgPeak atomic.Int64
	var fgAtZeroModel atomic.Int64
	var samplerWG sync.WaitGroup
	samplerWG.Add(1)
	go func() {
		defer samplerWG.Done()
		t := time.NewTicker(2 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-samplerCtx.Done():
				return
			case <-t.C:
				g := int64(runtime.NumGoroutine())
				for {
					old := goroutinePeak.Load()
					if g <= old || goroutinePeak.CompareAndSwap(old, g) {
						break
					}
				}
				if jobsMgr != nil {
					ps := jobsMgr.ProcessStats()
					fg := int64(ps.ForegroundGlobal)
					for {
						old := fgPeak.Load()
						if fg <= old || fgPeak.CompareAndSwap(old, fg) {
							break
						}
					}
					if fg >= 1 {
						env := rt.ResourceEnvelope()
						if env.ActiveModelStreams == 0 {
							fgAtZeroModel.Store(1)
						}
					}
				}
			}
		}
	}()
	defer func() {
		stopSampler()
		samplerWG.Wait()
	}()

	runtime.GC()
	var msBefore, msAfter runtime.MemStats
	runtime.ReadMemStats(&msBefore)
	gBaseline := runtime.NumGoroutine()

	// One-time warmup turn batch per session so session rows/streaming caches warm
	// before measured ops? Keep sessions clean per op — each op admits exactly
	// one prompt per session so every turn is fresh and fixed-shape (small
	// bounded context across fixed b.N=3). Do not run extra hidden turns.
	_ = sessIdx

	expectedTurns := len(allSessions)

	opResults := make([]termItem, 0, expectedTurns)
	opAdmitNano := make([]int64, len(allSessions))
	allLatMs := make([]float64, 0, expectedTurns*b.N)
	turnsCompleted := 0

	// Clear pre-loop setup time/allocs once, then time each op explicitly.
	b.StopTimer()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		b.StopTimer()
		opResults = opResults[:0]
		for j, s := range allSessions {
			prompt := state.Prompt{Text: fmt.Sprintf("turn-%d-item-%d", i, j), Delivery: protocol.InboxDeliveryQueue}
			opAdmitNano[j] = time.Now().UnixNano()
			if _, _, err := store.AdmitPrompt(ctx, s.ID, prompt, state.DefaultInboxLimit); err != nil {
				b.Fatalf("op %d AdmitPrompt: %v", i, err)
			}
		}
		b.StartTimer()
		// Wake all sessions in tight burst after batch prompt admission.
		for _, s := range allSessions {
			rt.Wake(ctx, s.ID, s.WorkspaceID)
		}
		for len(opResults) < expectedTurns {
			select {
			case it := <-termCh:
				opResults = append(opResults, it)
			case <-sub.Dropped():
				b.Fatal("benchmark store subscription dropped: reader fell behind")
			case <-ctx.Done():
				b.Fatalf("benchmark context cancelled waiting for terminals (%d/%d)", len(opResults), expectedTurns)
			}
		}
		b.StopTimer()

		// Outside timer: hard per-op invariants and latency accounting.
		opFailed := 0
		for _, it := range opResults {
			if it.failed {
				opFailed++
			}
			idx, ok := sessIdx[it.sid]
			if !ok {
				b.Fatalf("terminal event for unknown session %s", it.sid)
			}
			lat := float64(it.atNano-opAdmitNano[idx]) / 1e6
			if lat < 0 {
				lat = 0
			}
			allLatMs = append(allLatMs, lat)
		}
		if opFailed > 0 {
			b.Fatalf("op %d had %d failed/interrupted executions (budget/cap miscarried turn?)", i, opFailed)
		}
		turnsCompleted += len(opResults)
	}

	b.StopTimer()
	stopSampler()
	samplerWG.Wait()
	runtime.GC()
	runtime.ReadMemStats(&msAfter)

	// Hard contract invariants on benchmark loop totals.
	if turnsCompleted != expectedTurns*b.N {
		b.Fatalf("turnsCompleted = %d, want %d", turnsCompleted, expectedTurns*b.N)
	}
	if got := len(rt.ActiveTreeBudgets()); got != 0 {
		b.Fatalf("ActiveTreeBudgets residual entries = %d after benchmark, want 0 (window leak)", got)
	}

	var pb ProviderBucketEnvelope
	hasPB := false
	if rt.limiter != nil {
		env := rt.ResourceEnvelope()
		if len(env.Providers) == 1 {
			pb = env.Providers[0]
			hasPB = true
		} else if len(env.Providers) > 1 {
			b.Fatalf("expected single provider bucket, got %d", len(env.Providers))
		}
	}

	maxStrict, maxTotal := 0, 0
	if hasPB {
		maxStrict = pb.MaxStrictInFlight
		maxTotal = pb.MaxInFlightTotal
	}
	if c.executionsProv > 0 && !c.headless {
		// Interactive observer contract: 0 strict streams, and observed stream
		// concurrency exceeds strict cap (2) while bounded by session count
		// (deterministic exact 12 overlap is proven in the barrier unit tests).
		if maxStrict != 0 || maxTotal <= c.executionsProv || maxTotal > c.sessions || fakeProv.backendPeak.Load() <= int64(c.executionsProv) {
			b.Fatalf("observer contract violated: maxStrict=%d maxTotal=%d backendPeak=%d, want maxStrict=0 and maxTotal>cap(%d) and <=%d",
				maxStrict, maxTotal, fakeProv.backendPeak.Load(), c.executionsProv, c.sessions)
		}
	} else if c.executionsProv > 0 {
		// Hard ceiling never exceeded on ANY strict cell, plus non-vacuous
		// activity (maxStrict >= 1). Exact cap-boundary saturation is a timing
		// outcome in throughput runs and is asserted deterministically by the
		// barrier unit/fixture tests, not pinned here.
		if maxStrict > c.executionsProv {
			b.Fatalf("HARD CAP BREACH: MaxStrictInFlight = %d > cap %d", maxStrict, c.executionsProv)
		}
		if maxStrict < 1 {
			b.Fatalf("strict streams never ran: maxStrict=%d", maxStrict)
		}
	}

	if c.toolBatch > 0 {
		// P2-2 serial shell barrier: within ONE session 16 shell calls execute
		// serially -> peak foreground process count is exactly 1, never 16.
		if fgPeak.Load() != 1 {
			b.Fatalf("shell serial barrier foreground process peak = %d, want 1 (P2-2 serial shell)", fgPeak.Load())
		}
		if fgAtZeroModel.Load() != 1 {
			b.Fatal("process envelope: never observed full foreground batch with 0 model streams in flight")
		}
	}
	if c.serverCap > 0 && c.executionsProv < 0 {
		// Off baseline on overloaded backend must genuinely trigger 429s.
		if fakeProv.rejected429.Load() == 0 {
			b.Fatalf("off 429 baseline saw zero 429 rejections (non-vacuous overload failed): calls=%d", fakeProv.calls.Load())
		}
	}

	callsTotal := fakeProv.calls.Load()
	turnsTotal := int64(turnsCompleted)
	elapsedS := b.Elapsed().Seconds()
	if elapsedS <= 0 {
		elapsedS = 1e-9
	}

	// Percentiles computed outside timer.
	sort.Float64s(allLatMs)
	pct := func(s []float64, p float64) float64 {
		if len(s) == 0 {
			return -1
		}
		idx := int(float64(len(s)-1)*p + 0.5)
		if idx >= len(s) {
			idx = len(s) - 1
		}
		return s[idx]
	}
	qmu.Lock()
	qCopy := append([]float64(nil), qSamples...)
	qmu.Unlock()
	sort.Float64s(qCopy)

	heapDeltaKiB := float64(int64(msAfter.HeapAlloc)-int64(msBefore.HeapAlloc)) / 1024.0
	gDelta := int(goroutinePeak.Load()) - gBaseline
	tokensPerTurn := float64(fakeProv.usageEvents.Load()*24) / float64(turnsTotal)

	b.ReportMetric(float64(turnsTotal)/elapsedS, "completed_turns/s")
	b.ReportMetric(msPerTurn(elapsedS, turnsTotal), "ms/turn")
	b.ReportMetric(float64(expectedTurns), "turns_per_op")
	b.ReportMetric(float64(callsTotal)/float64(turnsTotal), "physical_calls_per_turn")
	b.ReportMetric(float64(fakeProv.rejected429.Load())/maxf(1, float64(callsTotal)), "provider_429_rate")
	b.ReportMetric(pct(allLatMs, 0.50), "turn_lat_p50_ms")
	b.ReportMetric(pct(allLatMs, 0.95), "turn_lat_p95_ms")
	b.ReportMetric(pct(allLatMs, 0.99), "turn_lat_p99_ms")
	b.ReportMetric(pct(qCopy, 0.50), "queue_wait_p50_ms")
	b.ReportMetric(pct(qCopy, 0.95), "queue_wait_p95_ms")
	b.ReportMetric(pct(qCopy, 0.99), "queue_wait_p99_ms")
	b.ReportMetric(float64(len(qCopy)), "queued_waits")
	b.ReportMetric(float64(qAborted), "queue_aborted")
	b.ReportMetric(float64(maxStrict), "max_strict_streams")
	b.ReportMetric(float64(maxTotal), "max_total_streams")
	b.ReportMetric(float64(fakeProv.backendPeak.Load()), "max_backend_streams")
	b.ReportMetric(float64(gDelta), "goroutines_peak_delta")
	b.ReportMetric(heapDeltaKiB, "heap_live_delta_kib")
	b.ReportMetric(tokensPerTurn, "usage_tokens_per_turn")
}

func msPerTurn(elapsedS float64, turns int64) float64 {
	return elapsedS * 1000.0 / float64(turns)
}

func maxf(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func iHash(s string) uint32 {
	var h uint32 = 2166136261
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= 16777619
	}
	return h
}

func BenchmarkRuntimeProviderEnvelope(b *testing.B) {
	for _, cell := range envelopeBenchCells() {
		cell := cell
		b.Run(cell.name, func(b *testing.B) {
			runEnvelopeBenchmarkCell(b, cell)
		})
	}
}
