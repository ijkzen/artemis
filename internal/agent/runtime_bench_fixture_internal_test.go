package agent

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/telemetry"
	"github.com/ijkzen/artemis/protocol"
)

// Internal benchmark fixtures are tested directly (testing.T implements
// testing.TB) so benchmarks never measure a broken or non-representative setup.

// Context-build fixtures produce real durable histories and real checkpoint
// compaction: context-load does 1 loadConversation and auto-skip does 2, and
// after a checkpoint active model messages stay bounded while SQL row scans
// still grow with pre-checkpoint history (the P1-1 baseline behavior).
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

				q0, rowsBefore, _ := tap.totals()
				_ = q0
				load0, _ := contextLoadMetricCount(rec.SnapshotMetrics())
				msgs, err := fx.runOnce(ctx, false)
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
				skipMsgs, err := fx.runOnce(ctx, true)
				if err != nil || len(skipMsgs) == 0 {
					t.Fatalf("auto-skip runOnce = %d messages, err=%v", len(skipMsgs), err)
				}
				loadAfterSkip, _ := contextLoadMetricCount(rec.SnapshotMetrics())
				if delta := loadAfterSkip - loadBeforeSkip; delta != 2 {
					t.Errorf("auto-skip contextLoad count delta = %v, want 2", delta)
				}
				if checkpoint && hist == 1000 {
					if len(msgs) >= 200 {
						t.Errorf("post-checkpoint active messages = %d, want bounded (<200) despite 1000 historical messages", len(msgs))
					}
					if rowsContextLoad < 500 {
						t.Errorf("post-checkpoint SQL rows scanned = %d, want still scanning full pre-checkpoint history (>500)", rowsContextLoad)
					}
				}
				offLoadMsgs, err := fxOff.runOnce(ctx, false)
				if err != nil {
					t.Fatalf("off-telemetry context-load: %v", err)
				}
				offSkipMsgs, err := fxOff.runOnce(ctx, true)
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
	if err := tap.beforeQuery(context.Background(), `SELECT id FROM inbox_items WHERE session_id = ?`); err != nil {
		t.Fatalf("beforeQuery: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 15*time.Millisecond {
		t.Errorf("matching delayed query took %v, want >= 15ms", elapsed)
	}
	// Non-matching query must not be delayed.
	start = time.Now()
	if err := tap.beforeQuery(context.Background(), `SELECT id FROM messages WHERE session_id = ?`); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Millisecond {
		t.Errorf("non-matching query took %v, should skip delay", elapsed)
	}
	// Canceled context aborts delay promptly.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := tap.beforeQuery(cctx, `SELECT id FROM inbox_items`); err == nil {
		t.Error("canceled ctx during delay returned nil error")
	}
}
