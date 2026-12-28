package agent_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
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

type spanCountingExporter struct {
	inner telemetry.SpanExporter
	count atomic.Int64
}

func (e *spanCountingExporter) ExportSpans(ctx context.Context, batch []telemetry.SpanRecord) error {
	e.count.Add(int64(len(batch)))
	if e.inner == nil {
		return nil
	}
	return e.inner.ExportSpans(ctx, batch)
}

// BenchmarkRuntimeTelemetryOverhead compares off vs on-sync (in-process span
// callback + metrics) vs on-async (bounded queue + background worker + memory
// sink) vs on-jsonl (real 0600 JSONL file exporter) over fixed-shape fake-provider
// turns with usage. Every turn runs in a FRESH session so conversation history
// never accumulates across iterations (a single session with default
// ContextWindow=0 never auto-compacts: its history would grow O(N) per turn and
// loadConversation would dominate both ns/op and allocs/op). Reports native
// ns/op, B/op, allocs/op (process-wide delta over timed loop / b.N, so async
// exporter encode allocations on the worker are included too) plus spans/op and
// file_bytes/op (event/file volume). Run with prebuilt test binary + /usr/bin/time
// for CPU-seconds and peak RSS numbers (documented in agent-runtime-review.md).
// overheadExpectedSpansPerTurn is 14 after P1-1 (was 15 in Phase 1 ADR-0030):
// pre-step auto-skip request build now shares compactAndRebuild's outer
// context.build span instead of opening a second context.build span for
// providerRequest (context_loads on auto-skip drops 2 -> 1, spans/turn 15 -> 14).
const overheadExpectedSpansPerTurn = int64(14)

