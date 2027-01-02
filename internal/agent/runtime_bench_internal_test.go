package agent

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/telemetry"
	"github.com/ijkzen/artemis/protocol"
	"modernc.org/sqlite"
)

// --- SQL tap: exact SQL statement, row, and driver.Value byte counts plus
// optional ctx-aware delay on matching queries (for store fault benchmarks).
// Uses modernc's documented connector interposition and forwards every
// optional driver interface so database/sql never falls back to context-free
// calls. ---

type benchSQLTap struct {
	queries    atomic.Int64
	rows       atomic.Int64
	valueByte  atomic.Int64
	delayNS    atomic.Int64                                                                         // >0 delays matching queries by this duration
	delayed    atomic.Int64                                                                         // number of queries that actually applied a delay
	delaySub   string                                                                               // substring required in SQL to delay (immutable after setup)
	matchDelay func(query string, args []driver.NamedValue, isExec bool) bool                       // optional custom delay matcher; overrides delaySub when non-nil (immutable after setup)
	beforeHook func(ctx context.Context, query string, args []driver.NamedValue, isExec bool) error // optional pre-query gate/hook (immutable after setup)
}

func (t *benchSQLTap) totals() (q, rows, bytes int64) {
	if t == nil {
		return 0, 0, 0
	}
	return t.queries.Load(), t.rows.Load(), t.valueByte.Load()
}

func (t *benchSQLTap) beforeQuery(ctx context.Context, query string, args []driver.NamedValue, isExec bool) error {
	if t == nil {
		return nil
	}
	t.queries.Add(1)
	if t.beforeHook != nil {
		if err := t.beforeHook(ctx, query, args, isExec); err != nil {
			return err
		}
	}
	delay := t.delayNS.Load()
	if delay <= 0 {
		return nil
	}
	matched := false
	if t.matchDelay != nil {
		matched = t.matchDelay(query, args, isExec)
	} else {
		matched = t.delaySub != "" && strings.Contains(query, t.delaySub)
	}
	if !matched {
		return nil
	}
	t.delayed.Add(1)
	timer := time.NewTimer(time.Duration(delay))
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (t *benchSQLTap) afterRow(values []driver.Value) {
	if t == nil {
		return
	}
	t.rows.Add(1)
	var n int64
	for _, v := range values {
		switch x := v.(type) {
		case string:
			n += int64(len(x))
		case []byte:
			n += int64(len(x))
		}
	}
	t.valueByte.Add(n)
}

type benchSQLConnector struct {
	driver.Connector
	tap *benchSQLTap
}

func (c benchSQLConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &benchSQLConn{inner: conn, tap: c.tap}, nil
}

type benchSQLStmt struct {
	inner driver.Stmt
	query string
	tap   *benchSQLTap
}

type benchSQLRows struct {
	inner driver.Rows
	tap   *benchSQLTap
}

func (r *benchSQLRows) Columns() []string { return r.inner.Columns() }
func (r *benchSQLRows) Close() error      { return r.inner.Close() }
func (r *benchSQLRows) Next(dest []driver.Value) error {
	err := r.inner.Next(dest)
	if err == nil {
		r.tap.afterRow(dest)
	}
	return err
}

type benchSQLTx struct{ inner driver.Tx }

func (tx benchSQLTx) Commit() error   { return tx.inner.Commit() }
func (tx benchSQLTx) Rollback() error { return tx.inner.Rollback() }

type benchSQLConn struct {
	inner driver.Conn
	tap   *benchSQLTap
}

var (
	_ driver.Conn               = (*benchSQLConn)(nil)
	_ driver.ConnPrepareContext = (*benchSQLConn)(nil)
	_ driver.ConnBeginTx        = (*benchSQLConn)(nil)
	_ driver.ExecerContext      = (*benchSQLConn)(nil)
	_ driver.QueryerContext     = (*benchSQLConn)(nil)
	_ driver.Pinger             = (*benchSQLConn)(nil)
	_ driver.SessionResetter    = (*benchSQLConn)(nil)
	_ driver.Validator          = (*benchSQLConn)(nil)
	_ driver.StmtExecContext    = (*benchSQLStmt)(nil)
	_ driver.StmtQueryContext   = (*benchSQLStmt)(nil)
)

func (c *benchSQLConn) Unwrap() any { return c.inner }

func (c *benchSQLConn) Prepare(query string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), query)
}

