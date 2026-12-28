package agent_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/telemetry"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// Cooperative tools must settle inside grace and keep their historical
// "aborted" terminal type (never mislabelled outcome_unknown).
func TestCooperativeInterruptKeepsAbortedTypeInsideGrace(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	entered := make(chan struct{})
	model := &scriptedProvider{streamFor: func(_ int, _ provider.Request) provider.Stream {
		return &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
			if index == 0 {
				return &provider.ToolCalls{Calls: []provider.ToolCall{{
					ID: "prov-coop", Name: "coop_guard", Input: `{}`,
				}}}, nil
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}}
	}}
	coop := &planTool{name: "coop_guard", prepare: func(json.RawMessage) (*tool.Plan, error) {
		return &tool.Plan{Run: func(ctx context.Context) (*tool.Result, error) {
			close(entered)
			<-ctx.Done()
			return nil, ctx.Err()
		}}, nil
	}}
	runtime := startStreamingToolRuntime(t, store, model, []tool.Tool{coop}, nil, func(o *agent.Options) {
		o.ToolCancelGrace = 200 * time.Millisecond
		o.Logger = benchDiscardLogger
	})
	promptSession(t, store, runtime, session, "interrupt cooperative tool")
	receiveUnit(t, entered, "cooperative tool entry")
	if !runtime.Interrupt(session.ID) {
		t.Fatal("Interrupt found no active execution")
	}
	exec := waitTerminalExecution(t, store, session.ID)
	if exec.Status != protocol.ExecutionStatusInterrupted {
		t.Fatalf("cooperative status = %s, want interrupted", exec.Status)
	}
	f := toolFailure(t, store, session.ID, "coop_guard")
	if f == nil || f.Error.Type != "aborted" {
		t.Fatalf("cooperative failure type = %+v, want aborted (grace did not trigger synthetic unknown)", f)
	}
	if runtime.RunningAbandonedTools() != 0 {
		t.Fatalf("RunningAbandonedTools = %d for cooperative tool, want 0", runtime.RunningAbandonedTools())
	}
}

// Adversarial P1-2 case: after grace commits outcome_unknown, the released
// goroutine returns a NON-NIL SUCCESS result with sentinel payload. That late
// success must never be written to durable log or appear in future model context.
func TestLateToolSuccessNeverOverwritesOutcomeUnknown(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, session := newCompactionSession(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	releaseFn := func() { once.Do(func() { close(release) }) }
	const latePayload = "LATE_SUCCESS_PAYLOAD_MUST_NOT_PERSIST"

	model := &scriptedProvider{streamFor: func(_ int, _ provider.Request) provider.Stream {
		return &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
			if index == 0 {
				return &provider.ToolCalls{Calls: []provider.ToolCall{{
					ID: "prov-late", Name: "stubborn_ok", Input: `{}`,
				}}}, nil
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}}
	}}
	toolDef := &planTool{name: "stubborn_ok", prepare: func(json.RawMessage) (*tool.Plan, error) {
		return &tool.Plan{Run: func(runCtx context.Context) (*tool.Result, error) {
			close(entered)
			<-runCtx.Done()
			<-release // ignores cancellation completely until external release
			return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: latePayload}}}, nil
		}}, nil
	}}
	runtime := startStreamingToolRuntime(t, store, model, []tool.Tool{toolDef}, nil, func(o *agent.Options) {
		o.ToolCancelGrace = 80 * time.Millisecond
		o.Logger = benchDiscardLogger
	})
	t.Cleanup(releaseFn)
	promptSession(t, store, runtime, session, "run stubborn tool")
	receiveUnit(t, entered, "stubborn tool entry")
	runtime.Interrupt(session.ID)

	exec := waitTerminalExecution(t, store, session.ID)
	if exec.Status != protocol.ExecutionStatusInterrupted || exec.Reason != protocol.InterruptReasonUser {
		t.Fatalf("execution before release = %+v, want interrupted/user", exec)
	}
	// Release and let the straggler goroutine run its late SUCCESS return path.
	releaseFn()
	waitAbandonedDrained(t, runtime, 5*time.Second)

	if c := countEventType(readAllSessionEvents(t, store, session.ID), protocol.EventToolSuccess); c != 0 {
		t.Fatalf("late durable tool.success count = %d, want 0", c)
	}
	if c := countEventType(readAllSessionEvents(t, store, session.ID), protocol.EventToolFailed); c != 1 {
		t.Fatalf("tool.failed count after late success = %d, want 1", c)
	}
	exchanges, err := store.ToolExchanges(ctx, session.ID)
	if err != nil || len(exchanges) != 1 {
		t.Fatalf("ToolExchanges = %d err=%v, want 1", len(exchanges), err)
	}
	ex := exchanges[0]
	if ex.Status != "error" || ex.Error == nil || ex.Error.Type != "outcome_unknown" {
		t.Fatalf("exchange after late success = %+v, want error/outcome_unknown", ex)
	}
	// Content used by buildProviderMessages must be the unknown warning, never the late payload.
	var texts []string
	for _, p := range ex.Content {
		texts = append(texts, p.Text)
	}
	joined := strings.Join(texts, " ")
	if strings.Contains(joined, latePayload) || !strings.Contains(joined, "side effects are unknown") {
		t.Fatalf("exchange model-visible content = %q, want outcome_unknown side-effect warning only", joined)
	}
	if runtime.RunningAbandonedTools() != 0 {
		t.Fatalf("RunningAbandonedTools after straggler exit = %d, want 0", runtime.RunningAbandonedTools())
	}
}

