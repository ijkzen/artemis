package agent

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/telemetry"
	"github.com/ijkzen/artemis/protocol"
)

// Internal benchmark fixtures are tested directly (testing.T implements
// testing.TB) so benchmarks never measure a broken or non-representative setup.

// Context-build fixtures produce real durable histories and real checkpoint
// compaction: after P1-1 both auto-off (context-load) and auto-on skip do 1
// loadConversation per step (auto-skip down from 2), and after a checkpoint
// active model messages AND SQL rows scanned stay bounded independently of
// pre-checkpoint history (P1-1 step 2 boundary push-down).
func TestContextBuildBenchmarkFixturesScalingAndLoadCounts(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	for _, hist := range []int{100, 1000} {
		for _, checkpoint := range []bool{false, true} {
			ckName := "no-checkpoint"
			if checkpoint {
				ckName = "with-checkpoint"
			}
			name := fmt.Sprintf("history=%d/%s", hist, ckName)
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rec := telemetryWithMetricsOnlyForTest(t)
				tap := &benchSQLTap{}
				fx := buildIntContextFixture(t, hist, checkpoint, true, rec, tap)
				// Off-telemetry fixture with identical seed texts/summary must
				// produce byte-identical provider context messages (hash covers
				// full json.Marshal of provider.Message fields).
				fxOff := buildIntContextFixture(t, hist, checkpoint, true, nil, nil)

				_, rowsBefore, _ := tap.totals()
				load0, _ := contextLoadMetricCount(rec.SnapshotMetrics())
				msgs, err := fx.runOnce(ctx)
				if err != nil || len(msgs) == 0 {
					t.Fatalf("context-load runOnce = %d messages, err=%v", len(msgs), err)
				}
				load1, ok := contextLoadMetricCount(rec.SnapshotMetrics())
				if !ok {
					t.Fatal("context_load metric count missing")
				}
				if delta := load1 - load0; delta != 1 {
					t.Errorf("context-load contextLoad count delta = %v, want 1", delta)
				}
				rowsContextLoad := rowsAfter(tap) - rowsBefore

				loadBeforeSkip := load1
				skipMsgs, err := fx.runOnce(ctx)
				if err != nil || len(skipMsgs) == 0 {
					t.Fatalf("auto-skip runOnce = %d messages, err=%v", len(skipMsgs), err)
				}
				loadAfterSkip, _ := contextLoadMetricCount(rec.SnapshotMetrics())
				if delta := loadAfterSkip - loadBeforeSkip; delta != 1 {
					t.Errorf("auto-skip contextLoad count delta = %v, want 1 (P1-1 reduced 2->1)", delta)
				}
				if checkpoint {
					if len(msgs) >= 200 {
						t.Errorf("post-checkpoint active messages = %d, want bounded (<200) despite %d historical messages", len(msgs), hist)
					}
					// Boundary push-down: pre-checkpoint history of 100/1000 messages
					// must NOT be scanned. Tail-only SQL rows are far below the old
					// full-history scan (which exceeded 500 rows even at hist=1000).
					if rowsContextLoad >= 500 {
						t.Errorf("post-checkpoint SQL rows scanned = %d, want bounded tail-only rows (<500) after boundary push-down", rowsContextLoad)
					}
				}
				offLoadMsgs, err := fxOff.runOnce(ctx)
				if err != nil {
					t.Fatalf("off-telemetry context-load: %v", err)
				}
				offSkipMsgs, err := fxOff.runOnce(ctx)
				if err != nil {
					t.Fatalf("off-telemetry auto-skip: %v", err)
				}
				if requestDigestForBench(t, msgs) != requestDigestForBench(t, offLoadMsgs) ||
					requestDigestForBench(t, skipMsgs) != requestDigestForBench(t, offSkipMsgs) {
					t.Error("telemetry on vs off produced different context message request SHA-256 hash")
				}
			})
		}
	}
}

