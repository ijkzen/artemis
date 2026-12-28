package agent_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/fake"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/telemetry"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// spanCollector records synchronous SpanHandler deliveries. Because agent
// closes child spans before the execution root span, observing the root span
// implies all of that execution's spans have already been delivered.
type spanCollector struct {
	mu       sync.Mutex
	spans    []telemetry.SpanRecord
	roots    map[string]telemetry.SpanRecord
	dupRoots map[string]int
	ready    map[string]chan struct{}
	rootCh   chan telemetry.SpanRecord
}

func newSpanCollector() *spanCollector {
	return &spanCollector{
		roots:    make(map[string]telemetry.SpanRecord),
		dupRoots: make(map[string]int),
		ready:    make(map[string]chan struct{}),
		rootCh:   make(chan telemetry.SpanRecord, 32),
	}
}

func (c *spanCollector) add(rec telemetry.SpanRecord) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.spans = append(c.spans, rec)
	if rec.Name != "invoke_agent" || rec.ExecutionID == "" {
		return
	}
	if _, exists := c.roots[rec.ExecutionID]; exists {
		c.dupRoots[rec.ExecutionID]++
	}
	c.roots[rec.ExecutionID] = rec
	ch, ok := c.ready[rec.ExecutionID]
	if !ok {
		ch = make(chan struct{})
		c.ready[rec.ExecutionID] = ch
	}
	select {
	case <-ch:
	default:
		close(ch)
	}
	select {
	case c.rootCh <- rec:
	default:
	}
}

func (c *spanCollector) waitAnyRoot(ctx context.Context) (telemetry.SpanRecord, error) {
	select {
	case r := <-c.rootCh:
		return r, nil
	case <-ctx.Done():
		return telemetry.SpanRecord{}, ctx.Err()
	}
}

func (c *spanCollector) waitRoot(ctx context.Context, executionID string) (telemetry.SpanRecord, error) {
	c.mu.Lock()
	if root, ok := c.roots[executionID]; ok {
		c.mu.Unlock()
		return root, nil
	}
	ch, ok := c.ready[executionID]
	if !ok {
		ch = make(chan struct{})
		c.ready[executionID] = ch
	}
	c.mu.Unlock()

	select {
	case <-ch:
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.roots[executionID], nil
	case <-ctx.Done():
		return telemetry.SpanRecord{}, ctx.Err()
	}
}

func (c *spanCollector) byTrace(traceID string) []telemetry.SpanRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []telemetry.SpanRecord
	for _, s := range c.spans {
		if s.TraceID == traceID {
			out = append(out, s)
		}
	}
	return out
}

// kindCountingProvider counts physical Provider.Stream calls independently by
// HTTPHookScope.Kind so span attempt counts are checked against ground truth
// rather than against themselves.
type kindCountingProvider struct {
	inner  provider.Provider
	mu     sync.Mutex
	byKind map[string]int
}

func (p *kindCountingProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	p.mu.Lock()
	if p.byKind == nil {
		p.byKind = make(map[string]int)
	}
	if scope, ok := provider.HTTPHookScopeFromContext(ctx); ok {
		p.byKind[scope.Kind]++
	} else {
		p.byKind["unknown"]++
	}
	p.mu.Unlock()
	return p.inner.Stream(ctx, req)
}

func (p *kindCountingProvider) count(kind string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.byKind[kind]
}

type traceAssertion struct {
	root  telemetry.SpanRecord
	spans []telemetry.SpanRecord
}