// runOverheadFixtureTurn executes one fixed-shape turn on a brand-new session
// and returns after its durable execution.succeeded event is observed.
func runOverheadFixtureTurn(ctx context.Context, store *state.Store, workspaceID string, rt *agent.Runtime) error {
	sess, err := store.CreateSession(ctx, workspaceID, "")
	if err != nil {
		return fmt.Errorf("CreateSession: %w", err)
	}
	sub := store.SubscribeSession(sess.ID)
	defer sub.Close()
	if _, _, err := store.AdmitPrompt(ctx, sess.ID,
		state.Prompt{Text: "telemetry overhead prompt", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
		return fmt.Errorf("AdmitPrompt: %w", err)
	}
	rt.Wake(ctx, sess.ID, sess.WorkspaceID)
	for {
		ev, ok := sub.Recv(ctx)
		if !ok {
			return errors.New("subscription closed during overhead turn")
		}
		switch ev.Type {
		case protocol.EventExecutionSucceeded:
			return nil
		case protocol.EventExecutionFailed, protocol.EventExecutionInterrupted:
			return fmt.Errorf("overhead turn ended %s", ev.Type)
		}
	}
}

func BenchmarkRuntimeTelemetryOverhead(b *testing.B) {
	for _, mode := range []string{"off", "on-sync", "on-async", "on-jsonl"} {
		b.Run("mode="+mode, func(b *testing.B) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			dir, err := os.MkdirTemp("", "artemis-tel-bench-")
			if err != nil {
				b.Fatalf("MkdirTemp: %v", err)
			}
			stateDir := filepath.Join(dir, "state")
			wsDir := filepath.Join(dir, "ws")
			if err := os.MkdirAll(wsDir, 0o700); err != nil {
				_ = os.RemoveAll(dir)
				b.Fatal(err)
			}
			store, err := state.Open(ctx, stateDir)
			if err != nil {
				_ = os.RemoveAll(dir)
				b.Fatalf("state.Open: %v", err)
			}
			ws, err := store.RegisterWorkspace(ctx, wsDir)
			if err != nil {
				_ = store.Close()
				_ = os.RemoveAll(dir)
				b.Fatal(err)
			}

			spansPath := filepath.Join(dir, "spans.jsonl")
			var (
				rec       *telemetry.Recorder
				syncCount atomic.Int64
				rootCount atomic.Int64
				cntExp    *spanCountingExporter
			)
			rootNotify := make(chan struct{}, 1)
			// Root span handler runs synchronously inside root Span.End on the
			// actor goroutine. It only increments an atomic counter and signals
			// a capacity-1 wakeup channel non-blockingly, so it never stalls the
			// actor. Tests/benchmark wait on rootCount outside the timed region
			// to close the gap between broker event publish and root span End.
			spanHandler := func(r telemetry.SpanRecord) {
				if r.Name == "invoke_agent" {
					rootCount.Add(1)
					select {
					case rootNotify <- struct{}{}:
					default:
					}
				}
			}
			switch mode {
			case "off":
				// nil Telemetry
			case "on-sync":
				rec = telemetry.New(telemetry.Options{
					EnableMetrics: true,
					SpanHandler: func(r telemetry.SpanRecord) {
						spanHandler(r)
						syncCount.Add(1)
					},
				})
			case "on-async":
				cntExp = &spanCountingExporter{}
				rec = telemetry.New(telemetry.Options{
					Exporter:      cntExp,
					SpanHandler:   spanHandler,
					QueueCapacity: 4096,
					BatchSize:     64,
					EnableMetrics: true,
				})
			case "on-jsonl":
				jsonlExp, openErr := telemetry.OpenJSONLExporter(spansPath)
				if openErr != nil {
					_ = store.Close()
					_ = os.RemoveAll(dir)
					b.Fatalf("OpenJSONLExporter: %v", openErr)
				}
				cntExp = &spanCountingExporter{inner: jsonlExp}
				rec = telemetry.New(telemetry.Options{
					Exporter:      cntExp,
					SpanHandler:   spanHandler,
					QueueCapacity: 4096,
					BatchSize:     64,
					EnableMetrics: true,
				})
			}

			// Fixed short text stream with usage, no tools -> one model call per turn.
			// Track request message count on the provider side to prove per-turn
			// model input shape never drifts as b.N grows (never call b.Fatal from
			// the actor goroutine; flag atomically and assert on b's goroutine).
			var msgCount0 atomic.Int64
			msgCount0.Store(-1)
			var shapeMismatches atomic.Int64
			model := &extBenchProvider{fn: func(_ context.Context, _ int, req provider.Request) (provider.Stream, error) {
				n := int64(len(req.Messages))
				cur := msgCount0.Load()
				if cur == -1 {
					msgCount0.CompareAndSwap(-1, n)
					cur = msgCount0.Load()
				}
				if cur != n {
					shapeMismatches.Add(1)
				}
				return &extSliceStream{events: []provider.Event{
					&provider.TextDelta{Text: "hello "},
					&provider.TextDelta{Text: "world"},
					&provider.Usage{InputTokens: 32, OutputTokens: 4, TotalTokens: 36},
					&provider.Finish{Reason: "stop"},
				}}, nil
			}}
			toolRT := tool.NewRuntime(tool.Options{Tools: []tool.Tool{}, Gate: allowAll{}})
			rt := agent.New(store, agent.Options{
				Provider:  model,
				Tools:     toolRT,
				Model:     "bench/model",
				Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
				Telemetry: rec,
			})
			rt.Start(ctx)

			cleanupAll := func() {
				shCtx, shCancel := context.WithTimeout(context.Background(), 15*time.Second)
				_ = rt.Shutdown(shCtx)
				shCancel()
				if rec != nil {
					rCtx, rCancel := context.WithTimeout(context.Background(), 10*time.Second)
					_ = rec.Shutdown(rCtx)
					rCancel()
				}
				_ = store.Close()
				_ = os.RemoveAll(dir)
			}
			defer cleanupAll()

			runOverheadTurn := func() {
				if err := runOverheadFixtureTurn(ctx, store, ws.ID, rt); err != nil {
					b.Fatalf("overhead fixture turn: %v", err)
				}
			}
			// waitRoots blocks (event-driven via atomic count + notify channel,
			// no polling sleeps) until want root spans have ended. Only called
			// after warm-up (timer off) or after loop timer stopped.
			waitRoots := func(want int64) {
				b.Helper()
				timeout := time.NewTimer(30 * time.Second)
				defer timeout.Stop()
				for rootCount.Load() < want {
					select {
					case <-rootNotify:
					case <-timeout.C:
						b.Fatalf("timed out waiting for %d root spans (have %d)", want, rootCount.Load())
					}
				}
			}

			// Warm-up turn: wait for its root span to close, then Flush through
			// the FIFO barrier before capturing baseline counters and file size.
			runOverheadTurn()
			if rec != nil {
				waitRoots(1)
				fCtx, fCancel := context.WithTimeout(context.Background(), 10*time.Second)
				if err := rec.Flush(fCtx); err != nil {
					fCancel()
					b.Fatalf("telemetry Flush after warm-up: %v", err)
				}
				fCancel()
			}
			sync0 := syncCount.Load()
			var exp0, file0 int64
			if cntExp != nil {
				exp0 = cntExp.count.Load()
			}
			if mode == "on-jsonl" {
				st, statErr := os.Stat(spansPath)
				if statErr != nil {
					b.Fatalf("stat warm-up spans file: %v", statErr)
				}
				file0 = st.Size()
			}

			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				runOverheadTurn()
			}
			b.StopTimer()

			// Once all root spans for warm-up + b.N turns have ended, every
			// child span of those executions has already been emitted.
			if rec != nil {
				waitRoots(int64(b.N + 1))
			}

			if shapeMismatches.Load() != 0 {
				b.Fatalf("model request message count drifted across fresh-session turns: %d mismatches", shapeMismatches.Load())
			}
			if model.calls.Load() != int64(b.N+1) { // includes warm-up turn
				b.Fatalf("model stream calls = %d, want exactly %d (one per turn, warm-up + b.N)", model.calls.Load(), b.N+1)
			}

			wantSpans := overheadExpectedSpansPerTurn * int64(b.N)
			denom := float64(b.N)
			switch mode {
			case "on-sync":
				got := syncCount.Load() - sync0
				if got != wantSpans {
					b.Fatalf("on-sync delivered spans = %d, want exactly %d (%d/turn)", got, wantSpans, overheadExpectedSpansPerTurn)
				}
				b.ReportMetric(float64(got)/denom, "spans/op")
			case "on-async", "on-jsonl":
				rCtx, rCancel := context.WithTimeout(context.Background(), 30*time.Second)
				flushErr := rec.Flush(rCtx) // FIFO barrier exports all measured-turn spans
				rCancel()
				if flushErr != nil {
					b.Fatalf("telemetry Flush after measured loop: %v", flushErr)
				}
				got := cntExp.count.Load() - exp0
				if got != wantSpans {
					b.Fatalf("%s exported spans = %d, want exactly %d (%d/turn)", mode, got, wantSpans, overheadExpectedSpansPerTurn)
				}
				b.ReportMetric(float64(got)/denom, "spans/op")
				if mode == "on-async" {
					drops := parseDroppedTotalForBench(rec.SnapshotMetrics())
					if drops != 0 {
						b.Fatalf("async queue dropped %v spans during overhead run (queue full or capacity drop)", drops)
					}
					b.ReportMetric(float64(drops)/denom, "dropped_spans_per_turn")
				}
				if mode == "on-jsonl" {
					if st, statErr := os.Stat(spansPath); statErr == nil {
						b.ReportMetric(float64(st.Size()-file0)/denom, "file_bytes/op")
					}
				}
			}
		})
	}
}

func parseDroppedTotalForBench(snapshot string) int64 {
	var total int64
	for _, line := range strings.Split(snapshot, "\n") {
		if strings.HasPrefix(line, "artemis_telemetry_spans_dropped_total") && !strings.HasPrefix(line, "#") {
			parts := strings.Fields(line)
			if len(parts) == 2 {
				if v, err := strconv.ParseInt(parts[1], 10, 64); err == nil {
					total += v
				}
			}
		}
	}
	return total
}
