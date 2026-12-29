// Package telemetry provides Artemis's opt-in, dependency-free runtime tracing
// and low-cardinality metrics primitives.
//
// Privacy and safety invariants:
//   - A nil *Recorder or nil *Span is a zero-allocation no-op (methods return
//     before time.Now or any allocation), matching ADR-0020 memory discipline.
//   - Metric labels pass both a per-metric label-key allowlist and a per-label
//     enum-value allowlist; sessionID/toolCallID never enter metric labels.
//   - Span attributes pass an explicit key allowlist. Prompt text, tool input,
//     tool output, message content, credentials, and raw error strings have no
//     allowed key and cannot be attached.
//   - Exporter calls run on a single background worker with a bounded queue,
//     non-blocking producer enqueue, panic recovery, per-batch timeout, and a
//     context-bounded Shutdown, so exporter failure never alters execution.
package telemetry

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	defaultQueueCapacity  = 2048
	defaultMaxActiveSpans = 4096
	defaultBatchSize      = 64
	defaultBatchInterval  = 50 * time.Millisecond
	defaultExportTimeout  = 2 * time.Second

	maxSpanAttrs     = 32
	maxIDLength      = 64
	maxTextAttrBytes = 128
)

// SpanExporter receives batches of completed spans on the recorder's background
// worker. Implementations must not retain the spans slice after returning.
type SpanExporter interface {
	ExportSpans(ctx context.Context, spans []SpanRecord) error
}

// SpanExporterFunc adapts a function to SpanExporter (useful for tests and
// custom sinks).
type SpanExporterFunc func(context.Context, []SpanRecord) error

// ExportSpans implements SpanExporter.
func (f SpanExporterFunc) ExportSpans(ctx context.Context, spans []SpanRecord) error {
	return f(ctx, spans)
}

// SpanRecord is one immutable, completed span ready for export. It carries
// identifiers, timings, outcome, and filtered scalar attributes only — never
// prompt text, tool arguments/results, or credentials.
type SpanRecord struct {
	TraceID      string            `json:"traceID"`
	SpanID       string            `json:"spanID"`
	ParentSpanID string            `json:"parentSpanID,omitempty"`
	Name         string            `json:"name"`
	SessionID    string            `json:"sessionID,omitempty"`
	ExecutionID  string            `json:"executionID,omitempty"`
	StartMs      int64             `json:"startMs"`
	EndMs        int64             `json:"endMs"`
	DurationNs   int64             `json:"durationNs"`
	Outcome      string            `json:"outcome"`
	Attrs        map[string]string `json:"attrs,omitempty"`
}

// Duration returns the span duration from its monotonic measurement.
func (r SpanRecord) Duration() time.Duration { return time.Duration(r.DurationNs) }

// Options configures a Recorder.
type Options struct {
	QueueCapacity  int
	MaxActiveSpans int
	BatchSize      int
	BatchInterval  time.Duration
	ExportTimeout  time.Duration

	// Exporter, when non-nil, receives spans asynchronously through a bounded
	// non-blocking queue and one background worker.
	Exporter SpanExporter
	// SpanHandler, when non-nil, is called synchronously at Span.End outside all
	// recorder locks, wrapped in panic recovery. It is used for in-process
	// collectors (such as artemisd run) and tests; no goroutine is spawned for it.
	SpanHandler func(SpanRecord)
	// EnableMetrics turns on business histograms/counters. Recorder self-health
	// metrics (dropped/abandoned/export errors) are always tracked.
	EnableMetrics bool
}

// Recorder coordinates span creation, bounded active tracking, metrics, and
// span export. A nil *Recorder is safe to use on every method.
type Recorder struct {
	maxActive     int
	batchSize     int
	batchInterval time.Duration
	exportTimeout time.Duration

	metrics     *metricsRegistry
	exporter    SpanExporter
	spanHandler func(SpanRecord)

	mu     sync.Mutex
	active map[*Span]struct{}

	queue     chan spanQueueItem
	stopCh    chan struct{}
	doneCh    chan struct{}
	stopped   atomic.Bool // worker exited; stop enqueueing
	closed    atomic.Bool // Shutdown started; refuse new spans
	workerErr error       // written by worker before close(doneCh)

	shutdownOnce sync.Once
	shutdownDone chan struct{}
	shutdownErr  error
}