func assertSingleRootConservedTrace(t *testing.T, col *spanCollector, store *state.Store, session *state.Session, wantOutcome string) traceAssertion {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	exec, err := store.LatestExecution(ctx, session.ID)
	if err != nil {
		t.Fatalf("LatestExecution: %v", err)
	}
	root, err := col.waitRoot(ctx, exec.ID)
	if err != nil {
		t.Fatalf("root span for execution %s not delivered before timeout: %v", exec.ID, err)
	}

	traceSpans := col.byTrace(root.TraceID)
	ids := make(map[string]bool, len(traceSpans))
	rootCount := 0
	for _, s := range traceSpans {
		ids[s.SpanID] = true
		if s.ExecutionID != exec.ID {
			t.Errorf("span %s has SpanRecord.ExecutionID=%q, want claimed execution ID %q", s.Name, s.ExecutionID, exec.ID)
		}
		if s.Name == "invoke_agent" {
			rootCount++
		}
	}
	if rootCount != 1 || root.ParentSpanID != "" {
		t.Fatalf("trace %s root count=%d parentSpanID=%q, want exactly one root with empty parent", root.TraceID, rootCount, root.ParentSpanID)
	}
	if root.Outcome != wantOutcome {
		t.Errorf("root outcome = %q, want %q", root.Outcome, wantOutcome)
	}

	var modelCalls, modelAttempts, toolSpans, toolOK, toolFail int
	callSpanIDs := map[string]bool{}
	toolCallIDs := []string{}
	for _, s := range traceSpans {
		if s.DurationNs < 0 {
			t.Errorf("span %s has negative duration %d", s.Name, s.DurationNs)
		}
		if s.SpanID != root.SpanID {
			if !ids[s.ParentSpanID] {
				t.Errorf("span %s has dangling parentSpanID %q", s.Name, s.ParentSpanID)
			}
			if s.DurationNs > root.DurationNs {
				t.Errorf("child span %s duration %d exceeds root duration %d (child closed after root?)", s.Name, s.DurationNs, root.DurationNs)
			}
		}
		if s.ExecutionID != "" && s.ExecutionID != exec.ID {
			t.Errorf("span %s has execution ID %q, want %q", s.Name, s.ExecutionID, exec.ID)
		}
		switch s.Name {
		case "model.call":
			if s.Attrs["artemis.model_role"] == "primary" {
				modelCalls++
				callSpanIDs[s.SpanID] = true
			}
		case "model.attempt":
			if s.Attrs["artemis.model_role"] == "primary" {
				modelAttempts++
			}
		case "tool.call":
			toolSpans++
			if s.ParentSpanID != root.SpanID {
				t.Errorf("tool.call parent = %q, want execution root %q (sibling of model.call)", s.ParentSpanID, root.SpanID)
			}
			if _, ok := s.Attrs["artemis.prepare_ms"]; !ok {
				t.Errorf("tool.call span missing prepare_ms stage attr")
			}
			switch s.Outcome {
			case "succeeded":
				toolOK++
			case "failed":
				toolFail++
			default:
				t.Errorf("tool.call outcome = %q, want succeeded/failed", s.Outcome)
			}
			toolCallIDs = append(toolCallIDs, s.Attrs["artemis.tool_call_id"])
		}
	}
	for _, s := range traceSpans {
		if s.Name == "model.attempt" && s.Attrs["artemis.model_role"] == "primary" && !callSpanIDs[s.ParentSpanID] {
			t.Errorf("model.attempt parent %q is not a primary model.call span", s.ParentSpanID)
		}
	}

	// Tool ledger pairing: tool.call span outcomes reconcile exactly with
	// durable session.tool.success / session.tool.failed facts.
	events := readAllSessionEvents(t, store, session.ID)
	durToolOK := countEventType(events, protocol.EventToolSuccess)
	durToolFail := countEventType(events, protocol.EventToolFailed)
	durToolCalled := countEventType(events, protocol.EventToolCalled)
	if toolSpans != durToolCalled || toolOK != durToolOK || toolFail != durToolFail {
		t.Errorf("tool spans/calls counts = spans:%d ok:%d fail:%d, durable called:%d success:%d failed:%d",
			toolSpans, toolOK, toolFail, durToolCalled, durToolOK, durToolFail)
	}
	durCallIDs := map[string]bool{}
	for _, ev := range events {
		if ev.Type == protocol.EventToolCalled {
			var d protocol.ToolCalledData
			if err := json.Unmarshal(ev.Data, &d); err == nil {
				durCallIDs[d.ToolCallID] = true
			}
		}
	}
	for _, id := range toolCallIDs {
		if !durCallIDs[id] {
			t.Errorf("tool.call span ID %q not found among durable tool.called IDs", id)
		}
	}

	// Timing conservation in integer milliseconds, all non-negative.
	rootMs := attrInt(t, root, "artemis.total_ms")
	for _, key := range []string{
		"artemis.queue_ms", "artemis.context_build_ms", "artemis.compaction_ms",
		"artemis.model_ms", "artemis.tool_ms", "artemis.retry_backoff_ms", "artemis.unaccounted_ms",
	} {
		if attrInt(t, root, key) < 0 {
			t.Errorf("%s = %d, want >= 0", key, attrInt(t, root, key))
		}
	}
	sevenSum := attrInt(t, root, "artemis.queue_ms") + attrInt(t, root, "artemis.context_build_ms") +
		attrInt(t, root, "artemis.compaction_ms") + attrInt(t, root, "artemis.model_ms") +
		attrInt(t, root, "artemis.tool_ms") + attrInt(t, root, "artemis.retry_backoff_ms") +
		attrInt(t, root, "artemis.unaccounted_ms")
	if sevenSum != rootMs {
		t.Errorf("timing buckets sum = %d, want total_ms %d (root attrs %v)", sevenSum, rootMs, root.Attrs)
	}

	if modelCalls != 0 {
		// Identity holds per execution: attempts partition into initial/retry/
		// continuation/repetition_resend/overflow_compaction.
		causes := map[string]int{"initial": 0, "retry": 0, "continuation": 0, "repetition_resend": 0, "overflow_compaction": 0}
		totalPrimaryAttempts := 0
		attemptSpanCount := 0
		for _, s := range traceSpans {
			if s.Name == "model.attempt" && s.Attrs["artemis.model_role"] == "primary" {
				attemptSpanCount++
				c := s.Attrs["artemis.cause"]
				if _, known := causes[c]; !known {
					t.Errorf("unexpected primary attempt cause %q", c)
				}
				causes[c]++
				totalPrimaryAttempts++
			}
		}
		if totalPrimaryAttempts != modelAttempts {
			t.Fatalf("counted %d primary attempts vs %d", totalPrimaryAttempts, modelAttempts)
		}
		expected := modelCallsWithAttempts(traceSpans) + causes["retry"] + causes["continuation"] + causes["repetition_resend"] + causes["overflow_compaction"]
		if modelAttempts != expected {
			t.Errorf("attempt identity failed: modelAttempts=%d, want modelCalls(attempts>0)+retry+cont+rep+overflow = %d", modelAttempts, expected)
		}
	}

	if dup := col.dupRoots[exec.ID]; dup != 0 {
		t.Errorf("execution %s emitted %d duplicate root spans", exec.ID, dup)
	}
	return traceAssertion{root: root, spans: traceSpans}
}