func (c *benchSQLConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	pc, ok := c.inner.(driver.ConnPrepareContext)
	if !ok {
		return nil, errors.New("benchSQLConn: inner driver lacks PrepareContext")
	}
	s, err := pc.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	return &benchSQLStmt{inner: s, query: query, tap: c.tap}, nil
}

func (c *benchSQLConn) Close() error { return c.inner.Close() }

func (c *benchSQLConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *benchSQLConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	bt, ok := c.inner.(driver.ConnBeginTx)
	if !ok {
		return nil, errors.New("benchSQLConn: inner driver lacks BeginTx")
	}
	tx, err := bt.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return benchSQLTx{inner: tx}, nil
}

func (c *benchSQLConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if err := c.tap.beforeQuery(ctx, query, args, true); err != nil {
		return nil, err
	}
	return c.inner.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func (c *benchSQLConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if err := c.tap.beforeQuery(ctx, query, args, false); err != nil {
		return nil, err
	}
	rows, err := c.inner.(driver.QueryerContext).QueryContext(ctx, query, args)
	if err != nil {
		return nil, err
	}
	return &benchSQLRows{inner: rows, tap: c.tap}, nil
}

func (c *benchSQLConn) Ping(ctx context.Context) error {
	p, ok := c.inner.(driver.Pinger)
	if !ok {
		return nil
	}
	return p.Ping(ctx)
}

func (c *benchSQLConn) ResetSession(ctx context.Context) error {
	r, ok := c.inner.(driver.SessionResetter)
	if !ok {
		return nil
	}
	return r.ResetSession(ctx)
}

func (c *benchSQLConn) IsValid() bool {
	v, ok := c.inner.(driver.Validator)
	if !ok {
		return true
	}
	return v.IsValid()
}

func (s *benchSQLStmt) Close() error  { return s.inner.Close() }
func (s *benchSQLStmt) NumInput() int { return s.inner.NumInput() }

func (s *benchSQLStmt) Exec(args []driver.Value) (driver.Result, error) {
	return s.ExecContext(context.Background(), namedArgsFromValues(args))
}

func (s *benchSQLStmt) Query(args []driver.Value) (driver.Rows, error) {
	return s.QueryContext(context.Background(), namedArgsFromValues(args))
}

func (s *benchSQLStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	if err := s.tap.beforeQuery(ctx, s.query, args, true); err != nil {
		return nil, err
	}
	ec, ok := s.inner.(driver.StmtExecContext)
	if !ok {
		return nil, errors.New("benchSQLStmt: inner statement lacks StmtExecContext")
	}
	return ec.ExecContext(ctx, args)
}

func (s *benchSQLStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	if err := s.tap.beforeQuery(ctx, s.query, args, false); err != nil {
		return nil, err
	}
	qc, ok := s.inner.(driver.StmtQueryContext)
	if !ok {
		return nil, errors.New("benchSQLStmt: inner statement lacks StmtQueryContext")
	}
	rows, err := qc.QueryContext(ctx, args)
	if err != nil {
		return nil, err
	}
	return &benchSQLRows{inner: rows, tap: s.tap}, nil
}

func namedArgsFromValues(vals []driver.Value) []driver.NamedValue {
	out := make([]driver.NamedValue, len(vals))
	for i, v := range vals {
		out[i] = driver.NamedValue{Ordinal: i + 1, Value: v}
	}
	return out
}

func benchOpenDBWithTap(tap *benchSQLTap) func(string) (*sql.DB, error) {
	return func(dsn string) (*sql.DB, error) {
		conn, err := sqlite.NewConnector(dsn)
		if err != nil {
			return nil, err
		}
		return sql.OpenDB(benchSQLConnector{Connector: conn, tap: tap}), nil
	}
}

// --- Shared internal benchmark fixtures (testing.TB so fixture tests run
// the exact builders used by benchmarks) ---

type intBenchProvider struct {
	fn    func(ctx context.Context, call int, req provider.Request) (provider.Stream, error)
	calls atomic.Int64
}

func (p *intBenchProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	call := int(p.calls.Add(1)) - 1
	return p.fn(ctx, call, req)
}

type intBenchStream struct {
	events []provider.Event
	idx    int
}

func (s *intBenchStream) Next(context.Context) (provider.Event, error) {
	if s.idx >= len(s.events) {
		return nil, io.EOF
	}
	ev := s.events[s.idx]
	s.idx++
	return ev, nil
}

func (s *intBenchStream) Close() error { return nil }

func intTextEvents(text string, usage *provider.Usage) []provider.Event {
	out := make([]provider.Event, 0, 4)
	if text != "" {
		out = append(out, &provider.TextDelta{Text: text})
	}
	if usage != nil {
		out = append(out, usage)
	}
	out = append(out, &provider.Finish{Reason: "stop"})
	return out
}

func intBenchValidSummary() string {
	var b strings.Builder
	b.WriteString("# Session summary\n\n")
	for _, h := range compactionHeadings {
		b.WriteString("## " + h + "\nBench summary.\n\n")
	}
	return b.String()
}

func intBenchDefaultProvider() *intBenchProvider {
	return &intBenchProvider{fn: func(ctx context.Context, _ int, _ provider.Request) (provider.Stream, error) {
		kind := ""
		if scope, ok := provider.HTTPHookScopeFromContext(ctx); ok {
			kind = scope.Kind
		}
		if kind == string(hookRequestKindCompactionStr) {
			return &intBenchStream{events: intTextEvents(intBenchValidSummary(), &provider.Usage{InputTokens: 200, OutputTokens: 40, TotalTokens: 240})}, nil
		}
		return &intBenchStream{events: intTextEvents("bench answer", &provider.Usage{InputTokens: 40, OutputTokens: 8, TotalTokens: 48})}, nil
	}}
}

// Avoid importing internal/hook solely for a string constant comparison.
const hookRequestKindCompactionStr = "compaction"

func openIntBenchStore(tb testing.TB, dir string, tap *benchSQLTap) (*state.Store, *state.Workspace, *state.Session) {
	tb.Helper()
	ctx := context.Background()
	var (
		store *state.Store
		err   error
	)
	if tap != nil {
		store, err = state.OpenWithOptions(ctx, dir, state.OpenOptions{OpenDB: benchOpenDBWithTap(tap)})
	} else {
		store, err = state.Open(ctx, dir)
	}
	if err != nil {
		tb.Fatalf("state.Open: %v", err)
	}
	wsRoot := filepath.Join(dir, "ws")
	if err := os.MkdirAll(wsRoot, 0o700); err != nil {
		_ = store.Close()
		tb.Fatalf("mkdir workspace: %v", err)
	}
	ws, err := store.RegisterWorkspace(ctx, wsRoot)
	if err != nil {
		_ = store.Close()
		tb.Fatalf("RegisterWorkspace: %v", err)
	}
	session, err := store.CreateSession(ctx, ws.ID, "")
	if err != nil {
		_ = store.Close()
		tb.Fatalf("CreateSession: %v", err)
	}
	return store, ws, session
}

// seedIntBenchHistory appends count user/assistant messages in bulk durable
// AppendBatch transactions using the same event shapes real admission and
// runStep produce (user message.created; assistant message.started +
// message.completed), so ListMessages and MessageCreationSeqs see authentic
// rows and creation sequences.
func seedIntBenchHistory(tb testing.TB, store *state.Store, sessionID string, count int) {
	tb.Helper()
	ctx := context.Background()
	const chunkEvents = 400
	inputs := make([]state.EventInput, 0, chunkEvents)
	flush := func() {
		if len(inputs) == 0 {
			return
		}
		if _, err := store.AppendBatch(ctx, sessionID, inputs...); err != nil {
			tb.Fatalf("seed AppendBatch: %v", err)
		}
		inputs = inputs[:0]
	}
	appendEv := func(typ string, data protocol.EventData) {
		inputs = append(inputs, eventInput(typ, data))
		if len(inputs) >= chunkEvents {
			flush()
		}
	}
	messages := 0
	for turn := 0; messages < count; turn++ {
		userID := protocol.NewID(protocol.PrefixMessage)
		assistantID := protocol.NewID(protocol.PrefixMessage)
		appendEv(protocol.EventMessageCreated, &protocol.MessageCreatedData{
			MessageID: userID, Role: protocol.MessageRoleUser,
			Text: fmt.Sprintf("question %d %s", turn, strings.Repeat("context ", 16)),
		})
		messages++
		if messages >= count {
			break
		}
		appendEv(protocol.EventMessageStarted, &protocol.MessageStartedData{MessageID: assistantID, Step: 1})
		appendEv(protocol.EventMessageCompleted, &protocol.MessageCompletedData{
			MessageID: assistantID, Text: fmt.Sprintf("answer %d %s", turn, strings.Repeat("detail ", 16)),
		})
		messages++
	}
	flush()
}

// contextLoadMetricCount extracts the _count sample of artemis.agent.context_load.duration.
func contextLoadMetricCount(snapshot string) (float64, bool) {
	const prefix = "artemis_agent_context_load_duration_seconds_count "
	for _, line := range strings.Split(snapshot, "\n") {
		if strings.HasPrefix(line, prefix) {
			v, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(line, prefix)), 64)
			return v, err == nil
		}
	}
	return 0, false
}

