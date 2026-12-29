package agent

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/telemetry"
)

// Span names mirror docs/research/agent-runtime-review.md's P1-5 trace tree.
const (
	spanInvokeAgent  = "invoke_agent"
	spanInboxWait    = "inbox.wait"
	spanContextBuild = "context.build"
	spanCompaction   = "compaction"
	spanModelCall    = "model.call"
	spanModelAttempt = "model.attempt"
	spanToolCall     = "tool.call"
	spanSnapshot     = "snapshot.capture"
	spanEventAppend  = "event.append"
)

// execPhase is one mutually exclusive phase of the execution thread. The phase
// machine runs ONLY on the execution goroutine (stack discipline, no mutex),
// following Codex TurnProfileState's single-active-phase accounting so buckets
// never overlap and always sum to the execution trace's total time.
type execPhase uint8

const (
	phaseUnaccounted execPhase = iota
	phaseQueue
	phaseContextBuild
	phaseCompaction
	phaseModel
	phaseTool
	phaseRetryBackoff
	execPhaseCount
)

const execPhaseStackCap = 32

type execTrace struct {
	// contextLoads is first for 64-bit alignment on all platforms; atomic so any
	// caller of loadConversation can increment it safely.
	contextLoads atomic.Int64
	// unknownTools counts tool calls in this execution closed as outcome_unknown
	// after cancel grace (atomic, written by closeSlotOutcomeUnknown).
	unknownTools atomic.Int64
	// committedRecoveries counts P1-3 committed-result stream recoveries.
	committedRecoveries atomic.Int64

	rec       *telemetry.Recorder
	sessionID string
	root      *telemetry.Span
	start     time.Time

	// Execution-goroutine-only fields below (never touched by tool goroutines).
	phases          [execPhaseStackCap]execPhase
	phaseLen        int
	lastAt          time.Time
	buckets         [execPhaseCount]time.Duration
	executionID     string
	outcome         string
	errorCode       string
	interruptReason string
	inboxSpan       *telemetry.Span
	inboxPhaseOpen  bool
	closed          bool
}

func newExecTrace(rec *telemetry.Recorder, sessionID string) *execTrace {
	if rec == nil {
		return nil
	}
	_, root := rec.StartRoot(context.Background(), spanInvokeAgent,
		telemetry.Str("artemis.session_id", sessionID),
		telemetry.Str("gen_ai.operation.name", "invoke_agent"),
	)
	start := time.Now()
	if !root.StartTime().IsZero() {
		start = root.StartTime()
	}
	t := &execTrace{
		rec:       rec,
		sessionID: sessionID,
		root:      root,
		start:     start,
		lastAt:    start,
		phaseLen:  1,
	}
	t.phases[0] = phaseUnaccounted
	return t
}

type execTraceContextKey struct{}

func (t *execTrace) context(ctx context.Context) context.Context {
	if t == nil {
		return ctx
	}
	ctx = context.WithValue(ctx, execTraceContextKey{}, t)
	return telemetry.ContextWithSpan(ctx, t.root)
}

func traceFromContext(ctx context.Context) *execTrace {
	if ctx == nil {
		return nil
	}
	t, _ := ctx.Value(execTraceContextKey{}).(*execTrace)
	return t
}

func (t *execTrace) advancePhase(now time.Time) {
	if t.phaseLen < 1 {
		return
	}
	elapsed := now.Sub(t.lastAt)
	if elapsed < 0 {
		elapsed = 0
	}
	t.buckets[t.phases[t.phaseLen-1]] += elapsed
	t.lastAt = now
}

func (t *execTrace) pushPhase(p execPhase) { t.pushPhaseAt(p, time.Now()) }

func (t *execTrace) pushPhaseAt(p execPhase, now time.Time) {
	if t == nil {
		return
	}
	if t.phaseLen >= len(t.phases) {
		return
	}
	t.advancePhase(now)
	t.phases[t.phaseLen] = p
	t.phaseLen++
}

func (t *execTrace) popPhase(p execPhase) { t.popPhaseAt(p, time.Now()) }

