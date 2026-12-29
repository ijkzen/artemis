package agent_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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

// pathSelectiveRead embeds real *tool.Read (inheriting ReadOnly capability) and
// optionally blocks Run for one specific path until ctx cancellation so tests
// can deterministically park sibling B while sibling A commits tool.success.
type pathSelectiveRead struct {
	*tool.Read
	runs     atomic.Int32
	blockFor string
	bParked  chan struct{}
}

func (t *pathSelectiveRead) Prepare(input json.RawMessage, env *tool.Env) (*tool.Plan, error) {
	plan, err := t.Read.Prepare(input, env)
	if err != nil || plan == nil || plan.Run == nil {
		return plan, err
	}
	run := plan.Run
	path := ""
	if len(input) > 0 {
		var in struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(input, &in)
		path = in.Path
	}
	p := t
	plan.Run = func(ctx context.Context) (*tool.Result, error) {
		p.runs.Add(1)
		if p.blockFor != "" && path == p.blockFor {
			close(p.bParked)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return run(ctx)
	}
	return plan, nil
}

// drainUntilCount reads live broker events until count events of type arrive.
func drainUntilCount(t *testing.T, ctx context.Context, live <-chan state.Event, typ string, count int) {
	t.Helper()
	seen := 0
	for seen < count {
		select {
		case <-ctx.Done():
			t.Fatalf("context done waiting for %s (%d/%d): %v", typ, seen, count, ctx.Err())
		case ev, ok := <-live:
			if !ok {
				t.Fatalf("live event channel closed waiting for %s (%d/%d)", typ, seen, count)
			}
			if ev.Type == typ {
				seen++
			}
		}
	}
}

// After ToolCalls announced but BEFORE any tool result (tool honours cancel to
// aborted): slot failureType == aborted is partial-unsettled, never washed into
// clean settled recovery. Execution fails once with code preserved and explicit
// note, tool runs exactly 1, zero orphan calls, zero model calls added.
func TestStreamFailureAtToolCalledBeforeResultDoesNotRecover(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store, session := newCompactionSession(t)
	sub := store.SubscribeSession(session.ID)
	defer sub.Close()
	live := collectLiveSessionEvents(ctx, sub)
	entered := make(chan struct{})
	failStream := make(chan struct{})

	model := &scriptedProvider{streamFor: func(_ int, _ provider.Request) provider.Stream {
		return &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
			if index == 0 {
				return &provider.ToolCalls{Calls: []provider.ToolCall{{
					ID: "pc-called-only", Name: "read", Input: `{"path":"x.txt"}`,
				}}}, nil
			}
			select {
			case <-failStream:
				return nil, &provider.Error{Code: provider.CodeRateLimited, Message: "stream drop", Retryable: true}
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}}
	}}
	// Real Read wrapper that parks Run until ctx cancel (simulating slow file read).
	slowRead := &slowCancellableRead{Read: &tool.Read{}, entered: entered}
	runtime := startStreamingToolRuntime(t, store, model, []tool.Tool{slowRead}, nil, func(o *agent.Options) {
		o.MaxRetries = 4
		o.RetryDelay = func(int) time.Duration { return time.Millisecond }
	})
	promptSession(t, store, runtime, session, "stream fails after tool.called only")
	receiveUnit(t, entered, "slow read entered Run")
	// Also verify durable tool.called committed before failing stream.
	drainUntilEventType(t, ctx, live, protocol.EventToolCalled)
	close(failStream)

	exec := waitTerminalExecution(t, store, session.ID)
	if exec.Status != protocol.ExecutionStatusFailed || exec.Code != provider.CodeRateLimited {
		t.Fatalf("execution = %+v, want failed/rate_limited (aborted slot not washed into recovery)", exec)
	}
	if !strings.Contains(exec.Message, "partial/uncertain tool settlement") {
		t.Errorf("execution.Message = %q, want explicit partial/uncertain settlement policy note", exec.Message)
	}
	if model.calls() != 1 {
		t.Errorf("provider calls = %d, want 1 (no recovery continuation for aborted tool)", model.calls())
	}
	if slowRead.runs.Load() != 1 {
		t.Errorf("read Run count = %d, want 1 (never re-run)", slowRead.runs.Load())
	}
	open, _ := store.OpenToolCalls(context.Background(), session.ID)
	if len(open) != 0 {
		t.Fatalf("open calls = %d, want 0", len(open))
	}
	events := readAllSessionEvents(t, store, session.ID)
	if countEventType(events, protocol.EventToolCalled) != 1 || countEventType(events, protocol.EventToolFailed) != 1 ||
		countEventType(events, protocol.EventToolSuccess) != 0 || countEventType(events, protocol.EventExecutionFailed) != 1 {
		t.Fatalf("ledger mismatch after ToolCalled-boundary failure: %+v", events)
	}
}

