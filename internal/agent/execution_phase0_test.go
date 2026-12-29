package agent_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// countingReadTool keeps the concrete built-in Read (including any future
// capability methods) while counting actual Run calls through the public Tool
// seam.
type countingReadTool struct {
	*tool.Read
	runs atomic.Int32
}

func (t *countingReadTool) Prepare(input json.RawMessage, env *tool.Env) (*tool.Plan, error) {
	plan, err := t.Read.Prepare(input, env)
	if err != nil || plan == nil || plan.Run == nil {
		return plan, err
	}
	run := plan.Run
	plan.Run = func(ctx context.Context) (*tool.Result, error) {
		t.runs.Add(1)
		return run(ctx)
	}
	return plan, nil
}

// committedReadContinuation makes the recovery response conditional on the
// exact durable assistant-call/tool-result pair being replayed at the tail.
func committedReadContinuation(req provider.Request) error {
	if len(req.Messages) < 3 {
		return fmt.Errorf("continuation has %d messages, want user + assistant call + tool result", len(req.Messages))
	}
	if first := req.Messages[0]; first.Role != provider.RoleUser || first.Text != "run a read-only tool then lose the stream" {
		return fmt.Errorf("continuation lost the original user message: %+v", first)
	}
	assistant := req.Messages[len(req.Messages)-2]
	if assistant.Role != provider.RoleAssistant || len(assistant.ToolCalls) != 1 {
		return fmt.Errorf("continuation penultimate message = %+v, want one assistant tool call", assistant)
	}
	call := assistant.ToolCalls[0]
	if call.ID != "provider-call-committed" || call.Name != "read" || call.Input != `{"path":"phase0.txt"}` {
		return fmt.Errorf("continuation tool call = %+v, want the committed read call", call)
	}
	result := req.Messages[len(req.Messages)-1]
	if result.Role != provider.RoleTool || result.ToolCallID != call.ID || !strings.Contains(result.Text, "committed result") {
		return fmt.Errorf("continuation tool result = %+v, want the committed read result", result)
	}
	return nil
}

// Fixture self-check: the recovery provider must reject a request that drops or
// mis-pairs the committed result, otherwise a future continuation assertion
// would pass even with incorrect conversation reconstruction.
func TestCommittedReadContinuationRejectsUnpairedRecoveryRequest(t *testing.T) {
	t.Parallel()

	valid := func() provider.Request {
		return provider.Request{Messages: []provider.Message{
			{Role: provider.RoleUser, Text: "run a read-only tool then lose the stream"},
			{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{
				ID: "provider-call-committed", Name: "read", Input: `{"path":"phase0.txt"}`,
			}}},
			{Role: provider.RoleTool, ToolCallID: "provider-call-committed", Text: "1\tcommitted result"},
		}}
	}
	if err := committedReadContinuation(valid()); err != nil {
		t.Fatalf("valid committed continuation rejected: %v", err)
	}
	missingResult := valid()
	missingResult.Messages = missingResult.Messages[:2]
	wrongResultID := valid()
	wrongResultID.Messages[2].ToolCallID = "another-call"
	for name, req := range map[string]provider.Request{
		"missing result":  missingResult,
		"wrong result ID": wrongResultID,
	} {
		if err := committedReadContinuation(req); err == nil {
			t.Errorf("%s: continuation validator accepted an unpaired request", name)
		}
	}
}