func (t *execTrace) popPhaseAt(p execPhase, now time.Time) {
	if t == nil || t.phaseLen <= 1 {
		return
	}
	idx := -1
	for i := t.phaseLen - 1; i >= 1; i-- {
		if t.phases[i] == p {
			idx = i
			break
		}
	}
	if idx < 0 {
		return
	}
	t.advancePhase(now)
	t.phaseLen = idx // removes matched entry and anything above it
	if t.phaseLen < 1 {
		t.phaseLen = 1
	}
}

func (t *execTrace) addContextLoad() {
	if t == nil {
		return
	}
	t.contextLoads.Add(1)
}

func (t *execTrace) addUnknownTool() {
	if t == nil {
		return
	}
	t.unknownTools.Add(1)
}

func (t *execTrace) addCommittedRecovery() {
	if t == nil {
		return
	}
	t.committedRecoveries.Add(1)
}

func (t *execTrace) setExecutionID(id string) {
	if t == nil {
		return
	}
	t.executionID = id
	t.root.SetAttrs(telemetry.Str("artemis.execution_id", id))
}

func (t *execTrace) beginInbox(ctx context.Context) {
	if t == nil {
		return
	}
	t.endInbox("succeeded")
	_, span := t.rec.StartSpanWithParent(ctx, t.root, spanInboxWait)
	t.inboxSpan = span // may be nil when active-span capacity sheds the span
	t.pushPhase(phaseQueue)
	t.inboxPhaseOpen = true
}

func (t *execTrace) endInbox(outcome string) {
	if t == nil || !t.inboxPhaseOpen {
		return
	}
	t.inboxPhaseOpen = false
	t.popPhase(phaseQueue)
	if t.inboxSpan != nil {
		t.inboxSpan.End(outcome)
		t.inboxSpan = nil
	}
}

// setOutcomeFields records execution terminal outcome/code fields without
// touching inbox span/phase (used after durable terminal append succeeds).
func (t *execTrace) setOutcomeFields(outcome, code string) {
	if t == nil {
		return
	}
	t.outcome = outcome
	if code != "" {
		t.errorCode = code
	}
}

// noteTerminal sets outcome immediately for paths whose terminal outcome is
// already known (such as panic recovery) and closes any open inbox span.
func (t *execTrace) noteTerminal(outcome, code string) {
	if t == nil {
		return
	}
	t.setOutcomeFields(outcome, code)
	t.endInbox(outcome)
}

// noteInterrupt records interrupt reason and ends inbox phase; terminal
// outcome itself is recorded once appendTerminalEvents commits the event.
func (t *execTrace) noteInterrupt(reason string) {
	if t == nil {
		return
	}
	t.interruptReason = reason
	t.endInbox("interrupted")
}

// close closes the root span exactly once with conserved integer millisecond
// buckets: floor(sum) <= sum(floor), so unaccountedMs = totalMs - sum(otherMs)
// always absorbs sub-ms rounding remainders and is mathematically >= 0.
func (t *execTrace) close() { t.closeAt(time.Now()) }

