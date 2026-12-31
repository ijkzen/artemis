package telemetry_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/telemetry"
)

// Nil receiver paths are the production default and must allocate nothing per
// operation and never panic, per ADR-0020 memory discipline. Not parallel:
// testing.AllocsPerRun requires GOMAXPROCS control.
func TestNilRecorderAndClosedRecorderHaveZeroAllocations(t *testing.T) {
	ctx := context.Background()
	var nilRec *telemetry.Recorder
	allocs := testing.AllocsPerRun(100, func() {
		_, span := nilRec.StartSpan(ctx, "model.attempt", telemetry.Str("artemis.model_role", "primary"))
		span.SetAttrs(telemetry.Int("artemis.ttft_ms", 1))
		span.End("succeeded")
		nilRec.ObserveContextLoad(time.Millisecond)
	})
	if allocs != 0 {
		t.Fatalf("nil recorder allocated %v objects per operation, want 0", allocs)
	}

	closed := telemetry.New(telemetry.Options{SpanHandler: func(telemetry.SpanRecord) {}})
	if err := closed.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown closed recorder: %v", err)
	}
	allocs = testing.AllocsPerRun(100, func() {
		_, span := closed.StartSpan(ctx, "model.attempt")
		span.End("succeeded")
	})
	if allocs != 0 {
		t.Fatalf("closed recorder StartSpan allocated %v objects, want 0 (must reject before allocation)", allocs)
	}
	if nilRec.MetricsHandler() == nil {
		t.Fatal("nil recorder MetricsHandler returned nil")
	}
	rr := httptest.NewRecorder()
	nilRec.MetricsHandler().ServeHTTP(rr, httptest.NewRequest("GET", "/metrics", nil))
	if rr.Code != 404 {
		t.Fatalf("nil recorder MetricsHandler status = %d, want 404", rr.Code)
	}
}

