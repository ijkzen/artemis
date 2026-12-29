package agent_test

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

func budgetIsolateGuards(o *agent.Options) {
	o.Harness.RepeatGuard = boolPtr(false)
	o.Harness.VerifyEditGuard = boolPtr(false)
	o.Harness.NoActionGuard = boolPtr(false)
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

func assistantTexts(t *testing.T, store *state.Store, sessionID string) []string {
	t.Helper()
	msgs, err := store.ListMessages(context.Background(), sessionID)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range msgs {
		if m.Role == protocol.MessageRoleAssistant {
			out = append(out, m.Text)
		}
	}
	return out
}

// Invariant: budget MaxSteps allows at most N steps and fails attempt N+1 with
// code "budget_exceeded" BEFORE step.started is persisted (step.started ==
// step.ended == N, provider never called for step N+1), and never fakes success
// or interrupt. Finishing naturally within N steps succeeds normally.
func TestTreeBudgetMaxStepsExactBoundaryAndLedgerPairing(t *testing.T) {
	t.Parallel()

	t.Run("third step rejected before step.started with N=2 steps durable and paired", func(t *testing.T) {
		t.Parallel()
		store, session := newCompactionSession(t)
		var calls atomic.Int64
		prov := &scriptProvider{fn: func(ctx context.Context, req provider.Request, scope provider.HTTPHookScope) scriptPlan {
			n := calls.Add(1)
			input := fmt.Sprintf(`{"path":"step-%d.txt","content":"x"}`, n)
			return scriptPlan{steps: []scriptPlanStep{
				{ev: &provider.ToolCalls{Calls: []provider.ToolCall{{ID: fmt.Sprintf("w%d", n), Name: "write", Input: input}}}},
				{ev: &provider.Finish{Reason: "tool_calls"}},
			}}
		}}
		lim := agent.BudgetLimits{MaxSteps: 2}
		rt := startRuntime(t, store, prov, func(o *agent.Options) {
			o.Budgets.InteractiveTree = &lim
			budgetIsolateGuards(o)
		})
		promptSession(t, store, rt, session, "keep going forever")
		ex := paWaitTerminal(t, store, session.ID, 10*time.Second)
		if ex.Status != protocol.ExecutionStatusFailed || ex.Code != "budget_exceeded" {
			t.Fatalf("execution = %+v, want failed with code budget_exceeded", ex)
		}
		if !strings.Contains(ex.Message, "steps") {
			t.Errorf("failure message %q does not name steps dimension", ex.Message)
		}
		counts := countEventTypes(t, store, session.ID)
		if counts[protocol.EventStepStarted] != 2 || counts[protocol.EventStepEnded] != 2 {
			t.Errorf("durable steps: started=%d ended=%d, want 2/2 (no orphan step.started for rejected 3rd step)",
				counts[protocol.EventStepStarted], counts[protocol.EventStepEnded])
		}
		if got := calls.Load(); got != 2 {
			t.Errorf("provider model calls = %d, want 2 (3rd step model never invoked)", got)
		}
		if got := len(rt.ActiveTreeBudgets()); got != 0 {
			t.Errorf("ActiveTreeBudgets len = %d after turn end, want 0 (self-cleaning)", got)
		}
	})

	t.Run("natural finish within MaxSteps succeeds without budget error", func(t *testing.T) {
		t.Parallel()
		store, session := newCompactionSession(t)
		var calls atomic.Int64
		prov := &scriptProvider{fn: func(ctx context.Context, req provider.Request, scope provider.HTTPHookScope) scriptPlan {
			n := calls.Add(1)
			if n == 1 {
				return scriptPlan{steps: []scriptPlanStep{
					{ev: &provider.ToolCalls{Calls: []provider.ToolCall{{ID: "w1", Name: "write", Input: `{"path":"one.txt","content":"ok"}`}}}},
					{ev: &provider.Finish{Reason: "tool_calls"}},
				}}
			}
			return scriptPlan{steps: []scriptPlanStep{
				{ev: &provider.TextDelta{Text: "finished cleanly in two steps"}},
				{ev: &provider.Finish{Reason: "stop"}},
			}}
		}}
		lim := agent.BudgetLimits{MaxSteps: 3}
		rt := startRuntime(t, store, prov, func(o *agent.Options) {
			o.Budgets.InteractiveTree = &lim
			budgetIsolateGuards(o)
		})
		promptSession(t, store, rt, session, "do one edit then answer")
		ex := paWaitTerminal(t, store, session.ID, 10*time.Second)
		if ex.Status != protocol.ExecutionStatusSucceeded {
			t.Fatalf("execution = %+v (%s), want succeeded within MaxSteps=3", ex, ex.Message)
		}
		texts := assistantTexts(t, store, session.ID)
		found := false
		for _, s := range texts {
			if s == "finished cleanly in two steps" {
				found = true
			}
		}
		if !found {
			t.Errorf("assistant texts = %v, want final answer present", texts)
		}
	})
}

// Invariant: token and cost budgets accumulate normalized per-attempt Usage
// once per stream (no per-delta double count) and fail with budget_exceeded
// rather than succeeded, while step 2's completed assistant text stays durable.
func TestTreeBudgetTokensAndCostUSDEnforced(t *testing.T) {
	t.Parallel()

	t.Run("tokens cap 150 exceeded by second attempt 100+100 with durable texts", func(t *testing.T) {
		t.Parallel()
		store, session := newCompactionSession(t)
		var calls atomic.Int64
		prov := &scriptProvider{fn: func(ctx context.Context, req provider.Request, scope provider.HTTPHookScope) scriptPlan {
			n := calls.Add(1)
			if n == 1 {
				return scriptPlan{steps: []scriptPlanStep{
					{ev: &provider.TextDelta{Text: "s1-text"}},
					{ev: &provider.Usage{InputTokens: 60, OutputTokens: 40}},
					{ev: &provider.ToolCalls{Calls: []provider.ToolCall{{ID: "t1", Name: "write", Input: `{"path":"a.txt","content":"1"}`}}}},
					{ev: &provider.Finish{Reason: "tool_calls"}},
				}}
			}
			return scriptPlan{steps: []scriptPlanStep{
				{ev: &provider.TextDelta{Text: "s2-final-text"}},
				{ev: &provider.Usage{InputTokens: 70, OutputTokens: 30}},
				{ev: &provider.Finish{Reason: "stop"}},
			}}
		}}
		lim := agent.BudgetLimits{MaxTokens: 150}
		rt := startRuntime(t, store, prov, func(o *agent.Options) {
			o.Budgets.InteractiveTree = &lim
			o.NormalizeUsage = func(ctx context.Context, workspaceID, model string, u *provider.Usage) *protocol.UsageData {
				if u == nil {
					return nil
				}
				return &protocol.UsageData{
					InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
					TotalTokens: u.InputTokens + u.OutputTokens, Source: "provider",
				}
			}
			budgetIsolateGuards(o)
		})
		promptSession(t, store, rt, session, "two-step token task")
		ex := paWaitTerminal(t, store, session.ID, 10*time.Second)
		if ex.Status != protocol.ExecutionStatusFailed || ex.Code != "budget_exceeded" {
			t.Fatalf("execution = %+v, want failed budget_exceeded", ex)
		}
		if !strings.Contains(ex.Message, "tokens") {
			t.Errorf("failure message %q should name tokens", ex.Message)
		}
		if calls.Load() != 2 {
			t.Errorf("provider calls = %d, want 2", calls.Load())
		}
		texts := assistantTexts(t, store, session.ID)
		joined := strings.Join(texts, "|")
		if !strings.Contains(joined, "s1-text") || !strings.Contains(joined, "s2-final-text") {
			t.Errorf("durable assistant texts = %v, want both s1-text and s2-final-text preserved", texts)
		}
	})

	t.Run("cost_usd cap enforced from normalized CostUSD", func(t *testing.T) {
		t.Parallel()
		store, session := newCompactionSession(t)
		var calls atomic.Int64
		prov := &scriptProvider{fn: func(ctx context.Context, req provider.Request, scope provider.HTTPHookScope) scriptPlan {
			n := calls.Add(1)
			cost := 0.06
			steps := []scriptPlanStep{
				{ev: &provider.TextDelta{Text: fmt.Sprintf("cost-step-%d", n)}},
				{ev: &provider.Usage{InputTokens: 10, OutputTokens: 5, CostUSD: &cost}},
			}
			if n == 1 {
				steps = append(steps, scriptPlanStep{ev: &provider.ToolCalls{Calls: []provider.ToolCall{{ID: "c1", Name: "write", Input: `{"path":"c.txt","content":"1"}`}}}})
				steps = append(steps, scriptPlanStep{ev: &provider.Finish{Reason: "tool_calls"}})
			} else {
				steps = append(steps, scriptPlanStep{ev: &provider.Finish{Reason: "stop"}})
			}
			return scriptPlan{steps: steps}
		}}
		lim := agent.BudgetLimits{MaxCostUSD: 0.10}
		rt := startRuntime(t, store, prov, func(o *agent.Options) {
			o.Budgets.InteractiveTree = &lim
			budgetIsolateGuards(o)
		})
		promptSession(t, store, rt, session, "cost task")
		ex := paWaitTerminal(t, store, session.ID, 10*time.Second)
		if ex.Status != protocol.ExecutionStatusFailed || ex.Code != "budget_exceeded" {
			t.Fatalf("execution = %+v, want failed budget_exceeded for cost", ex)
		}
		if !strings.Contains(ex.Message, "cost_usd") {
			t.Errorf("failure message %q should name cost_usd dimension", ex.Message)
		}
	})
}

// Invariant: wall-clock budget bounds a silent provider stream at the budget
// deadline WITHOUT cancelling execution.ctx (so outcome is failed/budget_exceeded
// not interrupted/user) and partial text already streamed is closed once and
// durably preserved (P0-1 once-per-message ledger).
func TestTreeBudgetWallClockStopsSilentStreamPreservesPartialText(t *testing.T) {
	t.Parallel()
	store, session := newCompactionSession(t)
	holdEntered := make(chan struct{})
	prov := &scriptProvider{fn: func(ctx context.Context, req provider.Request, scope provider.HTTPHookScope) scriptPlan {
		return scriptPlan{steps: []scriptPlanStep{
			{ev: &provider.TextDelta{Text: "partial-before-wall"}},
			{preFn: func(ctx context.Context) error {
				close(holdEntered)
				<-ctx.Done() // silent provider until ctx (budget deadline) expires
				return ctx.Err()
			}},
		}}
	}}
	lim := agent.BudgetLimits{MaxWallClock: 400 * time.Millisecond}
	rt := startRuntime(t, store, prov, func(o *agent.Options) {
		o.Budgets.Automation = &lim
		o.InactivityTimeout = 5 * time.Minute // ensure cutoff comes from budget, NOT inactivity timeout
	})

	start := time.Now()
	admitAndWake(t, store, rt, session, state.Prompt{
		Text:   "automation silent task",
		Source: state.InboxSource{Type: state.InboxSourceAutomation, ID: "auto_wall:run-1"},
	})
	// Wait until either provider Hold is entered OR budget already tripped into a
	// terminal execution before Hold (extreme host starvation between first delta
	// and second Next): both paths must end failed/budget_exceeded with partial
	// text intact. Never wait blindly on holdEntered with a tight budget.
	var holdSeen atomic.Bool
	holdWatch := make(chan struct{})
	go func() {
		select {
		case <-holdEntered:
			holdSeen.Store(true)
		case <-holdWatch:
		}
	}()
	deadline := time.Now().Add(10 * time.Second)
	for !holdSeen.Load() {
		ex, err := store.LatestExecution(context.Background(), session.ID)
		if err == nil && ex != nil && ex.Status != protocol.ExecutionStatusRunning {
			break
		}
		if time.Now().After(deadline) {
			close(holdWatch)
			t.Fatalf("neither provider hold nor terminal reached within 10s")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(holdWatch)
	ex := paWaitTerminal(t, store, session.ID, 10*time.Second)
	elapsed := time.Since(start)
	if ex.Status != protocol.ExecutionStatusFailed || ex.Code != "budget_exceeded" {
		t.Fatalf("execution = %+v, want failed with budget_exceeded (not interrupted!)", ex)
	}
	if ex.Reason == protocol.InterruptReasonUser {
		t.Errorf("budget stop mislabeled reason=user: %+v", ex)
	}
	if !strings.Contains(ex.Message, "wall_clock") {
		t.Errorf("failure message %q should name wall_clock", ex.Message)
	}
	if elapsed > 5*time.Second {
		t.Errorf("wall budget took %s to terminate silent stream, want prompt cutoff (<< 5m inactivity)", elapsed)
	}
	texts := assistantTexts(t, store, session.ID)
	foundPartial := 0
	for _, s := range texts {
		if s == "partial-before-wall" {
			foundPartial++
		}
	}
	if foundPartial != 1 {
		t.Errorf("assistant messages with partial text = %d (%v), want exactly 1 (partial flushed once)", foundPartial, texts)
	}
}

// Invariant: a subagent child shares the root's live budget window (ActiveTurns
// reaches 2 on the same root key) and its physical Usage charges the shared
// tree budget so root fails when child consumption crosses MaxTokens; after
// all turns finish, the window map entry is deleted (refs==0 self-cleaning).
func TestTreeBudgetSharedAcrossSubagentTreeAndWindowSelfCleans(t *testing.T) {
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

	childAtFinishGate := make(chan struct{})
	allowChildFinish := make(chan struct{})
	var parentModelCalls atomic.Int64

	prov := &scriptProvider{fn: func(ctx context.Context, req provider.Request, scope provider.HTTPHookScope) scriptPlan {
		if scope.SessionID == parentSess.ID {
			n := parentModelCalls.Add(1)
			if n == 1 {
				input := `{"agent":"general","description":"child-budget","prompt":"child work","background":false}`
				return scriptPlan{steps: []scriptPlanStep{
					{ev: &provider.ToolCalls{Calls: []provider.ToolCall{{ID: "sub1", Name: "subagent", Input: input}}}},
					{ev: &provider.Finish{Reason: "tool_calls"}},
				}}
			}
			// Parent's follow-up call must NEVER be reached if child tokens
			// tripped shared tree budget after step 1.
			return scriptPlan{steps: []scriptPlanStep{
				{ev: &provider.TextDelta{Text: "parent should not finish normally"}},
				{ev: &provider.Finish{Reason: "stop"}},
			}}
		}
		// Child stream: emit Usage 150 tokens, pause at Finish gate so test can
		// verify shared window ActiveTurns==2 while both root and child are attached.
		return scriptPlan{steps: []scriptPlanStep{
			{ev: &provider.TextDelta{Text: "child answer"}},
			{ev: &provider.Usage{InputTokens: 120, OutputTokens: 30}},
			{preFn: func(ctx context.Context) error {
				close(childAtFinishGate)
				select {
				case <-allowChildFinish:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}, ev: &provider.Finish{Reason: "stop"}},
		}}
	}}

	lim := agent.BudgetLimits{MaxTokens: 150}
	rt := startRuntime(t, store, prov, func(o *agent.Options) {
		o.Budgets.InteractiveTree = &lim
		budgetIsolateGuards(o)
	})

	promptSession(t, store, rt, parentSess, "parent delegates child that consumes 150 tokens")
	select {
	case <-childAtFinishGate:
	case <-time.After(10 * time.Second):
		t.Fatal("child never reached Finish gate")
	}

	// Non-vacuous window sharing assertion: ONE window keyed by root session ID,
	// with ActiveTurns == 2 (root turn + child turn concurrently attached).
	snaps := rt.ActiveTreeBudgets()
	if len(snaps) != 1 {
		close(allowChildFinish)
		t.Fatalf("ActiveTreeBudgets len = %d, want 1 shared window for root+child", len(snaps))
	}
	snap := snaps[0]
	if snap.RootSessionID != parentSess.ID || snap.ActiveTurns != 2 {
		close(allowChildFinish)
		t.Fatalf("window = root %s ActiveTurns %d, want root=%s ActiveTurns=2", snap.RootSessionID, snap.ActiveTurns, parentSess.ID)
	}
	close(allowChildFinish)

	ex := paWaitTerminal(t, store, parentSess.ID, 15*time.Second)
	if ex.Status != protocol.ExecutionStatusFailed || ex.Code != "budget_exceeded" {
		t.Fatalf("parent execution = %+v (%s), want failed budget_exceeded from child tokens", ex, ex.Message)
	}
	// Child itself completed its answer cleanly before parent tripped on shared total.
	childTexts := assistantTexts(t, store, childSessionID(t, store, parentSess.ID))
	foundChild := false
	for _, s := range childTexts {
		if s == "child answer" {
			foundChild = true
		}
	}
	if !foundChild {
		t.Errorf("child messages = %v, want child's completed answer preserved", childTexts)
	}
	// Parent's 2nd model call must never run because shared budget tripped after step 1.
	if got := parentModelCalls.Load(); got != 1 {
		t.Errorf("parent model calls = %d, want 1 (parent model never re-invoked after child crossed shared budget)", got)
	}
	// Window map cleaned once all attached turns detached.
	envWaitCond(t, 5*time.Second, "ActiveTreeBudgets self-cleans to 0 after tree finishes", func() bool {
		return len(rt.ActiveTreeBudgets()) == 0
	})
}

func childSessionID(t *testing.T, store *state.Store, parentID string) string {
	t.Helper()
	ids, err := store.DescendantSessionIDs(context.Background(), parentID)
	if err != nil || len(ids) != 1 {
		t.Fatalf("DescendantSessionIDs = %v (%v), want 1 child", ids, err)
	}
	return ids[0]
}

// Invariant: shipped default budgets do not trip normal interactive or normal
// short automation turns (interactive default = unlimited; automation default
// is 15M token / 30m runaway guard).
func TestTreeBudgetShippedDefaultsKeepNormalTurnsSucceeding(t *testing.T) {
	t.Parallel()
	store, session := newCompactionSession(t)
	prov := &scriptProvider{fn: func(ctx context.Context, req provider.Request, scope provider.HTTPHookScope) scriptPlan {
		return scriptPlan{steps: []scriptPlanStep{
			{ev: &provider.TextDelta{Text: "normal answer"}},
			{ev: &provider.Usage{InputTokens: 50, OutputTokens: 20}},
			{ev: &provider.Finish{Reason: "stop"}},
		}}
	}}
	rt := startRuntime(t, store, prov, nil) // all budget options nil -> defaults

	promptSession(t, store, rt, session, "interactive normal")
	ex1 := paWaitTerminal(t, store, session.ID, 10*time.Second)
	if ex1.Status != protocol.ExecutionStatusSucceeded {
		t.Errorf("default interactive turn = %+v, want succeeded", ex1)
	}

	admitAndWake(t, store, rt, session, state.Prompt{
		Text:   "automation normal",
		Source: state.InboxSource{Type: state.InboxSourceAutomation, ID: "auto_def:run-1"},
	})
	ex2 := paWaitNewTerminal(t, store, session.ID, ex1.ID, 10*time.Second)
	if ex2.Status != protocol.ExecutionStatusSucceeded {
		t.Errorf("default automation turn = %+v (%s), want succeeded under generous runaway defaults", ex2, ex2.Message)
	}
	if got := len(rt.ActiveTreeBudgets()); got != 0 {
		t.Errorf("ActiveTreeBudgets after both turns = %d, want 0", got)
	}
}

// Invariant: user Interrupt during a budgeted turn still produces
// execution.interrupted with reason=user, never misreported as budget_exceeded.
func TestTreeBudgetNeverMasksUserInterrupt(t *testing.T) {
	t.Parallel()
	store, session := newCompactionSession(t)
	enteredHold := make(chan struct{})
	prov := &scriptProvider{fn: func(ctx context.Context, req provider.Request, scope provider.HTTPHookScope) scriptPlan {
		return scriptPlan{steps: []scriptPlanStep{
			{ev: &provider.TextDelta{Text: "streaming before user stop"}},
			{preFn: func(ctx context.Context) error {
				close(enteredHold)
				<-ctx.Done()
				return ctx.Err()
			}},
		}}
	}}
	lim := agent.BudgetLimits{MaxWallClock: 30 * time.Second} // far from tripping during test
	rt := startRuntime(t, store, prov, func(o *agent.Options) {
		o.Budgets.Automation = &lim
	})
	admitAndWake(t, store, rt, session, state.Prompt{
		Text:   "stoppable automation",
		Source: state.InboxSource{Type: state.InboxSourceAutomation, ID: "auto_int:run-1"},
	})
	select {
	case <-enteredHold:
	case <-time.After(5 * time.Second):
		t.Fatal("never entered provider hold")
	}
	if !rt.Interrupt(session.ID) {
		t.Fatal("Interrupt returned false for active session")
	}
	ex := paWaitTerminal(t, store, session.ID, 10*time.Second)
	if ex.Status != protocol.ExecutionStatusInterrupted || ex.Reason != protocol.InterruptReasonUser {
		t.Fatalf("interrupted budgeted execution = %+v, want interrupted/user (never budget_exceeded)", ex)
	}
}
