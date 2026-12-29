package agent_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/telemetry"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// usageTrackingStream records Usage token totals per physical Stream call index
// without retaining request messages (no unbounded request slice in benchmark).
type usageTrackingStream struct {
	provider.Stream
	call int
	tr   *usageTracker
}

type usageTracker struct {
	mu  sync.Mutex
	in  []int64
	out []int64
}

func (t *usageTracker) add(call int, u *provider.Usage) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for len(t.in) <= call {
		t.in = append(t.in, 0)
		t.out = append(t.out, 0)
	}
	t.in[call] += u.InputTokens
	t.out[call] += u.OutputTokens
}

func (t *usageTracker) afterFirst() (float64, float64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var in, out float64
	for i := 1; i < len(t.in); i++ {
		in += float64(t.in[i])
		out += float64(t.out[i])
	}
	return in, out
}

func (s *usageTrackingStream) Next(ctx context.Context) (provider.Event, error) {
	ev, err := s.Stream.Next(ctx)
	if u, ok := ev.(*provider.Usage); ok && u != nil && s.tr != nil {
		s.tr.add(s.call, u)
	}
	return ev, err
}

type recoveryScenarioStats struct {
	status               protocol.ExecutionStatus
	code                 string
	modelCalls           int
	runsTotal            int
	toolReRuns           int
	orphanOpenCalls      int
	unknownOutcomes      int
	recoveryInputTokens  float64
	recoveryOutputTokens float64
	recoverToTerminalMS  float64
	recovered            bool
	policyOK             bool
}

type recoveryOp struct {
	scenario            string
	dir                 string
	store               *state.Store
	session             *state.Session
	rt                  *agent.Runtime
	sub                 *state.Subscription
	model               *extBenchProvider
	failCh              chan struct{}
	failOnce            sync.Once
	bParked             <-chan struct{}
	runs                *atomic.Int32
	expectedInitialRuns int
	expectedCalled      int
	tr                  *usageTracker
	recoveryMS          float64
	cleanOnce           sync.Once
}

func (op *recoveryOp) closeFail() {
	op.failOnce.Do(func() { close(op.failCh) })
}

