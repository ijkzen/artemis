package agent_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/telemetry"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// B1 regression: a bare permission control decline (RejectedError) cancels
// attemptTools.ctx via t.cancel(). The provider stream parked in Next MUST be
// cancelled promptly by that exact cancellation whether telemetry is off or on
// (not left waiting for InactivityTimeout and ending as inactivity).
func TestControlDeclineCancelsStreamIdenticallyWithTelemetryOnAndOff(t *testing.T) {
	t.Parallel()

	runOne := func(enabled bool) (protocol.ExecutionStatus, protocol.InterruptReason, time.Duration, []string, int32) {
		store, session := newCompactionSession(t)
		allowReject := make(chan struct{})
		streamParked := make(chan struct{})
		streamCanceled := make(chan struct{})
		var onceParked sync.Once
		var guardedRuns atomic.Int32

		gate := ctxGate(func(ctx context.Context, req permission.Request) error {
			if req.Tool != "guarded" {
				return nil
			}
			select {
			case <-allowReject:
				return &permission.RejectedError{}
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		model := &scriptedProvider{streamFor: func(_ int, _ provider.Request) provider.Stream {
			return &scriptedStream{next: func(ctx context.Context, index int) (provider.Event, error) {
				if index == 0 {
					return &provider.ToolCalls{Calls: []provider.ToolCall{{
						ID: "p-guard-only", Name: "guarded", Input: `{}`,
					}}}, nil
				}
				onceParked.Do(func() { close(streamParked) })
				<-ctx.Done()
				close(streamCanceled)
				return nil, ctx.Err()
			}}
		}}
		guarded := &planTool{name: "guarded", prepare: func(json.RawMessage) (*tool.Plan, error) {
			return &tool.Plan{
				Checks: []permission.Check{{Action: "guarded", Resource: "item"}},
				Run: func(context.Context) (*tool.Result, error) {
					guardedRuns.Add(1)
					return &tool.Result{}, nil
				},
			}, nil
		}}

		var rec *telemetry.Recorder
		if enabled {
			rec = telemetry.New(telemetry.Options{SpanHandler: func(telemetry.SpanRecord) {}, EnableMetrics: true})
			t.Cleanup(func() { _ = rec.Shutdown(context.Background()) })
		}
		runtime := startStreamingToolRuntime(t, store, model, []tool.Tool{guarded}, gate, func(o *agent.Options) {
			o.Telemetry = rec
			o.Logger = benchDiscardLogger
			// Distinguish prompt control cancel (<ms) from inactivity timeout (2s).
			o.InactivityTimeout = 2 * time.Second
		})
		promptSession(t, store, runtime, session, "run guarded then park stream")
		waitSignal(t, streamParked, "provider stream parked after ToolCalls")

		rejectAt := time.Now()
		close(allowReject)
		waitSignal(t, streamCanceled, "stream canceled by tool control decline")
		cancelLatency := time.Since(rejectAt)

		exec := waitTerminalExecution(t, store, session.ID)
		if open, err := store.OpenToolCalls(context.Background(), session.ID); err != nil || len(open) != 0 {
			t.Fatalf("open tool calls after decline = %v err=%v, want none", open, err)
		}
		events := readAllSessionEvents(t, store, session.ID)
		types := make([]string, 0, len(events))
		for _, e := range events {
			types = append(types, e.Type)
		}
		return exec.Status, exec.Reason, cancelLatency, types, guardedRuns.Load()
	}

	stOff, rOff, latOff, evOff, runsOff := runOne(false)
	stOn, rOn, latOn, evOn, runsOn := runOne(true)

	if stOff != protocol.ExecutionStatusInterrupted || stOn != protocol.ExecutionStatusInterrupted {
		t.Fatalf("status off/on = %s/%s, want both interrupted", stOff, stOn)
	}
	if rOff != protocol.InterruptReasonUser || rOn != protocol.InterruptReasonUser {
		t.Errorf("interrupt reason off/on = %q/%q, want both user (control decline, not inactivity)", rOff, rOn)
	}
	if latOff > time.Second || latOn > time.Second {
		t.Errorf("stream cancel latency off/on = %v/%v, want both well under InactivityTimeout (2s)", latOff, latOn)
	}
	if runsOff != 0 || runsOn != 0 {
		t.Errorf("guarded tool Run executed after permission reject: off=%d on=%d, want 0", runsOff, runsOn)
	}
	if !slices.Equal(evOff, evOn) {
		t.Errorf("durable event type sequence differs on control decline: off=%v on=%v", evOff, evOn)
	}
}

// Panic unwind must not report named-return spans (model.call, context.build,
// compaction summary model.call/model.attempt/compaction) as "succeeded".
func TestTraceSpansDoNotReportSucceededOnPanicUnwind(t *testing.T) {
	t.Parallel()

	t.Run("model stream panic marks model.call and model.attempt failed", func(t *testing.T) {
		t.Parallel()
		store, session := newCompactionSession(t)
		model := &scriptedProvider{streamFor: func(_ int, _ provider.Request) provider.Stream {
			return &scriptedStream{next: func(context.Context, int) (provider.Event, error) {
				panic("stream boom")
			}}
		}}
		col := newSpanCollector()
		rec := telemetry.New(telemetry.Options{SpanHandler: col.add})
		defer func() { _ = rec.Shutdown(context.Background()) }()
		runtime := startStreamingToolRuntime(t, store, model, nil, nil, func(o *agent.Options) {
			o.Telemetry = rec
			o.Logger = benchDiscardLogger
		})
		promptSession(t, store, runtime, session, "panic stream")
		waitTerminalExecution(t, store, session.ID)
		ta := assertSingleRootConservedTrace(t, col, store, session, "failed")
		assertNoSucceededSpanNamed(t, ta.spans, "model.call")
		assertNoSucceededSpanNamed(t, ta.spans, "model.attempt")
	})

	t.Run("SystemPrompt panic marks context.build failed", func(t *testing.T) {
		t.Parallel()
		store, session := newCompactionSession(t)
		p := &scriptedProvider{streamFor: func(int, provider.Request) provider.Stream {
			return textOnlyStream("unused")
		}}
		col := newSpanCollector()
		rec := telemetry.New(telemetry.Options{SpanHandler: col.add})
		defer func() { _ = rec.Shutdown(context.Background()) }()
		runtime := startStreamingToolRuntime(t, store, p, nil, nil, func(o *agent.Options) {
			o.Telemetry = rec
			o.Logger = benchDiscardLogger
			o.SystemPrompt = func(context.Context, agent.TurnRequest) (*agent.TurnContext, error) {
				panic("system prompt panic")
			}
		})
		promptSession(t, store, runtime, session, "panic system prompt")
		waitTerminalExecution(t, store, session.ID)
		ta := assertSingleRootConservedTrace(t, col, store, session, "failed")
		assertNoSucceededSpanNamed(t, ta.spans, "context.build")
		// SystemPrompt runs before runTurn/runStep, so no model.call may open.
		if n := countNamedSpans(ta.spans, "model.call", "", ""); n != 0 {
			t.Errorf("expected 0 model.call spans when SystemPrompt panics before runStep, got %d", n)
		}
	})

	t.Run("compaction summary panic marks compaction and summary call/attempt failed", func(t *testing.T) {
		t.Parallel()
		store, session := newCompactionSession(t)
		seedCompactionTurn(t, store, session.ID, "old question", strings.Repeat("context ", 5_000))
		// Provider call 0 is auto compaction summary; make it panic during Next.
		model := &scriptedProvider{streamFor: func(_ int, _ provider.Request) provider.Stream {
			return &scriptedStream{next: func(context.Context, int) (provider.Event, error) {
				panic("summary stream panic")
			}}
		}}
		col := newSpanCollector()
		rec := telemetry.New(telemetry.Options{SpanHandler: col.add})
		defer func() { _ = rec.Shutdown(context.Background()) }()
		runtime := startStreamingToolRuntime(t, store, model, nil, nil, func(o *agent.Options) {
			o.Telemetry = rec
			o.Logger = benchDiscardLogger
			o.ContextWindow = 5_000
			o.CompactionReserveTokens = 500
			o.CompactionKeepTokens = 100
		})
		promptSession(t, store, runtime, session, "compact then panic in summary")
		waitTerminalExecution(t, store, session.ID)
		ta := assertSingleRootConservedTrace(t, col, store, session, "failed")
		assertNoSucceededSpanNamed(t, ta.spans, "compaction")
		for _, s := range ta.spans {
			if (s.Name == "model.call" || s.Name == "model.attempt") && s.Attrs["artemis.model_role"] == "compaction" && s.Outcome == "succeeded" {
				t.Errorf("compaction summary span %s ended succeeded during panic unwind", s.Name)
			}
		}
	})
}

func assertNoSucceededSpanNamed(t *testing.T, spans []telemetry.SpanRecord, name string) {
	t.Helper()
	found := 0
	for _, s := range spans {
		if s.Name == name {
			found++
			if s.Outcome == "succeeded" {
				t.Errorf("span %s ended with outcome succeeded during failure/panic path: %+v", name, s.Attrs)
			}
		}
	}
	if found == 0 {
		t.Errorf("expected at least one %s span to assert its panic outcome, found none", name)
	}
}

// Terminal event persistence failure must not leave root trace reporting
// succeeded: SQLite trigger aborts execution.succeeded INSERT, execution row
// stays running, root span closes failed with an error code.
func TestRootTraceNotSucceededWhenTerminalAppendFails(t *testing.T) {
	t.Parallel()

	store, session := newCompactionSession(t)
	ctx := context.Background()
	if _, err := store.DB.ExecContext(ctx,
		`CREATE TRIGGER bench_block_exec_succeeded BEFORE INSERT ON events WHEN NEW.type = 'execution.succeeded' BEGIN SELECT RAISE(ABORT, 'injected terminal write failure'); END`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	model := fake.New(fake.Step{Deltas: []string{"try to succeed"}, Finish: "stop"})
	col := newSpanCollector()
	rec := telemetry.New(telemetry.Options{SpanHandler: col.add, EnableMetrics: true})
	defer func() { _ = rec.Shutdown(context.Background()) }()
	runtime := startStreamingToolRuntime(t, store, model, nil, nil, func(o *agent.Options) {
		o.Telemetry = rec
		o.Logger = benchDiscardLogger
	})
	promptSession(t, store, runtime, session, "trigger failed terminal write")

	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	root, err := col.waitAnyRoot(rctx)
	if err != nil {
		t.Fatalf("root span did not close after failed terminal append: %v", err)
	}
	latest, lerr := store.LatestExecution(ctx, session.ID)
	if lerr != nil || latest.Status != protocol.ExecutionStatusRunning {
		t.Fatalf("execution after blocked terminal write = %+v err=%v, want still running (trigger worked)", latest, lerr)
	}
	if root.Outcome == "succeeded" {
		t.Errorf("root span reported succeeded even though durable execution.succeeded failed to commit: %+v", root)
	}
	if root.Outcome != "failed" || root.Attrs["artemis.error_code"] == "" {
		t.Errorf("root outcome/error_code = %q/%q, want failed with non-empty error_code", root.Outcome, root.Attrs["artemis.error_code"])
	}
	events := readAllSessionEvents(t, store, session.ID)
	if c := countEventType(events, protocol.EventExecutionSucceeded); c != 0 {
		t.Errorf("committed execution.succeeded count = %d, want 0", c)
	}
	for _, s := range col.byTrace(root.TraceID) {
		if s.Outcome == "abandoned" {
			t.Errorf("span %s left abandoned at root close", s.Name)
		}
	}
}
