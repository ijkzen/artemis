package agent_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/telemetry"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// TestCrashMatrixBenchmarkHelperProcess runs ONLY as a subprocess spawned by
// buildCrashTemplate. It drives a real agent.Runtime to a persistence boundary,
// prints BENCH_CRASH_READY <sessionID> on stdout, and blocks until the parent
// kills it with SIGKILL (no graceful shutdown runs).
func TestCrashMatrixBenchmarkHelperProcess(t *testing.T) {
	stateDir := os.Getenv("ARTEMIS_CRASH_BENCH_DIR")
	if stateDir == "" {
		t.Skip("crash matrix benchmark helper only")
	}
	wsDir := os.Getenv("ARTEMIS_CRASH_BENCH_WS")
	boundary := os.Getenv("ARTEMIS_CRASH_BENCH_BOUNDARY")

	ctx := context.Background()
	store, err := state.Open(ctx, stateDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "helper state.Open: %v\n", err)
		os.Exit(2)
	}
	ws, err := store.RegisterWorkspace(ctx, wsDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "helper RegisterWorkspace: %v\n", err)
		os.Exit(3)
	}
	session, err := store.CreateSession(ctx, ws.ID, "")
	if err != nil {
		fmt.Fprintf(os.Stderr, "helper CreateSession: %v\n", err)
		os.Exit(4)
	}

	toolSuccessDurable := make(chan struct{})
	sub := store.SubscribeSession(session.ID)
	go func() {
		for {
			ev, ok := sub.Recv(ctx)
			if !ok {
				return
			}
			if ev.Type == protocol.EventToolSuccess {
				close(toolSuccessDurable)
				return
			}
		}
	}()

	tools := []tool.Tool{}
	var modelFn func(context.Context, int, provider.Request) (provider.Stream, error)
	printReady := func() {
		fmt.Printf("BENCH_CRASH_READY %s\n", session.ID)
	}
	autoOff := false

	switch boundary {
	case "streaming":
		var readyOnce sync.Once
		modelFn = func(callCtx context.Context, _ int, _ provider.Request) (provider.Stream, error) {
			return &extScriptedStream{next: func(nextCtx context.Context, index int) (provider.Event, error) {
				switch index {
				case 0:
					return &provider.TextDelta{Text: "partial streamed text before SIGKILL"}, nil
				default:
					readyOnce.Do(printReady)
					<-nextCtx.Done()
					return nil, nextCtx.Err()
				}
			}}, nil
		}
	case "tool-called":
		tools = []tool.Tool{&planTool{name: "crash_slow", prepare: func(json.RawMessage) (*tool.Plan, error) {
			return &tool.Plan{Run: func(runCtx context.Context) (*tool.Result, error) {
				// tools.start persisted session.tool.called BEFORE launching Run.
				printReady()
				<-runCtx.Done()
				return nil, runCtx.Err()
			}}, nil
		}}}
		modelFn = func(_ context.Context, _ int, _ provider.Request) (provider.Stream, error) {
			return &extScriptedStream{next: func(nextCtx context.Context, index int) (provider.Event, error) {
				if index == 0 {
					return &provider.ToolCalls{Calls: []provider.ToolCall{{
						ID: "pc_crash_slow", Name: "crash_slow", Input: `{}`,
					}}}, nil
				}
				<-nextCtx.Done()
				return nil, nextCtx.Err()
			}}, nil
		}
	case "tool-settled":
		tools = []tool.Tool{&planTool{name: "crash_fast", prepare: func(json.RawMessage) (*tool.Plan, error) {
			return &tool.Plan{Run: func(context.Context) (*tool.Result, error) {
				return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: "committed tool output"}}}, nil
			}}, nil
		}}}
		var readyOnce sync.Once
		modelFn = func(callCtx context.Context, _ int, _ provider.Request) (provider.Stream, error) {
			return &extScriptedStream{next: func(nextCtx context.Context, index int) (provider.Event, error) {
				if index == 0 {
					return &provider.ToolCalls{Calls: []provider.ToolCall{{
						ID: "pc_crash_fast", Name: "crash_fast", Input: `{}`,
					}}}, nil
				}
				// Wait for durable tool.success before signaling crash point.
				select {
				case <-toolSuccessDurable:
				case <-nextCtx.Done():
					return nil, nextCtx.Err()
				}
				readyOnce.Do(printReady)
				<-nextCtx.Done()
				return nil, nextCtx.Err()
			}}, nil
		}
	case "after-step":
		tools = []tool.Tool{&planTool{name: "crash_step1", prepare: func(json.RawMessage) (*tool.Plan, error) {
			return &tool.Plan{Run: func(context.Context) (*tool.Result, error) {
				return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: "committed step1 tool output"}}}, nil
			}}, nil
		}}}
		modelFn = func(callCtx context.Context, call int, _ provider.Request) (provider.Stream, error) {
			if call == 0 {
				step := 0
				return &extCallbackStream{next: func() (provider.Event, error) {
					step++
					if step == 1 {
						return &provider.ToolCalls{Calls: []provider.ToolCall{{
							ID: "pc_step1", Name: "crash_step1", Input: `{}`,
						}}}, nil
					}
					return &provider.Finish{Reason: "tool_calls"}, nil
				}}, nil
			}
			printReady()
			return &extBlockStream{ctx: callCtx}, nil
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown boundary %s\n", boundary)
		os.Exit(5)
	}

	toolRT := tool.NewRuntime(tool.Options{Tools: tools, Gate: allowAll{}})
	rt := agent.New(store, agent.Options{
		Provider:       &extBenchProvider{fn: modelFn},
		Tools:          toolRT,
		Model:          "bench/model",
		MaxRetries:     0,
		CompactionAuto: &autoOff,
		Logger:         benchDiscardLogger,
	})
	rt.Start(ctx)
	if _, _, err := store.AdmitPrompt(ctx, session.ID,
		state.Prompt{Text: "crash matrix prompt", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
		fmt.Fprintf(os.Stderr, "helper AdmitPrompt: %v\n", err)
		os.Exit(6)
	}
	rt.Wake(ctx, session.ID, session.WorkspaceID)

	// Stay alive until SIGKILL so no teardown or claim release runs.
	select {}
}