// prepareRecoveryRun builds a fresh isolated session/runtime/store for one op
// and drives it to the exact pre-injection durable boundary. Setup runs outside
// the benchmark timer.
func prepareRecoveryRun(tb testing.TB, scenario string, rec *telemetry.Recorder) *recoveryOp {
	tb.Helper()
	ctx := context.Background()
	dir, err := os.MkdirTemp("", "artemis-p1-3-rec-bench-")
	if err != nil {
		tb.Fatalf("MkdirTemp: %v", err)
	}
	store, err := state.Open(ctx, filepath.Join(dir, "state"))
	if err != nil {
		_ = os.RemoveAll(dir)
		tb.Fatalf("state.Open: %v", err)
	}
	wsDir := filepath.Join(dir, "ws")
	if err := os.MkdirAll(wsDir, 0o700); err != nil {
		_ = store.Close()
		_ = os.RemoveAll(dir)
		tb.Fatalf("MkdirAll ws: %v", err)
	}
	ws, err := store.RegisterWorkspace(ctx, wsDir)
	if err != nil {
		_ = store.Close()
		_ = os.RemoveAll(dir)
		tb.Fatalf("RegisterWorkspace: %v", err)
	}
	sess, err := store.CreateSession(ctx, ws.ID, "")
	if err != nil {
		_ = store.Close()
		_ = os.RemoveAll(dir)
		tb.Fatalf("CreateSession: %v", err)
	}
	if err := os.MkdirAll(sess.Directory, 0o700); err != nil {
		_ = store.Close()
		_ = os.RemoveAll(dir)
		tb.Fatalf("MkdirAll session dir: %v", err)
	}

	op := &recoveryOp{
		scenario: scenario, dir: dir, store: store, session: sess,
		failCh: make(chan struct{}), tr: &usageTracker{},
	}
	tb.Cleanup(op.cleanup)

	writeFile := func(name, body string) {
		if err := os.WriteFile(filepath.Join(sess.Directory, name), []byte(body), 0o600); err != nil {
			tb.Fatalf("write fixture %s: %v", name, err)
		}
	}

	var tools []tool.Tool
	var modelFn func(ctx context.Context, call int, req provider.Request) (provider.Stream, error)

	failStreamNext := func(ctx context.Context) (provider.Event, error) {
		select {
		case <-op.failCh:
			return nil, &provider.Error{Code: provider.CodeRateLimited, Message: "injected recovery stream fault", Retryable: true}
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	switch scenario {
	case "read-committed-success":
		writeFile("r.txt", "committed content for r.txt\n")
		rtool := &countingReadTool{Read: &tool.Read{}}
		op.runs = &rtool.runs
		op.expectedInitialRuns = 1
		op.expectedCalled = 1
		tools = []tool.Tool{rtool}
		modelFn = func(_ context.Context, call int, _ provider.Request) (provider.Stream, error) {
			var inner provider.Stream
			if call == 0 {
				inner = &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
					if index == 0 {
						return &provider.ToolCalls{Calls: []provider.ToolCall{{
							ID: "rec-p1", Name: "read", Input: `{"path":"r.txt"}`,
						}}}, nil
					}
					return failStreamNext(ctx)
				}}
			} else {
				inner = &extSliceStream{events: []provider.Event{
					&provider.TextDelta{Text: "recovered final answer"},
					&provider.Usage{InputTokens: 220, OutputTokens: 14, TotalTokens: 234},
					&provider.Finish{Reason: "stop"},
				}}
			}
			return &usageTrackingStream{Stream: inner, call: call, tr: op.tr}, nil
		}

	case "partial-sibling-abort":
		writeFile("a.txt", "sibling content a\n")
		writeFile("b.txt", "sibling content b\n")
		bParked := make(chan struct{})
		ptool := &pathSelectiveRead{Read: &tool.Read{}, blockFor: "b.txt", bParked: bParked}
		op.bParked = bParked
		op.runs = &ptool.runs
		op.expectedInitialRuns = 2
		op.expectedCalled = 2
		tools = []tool.Tool{ptool}
		modelFn = func(_ context.Context, call int, _ provider.Request) (provider.Stream, error) {
			inner := &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
				if index == 0 {
					return &provider.ToolCalls{Calls: []provider.ToolCall{
						{ID: "ps-a", Name: "read", Input: `{"path":"a.txt"}`},
						{ID: "ps-b", Name: "read", Input: `{"path":"b.txt"}`},
					}}, nil
				}
				return failStreamNext(ctx)
			}}
			return &usageTrackingStream{Stream: inner, call: call, tr: op.tr}, nil
		}

	case "mutation-write-committed":
		wWrap := &countingWriteTool{inner: &tool.Write{}, runs: &atomic.Int32{}}
		op.runs = wWrap.runs
		op.expectedInitialRuns = 1
		op.expectedCalled = 1
		tools = []tool.Tool{wWrap}
		modelFn = func(_ context.Context, call int, _ provider.Request) (provider.Stream, error) {
			inner := &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
				if index == 0 {
					return &provider.ToolCalls{Calls: []provider.ToolCall{{
						ID: "rec-w1", Name: "write", Input: `{"path":"out.txt","content":"once body"}`,
					}}}, nil
				}
				return failStreamNext(ctx)
			}}
			return &usageTrackingStream{Stream: inner, call: call, tr: op.tr}, nil
		}

	default:
		tb.Fatalf("unknown recovery scenario: %s", scenario)
	}

	model := &extBenchProvider{fn: modelFn}
	toolRT := tool.NewRuntime(tool.Options{Tools: tools, Gate: allowAll{}})
	rt := agent.New(store, agent.Options{
		Provider: model, Tools: toolRT, Model: "bench/model",
		MaxRetries: 4, RetryDelay: func(int) time.Duration { return time.Millisecond },
		Logger: benchDiscardLogger, Telemetry: rec,
	})
	rt.Start(ctx)
	op.rt = rt
	op.model = model
	sub := store.SubscribeSession(sess.ID)
	op.sub = sub

	if _, _, err := store.AdmitPrompt(ctx, sess.ID,
		state.Prompt{Text: "recovery benchmark turn", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
		tb.Fatalf("AdmitPrompt: %v", err)
	}
	rt.Wake(ctx, sess.ID, sess.WorkspaceID)

	switch scenario {
	case "read-committed-success", "mutation-write-committed":
		for {
			ev, ok := sub.Recv(ctx)
			if !ok {
				tb.Fatalf("subscription closed before pre-injection tool.success in %s", scenario)
			}
			if ev.Type == protocol.EventToolSuccess {
				break
			}
			if ev.Type == protocol.EventExecutionFailed || ev.Type == protocol.EventExecutionInterrupted {
				tb.Fatalf("execution ended early (%s) before injection in %s", ev.Type, scenario)
			}
		}
	case "partial-sibling-abort":
		select {
		case <-op.bParked:
		case <-time.After(10 * time.Second):
			tb.Fatalf("partial scenario: sibling B did not park in Run")
		}
		for {
			ev, ok := sub.Recv(ctx)
			if !ok {
				tb.Fatalf("subscription closed before partial scenario success")
			}
			if ev.Type == protocol.EventToolSuccess {
				break
			}
		}
	}
	return op
}