// closeAt closes the root span exactly once with conserved integer millisecond
// buckets: floor(sum) <= sum(floor), so unaccountedMs = totalMs - sum(otherMs)
// always absorbs sub-ms rounding remainders and is mathematically >= 0.
func (t *execTrace) closeAt(now time.Time) {
	if t == nil || t.closed {
		return
	}
	t.closed = true

	outcome := t.outcome
	if outcome == "" {
		if t.executionID == "" {
			outcome = "skipped"
		} else {
			// An execution row was opened but no terminal append succeeded
			// (or exit bypassed terminal helpers): do not report succeeded.
			outcome = "failed"
		}
	}
	t.endInbox(outcome)

	t.advancePhase(now)
	total := now.Sub(t.start)
	if total < 0 {
		total = 0
	}
	totalMs := total.Milliseconds()
	queueMs := t.buckets[phaseQueue].Milliseconds()
	contextBuildMs := t.buckets[phaseContextBuild].Milliseconds()
	compactionMs := t.buckets[phaseCompaction].Milliseconds()
	modelMs := t.buckets[phaseModel].Milliseconds()
	toolMs := t.buckets[phaseTool].Milliseconds()
	retryBackoffMs := t.buckets[phaseRetryBackoff].Milliseconds()
	unaccountedMs := totalMs - (queueMs + contextBuildMs + compactionMs + modelMs + toolMs + retryBackoffMs)
	if unaccountedMs < 0 {
		unaccountedMs = 0
	}

	attrs := []telemetry.Attr{
		telemetry.Int("artemis.total_ms", totalMs),
		telemetry.Int("artemis.queue_ms", queueMs),
		telemetry.Int("artemis.context_build_ms", contextBuildMs),
		telemetry.Int("artemis.compaction_ms", compactionMs),
		telemetry.Int("artemis.model_ms", modelMs),
		telemetry.Int("artemis.tool_ms", toolMs),
		telemetry.Int("artemis.retry_backoff_ms", retryBackoffMs),
		telemetry.Int("artemis.unaccounted_ms", unaccountedMs),
		telemetry.Int("artemis.context_loads", t.contextLoads.Load()),
		telemetry.Int("artemis.outcome_unknown_tools", t.unknownTools.Load()),
		telemetry.Int("artemis.committed_result_recoveries", t.committedRecoveries.Load()),
	}
	if outcome == "failed" {
		code := t.errorCode
		if code == "" {
			code = "internal_error"
		}
		attrs = append(attrs, telemetry.Str("artemis.error_code", code))
	}
	if t.interruptReason != "" {
		attrs = append(attrs, telemetry.Str("artemis.interrupt_reason", t.interruptReason))
	}
	if t.root != nil {
		t.root.End(outcome, attrs...)
	} else {
		// Root span was shed by capacity: still record the turn duration metric
		// so histogram counts do not silently drop real executions.
		t.rec.ObserveTurnDuration(outcome, now.Sub(t.start))
	}
}

type contextBuildActiveKey struct{}

func contextBuildActive(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(contextBuildActiveKey{}).(bool)
	return v
}

var noopOutcomeFinish = func(string) {}

// spanPhaseHandle pairs an optional span handle with an independent phase push
// so phase accounting stays balanced even when capacity sheds the span.
type spanPhaseHandle struct {
	span     *telemetry.Span
	trace    *execTrace
	phase    execPhase
	popPhase bool
}

func (h *spanPhaseHandle) end(outcome string, attrs ...telemetry.Attr) {
	if h == nil {
		return
	}
	if h.popPhase && h.trace != nil {
		h.trace.popPhase(h.phase)
	}
	if h.span != nil {
		h.span.End(outcome, attrs...)
	}
}

// startContextSpanTrace starts a context.build span and phase unless telemetry
// is off or already inside a context.build span (compactAndRebuild's internal
// providerRequest shares the outer context.build span).
func startContextSpanTrace(rec *telemetry.Recorder, ctx context.Context) (context.Context, *spanPhaseHandle) {
	if rec == nil || contextBuildActive(ctx) {
		return ctx, nil
	}
	spanCtx, span := rec.StartSpan(ctx, spanContextBuild)
	spanCtx = context.WithValue(spanCtx, contextBuildActiveKey{}, true)
	h := &spanPhaseHandle{span: span, phase: phaseContextBuild}
	if trace := traceFromContext(ctx); trace != nil {
		trace.pushPhase(phaseContextBuild)
		h.trace = trace
		h.popPhase = true
	}
	return spanCtx, h
}

func outcomeFromError(ctx context.Context, err error) string {
	if err == nil {
		return "succeeded"
	}
	if errors.Is(err, errInterrupted) || errors.Is(err, context.Canceled) || ctx != nil && ctx.Err() != nil {
		return "interrupted"
	}
	return "failed"
}

var noopTraceFinish = func(string, string) {}