type extCallbackStream struct {
	next func() (provider.Event, error)
}

func (s *extCallbackStream) Next(context.Context) (provider.Event, error) { return s.next() }
func (s *extCallbackStream) Close() error                                 { return nil }

type crashTemplate struct {
	boundary  string
	baseDir   string
	stateDir  string
	sessionID string
}

// buildCrashTemplate spawns a real helper process, drives it to the requested
// durable boundary, and kills it with SIGKILL (Process.Kill), reaping it via
// Wait. Template DB/WAL files are never opened directly by benchmark ops.
func buildCrashTemplate(tb testing.TB, boundary string) *crashTemplate {
	tb.Helper()
	baseDir, err := os.MkdirTemp("", "artemis-crash-tmpl-")
	if err != nil {
		tb.Fatalf("MkdirTemp template: %v", err)
	}
	tb.Cleanup(func() { _ = os.RemoveAll(baseDir) })

	stateDir := filepath.Join(baseDir, "state")
	wsDir := filepath.Join(baseDir, "ws")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		tb.Fatalf("mkdir template state: %v", err)
	}
	if err := os.MkdirAll(wsDir, 0o700); err != nil {
		tb.Fatalf("mkdir template ws: %v", err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestCrashMatrixBenchmarkHelperProcess$")
	cmd.Env = append(os.Environ(),
		"ARTEMIS_CRASH_BENCH_DIR="+stateDir,
		"ARTEMIS_CRASH_BENCH_WS="+wsDir,
		"ARTEMIS_CRASH_BENCH_BOUNDARY="+boundary,
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		tb.Fatalf("StdoutPipe: %v", err)
	}
	var stderrBuf strings.Builder
	var stderrMu sync.Mutex
	// Capture stderr into bounded buffer for diagnostics on failure.
	cmd.Stderr = writerFunc(func(p []byte) (int, error) {
		stderrMu.Lock()
		defer stderrMu.Unlock()
		if stderrBuf.Len() < 8192 {
			stderrBuf.Write(p)
		}
		return len(p), nil
	})

	if err := cmd.Start(); err != nil {
		tb.Fatalf("start crash helper: %v", err)
	}
	var killOnce sync.Once
	killAndWait := func() {
		killOnce.Do(func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		})
	}
	tb.Cleanup(killAndWait)

	readyCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "BENCH_CRASH_READY ") {
				id := strings.TrimSpace(strings.TrimPrefix(line, "BENCH_CRASH_READY "))
				readyCh <- id
				return
			}
		}
		readyCh <- ""
	}()

	var sessionID string
	select {
	case sessionID = <-readyCh:
	case <-time.After(30 * time.Second):
		killAndWait()
		stderrMu.Lock()
		errOut := stderrBuf.String()
		stderrMu.Unlock()
		tb.Fatalf("timed out waiting for SIGKILL helper READY (boundary=%s), stderr=%s", boundary, errOut)
	}
	if sessionID == "" {
		killAndWait()
		tb.Fatalf("crash helper exited before READY (boundary=%s)", boundary)
	}

	// Real SIGKILL: no Go defer, no graceful runtime shutdown, claim stays.
	killAndWait()

	return &crashTemplate{
		boundary: boundary, baseDir: baseDir, stateDir: stateDir, sessionID: sessionID,
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func copyCrashFile0600(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o600)
}