// New creates a Recorder. When neither Exporter nor SpanHandler is set and
// EnableMetrics is true, the recorder records metrics only and spawns no
// goroutines. When only SpanHandler/EnableMetrics are used (no Exporter), no
// background goroutine or queue is created at all.
func New(opts Options) *Recorder {
	maxActive := opts.MaxActiveSpans
	if maxActive <= 0 {
		maxActive = defaultMaxActiveSpans
	}
	qcap := opts.QueueCapacity
	if qcap <= 0 {
		qcap = defaultQueueCapacity
	}
	batchSize := opts.BatchSize
	if batchSize <= 0 {
		batchSize = defaultBatchSize
	}
	interval := opts.BatchInterval
	if interval <= 0 {
		interval = defaultBatchInterval
	}
	exportTimeout := opts.ExportTimeout
	if exportTimeout <= 0 {
		exportTimeout = defaultExportTimeout
	}

	r := &Recorder{
		maxActive:     maxActive,
		batchSize:     batchSize,
		batchInterval: interval,
		exportTimeout: exportTimeout,
		metrics:       newMetricsRegistry(opts.EnableMetrics),
		exporter:      opts.Exporter,
		spanHandler:   opts.SpanHandler,
		active:        make(map[*Span]struct{}),
		shutdownDone:  make(chan struct{}),
	}
	if opts.Exporter != nil {
		r.queue = make(chan spanQueueItem, qcap)
		r.stopCh = make(chan struct{})
		r.doneCh = make(chan struct{})
		go r.runWorker()
	}
	return r
}

// MetricsHandler returns a GET-only Prometheus text handler rendering this
// recorder's metrics. It never touches http.DefaultServeMux.
func (r *Recorder) MetricsHandler() http.Handler {
	if r == nil {
		return http.NotFoundHandler()
	}
	return r.metricsHandler()
}

// SnapshotMetrics renders the Prometheus text exposition in memory.
func (r *Recorder) SnapshotMetrics() string {
	if r == nil || r.metrics == nil {
		return ""
	}
	return r.metrics.snapshot()
}

type spanContextKey struct{}

// ContextWithSpan returns a context carrying span as the current span. A nil or
// non-recording span returns ctx unchanged without allocating.
func ContextWithSpan(ctx context.Context, span *Span) context.Context {
	if span == nil || span.rec == nil {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, spanContextKey{}, span)
}

// SpanFromContext returns the current span in ctx, or nil.
func SpanFromContext(ctx context.Context) *Span {
	if ctx == nil {
		return nil
	}
	span, _ := ctx.Value(spanContextKey{}).(*Span)
	return span
}

// StartSpan starts a child of the span in ctx (or a new root trace if ctx has no
// span). Parent's sessionID/executionID are inherited at start.
func (r *Recorder) StartSpan(ctx context.Context, name string, attrs ...Attr) (context.Context, *Span) {
	return r.StartSpanWithParent(ctx, SpanFromContext(ctx), name, attrs...)
}