// P1-2 target contract (formerly Phase 0 characterization of unbounded wait):
// Interrupt cancels an uncooperative tool and, once ToolCancelGrace expires
// while Run is STILL blocked, the execution commits execution.interrupted(user)
// and pairs the call with exactly one durable tool.failed(outcome_unknown)
// BEFORE Run returns. The goroutine remains tracked in RunningAbandonedTools,
// and after release its late result must never write a second terminal.
func TestInterruptUncooperativeToolSettlesBoundedUnknownBeforeRunReturn(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, session := newCompactionSession(t)
	entered := make(chan struct{})
	cancelled := make(chan struct{})
	release := make(chan struct{})
	runExited := make(chan struct{})
	var releaseOnce sync.Once
	releaseTool := func() { releaseOnce.Do(func() { close(release) }) }

	const grace = 120 * time.Millisecond
	model := &scriptedProvider{streamFor: func(_ int, _ provider.Request) provider.Stream {
		return &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
			if index == 0 {
				return &provider.ToolCalls{Calls: []provider.ToolCall{{
					ID: "provider-call-uncooperative", Name: "uncooperative", Input: `{}`,
				}}}, nil
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}}
	}}
	uncooperative := &planTool{name: "uncooperative", prepare: func(json.RawMessage) (*tool.Plan, error) {
		return &tool.Plan{Run: func(ctx context.Context) (*tool.Result, error) {
			close(entered)
			<-ctx.Done()
			close(cancelled)
			<-release
			close(runExited)
			return nil, ctx.Err()
		}}, nil
	}}
	runtime := startStreamingToolRuntime(t, store, model, []tool.Tool{uncooperative}, nil, func(o *agent.Options) {
		o.ToolCancelGrace = grace
	})
	// Registered after the runtime cleanup so a failing assertion cannot leave
	// Shutdown waiting forever on the deliberately uncooperative fixture.
	t.Cleanup(releaseTool)
	promptSession(t, store, runtime, session, "stop an uncooperative tool")
	receiveUnit(t, entered, "uncooperative tool entry")

	sub := store.SubscribeSession(session.ID)
	defer sub.Close()
	t0 := time.Now()
	if !runtime.Interrupt(session.ID) {
		t.Fatal("Interrupt reported no active execution")
	}
	receiveUnit(t, cancelled, "uncooperative tool cancellation")

	// Event-driven wait on durable execution.interrupted (no sleep polling).
	rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	sawInterrupted := false
	for !sawInterrupted {
		ev, ok := sub.Recv(rctx)
		if !ok {
			t.Fatalf("subscription closed/timeout before execution.interrupted while Run still blocked: %v", rctx.Err())
		}
		if ev.Type == protocol.EventExecutionInterrupted {
			sawInterrupted = true
		}
	}
	elapsed := time.Since(t0)

	// Run must STILL be blocked on release when execution terminal commits.
	select {
	case <-runExited:
		t.Fatal("execution terminated only after uncooperative Run returned (unbounded wait still present)")
	default:
	}
	if elapsed > 1500*time.Millisecond {
		t.Errorf("execution terminal after Interrupt took %v, want bounded well under grace+1s safety", elapsed)
	}

	execution, err := store.LatestExecution(ctx, session.ID)
	if err != nil {
		t.Fatalf("LatestExecution before tool return: %v", err)
	}
	if execution.Status != protocol.ExecutionStatusInterrupted || execution.Reason != protocol.InterruptReasonUser {
		t.Fatalf("execution before tool return = %+v, want interrupted/user", execution)
	}
	open, err := store.OpenToolCalls(ctx, session.ID)
	if err != nil || len(open) != 0 {
		t.Fatalf("open calls before tool return = %+v, %v; want none (closed as outcome_unknown)", open, err)
	}
	if got := runtime.RunningAbandonedTools(); got != 1 {
		t.Fatalf("RunningAbandonedTools before release = %d, want 1 (straggler goroutine must be tracked)", got)
	}

	events := readAllSessionEvents(t, store, session.ID)
	if count := countEventType(events, protocol.EventExecutionInterrupted); count != 1 {
		t.Errorf("execution.interrupted count = %d, want exactly one", count)
	}
	if count := countEventType(events, protocol.EventToolFailed); count != 1 {
		t.Errorf("tool.failed count = %d, want exactly one", count)
	}
	failure := toolFailure(t, store, session.ID, "uncooperative")
	if failure == nil || failure.Error.Type != "outcome_unknown" {
		t.Fatalf("uncooperative tool failure = %+v, want error.type outcome_unknown (never plain aborted)", failure)
	}
	for _, eventType := range []string{
		protocol.EventToolSuccess,
		protocol.EventExecutionSucceeded,
		protocol.EventExecutionFailed,
	} {
		if count := countEventType(events, eventType); count != 0 {
			t.Errorf("%s count = %d, want none", eventType, count)
		}
	}

	// Now release Run: goroutine exits and its late result is discarded.
	releaseTool()
	select {
	case <-runExited:
	case <-time.After(5 * time.Second):
		t.Fatal("released tool Run did not return")
	}
	waitAbandonedDrained(t, runtime, 5*time.Second)

	eventsAfter := readAllSessionEvents(t, store, session.ID)
	if c := countEventType(eventsAfter, protocol.EventToolFailed); c != 1 {
		t.Errorf("tool.failed after late return = %d, want STILL 1", c)
	}
	if c := countEventType(eventsAfter, protocol.EventToolSuccess); c != 0 {
		t.Errorf("tool.success after late return = %d, want STILL 0", c)
	}
	exchanges, err := store.ToolExchanges(ctx, session.ID)
	if err != nil || len(exchanges) != 1 || exchanges[0].Status != "error" ||
		exchanges[0].Error == nil || exchanges[0].Error.Type != "outcome_unknown" {
		t.Fatalf("ToolExchanges replay after late return = %+v err=%v, want single error/outcome_unknown", exchanges, err)
	}
}