func cloneCrashTemplateState(tb testing.TB, tmpl *crashTemplate) (string, error) {
	opBase, err := os.MkdirTemp("", "artemis-crash-op-")
	if err != nil {
		return "", err
	}
	opState := filepath.Join(opBase, "state")
	if err := os.MkdirAll(opState, 0o700); err != nil {
		_ = os.RemoveAll(opBase)
		return "", err
	}
	// Copy SQLite DB plus crash-time WAL and SHM sidecars if present (never lock).
	for _, suffix := range []string{"", "-wal", "-shm"} {
		src := filepath.Join(tmpl.stateDir, "artemisd.db"+suffix)
		if _, err := os.Stat(src); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			_ = os.RemoveAll(opBase)
			return "", err
		}
		if err := copyCrashFile0600(src, filepath.Join(opState, "artemisd.db"+suffix)); err != nil {
			_ = os.RemoveAll(opBase)
			return "", err
		}
	}
	return opState, nil
}

type crashOpResult struct {
	recoverMS float64
	resumeMS  float64
	status    protocol.ExecutionStatus
}

type crashOp struct {
	tmpl      string // session ID
	stateDir  string
	baseDir   string
	store     *state.Store
	rt        *agent.Runtime
	rec       *telemetry.Recorder
	recording *crashRecoveryProvider
}

type crashRecoveryProvider struct {
	mu   sync.Mutex
	reqs []provider.Request
}

func (p *crashRecoveryProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	p.mu.Lock()
	p.reqs = append(p.reqs, req)
	p.mu.Unlock()
	return &extSliceStream{events: []provider.Event{
		&provider.TextDelta{Text: "recovered answer without re-running old tools"},
		&provider.Finish{Reason: "stop"},
	}}, nil
}

func (p *crashRecoveryProvider) requestHasToolResultText(needle string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, r := range p.reqs {
		for _, m := range r.Messages {
			if m.Role == provider.RoleTool && strings.Contains(m.Text, needle) {
				return true
			}
		}
	}
	return false
}