type intContextFixture struct {
	store     *state.Store
	sessionID string
	workspace string
	runtime   *Runtime
	tap       *benchSQLTap
}

func buildIntContextFixture(tb testing.TB, historyMessages int, checkpoint bool, autoEnabled bool, rec *telemetry.Recorder, tap *benchSQLTap) *intContextFixture {
	tb.Helper()
	ctx := context.Background()
	dir := tb.TempDir()
	store, ws, session := openIntBenchStore(tb, dir, tap)
	seedIntBenchHistory(tb, store, session.ID, historyMessages)

	autoFlag := autoEnabled
	opts := Options{
		Provider:       intBenchDefaultProvider(),
		Model:          "bench/model",
		ContextWindow:  1_000_000,
		CompactionAuto: &autoFlag,
		Telemetry:      rec,
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	runtime := New(store, opts)
	if checkpoint {
		target := runtime.compactionTargetFor(ctx, session.ID, ws.ID, nil)
		target.window = 1_000_000
		_, skipped, err := runtime.runCompaction(ctx, session.ID, target, protocol.CompactionTriggerManual, "")
		if err != nil || skipped {
			_ = store.Close()
			tb.Fatalf("seed manual compaction failed: skipped=%v err=%v", skipped, err)
		}
		// Fixed post-checkpoint tail: active context stays bounded while old
		// pre-checkpoint history varies across the history dimension.
		seedIntBenchHistory(tb, store, session.ID, 20)
	}
	tb.Cleanup(func() { _ = store.Close() })
	return &intContextFixture{
		store: store, sessionID: session.ID, workspace: ws.ID, runtime: runtime, tap: tap,
	}
}

// runOnce executes one stationary read-only context build step exactly along
// runStep's pre-step path: compactAndRebuild (threshold auto check) and reuse
// of its returned request (shared snapshot on skip, rebuilt request on compact).
// Used by both benchmark loop and fixture tests.
func (fx *intContextFixture) runOnce(ctx context.Context) ([]provider.Message, error) {
	target := fx.runtime.compactionTargetFor(ctx, fx.sessionID, fx.workspace, nil)
	msgs, _, err := fx.runtime.compactAndRebuild(ctx, target, protocol.CompactionTriggerAuto)
	if err != nil && !errors.Is(err, errCompactionSkipped) {
		return nil, fmt.Errorf("compactAndRebuild returned %v", err)
	}
	if msgs != nil {
		return msgs, nil
	}
	msgs, _, err = fx.runtime.providerRequest(ctx, fx.sessionID)
	return msgs, err
}

func BenchmarkRuntimeContextBuild(b *testing.B) {
	modes := []struct {
		name string
		auto bool
	}{
		{"context-load", false},
		{"auto-skip", true},
	}
	histories := []struct {
		name string
		n    int
	}{{"100", 100}, {"1k", 1000}, {"10k", 10000}}

	for _, mode := range modes {
		for _, hist := range histories {
			for _, checkpoint := range []bool{false, true} {
				ckName := "checkpoint=none"
				if checkpoint {
					ckName = "checkpoint=after"
				}
				for _, telemetryOn := range []bool{false, true} {
					telName := "telemetry=off"
					if telemetryOn {
						telName = "telemetry=on"
					}
					name := "mode=" + mode.name + "/history=" + hist.name + "/" + ckName + "/" + telName
					b.Run(name, func(b *testing.B) {
						ctx := context.Background()
						tap := &benchSQLTap{}
						var rec *telemetry.Recorder
						if telemetryOn {
							rec = telemetry.New(telemetry.Options{
								SpanHandler:   func(telemetry.SpanRecord) {},
								EnableMetrics: true,
							})
							defer func() { _ = rec.Shutdown(context.Background()) }()
						}
						fx := buildIntContextFixture(b, hist.n, checkpoint, mode.auto, rec, tap)

						samplesNS := make([]float64, b.N)
						var firstHash string

						q0, r0, by0 := tap.totals()
						load0, _ := contextLoadMetricCount(rec.SnapshotMetrics())
						b.ResetTimer()
						for i := 0; i < b.N; i++ {
							start := time.Now()
							msgs, err := fx.runOnce(ctx)
							samplesNS[i] = float64(time.Since(start).Nanoseconds())
							if err != nil || len(msgs) == 0 {
								b.Fatalf("context build returned %d messages, err=%v", len(msgs), err)
							}
							if i == 0 {
								firstHash = requestDigestForBench(b, msgs)
							}
							if i == b.N-1 && requestDigestForBench(b, msgs) != firstHash {
								b.Fatal("read-only context build produced different request hash on first vs last iteration")
							}
						}
						b.StopTimer()

						q1, r1, by1 := tap.totals()
						denom := float64(b.N)
						b.ReportMetric(float64(q1-q0)/denom, "sql_queries/op")
						b.ReportMetric(float64(r1-r0)/denom, "sql_rows/op")
						b.ReportMetric(float64(by1-by0)/denom, "sql_bytes/op")
						p50, p95 := percentilePair(samplesNS)
						b.ReportMetric(p50/1000.0, "ctx_build_p50_us")
						b.ReportMetric(p95/1000.0, "ctx_build_p95_us")
						if telemetryOn {
							load1, ok := contextLoadMetricCount(rec.SnapshotMetrics())
							if !ok {
								b.Fatal("context_load duration count metric missing with telemetry enabled")
							}
							b.ReportMetric((load1-load0)/denom, "context_loads/op")
						}
					})
				}
			}
		}
	}
}

func requestDigestForBench(tb testing.TB, msgs []provider.Message) string {
	tb.Helper()
	// SHA-256 over full json.Marshal of provider.Message slice covers every
	// message field (Role, Text, Parts, ToolCalls names/inputs/IDs, Reasoning,
	// ToolCallID) rather than a hand-picked subset.
	raw, err := json.Marshal(msgs)
	if err != nil {
		tb.Fatalf("marshal context messages for hash: %v", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func percentilePair(values []float64) (p50, p95 float64) {
	if len(values) == 0 {
		return 0, 0
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	pick := func(q float64) float64 {
		idx := int(math.Ceil(q*float64(len(sorted)))) - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= len(sorted) {
			idx = len(sorted) - 1
		}
		return sorted[idx]
	}
	return pick(0.50), pick(0.95)
}

// --- RuntimeScheduling benchmarks and fixtures ---

type intSchedFixture struct {
	store       *state.Store
	runtime     *Runtime
	sessions    []*state.Session
	subs        []*state.Subscription
	tap         *benchSQLTap
	provider    *intBenchProvider
	admitWallMS []int64
	startedBuf  []float64
}

func buildIntSchedFixture(tb testing.TB, sessionCount int, tap *benchSQLTap, rec *telemetry.Recorder) *intSchedFixture {
	tb.Helper()
	ctx := context.Background()
	dir := tb.TempDir()
	store, ws, _ := openIntBenchStore(tb, dir, tap)
	sessions := make([]*state.Session, 0, sessionCount)
	for i := 0; i < sessionCount; i++ {
		s, err := store.CreateSession(ctx, ws.ID, "")
		if err != nil {
			_ = store.Close()
			tb.Fatalf("CreateSession[%d]: %v", i, err)
		}
		sessions = append(sessions, s)
	}
	p := intBenchDefaultProvider()
	runtime := New(store, Options{
		Provider:   p,
		Model:      "bench/model",
		RetryDelay: func(int) time.Duration { return time.Millisecond },
		Telemetry:  rec,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	runtime.Start(ctx)
	tb.Cleanup(func() {
		shCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = runtime.Shutdown(shCtx)
		_ = store.Close()
	})

	subs := make([]*state.Subscription, sessionCount)
	for i, s := range sessions {
		subs[i] = store.SubscribeSession(s.ID)
	}
	tb.Cleanup(func() {
		for _, sub := range subs {
			sub.Close()
		}
	})
	return &intSchedFixture{
		store: store, runtime: runtime, sessions: sessions,
		subs: subs, tap: tap, provider: p,
		admitWallMS: make([]int64, sessionCount),
		startedBuf:  make([]float64, sessionCount),
	}
}

type intSchedRoundStats struct {
	startedMS []float64 // per-session execution.started CreatedMs minus that session's AdmitPrompt completion ms
	submitMS  float64   // admission + wake submission duration (ms)
	totalMS   float64   // full round wall duration (ms)
}

func runIntSchedRound(tb testing.TB, fx *intSchedFixture, storm bool, ctx context.Context) (intSchedRoundStats, error) {
	tb.Helper()
	var stats intSchedRoundStats
	n := len(fx.sessions)
	start := time.Now()
	admitDoneWallMs := fx.admitWallMS

	for i, s := range fx.sessions {
		if _, _, err := fx.store.AdmitPrompt(ctx, s.ID,
			state.Prompt{Text: "bench prompt", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
			return stats, err
		}
		admitDoneWallMs[i] = time.Now().UnixMilli()
	}
	if storm {
		var wg sync.WaitGroup
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < n; j++ {
					fx.runtime.Wake(ctx, fx.sessions[j].ID, fx.sessions[j].WorkspaceID)
				}
			}()
		}
		wg.Wait()
	}
	for _, s := range fx.sessions {
		fx.runtime.Wake(ctx, s.ID, s.WorkspaceID)
	}
	stats.submitMS = float64(time.Since(start).Nanoseconds()) / 1e6

	// Single-goroutine, single pass over per-session subscriptions: session i's
	// events (including its execution.started before its execution.succeeded)
	// buffer in its own 4096-entry subscription queue while earlier sessions
	// are drained (~20 events per execution << 4096, so nothing drops). Once
	// session i finishes, its remaining events are already queued locally, so
	// every Recv either pops queued events or waits for that live session's
	// own progress. No reader goroutines, no polling sleeps.
	startedMs := fx.startedBuf
	for i, sub := range fx.subs {
		for {
			ev, ok := sub.Recv(ctx)
			if !ok {
				return stats, errors.New("session subscription closed during scheduling round")
			}
			switch ev.Type {
			case protocol.EventExecutionStarted:
				d := float64(ev.CreatedMs - admitDoneWallMs[i])
				if d < 0 {
					d = 0
				}
				startedMs[i] = d
			case protocol.EventExecutionSucceeded:
				goto sessionDone
			case protocol.EventExecutionFailed, protocol.EventExecutionInterrupted:
				if d, err := protocol.DecodeEventData(ev.Type, ev.Version, ev.Data); err == nil {
					if f, ok := d.(*protocol.ExecutionFailedData); ok {
						return stats, fmt.Errorf("session %d execution ended %s: code=%s message=%s", i, ev.Type, f.Code, f.Message)
					}
				}
				return stats, fmt.Errorf("session %d execution ended %s", i, ev.Type)
			}
		}
	sessionDone:
	}
	stats.startedMS = startedMs
	stats.totalMS = float64(time.Since(start).Nanoseconds()) / 1e6
	return stats, nil
}

func BenchmarkRuntimeScheduling(b *testing.B) {
	for _, sessions := range []int{1, 8, 32, 128} {
		for _, telemetryOn := range []bool{false, true} {
			telName := "telemetry=off"
			if telemetryOn {
				telName = "telemetry=on"
			}
			b.Run(fmt.Sprintf("fanout/sessions=%d/%s", sessions, telName), func(b *testing.B) {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
				defer cancel()
				var rec *telemetry.Recorder
				if telemetryOn {
					rec = telemetry.New(telemetry.Options{SpanHandler: func(telemetry.SpanRecord) {}, EnableMetrics: true})
					defer func() { _ = rec.Shutdown(context.Background()) }()
				}
				fx := buildIntSchedFixture(b, sessions, nil, rec)
				benchRunSchedLoop(b, ctx, fx, false)
			})
		}
	}

	for _, storm := range []bool{false, true} {
		name := "wake-storm/sessions=8/off"
		if storm {
			name = "wake-storm/sessions=8/storm"
		}
		b.Run(name, func(b *testing.B) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			fx := buildIntSchedFixture(b, 8, nil, nil)
			benchRunSchedLoop(b, ctx, fx, storm)
		})
	}

	// Store fault latency on inbox_items queries (0/5/20ms). Delays are applied
	// per inbox_items query (~45 per 8-session round); report's illustrative
	// 50/200ms per-query values would serialize into multi-second rounds and
	// measure delay*query-count rather than scheduler behavior, so millisecond
	// fault budgets keep the scheduler signal measurable.
	for _, delay := range []time.Duration{0, 5 * time.Millisecond, 20 * time.Millisecond} {
		b.Run(fmt.Sprintf("store-fault/sessions=8/delay=%s", delay), func(b *testing.B) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			tap := &benchSQLTap{delaySub: "inbox_items"}
			tap.delayNS.Store(int64(delay))
			fx := buildIntSchedFixture(b, 8, tap, nil)
			benchRunSchedLoop(b, ctx, fx, false)
		})
	}
}

func benchRunSchedLoop(b *testing.B, ctx context.Context, fx *intSchedFixture, storm bool) {
	b.Helper()
	startedSamples := make([]float64, 0, b.N*len(fx.sessions))
	submitSamples := make([]float64, b.N)
	calls0 := fx.provider.calls.Load()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		st, err := runIntSchedRound(b, fx, storm, ctx)
		if err != nil {
			b.Fatalf("sched round %d: %v", i, err)
		}
		startedSamples = append(startedSamples, st.startedMS...)
		submitSamples[i] = st.submitMS
	}
	b.StopTimer()

	callsDelta := fx.provider.calls.Load() - calls0
	expected := int64(b.N * len(fx.sessions))
	if callsDelta != expected {
		b.Fatalf("provider stream calls delta = %d, want exactly %d (duplicate/missing actors)", callsDelta, expected)
	}
	p50, p95 := percentilePair(startedSamples)
	b.ReportMetric(p50, "admit_to_started_p50_ms")
	b.ReportMetric(p95, "admit_to_started_p95_ms")
	s50, s95 := percentilePair(submitSamples)
	b.ReportMetric(s50, "submit_p50_ms")
	b.ReportMetric(s95, "submit_p95_ms")
	elapsedSec := b.Elapsed().Seconds()
	if elapsedSec > 0 {
		b.ReportMetric(float64(expected)/elapsedSec, "execs_per_s")
	}
}