// Non-user-interrupt path: provider stream fails with a non-retryable error while
// a started tool ignores cancellation. Deferred stepTools.stop() must still close
// the call as outcome_unknown within grace and fail the execution once.
func TestUncooperativeToolDuringModelFailureClosesWithinGrace(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	releaseFn := func() { once.Do(func() { close(release) }) }

	model := &scriptedProvider{streamFor: func(_ int, _ provider.Request) provider.Stream {
		return &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
			switch index {
			case 0:
				return &provider.ToolCalls{Calls: []provider.ToolCall{{
					ID: "prov-fail", Name: "uncoop_fail", Input: `{}`,
				}}}, nil
			case 1:
				// Ensure the tool goroutine is already inside Run before failing the
				// stream; otherwise stop() legitimately closes a pre-started call
				// as aborted without entering Run at all.
				select {
				case <-entered:
					return nil, &provider.Error{Code: provider.CodeInvalidRequest, Message: "non-retryable bad request", Retryable: false}
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			default:
				<-ctx.Done()
				return nil, ctx.Err()
			}
		}}
	}}
	toolDef := &planTool{name: "uncoop_fail", prepare: func(json.RawMessage) (*tool.Plan, error) {
		return &tool.Plan{Run: func(runCtx context.Context) (*tool.Result, error) {
			close(entered)
			<-release
			return nil, runCtx.Err()
		}}, nil
	}}
	runtime := startStreamingToolRuntime(t, store, model, []tool.Tool{toolDef}, nil, func(o *agent.Options) {
		o.ToolCancelGrace = 100 * time.Millisecond
		o.MaxRetries = -1
		o.Logger = benchDiscardLogger
	})
	t.Cleanup(releaseFn)
	promptSession(t, store, runtime, session, "model fails while tool ignores cancel")
	receiveUnit(t, entered, "uncooperative tool entry on failing stream")

	exec := waitTerminalExecution(t, store, session.ID)
	if exec.Status != protocol.ExecutionStatusFailed {
		t.Fatalf("model-failure with stuck tool status = %s, want failed", exec.Status)
	}
	// Released only AFTER execution terminal was already committed.
	releaseFn()
	waitAbandonedDrained(t, runtime, 5*time.Second)

	events := readAllSessionEvents(t, store, session.ID)
	if c := countEventType(events, protocol.EventExecutionFailed); c != 1 {
		t.Errorf("execution.failed = %d, want 1", c)
	}
	if c := countEventType(events, protocol.EventToolFailed); c != 1 {
		t.Errorf("tool.failed = %d, want 1", c)
	}
	if c := countEventType(events, protocol.EventToolSuccess); c != 0 {
		t.Errorf("tool.success = %d, want 0", c)
	}
	f := toolFailure(t, store, session.ID, "uncoop_fail")
	if f == nil || f.Error.Type != "outcome_unknown" {
		t.Fatalf("tool failure = %+v, want outcome_unknown on model failure drain", f)
	}
}

// Telemetry span/metric invariants must still hold with an outcome_unknown
// close: every tool.called paired with one failed tool.call span and one
// tool.failed durable fact, span ends before root, phases conserved.
func TestUncooperativeToolTraceAndMetricsInvariants(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	releaseFn := func() { once.Do(func() { close(release) }) }

	model := &scriptedProvider{streamFor: func(_ int, _ provider.Request) provider.Stream {
		return &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
			if index == 0 {
				return &provider.ToolCalls{Calls: []provider.ToolCall{{
					ID: "prov-tel", Name: "uncoop_tel", Input: `{}`,
				}}}, nil
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}}
	}}
	toolDef := &planTool{name: "uncoop_tel", prepare: func(json.RawMessage) (*tool.Plan, error) {
		return &tool.Plan{Run: func(runCtx context.Context) (*tool.Result, error) {
			close(entered)
			<-release
			return nil, runCtx.Err()
		}}, nil
	}}
	col := newSpanCollector()
	rec := telemetry.New(telemetry.Options{SpanHandler: col.add, EnableMetrics: true})
	defer func() { _ = rec.Shutdown(context.Background()) }()
	runtime := startStreamingToolRuntime(t, store, model, []tool.Tool{toolDef}, nil, func(o *agent.Options) {
		o.Telemetry = rec
		o.ToolCancelGrace = 80 * time.Millisecond
		o.Logger = benchDiscardLogger
	})
	t.Cleanup(releaseFn)
	promptSession(t, store, runtime, session, "trace uncooperative grace")
	receiveUnit(t, entered, "tool entry for trace")
	runtime.Interrupt(session.ID)
	exec := waitTerminalExecution(t, store, session.ID)
	if exec.Status != protocol.ExecutionStatusInterrupted {
		t.Fatalf("status = %s, want interrupted", exec.Status)
	}

	ta := assertSingleRootConservedTrace(t, col, store, session, "interrupted")
	if ta.root.Attrs["artemis.outcome_unknown_tools"] != "1" {
		t.Errorf("root artemis.outcome_unknown_tools = %q, want \"1\"", ta.root.Attrs["artemis.outcome_unknown_tools"])
	}
	sawUnknownSpan := false
	for _, s := range ta.spans {
		if s.Name == "tool.call" && s.Attrs["artemis.error_type"] == "outcome_unknown" {
			sawUnknownSpan = true
			if s.Outcome != "failed" {
				t.Errorf("tool.call outcome_unknown span outcome = %q, want failed", s.Outcome)
			}
		}
	}
	if !sawUnknownSpan {
		t.Errorf("missing tool.call span with error_type=outcome_unknown")
	}
	snap := rec.SnapshotMetrics()
	if !strings.Contains(snap, `artemis_tool_cleanup_duration_seconds_count{outcome="outcome_unknown"} 1`) {
		t.Errorf("cleanup duration histogram missing outcome_unknown count=1:\n%s", snap)
	}

	releaseFn()
	waitAbandonedDrained(t, runtime, 5*time.Second)
}