// measure closes failCh and waits event-driven on this op's subscription until
// durable execution terminal is observed. Must be called with timer running.
func (op *recoveryOp) measure(tb testing.TB) {
	tb.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	start := time.Now()
	op.closeFail()
	for {
		ev, ok := op.sub.Recv(ctx)
		if !ok {
			tb.Fatalf("subscription closed before execution terminal in %s: %v", op.scenario, ctx.Err())
		}
		switch ev.Type {
		case protocol.EventExecutionSucceeded, protocol.EventExecutionFailed, protocol.EventExecutionInterrupted:
			op.recoveryMS = float64(time.Since(start).Nanoseconds()) / 1e6
			return
		}
	}
}

// stats computes durable ledger and policy compliance after measure (timer off).
func (op *recoveryOp) stats(tb testing.TB) recoveryScenarioStats {
	tb.Helper()
	ctx := context.Background()
	exec, err := op.store.LatestExecution(ctx, op.session.ID)
	if err != nil {
		tb.Fatalf("LatestExecution: %v", err)
	}
	exchanges, err := op.store.ToolExchanges(ctx, op.session.ID)
	if err != nil {
		tb.Fatalf("ToolExchanges: %v", err)
	}
	open, err := op.store.OpenToolCalls(ctx, op.session.ID)
	if err != nil {
		tb.Fatalf("OpenToolCalls: %v", err)
	}
	runsTotal := int(op.runs.Load())
	toolReRuns := 0
	if runsTotal > op.expectedInitialRuns {
		toolReRuns = runsTotal - op.expectedInitialRuns
	}
	unknown := 0
	for _, ex := range exchanges {
		if ex.Error != nil && ex.Error.Type == "outcome_unknown" {
			unknown++
		}
	}
	inTok, outTok := op.tr.afterFirst()
	st := recoveryScenarioStats{
		status: exec.Status, code: exec.Code,
		modelCalls: int(op.model.calls.Load()), runsTotal: runsTotal, toolReRuns: toolReRuns,
		orphanOpenCalls: len(open), unknownOutcomes: unknown,
		recoveryInputTokens: inTok, recoveryOutputTokens: outTok,
		recoverToTerminalMS: op.recoveryMS, recovered: exec.Status == protocol.ExecutionStatusSucceeded,
	}
	switch op.scenario {
	case "read-committed-success":
		st.policyOK = st.recovered && st.code == "" && st.modelCalls == 2 &&
			st.runsTotal == 1 && len(exchanges) == 1 && st.toolReRuns == 0 &&
			st.orphanOpenCalls == 0 && st.unknownOutcomes == 0 && inTok == 220 && outTok == 14
	case "partial-sibling-abort":
		st.policyOK = !st.recovered && st.status == protocol.ExecutionStatusFailed && st.code == provider.CodeRateLimited &&
			st.modelCalls == 1 && st.runsTotal == 2 && len(exchanges) == 2 && st.toolReRuns == 0 &&
			st.orphanOpenCalls == 0 && st.unknownOutcomes == 0 && inTok == 0
	case "mutation-write-committed":
		st.policyOK = !st.recovered && st.status == protocol.ExecutionStatusFailed && st.code == provider.CodeRateLimited &&
			st.modelCalls == 1 && st.runsTotal == 1 && len(exchanges) == 1 && st.toolReRuns == 0 &&
			st.orphanOpenCalls == 0 && inTok == 0
	}
	return st
}