// Labels and span attributes must never let session IDs, tool call IDs, prompts,
// tool arguments/results, or arbitrary error strings into metric series, and
// sensitive payload keys must not survive on spans at all.
func TestLabelAndAttributeAllowlistsBlockSecretsAndHighCardinality(t *testing.T) {
	t.Parallel()

	const secret = "sk-live-super-secret-canary-123456"
	const sid = "ses_canarysecret123"
	const tcID = "tc_canarytoolsecret"

	var mu sync.Mutex
	var spans []telemetry.SpanRecord
	rec := telemetry.New(telemetry.Options{
		EnableMetrics: true,
		SpanHandler: func(s telemetry.SpanRecord) {
			mu.Lock()
			spans = append(spans, s)
			mu.Unlock()
		},
	})
	defer func() { _ = rec.Shutdown(context.Background()) }()

	ctx, root := rec.StartRoot(context.Background(), "invoke_agent",
		telemetry.Str("artemis.session_id", sid),
		telemetry.Str("artemis.execution_id", "exec_canary123"),
		telemetry.Str("prompt", secret),
		telemetry.Str("arguments", secret),
		telemetry.Str("output", secret),
		telemetry.Str("error_message", secret),
		telemetry.Str("artemis.model", "provider/model-1"),
	)
	_, attempt := rec.StartSpan(ctx, "model.attempt",
		telemetry.Str("artemis.model_role", "primary"),
		telemetry.Str("artemis.cause", "initial"),
		telemetry.Str("artemis.error_code", secret), // not a known enum -> "other"
		telemetry.Str("artemis.ttft_ms", secret),    // non-numeric -> dropped
		telemetry.Int("artemis.step", -5),           // negative -> dropped
		telemetry.Str("artemis.tool_call_id", tcID),
	)
	attempt.End("failed", telemetry.Str("artemis.error_type", "provider blew up "+secret))
	root.End("succeeded")

	// Drive metric helpers with 500 distinct high-cardinality strings; series
	// count must stay bounded by the enum domain rather than growing linearly.
	for i := 0; i < 10; i++ {
		observeHighCard(rec, fmt.Sprintf("%s-warm-%d", secret, i))
	}
	linesAfterWarmup := nonCommentLines(rec.SnapshotMetrics())
	for i := 0; i < 500; i++ {
		observeHighCard(rec, fmt.Sprintf("%s-%d", secret, i))
	}
	linesAfter500 := nonCommentLines(rec.SnapshotMetrics())
	if linesAfter500 != linesAfterWarmup {
		t.Errorf("series line count grew from %d to %d under 500 distinct label values", linesAfterWarmup, linesAfter500)
	}

	snapshot := rec.SnapshotMetrics()
	for _, forbidden := range []string{secret, sid, tcID, "exec_canary123"} {
		if strings.Contains(snapshot, forbidden) {
			t.Errorf("Prometheus snapshot leaked %q:\n%s", forbidden, snapshot)
		}
	}
	for _, forbiddenLabel := range []string{"prompt=", "arguments=", "error_message=", "sessionID=", "session_id=", "toolCallID=", "tool_call_id="} {
		if strings.Contains(snapshot, forbiddenLabel) {
			t.Errorf("Prometheus snapshot contains forbidden label %q", forbiddenLabel)
		}
	}
	for _, want := range []string{
		`artemis_agent_turn_duration_seconds_count{outcome="succeeded"} 1`,
		`artemis_model_attempt_duration_seconds_bucket{model_role="primary",outcome="failed",error_code="other",le="+Inf"} 1`,
		`artemis_tool_permission_duration_seconds_count{tool_kind="other"}`,
		`artemis_model_tokens_total{token_type="input",model_role="other"}`,
	} {
		if !strings.Contains(snapshot, want) {
			t.Errorf("snapshot missing %q:\n%s", want, snapshot)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(spans) != 2 {
		t.Fatalf("captured %d spans, want 2", len(spans))
	}
	byName := map[string]telemetry.SpanRecord{spans[0].Name: spans[0], spans[1].Name: spans[1]}
	rootRec := byName["invoke_agent"]
	attemptRec := byName["model.attempt"]
	for _, raw := range [][]byte{mustJSON(t, rootRec), mustJSON(t, attemptRec)} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("span JSON leaked secret: %s", string(raw))
		}
	}
	if rootRec.SessionID != sid || rootRec.ExecutionID != "exec_canary123" {
		t.Errorf("root identity fields = %q/%q, want inherited session/execution IDs", rootRec.SessionID, rootRec.ExecutionID)
	}
	if attemptRec.ExecutionID != "exec_canary123" || attemptRec.SessionID != sid {
		t.Errorf("child did not inherit session/execution IDs: %+v", attemptRec)
	}
	if attemptRec.ParentSpanID != rootRec.SpanID || attemptRec.TraceID != rootRec.TraceID || attemptRec.ParentSpanID == "" {
		t.Errorf("child lineage = trace %s parent %s, root %s/%s", attemptRec.TraceID, attemptRec.ParentSpanID, rootRec.TraceID, rootRec.SpanID)
	}
	for _, forbiddenKey := range []string{"prompt", "arguments", "output", "error_message"} {
		if _, ok := attemptRec.Attrs[forbiddenKey]; ok {
			t.Errorf("span Attrs contains forbidden key %q", forbiddenKey)
		}
	}
	if _, ok := attemptRec.Attrs["artemis.ttft_ms"]; ok {
		t.Error("non-numeric ttft_ms survived")
	}
	if _, ok := attemptRec.Attrs["artemis.step"]; ok {
		t.Error("negative step survived")
	}
	if got := attemptRec.Attrs["artemis.error_type"]; got != "other" {
		t.Errorf("error_type = %q, want other", got)
	}
	if attemptRec.Attrs["artemis.tool_call_id"] != tcID {
		t.Errorf("span tool_call_id attr = %q, want %q", attemptRec.Attrs["artemis.tool_call_id"], tcID)
	}
}

func observeHighCard(rec *telemetry.Recorder, highCard string) {
	rec.ObserveToolPermission(highCard, time.Millisecond)
	rec.ObserveRetryBackoff(highCard, time.Millisecond)
	rec.ObserveToolCleanup(highCard, time.Millisecond)
	rec.AddTokenUsage(highCard, 10, 5, 0, 1, 1)
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return raw
}

func nonCommentLines(s string) int {
	n := 0
	for _, line := range strings.Split(s, "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			n++
		}
	}
	return n
}