// StartSpanWithParent starts a span with an explicit logical parent. A nil
// parent starts a new root trace; ctx's span (if any) is not used as parent, but
// other ctx values are preserved.
func (r *Recorder) StartSpanWithParent(ctx context.Context, parent *Span, name string, attrs ...Attr) (context.Context, *Span) {
	if r == nil || r.closed.Load() {
		return ctx, nil
	}
	s := &Span{
		rec:   r,
		name:  name,
		start: time.Now(),
		attrs: make(map[string]string, min(len(attrs)+2, maxSpanAttrs)),
	}
	if parent != nil && parent.rec != nil && parent.traceID != "" {
		parent.mu.Lock()
		s.traceID = parent.traceID
		s.parentSpanID = parent.spanID
		s.sessionID = parent.sessionID
		s.executionID = parent.executionID
		parent.mu.Unlock()
	}
	if s.traceID == "" {
		s.traceID = newTraceID()
	}
	s.spanID = newSpanID()

	// Apply initial attributes BEFORE publishing into r.active: Shutdown can
	// snapshot r.active concurrently and call s.End("abandoned"), which shares
	// s.attrs with handlers/exporters under the invariant that attrs are never
	// mutated after End. s is still private to this goroutine here, so no lock
	// is needed on s yet.
	s.applyAttrsLocked(attrs)

	r.mu.Lock()
	if r.closed.Load() {
		r.mu.Unlock()
		return ctx, nil
	}
	if len(r.active) >= r.maxActive {
		r.mu.Unlock()
		r.metrics.addCounter("artemis.telemetry.spans.dropped", 1, "capacity")
		return ctx, nil
	}
	r.active[s] = struct{}{}
	r.mu.Unlock()

	return ContextWithSpan(ctx, s), s
}

// StartRoot starts a new root span trace regardless of any span stored in ctx.
func (r *Recorder) StartRoot(ctx context.Context, name string, attrs ...Attr) (context.Context, *Span) {
	return r.StartSpanWithParent(ctx, nil, name, attrs...)
}

// Span is one open span. All methods are safe on a nil *Span. SetAttrs and End
// may be called from different goroutines; once End begins, later SetAttrs
// calls are ignored so exported attributes are immutable.
type Span struct {
	rec          *Recorder
	traceID      string
	spanID       string
	parentSpanID string
	name         string
	start        time.Time

	mu          sync.Mutex
	attrs       map[string]string
	sessionID   string
	executionID string
	ended       bool
}

// TraceID returns the span's trace ID (empty for nil spans).
func (s *Span) TraceID() string {
	if s == nil {
		return ""
	}
	return s.traceID
}

// SpanID returns the span's ID (empty for nil spans).
func (s *Span) SpanID() string {
	if s == nil {
		return ""
	}
	return s.spanID
}

// StartTime returns the span's monotonic start timestamp (zero for nil spans).
func (s *Span) StartTime() time.Time {
	if s == nil {
		return time.Time{}
	}
	return s.start
}

// SetAttrs attaches filtered allowlisted attributes to an open span.
func (s *Span) SetAttrs(attrs ...Attr) {
	if s == nil || s.rec == nil {
		return
	}
	s.mu.Lock()
	if !s.ended {
		s.applyAttrsLocked(attrs)
	}
	s.mu.Unlock()
}

func (s *Span) applyAttrsLocked(attrs []Attr) {
	for _, a := range attrs {
		switch a.Key {
		case "artemis.session_id":
			if v := cleanToken(a.Value, maxIDLength); v != "" {
				s.sessionID = v
			}
		case "artemis.execution_id":
			if v := cleanToken(a.Value, maxIDLength); v != "" {
				s.executionID = v
			}
		default:
			val, ok := normalizeSpanAttr(a.Key, a.Value)
			if !ok {
				continue
			}
			if _, exists := s.attrs[a.Key]; !exists && len(s.attrs) >= maxSpanAttrs {
				continue
			}
			s.attrs[a.Key] = val
		}
	}
}