func (op *recoveryOp) cleanup() {
	op.cleanOnce.Do(func() {
		op.closeFail()
		if op.sub != nil {
			op.sub.Close()
		}
		if op.rt != nil {
			shCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_ = op.rt.Shutdown(shCtx)
			cancel()
		}
		if op.store != nil {
			_ = op.store.Close()
		}
		if op.dir != "" {
			_ = os.RemoveAll(op.dir)
		}
	})
}

var errUnexpectedPolicy = errors.New("scenario policy not met")

// BenchmarkRuntimeStreamRecovery measures P1-3 committed-result recovery and
// policy compliance across the three defined scenarios with off/on telemetry.
// Metrics: native ns/op (= mean recover-to-terminal duration), plus medians/p95
// and exact rate/count/token summaries. Policy invariants are hard-asserted on
// every op so a benchmark cannot silently measure a broken recovery policy.
func BenchmarkRuntimeStreamRecovery(b *testing.B) {
	scenarios := []string{"read-committed-success", "partial-sibling-abort", "mutation-write-committed"}
	for _, scenario := range scenarios {
		for _, telemetryOn := range []bool{false, true} {
			telName := "telemetry=off"
			if telemetryOn {
				telName = "telemetry=on"
			}
			b.Run("scenario="+scenario+"/"+telName, func(b *testing.B) {
				var rec *telemetry.Recorder
				if telemetryOn {
					rec = telemetry.New(telemetry.Options{SpanHandler: func(telemetry.SpanRecord) {}, EnableMetrics: true})
					defer func() { _ = rec.Shutdown(context.Background()) }()
				}

				samplesMS := make([]float64, b.N)
				var recoveredN, policyOKN, reRunsSum, orphansSum, unknownSum, inTokSum, outTokSum float64

				b.StopTimer()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					op := prepareRecoveryRun(b, scenario, rec)
					b.StartTimer()
					op.measure(b)
					b.StopTimer()
					st := op.stats(b)
					op.cleanup()

					samplesMS[i] = st.recoverToTerminalMS
					if st.recovered {
						recoveredN++
					}
					if st.policyOK {
						policyOKN++
					} else {
						b.Fatalf("%v: scenario %s failed policy: %+v", errUnexpectedPolicy, scenario, st)
					}
					reRunsSum += float64(st.toolReRuns)
					orphansSum += float64(st.orphanOpenCalls)
					unknownSum += float64(st.unknownOutcomes)
					inTokSum += st.recoveryInputTokens
					outTokSum += st.recoveryOutputTokens
				}

				denom := float64(b.N)
				p50, p95 := percentilePairExt(samplesMS)
				b.ReportMetric(recoveredN/denom, "recover_success_rate")
				b.ReportMetric(policyOKN/denom, "policy_compliance_rate")
				b.ReportMetric(reRunsSum/denom, "tool_reruns_per_turn")
				b.ReportMetric(orphansSum/denom, "orphan_open_calls_mean")
				b.ReportMetric(unknownSum/denom, "unknown_outcomes_mean")
				b.ReportMetric(inTokSum/denom, "recovery_input_tokens_mean")
				b.ReportMetric(outTokSum/denom, "recovery_output_tokens_mean")
				b.ReportMetric(p50, "recover_to_terminal_p50_ms")
				b.ReportMetric(p95, "recover_to_terminal_p95_ms")
			})
		}
	}
}