// Two spans on the same trace keep one TraceID; explicit parent override links
// cross-goroutine children to the execution root rather than an enclosing span.
func TestStartSpanWithParentLinksExplicitParent(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	byName := map[string]telemetry.SpanRecord{}
	rec := telemetry.New(telemetry.Options{
		SpanHandler: func(s telemetry.SpanRecord) {
			mu.Lock()
			defer mu.Unlock()
			if s.Name == "tool.call" && byName["tool.call"].SpanID != "" {
				t.Errorf("tool.call emitted more than once")
				return
			}
			byName[s.Name] = s
		},
	})
	defer func() { _ = rec.Shutdown(context.Background()) }()

	_, root := rec.StartRoot(context.Background(), "invoke_agent")
	_, modelCall := rec.StartSpan(telemetry.ContextWithSpan(context.Background(), root), "model.call")
	// tool.call is started from a context that carries model.call, but with
	// explicit parent root (streaming tool layout in the report's tree).
	_, tool := rec.StartSpanWithParent(telemetry.ContextWithSpan(context.Background(), modelCall), root, "tool.call")
	modelCall.End("succeeded")
	tool.End("succeeded")
	tool.End("succeeded") // second End must be a no-op
	root.End("succeeded")

	mu.Lock()
	defer mu.Unlock()
	if len(byName) != 3 {
		t.Fatalf("emitted %d spans, want 3 (double End ignored)", len(byName))
	}
	r, m, toolRec := byName["invoke_agent"], byName["model.call"], byName["tool.call"]
	if m.ParentSpanID != r.SpanID || m.TraceID != r.TraceID {
		t.Errorf("model.call parent = %s/%s, want root %s/%s", m.ParentSpanID, m.TraceID, r.SpanID, r.TraceID)
	}
	if toolRec.ParentSpanID != r.SpanID || toolRec.TraceID != r.TraceID {
		t.Errorf("tool.call parent = %s/%s, want root %s/%s", toolRec.ParentSpanID, toolRec.TraceID, r.SpanID, r.TraceID)
	}
	if r.DurationNs < 0 || m.DurationNs < 0 || toolRec.DurationNs < 0 {
		t.Error("negative span duration recorded")
	}
}

// Exporter errors and panics must be counted and isolated: the worker keeps
// draining subsequent batches and Shutdown stays best-effort.
func TestExporterErrorsAndPanicsAreCountedAndWorkerSurvives(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	var delivered atomic.Int32
	exporter := telemetry.SpanExporterFunc(func(_ context.Context, spans []telemetry.SpanRecord) error {
		n := calls.Add(1)
		switch n {
		case 1:
			return errors.New("injected exporter failure")
		case 2:
			panic("injected exporter panic")
		default:
			delivered.Add(int32(len(spans)))
			return nil
		}
	})
	rec := telemetry.New(telemetry.Options{
		Exporter:      exporter,
		QueueCapacity: 64,
		BatchSize:     1, // one batch per span -> deterministic failure/panic on first two spans
		BatchInterval: time.Millisecond,
		EnableMetrics: true,
	})

	for i := 0; i < 4; i++ {
		_, s := rec.StartRoot(context.Background(), "model.attempt", telemetry.Str("artemis.model_role", "primary"))
		s.End("succeeded")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := rec.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown with failing exporter returned %v, want nil (best-effort export failure)", err)
	}
	if got := delivered.Load(); got != 2 {
		t.Fatalf("healthy exporter calls delivered %d spans, want 2 surviving spans after error+panic", got)
	}
	snapshot := rec.SnapshotMetrics()
	if !strings.Contains(snapshot, `artemis_telemetry_export_errors_total 2`) {
		t.Errorf("expected 2 export errors counted:\n%s", snapshot)
	}
}