// beginCompactionTrace starts a compaction span parented to the current span in
// ctx (context.build during a step, or root itself for standalone compaction)
// and pushes the compaction phase while active. Summary model calls inside do
// not switch phase so compactionMs covers the whole compaction duration.
func beginCompactionTrace(rec *telemetry.Recorder, ctx context.Context, trigger string) (context.Context, func(string, string)) {
	if rec == nil {
		return ctx, noopTraceFinish
	}
	spanCtx, span := rec.StartSpan(ctx, spanCompaction,
		telemetry.Str("artemis.trigger", trigger),
		telemetry.Str("gen_ai.operation.name", "compaction"),
	)
	trace := traceFromContext(ctx)
	if trace != nil {
		trace.pushPhase(phaseCompaction)
	}
	return spanCtx, func(outcome, code string) {
		if trace != nil {
			trace.popPhase(phaseCompaction)
		}
		var attrs []telemetry.Attr
		if outcome == "failed" && code != "" {
			attrs = append(attrs, telemetry.Str("artemis.error_code", code))
		}
		span.End(outcome, attrs...)
	}
}

// modelCallStats tracks physical attempts belonging to one logical model.call
// span so spans and histograms share one count. Execution goroutine only.
type modelCallStats struct {
	role     string
	span     *telemetry.Span
	attempts int64
	backoff  time.Duration
}

type modelCallStatsKey struct{}

func withModelCallStats(ctx context.Context, mcs *modelCallStats) context.Context {
	return context.WithValue(ctx, modelCallStatsKey{}, mcs)
}

func modelCallStatsFromContext(ctx context.Context) *modelCallStats {
	if ctx == nil {
		return nil
	}
	mcs, _ := ctx.Value(modelCallStatsKey{}).(*modelCallStats)
	return mcs
}

type attemptCauseKey struct{}

func withAttemptCause(ctx context.Context, cause string) context.Context {
	return context.WithValue(ctx, attemptCauseKey{}, cause)
}

func attemptCauseFromContext(ctx context.Context, fallback string) string {
	if ctx == nil {
		return fallback
	}
	if v, ok := ctx.Value(attemptCauseKey{}).(string); ok && v != "" {
		return v
	}
	return fallback
}

// attemptTelemetry accumulates stream timings locally on one attempt without
// locking or touching metric series per token. It is only allocated when
// telemetry is enabled.
type attemptTelemetry struct {
	start         time.Time
	lastEventAt   time.Time
	maxIdle       time.Duration
	firstEvent    time.Duration
	firstText     time.Duration
	ttft          time.Duration
	hasFirstEvent bool
	hasFirstText  bool
	hasTTFT       bool
	usage         *provider.Usage
}

func newAttemptTelemetry(start time.Time) *attemptTelemetry {
	if start.IsZero() {
		start = time.Now()
	}
	return &attemptTelemetry{start: start, lastEventAt: start}
}

func (at *attemptTelemetry) observe(event provider.Event, now time.Time) {
	if at == nil {
		return
	}
	gap := now.Sub(at.lastEventAt)
	if gap < 0 {
		gap = 0
	}
	if gap > at.maxIdle {
		at.maxIdle = gap
	}
	at.lastEventAt = now
	elapsed := now.Sub(at.start)
	if elapsed < 0 {
		elapsed = 0
	}
	if !at.hasFirstEvent {
		at.hasFirstEvent = true
		at.firstEvent = elapsed
	}
	switch e := event.(type) {
	case *provider.TextDelta:
		if e != nil && e.Text != "" {
			if !at.hasFirstText {
				at.hasFirstText = true
				at.firstText = elapsed
			}
			if !at.hasTTFT {
				at.hasTTFT = true
				at.ttft = elapsed
			}
		}
	case *provider.ReasoningDelta:
		if e != nil && e.Text != "" && !at.hasTTFT {
			at.hasTTFT = true
			at.ttft = elapsed
		}
	case *provider.Usage:
		if e != nil {
			copied := *e
			at.usage = &copied
		}
	}
}

