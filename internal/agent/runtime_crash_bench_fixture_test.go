package agent_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// Crash matrix templates are genuine SIGKILL states (open execution + live
// claim on disk) produced by a subprocess killed with Process.Kill, and
// benchmark recovery reaches clean terminal + claim release with ledger
// invariants and committed tool results preserved.
func TestCrashMatrixBenchmarkTemplatesAreRealCrashStatesAndRecover(t *testing.T) {
	t.Parallel()

	for _, boundary := range []string{"streaming", "tool-called", "tool-settled", "after-step"} {
		t.Run(boundary, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			tmpl := buildCrashTemplate(t, boundary)
			op := prepareCrashOp(t, tmpl, nil)

			// Before Recover: crash state must have an open execution AND an
			// unreleased execution claim at resume_attempts == 0 (no graceful
			// shutdown ran in the killed child).
			latest, err := op.store.LatestExecution(ctx, tmpl.sessionID)
			if err != nil || latest.Status != protocol.ExecutionStatusRunning {
				t.Fatalf("pre-recovery execution = %+v err=%v, want running after SIGKILL", latest, err)
			}
			claim, err := op.store.ExecutionClaim(ctx, tmpl.sessionID)
			if err != nil || claim == nil {
				t.Fatalf("pre-recovery claim missing: %+v err=%v, want surviving crash claim", claim, err)
			}
			if claim.ResumeAttempts != 0 {
				t.Errorf("template claim resume_attempts = %d, want 0 on pristine crash template", claim.ResumeAttempts)
			}

			switch boundary {
			case "tool-called":
				open, err := op.store.OpenToolCalls(ctx, tmpl.sessionID)
				if err != nil || len(open) != 1 {
					t.Fatalf("tool-called pre-recovery open tools = %+v err=%v, want 1 open call", open, err)
				}
			case "tool-settled":
				open, err := op.store.OpenToolCalls(ctx, tmpl.sessionID)
				if err != nil || len(open) != 0 {
					t.Fatalf("tool-settled pre-recovery open tools = %+v err=%v, want 0 (tool.success already durable)", open, err)
				}
				ex, err := op.store.ToolExchanges(ctx, tmpl.sessionID)
				if err != nil || !exchangesContainText(ex, "committed tool output") {
					t.Fatalf("tool-settled committed tool output missing pre-recovery: ex=%+v err=%v", ex, err)
				}
			case "after-step":
				events := readAllSessionEvents(t, op.store, tmpl.sessionID)
				if countEventType(events, protocol.EventStepEnded) != 1 || countEventType(events, protocol.EventToolSuccess) != 1 {
					t.Fatalf("after-step pre-recovery expected 1 step.ended and 1 tool.success, got %+v", eventTypeCounts(events))
				}
			case "streaming":
				events := readAllSessionEvents(t, op.store, tmpl.sessionID)
				if countEventType(events, protocol.EventMessageStarted) < 1 {
					t.Fatal("streaming pre-recovery has no durable message.started")
				}
			}

			res, err := op.measureCleanRecovery(ctx)
			if err != nil {
				t.Fatalf("measureCleanRecovery(%s): %v", boundary, err)
			}
			if res.status != protocol.ExecutionStatusSucceeded {
				t.Fatalf("recovery status = %s, want succeeded", res.status)
			}

			// Ledger invariants after recovery:
			// 1. No open tool calls remain.
			// 2. Claim released.
			// 3. Total execution terminals equals total execution.started count
			//    (every opened execution closed exactly once, none doubled).
			if open, err := op.store.OpenToolCalls(ctx, tmpl.sessionID); err != nil || len(open) != 0 {
				t.Errorf("post-recovery open tool calls = %+v err=%v, want none", open, err)
			}
			if _, err := op.store.ExecutionClaim(ctx, tmpl.sessionID); !errors.Is(err, state.ErrNotFound) {
				t.Errorf("post-recovery claim lookup err = %v, want ErrNotFound (claim released)", err)
			}
			events := readAllSessionEvents(t, op.store, tmpl.sessionID)
			started := countEventType(events, protocol.EventExecutionStarted)
			closed := countEventType(events, protocol.EventExecutionSucceeded) +
				countEventType(events, protocol.EventExecutionFailed) +
				countEventType(events, protocol.EventExecutionInterrupted)
			if started != closed || started < 1 {
				t.Errorf("execution started vs terminal counts = %d vs %d, want equal non-zero", started, closed)
			}

			// Content retention at provider boundary: committed tool results
			// from before the crash are replayed paired to recovery model calls.
			switch boundary {
			case "tool-settled":
				if !op.recording.requestHasToolResultText("committed tool output") {
					t.Error("recovery provider never received committed pre-crash tool result text")
				}
			case "after-step":
				if !op.recording.requestHasToolResultText("committed step1 tool output") {
					t.Error("recovery provider never received committed step1 tool result text")
				}
			}
		})
	}
}

func eventTypeCounts(events []state.Event) map[string]int {
	m := map[string]int{}
	for _, e := range events {
		m[e.Type]++
	}
	return m
}

func exchangesContainText(ex []state.ToolExchange, needle string) bool {
	for _, e := range ex {
		for _, part := range e.Content {
			if strings.Contains(part.Text, needle) {
				return true
			}
		}
	}
	return false
}

// Write-fault triggers abort the write transaction: agent.Recover returns an
// error and leaves the crashed execution open, its claim held, and zero partial
// blocked events committed.
func TestCrashMatrixWriteFaultRollsBackAtomically(t *testing.T) {
	t.Parallel()

	cases := []struct {
		boundary string
		fault    string
		evType   string
	}{
		{"tool-called", "block-tool-failed", protocol.EventToolFailed},
		{"streaming", "block-exec-interrupted", protocol.EventExecutionInterrupted},
	}
	for _, tc := range cases {
		t.Run(tc.fault, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			tmpl := buildCrashTemplate(t, tc.boundary)
			op := prepareCrashOp(t, tmpl, nil)
			op.installFaultTrigger(t, tc.fault)

			d, recoverErr := op.measureFaultRecover(ctx)
			if recoverErr == nil {
				t.Fatal("agent.Recover under blocking write trigger returned nil error, want write fault error")
			}
			if d < 0 {
				t.Error("negative recover attempt duration")
			}

			events := readAllSessionEvents(t, op.store, tmpl.sessionID)
			if c := countEventType(events, tc.evType); c != 0 {
				t.Errorf("blocked event type %s committed %d times despite RAISE(ABORT) rollback", tc.evType, c)
			}
			exec, err := op.store.LatestExecution(ctx, tmpl.sessionID)
			if err != nil || exec.Status != protocol.ExecutionStatusRunning {
				t.Errorf("after failed recover execution = %+v err=%v, want still running (no partial terminal)", exec, err)
			}
			if _, err := op.store.ExecutionClaim(ctx, tmpl.sessionID); err != nil {
				t.Errorf("after failed recover claim missing (partial claim release? %v)", err)
			}
			if tc.fault == "block-tool-failed" {
				if open, err := op.store.OpenToolCalls(ctx, tmpl.sessionID); err != nil || len(open) != 1 {
					t.Errorf("after failed recover open tools = %+v err=%v, want still 1 open call", open, err)
				}
			}
		})
	}
}