// prepareCrashOp clones a SIGKILL template DB into a fresh dir and opens the
// store and a fresh (not yet started) runtime — all untimed setup work.
func prepareCrashOp(tb testing.TB, tmpl *crashTemplate, rec *telemetry.Recorder) *crashOp {
	tb.Helper()
	stateDir, err := cloneCrashTemplateState(tb, tmpl)
	if err != nil {
		tb.Fatalf("clone crash template: %v", err)
	}
	baseDir := filepath.Dir(stateDir)
	store, err := state.Open(context.Background(), stateDir)
	if err != nil {
		_ = os.RemoveAll(baseDir)
		tb.Fatalf("state.Open cloned crash DB: %v", err)
	}
	recorder := &crashRecoveryProvider{}
	rt := agent.New(store, agent.Options{
		Provider:       recorder,
		Tools:          tool.NewRuntime(tool.Options{Tools: []tool.Tool{}, Gate: allowAll{}}),
		Model:          "bench/model",
		RetryDelay:     func(int) time.Duration { return time.Millisecond },
		MaxRetries:     0,
		CompactionAuto: boolPtrExt(false),
		Logger:         benchDiscardLogger,
		Telemetry:      rec,
	})
	op := &crashOp{
		tmpl: tmpl.sessionID, stateDir: stateDir, baseDir: baseDir,
		store: store, rt: rt, rec: rec, recording: recorder,
	}
	tb.Cleanup(op.cleanup)
	return op
}

func boolPtrExt(v bool) *bool { return &v }

func (op *crashOp) installFaultTrigger(tb testing.TB, faultType string) {
	tb.Helper()
	var eventType string
	switch faultType {
	case "block-tool-failed":
		eventType = protocol.EventToolFailed
	case "block-exec-interrupted":
		eventType = protocol.EventExecutionInterrupted
	default:
		tb.Fatalf("unknown write fault type %q", faultType)
	}
	// Writer pool has MaxOpenConns(1), so a TEMP TRIGGER on store.DB lives on
	// the exact physical connection used by every state.Store write. Real
	// SQLite RAISE(ABORT) rolls back the whole write transaction.
	q := fmt.Sprintf(`CREATE TEMP TRIGGER bench_fault_write BEFORE INSERT ON events WHEN NEW.type = '%s' BEGIN SELECT RAISE(ABORT, 'bench injected write fault'); END`, eventType)
	if _, err := op.store.DB.ExecContext(context.Background(), q); err != nil {
		tb.Fatalf("create fault trigger: %v", err)
	}
}

func (op *crashOp) cleanup() {
	if op.rt != nil {
		shCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		_ = op.rt.Shutdown(shCtx)
		cancel()
	}
	if op.store != nil {
		_ = op.store.Close()
	}
	if op.baseDir != "" {
		_ = os.RemoveAll(op.baseDir)
	}
}

// measureCleanRecovery runs Recover -> Start -> ResumeSuspended -> terminal on
// a SIGKILL crash clone. Caller owns timer start/stop around this call.
func (op *crashOp) measureCleanRecovery(ctx context.Context) (crashOpResult, error) {
	var res crashOpResult
	rctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	t0 := time.Now()
	if _, err := agent.Recover(rctx, op.store, benchDiscardLogger); err != nil {
		return res, fmt.Errorf("agent.Recover: %w", err)
	}
	res.recoverMS = float64(time.Since(t0).Nanoseconds()) / 1e6

	op.rt.Start(rctx)
	// Subscribe AFTER Recover so reconciliation events from closing the
	// crashed execution are already durable and never mistaken for resume.
	sub := op.store.SubscribeSession(op.tmpl)
	defer sub.Close()

	t1 := time.Now()
	if err := op.rt.ResumeSuspended(rctx); err != nil {
		return res, fmt.Errorf("ResumeSuspended: %w", err)
	}
	for {
		ev, ok := sub.Recv(rctx)
		if !ok {
			return res, errors.New("subscription closed before resumed execution terminal")
		}
		switch ev.Type {
		case protocol.EventExecutionSucceeded:
			res.status = protocol.ExecutionStatusSucceeded
			res.resumeMS = float64(time.Since(t1).Nanoseconds()) / 1e6
			return res, nil
		case protocol.EventExecutionFailed:
			res.status = protocol.ExecutionStatusFailed
			res.resumeMS = float64(time.Since(t1).Nanoseconds()) / 1e6
			return res, errors.New("resumed execution failed")
		case protocol.EventExecutionInterrupted:
			res.status = protocol.ExecutionStatusInterrupted
			res.resumeMS = float64(time.Since(t1).Nanoseconds()) / 1e6
			return res, errors.New("resumed execution interrupted")
		}
	}
}