func (at *attemptTelemetry) spanAttrs() []telemetry.Attr {
	if at == nil {
		return nil
	}
	var out []telemetry.Attr
	if at.hasTTFT {
		out = append(out, telemetry.Int("artemis.ttft_ms", at.ttft.Milliseconds()))
	}
	if at.hasFirstEvent {
		out = append(out, telemetry.Int("artemis.first_provider_event_ms", at.firstEvent.Milliseconds()))
	}
	if at.hasFirstText {
		out = append(out, telemetry.Int("artemis.first_text_ms", at.firstText.Milliseconds()))
	}
	out = append(out, telemetry.Int("artemis.stream_max_idle_ms", at.maxIdle.Milliseconds()))
	if at.usage != nil {
		if at.usage.InputTokens > 0 {
			out = append(out, telemetry.Int("gen_ai.usage.input_tokens", at.usage.InputTokens))
		}
		if at.usage.OutputTokens > 0 {
			out = append(out, telemetry.Int("gen_ai.usage.output_tokens", at.usage.OutputTokens))
		}
		if at.usage.ReasoningTokens > 0 {
			out = append(out, telemetry.Int("gen_ai.usage.reasoning_tokens", at.usage.ReasoningTokens))
		}
		if at.usage.CacheReadTokens > 0 {
			out = append(out, telemetry.Int("gen_ai.usage.cache_read_tokens", at.usage.CacheReadTokens))
		}
		if at.usage.CacheWriteTokens > 0 {
			out = append(out, telemetry.Int("gen_ai.usage.cache_write_tokens", at.usage.CacheWriteTokens))
		}
	}
	return out
}

func streamErrorCode(err error) string {
	if err == nil {
		return ""
	}
	var pe *provider.Error
	if errors.As(err, &pe) && pe.Code != "" {
		return pe.Code
	}
	var tf *turnFailure
	if errors.As(err, &tf) && tf.code != "" {
		return tf.code
	}
	if errors.Is(err, errInactivity) || errors.Is(err, context.DeadlineExceeded) {
		return "inactivity"
	}
	if errors.Is(err, errInterrupted) || errors.Is(err, context.Canceled) {
		return "interrupted"
	}
	return "internal_error"
}

// finishAttemptSpan records model.attempt metrics and closes its span. role is
// "primary" or "compaction"; outcome is succeeded/failed/interrupted.
func finishAttemptSpan(rec *telemetry.Recorder, span *telemetry.Span, role, outcome, code string, at *attemptTelemetry) {
	if rec == nil {
		return
	}
	if span != nil {
		attrs := at.spanAttrs()
		if outcome == "failed" {
			if code == "" {
				code = "other"
			}
			attrs = append(attrs, telemetry.Str("artemis.error_code", code))
		}
		span.End(outcome, attrs...)
	}

	firstEvent, firstText, ttft, maxIdle := time.Duration(0), time.Duration(0), time.Duration(0), time.Duration(0)
	hasFE, hasFT, hasTTFT := false, false, false
	if at != nil {
		firstEvent, firstText, ttft, maxIdle = at.firstEvent, at.firstText, at.ttft, at.maxIdle
		hasFE, hasFT, hasTTFT = at.hasFirstEvent, at.hasFirstText, at.hasTTFT
		if u := at.usage; u != nil {
			rec.AddTokenUsage(role, u.InputTokens, u.OutputTokens, u.ReasoningTokens, u.CacheReadTokens, u.CacheWriteTokens)
		}
	}
	rec.ObserveModelAttemptTimings(role, ttft, firstEvent, firstText, maxIdle, hasTTFT, hasFE, hasFT)
}

// modelCallAttrs builds the terminal attrs for a logical model.call span.
func modelCallAttrs(mcs *modelCallStats, outcome, code string) []telemetry.Attr {
	attempts := int64(0)
	var backoff time.Duration
	if mcs != nil {
		attempts = mcs.attempts
		backoff = mcs.backoff
	}
	attrs := []telemetry.Attr{
		telemetry.Int("artemis.attempts", attempts),
		telemetry.Int("artemis.backoff_ms", backoff.Milliseconds()),
	}
	if outcome == "failed" {
		if code == "" {
			code = "other"
		}
		attrs = append(attrs, telemetry.Str("artemis.error_code", code))
	}
	return attrs
}

