package agent_test

import (
	"context"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// Invariant (runs in make check under -race): the formal
// BenchmarkRuntimeProviderEnvelope contract fixtures are NOT vacuous and use
// only public agent.Options: strict cap holds exact hard ceiling with real
// provider concurrency, every session gets its own exact response text, and
// headless budget windows leave zero residual entries.
func TestProviderEnvelopeFixtureStrictCapExactTextAndCleanup(t *testing.T) {
	t.Parallel()
	store, _, _, makeSessions := openEnvelopeStore(t)
	sessions := makeSessions(8)
	want := make(map[string]string, len(sessions))
	for i, s := range sessions {
		want[s.ID] = "reply-for-session-" + string(rune('a'+i))
	}
	release := make(chan struct{})
	prov := &scriptProvider{fn: func(ctx context.Context, req provider.Request, scope provider.HTTPHookScope) scriptPlan {
		text := want[scope.SessionID]
		return scriptPlan{steps: []scriptPlanStep{
			{preFn: func(ctx context.Context) error {
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}, ev: &provider.TextDelta{Text: text}},
			{ev: &provider.Usage{InputTokens: 16, OutputTokens: 8}},
			{ev: &provider.Finish{Reason: "stop"}},
		}}
	}}
	rt := startRuntime(t, store, prov, func(o *agent.Options) {
		o.ExecutionsProvider = 2
		o.Headless = true
	})
	for _, s := range sessions {
		admitAndWake(t, store, rt, s, state.Prompt{Text: "strict task"})
	}
	envWaitCond(t, 5*time.Second, "strict streams saturate cap 2 with 6 queued", func() bool {
		env := rt.ResourceEnvelope()
		return prov.activeCount() == 2 && len(env.Providers) == 1 && env.Providers[0].Queued == 6
	})
	env := rt.ResourceEnvelope()
	if env.Providers[0].MaxStrictInFlight != 2 || env.Providers[0].InFlightStrict != 2 {
		t.Fatalf("MaxStrictInFlight=%d InFlightStrict=%d, want 2/2", env.Providers[0].MaxStrictInFlight, env.Providers[0].InFlightStrict)
	}
	close(release)
	for _, s := range sessions {
		ex := paWaitTerminal(t, store, s.ID, 10*time.Second)
		if ex.Status != protocol.ExecutionStatusSucceeded {
			t.Fatalf("session %s status=%v message=%s, want succeeded", s.ID, ex.Status, ex.Message)
		}
		texts := assistantTexts(t, store, s.ID)
		if len(texts) != 1 || texts[0] != want[s.ID] {
			t.Fatalf("session %s texts=%v, want exactly [%s]", s.ID, texts, want[s.ID])
		}
	}
	if got := len(rt.ActiveTreeBudgets()); got != 0 {
		t.Fatalf("ActiveTreeBudgets residual = %d, want 0 after fixture turns", got)
	}
}

// Invariant: Options{} (zero value) defaults strict executionsProvider to
// DefaultExecutionsProvider (4) and caps strict streams at 4; explicit
// ExecutionsProvider=-1 disables limiter so all 8 strict streams overlap.
func TestProviderEnvelopeFixtureZeroValueDefaultFourAndNegativeOff(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		cap  int
		want int
	}{
		{name: "zero default uses 4", cap: 0, want: 4},
		{name: "negative disables limiter", cap: -1, want: 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, _, _, makeSessions := openEnvelopeStore(t)
			sessions := makeSessions(8)
			release := make(chan struct{})
			prov := &scriptProvider{fn: func(ctx context.Context, req provider.Request, scope provider.HTTPHookScope) scriptPlan {
				return scriptPlan{steps: []scriptPlanStep{
					{preFn: func(ctx context.Context) error {
						select {
						case <-release:
							return nil
						case <-ctx.Done():
							return ctx.Err()
						}
					}, ev: &provider.TextDelta{Text: "x"}},
					{ev: &provider.Finish{Reason: "stop"}},
				}}
			}}
			rt := startRuntime(t, store, prov, func(o *agent.Options) {
				o.ExecutionsProvider = tc.cap
				o.Headless = true
			})
			for _, s := range sessions {
				admitAndWake(t, store, rt, s, state.Prompt{Text: "go"})
			}
			envWaitCond(t, 5*time.Second, "provider active reaches expected", func() bool {
				return prov.activeCount() == tc.want
			})
			time.Sleep(20 * time.Millisecond)
			if got := prov.activeCount(); got != tc.want {
				t.Fatalf("provider active after hold = %d, want %d", got, tc.want)
			}
			close(release)
			for _, s := range sessions {
				if ex := paWaitTerminal(t, store, s.ID, 10*time.Second); ex.Status != protocol.ExecutionStatusSucceeded {
					t.Errorf("session status = %v", ex.Status)
				}
			}
		})
	}
}