// End closes the span exactly once. outcome is normalized to the fixed outcome
// enum. It never performs I/O on the caller goroutine in async exporter mode and
// never blocks on a full export queue.
func (s *Span) End(outcome string, attrs ...Attr) {
	if s == nil || s.rec == nil {
		return
	}
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended = true
	s.applyAttrsLocked(attrs)
	end := time.Now()
	d := end.Sub(s.start)
	if d < 0 {
		d = 0
	}
	outcome = normalizeOutcome(outcome)
	rec := SpanRecord{
		TraceID:      s.traceID,
		SpanID:       s.spanID,
		ParentSpanID: s.parentSpanID,
		Name:         s.name,
		SessionID:    s.sessionID,
		ExecutionID:  s.executionID,
		StartMs:      s.start.UnixMilli(),
		EndMs:        end.UnixMilli(),
		DurationNs:   int64(d),
		Outcome:      outcome,
		Attrs:        s.attrs, // immutable once s.ended is true; shared, never mutated again
	}
	attrsSnapshot := s.attrs
	s.mu.Unlock()

	r := s.rec
	r.mu.Lock()
	delete(r.active, s)
	r.mu.Unlock()

	r.observeSpanDuration(s.name, attrsSnapshot, outcome, d)

	if r.spanHandler != nil {
		r.handlerDeliver(rec)
	}
	if r.exporter != nil && !r.stopped.Load() {
		select {
		case r.queue <- spanQueueItem{rec: rec}:
		default:
			r.metrics.addCounter("artemis.telemetry.spans.dropped", 1, "queue_full")
		}
	}
}

type spanQueueItem struct {
	rec     SpanRecord
	barrier chan struct{}
}

// Flush blocks until all span records enqueued before this call have been
// exported (OTel ForceFlush semantics for the background exporter). It is
// intended for control/benchmark threads, never the execution hot path. Nil
// recorder, nil exporter, or an already-closed recorder returns nil; if a
// concurrent Shutdown causes the worker to exit before consuming this barrier,
// Flush unblocks on worker exit and returns nil rather than hanging forever.
func (r *Recorder) Flush(ctx context.Context) error {
	if r == nil || r.exporter == nil || r.closed.Load() || r.stopped.Load() {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	bar := make(chan struct{})
	item := spanQueueItem{barrier: bar}
	select {
	case r.queue <- item:
	case <-r.doneCh: // worker already exited (Shutdown drained): never orphan a barrier
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-bar:
		return nil
	case <-r.doneCh: // worker exited before consuming barrier: Flush is best-effort on closed
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Shutdown stops accepting new spans, closes any still-open spans as
// "abandoned" (each closed span is still delivered to the handler/exporter),
// drains queued spans on a best-effort basis bounded by ctx, and closes the
// exporter. It never panics and is idempotent and safe for concurrent callers.
func (r *Recorder) Shutdown(ctx context.Context) error {
	if r == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	r.shutdownOnce.Do(func() {
		defer close(r.shutdownDone)
		r.closed.Store(true)

		r.mu.Lock()
		open := make([]*Span, 0, len(r.active))
		for s := range r.active {
			open = append(open, s)
		}
		r.mu.Unlock()

		if len(open) > 0 {
			r.metrics.addCounter("artemis.telemetry.spans.abandoned", uint64(len(open)))
			for _, s := range open {
				s.End("abandoned")
			}
		}

		if r.exporter != nil {
			close(r.stopCh)
			select {
			case <-r.doneCh:
				r.shutdownErr = r.workerErr
			case <-ctx.Done():
				r.shutdownErr = ctx.Err()
			}
		}
	})

	select {
	case <-r.shutdownDone:
		return r.shutdownErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Recorder) runWorker() {
	batch := make([]SpanRecord, 0, r.batchSize)
	var timer *time.Timer
	var timerC <-chan time.Time

	exportBatch := func() {
		if len(batch) == 0 {
			return
		}
		r.exportBatch(batch)
		for i := range batch {
			batch[i] = SpanRecord{} // release Attr map references promptly
		}
		batch = batch[:0]
	}
	flush := func() {
		stopTimer(timer)
		timerC = nil
		exportBatch()
	}

	for {
		select {
		case item := <-r.queue:
			if item.barrier != nil {
				flush()
				close(item.barrier)
				continue
			}
			batch = append(batch, item.rec)
			if len(batch) >= r.batchSize {
				flush()
			} else if timerC == nil {
				if timer == nil {
					timer = time.NewTimer(r.batchInterval)
				} else {
					timer.Reset(r.batchInterval)
				}
				timerC = timer.C
			}
		case <-timerC:
			flush()
		case <-r.stopCh:
			stopTimer(timer)
			timerC = nil
			// Producers have closed or stopped enqueueing new spans once closed was
			// set; drain whatever is currently queued without blocking forever.
			for {
				select {
				case item := <-r.queue:
					if item.barrier != nil {
						exportBatch()
						close(item.barrier)
						continue
					}
					batch = append(batch, item.rec)
					if len(batch) >= r.batchSize {
						exportBatch()
					}
					continue
				default:
				}
				break
			}
			exportBatch()
			r.workerErr = r.closeExporter()
			r.stopped.Store(true)
			close(r.doneCh)
			return
		}
	}
}

func (r *Recorder) exportBatch(spans []SpanRecord) {
	ctx, cancel := context.WithTimeout(context.Background(), r.exportTimeout)
	err := callExporter(r.exporter, ctx, spans)
	cancel()
	if err != nil {
		r.metrics.incrementSelf("artemis.telemetry.export.errors")
	}
}

func (r *Recorder) closeExporter() (err error) {
	closer, ok := r.exporter.(interface{ Close() error })
	if !ok {
		return nil
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			r.metrics.incrementSelf("artemis.telemetry.export.errors")
			err = fmt.Errorf("telemetry: exporter Close panic: %v", recovered)
		}
	}()
	if closeErr := closer.Close(); closeErr != nil {
		r.metrics.incrementSelf("artemis.telemetry.export.errors")
		return fmt.Errorf("telemetry: close exporter: %w", closeErr)
	}
	return nil
}

func callExporter(exporter SpanExporter, ctx context.Context, spans []SpanRecord) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("telemetry: exporter panic: %v", recovered)
		}
	}()
	return exporter.ExportSpans(ctx, spans)
}