// measureFaultRecover times only agent.Recover under the installed persistent
// write trigger and returns its error (expected non-nil in fault mode).
func (op *crashOp) measureFaultRecover(ctx context.Context) (float64, error) {
	t0 := time.Now()
	_, err := agent.Recover(ctx, op.store, benchDiscardLogger)
	return float64(time.Since(t0).Nanoseconds()) / 1e6, err
}

// BenchmarkRuntimeCrashMatrix benchmarks crash recovery from real SIGKILL
// states across four persistence boundaries plus deterministic SQLite write
// failures (transaction RAISE(ABORT) rollback) at recovery close boundaries.
func BenchmarkRuntimeCrashMatrix(b *testing.B) {
	boundaries := []string{"streaming", "tool-called", "tool-settled", "after-step"}

	for _, boundary := range boundaries {
		for _, telemetryOn := range []bool{false, true} {
			telName := "telemetry=off"
			if telemetryOn {
				telName = "telemetry=on"
			}
			b.Run("boundary="+boundary+"/sigkill-recover/"+telName, func(b *testing.B) {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
				defer cancel()
				var rec *telemetry.Recorder
				if telemetryOn {
					rec = telemetry.New(telemetry.Options{SpanHandler: func(telemetry.SpanRecord) {}, EnableMetrics: true})
					defer func() { _ = rec.Shutdown(context.Background()) }()
				}
				tmpl := buildCrashTemplate(b, boundary)

				recoverS := make([]float64, b.N)
				resumeS := make([]float64, b.N)
				b.StopTimer()
				b.ResetTimer() // clear pre-loop duration/memstats while staying stopped
				for i := 0; i < b.N; i++ {
					op := prepareCrashOp(b, tmpl, rec)
					b.StartTimer()
					res, err := op.measureCleanRecovery(ctx)
					b.StopTimer()
					op.cleanup()
					if err != nil {
						b.Fatalf("crash recovery op %d (%s): %v", i, boundary, err)
					}
					if res.status != protocol.ExecutionStatusSucceeded {
						b.Fatalf("crash recovery op %d status = %s, want succeeded", i, res.status)
					}
					recoverS[i] = res.recoverMS
					resumeS[i] = res.resumeMS
				}

				rp50, rp95 := percentilePairExt(recoverS)
				mp50, mp95 := percentilePairExt(resumeS)
				b.ReportMetric(rp50, "recover_p50_ms")
				b.ReportMetric(rp95, "recover_p95_ms")
				b.ReportMetric(mp50, "resume_p50_ms")
				b.ReportMetric(mp95, "resume_p95_ms")
			})
		}
	}

	faultCases := []struct {
		boundary  string
		faultType string
	}{
		{"tool-called", "block-tool-failed"},
		{"streaming", "block-exec-interrupted"},
	}
	for _, fc := range faultCases {
		b.Run("write-fault/boundary="+fc.boundary+"/"+fc.faultType, func(b *testing.B) {
			tmpl := buildCrashTemplate(b, fc.boundary)
			durations := make([]float64, b.N)
			faultErrs := 0

			b.StopTimer()
			b.ResetTimer() // clear pre-loop duration/memstats while staying stopped
			for i := 0; i < b.N; i++ {
				op := prepareCrashOp(b, tmpl, nil)
				op.installFaultTrigger(b, fc.faultType)
				b.StartTimer()
				d, recoverErr := op.measureFaultRecover(context.Background())
				b.StopTimer()
				op.cleanup()
				if recoverErr != nil {
					faultErrs++
				}
				durations[i] = d
			}
			if faultErrs != b.N {
				b.Fatalf("write fault failed to abort agent.Recover on %d of %d ops", b.N-faultErrs, b.N)
			}
			p50, p95 := percentilePairExt(durations)
			b.ReportMetric(p50, "recover_fail_p50_ms")
			b.ReportMetric(p95, "recover_fail_p95_ms")
			b.ReportMetric(float64(faultErrs)/float64(b.N), "recover_error_rate")
		})
	}
}