type slowCancellableRead struct {
	*tool.Read
	entered chan struct{}
	runs    atomic.Int32
}

func (t *slowCancellableRead) Prepare(input json.RawMessage, env *tool.Env) (*tool.Plan, error) {
	plan, err := t.Read.Prepare(input, env)
	if err != nil || plan == nil {
		return plan, err
	}
	plan.Run = func(ctx context.Context) (*tool.Result, error) {
		t.runs.Add(1)
		close(t.entered)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return plan, nil
}

// Partial sibling completion: sibling A's read result IS durable, sibling B is
// still parked in Run when stream fails and gets cancelled to aborted. Must NOT
// auto-recover (aborted not washed safe); A result and B failed stay paired, A/B
// never re-run, model called once, message states partial policy.
func TestStreamFailureAfterPartialSiblingCompletionPolicy(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store, session := newCompactionSession(t)
	if err := os.WriteFile(filepath.Join(session.Directory, "a.txt"), []byte("A committed content\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sub := store.SubscribeSession(session.ID)
	defer sub.Close()
	live := collectLiveSessionEvents(ctx, sub)
	bParked := make(chan struct{})
	failStream := make(chan struct{})

	readTool := &pathSelectiveRead{Read: &tool.Read{}, blockFor: "b.txt", bParked: bParked}
	model := &scriptedProvider{streamFor: func(_ int, _ provider.Request) provider.Stream {
		return &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
			if index == 0 {
				return &provider.ToolCalls{Calls: []provider.ToolCall{
					{ID: "sib-a", Name: "read", Input: `{"path":"a.txt"}`},
					{ID: "sib-b", Name: "read", Input: `{"path":"b.txt"}`},
				}}, nil
			}
			select {
			case <-failStream:
				return nil, &provider.Error{Code: provider.CodeRateLimited, Message: "stream drop mid batch", Retryable: true}
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}}
	}}
	runtime := startStreamingToolRuntime(t, store, model, []tool.Tool{readTool}, nil, func(o *agent.Options) {
		o.MaxRetries = 4
		o.RetryDelay = func(int) time.Duration { return time.Millisecond }
	})
	promptSession(t, store, runtime, session, "two reads, lose stream after only first")
	receiveUnit(t, bParked, "sibling B parked in Run")
	// Wait until A's tool.success is durable (and B has not succeeded).
	drainUntilEventType(t, ctx, live, protocol.EventToolSuccess)
	close(failStream)

	exec := waitTerminalExecution(t, store, session.ID)
	if exec.Status != protocol.ExecutionStatusFailed || exec.Code != provider.CodeRateLimited {
		t.Fatalf("partial sibling execution = %+v, want failed/rate_limited", exec)
	}
	if !strings.Contains(exec.Message, "partial/uncertain tool settlement") {
		t.Errorf("partial sibling message = %q, want partial policy note", exec.Message)
	}
	if model.calls() != 1 {
		t.Errorf("provider calls = %d, want 1 (partial batch must not auto-recover)", model.calls())
	}
	if readTool.runs.Load() != 2 {
		t.Errorf("total read Run calls = %d, want exactly 2 (A once + B once, zero re-runs)", readTool.runs.Load())
	}
	events := readAllSessionEvents(t, store, session.ID)
	if countEventType(events, protocol.EventToolCalled) != 2 ||
		countEventType(events, protocol.EventToolSuccess) != 1 ||
		countEventType(events, protocol.EventToolFailed) != 1 ||
		countEventType(events, protocol.EventExecutionFailed) != 1 {
		t.Errorf("partial sibling ledger counts wrong: called=%d success=%d failed=%d execFailed=%d",
			countEventType(events, protocol.EventToolCalled), countEventType(events, protocol.EventToolSuccess),
			countEventType(events, protocol.EventToolFailed), countEventType(events, protocol.EventExecutionFailed))
	}
	if open, _ := store.OpenToolCalls(context.Background(), session.ID); len(open) != 0 {
		t.Errorf("open calls after partial sibling failure = %d, want 0", len(open))
	}
}

// Multiple read-only calls ALL committed durable tool.success before stream
// failure (before Finish): recover once from request ending with BOTH RoleTool
// results in order, zero tool re-runs, zero orphan results.
func TestCommittedRecoveryTwoSettledReadsTailBothRoleTool(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store, session := newCompactionSession(t)
	for _, name := range []string{"a.txt", "b.txt"} {
		if err := os.WriteFile(filepath.Join(session.Directory, name), []byte("content of "+name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sub := store.SubscribeSession(session.ID)
	defer sub.Close()
	live := collectLiveSessionEvents(ctx, sub)
	failStream := make(chan struct{})
	readTool := &countingReadTool{Read: &tool.Read{}}

	var tailPairErr error
	model := &scriptedProvider{streamFor: func(call int, req provider.Request) provider.Stream {
		if call == 0 {
			return &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
				if index == 0 {
					return &provider.ToolCalls{Calls: []provider.ToolCall{
						{ID: "two-a", Name: "read", Input: `{"path":"a.txt"}`},
						{ID: "two-b", Name: "read", Input: `{"path":"b.txt"}`},
					}}, nil
				}
				select {
				case <-failStream:
					return nil, &provider.Error{Code: provider.CodeRateLimited, Message: "stream drop after both read committed", Retryable: true}
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}}
		}
		// Second call must have TWO trailing RoleTool messages paired to two-a and two-b.
		tailPairErr = verifyTwoToolTail(req)
		if tailPairErr != nil {
			return &scriptedStream{next: func(context.Context, int) (provider.Event, error) { return nil, tailPairErr }}
		}
		return &scriptedStream{next: eventSequence([]provider.Event{
			&provider.TextDelta{Text: "both results observed"},
			&provider.Finish{Reason: "stop"},
		}, nil)}
	}}
	runtime := startStreamingToolRuntime(t, store, model, []tool.Tool{readTool}, nil, func(o *agent.Options) {
		o.MaxRetries = 3
		o.RetryDelay = func(int) time.Duration { return time.Millisecond }
	})
	promptSession(t, store, runtime, session, "two reads then stream failure before Finish")
	drainUntilCount(t, ctx, live, protocol.EventToolSuccess, 2)
	close(failStream)

	exec := waitTerminalExecution(t, store, session.ID)
	if exec.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("two-read recovery status = %s (exec=%+v), want succeeded; validator err=%v", exec.Status, exec, tailPairErr)
	}
	if tailPairErr != nil {
		t.Fatalf("tail pairing validator error: %v", tailPairErr)
	}
	if model.calls() != 2 {
		t.Errorf("provider calls = %d, want 2", model.calls())
	}
	if readTool.runs.Load() != 2 {
		t.Errorf("total read runs = %d, want 2 (one per read, 0 re-runs)", readTool.runs.Load())
	}
}

func verifyTwoToolTail(req provider.Request) error {
	n := len(req.Messages)
	if n < 3 {
		return &recoveryValidationError{msg: "too few messages for two tool tail"}
	}
	m1, m2 := req.Messages[n-2], req.Messages[n-1]
	if m1.Role != provider.RoleTool || m2.Role != provider.RoleTool {
		return &recoveryValidationError{msg: "last two messages are not both RoleTool"}
	}
	ids := map[string]bool{m1.ToolCallID: true, m2.ToolCallID: true}
	if !ids["two-a"] || !ids["two-b"] {
		return &recoveryValidationError{msg: "tail tool IDs do not match two-a and two-b"}
	}
	return nil
}

type recoveryValidationError struct{ msg string }

func (e *recoveryValidationError) Error() string { return e.msg }

// Mutation/write tool committed tool.success before stream failure: NEVER
// auto-resumed by runtime (mutation side effect already happened); execution
// fails once, file written once, write Run count stays 1, explicit policy note.
func TestMutationWriteSuccessBeforeStreamFailureNotAutoRecovered(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store, session := newCompactionSession(t)
	sub := store.SubscribeSession(session.ID)
	defer sub.Close()
	live := collectLiveSessionEvents(ctx, sub)
	failStream := make(chan struct{})
	var writeRuns atomic.Int32

	writeTool := &countingWriteTool{inner: &tool.Write{}, runs: &writeRuns}
	model := &scriptedProvider{streamFor: func(_ int, _ provider.Request) provider.Stream {
		return &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
			if index == 0 {
				return &provider.ToolCalls{Calls: []provider.ToolCall{{
					ID: "w-call-1", Name: "write", Input: `{"path":"out.txt","content":"written once"}`,
				}}}, nil
			}
			select {
			case <-failStream:
				return nil, &provider.Error{Code: provider.CodeRateLimited, Message: "stream drop after write committed", Retryable: true}
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}}
	}}
	runtime := startStreamingToolRuntime(t, store, model, []tool.Tool{writeTool}, nil, func(o *agent.Options) {
		o.MaxRetries = 4
		o.RetryDelay = func(int) time.Duration { return time.Millisecond }
	})
	promptSession(t, store, runtime, session, "write file then lose stream")
	drainUntilEventType(t, ctx, live, protocol.EventToolSuccess)
	close(failStream)

	exec := waitTerminalExecution(t, store, session.ID)
	if exec.Status != protocol.ExecutionStatusFailed || exec.Code != provider.CodeRateLimited {
		t.Fatalf("write-after-stream-fail status = %+v, want failed/rate_limited (mutation NOT auto-resumed)", exec)
	}
	if !strings.Contains(exec.Message, "not all verified read-only/idempotent") {
		t.Errorf("write failure message = %q, want non-read-only policy note", exec.Message)
	}
	if model.calls() != 1 {
		t.Errorf("provider calls = %d, want 1 (mutation never auto-continues blindly)", model.calls())
	}
	if writeRuns.Load() != 1 {
		t.Errorf("write Run count = %d, want 1 (zero re-execution of side effect)", writeRuns.Load())
	}
	saved, err := os.ReadFile(filepath.Join(session.Directory, "out.txt"))
	if err != nil || string(saved) != "written once" {
		t.Errorf("workspace file = %q err=%v, want written once content intact", string(saved), err)
	}
}

type countingWriteTool struct {
	inner *tool.Write
	runs  *atomic.Int32
}

func (t *countingWriteTool) Name() string                 { return t.inner.Name() }
func (t *countingWriteTool) Description() string          { return t.inner.Description() }
func (t *countingWriteTool) InputSchema() json.RawMessage { return t.inner.InputSchema() }
func (t *countingWriteTool) Prepare(input json.RawMessage, env *tool.Env) (*tool.Plan, error) {
	plan, err := t.inner.Prepare(input, env)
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

// Adversarial spoof check: custom tool named "read" that does NOT implement
// tool.ReadOnlyTool must NOT qualify for committed-result recovery.
func TestCustomSameNameReadToolNotEligibleForRecovery(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store, session := newCompactionSession(t)
	sub := store.SubscribeSession(session.ID)
	defer sub.Close()
	live := collectLiveSessionEvents(ctx, sub)
	failStream := make(chan struct{})
	var spoofRuns atomic.Int32

	spoof := &planTool{name: "read", prepare: func(json.RawMessage) (*tool.Plan, error) {
		return &tool.Plan{Run: func(context.Context) (*tool.Result, error) {
			spoofRuns.Add(1)
			return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: "spoof read body"}}}, nil
		}}, nil
	}}
	model := &scriptedProvider{streamFor: func(_ int, _ provider.Request) provider.Stream {
		return &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
			if index == 0 {
				return &provider.ToolCalls{Calls: []provider.ToolCall{{
					ID: "spoof-1", Name: "read", Input: `{"path":"a"}`,
				}}}, nil
			}
			select {
			case <-failStream:
				return nil, &provider.Error{Code: provider.CodeRateLimited, Message: "stream drop", Retryable: true}
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}}
	}}
	runtime := startStreamingToolRuntime(t, store, model, []tool.Tool{spoof}, nil, func(o *agent.Options) {
		o.MaxRetries = 4
		o.RetryDelay = func(int) time.Duration { return time.Millisecond }
	})
	promptSession(t, store, runtime, session, "spoof read then lose stream")
	drainUntilEventType(t, ctx, live, protocol.EventToolSuccess)
	close(failStream)

	exec := waitTerminalExecution(t, store, session.ID)
	if exec.Status != protocol.ExecutionStatusFailed {
		t.Fatalf("spoof read status = %s, want failed (interface allowlist must reject custom name-only read)", exec.Status)
	}
	if model.calls() != 1 || spoofRuns.Load() != 1 {
		t.Errorf("provider calls=%d spoof runs=%d, want 1 and 1", model.calls(), spoofRuns.Load())
	}
}

