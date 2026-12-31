package agent

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// Internal tests for P2-3 generation-targeted Stop on Runtime. Kept in
// _internal_test.go for access to r.active's pointer/execID under r.mu and
// registerWaiter (not needed by external tests).

func tsActiveExecID(rt *Runtime, sessionID string) string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if e := rt.active[sessionID]; e != nil {
		return e.executionID()
	}
	return ""
}

func tsWaitSessionNotActive(tb testing.TB, rt *Runtime, sessionID string, timeout time.Duration) {
	tb.Helper()
	deadline := time.Now().Add(timeout)
	for rt.Active(sessionID) {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			tb.Fatalf("session %s still active after %s", sessionID, timeout)
		}
		w := rt.registerWaiter(sessionID)
		timer := time.NewTimer(min(remaining, 100*time.Millisecond))
		select {
		case <-w:
			timer.Stop()
		case <-timer.C:
			rt.unregisterWaiter(sessionID, w)
		}
	}
}

// Mismatch and idle targeted Stops must be pure in-memory no-ops: exactly zero
// SQL queries (counter-checked via benchSQLTap), no execution cancel, and no
// idle claim release (whereas legacy bodyless Interrupt on the same idle
// claimed session releases the claim, proving the non-vacuity contrast).
func TestInterruptExpectedMismatchAndIdleNoopArePureMemoryZeroSQL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("running target with wrong expected ID cancels nothing and runs zero SQL", func(t *testing.T) {
		t.Parallel()
		tap := &benchSQLTap{}
		store, _, s := openIntBenchStore(t, t.TempDir(), tap)
		t.Cleanup(func() { _ = store.Close() })

		model := newHolModel()
		holdA := model.hold(s.ID)
		rt := holStartRuntime(t, store, Options{Provider: model.provider()})

		_, _, err := store.AdmitPrompt(ctx, s.ID,
			state.Prompt{Text: "run A", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
		if err != nil {
			t.Fatal(err)
		}
		rt.Wake(ctx, s.ID, s.WorkspaceID)
		holWaitClosed(t, holdA.entered, 5*time.Second, "A stream hold entered")
		if tap.queries.Load() == 0 {
			t.Fatal("tap query counter is zero before test — non-vacuity failed")
		}
		if tsActiveExecID(rt, s.ID) == "" {
			t.Fatal("active execution ID not recorded in memory once stream running")
		}

		q0 := tap.queries.Load()
		applied, treeIDs := rt.InterruptExpected(s.ID, "ex_wrong_expected_generation")
		qDelta := tap.queries.Load() - q0
		if applied || treeIDs != nil {
			t.Fatalf("mismatch InterruptExpected = (applied=%v, ids=%v), want (false, nil)", applied, treeIDs)
		}
		if qDelta != 0 {
			t.Fatalf("mismatch noop executed %d SQL queries, want 0", qDelta)
		}
		select {
		case <-holdA.cancelled:
			t.Fatal("mismatch noop cancelled running execution A")
		default:
		}
		if !rt.Active(s.ID) {
			t.Fatal("mismatch noop made session A inactive")
		}

		// Counterfactual liveness proof: legacy Interrupt cancels A immediately.
		rt.Interrupt(s.ID)
		holWaitClosed(t, holdA.cancelled, 5*time.Second, "legacy interrupt cancels A")
	})

	t.Run("idle claimed session keeps its claim on targeted noop", func(t *testing.T) {
		t.Parallel()
		tap := &benchSQLTap{}
		store, _, s := openIntBenchStore(t, t.TempDir(), tap)
		t.Cleanup(func() { _ = store.Close() })

		// Seed a durable execution claim with no in-memory actor (like a
		// leftover claim on a paused session from a prior process).
		if _, err := store.AppendClaimedBatch(ctx, s.ID,
			eventInput(protocol.EventExecutionStarted, &protocol.ExecutionStartedData{Model: "seed"})); err != nil {
			t.Fatalf("AppendClaimedBatch seed claim: %v", err)
		}
		if _, err := store.ExecutionClaim(ctx, s.ID); err != nil {
			t.Fatalf("seed claim not present: %v", err)
		}
		model := newHolModel()
		rt := holStartRuntime(t, store, Options{Provider: model.provider()})

		q0 := tap.queries.Load()
		applied, treeIDs := rt.InterruptExpected(s.ID, "ex_some_old_id")
		qDelta := tap.queries.Load() - q0
		if applied || treeIDs != nil || qDelta != 0 {
			t.Fatalf("idle targeted noop = (applied=%v, ids=%v, sql=%d), want (false, nil, 0)", applied, treeIDs, qDelta)
		}
		if _, err := store.ExecutionClaim(ctx, s.ID); err != nil {
			t.Fatalf("targeted noop released durable claim on idle session: %v", err)
		}

		// Legacy session-wide Interrupt releases the idle claim (contrast).
		if open := rt.Interrupt(s.ID); open {
			t.Fatal("legacy Interrupt reported seeded session as open in memory")
		}
		if _, err := store.ExecutionClaim(ctx, s.ID); !errors.Is(err, state.ErrNotFound) {
			t.Fatalf("claim after legacy interrupt = %v, want ErrNotFound (legacy release still works)", err)
		}
	})
}

// Target attribution across the post-match descendant SQL walk: while
// DescendantSessionIDs is held on a gate AFTER matched A was cancelled, A
// finishes and successor B starts on the SAME session. Releasing the SQL gate
// must never cancel B or B's execution slot.
func TestTargetedInterruptMatchNeverCancelsSuccessorDuringTreeWalk(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	tap := &benchSQLTap{}
	store, ws, s := openIntBenchStore(t, t.TempDir(), tap)
	t.Cleanup(func() { _ = store.Close() })

	treeGate := make(chan struct{})
	var openOnce sync.Once
	openTree := func() { openOnce.Do(func() { close(treeGate) }) }
	t.Cleanup(openTree)
	treeEntered := make(chan struct{})
	var enterOnce sync.Once
	var treeHits atomic.Int64

	tap.beforeHook = func(hctx context.Context, query string, args []driver.NamedValue, isExec bool) error {
		if isExec || !strings.Contains(query, "WITH RECURSIVE tree(id, depth)") ||
			!holArgsContainString(args, s.ID) {
			return nil
		}
		treeHits.Add(1)
		enterOnce.Do(func() { close(treeEntered) })
		select {
		case <-treeGate:
			return nil
		case <-hctx.Done():
			return hctx.Err()
		}
	}

	model := newHolModel()
	holdA := model.hold(s.ID)
	rt := holStartRuntime(t, store, Options{Provider: model.provider()})
	sub := store.SubscribeSession(s.ID)
	defer sub.Close()

	_, _, err := store.AdmitPrompt(ctx, s.ID,
		state.Prompt{Text: "run A", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatal(err)
	}
	rt.Wake(ctx, s.ID, ws.ID)
	holWaitClosed(t, holdA.entered, 5*time.Second, "A model stream hold entered")
	execAID := tsActiveExecID(rt, s.ID)
	if execAID == "" {
		t.Fatal("execution A ID empty while stream running")
	}

	type stopRes struct {
		applied bool
	}
	resCh := make(chan stopRes, 1)
	go func() {
		applied, _ := rt.InterruptExpected(s.ID, execAID)
		resCh <- stopRes{applied: applied}
	}()

	holWaitClosed(t, treeEntered, 5*time.Second, "descendant tree SQL to block on gate")
	if treeHits.Load() != 1 {
		t.Fatalf("descendant tree SQL calls = %d, want exactly 1 (single tree walk)", treeHits.Load())
	}
	// Tree gate is still closed: bounded wait proves target cancel reaches the
	// provider stream during descendant SQL, without racing the provider
	// goroutine's scheduling lag right after ctx cancellation.
	holWaitClosed(t, holdA.cancelled, 5*time.Second, "target cancel delivery while descendant tree SQL still gated")

	// A finishes interrupted and leaves r.active while descendant SQL still held.
	waitCtx, cancelWait := context.WithTimeout(ctx, 10*time.Second)
	defer cancelWait()
	if _, err := holAwaitEventType(waitCtx, sub, protocol.EventExecutionInterrupted); err != nil {
		t.Fatalf("A interrupted event: %v", err)
	}
	tsWaitSessionNotActive(t, rt, s.ID, 5*time.Second)

	// Successor B starts on the SAME session and enters its model stream.
	holdB := model.hold(s.ID)
	_, _, err = store.AdmitPrompt(ctx, s.ID,
		state.Prompt{Text: "run B after A stopped", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ResumeInbox(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	rt.Wake(ctx, s.ID, ws.ID)
	holWaitClosed(t, holdB.entered, 5*time.Second, "successor B model stream hold entered")
	execBID := tsActiveExecID(rt, s.ID)
	if execBID == "" || execBID == execAID {
		t.Fatalf("successor B exec ID = %q, want distinct non-empty from A %q", execBID, execAID)
	}

	openTree()
	select {
	case r := <-resCh:
		if !r.applied {
			t.Fatal("InterruptExpected reported applied=false for a matched execution A")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("InterruptExpected did not return after tree SQL gate release")
	}

	select {
	case <-holdB.cancelled:
		t.Fatal("successor B was cancelled by targeted Stop of already-finished A (tree window attribution bug)")
	case <-time.After(150 * time.Millisecond):
	}
	if got := tsActiveExecID(rt, s.ID); got != execBID {
		t.Fatalf("active execution after stop completion = %q, want still successor B %q", got, execBID)
	}

	// Counterfactual: explicit legacy Interrupt does stop B (B was live).
	rt.Interrupt(s.ID)
	holWaitClosed(t, holdB.cancelled, 5*time.Second, "legacy interrupt stops live successor B")
}

// Report P2-3 quantitative acceptance (mismatch 1000/1000): 1000 targeted Stops
// carrying a real completed execution A's ID arrive while successor B is
// running. Every one must be a no-op (0/1000 stop B), and across all 1000 calls
// the store query counter must stay unchanged (pure memory mismatch path).
func TestInterruptExpectedMismatchThousandNoopsNeverStopB(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	tap := &benchSQLTap{}
	store, ws, s := openIntBenchStore(t, t.TempDir(), tap)
	t.Cleanup(func() { _ = store.Close() })

	model := newHolModel()
	rt := holStartRuntime(t, store, Options{Provider: model.provider()})
	sub := store.SubscribeSession(s.ID)
	defer sub.Close()

	// Real execution A runs to success (fast default model).
	_, _, err := store.AdmitPrompt(ctx, s.ID,
		state.Prompt{Text: "run A first", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatal(err)
	}
	rt.Wake(ctx, s.ID, ws.ID)
	if _, err := holAwaitEventType(mustTimeoutCtx(t, 10*time.Second), sub, protocol.EventExecutionSucceeded); err != nil {
		t.Fatalf("execution A succeeded: %v", err)
	}
	rowA, err := store.LatestExecution(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	execAID := rowA.ID
	if rowA.Status != protocol.ExecutionStatusSucceeded {
		t.Fatalf("A status = %s, want succeeded", rowA.Status)
	}

	// Successor B starts and holds in its model stream.
	holdB := model.hold(s.ID)
	_, _, err = store.AdmitPrompt(ctx, s.ID,
		state.Prompt{Text: "run successor B", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatal(err)
	}
	rt.Wake(ctx, s.ID, ws.ID)
	holWaitClosed(t, holdB.entered, 5*time.Second, "successor B model stream entered")
	execBID := tsActiveExecID(rt, s.ID)
	if execBID == "" || execBID == execAID {
		t.Fatalf("successor B ID %q invalid vs A %q", execBID, execAID)
	}

	const n = 1000
	q0 := tap.queries.Load()
	notStopped := 0
	for i := 0; i < n; i++ {
		applied, _ := rt.InterruptExpected(s.ID, execAID)
		if !applied {
			notStopped++
		} else {
			t.Fatalf("mismatch iteration %d reported applied=true on stale A ID while B running", i)
		}
	}
	qDelta := tap.queries.Load() - q0
	if notStopped != n {
		t.Fatalf("mismatch did not stop B in %d/%d iterations, want %d/%d", notStopped, n, n, n)
	}
	if qDelta != 0 {
		t.Fatalf("1000 mismatch noops executed %d SQL queries, want 0", qDelta)
	}
	select {
	case <-holdB.cancelled:
		t.Fatal("B received cancel during 1000 stale targeted Stops")
	default:
	}
	curRow, err := store.LatestExecution(ctx, s.ID)
	if err != nil || curRow.ID != execBID || curRow.Status != protocol.ExecutionStatusRunning {
		t.Fatalf("latest durable execution after 1000 stale Stops = %+v (err=%v), want B %s running", curRow, err, execBID)
	}

	// Non-vacuous counterfactual: legacy session-wide Interrupt stops B.
	rt.Interrupt(s.ID)
	holWaitClosed(t, holdB.cancelled, 5*time.Second, "legacy interrupt cancels B after mismatch flood")
}

// Report P2-3 match acceptance: 1000 targeted Stops each carrying the currently
// running execution A's exact ID stop that execution 1000/1000 times while one
// long-lived unrelated running session U is never cancelled (0/1000).
func TestInterruptExpectedMatchThousandStopsOnlyTargetA(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	store, ws, _ := openIntBenchStore(t, t.TempDir(), nil)
	t.Cleanup(func() { _ = store.Close() })

	u, err := store.CreateSession(ctx, ws.ID, "unrelated-live-U")
	if err != nil {
		t.Fatal(err)
	}

	model := newHolModel()
	holdU := model.hold(u.ID)
	// U parks in a silent hold stream for the entire loop: give its per-read
	// inactivity budget (default 5m) room beyond the 10m loop budget so a slow
	// Windows -race runner never trips U's own read timeout.
	rt := holStartRuntime(t, store, Options{Provider: model.provider(), InactivityTimeout: time.Hour})

	if _, _, err := store.AdmitPrompt(ctx, u.ID,
		state.Prompt{Text: "hold U live throughout", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
		t.Fatal(err)
	}
	rt.Wake(ctx, u.ID, ws.ID)
	holWaitClosed(t, holdU.entered, 10*time.Second, "unrelated U model stream hold entered")

	const n = 1000
	matchedAndCancelled := 0
	// Each of the 1000 trials creates a session and runs a full durable
	// execution claim/interrupt lifecycle (~6 SQLite commits). Under -race on
	// loaded CI runners (especially Windows Defender disk scanning) one
	// iteration can take >100ms, so allow a 10m wall budget with generous
	// per-step waits while keeping every single one of the 1000 match trials.
	deadline := time.Now().Add(10 * time.Minute)
	for i := 0; i < n; i++ {
		if time.Now().After(deadline) {
			t.Fatalf("stress match loop exceeded 10m budget at iteration %d (%d/1000 completed)", i, i)
		}
		// Fresh session per iteration: an interrupted item legitimately returns
		// to pending in its own session, so fresh sessions isolate the 1000
		// match trials from queue accumulation and durable inbox pauses.
		si, err := store.CreateSession(ctx, ws.ID, fmt.Sprintf("match-target-%d", i))
		if err != nil {
			t.Fatalf("CreateSession iter %d: %v", i, err)
		}
		holdA := model.hold(si.ID)
		if _, _, err := store.AdmitPrompt(ctx, si.ID,
			state.Prompt{Text: "target turn", Delivery: protocol.InboxDeliveryQueue},
			state.DefaultInboxLimit); err != nil {
			t.Fatalf("AdmitPrompt iter %d: %v", i, err)
		}
		rt.Wake(ctx, si.ID, ws.ID)
		holWaitClosed(t, holdA.entered, 30*time.Second, "target stream hold entered")

		execID := tsActiveExecID(rt, si.ID)
		if execID == "" {
			t.Fatalf("iter %d: active execution ID empty while provider stream in hold", i)
		}
		applied, _ := rt.InterruptExpected(si.ID, execID)
		if applied {
			select {
			case <-holdA.cancelled:
				matchedAndCancelled++
			case <-time.After(30 * time.Second):
				t.Fatalf("iter %d matched A but cancel never reached stream", i)
			}
		} else {
			t.Fatalf("iter %d matching targeted Stop returned applied=false", i)
		}
		select {
		case <-holdU.cancelled:
			t.Fatalf("unrelated session U cancelled at iteration %d (match stopped non-target!)", i)
		default:
		}
		tsWaitSessionNotActive(t, rt, si.ID, 30*time.Second)
	}
	if matchedAndCancelled != n {
		t.Fatalf("matched target stopped in %d/%d iterations, want %d/%d", matchedAndCancelled, n, n, n)
	}
	if !rt.Active(u.ID) {
		t.Fatal("unrelated U not active after 1000 targeted match Stops")
	}

	// Non-vacuous counterfactual on U: explicit legacy Interrupt stops U.
	rt.Interrupt(u.ID)
	holWaitClosed(t, holdU.cancelled, 5*time.Second, "legacy interrupt cancels live U")
}

func mustTimeoutCtx(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

// Descendant cutoff guard: a child session that has NO actor running at stop
// cutoff, then gets a new actor started AFTER cutoff while the descendant SQL
// walk is still held on a gate, must NOT have that post-cutoff execution
// cancelled by InterruptExpected (and must not be included in its treeIDs).
func TestTargetedInterruptMatchSkipsDescendantActorStartedAfterCutoff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	tap := &benchSQLTap{}
	store, ws, s := openIntBenchStore(t, t.TempDir(), tap)
	t.Cleanup(func() { _ = store.Close() })
	child, err := store.CreateChildSession(ctx, s.ID, "descendant child", "")
	if err != nil {
		t.Fatal(err)
	}

	treeGate := make(chan struct{})
	var openOnce sync.Once
	openTree := func() { openOnce.Do(func() { close(treeGate) }) }
	t.Cleanup(openTree)
	treeEntered := make(chan struct{})
	var enterOnce sync.Once

	tap.beforeHook = func(hctx context.Context, query string, args []driver.NamedValue, isExec bool) error {
		if isExec || !strings.Contains(query, "WITH RECURSIVE tree(id, depth)") ||
			!holArgsContainString(args, s.ID) {
			return nil
		}
		enterOnce.Do(func() { close(treeEntered) })
		select {
		case <-treeGate:
			return nil
		case <-hctx.Done():
			return hctx.Err()
		}
	}

	model := newHolModel()
	holdRoot := model.hold(s.ID)
	rt := holStartRuntime(t, store, Options{Provider: model.provider()})

	if _, _, err := store.AdmitPrompt(ctx, s.ID,
		state.Prompt{Text: "root A", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
		t.Fatal(err)
	}
	rt.Wake(ctx, s.ID, ws.ID)
	holWaitClosed(t, holdRoot.entered, 5*time.Second, "root A hold entered")
	execAID := tsActiveExecID(rt, s.ID)
	if execAID == "" {
		t.Fatal("root A exec ID empty")
	}
	if rt.Active(child.ID) {
		t.Fatal("child unexpectedly active before stop")
	}

	type resT struct {
		applied bool
		treeIDs []string
	}
	resCh := make(chan resT, 1)
	go func() {
		applied, ids := rt.InterruptExpected(s.ID, execAID)
		resCh <- resT{applied: applied, treeIDs: ids}
	}()
	holWaitClosed(t, treeEntered, 5*time.Second, "descendant SQL entered gate")

	// After cutoff: start a brand-new execution on child session directly.
	holdChild := model.hold(child.ID)
	if _, _, err := store.AdmitPrompt(ctx, child.ID,
		state.Prompt{Text: "post-cutoff child work", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit); err != nil {
		t.Fatal(err)
	}
	rt.Wake(ctx, child.ID, ws.ID)
	holWaitClosed(t, holdChild.entered, 5*time.Second, "post-cutoff child execution stream entered")
	childExecID := tsActiveExecID(rt, child.ID)
	if childExecID == "" {
		t.Fatal("child post-cutoff execution ID empty")
	}

	openTree()
	var res resT
	select {
	case res = <-resCh:
	case <-time.After(5 * time.Second):
		t.Fatal("InterruptExpected did not return after tree gate release")
	}
	if !res.applied {
		t.Fatal("targeted root match reported applied=false")
	}
	for _, id := range res.treeIDs {
		if id == child.ID {
			t.Fatalf("treeIDs %v includes child %s whose new actor started after cutoff", res.treeIDs, child.ID)
		}
	}
	select {
	case <-holdChild.cancelled:
		t.Fatal("post-cutoff child execution was cancelled despite startedAt > cutoff guard")
	case <-time.After(150 * time.Millisecond):
	}
	if tsActiveExecID(rt, child.ID) != childExecID {
		t.Fatal("child active execution ID changed unexpectedly after targeted root stop")
	}

	// Counterfactual: explicit Interrupt on child does stop this live actor.
	rt.Interrupt(child.ID)
	holWaitClosed(t, holdChild.cancelled, 5*time.Second, "explicit child interrupt cancels child")
}