func modelCallsWithAttempts(spans []telemetry.SpanRecord) int {
	n := 0
	for _, s := range spans {
		if s.Name == "model.call" && s.Attrs["artemis.model_role"] == "primary" && s.Attrs["artemis.attempts"] != "0" {
			n++
		}
	}
	return n
}

func attrInt(t *testing.T, rec telemetry.SpanRecord, key string) int64 {
	t.Helper()
	raw, ok := rec.Attrs[key]
	if !ok {
		t.Fatalf("span %s missing numeric attr %q (attrs=%v)", rec.Name, key, rec.Attrs)
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		t.Fatalf("attr %q = %q not int64: %v", key, raw, err)
	}
	return v
}

func countPrimaryCause(spans []telemetry.SpanRecord, cause string) int {
	n := 0
	for _, s := range spans {
		if s.Name == "model.attempt" && s.Attrs["artemis.model_role"] == "primary" && s.Attrs["artemis.cause"] == cause {
			n++
		}
	}
	return n
}

// Every terminal execution — success, tool multi-step, retry, continuation,
// interrupt, and panic — gets one closed root trace with closed child spans,
// conserved timing, and counts matching independent ground truth.
func TestExecutionTraceTreeAcrossTerminalPaths(t *testing.T) {
	t.Parallel()

	t.Run("success with usage and read tool", func(t *testing.T) {
		t.Parallel()
		store, session := newCompactionSession(t)
		if err := os.WriteFile(filepath.Join(session.Directory, "trace.txt"), []byte("durable line\n"), 0o600); err != nil {
			t.Fatalf("write fixture file: %v", err)
		}
		base := fake.New(
			fake.Step{
				ToolCalls: []provider.ToolCall{{ID: "pc_read_1", Name: "read", Input: `{"path":"trace.txt"}`}},
				Usage:     &provider.Usage{InputTokens: 20, OutputTokens: 4},
			},
			fake.Step{
				Deltas: []string{"all done"},
				Usage:  &provider.Usage{InputTokens: 30, OutputTokens: 6, ReasoningTokens: 2},
				Finish: "stop",
			},
		)
		counter := &kindCountingProvider{inner: base}
		col := newSpanCollector()
		rec := telemetry.New(telemetry.Options{SpanHandler: col.add, EnableMetrics: true})
		defer func() { _ = rec.Shutdown(context.Background()) }()

		runtime := startStreamingToolRuntime(t, store, counter, []tool.Tool{&tool.Read{}}, nil, func(o *agent.Options) {
			o.Telemetry = rec
			o.RetryDelay = func(int) time.Duration { return time.Millisecond }
		})
		promptSession(t, store, runtime, session, "read trace.txt then answer")
		exec := waitTerminalExecution(t, store, session.ID)
		if exec.Status != protocol.ExecutionStatusSucceeded {
			t.Fatalf("execution status = %s, want succeeded", exec.Status)
		}

		ta := assertSingleRootConservedTrace(t, col, store, session, "succeeded")
		if got := countNamedSpans(ta.spans, "model.call", "artemis.model_role", "primary"); got != 2 {
			t.Errorf("primary model.call spans = %d, want 2 steps", got)
		}
		if got := countNamedSpans(ta.spans, "model.attempt", "artemis.model_role", "primary"); got != 2 {
			t.Errorf("primary model.attempt spans = %d, want 2", got)
		}
		if counter.count("primary") != 2 {
			t.Errorf("independent primary Stream calls = %d, want 2", counter.count("primary"))
		}
		if n := countNamedSpans(ta.spans, "context.build", "", ""); n < 1 {
			t.Error("expected at least one context.build span")
		}
		if n := countNamedSpans(ta.spans, "event.append", "", ""); n < 3 {
			t.Errorf("event.append spans = %d, want >= 3", n)
		}
		// Token metrics counted once per attempt's usage, never per delta.
		snap := rec.SnapshotMetrics()
		if !strings.Contains(snap, `artemis_model_tokens_total{token_type="input",model_role="primary"} 50`) ||
			!strings.Contains(snap, `artemis_model_tokens_total{token_type="output",model_role="primary"} 10`) {
			t.Errorf("token usage metric not aggregated correctly:\n%s", snap)
		}
		if strings.Contains(snap, session.ID) {
			t.Errorf("metric exposition leaked session ID %s", session.ID)
		}
		// loadConversation count on ordinary auto-off step (no SystemPrompt context
		// window configured): loadConversation is only called once by providerRequest.
		if loads := attrInt(t, ta.root, "artemis.context_loads"); loads < 1 {
			t.Errorf("context_loads = %d, want >= 1", loads)
		}
	})

	t.Run("retryable rate limit before output then success", func(t *testing.T) {
		t.Parallel()
		store, session := newCompactionSession(t)
		base := fake.New(
			fake.Step{Err: &provider.Error{Code: provider.CodeRateLimited, Message: "429", Retryable: true}},
			fake.Step{Deltas: []string{"recovered"}, Finish: "stop"},
		)
		counter := &kindCountingProvider{inner: base}
		col := newSpanCollector()
		rec := telemetry.New(telemetry.Options{SpanHandler: col.add, EnableMetrics: true})
		defer func() { _ = rec.Shutdown(context.Background()) }()

		runtime := startStreamingToolRuntime(t, store, counter, nil, nil, func(o *agent.Options) {
			o.Telemetry = rec
			o.MaxRetries = 3
			o.RetryDelay = func(int) time.Duration { return 2 * time.Millisecond }
		})
		promptSession(t, store, runtime, session, "trigger one retry")
		exec := waitTerminalExecution(t, store, session.ID)
		if exec.Status != protocol.ExecutionStatusSucceeded {
			t.Fatalf("execution = %+v, want succeeded after retry", exec)
		}
		ta := assertSingleRootConservedTrace(t, col, store, session, "succeeded")
		if got := countNamedSpans(ta.spans, "model.attempt", "artemis.model_role", "primary"); got != 2 {
			t.Fatalf("primary attempt spans = %d, want 2 (initial + retry)", got)
		}
		if counter.count("primary") != 2 {
			t.Errorf("ground-truth primary Stream calls = %d, want 2", counter.count("primary"))
		}
		if n := countPrimaryCause(ta.spans, "initial"); n != 1 {
			t.Errorf("initial attempts = %d, want 1", n)
		}
		if n := countPrimaryCause(ta.spans, "retry"); n != 1 {
			t.Errorf("retry attempts = %d, want 1", n)
		}
		if attrInt(t, ta.root, "artemis.retry_backoff_ms") < 0 {
			t.Error("negative retry backoff ms")
		}
	})

	t.Run("partial output retry continues in new message", func(t *testing.T) {
		t.Parallel()
		store, session := newCompactionSession(t)
		model := fake.New(
			fake.Step{Deltas: []string{"partial "}, Err: &provider.Error{Code: provider.CodeRateLimited, Message: "cut", Retryable: true}, FailAfter: 1},
			fake.Step{Deltas: []string{"rest"}, Finish: "stop"},
		)
		col := newSpanCollector()
		rec := telemetry.New(telemetry.Options{SpanHandler: col.add, EnableMetrics: true})
		defer func() { _ = rec.Shutdown(context.Background()) }()
		runtime := startStreamingToolRuntime(t, store, model, nil, nil, func(o *agent.Options) {
			o.Telemetry = rec
			o.MaxRetries = 3
			o.RetryDelay = func(int) time.Duration { return time.Millisecond }
		})
		promptSession(t, store, runtime, session, "partial then continue")
		exec := waitTerminalExecution(t, store, session.ID)
		if exec.Status != protocol.ExecutionStatusSucceeded {
			t.Fatalf("execution = %+v, want succeeded", exec)
		}
		ta := assertSingleRootConservedTrace(t, col, store, session, "succeeded")
		if n := countPrimaryCause(ta.spans, "continuation"); n != 1 {
			t.Errorf("continuation attempts = %d, want 1", n)
		}
		if got := countNamedSpans(ta.spans, "model.attempt", "artemis.model_role", "primary"); got != 2 {
			t.Errorf("primary attempts = %d, want 2", got)
		}
	})

	t.Run("user interrupt while stream held", func(t *testing.T) {
		t.Parallel()
		store, session := newCompactionSession(t)
		entered := make(chan struct{})
		model := fake.New(fake.Step{
			Deltas: []string{"partial before hold"},
			Hold: func(ctx context.Context) {
				close(entered)
				<-ctx.Done()
			},
		})
		col := newSpanCollector()
		rec := telemetry.New(telemetry.Options{SpanHandler: col.add})
		defer func() { _ = rec.Shutdown(context.Background()) }()
		runtime := startStreamingToolRuntime(t, store, model, nil, nil, func(o *agent.Options) {
			o.Telemetry = rec
		})
		promptSession(t, store, runtime, session, "interrupt me")
		receiveUnit(t, entered, "held provider stream entry")
		if !runtime.Interrupt(session.ID) {
			t.Fatal("Interrupt returned false for active execution")
		}
		exec := waitTerminalExecution(t, store, session.ID)
		if exec.Status != protocol.ExecutionStatusInterrupted || exec.Reason != protocol.InterruptReasonUser {
			t.Fatalf("execution = %+v, want interrupted/user", exec)
		}
		ta := assertSingleRootConservedTrace(t, col, store, session, "interrupted")
		if ta.root.Attrs["artemis.interrupt_reason"] != "user" {
			t.Errorf("root interrupt_reason = %q, want user", ta.root.Attrs["artemis.interrupt_reason"])
		}
		for _, s := range ta.spans {
			if s.Outcome == "abandoned" {
				t.Errorf("span %s closed as abandoned during normal interrupt", s.Name)
			}
		}
	})

	t.Run("execution panic still closes unique root trace", func(t *testing.T) {
		t.Parallel()
		store, session := newCompactionSession(t)
		model := &scriptedProvider{streamFor: func(_ int, _ provider.Request) provider.Stream {
			return &scriptedStream{next: func(context.Context, int) (provider.Event, error) {
				panic("injected stream panic")
			}}
		}}
		col := newSpanCollector()
		rec := telemetry.New(telemetry.Options{SpanHandler: col.add})
		defer func() { _ = rec.Shutdown(context.Background()) }()
		runtime := startStreamingToolRuntime(t, store, model, nil, nil, func(o *agent.Options) {
			o.Telemetry = rec
		})
		promptSession(t, store, runtime, session, "panic now")
		exec := waitTerminalExecution(t, store, session.ID)
		if exec.Status != protocol.ExecutionStatusFailed || exec.Code != "panic" {
			t.Fatalf("execution = %+v, want failed/panic", exec)
		}
		ta := assertSingleRootConservedTrace(t, col, store, session, "failed")
		if ta.root.Attrs["artemis.error_code"] != "panic" {
			t.Errorf("panic root error_code = %q, want panic", ta.root.Attrs["artemis.error_code"])
		}
		for _, s := range ta.spans {
			if s.Outcome == "abandoned" {
				t.Errorf("span %s abandoned on contained panic (root closed before child?)", s.Name)
			}
		}
	})
}

