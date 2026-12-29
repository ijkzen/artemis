package agent_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// Invariant (runs in make check under -race): BenchmarkRuntimeToolScheduling's
// fixtures exercise the REAL scheduler and prove non-vacuous behaviour using
// only public agent.Options: parallel clusters overlap while respecting cap,
// cross-class barrier overlaps and stale write->read verifications are 0 on
// `on` (with exact verification/tool counts, never residual==0 from a fixture
// that never ran), and `off` bypasses the cap (observed high peak).
func TestToolSchedulingBenchmarkFixturePublicContract(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("readonly cap 4 overlaps within cap, off exceeds cap", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			capOpt int
			wantPk int32
		}{
			{name: "on cap4", capOpt: 4, wantPk: 4},
			{name: "off legacy", capOpt: -1, wantPk: 16},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				store, err := state.Open(ctx, t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = store.Close() }()
				ws, err := store.RegisterWorkspace(ctx, t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				tracker := &tsBenchTracker{}
				releaseGate := make(chan struct{})
				enteredCh := make(chan int, 32)
				// Custom parallel tools whose Run blocks on releaseGate so ALL
				// admitted goroutines enter before ANY exits (deterministic peak).
				gatedTool := &gateParallelTool{entered: enteredCh, release: releaseGate, tracker: tracker}

				var calls []provider.ToolCall
				for i := 0; i < 16; i++ {
					calls = append(calls, provider.ToolCall{ID: fmt.Sprintf("p%d", i), Name: "gate_par", Input: `{}`})
				}
				toolRT := tool.NewRuntime(tool.Options{Gate: allowAll{}, Tools: []tool.Tool{gatedTool}})
				model := &scriptedProvider{streamFor: func(call int, _ provider.Request) provider.Stream {
					if call == 0 {
						return &scriptedStream{next: eventSequence([]provider.Event{
							&provider.ToolCalls{Calls: calls},
							&provider.Finish{Reason: "tool_calls"},
						}, nil)}
					}
					return &scriptedStream{next: eventSequence([]provider.Event{
						&provider.TextDelta{Text: "done"},
						&provider.Finish{Reason: "stop"},
					}, nil)}
				}}
				rt := startStreamingToolRuntime(t, store, model, nil, nil, func(o *agent.Options) {
					o.Tools = toolRT
					o.ToolMaxConcurrency = tc.capOpt
				})
				sess, err := store.CreateSession(ctx, ws.ID, "")
				if err != nil {
					t.Fatal(err)
				}
				promptSession(t, store, rt, sess, "run gated parallel")
				var gateOnce sync.Once
				openGate := func() { gateOnce.Do(func() { close(releaseGate) }) }
				t.Cleanup(openGate)

				// Deterministic handshake: wait until exactly wantPk entries have
				// entered Run and then assert no (wantPk+1)-th enters while gate shut.
				seen := 0
				for seen < int(tc.wantPk) {
					select {
					case <-enteredCh:
						seen++
					case <-time.After(5 * time.Second):
						t.Fatalf("only %d tools entered, want %d (cap not saturated non-vacuously)", seen, tc.wantPk)
					}
				}
				select {
				case <-enteredCh:
					t.Fatalf("more than %d tools entered Run while release gate still shut (cap violated)", tc.wantPk)
				case <-time.After(40 * time.Millisecond):
				}
				openGate()

				ex := waitTerminalExecution(t, store, sess.ID)
				if ex.Status != protocol.ExecutionStatusSucceeded {
					t.Fatalf("execution = %+v, want succeeded", ex)
				}
				if pk := tracker.maxPeak.Load(); pk != tc.wantPk {
					t.Fatalf("maxPeak = %d, want exact %d", pk, tc.wantPk)
				}
				counts := countEventTypes(t, store, sess.ID)
				if counts[protocol.EventToolSuccess] != 16 {
					t.Fatalf("tool.success count = %d, want 16", counts[protocol.EventToolSuccess])
				}
			})
		}
	})

	t.Run("real built-in write+read on `on` has exact 16 successes and 0/8 stale", func(t *testing.T) {
		t.Parallel()
		store, err := state.Open(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = store.Close() }()
		ws, err := store.RegisterWorkspace(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		for k := 0; k < 8; k++ {
			if err := os.WriteFile(fmt.Sprintf("%s/sf_%d.txt", ws.Root, k), []byte(fmt.Sprintf("OLD-%d", k)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		var calls []provider.ToolCall
		for k := 0; k < 8; k++ {
			calls = append(calls,
				provider.ToolCall{ID: fmt.Sprintf("w%d", k), Name: "write", Input: fmt.Sprintf(`{"path":"sf_%d.txt","content":"NEW-%d"}`, k, k)},
				provider.ToolCall{ID: fmt.Sprintf("r%d", k), Name: "read", Input: fmt.Sprintf(`{"path":"sf_%d.txt"}`, k)},
			)
		}

		model := &scriptedProvider{streamFor: func(call int, _ provider.Request) provider.Stream {
			if call == 0 {
				return &scriptedStream{next: eventSequence([]provider.Event{
					&provider.ToolCalls{Calls: calls},
					&provider.Finish{Reason: "tool_calls"},
				}, nil)}
			}
			return &scriptedStream{next: eventSequence([]provider.Event{
				&provider.TextDelta{Text: "done"},
				&provider.Finish{Reason: "stop"},
			}, nil)}
		}}
		rt := startStreamingToolRuntime(t, store, model, nil, nil, func(o *agent.Options) {
			o.ToolMaxConcurrency = 0 // default on -> cap 10 with safety barriers
		})
		sess, err := store.CreateSession(ctx, ws.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		promptSession(t, store, rt, sess, "run stale batch")
		ex := waitTerminalExecution(t, store, sess.ID)
		if ex.Status != protocol.ExecutionStatusSucceeded {
			t.Fatalf("execution = %+v, want succeeded", ex)
		}
		counts := countEventTypes(t, store, sess.ID)
		if counts[protocol.EventToolSuccess] != 16 {
			t.Fatalf("tool.success count = %d, want 16 (all 8 writes + 8 reads really succeeded)", counts[protocol.EventToolSuccess])
		}
		stale, verified := 0, 0
		for k := 0; k < 8; k++ {
			body, ok := decodeToolSuccessByProviderID(t, store, sess.ID, fmt.Sprintf("r%d", k))
			if !ok {
				t.Fatalf("missing read success for r%d", k)
			}
			verified++
			if !strings.Contains(body, fmt.Sprintf("NEW-%d", k)) || strings.Contains(body, fmt.Sprintf("OLD-%d", k)) {
				stale++
			}
		}
		if verified != 8 || stale != 0 {
			t.Fatalf("stale/verified = %d/%d, want 0/8 stale reads", stale, verified)
		}
	})
}

type gateParallelTool struct {
	entered chan<- int
	release <-chan struct{}
	tracker *tsBenchTracker
}

func (g *gateParallelTool) Name() string                 { return "gate_par" }
func (g *gateParallelTool) Description() string          { return "gated parallel fixture tool" }
func (g *gateParallelTool) InputSchema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (g *gateParallelTool) ToolSafety() tool.SafetyInfo {
	return tool.SafetyInfo{ConcurrentSafe: true, ConcurrentSafeSet: true, SideEffectScope: tool.ScopeNone}
}
func (g *gateParallelTool) Prepare(json.RawMessage, *tool.Env) (*tool.Plan, error) {
	g.tracker.recordPrepare()
	return &tool.Plan{Run: func(ctx context.Context) (*tool.Result, error) {
		done := g.tracker.begin(true)
		defer done()
		g.entered <- 1
		select {
		case <-g.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: "ok"}}}, nil
	}}, nil
}

func countEventTypes(t *testing.T, store *state.Store, sessionID string) map[string]int {
	t.Helper()
	events, err := store.ReadEvents(context.Background(), sessionID, 0, 1<<62, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]int)
	for _, e := range events {
		out[e.Type]++
	}
	return out
}
