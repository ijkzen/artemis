package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/telemetry"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

var benchDiscardLogger = slog.New(slog.NewTextHandler(io.Discard, nil))

// extBenchProvider is a no-retention scripted provider (never appends requests
// to a growing slice across b.N iterations).
type extBenchProvider struct {
	fn    func(ctx context.Context, call int, req provider.Request) (provider.Stream, error)
	calls atomic.Int64
}

func (p *extBenchProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	call := int(p.calls.Add(1)) - 1
	return p.fn(ctx, call, req)
}

type extSliceStream struct {
	events []provider.Event
	idx    int
}

func (s *extSliceStream) Next(context.Context) (provider.Event, error) {
	if s.idx >= len(s.events) {
		return nil, io.EOF
	}
	ev := s.events[s.idx]
	s.idx++
	return ev, nil
}

func (s *extSliceStream) Close() error { return nil }

type extBlockStream struct{ ctx context.Context }

func (s *extBlockStream) Next(context.Context) (provider.Event, error) {
	<-s.ctx.Done()
	return nil, s.ctx.Err()
}

func (s *extBlockStream) Close() error { return nil }

type extScriptedStream struct {
	next func(ctx context.Context, index int) (provider.Event, error)
	idx  int
}

func (s *extScriptedStream) Next(ctx context.Context) (provider.Event, error) {
	ev, err := s.next(ctx, s.idx)
	if err == nil {
		s.idx++
	}
	return ev, err
}

func (s *extScriptedStream) Close() error { return nil }

type extShellTool struct {
	inner   *tool.Shell
	once    sync.Once
	entered chan struct{}
}

func (t *extShellTool) Name() string                 { return t.inner.Name() }
func (t *extShellTool) Description() string          { return t.inner.Description() }
func (t *extShellTool) InputSchema() json.RawMessage { return t.inner.InputSchema() }

func (t *extShellTool) Prepare(input json.RawMessage, env *tool.Env) (*tool.Plan, error) {
	plan, err := t.inner.Prepare(input, env)
	if err != nil || plan == nil || plan.Run == nil {
		return plan, err
	}
	run := plan.Run
	plan.Run = func(ctx context.Context) (*tool.Result, error) {
		t.once.Do(func() { close(t.entered) })
		return run(ctx)
	}
	return plan, nil
}

type cancelBenchResult struct {
	ackMS            float64
	toolTerminalMS   float64
	execTerminalMS   float64
	cancelDeliveryMS float64
	aTerminalMS      float64
	bStartMS         float64
	bTerminalMS      float64
	orderOK          bool
}

type cancelBenchRun struct {
	mode       string
	dir        string
	store      *state.Store
	session    *state.Session
	rt         *agent.Runtime
	sub        *state.Subscription
	provider   *extBenchProvider
	itemA      string
	releaseCh  chan struct{}
	cancelSeen chan struct{}
	cancelNano atomic.Int64 // UnixNano when tool Run observed ctx cancellation
	relOnce    sync.Once
	closeOnce  sync.Once
	toolRuns   atomic.Int32
}

func (r *cancelBenchRun) release() {
	r.relOnce.Do(func() {
		if r.releaseCh != nil {
			close(r.releaseCh)
		}
	})
}

func (r *cancelBenchRun) cleanup() {
	r.closeOnce.Do(func() {
		r.release()
		if r.rt != nil {
			shCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			_ = r.rt.Shutdown(shCtx)
			cancel()
		}
		if r.sub != nil {
			r.sub.Close()
		}
		if r.store != nil {
			_ = r.store.Close()
		}
		_ = os.RemoveAll(r.dir)
	})
}

func waitBenchSignal(tb testing.TB, ch <-chan struct{}, what string) {
	tb.Helper()
	select {
	case <-ch:
	case <-time.After(20 * time.Second):
		tb.Fatalf("timed out waiting for %s", what)
	}
}