func countNamedSpans(spans []telemetry.SpanRecord, name, attrKey, attrVal string) int {
	n := 0
	for _, s := range spans {
		if s.Name != name {
			continue
		}
		if attrKey != "" && s.Attrs[attrKey] != attrVal {
			continue
		}
		n++
	}
	return n
}

// P1-1's exact current loadConversation counts (2 on auto skip, 3 on actual
// compaction) and compaction-under-context.build span hierarchy are pinned.
func TestCompactionTraceHierarchyAndP1ContextLoadBaseline(t *testing.T) {
	t.Parallel()

	t.Run("auto skip loads conversation twice", func(t *testing.T) {
		t.Parallel()
		store, session := newCompactionSession(t)
		seedCompactionTurn(t, store, session.ID, "old question", strings.Repeat("short ", 50))
		model := fake.New(fake.Step{Deltas: []string{"answer"}, Finish: "stop"})
		col := newSpanCollector()
		rec := telemetry.New(telemetry.Options{SpanHandler: col.add, EnableMetrics: true})
		defer func() { _ = rec.Shutdown(context.Background()) }()
		runtime := startStreamingToolRuntime(t, store, model, nil, nil, func(o *agent.Options) {
			o.Telemetry = rec
			o.ContextWindow = 100_000 // high ceiling -> auto check skips
			o.CompactionReserveTokens = 500
			o.CompactionKeepTokens = 100
		})
		promptSession(t, store, runtime, session, "new question")
		exec := waitTerminalExecution(t, store, session.ID)
		if exec.Status != protocol.ExecutionStatusSucceeded {
			t.Fatalf("execution status = %s, want succeeded", exec.Status)
		}
		ta := assertSingleRootConservedTrace(t, col, store, session, "succeeded")
		if loads := attrInt(t, ta.root, "artemis.context_loads"); loads != 2 {
			t.Errorf("auto-skip loadConversation count = %d, want 2 (P1-1 current baseline; target 1)", loads)
		}
		if n := countNamedSpans(ta.spans, "compaction", "", ""); n != 0 {
			t.Errorf("skipped auto compaction emitted %d compaction spans, want 0 (only attempted compactions open spans)", n)
		}
		// Routine auto-compaction skip is outcome=skipped, NOT failed: neither
		// context.build spans nor context_build duration metrics may report
		// failure on a healthy step that did not compact.
		for _, s := range ta.spans {
			if s.Name == "context.build" && s.Outcome == "failed" {
				t.Errorf("healthy auto-skip turn emitted context.build with outcome failed: %+v", s.Attrs)
			}
		}
		snap := rec.SnapshotMetrics()
		if !strings.Contains(snap, `artemis_agent_context_build_duration_seconds_count{outcome="skipped"}`) {
			t.Errorf("missing skipped outcome context_build metric:\n%s", snap)
		}
		for _, line := range strings.Split(snap, "\n") {
			if strings.HasPrefix(line, `artemis_agent_context_build_duration_seconds_count{outcome="failed"}`) {
				t.Errorf("context_build duration counted failures on healthy auto-skip: %s", line)
			}
		}
	})

	t.Run("auto compact loads three times and nests compaction under context.build", func(t *testing.T) {
		t.Parallel()
		store, session := newCompactionSession(t)
		longAnswer := strings.Repeat("context ", 5_000) // ~10k tokens, crosses 5k ceiling
		seedCompactionTurn(t, store, session.ID, "first question", longAnswer)
		summary := summaryWithHeadings("Automatic compaction.")
		model := fake.New(
			fake.Step{Deltas: []string{summary}},
			fake.Step{Deltas: []string{"answer"}, Finish: "stop"},
		)
		col := newSpanCollector()
		rec := telemetry.New(telemetry.Options{SpanHandler: col.add, EnableMetrics: true})
		defer func() { _ = rec.Shutdown(context.Background()) }()
		runtime := startStreamingToolRuntime(t, store, model, nil, nil, func(o *agent.Options) {
			o.Telemetry = rec
			o.ContextWindow = 5_000
			o.CompactionReserveTokens = 500
			o.CompactionKeepTokens = 100
		})
		promptSession(t, store, runtime, session, "new question")
		exec := waitTerminalExecution(t, store, session.ID)
		if exec.Status != protocol.ExecutionStatusSucceeded {
			t.Fatalf("execution = %+v, want succeeded after compaction", exec)
		}
		ta := assertSingleRootConservedTrace(t, col, store, session, "succeeded")
		if loads := attrInt(t, ta.root, "artemis.context_loads"); loads != 3 {
			t.Errorf("auto-compact loadConversation count = %d, want 3 (P1-1 current baseline; step-1 target 2)", loads)
		}
		var compactionSpan *telemetry.SpanRecord
		byID := map[string]telemetry.SpanRecord{}
		for i := range ta.spans {
			byID[ta.spans[i].SpanID] = ta.spans[i]
			if ta.spans[i].Name == "compaction" {
				c := ta.spans[i]
				compactionSpan = &c
			}
		}
		if compactionSpan == nil {
			t.Fatal("expected one compaction span for auto compaction")
		}
		if compactionSpan.Attrs["artemis.trigger"] != "auto" || compactionSpan.Outcome != "succeeded" {
			t.Errorf("compaction span trigger/outcome = %q/%q, want auto/succeeded", compactionSpan.Attrs["artemis.trigger"], compactionSpan.Outcome)
		}
		parent, ok := byID[compactionSpan.ParentSpanID]
		if !ok || parent.Name != "context.build" {
			t.Errorf("compaction parent = %s (%+v), want context.build span", compactionSpan.ParentSpanID, parent.Name)
		}
		// Summary logical call and attempt are nested under compaction span.
		compModelCall := false
		compAttempt := false
		for _, s := range ta.spans {
			if s.Name == "model.call" && s.Attrs["artemis.model_role"] == "compaction" && s.ParentSpanID == compactionSpan.SpanID {
				compModelCall = true
			}
			if s.Name == "model.attempt" && s.Attrs["artemis.model_role"] == "compaction" {
				compAttempt = true
			}
		}
		if !compModelCall || !compAttempt {
			t.Errorf("compaction summary model.call/%v or model.attempt/%v missing under compaction span", compModelCall, compAttempt)
		}
		// Compaction model attempts are excluded from primary modelAttempts identity.
		if compactionAttempts := countNamedSpans(ta.spans, "model.attempt", "artemis.model_role", "compaction"); compactionAttempts != 1 {
			t.Errorf("compaction summary physical attempts = %d, want 1", compactionAttempts)
		}
	})
}