// A panicking synchronous SpanHandler is isolated and counted in self-metrics,
// so an observation callback can never crash an agent actor.
func TestSpanHandlerPanicIsIsolatedAndCounted(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	rec := telemetry.New(telemetry.Options{
		SpanHandler: func(telemetry.SpanRecord) {
			if calls.Add(1) == 1 {
				panic("collector panic")
			}
		},
	})
	_, s := rec.StartRoot(context.Background(), "event.append")
	s.End("succeeded")
	_, s2 := rec.StartRoot(context.Background(), "event.append")
	s2.End("succeeded")
	if got := calls.Load(); got != 2 {
		t.Fatalf("handler called %d times, want 2 (second span still delivered after first panic)", got)
	}
	if !strings.Contains(rec.SnapshotMetrics(), `artemis_telemetry_export_errors_total 1`) {
		t.Errorf("expected 1 handler panic error:\n%s", rec.SnapshotMetrics())
	}
}

// A full queue and a permanently hung exporter must never block Span.End and
// must not hang Shutdown beyond the caller's context budget.
func TestFullQueueAndHungExporterNeverBlockExecutionOrShutdown(t *testing.T) {
	t.Parallel()

	entered := make(chan struct{})
	unblock := make(chan struct{})
	var once sync.Once
	exporter := telemetry.SpanExporterFunc(func(context.Context, []telemetry.SpanRecord) error {
		once.Do(func() { close(entered) })
		<-unblock // ignore ctx and block until test cleanup
		return nil
	})
	rec := telemetry.New(telemetry.Options{
		Exporter:      exporter,
		QueueCapacity: 2,
		BatchSize:     1,
		BatchInterval: time.Millisecond,
		EnableMetrics: false, // self-health counters still recorded
	})
	defer func() {
		select {
		case <-unblock:
		default:
			close(unblock)
		}
	}()

	// Trigger the single exporter call that will block until unblock closes.
	_, first := rec.StartRoot(context.Background(), "event.append")
	first.End("succeeded")
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("exporter did not enter first batch within 3s")
	}

	start := time.Now()
	for i := 0; i < 500; i++ {
		_, s := rec.StartRoot(context.Background(), "event.append")
		s.End("succeeded")
	}
	elapsed := time.Since(start)
	if elapsed > 3*time.Second {
		t.Fatalf("500 span starts/ends with full queue took %v, want non-blocking (<3s)", elapsed)
	}

	dropLine := findLine(rec.SnapshotMetrics(), `artemis_telemetry_spans_dropped_total{reason="queue_full"} `)
	if dropLine == "" || strings.HasSuffix(dropLine, " 0") {
		t.Fatalf("expected non-zero queue_full drop counter:\n%s", rec.SnapshotMetrics())
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	shutdownStart := time.Now()
	err := rec.Shutdown(shutdownCtx)
	shutdownElapsed := time.Since(shutdownStart)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown with hung exporter err = %v, want context.DeadlineExceeded", err)
	}
	if shutdownElapsed > 2*time.Second {
		t.Fatalf("Shutdown with hung exporter took %v, want bounded by 100ms ctx", shutdownElapsed)
	}
	close(unblock) // release worker cleanly before test ends
}

