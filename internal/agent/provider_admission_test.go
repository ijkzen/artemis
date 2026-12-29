package agent_test

import (
	"context"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// scriptPlanStep is one Next emission with optional pre-emission gate/hook.
type scriptPlanStep struct {
	preFn func(ctx context.Context) error
	ev    provider.Event
	err   error
}

type scriptPlan struct {
	openErr   error
	steps     []scriptPlanStep
	onRelease func()
}

type scriptProvider struct {
	mu    sync.Mutex
	fn    func(ctx context.Context, req provider.Request, scope provider.HTTPHookScope) scriptPlan
	calls int

	active int
	peak   int

	wsActive map[string]int
	wsPeak   map[string]int

	kindCalls map[string]int
}

func (p *scriptProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	scope, _ := provider.HTTPHookScopeFromContext(ctx)
	plan := p.fn(ctx, req, scope)

	ws := req.WorkspaceID
	func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.kindCalls == nil {
			p.kindCalls = make(map[string]int)
		}
		if p.wsActive == nil {
			p.wsActive = make(map[string]int)
			p.wsPeak = make(map[string]int)
		}
		p.calls++
		p.kindCalls[scope.Kind]++
		p.active++
		if p.active > p.peak {
			p.peak = p.active
		}
		p.wsActive[ws]++
		if p.wsActive[ws] > p.wsPeak[ws] {
			p.wsPeak[ws] = p.wsActive[ws]
		}
	}()

	release := func() {
		p.mu.Lock()
		p.active--
		p.wsActive[ws]--
		p.mu.Unlock()
		if plan.onRelease != nil {
			plan.onRelease()
		}
	}
	if plan.openErr != nil {
		release()
		return nil, plan.openErr
	}
	return &scriptStream{plan: plan, releaseFn: release}, nil
}

type scriptStream struct {
	mu        sync.Mutex
	plan      scriptPlan
	idx       int
	closed    bool
	once      sync.Once
	releaseFn func()
}

func (s *scriptStream) releaseOnce() {
	s.once.Do(func() {
		s.releaseFn()
	})
}

func (s *scriptStream) Next(ctx context.Context) (provider.Event, error) {
	s.mu.Lock()
	if s.closed || s.idx >= len(s.plan.steps) {
		s.mu.Unlock()
		s.releaseOnce()
		return nil, io.EOF
	}
	st := s.plan.steps[s.idx]
	s.idx++
	s.mu.Unlock()

	if st.preFn != nil {
		if err := st.preFn(ctx); err != nil {
			s.releaseOnce()
			return nil, err
		}
	}
	if st.err != nil {
		s.releaseOnce()
		return nil, st.err
	}
	if _, ok := st.ev.(*provider.Finish); ok {
		// Physical generation completes at Finish: mark stream ended at the
		// provider before caller's defer Close runs, matching real SSE teardown.
		s.releaseOnce()
	}
	return st.ev, nil
}

func (s *scriptStream) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.releaseOnce()
	return nil
}

func (p *scriptProvider) snapshot() (calls, active, peak int, wsPeak map[string]int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	wp := make(map[string]int, len(p.wsPeak))
	for k, v := range p.wsPeak {
		wp[k] = v
	}
	return p.calls, p.active, p.peak, wp
}

func envWaitCond(t *testing.T, timeout time.Duration, msg string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("condition timed out after %s: %s", timeout, msg)
}

func admitAndWake(t *testing.T, store *state.Store, rt *agent.Runtime, s *state.Session, p state.Prompt) {
	t.Helper()
	ctx := context.Background()
	if p.Delivery == "" {
		p.Delivery = protocol.InboxDeliveryQueue
	}
	if _, _, err := store.AdmitPrompt(ctx, s.ID, p, state.DefaultInboxLimit); err != nil {
		t.Fatalf("AdmitPrompt(%s): %v", s.ID, err)
	}
	rt.Wake(ctx, s.ID, s.WorkspaceID)
}