// With identical scripted inputs, telemetry=off and telemetry=on must produce
// identical terminal status/reason/code, durable event type sequences, provider
// request bodies, and ledger pairings.
func TestTelemetryOnOffDoesNotChangeRuntimeBehavior(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		model func() provider.Provider
		tools func() []tool.Tool
		setup func(*testing.T, *state.Session)
		tweak func(*agent.Options)
	}{
		{
			name: "multi-step tool success",
			model: func() provider.Provider {
				return fake.New(
					fake.Step{ToolCalls: []provider.ToolCall{{ID: "pc1", Name: "read", Input: `{"path":"f.txt"}`}}},
					fake.Step{Deltas: []string{"done"}, Finish: "stop"},
				)
			},
			tools: func() []tool.Tool { return []tool.Tool{&tool.Read{}} },
			setup: func(t *testing.T, s *state.Session) {
				if err := os.WriteFile(filepath.Join(s.Directory, "f.txt"), []byte("hello\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "retry then success",
			model: func() provider.Provider {
				return fake.New(
					fake.Step{Err: &provider.Error{Code: provider.CodeRateLimited, Message: "limited", Retryable: true}},
					fake.Step{Deltas: []string{"after retry"}, Finish: "stop"},
				)
			},
			tweak: func(o *agent.Options) { o.MaxRetries = 2 },
		},
		{
			name: "provider failure terminal",
			model: func() provider.Provider {
				return fake.New(fake.Step{Err: &provider.Error{Code: provider.CodeInvalidRequest, Message: "bad request", Retryable: false}})
			},
		},
		{
			name: "execution panic",
			model: func() provider.Provider {
				return &scriptedProvider{streamFor: func(int, provider.Request) provider.Stream {
					return &scriptedStream{next: func(context.Context, int) (provider.Event, error) { panic("off-on panic") }}
				}}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runOne := func(enabled bool) (*state.Execution, []string, []provider.Request) {
				store, session := newCompactionSession(t)
				if tc.setup != nil {
					tc.setup(t, session)
				}
				model := tc.model()
				tweak := tc.tweak
				var optsTelemetry *telemetry.Recorder
				if enabled {
					col := newSpanCollector()
					optsTelemetry = telemetry.New(telemetry.Options{SpanHandler: col.add, EnableMetrics: true})
					defer func() { _ = optsTelemetry.Shutdown(context.Background()) }()
				}
				var tools []tool.Tool
				if tc.tools != nil {
					tools = tc.tools()
				}
				runtime := startStreamingToolRuntime(t, store, model, tools, nil, func(o *agent.Options) {
					if tweak != nil {
						tweak(o)
					}
					o.Telemetry = optsTelemetry
					o.RetryDelay = func(int) time.Duration { return time.Millisecond }
				})
				promptSession(t, store, runtime, session, "compare behavior")
				exec := waitTerminalExecution(t, store, session.ID)
				events := readAllSessionEvents(t, store, session.ID)
				types := make([]string, 0, len(events))
				for _, e := range events {
					types = append(types, e.Type)
				}
				var reqs []provider.Request
				if f, ok := model.(*fake.Provider); ok {
					reqs = normalizeRequestsForCompare(f.Requests())
				}
				return exec, types, reqs
			}

			execOff, typesOff, reqsOff := runOne(false)
			execOn, typesOn, reqsOn := runOne(true)
			if execOff.Status != execOn.Status || execOff.Reason != execOn.Reason || execOff.Code != execOn.Code {
				t.Errorf("terminal mismatch: off=%s/%s/%s on=%s/%s/%s", execOff.Status, execOff.Reason, execOff.Code, execOn.Status, execOn.Reason, execOn.Code)
			}
			if !slices.Equal(typesOff, typesOn) {
				t.Errorf("durable event type sequence changed by telemetry:\noff=%v\non =%v", typesOff, typesOn)
			}
			if reqsOff != nil && !reflect.DeepEqual(reqsOff, reqsOn) {
				t.Errorf("provider requests changed by telemetry: %s", describeRequestDiff(reqsOff, reqsOn))
			}
		})
	}
}

// normalizeRequestsForCompare strips per-run random workspace ULIDs and
// runtime-generated tc_ tool call IDs while keeping stable model/text/tool
// structure byte-comparable between independent off/on runs.
func normalizeRequestsForCompare(reqs []provider.Request) []provider.Request {
	ids := map[string]string{}
	canon := func(s string) string {
		if !strings.HasPrefix(s, "tc_") {
			return s
		}
		if mapped, ok := ids[s]; ok {
			return mapped
		}
		mapped := fmt.Sprintf("tc_norm_%d", len(ids))
		ids[s] = mapped
		return mapped
	}
	out := make([]provider.Request, len(reqs))
	for i, r := range reqs {
		copied := r
		copied.WorkspaceID = "ws_normalized"
		msgs := append([]provider.Message(nil), r.Messages...)
		for j := range msgs {
			msgs[j].ToolCallID = canon(msgs[j].ToolCallID)
			if len(msgs[j].ToolCalls) > 0 {
				tcs := append([]provider.ToolCall(nil), msgs[j].ToolCalls...)
				for k := range tcs {
					tcs[k].ID = canon(tcs[k].ID)
				}
				msgs[j].ToolCalls = tcs
			}
		}
		copied.Messages = msgs
		out[i] = copied
	}
	return out
}

func describeRequestDiff(off, on []provider.Request) string {
	if len(off) != len(on) {
		return fmt.Sprintf("request count off=%d on=%d", len(off), len(on))
	}
	for i := range off {
		a, errA := json.Marshal(off[i])
		b, errB := json.Marshal(on[i])
		if errA != nil || errB != nil {
			return fmt.Sprintf("marshal error %v / %v", errA, errB)
		}
		if string(a) == string(b) {
			continue
		}
		limit := len(a)
		if len(b) < limit {
			limit = len(b)
		}
		pos := 0
		for pos < limit && a[pos] == b[pos] {
			pos++
		}
		start := pos - 80
		if start < 0 {
			start = 0
		}
		endA := pos + 160
		if endA > len(a) {
			endA = len(a)
		}
		endB := pos + 160
		if endB > len(b) {
			endB = len(b)
		}
		return fmt.Sprintf("request[%d] first byte diff at %d:\noff: %s\non : %s", i, pos, a[start:endA], b[start:endB])
	}
	return "DeepEqual false but JSON identical for all requests"
}

// Failing, panicking, or blocked exporters on the telemetry recorder never
// change execution outcomes or durable ledgers.
func TestExporterFaultsNeverChangeExecutionOutcome(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"error", "panic", "tiny-queue-blocking"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			store, session := newCompactionSession(t)
			model := fake.New(fake.Step{Deltas: []string{"still succeeds"}, Finish: "stop"})
			exporter := telemetry.SpanExporterFunc(func(ctx context.Context, _ []telemetry.SpanRecord) error {
				switch mode {
				case "error":
					return &provider.Error{Code: "network down", Message: "exporter unreachable"}
				case "panic":
					panic("exporter exploded")
				default:
					// Block until ctx is done (respects ExportTimeout).
					<-ctx.Done()
					return ctx.Err()
				}
			})
			rec := telemetry.New(telemetry.Options{
				Exporter:      exporter,
				QueueCapacity: 1,
				BatchSize:     1,
				BatchInterval: time.Millisecond,
				EnableMetrics: true,
			})
			runtime := startStreamingToolRuntime(t, store, model, nil, nil, func(o *agent.Options) {
				o.Telemetry = rec
			})
			promptSession(t, store, runtime, session, "run despite broken exporter")
			exec := waitTerminalExecution(t, store, session.ID)
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = rec.Shutdown(shutdownCtx)
			cancel()
			if exec.Status != protocol.ExecutionStatusSucceeded {
				t.Fatalf("execution with %s exporter = %s, want succeeded", mode, exec.Status)
			}
			events := readAllSessionEvents(t, store, session.ID)
			if countEventType(events, protocol.EventExecutionSucceeded) != 1 {
				t.Errorf("execution.succeeded count = %d, want 1", countEventType(events, protocol.EventExecutionSucceeded))
			}
		})
	}
}

// Hook-free assertion helper sanity: hook kind constants map to the strings
// counted by kindCountingProvider (keeps the string literal in tests honest).
func TestProviderHTTPHookScopeKindStrings(t *testing.T) {
	t.Parallel()
	if string(hook.RequestKindPrimary) != "primary" || string(hook.RequestKindCompaction) != "compaction" {
		t.Fatal("hook.RequestKind strings drifted from kindCountingProvider keys")
	}
}