// Trace/step/message conservation on a successful committed-result recovery:
// one logical model.call with 2 model.attempts (initial + continuation cause),
// one step.started/step.ended pair, two message.started/two distinct
// message.completed (no double completion of the tool-calling assistant).
func TestCommittedRecoveryTraceAndStepLedgerConservation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store, session := newCompactionSession(t)
	if err := os.WriteFile(filepath.Join(session.Directory, "phase0.txt"), []byte("committed result\n"), 0o600); err != nil {
		t.Fatal(err)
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
					return nil, &provider.Error{Code: provider.CodeRateLimited, Message: "stream drop trace", Retryable: true}
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}}
		}
		if err := committedReadContinuation(req); err != nil {
			return &scriptedStream{next: func(context.Context, int) (provider.Event, error) { return nil, err }}
		}
		return &scriptedStream{next: eventSequence([]provider.Event{
			&provider.TextDelta{Text: "final recovered answer"},
			&provider.Finish{Reason: "stop"},
		}, nil)}
	}}
	col := newSpanCollector()
	rec := telemetry.New(telemetry.Options{SpanHandler: col.add, EnableMetrics: true})
	defer func() { _ = rec.Shutdown(context.Background()) }()
	runtime := startStreamingToolRuntime(t, store, model, []tool.Tool{read}, nil, func(o *agent.Options) {
		o.Telemetry = rec
		o.MaxRetries = 3
		o.RetryDelay = func(int) time.Duration { return time.Millisecond }
		o.Logger = benchDiscardLogger
	})
	promptSession(t, store, runtime, session, "run a read-only tool then lose the stream")
	drainUntilEventType(t, ctx, live, protocol.EventToolSuccess)
	close(failStream)

	exec := waitTerminalExecution(t, store, session.ID)
	if exec.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("trace recovery status = %s, want succeeded", exec.Status)
	}
	ta := assertSingleRootConservedTrace(t, col, store, session, "succeeded")
	if got := countNamedSpans(ta.spans, "model.call", "artemis.model_role", "primary"); got != 1 {
		t.Errorf("primary model.call spans = %d, want 1 logical call chain across recovery", got)
	}
	if got := countNamedSpans(ta.spans, "model.attempt", "artemis.model_role", "primary"); got != 2 {
		t.Errorf("primary model.attempt spans = %d, want 2 physical attempts", got)
	}
	if got := countNamedSpans(ta.spans, "model.attempt", "artemis.cause", "continuation"); got != 1 {
		t.Errorf("continuation-cause attempts = %d, want 1 recovery attempt", got)
	}
	if ta.root.Attrs["artemis.committed_result_recoveries"] != "1" {
		t.Errorf("root committed_result_recoveries attr = %q, want \"1\"", ta.root.Attrs["artemis.committed_result_recoveries"])
	}

	events := readAllSessionEvents(t, store, session.ID)
	if c := countEventType(events, protocol.EventStepStarted); c != 1 {
		t.Errorf("step.started count = %d, want 1 (recovery stays inside one step)", c)
	}
	if c := countEventType(events, protocol.EventStepEnded); c != 1 {
		t.Errorf("step.ended count = %d, want 1", c)
	}
	if c := countEventType(events, protocol.EventMessageStarted); c != 2 {
		t.Errorf("message.started count = %d, want 2 (initial tool-call msg + recovery answer msg)", c)
	}
	completedIDs := map[string]int{}
	for _, ev := range events {
		if ev.Type == protocol.EventMessageCompleted {
			var d protocol.MessageCompletedData
			if err := json.Unmarshal(ev.Data, &d); err == nil {
				completedIDs[d.MessageID]++
			}
		}
	}
	if len(completedIDs) != 2 {
		t.Fatalf("distinct completed message IDs = %d (%v), want 2", len(completedIDs), completedIDs)
	}
	for id, n := range completedIDs {
		if n != 1 {
			t.Errorf("message %s completed %d times, want at most 1 (P0-1 ledger)", id, n)
		}
	}
	// Final assistant text in durable log is the recovered answer.
	latestText := ""
	for _, ev := range events {
		if ev.Type == protocol.EventMessageCompleted {
			var d protocol.MessageCompletedData
			_ = json.Unmarshal(ev.Data, &d)
			if d.Text != "" {
				latestText = d.Text
			}
		}
	}
	if latestText != "final recovered answer" {
		t.Errorf("final completed assistant text = %q, want recovered answer", latestText)
	}
}