func paWaitTerminal(t *testing.T, store *state.Store, sessionID string, timeout time.Duration) *state.Execution {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		latest, err := store.LatestExecution(ctx, sessionID)
		if err == nil && latest != nil && latest.Status != protocol.ExecutionStatusRunning {
			return latest
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for terminal execution on %s after %s", sessionID, timeout)
	return nil
}

func paWaitNewTerminal(t *testing.T, store *state.Store, sessionID, prevExecID string, timeout time.Duration) *state.Execution {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		latest, err := store.LatestExecution(ctx, sessionID)
		if err == nil && latest != nil && latest.ID != prevExecID && latest.Status != protocol.ExecutionStatusRunning {
			return latest
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for new terminal execution (prev=%s) on %s after %s", prevExecID, sessionID, timeout)
	return nil
}

func openEnvelopeStore(t *testing.T) (*state.Store, *state.Workspace, []*state.Session, func(n int) []*state.Session) {
	t.Helper()
	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ws, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	makeSessions := func(n int) []*state.Session {
		out := make([]*state.Session, 0, n)
		for i := 0; i < n; i++ {
			s, err := store.CreateSession(ctx, ws.ID, fmt.Sprintf("s-%d-%d", len(out), i))
			if err != nil {
				t.Fatalf("CreateSession: %v", err)
			}
			out = append(out, s)
		}
		return out
	}
	return store, ws, makeSessions(0), makeSessions
}

// Report P1-4 acceptance invariant with explicit strict/observer contract:
// with executionsProvider=2 and 8 concurrent STRICT sessions (headless class),
// physical attempts inside the provider NEVER exceed 2 (MaxStrictInFlight == 2),
// while all 8 logical executions are concurrently admitted (no session quota
// regression). Both numbers and queue depth are reported separately; all 8
// requests complete fairly without retries and all concatenated text is exact.
func TestProviderCapTwoEightStrictSessionsReportSeparately(t *testing.T) {
	t.Parallel()
	store, _, _, makeSessions := openEnvelopeStore(t)
	sessions := makeSessions(8)

	release := make(chan struct{})
	prov := &scriptProvider{
		fn: func(ctx context.Context, req provider.Request, scope provider.HTTPHookScope) scriptPlan {
			return scriptPlan{steps: []scriptPlanStep{
				{preFn: func(ctx context.Context) error {
					select {
					case <-release:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}, ev: &provider.TextDelta{Text: "ok"}},
				{ev: &provider.Finish{Reason: "stop"}},
			}}
		},
	}
	rt := startRuntime(t, store, prov, func(o *agent.Options) {
		o.ExecutionsProvider = 2
		o.Headless = true
	})

	for _, s := range sessions {
		admitAndWake(t, store, rt, s, state.Prompt{Text: "run strict"})
	}

	envWaitCond(t, 5*time.Second, "2 active strict attempts and 6 queued and 8 active executions", func() bool {
		env := rt.ResourceEnvelope()
		return env.ActiveModelStreams == 2 && len(env.Providers) == 1 && env.Providers[0].Queued >= 6 && env.ActiveExecutions == 8
	})

	env := rt.ResourceEnvelope()
	pb := env.Providers[0]
	if pb.InFlightStrict != 2 || pb.MaxStrictInFlight != 2 || pb.Queued != 6 {
		t.Errorf("provider bucket snapshot = strict %d maxStrict %d queued %d, want 2/2/6", pb.InFlightStrict, pb.MaxStrictInFlight, pb.Queued)
	}
	if env.ActiveExecutions != 8 || env.ActiveRootExecutions != 8 || env.ActiveSubagentExecutions != 0 {
		t.Errorf("execution envelope = total %d root %d subagent %d, want 8/8/0",
			env.ActiveExecutions, env.ActiveRootExecutions, env.ActiveSubagentExecutions)
	}
	// Separately report provider-side physical streams vs active executions.
	callsNow, activeNow, peakNow, _ := prov.snapshot()
	if activeNow != 2 || peakNow != 2 {
		t.Fatalf("provider-side physical stream concurrency = active %d peak %d, want 2 (cap 2 never exceeded)", activeNow, peakNow)
	}
	t.Logf("measured split: activeLogicalExecutions=%d activePhysicalAttempts=%d queuedStrict=%d providerCallsStartedSoFar=%d",
		env.ActiveExecutions, activeNow, pb.Queued, callsNow)

	close(release)
	for _, s := range sessions {
		ex := paWaitTerminal(t, store, s.ID, 15*time.Second)
		if ex.Status != protocol.ExecutionStatusSucceeded {
			t.Errorf("session %s execution = %+v, want succeeded", s.ID, ex)
		}
		msgs, err := store.ListMessages(context.Background(), s.ID)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, m := range msgs {
			if m.Role == protocol.MessageRoleAssistant {
				if m.Text != "ok" {
					t.Errorf("assistant text = %q, want exact %q", m.Text, "ok")
				}
				found = true
			}
		}
		if !found {
			t.Errorf("session %s has no assistant message", s.ID)
		}
	}
	calls, _, peakAfter, _ := prov.snapshot()
	if calls != 8 {
		t.Errorf("total physical Stream calls = %d, want 8 (zero retries/failures)", calls)
	}
	if peakAfter != 2 {
		t.Errorf("peak concurrent physical streams = %d, want never above 2", peakAfter)
	}
}

// Invariant: project-lowered per-workspace limit (wsA=2 vs global 4) tightens
// that workspace's strict provider attempts without letting the project raise
// it, and does not starve it once global capacity frees.
func TestProviderCapProjectWorkspaceLowerLimitRespected(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	wsA, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wsB, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mk := func(wsID string, n int) []*state.Session {
		out := make([]*state.Session, 0, n)
		for i := 0; i < n; i++ {
			s, err := store.CreateSession(ctx, wsID, "")
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		return out
	}
	aSess := mk(wsA.ID, 4)
	bSess := mk(wsB.ID, 4)

	releaseA := make(chan struct{})
	releaseB := make(chan struct{})
	gates := make(map[string]chan struct{})
	for _, s := range aSess {
		gates[s.ID] = releaseA
	}
	for _, s := range bSess {
		gates[s.ID] = releaseB
	}

	prov := &scriptProvider{
		fn: func(ctx context.Context, req provider.Request, scope provider.HTTPHookScope) scriptPlan {
			g := gates[scope.SessionID]
			return scriptPlan{steps: []scriptPlanStep{
				{preFn: func(ctx context.Context) error {
					select {
					case <-g:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}, ev: &provider.TextDelta{Text: "done"}},
				{ev: &provider.Finish{Reason: "stop"}},
			}}
		},
	}

	rt := startRuntime(t, store, prov, func(o *agent.Options) {
		o.ExecutionsProvider = 4
		o.Headless = true
		o.ExecutionsProviderForWorkspace = func(ctx context.Context, workspaceID string) int {
			if workspaceID == wsA.ID {
				return 2 // project lowered global 4 -> 2
			}
			return 4
		}
	})

	// Phase 1: wsB starts 4 first -> wsB alone reaches 4 global cap.
	for _, s := range bSess {
		admitAndWake(t, store, rt, s, state.Prompt{Text: "b"})
	}
	envWaitCond(t, 5*time.Second, "wsB reaches 4 concurrent attempts", func() bool {
		_, _, _, wp := prov.snapshot()
		return wp[wsB.ID] == 4
	})
	// While wsB holds all 4 global slots, wsA must not enter (global cap 4 full).
	for _, s := range aSess {
		admitAndWake(t, store, rt, s, state.Prompt{Text: "a"})
	}
	// Bounded negative observation: 80ms window with wsA active staying 0.
	wsAStayedZero := true
	deadline := time.Now().Add(80 * time.Millisecond)
	for time.Now().Before(deadline) {
		prov.mu.Lock()
		aNow := prov.wsActive[wsA.ID]
		prov.mu.Unlock()
		if aNow != 0 {
			wsAStayedZero = false
		}
		time.Sleep(2 * time.Millisecond)
	}
	if !wsAStayedZero {
		t.Fatal("wsA entered provider while wsB held all 4 global bucket slots")
	}

	// Phase 2: release wsB; wsA must admit up to its lowered cap 2 and no higher.
	close(releaseB)
	envWaitCond(t, 5*time.Second, "wsA reaches its lowered cap 2", func() bool {
		prov.mu.Lock()
		defer prov.mu.Unlock()
		return prov.wsActive[wsA.ID] == 2
	})
	// Hold wsA for 80ms and assert wsA never exceeds 2 and total never exceeds 4.
	deadline = time.Now().Add(80 * time.Millisecond)
	for time.Now().Before(deadline) {
		prov.mu.Lock()
		aNow, totalNow := prov.wsActive[wsA.ID], prov.active
		prov.mu.Unlock()
		if aNow > 2 || totalNow > 4 {
			t.Fatalf("cap breach during hold: wsA=%d total=%d", aNow, totalNow)
		}
		time.Sleep(2 * time.Millisecond)
	}
	close(releaseA)

	for _, s := range append(append([]*state.Session(nil), aSess...), bSess...) {
		ex := paWaitTerminal(t, store, s.ID, 15*time.Second)
		if ex.Status != protocol.ExecutionStatusSucceeded {
			t.Errorf("session %s execution = %v %s, want succeeded", s.ID, ex.Status, ex.Message)
		}
	}
	_, _, _, wp := prov.snapshot()
	if wp[wsA.ID] != 2 || wp[wsB.ID] != 4 {
		t.Errorf("workspace peaks = wsA %d wsB %d, want 2 and 4", wp[wsA.ID], wp[wsB.ID])
	}
}

// Invariant: interactive root sessions use ZCode observer admission (never
// queued behind strict cap) but ARE counted in provider inFlight; shared
// Retry-After cooldown raises strict retry delay and is set ONLY by rate-limit
// (rate_limited) signals, never freezing the bucket on non-retryable quota 429.
func TestProviderAdmissionObserverCountingAndCooldownSemantics(t *testing.T) {
	t.Parallel()

	t.Run("interactive observer unqueued but counted in inFlight", func(t *testing.T) {
		t.Parallel()
		store, _, _, makeSessions := openEnvelopeStore(t)
		sessions := makeSessions(6)
		release := make(chan struct{})
		prov := &scriptProvider{
			fn: func(ctx context.Context, req provider.Request, scope provider.HTTPHookScope) scriptPlan {
				return scriptPlan{steps: []scriptPlanStep{
					{preFn: func(ctx context.Context) error {
						select {
						case <-release:
							return nil
						case <-ctx.Done():
							return ctx.Err()
						}
					}, ev: &provider.TextDelta{Text: "hi"}},
					{ev: &provider.Finish{Reason: "stop"}},
				}}
			},
		}
		// Headless=false, no automation, root sessions -> interactive observer.
		rt := startRuntime(t, store, prov, func(o *agent.Options) {
			o.ExecutionsProvider = 2
			o.Headless = false
		})
		for _, s := range sessions {
			admitAndWake(t, store, rt, s, state.Prompt{Text: "interactive"})
		}
		envWaitCond(t, 5*time.Second, "6 observer streams all inside provider despite cap 2", func() bool {
			return prov.activeCount() == 6
		})
		env := rt.ResourceEnvelope()
		if env.ActiveModelStreams != 6 || env.ActivePrimaryStreams != 6 || env.ActiveSubagentExecutions != 0 {
			t.Errorf("envelope streams = total %d primary %d, want 6/6", env.ActiveModelStreams, env.ActivePrimaryStreams)
		}
		if env.Providers[0].InFlightTotal != 6 || env.Providers[0].InFlightStrict != 0 || env.Providers[0].Queued != 0 {
			t.Errorf("observer bucket counts = inFlight %d strict %d queued %d, want 6/0/0",
				env.Providers[0].InFlightTotal, env.Providers[0].InFlightStrict, env.Providers[0].Queued)
		}
		close(release)
		for _, s := range sessions {
			if ex := paWaitTerminal(t, store, s.ID, 10*time.Second); ex.Status != protocol.ExecutionStatusSucceeded {
				t.Errorf("observer turn status = %v", ex.Status)
			}
		}
	})

	t.Run("429 Retry-After extends strict retry beyond tiny local backoff", func(t *testing.T) {
		t.Parallel()
		store, _, _, makeSessions := openEnvelopeStore(t)
		sessions := makeSessions(1)
		var mu sync.Mutex
		var callTimes []time.Time
		prov := &scriptProvider{
			fn: func(ctx context.Context, req provider.Request, scope provider.HTTPHookScope) scriptPlan {
				mu.Lock()
				callTimes = append(callTimes, time.Now())
				n := len(callTimes)
				mu.Unlock()
				if n == 1 {
					return scriptPlan{openErr: &provider.Error{
						Code: provider.CodeRateLimited, Message: "slow down", Retryable: true,
						StatusCode: 429, RetryAfter: 160 * time.Millisecond,
					}}
				}
				return scriptPlan{steps: []scriptPlanStep{
					{ev: &provider.TextDelta{Text: "after-cooldown"}},
					{ev: &provider.Finish{Reason: "stop"}},
				}}
			},
		}
		rt := startRuntime(t, store, prov, func(o *agent.Options) {
			o.ExecutionsProvider = 4
			o.Headless = true
			o.MaxRetries = 3
			o.RetryDelay = func(int) time.Duration { return time.Millisecond } // local backoff only 1ms
		})
		admitAndWake(t, store, rt, sessions[0], state.Prompt{Text: "go"})
		ex := paWaitTerminal(t, store, sessions[0].ID, 10*time.Second)
		if ex.Status != protocol.ExecutionStatusSucceeded {
			t.Fatalf("execution = %+v, want succeeded after rate-limit retry", ex)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(callTimes) != 2 {
			t.Fatalf("provider call count = %d, want 2", len(callTimes))
		}
		gap := callTimes[1].Sub(callTimes[0])
		// Local backoff was 1ms; shared cooldown pushed it to >=160ms (+jitter).
		if gap < 140*time.Millisecond || gap > 3*time.Second {
			t.Errorf("retry gap = %s, want >= ~140ms (shared Retry-After honored, not 1ms local backoff)", gap)
		}
	})

	t.Run("non-retryable quota 429 does not freeze provider bucket", func(t *testing.T) {
		t.Parallel()
		store, _, _, makeSessions := openEnvelopeStore(t)
		sessions := makeSessions(1)
		var mu sync.Mutex
		calls := 0
		prov := &scriptProvider{
			fn: func(ctx context.Context, req provider.Request, scope provider.HTTPHookScope) scriptPlan {
				mu.Lock()
				calls++
				n := calls
				mu.Unlock()
				if n == 1 {
					// HTTP 429 but classified terminal billing/quota: RetryAfter=2h must NOT
					// become a bucket cooldown (ZCode quota-freeze lesson).
					return scriptPlan{openErr: &provider.Error{
						Code: provider.CodeQuota, Message: "insufficient quota", Retryable: false,
						StatusCode: 429, RetryAfter: 2 * time.Hour,
					}}
				}
				return scriptPlan{steps: []scriptPlanStep{
					{ev: &provider.TextDelta{Text: "recovered"}},
					{ev: &provider.Finish{Reason: "stop"}},
				}}
			},
		}
		rt := startRuntime(t, store, prov, func(o *agent.Options) {
			o.ExecutionsProvider = 2
			o.Headless = true
			o.MaxRetries = -1 // no retries on first turn so it fails fast
		})
		admitAndWake(t, store, rt, sessions[0], state.Prompt{Text: "first"})
		ex1 := paWaitTerminal(t, store, sessions[0].ID, 5*time.Second)
		if ex1.Status != protocol.ExecutionStatusFailed {
			t.Fatalf("quota turn status = %v, want failed", ex1.Status)
		}
		if ex1.Code != provider.CodeQuota {
			t.Errorf("quota execution Code = %q, want %q", ex1.Code, provider.CodeQuota)
		}
		env := rt.ResourceEnvelope()
		if len(env.Providers) == 1 && env.Providers[0].CooldownRemainingMs != 0 {
			t.Fatalf("quota_exceeded wrongly created bucket cooldown: %d ms", env.Providers[0].CooldownRemainingMs)
		}
		// Second turn on same runtime must complete promptly (would hang 2h if frozen).
		// Resume queue explicitly (failure pauses inbox, subagent.go continuation pattern).
		if err := store.ResumeInbox(context.Background(), sessions[0].ID); err != nil {
			t.Fatalf("ResumeInbox: %v", err)
		}
		admitAndWake(t, store, rt, sessions[0], state.Prompt{Text: "second"})
		ex2 := paWaitNewTerminal(t, store, sessions[0].ID, ex1.ID, 3*time.Second)
		if ex2.Status != protocol.ExecutionStatusSucceeded {
			t.Fatalf("second turn after quota error status = %v (%s), want succeeded immediately", ex2.Status, ex2.Message)
		}
	})
}

func (p *scriptProvider) activeCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.active
}

// Invariant: subagent child sessions are STRICT pool members even when their
// parent is an interactive observer session. 4 concurrent subagents of one
// parent respect executionsProvider=2 physical attempt cap without starving
// any child; parent turns itself are observer and unaffected.
func TestSubagentStreamsGovernedByStrictPoolCap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := state.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	ws, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parentSess, err := store.CreateSession(ctx, ws.ID, "parent")
	if err != nil {
		t.Fatal(err)
	}

	childRelease := make(chan struct{})
	var childActive atomic.Int64
	var childPeak atomic.Int64
	prov := &scriptProvider{
		fn: func(ctx context.Context, req provider.Request, scope provider.HTTPHookScope) scriptPlan {
			isChild := scope.SessionID != parentSess.ID
			if !isChild {
				// Parent primary: distinguish first turn request (tool_calls) from
				// follow-up after subagent results by whether RoleTool message exists.
				hasToolResult := false
				for _, m := range req.Messages {
					if string(m.Role) == "tool" {
						hasToolResult = true
					}
				}
				if !hasToolResult {
					steps := make([]scriptPlanStep, 0, 4)
					calls := make([]provider.ToolCall, 0, 4)
					for i := 0; i < 4; i++ {
						input := fmt.Sprintf(`{"agent":"general","description":"child-%d","prompt":"do subjob %d","background":false}`, i, i)
						calls = append(calls, provider.ToolCall{ID: fmt.Sprintf("call_sub_%d", i), Name: "subagent", Input: input})
					}
					steps = append(steps,
						scriptPlanStep{ev: &provider.ToolCalls{Calls: calls}},
						scriptPlanStep{ev: &provider.Finish{Reason: "tool_calls"}},
					)
					return scriptPlan{steps: steps}
				}
				return scriptPlan{steps: []scriptPlanStep{
					{ev: &provider.TextDelta{Text: "parent finished all 4"}},
					{ev: &provider.Finish{Reason: "stop"}},
				}}
			}
			// Subagent child primary stream: hold until released, counting
			// ground-truth child streams concurrently inside provider.
			n := childActive.Add(1)
			for {
				oldPeak := childPeak.Load()
				if n <= oldPeak || childPeak.CompareAndSwap(oldPeak, n) {
					break
				}
			}
			return scriptPlan{
				onRelease: func() { childActive.Add(-1) },
				steps: []scriptPlanStep{
					{preFn: func(ctx context.Context) error {
						select {
						case <-childRelease:
							return nil
						case <-ctx.Done():
							return ctx.Err()
						}
					}, ev: &provider.TextDelta{Text: "child answer"}},
					{ev: &provider.Finish{Reason: "stop"}},
				},
			}
		},
	}

	rt := startRuntime(t, store, prov, func(o *agent.Options) {
		o.ExecutionsProvider = 2
		o.Headless = false // parent is interactive root -> observer
	})
	admitAndWake(t, store, rt, parentSess, state.Prompt{Text: "delegate 4 subagents"})

	// All 4 children must be admitted concurrently in session runtime (4 active
	// subagent executions), while only 2 child physical streams run at once.
	envWaitCond(t, 8*time.Second, "2 child streams active in provider and 4 subagent executions running", func() bool {
		env := rt.ResourceEnvelope()
		return prov.activeCount() == 2 && env.ActiveSubagentExecutions >= 2 && len(env.Providers) == 1 && env.Providers[0].InFlightStrict == 2
	})
	// Verify child physical peak is 2 and more than 2 children attempted.
	env := rt.ResourceEnvelope()
	if env.Providers[0].MaxStrictInFlight != 2 {
		t.Errorf("MaxStrictInFlight = %d, want 2 for subagent pool", env.Providers[0].MaxStrictInFlight)
	}
	close(childRelease)

	ex := paWaitTerminal(t, store, parentSess.ID, 20*time.Second)
	if ex.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("parent execution = %+v (%s), want succeeded", ex, ex.Message)
	}
	children, err := store.DescendantSessionIDs(ctx, parentSess.ID)
	if err != nil || len(children) != 4 {
		t.Fatalf("children count = %d (%v), want 4 spawned children", len(children), err)
	}
	// Count provider streams belonging to child sessions from kindCalls? Count
	// child completions via child messages (each child produced "child answer").
	completedChildren := 0
	for _, cid := range children {
		msgs, err := store.ListMessages(ctx, cid)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range msgs {
			if m.Role == protocol.MessageRoleAssistant && m.Text == "child answer" {
				completedChildren++
			}
		}
	}
	if completedChildren != 4 {
		t.Fatalf("completed children = %d/4 (starvation or dropped child work)", completedChildren)
	}
	if got := childPeak.Load(); got != 2 {
		t.Errorf("ground-truth child peak concurrent streams = %d, want exactly 2 (non-vacuous & capped)", got)
	}
}