// P1-3 target contract (flipped from Phase 0 characterization):
// retryable stream failure strictly AFTER a read-only tool's tool.success is
// durable resumes from the committed tool result in a second provider call
// (tail is RoleTool result, no synthetic user nudge) and succeeds WITHOUT
// re-running the old read tool (read runs stay 1, runtime re-runs stay 0).
func TestRetryableStreamFailureAfterCommittedToolResultRecovers(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store, session := newCompactionSession(t)
	if err := os.WriteFile(filepath.Join(session.Directory, "phase0.txt"), []byte("committed result\n"), 0o600); err != nil {
		t.Fatalf("write read fixture: %v", err)
	}
	sub := store.SubscribeSession(session.ID)
	defer sub.Close()
	live := collectLiveSessionEvents(ctx, sub)
	failStream := make(chan struct{})
	read := &countingReadTool{Read: &tool.Read{}}

	model := &scriptedProvider{streamFor: func(call int, req provider.Request) provider.Stream {
		if call == 0 {
			return &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
				if index == 0 {
					return &provider.ToolCalls{Calls: []provider.ToolCall{{
						ID: "provider-call-committed", Name: "read", Input: `{"path":"phase0.txt"}`,
					}}}, nil
				}
				select {
				case <-failStream:
					return nil, &provider.Error{Code: provider.CodeRateLimited, Message: "stream interrupted", Retryable: true}
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}}
		}
		// A continuation that drops or mis-pairs the committed result receives an
		// error instead of the recovery response.
		if err := committedReadContinuation(req); err != nil {
			return &scriptedStream{next: func(context.Context, int) (provider.Event, error) {
				return nil, err
			}}
		}
		return &scriptedStream{next: eventSequence([]provider.Event{
			&provider.TextDelta{Text: "recovered from the committed tool result"},
			&provider.Finish{Reason: "stop"},
		}, nil)}
	}}
	runtime := startStreamingToolRuntime(t, store, model, []tool.Tool{read}, nil, func(o *agent.Options) {
		o.MaxRetries = 4
		o.RetryDelay = func(int) time.Duration { return time.Millisecond }
	})
	promptSession(t, store, runtime, session, "run a read-only tool then lose the stream")

	// Waiting for the live durable success event, rather than merely Run's
	// return, makes the injected failure strictly follow the committed result.
	drainUntilEventType(t, ctx, live, protocol.EventToolSuccess)
	close(failStream)
	execution := waitTerminalExecution(t, store, session.ID)
	if execution.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("execution = %+v, want succeeded after committed-result recovery", execution)
	}
	if calls := model.calls(); calls != 2 {
		t.Errorf("provider calls = %d, want exactly 2 (initial + one recovery continuation)", calls)
	}
	if runs := read.runs.Load(); runs != 1 {
		t.Errorf("read tool runs = %d, want exactly 1 (runtime re-ran old tool = %d must be 0)", runs, runs-1)
	}
	open, err := store.OpenToolCalls(ctx, session.ID)
	if err != nil || len(open) != 0 {
		t.Fatalf("open calls = %+v, %v; want none (committed result stayed paired)", open, err)
	}
	events := readAllSessionEvents(t, store, session.ID)
	for _, eventType := range []string{protocol.EventToolCalled, protocol.EventToolSuccess, protocol.EventExecutionSucceeded} {
		if count := countEventType(events, eventType); count != 1 {
			t.Errorf("%s count = %d, want exactly one", eventType, count)
		}
	}
	for _, eventType := range []string{protocol.EventToolFailed, protocol.EventExecutionFailed, protocol.EventExecutionInterrupted} {
		if count := countEventType(events, eventType); count != 0 {
			t.Errorf("%s count = %d, want none", eventType, count)
		}
	}
}