func (r *Recorder) handlerDeliver(rec SpanRecord) {
	defer func() {
		if recover() != nil {
			r.metrics.incrementSelf("artemis.telemetry.export.errors")
		}
	}()
	r.spanHandler(rec)
}

func stopTimer(t *time.Timer) {
	if t == nil {
		return
	}
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
}

// Typed metric helpers avoid allocating label maps at agent call sites.

// ObserveTurnDuration records one execution root duration metric directly
// (used only when the root span itself was shed by capacity and has no span
// metric to emit, avoiding double counting recorded roots).
func (r *Recorder) ObserveTurnDuration(outcome string, d time.Duration) {
	if r == nil {
		return
	}
	r.metrics.observeDuration("artemis.agent.turn.duration", d, outcome)
}

// ObserveContextLoad records one loadConversation duration.
func (r *Recorder) ObserveContextLoad(d time.Duration) {
	if r == nil {
		return
	}
	r.metrics.observeDuration("artemis.agent.context_load.duration", d)
}

// ObserveToolPermission records Gate.Authorize time for a tool.
func (r *Recorder) ObserveToolPermission(toolName string, d time.Duration) {
	if r == nil {
		return
	}
	r.metrics.observeDuration("artemis.tool.permission.duration", d, toolName)
}

// ObserveToolCleanup records stepTools.stop join duration.
func (r *Recorder) ObserveToolCleanup(outcome string, d time.Duration) {
	if r == nil {
		return
	}
	r.metrics.observeDuration("artemis.tool.cleanup.duration", d, outcome)
}

// ObserveRetryBackoff records one backoff sleep duration by model role.
func (r *Recorder) ObserveRetryBackoff(role string, d time.Duration) {
	if r == nil {
		return
	}
	r.metrics.observeDuration("artemis.model.retry.backoff.duration", d, role)
}

// ObserveModelCallAttempts records how many physical attempts a logical call took.
func (r *Recorder) ObserveModelCallAttempts(role string, attempts int64) {
	if r == nil {
		return
	}
	r.metrics.observeAttempts("artemis.model.call.attempts", attempts, role)
}

