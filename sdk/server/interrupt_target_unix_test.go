//go:build unix

package server_test

import (
	"context"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

// Generation-mismatch noop must leave BOTH a running turn AND a background job
// untouched, whereas a generation-match targeted Stop cancels both.
func TestTargetedInterruptMismatchPreservesJobsAndMatchCancelsThem(t *testing.T) {
	t.Parallel()

	model := fake.New(
		fake.Step{ToolCalls: []provider.ToolCall{{
			ID:    "provider_call_1",
			Name:  "bash",
			Input: `{"command":"sleep 30","background":true}`,
		}}},
		fake.Step{Deltas: []string{"Started."}},
		fake.Step{Deltas: []string{"Turn two running"}, Hold: func(ctx context.Context) {
			<-ctx.Done()
		}},
	)
	_, client := runtimeServerWithDir(t, t.TempDir(), agent.Options{SuppressMemoryExtraction: true, Provider: model}, shellAllowed())
	workspace := createWorkspace(t, client)
	session := createSession(t, client, workspace.ID, "background job session")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	events := followSession(ctx, t, client, session.ID)
	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "start a long job"}); err != nil {
		t.Fatalf("Prompt turn 1: %v", err)
	}
	_, metadata := jobToolSuccess(t, events)
	jobID := protocol.ID(metadata["jobID"].(string))
	waitFor(t, "turn 1 succeeded while job runs", func() bool {
		cur, ok := latestExecution(t, client, session.ID)
		return ok && cur.Status == protocol.ExecutionStatusSucceeded
	})
	if job, err := client.GetJob(ctx, session.ID, jobID); err != nil || job.Status != protocol.JobStatusRunning {
		t.Fatalf("background job before turn 2 = %+v (err=%v), want running", job, err)
	}

	if _, err := client.Prompt(ctx, session.ID, sdk.PromptRequest{Text: "keep working in turn 2"}); err != nil {
		t.Fatalf("Prompt turn 2: %v", err)
	}
	var turn2 protocol.ExecutionState
	waitFor(t, "turn 2 running", func() bool {
		cur, ok := latestExecution(t, client, session.ID)
		if ok && cur.Status == protocol.ExecutionStatusRunning {
			turn2 = cur
			return true
		}
		return false
	})

	// Targeted mismatch via typed SDK optional parameter:
	if err := client.Interrupt(ctx, session.ID, sdk.WithExpectedExecutionID(protocol.ID("ex_stale_mismatch"))); err != nil {
		t.Fatalf("targeted mismatch SDK Interrupt: %v", err)
	}
	// Give any buggy async job-cancel path a bounded window to misbehave.
	time.Sleep(200 * time.Millisecond)
	if cur, ok := latestExecution(t, client, session.ID); !ok || cur.ID != turn2.ID || cur.Status != protocol.ExecutionStatusRunning {
		t.Fatalf("turn 2 after mismatch Stop = %+v, want still running %s", cur, turn2.ID)
	}
	if job, err := client.GetJob(ctx, session.ID, jobID); err != nil || job.Status != protocol.JobStatusRunning {
		t.Fatalf("background job after mismatch Stop = %+v (err=%v), want still running (noop must not cancel jobs)", job, err)
	}

	// Now targeted MATCH on turn 2's real ID: cancels turn 2 and session jobs.
	if err := client.Interrupt(ctx, session.ID, sdk.WithExpectedExecutionID(turn2.ID)); err != nil {
		t.Fatalf("targeted match SDK Interrupt: %v", err)
	}
	// Observe turn 2's durable execution.interrupted via the event stream rather
	// than LatestExecution.ID: cancelling turn 1's job on match also emits a job
	// completion notification that may start a successor execution once turn 2's
	// prompt is consumed (queue is not needlessly paused).
	sawTurn2Interrupted := false
	waitFor(t, "turn 2 interrupted by targeted match", func() bool {
		for {
			select {
			case env, ok := <-events:
				if !ok {
					return false
				}
				if env.Type != protocol.EventExecutionInterrupted {
					continue
				}
				data := decodeEvent(t, env)
				if data.(*protocol.ExecutionInterruptedData).Reason == protocol.InterruptReasonUser {
					sawTurn2Interrupted = true
				}
			default:
				return sawTurn2Interrupted
			}
		}
	})
	completedJob := waitJobCompleted(t, ctx, client, session.ID, jobID)
	if completedJob.Status != protocol.JobStatusCancelled {
		t.Fatalf("job status after targeted match = %s, want cancelled", completedJob.Status)
	}
}
