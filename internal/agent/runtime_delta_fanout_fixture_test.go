package agent_test

import (
	"context"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
)

// Verify coalescing benchmark fixture with exact lossless/hash/ordering checks
// AND slow-subscriber queue protection behavior across off vs 30ms vs 100ms.
func TestDeltaFanoutBenchmarkFixtureLosslessAndQueueProtection(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	for _, tc := range []struct {
		name         string
		window       time.Duration
		wantSlowDrop bool
		wantExactN   bool
	}{
		{"off", -1, true, true},
		{"30ms", 30 * time.Millisecond, false, false},
		{"100ms", 100 * time.Millisecond, false, false},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, err := state.Open(ctx, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			ws, err := store.RegisterWorkspace(ctx, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			model := &fixedDeltaProvider{n: 5_000, burst: 5}
			rt := agent.New(store, agent.Options{
				Provider:         model,
				Tools:            tool.NewRuntime(tool.Options{Tools: []tool.Tool{}, Gate: allowAll{}}),
				Model:            "bench/delta",
				DeltaBatchWindow: tc.window,
				Logger:           benchDiscardLogger,
			})
			rt.Start(ctx)
			defer func() {
				shCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				_ = rt.Shutdown(shCtx)
			}()

			res := measureOneDeltaTurn(t, store, ws.ID, rt, 5_000, 4)
			if res.hashMismatches != 0 || res.lateDeltas != 0 || res.fastNonDropped == 0 {
				t.Fatalf("lossless/hash/ordering invariant failed for %s: %+v", tc.name, res)
			}
			if tc.wantExactN {
				// Every non-dropped fast reader got exactly N delta events.
				if res.deltaEventsPerSub != 5_000 {
					t.Errorf("off deltaEventsPerSub = %v, want exact 5000", res.deltaEventsPerSub)
				}
			} else if res.deltaEventsPerSub >= 5_000 || res.deltaEventsPerSub <= 0 {
				t.Errorf("%s coalescing did not reduce event count: got %v of 5000", tc.name, res.deltaEventsPerSub)
			}
			if res.slowDropped != tc.wantSlowDrop {
				t.Errorf("%s slow_subscriber drop = %v, want %v (off overflows 4096 queue; coalesced should not)", tc.name, res.slowDropped, tc.wantSlowDrop)
			}
		})
	}
}
