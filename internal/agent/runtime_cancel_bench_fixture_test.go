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
					// P1-2: measure() already waited for bounded terminal BEFORE release.
					exec, err := run.store.LatestExecution(ctx, run.session.ID)
					if err != nil || exec.Status != protocol.ExecutionStatusInterrupted || exec.Reason != protocol.InterruptReasonUser {
						t.Fatalf("uncooperative before release execution = %+v err=%v, want interrupted/user before release", exec, err)
					}
					if res.execTerminalMS <= 0 || res.execTerminalMS > 2000 {
						t.Errorf("uncooperative exec_terminal_ms = %.3f, want >0 and well under 2s", res.execTerminalMS)
					}
					if open, err := run.store.OpenToolCalls(ctx, run.session.ID); err != nil || len(open) != 0 {
						t.Fatalf("uncooperative open tools before release = %v err=%v, want none", open, err)
					}
					if run.rt.RunningAbandonedTools() != 1 {
						t.Errorf("RunningAbandonedTools before release = %d, want 1 straggler tracked", run.rt.RunningAbandonedTools())
					}
					failure := toolFailure(t, run.store, run.session.ID, "uncoop_cancel")
					if failure == nil || failure.Error.Type != "outcome_unknown" {
						t.Fatalf("uncooperative tool failure = %+v, want outcome_unknown", failure)
					}
					run.release()
					waitAbandonedDrained(t, run.rt, 5*time.Second)
					events := readAllSessionEvents(t, run.store, run.session.ID)
					if c := countEventType(events, protocol.EventToolFailed); c != 1 {
						t.Errorf("after release tool.failed count = %d, want 1 (no late duplicate)", c)
					}
					if c := countEventType(events, protocol.EventToolSuccess); c != 0 {
						t.Errorf("after release tool.success count = %d, want 0", c)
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

// waitAbandonedDrained waits until Runtime's live abandoned-straggler gauge
// reaches want (bounded timer-select, no sleep polling), then returns. Used by
// tests after releasing uncooperative fixture tools so goroutine cleanup is
// deterministic before test end.
func waitAbandonedDrained(t *testing.T, rt interface{ RunningAbandonedTools() int64 }, timeout time.Duration) {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	ticker := time.NewTicker(2 * time.Millisecond)
	defer ticker.Stop()
	for {
		if rt.RunningAbandonedTools() == 0 {
			return
		}
		select {
		case <-ticker.C:
		case <-timer.C:
			t.Fatalf("timed out after %v waiting for RunningAbandonedTools to drain (still %d)", timeout, rt.RunningAbandonedTools())
		}
	}
}
