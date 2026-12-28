package agent_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/telemetry"
	"github.com/ijkzen/artemis/internal/tool"
)

// TestOverheadBenchmarkFixtureKeepsTurnShapeFixed proves the telemetry overhead
// fixture does NOT accumulate conversation history across turns (each turn runs
// on a fresh session and presents an identical model request message count) and
// emits the exact expected span count per turn (overheadExpectedSpansPerTurn) with
// one provider stream call per turn and root outcome succeeded. Protects against
// measuring quadratic loadConversation growth instead of telemetry cost.
func TestOverheadBenchmarkFixtureKeepsTurnShapeFixed(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	ws, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}

	var mu sync.Mutex
	var msgCounts []int
	model := &extBenchProvider{fn: func(_ context.Context, _ int, req provider.Request) (provider.Stream, error) {
		mu.Lock()
		msgCounts = append(msgCounts, len(req.Messages))
		mu.Unlock()
		return &extSliceStream{events: []provider.Event{
			&provider.TextDelta{Text: "hello world"},
			&provider.Usage{InputTokens: 32, OutputTokens: 4, TotalTokens: 36},
			&provider.Finish{Reason: "stop"},
		}}, nil
	}}

	spanMu := sync.Mutex{}
	perExecSpans := map[string]int{}
	roots := 0
	rootNotify := make(chan struct{}, 8)
	rec := telemetry.New(telemetry.Options{
		SpanHandler: func(r telemetry.SpanRecord) {
			spanMu.Lock()
			if r.ExecutionID != "" {
				perExecSpans[r.ExecutionID]++
			}
			isRoot := r.Name == "invoke_agent"
			if isRoot {
				roots++
				if r.Outcome != "succeeded" {
					t.Errorf("fixture turn root outcome = %q, want succeeded", r.Outcome)
				}
			}
			spanMu.Unlock()
			if isRoot {
				select {
				case rootNotify <- struct{}{}:
				default:
				}
			}
		},
		EnableMetrics: true,
	})
	defer func() { _ = rec.Shutdown(context.Background()) }()

	toolRT := tool.NewRuntime(tool.Options{Tools: []tool.Tool{}, Gate: allowAll{}})
	rt := agent.New(store, agent.Options{
		Provider:  model,
		Tools:     toolRT,
		Model:     "bench/model",
		Logger:    benchDiscardLogger,
		Telemetry: rec,
	})
	rt.Start(ctx)
	defer func() {
		shCtx, shCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shCancel()
		_ = rt.Shutdown(shCtx)
	}()

	const turns = 5
	for i := 0; i < turns; i++ {
		if err := runOverheadFixtureTurn(ctx, store, ws.ID, rt); err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
	}

	// Root span closes last on execute return (after execution.succeeded publish),
	// so once all `turns` root spans have ended every child span is recorded too.
	rootTimer := time.NewTimer(10 * time.Second)
	defer rootTimer.Stop()
	for {
		spanMu.Lock()
		gotRoots := roots
		spanMu.Unlock()
		if gotRoots == turns {
			break
		}
		select {
		case <-rootNotify:
		case <-rootTimer.C:
			t.Fatalf("timed out waiting for %d root spans, got %d", turns, gotRoots)
		}
	}

	spanMu.Lock()
	execCount := len(perExecSpans)
	perExec := make(map[string]int, len(perExecSpans))
	for id, n := range perExecSpans {
		perExec[id] = n
	}
	spanMu.Unlock()

	if execCount != turns {
		t.Fatalf("distinct execution IDs in spans = %d, want %d", execCount, turns)
	}
	for execID, n := range perExec {
		if int64(n) != overheadExpectedSpansPerTurn {
			t.Errorf("execution %s emitted %d spans, want exact %d", execID, n, overheadExpectedSpansPerTurn)
		}
	}
	if got := model.calls.Load(); got != turns {
		t.Fatalf("provider Stream calls = %d, want exactly %d (no extra hidden model calls per turn)", got, turns)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(msgCounts) != turns {
		t.Fatalf("recorded %d message-count samples, want %d", len(msgCounts), turns)
	}
	for i, n := range msgCounts {
		if n != msgCounts[0] || n == 0 {
			t.Errorf("turn %d model request message count = %d, want identical to turn 0 (%d) and non-zero", i, n, msgCounts[0])
		}
	}
}