// Flush enqueues a FIFO barrier so that when Flush returns every span ended
// before it has been exported; canceled ctx bounds Flush on a full queue.
func TestFlushBarrierExportsAllPriorSpansBeforeReturning(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	exported := 0
	exporter := telemetry.SpanExporterFunc(func(_ context.Context, batch []telemetry.SpanRecord) error {
		mu.Lock()
		exported += len(batch)
		mu.Unlock()
		return nil
	})
	rec := telemetry.New(telemetry.Options{
		Exporter:      exporter,
		QueueCapacity: 1024,
		BatchSize:     128, // large batch so spans stay buffered until Flush forces them out
		BatchInterval: time.Hour,
	})
	defer func() { _ = rec.Shutdown(context.Background()) }()

	const n = 40
	for i := 0; i < n; i++ {
		_, s := rec.StartRoot(context.Background(), "event.append")
		s.End("succeeded")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := rec.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	mu.Lock()
	got := exported
	mu.Unlock()
	if got != n {
		t.Fatalf("after Flush exported span count = %d, want %d (all spans exported before Flush returns)", got, n)
	}

	// Nil and metrics-only recorders Flush immediately with nil.
	var nilRec *telemetry.Recorder
	if err := nilRec.Flush(context.Background()); err != nil {
		t.Errorf("nil recorder Flush err = %v, want nil", err)
	}
	metricsOnly := telemetry.New(telemetry.Options{EnableMetrics: true})
	defer func() { _ = metricsOnly.Shutdown(context.Background()) }()
	if err := metricsOnly.Flush(context.Background()); err != nil {
		t.Errorf("metrics-only recorder Flush err = %v, want nil", err)
	}
}

func findLine(text, prefix string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	return ""
}

// Capacity protection caps active span tracking and records explicit drops.
func TestMaxActiveSpansCapacityCapDropsWithCounter(t *testing.T) {
	t.Parallel()

	rec := telemetry.New(telemetry.Options{
		MaxActiveSpans: 2,
		SpanHandler:    func(telemetry.SpanRecord) {},
	})
	defer func() { _ = rec.Shutdown(context.Background()) }()
	_, s1 := rec.StartRoot(context.Background(), "model.attempt")
	_, s2 := rec.StartRoot(context.Background(), "model.attempt")
	_, s3 := rec.StartRoot(context.Background(), "model.attempt")
	if s3 != nil {
		t.Fatal("third concurrent span exceeded MaxActiveSpans=2, want nil non-recording handle")
	}
	s1.End("succeeded")
	s2.End("succeeded")
	if !strings.Contains(rec.SnapshotMetrics(), `artemis_telemetry_spans_dropped_total{reason="capacity"} 1`) {
		t.Errorf("expected capacity drop = 1:\n%s", rec.SnapshotMetrics())
	}
	// Capacity freed by End allows new spans again.
	_, s4 := rec.StartRoot(context.Background(), "model.attempt")
	if s4 == nil {
		t.Fatal("span after freeing capacity should be admitted")
	}
	s4.End("succeeded")
}

// Shutdown closes still-open spans once as abandoned, drains queued records,
// never double-delivers closed spans, and rejects post-shutdown spans.
func TestRecorderShutdownClosesAbandonedSpansOnceAndDrainsQueue(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var got []telemetry.SpanRecord
	exporter := telemetry.SpanExporterFunc(func(_ context.Context, batch []telemetry.SpanRecord) error {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, batch...)
		return nil
	})
	rec := telemetry.New(telemetry.Options{
		Exporter:      exporter,
		QueueCapacity: 64,
		BatchSize:     64,
		BatchInterval: 20 * time.Millisecond,
	})

	_, closedSpan := rec.StartRoot(context.Background(), "tool.call")
	closedSpan.End("succeeded")
	_, openSpan := rec.StartRoot(context.Background(), "model.attempt")

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = rec.Shutdown(ctx)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent Shutdown[%d] = %v, want nil", i, err)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	bySpanID := map[string][]telemetry.SpanRecord{}
	for _, r := range got {
		bySpanID[r.SpanID] = append(bySpanID[r.SpanID], r)
	}
	if len(bySpanID[closedSpan.SpanID()]) != 1 || bySpanID[closedSpan.SpanID()][0].Outcome != "succeeded" {
		t.Fatalf("closed span deliveries = %+v, want exactly one succeeded", bySpanID[closedSpan.SpanID()])
	}
	abandonedList := bySpanID[openSpan.SpanID()]
	if len(abandonedList) != 1 || abandonedList[0].Outcome != "abandoned" {
		t.Fatalf("open span deliveries = %+v, want one abandoned", abandonedList)
	}
	if !strings.Contains(rec.SnapshotMetrics(), `artemis_telemetry_spans_abandoned_total 1`) {
		t.Errorf("abandoned counter != 1:\n%s", rec.SnapshotMetrics())
	}
	_, after := rec.StartRoot(context.Background(), "model.attempt")
	if after != nil {
		t.Error("StartSpan after Shutdown returned a recording span")
	}
}