// ObserveProviderAdmissionWait records one strict provider admission queue
// wait with outcome "granted" or "aborted" (labels normalized to allowlist).
func (r *Recorder) ObserveProviderAdmissionWait(outcome string, d time.Duration) {
	if r == nil {
		return
	}
	r.metrics.observeDuration("artemis.provider.admission.queue_wait.duration", d, outcome)
}

// AddProviderAdmissionAttempt records one physical provider attempt settled
// with a controller signal (kind: primary/compaction/title/generate; outcome:
// succeeded/throttled/failed_transient/ended).
func (r *Recorder) AddProviderAdmissionAttempt(kind, outcome string) {
	if r == nil {
		return
	}
	r.metrics.addCounter("artemis.provider.admission.attempts", 1, kind, outcome)
}

// AddBudgetExceeded records one hard tree budget trip for a dimension
// (steps/tokens/cost_usd/wall_clock).
func (r *Recorder) AddBudgetExceeded(dimension string) {
	if r == nil {
		return
	}
	r.metrics.addCounter("artemis.agent.budget.exceeded", 1, dimension)
}

// ObserveModelAttemptTimings records TTFT / first-event / first-text / max-idle
// stream timings once per completed physical attempt.
func (r *Recorder) ObserveModelAttemptTimings(role string, ttft, firstEvent, firstText, maxIdle time.Duration, hasTTFT, hasFirstEvent, hasFirstText bool) {
	if r == nil {
		return
	}
	if hasTTFT {
		r.metrics.observeDuration("artemis.model.attempt.ttft", ttft, role)
	}
	if hasFirstEvent {
		r.metrics.observeDuration("artemis.model.attempt.time_to_first_provider_event", firstEvent, role)
	}
	if hasFirstText {
		r.metrics.observeDuration("artemis.model.attempt.time_to_first_text", firstText, role)
	}
	if maxIdle >= 0 {
		r.metrics.observeDuration("artemis.model.attempt.stream_max_idle", maxIdle, role)
	}
}

// AddTokenUsage adds provider-reported token counts once per physical attempt.
// Zero or negative counts are ignored.
func (r *Recorder) AddTokenUsage(role string, input, output, reasoning, cacheRead, cacheWrite int64) {
	if r == nil {
		return
	}
	if input > 0 {
		r.metrics.addCounter("artemis.model.tokens", uint64(input), "input", role)
	}
	if output > 0 {
		r.metrics.addCounter("artemis.model.tokens", uint64(output), "output", role)
	}
	if reasoning > 0 {
		r.metrics.addCounter("artemis.model.tokens", uint64(reasoning), "reasoning", role)
	}
	if cacheRead > 0 {
		r.metrics.addCounter("artemis.model.tokens", uint64(cacheRead), "cache_read", role)
	}
	if cacheWrite > 0 {
		r.metrics.addCounter("artemis.model.tokens", uint64(cacheWrite), "cache_write", role)
	}
}

// Attr is a single key/value span attribute. Value is always a string so
// filtering is uniform; Int formats integer attributes.
type Attr struct {
	Key   string
	Value string
}

// Str builds a string attribute.
func Str(key, value string) Attr { return Attr{Key: key, Value: value} }

// Int builds a non-negative integer attribute (negative values are dropped).
func Int(key string, value int64) Attr {
	return Attr{Key: key, Value: strconv.FormatInt(value, 10)}
}