type attemptTelemetryKey struct{}

func contextWithAttemptTelemetry(ctx context.Context, at *attemptTelemetry) context.Context {
	if at == nil {
		return ctx
	}
	return context.WithValue(ctx, attemptTelemetryKey{}, at)
}

func attemptTelemetryFromContext(ctx context.Context) *attemptTelemetry {
	if ctx == nil {
		return nil
	}
	at, _ := ctx.Value(attemptTelemetryKey{}).(*attemptTelemetry)
	return at
}

// sleepRetryTraced runs the existing sleep backoff unchanged, timing it and
// attributing it to primary retryBackoffMs only for role="primary" (compaction
// backoff stays inside compactionMs by definition).
func (r *Runtime) sleepRetryTraced(ctx context.Context, delay time.Duration, role string, mcs *modelCallStats) bool {
	if r.opts.Telemetry == nil {
		return sleep(ctx, delay)
	}
	start := time.Now()
	trace := traceFromContext(ctx)
	primary := role == "primary" && trace != nil
	if primary {
		trace.pushPhase(phaseRetryBackoff)
	}
	ok := sleep(ctx, delay)
	elapsed := time.Since(start)
	if primary {
		trace.popPhase(phaseRetryBackoff)
	}
	if mcs != nil {
		mcs.backoff += elapsed
	}
	r.opts.Telemetry.ObserveRetryBackoff(role, elapsed)
	return ok
}

type appendKind uint8

const (
	appendBatch appendKind = iota
	appendReleasingBatch
	appendClaimedBatch
)

// appendStoreTraced wraps store batch appends with an event.append span and
// duration metric when telemetry is enabled; disabled path is a direct call.
func (r *Runtime) appendStoreTraced(ctx context.Context, sessionID string, kind appendKind, inputs ...state.EventInput) ([]state.Event, error) {
	if r.opts.Telemetry == nil {
		switch kind {
		case appendClaimedBatch:
			return r.store.AppendClaimedBatch(ctx, sessionID, inputs...)
		case appendReleasingBatch:
			return r.store.AppendReleasingBatch(ctx, sessionID, inputs...)
		default:
			return r.store.AppendBatch(ctx, sessionID, inputs...)
		}
	}

	spanCtx, span := r.opts.Telemetry.StartSpan(ctx, spanEventAppend, telemetry.Int("artemis.batch_size", int64(len(inputs))))
	var events []state.Event
	var err error
	switch kind {
	case appendClaimedBatch:
		events, err = r.store.AppendClaimedBatch(spanCtx, sessionID, inputs...)
		// executionID is minted by the committed batch itself (events[0].ID), so
		// this span started before it existed; stamp it at End from the committed
		// event ID so every span of a claimed execution carries executionID.
		if err == nil && span != nil && len(events) > 0 {
			span.SetAttrs(telemetry.Str("artemis.execution_id", events[0].ID))
		}
	case appendReleasingBatch:
		events, err = r.store.AppendReleasingBatch(spanCtx, sessionID, inputs...)
	default:
		events, err = r.store.AppendBatch(spanCtx, sessionID, inputs...)
	}
	span.End(outcomeFromError(spanCtx, err))
	return events, err
}

// beginSimpleSpanTrace starts a span when rec is non-nil and returns a closer
// whose outcome label is evaluated at call time by the caller.
func beginSimpleSpanTrace(rec *telemetry.Recorder, ctx context.Context, name string, attrs ...telemetry.Attr) (context.Context, func(string)) {
	if rec == nil {
		return ctx, noopOutcomeFinish
	}
	sctx, span := rec.StartSpan(ctx, name, attrs...)
	return sctx, func(outcome string) {
		span.End(outcome)
	}
}