// Metrics handler is GET-only, advertises Prometheus content type, and renders
// byte-identical snapshots when no new observations arrive.
func TestMetricsHandlerIsGETOnlyAndDeterministic(t *testing.T) {
	t.Parallel()

	rec := telemetry.New(telemetry.Options{EnableMetrics: true})
	defer func() { _ = rec.Shutdown(context.Background()) }()
	rec.ObserveContextLoad(3 * time.Millisecond)

	first := rec.SnapshotMetrics()
	second := rec.SnapshotMetrics()
	if first != second {
		t.Fatal("SnapshotMetrics output is not deterministic across consecutive calls")
	}

	h := rec.MetricsHandler()
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest("POST", "/metrics", strings.NewReader("x")))
	if rr.Code != 405 || rr.Header().Get("Allow") != "GET" {
		t.Fatalf("POST /metrics = %d (Allow=%q), want 405 GET", rr.Code, rr.Header().Get("Allow"))
	}
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest("GET", "/metrics", nil))
	if rr.Code != 200 {
		t.Fatalf("GET /metrics = %d, want 200", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain; version=0.0.4") {
		t.Fatalf("Content-Type = %q, want Prometheus text 0.0.4", ct)
	}
	if body := rr.Body.String(); !strings.Contains(body, "artemis_agent_context_load_duration_seconds_count 1") {
		t.Fatalf("rendered body missing context_load count:\n%s", body)
	}
}

// JSONL export writes valid JSON lines with 0600 permissions (tightening a
// pre-existing wider file) and appends rather than truncating on reopen.
func TestJSONLExporterWritesPrivateFileAndAppends(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "spans.jsonl")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatalf("precreate spans file: %v", err)
	}

	runOnce := func(id string) {
		exporter, err := telemetry.OpenJSONLExporter(path)
		if err != nil {
			t.Fatalf("OpenJSONLExporter: %v", err)
		}
		// Close the handle even when an assertion below calls t.Fatalf:
		// Windows cannot RemoveAll a file whose handle is still open.
		defer func() { _ = exporter.Close() }()
		info, err := os.Stat(path)
		// Windows file modes only encode the read-only bit (0600 stats as 0666);
		// ACL privacy is not observable through Mode().Perm() there.
		if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
			t.Fatalf("spans file mode = %v (err=%v), want 0600", info, err)
		}
		rec := telemetry.New(telemetry.Options{
			Exporter:      exporter,
			QueueCapacity: 16,
			BatchSize:     8,
			BatchInterval: time.Millisecond,
		})
		_, root := rec.StartRoot(context.Background(), "invoke_agent", telemetry.Str("artemis.execution_id", id))
		root.End("succeeded")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := rec.Shutdown(shutdownCtx); err != nil {
			t.Fatalf("recorder Shutdown: %v", err)
		}
	}

	runOnce("exec_first")
	runOnce("exec_second")

	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open spans file for read: %v", err)
	}
	defer func() { _ = f.Close() }()
	var lines []telemetry.SpanRecord
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		var rec telemetry.SpanRecord
		if err := json.Unmarshal(scanner.Bytes(), &rec); err != nil {
			t.Fatalf("unmarshal span line %q: %v", scanner.Text(), err)
		}
		lines = append(lines, rec)
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan spans file: %v", err)
	}
	if len(lines) != 2 || lines[0].ExecutionID != "exec_first" || lines[1].ExecutionID != "exec_second" {
		t.Fatalf("JSONL lines = %+v, want two appended executions", lines)
	}
}

// Special files (devices, FIFOs) and symlinks are refused before OpenFile so a
// misconfigured path cannot block worker writes or redirect 0600 output.
func TestOpenJSONLExporterRejectsSpecialAndSymlinkPaths(t *testing.T) {
	t.Parallel()

	if _, err := telemetry.OpenJSONLExporter(os.DevNull); err == nil {
		t.Errorf("OpenJSONLExporter(%s) succeeded, want non-regular rejection", os.DevNull)
	}
	if _, err := telemetry.OpenJSONLExporter(""); err == nil {
		t.Error("OpenJSONLExporter(empty) succeeded, want error")
	}

	if runtime.GOOS != "windows" {
		dir := t.TempDir()
		target := filepath.Join(dir, "real.jsonl")
		if err := os.WriteFile(target, nil, 0o600); err != nil {
			t.Fatalf("write target: %v", err)
		}
		link := filepath.Join(dir, "link.jsonl")
		if err := os.Symlink(target, link); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		if _, err := telemetry.OpenJSONLExporter(link); err == nil {
			t.Error("OpenJSONLExporter accepted a symlink path, want rejection")
		}
	}
}