func normalizeSpanAttr(key, value string) (string, bool) {
	switch key {
	case "gen_ai.operation.name":
		return genAIOperationNormalizer(value), true
	case "artemis.model_role":
		return normalizeModelRole(value), true
	case "artemis.cause":
		return normalizeCause(value), true
	case "artemis.trigger":
		return normalizeTrigger(value), true
	case "artemis.error_code":
		return normalizeErrorCode(value), true
	case "artemis.error_type":
		return normalizeErrorType(value), true
	case "artemis.finish_reason":
		return normalizeFinishReason(value), true
	case "artemis.interrupt_reason":
		return normalizeInterruptReason(value), true
	case "artemis.message_id", "artemis.tool_call_id", "artemis.workspace_id":
		v := cleanToken(value, maxIDLength)
		return v, v != ""
	case "artemis.model", "gen_ai.request.model", "artemis.tool_name":
		v := cleanText(value, maxTextAttrBytes)
		return v, v != ""
	case "gen_ai.usage.input_tokens", "gen_ai.usage.output_tokens", "gen_ai.usage.reasoning_tokens",
		"gen_ai.usage.cache_read_tokens", "gen_ai.usage.cache_write_tokens",
		"artemis.step", "artemis.attempt_index", "artemis.batch_size",
		"artemis.total_ms", "artemis.queue_ms", "artemis.context_build_ms", "artemis.compaction_ms",
		"artemis.model_ms", "artemis.tool_ms", "artemis.retry_backoff_ms", "artemis.unaccounted_ms",
		"artemis.context_loads", "artemis.model_calls", "artemis.model_attempts", "artemis.retries",
		"artemis.continuations", "artemis.repetition_resends", "artemis.overflow_compactions",
		"artemis.compactions", "artemis.compaction_attempts", "artemis.attempts",
		"artemis.prepare_ms", "artemis.permission_ms", "artemis.run_ms",
		"artemis.ttft_ms", "artemis.first_provider_event_ms", "artemis.first_text_ms",
		"artemis.stream_max_idle_ms", "artemis.backoff_ms", "artemis.outcome_unknown_tools",
		"artemis.committed_result_recoveries":
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil || n < 0 {
			return "", false
		}
		return strconv.FormatInt(n, 10), true
	default:
		// Includes prompt/text/input/output/content/result/arguments/error_message
		// and sessionID/toolCallID under non-standard keys: always refused.
		return "", false
	}
}

func cleanToken(value string, maxBytes int) string {
	return cleanText(value, maxBytes)
}

func cleanText(value string, maxBytes int) string {
	var b strings.Builder
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			continue // strip control characters and newlines
		}
		if b.Len()+utf8.RuneLen(r) > maxBytes {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

func newTraceID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		binary.BigEndian.PutUint64(b[:8], uint64(time.Now().UnixNano()))
		binary.BigEndian.PutUint64(b[8:], fallbackIDCounter.Add(1))
	}
	return fmt.Sprintf("%x", b[:])
}

func newSpanID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		binary.BigEndian.PutUint64(b[:], uint64(time.Now().UnixNano())^fallbackIDCounter.Add(1))
	}
	return fmt.Sprintf("%x", b[:])
}

var fallbackIDCounter atomic.Uint64

// observeSpanDuration maps built-in span names to their duration histograms.
func (r *Recorder) observeSpanDuration(name string, attrs map[string]string, outcome string, d time.Duration) {
	switch name {
	case "invoke_agent":
		r.metrics.observeDuration("artemis.agent.turn.duration", d, outcome)
	case "context.build":
		r.metrics.observeDuration("artemis.agent.context_build.duration", d, outcome)
	case "compaction":
		r.metrics.observeDuration("artemis.agent.compaction.duration", d, attrs["artemis.trigger"], outcome)
	case "model.call":
		r.metrics.observeDuration("artemis.model.call.duration", d, attrs["artemis.model_role"], outcome)
	case "model.attempt":
		errCode := ""
		if outcome == "failed" {
			errCode = attrs["artemis.error_code"]
			if errCode == "" {
				errCode = "other"
			}
		}
		r.metrics.observeDuration("artemis.model.attempt.duration", d, attrs["artemis.model_role"], outcome, errCode)
	case "tool.call":
		r.metrics.observeDuration("artemis.tool.execution.duration", d, attrs["artemis.tool_name"], outcome)
	case "snapshot.capture":
		r.metrics.observeDuration("artemis.agent.snapshot_capture.duration", d, outcome)
	case "event.append":
		r.metrics.observeDuration("artemis.agent.event_append.duration", d, outcome)
	}
}