// prepareCancelBench builds and pre-positions one cancellation scenario at its
// exact durable trigger point (tool entered / real permission ask pending /
// provider stream held). Runs untimed; cleanup runs untimed after measure.
func prepareCancelBench(tb testing.TB, mode string, rec *telemetry.Recorder) *cancelBenchRun {
	tb.Helper()
	ctx := context.Background()
	dir, err := os.MkdirTemp("", "artemis-cancel-bench-")
	if err != nil {
		tb.Fatalf("MkdirTemp: %v", err)
	}
	store, err := state.Open(ctx, filepath.Join(dir, "state"))
	if err != nil {
		_ = os.RemoveAll(dir)
		tb.Fatalf("state.Open: %v", err)
	}
	cleanupOnFail := func() {
		_ = store.Close()
		_ = os.RemoveAll(dir)
	}
	wsDir := filepath.Join(dir, "ws")
	if err := os.MkdirAll(wsDir, 0o700); err != nil {
		cleanupOnFail()
		tb.Fatalf("mkdir ws: %v", err)
	}
	ws, err := store.RegisterWorkspace(ctx, wsDir)
	if err != nil {
		cleanupOnFail()
		tb.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, ws.ID, "")
	if err != nil {
		cleanupOnFail()
		tb.Fatalf("CreateSession: %v", err)
	}

	run := &cancelBenchRun{
		mode: mode, dir: dir, store: store, session: session,
		releaseCh: make(chan struct{}),
	}
	// Idempotent cleanup guarantees failed setup never leaks runtime/store/dir.
	tb.Cleanup(run.cleanup)

	entered := make(chan struct{})
	asked := make(chan struct{})
	cancelled := make(chan struct{})
	run.cancelSeen = cancelled
	var once sync.Once

	var tools []tool.Tool
	var gate tool.Authorizer = allowAll{}
	providerFn := func(ctx context.Context, _ int, _ provider.Request) (provider.Stream, error) {
		return &extScriptedStream{next: func(nextCtx context.Context, index int) (provider.Event, error) {
			if index == 0 {
				name := ""
				input := `{}`
				switch mode {
				case "cooperative-tool":
					name = "coop_cancel"
				case "uncooperative-tool":
					name = "uncoop_cancel"
				case "permission-wait":
					name = "ask_cancel"
				case "shell-process":
					name = "shell"
					input = `{"command":"sleep 30"}`
				}
				return &provider.ToolCalls{Calls: []provider.ToolCall{{ID: "provider_call_1", Name: name, Input: input}}}, nil
			}
			<-nextCtx.Done()
			return nil, nextCtx.Err()
		}}, nil
	}

	switch mode {
	case "cooperative-tool":
		tools = []tool.Tool{&planTool{name: "coop_cancel", prepare: func(json.RawMessage) (*tool.Plan, error) {
			return &tool.Plan{Run: func(runCtx context.Context) (*tool.Result, error) {
				run.toolRuns.Add(1)
				once.Do(func() { close(entered) })
				<-runCtx.Done()
				return nil, runCtx.Err()
			}}, nil
		}}}
	case "uncooperative-tool":
		tools = []tool.Tool{&planTool{name: "uncoop_cancel", prepare: func(json.RawMessage) (*tool.Plan, error) {
			return &tool.Plan{Run: func(runCtx context.Context) (*tool.Result, error) {
				run.toolRuns.Add(1)
				once.Do(func() { close(entered) })
				<-runCtx.Done()
				run.cancelNano.Store(time.Now().UnixNano())
				close(cancelled)
				<-run.releaseCh
				return nil, runCtx.Err()
			}}, nil
		}}}
	case "permission-wait":
		gate = permission.NewGate(permission.Options{
			Config: permission.Config{
				Global: []permission.Rule{{
					Action: "read", Resource: "*", Effect: permission.Ask, Layer: permission.LayerGlobal,
				}},
			},
			Logger: benchDiscardLogger,
			Publish: func(eventType, _, _ string, _ protocol.EventData) {
				if eventType == protocol.EventPermissionAsked {
					once.Do(func() { close(asked) })
				}
			},
		})
		tools = []tool.Tool{&planTool{name: "ask_cancel", prepare: func(json.RawMessage) (*tool.Plan, error) {
			return &tool.Plan{
				Checks: []permission.Check{{Action: "read", Resource: "bench-resource"}},
				Run: func(context.Context) (*tool.Result, error) {
					run.toolRuns.Add(1)
					return &tool.Result{}, nil
				},
			}, nil
		}}}
	case "shell-process":
		if runtime.GOOS == "windows" {
			cleanupOnFail()
			tb.Skip("shell-process cancellation benchmark requires unix shell")
		}
		shellWrap := &extShellTool{inner: &tool.Shell{}, entered: entered}
		tools = []tool.Tool{shellWrap}
	case "ab-switch":
		providerFn = func(callCtx context.Context, call int, _ provider.Request) (provider.Stream, error) {
			if call == 0 {
				once.Do(func() { close(entered) })
				return &extBlockStream{ctx: callCtx}, nil
			}
			return &extSliceStream{events: []provider.Event{
				&provider.TextDelta{Text: "B answer"}, &provider.Finish{Reason: "stop"},
			}}, nil
		}
		tools = []tool.Tool{}
	default:
		cleanupOnFail()
		tb.Fatalf("unknown cancellation benchmark mode %q", mode)
	}

	model := &extBenchProvider{fn: providerFn}
	toolRT := tool.NewRuntime(tool.Options{Tools: tools, Gate: gate})
	rt := agent.New(store, agent.Options{
		Provider:   model,
		Tools:      toolRT,
		RetryDelay: func(int) time.Duration { return time.Millisecond },
		Logger:     benchDiscardLogger,
		Telemetry:  rec,
	})
	rt.Start(ctx)
	run.rt = rt
	run.provider = model
	run.sub = store.SubscribeSession(session.ID)

	_, itemA, err := store.AdmitPrompt(ctx, session.ID,
		state.Prompt{Text: "run cancel fixture", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		tb.Fatalf("AdmitPrompt: %v", err)
	}
	run.itemA = itemA.ID
	rt.Wake(ctx, session.ID, session.WorkspaceID)

	switch mode {
	case "permission-wait":
		waitBenchSignal(tb, asked, "permission.asked live event")
	default:
		waitBenchSignal(tb, entered, mode+" entry signal")
	}
	return run
}

func (r *cancelBenchRun) measure() (cancelBenchResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res := cancelBenchResult{}

	switch r.mode {
	case "cooperative-tool", "permission-wait", "shell-process":
		t0 := time.Now()
		ackStart := time.Now()
		r.rt.Interrupt(r.session.ID)
		res.ackMS = float64(time.Since(ackStart).Nanoseconds()) / 1e6

		gotTool, gotExec := false, false
		for !gotTool || !gotExec {
			ev, ok := r.sub.Recv(ctx)
			if !ok {
				return res, errors.New("subscription closed before tool/execution terminal")
			}
			nowMS := float64(time.Since(t0).Nanoseconds()) / 1e6
			switch ev.Type {
			case protocol.EventToolSuccess, protocol.EventToolFailed:
				if !gotTool {
					gotTool = true
					res.toolTerminalMS = nowMS
				}
			case protocol.EventExecutionSucceeded, protocol.EventExecutionFailed, protocol.EventExecutionInterrupted:
				if !gotExec {
					gotExec = true
					res.execTerminalMS = nowMS
				}
			}
		}
		return res, nil

	case "uncooperative-tool":
		t0 := time.Now()
		t0Nano := t0.UnixNano()
		ackStart := time.Now()
		r.rt.Interrupt(r.session.ID)
		res.ackMS = float64(time.Since(ackStart).Nanoseconds()) / 1e6

		// P1-2 bounded terminal: measure until BOTH tool.failed and execution
		// terminal are observed on the live subscription while Run is STILL
		// blocked on releaseCh. release/cleanup runs outside the benchmark timer.
		gotTool, gotExec := false, false
		for !gotTool || !gotExec {
			ev, ok := r.sub.Recv(ctx)
			if !ok {
				return res, errors.New("subscription closed before uncooperative bounded terminal")
			}
			nowMS := float64(time.Since(t0).Nanoseconds()) / 1e6
			switch ev.Type {
			case protocol.EventToolSuccess, protocol.EventToolFailed:
				if !gotTool {
					gotTool = true
					res.toolTerminalMS = nowMS
				}
			case protocol.EventExecutionSucceeded, protocol.EventExecutionFailed, protocol.EventExecutionInterrupted:
				if !gotExec {
					gotExec = true
					res.execTerminalMS = nowMS
				}
			}
		}
		cn := r.cancelNano.Load()
		if cn == 0 {
			return res, errors.New("bounded terminal committed before Run observed ctx cancellation")
		}
		res.cancelDeliveryMS = float64(cn-t0Nano) / 1e6
		return res, nil

	case "ab-switch":
		t0 := time.Now()
		ackStart := time.Now()
		r.rt.Interrupt(r.session.ID)
		res.ackMS = float64(time.Since(ackStart).Nanoseconds()) / 1e6

		// Phase 1: wait until A's execution.interrupted commits. That batch also
		// commits A's inbox.reset and the queue's stopped pause, so itemA is
		// deterministically pending once this event is observed.
		for {
			ev, ok := r.sub.Recv(ctx)
			if !ok {
				return res, errors.New("subscription closed waiting for A interrupt")
			}
			if ev.Type == protocol.EventExecutionInterrupted {
				res.aTerminalMS = float64(time.Since(t0).Nanoseconds()) / 1e6
				break
			}
		}

		// Phase 2: withdraw A's stale reset item, admit B, resume the stopped
		// queue, and wake — the clean successor flow without re-running A's item.
		if err := r.store.WithdrawItem(ctx, r.session.ID, r.itemA); err != nil {
			return res, err
		}
		if _, _, err := r.store.AdmitPrompt(ctx, r.session.ID,
			state.Prompt{Text: "successor B", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
			return res, err
		}
		if err := r.store.ResumeInbox(ctx, r.session.ID); err != nil {
			return res, err
		}
		r.rt.Wake(ctx, r.session.ID, r.session.WorkspaceID)

		// Phase 3: observe B's execution.started then execution.succeeded.
		sawBStart := false
		for {
			ev, ok := r.sub.Recv(ctx)
			if !ok {
				return res, errors.New("subscription closed during B startup")
			}
			nowMS := float64(time.Since(t0).Nanoseconds()) / 1e6
			switch ev.Type {
			case protocol.EventExecutionStarted:
				if !sawBStart {
					sawBStart = true
					res.bStartMS = nowMS
				}
			case protocol.EventExecutionSucceeded:
				if sawBStart {
					res.bTerminalMS = nowMS
					res.orderOK = true
					return res, nil
				}
			case protocol.EventExecutionFailed, protocol.EventExecutionInterrupted:
				return res, errors.New("successor B execution ended before expected success")
			}
		}
	}
	return res, errors.New("unsupported cancellation mode")
}

func BenchmarkRuntimeCancellation(b *testing.B) {
	modes := []string{
		"cooperative-tool", "uncooperative-tool", "permission-wait", "shell-process", "ab-switch",
	}
	for _, mode := range modes {
		for _, telemetryOn := range []bool{false, true} {
			telName := "telemetry=off"
			if telemetryOn {
				telName = "telemetry=on"
			}
			b.Run("mode="+mode+"/"+telName, func(b *testing.B) {
				var rec *telemetry.Recorder
				if telemetryOn {
					rec = telemetry.New(telemetry.Options{SpanHandler: func(telemetry.SpanRecord) {}, EnableMetrics: true})
					defer func() { _ = rec.Shutdown(context.Background()) }()
				}

				n := b.N
				ackS := make([]float64, n)
				toolS := make([]float64, n)
				execS := make([]float64, n)
				cancelS := make([]float64, n)
				aS := make([]float64, n)
				bStartS := make([]float64, n)
				bEndS := make([]float64, n)

				b.StopTimer()
				b.ResetTimer() // clear pre-loop duration/memstats while staying stopped
				for i := 0; i < b.N; i++ {
					run := prepareCancelBench(b, mode, rec)
					b.StartTimer()
					res, err := run.measure()
					b.StopTimer()
					if err != nil {
						run.cleanup()
						b.Fatalf("measure mode=%s: %v", mode, err)
					}
					ackS[i] = res.ackMS
					toolS[i] = res.toolTerminalMS
					execS[i] = res.execTerminalMS
					cancelS[i] = res.cancelDeliveryMS
					aS[i] = res.aTerminalMS
					bStartS[i] = res.bStartMS
					bEndS[i] = res.bTerminalMS
					run.cleanup()
				}

				reportP := func(metric string, vals []float64) {
					p50, p95 := percentilePairExt(vals)
					b.ReportMetric(p50, metric+"_p50_ms")
					b.ReportMetric(p95, metric+"_p95_ms")
				}
				reportP("ack", ackS)
				switch mode {
				case "cooperative-tool", "permission-wait", "shell-process":
					reportP("tool_terminal", toolS)
					reportP("exec_terminal", execS)
				case "uncooperative-tool":
					reportP("cancel_delivery", cancelS)
					reportP("tool_terminal", toolS)
					reportP("exec_terminal", execS)
				case "ab-switch":
					reportP("a_terminal", aS)
					reportP("b_start", bStartS)
					reportP("b_terminal", bEndS)
				}
			})
		}
	}
}

func percentilePairExt(values []float64) (p50, p95 float64) {
	if len(values) == 0 {
		return 0, 0
	}
	cp := append([]float64(nil), values...)
	slices.Sort(cp)
	return nearestRankExt(cp, 0.50), nearestRankExt(cp, 0.95)
}

func nearestRankExt(sorted []float64, q float64) float64 {
	idx := int(math.Ceil(q*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}