// Pre-checkpoint old history scaling must not change active context bytes or
// SQL rows scanned: with a checkpoint and a fixed 20-message tail, growing the
// pre-checkpoint history 20x leaves result-set rows and provider request hash flat.
func TestBoundaryPushDownScalesIndependentOfPreCheckpointHistory(t *testing.T) {
	t.Parallel()

	tapSmall := &benchSQLTap{}
	smallTapped := buildIntContextFixture(t, 200, true, true, nil, tapSmall)
	tapLarge := &benchSQLTap{}
	large := buildIntContextFixture(t, 4_000, true, true, nil, tapLarge)

	qS0, rS0, _ := tapSmall.totals()
	smallMsgs, err := smallTapped.runOnce(context.Background())
	if err != nil {
		t.Fatalf("small runOnce: %v", err)
	}
	qS1, rS1, _ := tapSmall.totals()
	smallRows, qSmall := rS1-rS0, qS1-qS0

	qL0, rL0, _ := tapLarge.totals()
	largeMsgs, err := large.runOnce(context.Background())
	if err != nil {
		t.Fatalf("large runOnce: %v", err)
	}
	qL1, rL1, _ := tapLarge.totals()
	largeRows, qLarge := rL1-rL0, qL1-qL0

	ctx := context.Background()
	// Each bounded result must equal its OWN full-load reference (seed texts
	// embed global turn numbers so <recent-context> text differs across 200 vs
	// 4000 fixtures, while active tail message count and SQL rows must match).
	fullRef := func(fx *intContextFixture) []provider.Message {
		t.Helper()
		full := fullConversationRefSnapshot(t, ctx, fx.store, fx.sessionID)
		return fx.runtime.requestForSnapshot(ctx, full)
	}
	smallRef := requestDigestForBench(t, fullRef(smallTapped))
	largeRef := requestDigestForBench(t, fullRef(large))
	if requestDigestForBench(t, smallMsgs) != smallRef || requestDigestForBench(t, largeMsgs) != largeRef {
		t.Fatal("bounded context build diverges from full-load reference snapshot")
	}
	if len(smallMsgs) != len(largeMsgs) || len(largeMsgs) > 100 {
		t.Fatalf("active message count = small %d / large %d, want equal and bounded (<100)", len(smallMsgs), len(largeMsgs))
	}
	if largeRows > smallRows+5 {
		t.Errorf("SQL result rows grew with pre-checkpoint history: small(200)=%d rows, large(4000)=%d rows, want nearly equal (diff<=5)", smallRows, largeRows)
	}
	if largeRows > 2_000 {
		t.Errorf("large fixture scanned %d SQL rows, want tail-bounded (<2000, full pre-boundary scan would be ~100k)", largeRows)
	}
	if qLarge > qSmall+2 {
		t.Errorf("SQL query count grew with history: small=%d large=%d", qSmall, qLarge)
	}
}

func rowsAfter(tap *benchSQLTap) int64 {
	_, r, _ := tap.totals()
	return r
}

func telemetryWithMetricsOnlyForTest(t *testing.T) *telemetry.Recorder {
	t.Helper()
	rec := telemetry.New(telemetry.Options{EnableMetrics: true, SpanHandler: func(telemetry.SpanRecord) {}})
	t.Cleanup(func() { _ = rec.Shutdown(context.Background()) })
	return rec
}

// Scheduling fixture runs all N sessions concurrently to durable succeeded
// terminals with exactly one model call per prompt, even under wake storms.
func TestSchedulingBenchmarkFixtureNoDuplicateActors(t *testing.T) {
	t.Parallel()

	for _, storm := range []bool{false, true} {
		t.Run(map[bool]string{false: "normal-wake", true: "wake-storm"}[storm], func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			fx := buildIntSchedFixture(t, 8, nil, nil)
			// Surface WARN/ERROR logs (including recovered panics and store
			// errors) so a CI-only failure is diagnosable from job output.
			fx.runtime.log = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
			calls0 := fx.provider.calls.Load()
			for round := 0; round < 2; round++ {
				st, err := runIntSchedRound(t, fx, storm, ctx)
				if err != nil {
					t.Fatalf("round %d runIntSchedRound: %v", round, err)
				}
				if len(st.startedMS) != 8 || st.totalMS <= 0 || st.submitMS < 0 {
					t.Fatalf("round %d returned bad stats %+v", round, st)
				}
				for i, s := range fx.sessions {
					exec, err := fx.store.LatestExecution(ctx, s.ID)
					if err != nil || exec.Status != protocol.ExecutionStatusSucceeded {
						t.Fatalf("session %d latest execution = %+v err=%v, want succeeded", i, exec, err)
					}
				}
			}
			if delta := fx.provider.calls.Load() - calls0; delta != 16 {
				t.Errorf("provider stream calls over 2 rounds of 8 sessions = %d, want exactly 16", delta)
			}
		})
	}
}

// SQL tap delay injection actually delays matching store queries and respects
// context cancellation, proving the store-fault benchmark dimension is live.
func TestSchedulingStoreFaultTapInjectsDelay(t *testing.T) {
	t.Parallel()

	tap := &benchSQLTap{delaySub: "inbox_items"}
	tap.delayNS.Store(int64(15 * time.Millisecond))
	start := time.Now()
	if err := tap.beforeQuery(context.Background(), `SELECT id FROM inbox_items WHERE session_id = ?`, nil, false); err != nil {
		t.Fatalf("beforeQuery: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 15*time.Millisecond {
		t.Errorf("matching delayed query took %v, want >= 15ms", elapsed)
	}
	// Non-matching query must not be delayed.
	start = time.Now()
	if err := tap.beforeQuery(context.Background(), `SELECT id FROM messages WHERE session_id = ?`, nil, false); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Millisecond {
		t.Errorf("non-matching query took %v, should skip delay", elapsed)
	}
	// Canceled context aborts delay promptly.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := tap.beforeQuery(cctx, `SELECT id FROM inbox_items`, nil, false); err == nil {
		t.Error("canceled ctx during delay returned nil error")
	}
}
