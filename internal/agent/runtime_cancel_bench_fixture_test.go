package agent_test

import (
	"context"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/telemetry"
	"github.com/ijkzen/artemis/protocol"
)

// Cancellation benchmark fixtures are verified to reach their real trigger
// state, preserve exactly-once ledgers, and clean up all tools before teardown.
func TestCancellationBenchmarkFixturesSettleExactlyOnce(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{
		"cooperative-tool", "uncooperative-tool", "permission-wait", "shell-process", "ab-switch",
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			for _, telemetryOn := range []bool{false, true} {
				var rec *telemetry.Recorder
				if telemetryOn {
					rec = telemetry.New(telemetry.Options{SpanHandler: func(telemetry.SpanRecord) {}, EnableMetrics: true})
					t.Cleanup(func() { _ = rec.Shutdown(context.Background()) })
				}
				run := prepareCancelBench(t, mode, rec)
				res, err := run.measure()
				if err != nil {
					t.Fatalf("measure(%s, telemetry=%v): %v", mode, telemetryOn, err)
				}
				ctx := context.Background()

				switch mode {
				case "cooperative-tool", "permission-wait", "shell-process":
					exec, err := run.store.LatestExecution(ctx, run.session.ID)
					if err != nil || exec.Status != protocol.ExecutionStatusInterrupted {
						t.Fatalf("execution after measure = %+v err=%v, want interrupted", exec, err)
					}
					if open, err := run.store.OpenToolCalls(ctx, run.session.ID); err != nil || len(open) != 0 {
						t.Fatalf("open tool calls after measure = %v err=%v, want none", open, err)
					}
					events := readAllSessionEvents(t, run.store, run.session.ID)
					if c := countEventType(events, protocol.EventToolFailed); c != 1 {
						t.Errorf("tool.failed count = %d, want 1", c)
					}
					if c := countEventType(events, protocol.EventToolSuccess); c != 0 {
						t.Errorf("tool.success count = %d, want 0", c)
					}
					if mode == "permission-wait" && run.toolRuns.Load() != 0 {
						t.Errorf("permission-blocked tool Run executed %d times, want 0 (never ran before ask reply)", run.toolRuns.Load())
					}
				case "uncooperative-tool":
					// Before releasing Run, current P1-2 behavior keeps execution running.
					exec, err := run.store.LatestExecution(ctx, run.session.ID)
					if err != nil || exec.Status != protocol.ExecutionStatusRunning {
						t.Fatalf("uncooperative before release execution = %+v err=%v, want running (current P1-2)", exec, err)
					}
					run.release()
					run.awaitNextTerminal(t)
					exec, err = run.store.LatestExecution(ctx, run.session.ID)
					if err != nil || exec.Status != protocol.ExecutionStatusInterrupted || exec.Reason != protocol.InterruptReasonUser {
						t.Errorf("after release execution = %+v err=%v, want interrupted/user", exec, err)
					}
					events := readAllSessionEvents(t, run.store, run.session.ID)
					if c := countEventType(events, protocol.EventToolFailed); c != 1 {
						t.Errorf("after release tool.failed count = %d, want 1", c)
					}
					if c := countEventType(events, protocol.EventExecutionInterrupted); c != 1 {
						t.Errorf("after release execution.interrupted count = %d, want 1", c)
					}
				case "ab-switch":
					if !res.orderOK || res.aTerminalMS > res.bStartMS || res.bStartMS > res.bTerminalMS {
						t.Errorf("A->B ordering/timings wrong: orderOK=%v aTerm=%f bStart=%f bTerm=%f", res.orderOK, res.aTerminalMS, res.bStartMS, res.bTerminalMS)
					}
					if got := run.provider.calls.Load(); got != 2 {
						t.Errorf("provider stream calls = %d, want exactly 2 (A and B only)", got)
					}
					events := readAllSessionEvents(t, run.store, run.session.ID)
					if c := countEventType(events, protocol.EventExecutionInterrupted); c != 1 {
						t.Errorf("A interrupted count = %d, want 1", c)
					}
					if c := countEventType(events, protocol.EventExecutionSucceeded); c != 1 {
						t.Errorf("B succeeded count = %d, want 1", c)
					}
				}
				run.cleanup() // idempotent before t.Cleanup
			}
		})
	}
}

func (r *cancelBenchRun) awaitNextTerminal(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		ev, ok := r.sub.Recv(ctx)
		if !ok {
			t.Fatal("subscription closed while waiting for released terminal")
		}
		switch ev.Type {
		case protocol.EventExecutionInterrupted, protocol.EventExecutionSucceeded, protocol.EventExecutionFailed:
			return
		}
	}
}
