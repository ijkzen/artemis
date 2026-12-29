package agent

import (
	"context"
	"database/sql/driver"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// Post-P2-1 tests for unexported scheduler state (scheduleItemRunnable,
// loopDone) and InterruptTree return values. Kept in a separate internal test
// file so pre/post formal benchmark binaries can be compiled from the exact
// same shared test file set.

// TestScheduleItemRunnablePrecedenceAndLockTable pins the exact legacy
// hasRunnable / canRecover precedence on snapshot values and in-memory locks,
// including the intentional asymmetry that recovery bypasses control rows only
// through !InboxPaused while normal runnable lets control rows bypass pause.
func TestScheduleItemRunnablePrecedenceAndLockTable(t *testing.T) {
	t.Parallel()

	const sid = "ses_rule_table"
	locks := &holLockTable{}
	locks.lock(sid, "it_a", "editor")
	locks.lock(sid, "it_b", "editor")

	cases := []struct {
		name     string
		elig     state.ScheduleEligibility
		recovery bool
		locks    InboxLocks
		want     bool
	}{
		{
			name:     "recovery unpaused empty inbox starts continuation",
			elig:     state.ScheduleEligibility{},
			recovery: true,
			locks:    locks,
			want:     true,
		},
		{
			name:     "recovery paused inbox does not start",
			elig:     state.ScheduleEligibility{InboxPaused: true, PendingItemIDs: []string{"it_c"}},
			recovery: true,
			locks:    locks,
			want:     false,
		},
		{
			name:     "recovery pause check is not bypassed by move control",
			elig:     state.ScheduleEligibility{MoveControl: true, InboxPaused: true},
			recovery: true,
			locks:    locks,
			want:     false,
		},
		{
			name: "move control bypasses pause and held item locks",
			elig: state.ScheduleEligibility{
				MoveControl: true, InboxPaused: true, PendingItemIDs: []string{"it_a"},
			},
			locks: locks,
			want:  true,
		},
		{
			name: "compaction control bypasses pause and held item locks",
			elig: state.ScheduleEligibility{
				CompactionControl: true, InboxPaused: true, PendingItemIDs: []string{"it_a"},
			},
			locks: locks,
			want:  true,
		},
		{
			name:  "inbox pause blocks otherwise runnable items",
			elig:  state.ScheduleEligibility{InboxPaused: true, PendingItemIDs: []string{"it_c"}},
			locks: locks,
			want:  false,
		},
		{
			name:  "at least one unlocked item starts when first is locked",
			elig:  state.ScheduleEligibility{PendingItemIDs: []string{"it_a", "it_c"}},
			locks: locks,
			want:  true,
		},
		{
			name:  "all pending items edit-locked does not start",
			elig:  state.ScheduleEligibility{PendingItemIDs: []string{"it_a", "it_b"}},
			locks: locks,
			want:  false,
		},
		{
			name:  "nil lock provider holds nothing",
			elig:  state.ScheduleEligibility{PendingItemIDs: []string{"it_a"}},
			locks: nil,
			want:  true,
		},
		{
			name:  "no items no controls unpaused is not runnable",
			elig:  state.ScheduleEligibility{},
			locks: locks,
			want:  false,
		},
		{
			name:  "empty pending slice with non-nil locks is not runnable",
			elig:  state.ScheduleEligibility{PendingItemIDs: []string{}},
			locks: locks,
			want:  false,
		},
	}

	wantTrue, wantFalse := 0, 0
	for _, tc := range cases {
		if tc.want {
			wantTrue++
		} else {
			wantFalse++
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := scheduleItemRunnable(tc.elig, tc.recovery, tc.locks, sid)
			if got != tc.want {
				t.Fatalf("scheduleItemRunnable = %v, want %v (elig=%+v recovery=%v)", got, tc.want, tc.elig, tc.recovery)
			}
		})
	}
	if wantTrue == 0 || wantFalse == 0 {
		t.Fatalf("truth table must include both true and false outcomes, got true=%d false=%d", wantTrue, wantFalse)
	}
}

// TestSchedulerCoalescesWakesWhileWorkersSaturated proves that when all
// maxConcurrentScheduleChecks workers are occupied, repeated wakes for one idle
// session coalesce into a single queued check and exactly one eligibility SQL
// query for that session.
func TestSchedulerCoalescesWakesWhileWorkersSaturated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	tap := &benchSQLTap{}
	store, ws, _ := openIntBenchStore(t, t.TempDir(), tap)
	t.Cleanup(func() { _ = store.Close() })

	blockers := make([]*state.Session, maxConcurrentScheduleChecks)
	blockerSet := make(map[string]bool, len(blockers))
	for i := range blockers {
		s, err := store.CreateSession(ctx, ws.ID, "blocker")
		if err != nil {
			t.Fatal(err)
		}
		blockers[i] = s
		blockerSet[s.ID] = true
	}
	target, err := store.CreateSession(ctx, ws.ID, "coalesce-target")
	if err != nil {
		t.Fatal(err)
	}

	blockerGate := make(chan struct{})
	var openOnce sync.Once
	openBlockers := func() { openOnce.Do(func() { close(blockerGate) }) }
	t.Cleanup(openBlockers)

	enteredBlockers := make(chan string, maxConcurrentScheduleChecks*2)
	var targetProbes atomic.Int64

	tap.beforeHook = func(hctx context.Context, query string, args []driver.NamedValue, isExec bool) error {
		if isExec || !strings.HasPrefix(strings.TrimSpace(query), state.ScheduleProbeSQLComment) || len(args) == 0 {
			return nil
		}
		sid, _ := args[0].Value.(string)
		if blockerSet[sid] {
			select {
			case enteredBlockers <- sid:
			case <-hctx.Done():
				return hctx.Err()
			}
			select {
			case <-blockerGate:
				return nil
			case <-hctx.Done():
				return hctx.Err()
			}
		}
		if sid == target.ID {
			targetProbes.Add(1)
		}
		return nil
	}

	model := newHolModel()
	// Hold target's turn-1 model stream so its execution cannot exit and send
	// doneCmd (whose legitimate post-turn eligibility check would add a second
	// probe) until after probe coalescing is asserted.
	xHold := model.hold(target.ID)
	rt := holStartRuntime(t, store, Options{Provider: model.provider()})
	subX := store.SubscribeSession(target.ID)
	defer subX.Close()
	// Subscribe blockers BEFORE waking so their completed events are buffered
	// in each subscription rather than missed by a late subscription.
	subBs := make([]*state.Subscription, len(blockers))
	for i, b := range blockers {
		subBs[i] = store.SubscribeSession(b.ID)
	}
	defer func() {
		for _, sub := range subBs {
			sub.Close()
		}
	}()

	for _, s := range append(append([]*state.Session{}, blockers...), target) {
		if _, _, err := store.AdmitPrompt(ctx, s.ID,
			state.Prompt{Text: "work", Delivery: protocol.InboxDeliveryQueue},
			state.DefaultInboxLimit); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range blockers {
		rt.Wake(ctx, s.ID, ws.ID)
	}

	// Non-vacuity precondition: all worker slots are occupied by blocked probes.
	seenBlockers := map[string]int{}
	deadline := time.Now().Add(5 * time.Second)
	for len(seenBlockers) < len(blockers) {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Fatalf("only %d/%d blocker probes entered within deadline", len(seenBlockers), len(blockers))
		}
		timer := time.NewTimer(remaining)
		select {
		case sid := <-enteredBlockers:
			seenBlockers[sid]++
			timer.Stop()
		case <-timer.C:
			t.Fatalf("timed out waiting for blocker probes; saw %v", seenBlockers)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if got := targetProbes.Load(); got != 0 {
		t.Fatalf("target probe ran before worker saturation precondition held: %d", got)
	}

	// 31 total wakes arrive while every worker is busy and target is still idle.
	for i := 0; i < 31; i++ {
		rt.Wake(ctx, target.ID, ws.ID)
	}
	time.Sleep(50 * time.Millisecond)
	if got := targetProbes.Load(); got != 0 {
		t.Fatalf("target probe started while all workers saturated: %d", got)
	}

	openBlockers()

	// Target enters its held model stream and stays running (so no doneCmd from
	// a finished turn can fire while we count probes).
	holWaitClosed(t, xHold.entered, 15*time.Second, "target model stream to enter hold after blockers release")
	waitCtx, cancelWait := context.WithTimeout(ctx, 15*time.Second)
	defer cancelWait()
	for i, b := range blockers {
		if _, err := holAwaitEventType(waitCtx, subBs[i], protocol.EventExecutionSucceeded); err != nil {
			t.Fatalf("blocker[%d] succeeded: %v", i, err)
		}
		if got := model.callCount(b.ID); got != 1 {
			t.Fatalf("blocker[%d] model calls = %d, want 1", i, got)
		}
	}
	// Non-vacuity: target turn 1 is still in-flight inside hold, so its turn's
	// doneCmd provably has not been sent yet.
	if !rt.Active(target.ID) {
		t.Fatal("target session is not active during probe-count assertion window")
	}
	if got := targetProbes.Load(); got != 1 {
		t.Fatalf("target eligibility SQL probe count = %d, want exactly 1 after coalesced wakes", got)
	}
	if got := model.callCount(target.ID); got != 1 {
		t.Fatalf("target model calls = %d, want exactly 1", got)
	}

	rt.Interrupt(target.ID)
	if _, err := holAwaitEventType(waitCtx, subX, protocol.EventExecutionInterrupted); err != nil {
		t.Fatalf("target interrupted at cleanup: %v", err)
	}
}

// TestShutdownWaitsForInFlightProbeExitBeforeReturning proves Shutdown does not
// return while an eligibility probe goroutine is still unwinding store I/O, and
// that loopDone is closed no later than Shutdown's return. The hook deliberately
// keeps running past ctx cancellation until testRelease is closed, which makes
// removing `<-r.loopDone` (or schedCheckWG.Wait) deterministically fail here.
func TestShutdownWaitsForInFlightProbeExitBeforeReturning(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	tap := &benchSQLTap{}
	store, ws, s := openIntBenchStore(t, t.TempDir(), tap)
	t.Cleanup(func() { _ = store.Close() })

	probeEntered := make(chan struct{})
	sawCancel := make(chan struct{})
	probeReturned := make(chan struct{})
	testRelease := make(chan struct{})
	var openOnce, enterOnce, cancelOnce, retOnce sync.Once
	openRelease := func() { openOnce.Do(func() { close(testRelease) }) }
	t.Cleanup(openRelease)

	tap.beforeHook = func(hctx context.Context, query string, args []driver.NamedValue, isExec bool) error {
		if isExec || !strings.HasPrefix(strings.TrimSpace(query), state.ScheduleProbeSQLComment) ||
			!holArgsContainString(args, s.ID) {
			return nil
		}
		enterOnce.Do(func() { close(probeEntered) })
		<-hctx.Done() // cancelled when Shutdown cancels r.ctx
		cancelOnce.Do(func() { close(sawCancel) })
		select {
		case <-testRelease:
		case <-time.After(10 * time.Second):
		}
		retOnce.Do(func() { close(probeReturned) })
		return hctx.Err()
	}

	model := newHolModel()
	rt := holStartRuntime(t, store, Options{Provider: model.provider()})

	if _, _, err := store.AdmitPrompt(ctx, s.ID,
		state.Prompt{Text: "slow probe", Delivery: protocol.InboxDeliveryQueue},
		state.DefaultInboxLimit); err != nil {
		t.Fatal(err)
	}
	rt.Wake(ctx, s.ID, ws.ID)
	holWaitClosed(t, probeEntered, 5*time.Second, "probe hook to enter")

	shDone := make(chan error, 1)
	go func() {
		shCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		shDone <- rt.Shutdown(shCtx)
	}()

	holWaitClosed(t, sawCancel, 5*time.Second, "probe ctx cancellation observed")
	// Probe goroutine is now still inside its hook (testRelease closed nowhere
	// yet). Shutdown must not report completion in this window.
	select {
	case err := <-shDone:
		t.Fatalf("Shutdown returned before in-flight probe goroutine exited: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	select {
	case <-probeReturned:
		t.Fatal("probe hook exited before testRelease was closed (non-vacuity failed)")
	default:
	}
	select {
	case <-rt.loopDone:
		t.Fatal("loopDone closed while probe goroutine still blocked in hook")
	default:
	}

	openRelease()
	select {
	case err := <-shDone:
		if err != nil {
			t.Fatalf("Shutdown returned error after probe release: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Shutdown did not return within 3s after probe release")
	}
	// Happens-before proof: by the time Shutdown returned, both loopDone and the
	// probe's hook return marker are already closed.
	select {
	case <-rt.loopDone:
	default:
		t.Fatal("rt.loopDone not closed when Shutdown returned")
	}
	select {
	case <-probeReturned:
	default:
		t.Fatal("probe hook return marker not closed when Shutdown returned")
	}
}

// TestInterruptTreeReturnsDescendantsAndCancelsOnlyTree verifies InterruptTree's
// return values, descendant cancellation and non-cancellation of unrelated
// running sessions, plus repeat idle invocation.
func TestInterruptTreeReturnsDescendantsAndCancelsOnlyTree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	store, ws, parent := openIntBenchStore(t, t.TempDir(), nil)
	t.Cleanup(func() { _ = store.Close() })

	c1, err := store.CreateChildSession(ctx, parent.ID, "running child", "")
	if err != nil {
		t.Fatal(err)
	}
	c2, err := store.CreateChildSession(ctx, parent.ID, "idle child", "")
	if err != nil {
		t.Fatal(err)
	}
	unrel, err := store.CreateSession(ctx, ws.ID, "unrelated running")
	if err != nil {
		t.Fatal(err)
	}

	model := newHolModel()
	pHold := model.hold(parent.ID)
	cHold := model.hold(c1.ID)
	uHold := model.hold(unrel.ID)
	rt := holStartRuntime(t, store, Options{Provider: model.provider()})

	subP := store.SubscribeSession(parent.ID)
	defer subP.Close()
	subC := store.SubscribeSession(c1.ID)
	defer subC.Close()

	for _, s := range []*state.Session{parent, c1, unrel} {
		if _, _, err := store.AdmitPrompt(ctx, s.ID,
			state.Prompt{Text: "run", Delivery: protocol.InboxDeliveryQueue},
			state.DefaultInboxLimit); err != nil {
			t.Fatal(err)
		}
		rt.Wake(ctx, s.ID, ws.ID)
	}
	holWaitClosed(t, pHold.entered, 10*time.Second, "parent hold entered")
	holWaitClosed(t, cHold.entered, 10*time.Second, "child hold entered")
	holWaitClosed(t, uHold.entered, 10*time.Second, "unrelated hold entered")

	descs, open := rt.InterruptTree(parent.ID)
	if !open {
		t.Fatal("InterruptTree reported running parent as not open")
	}
	gotSet := map[string]int{}
	for _, id := range descs {
		gotSet[id]++
	}
	if len(descs) != 2 || gotSet[c1.ID] != 1 || gotSet[c2.ID] != 1 {
		t.Fatalf("InterruptTree descendants = %v, want exactly [%s %s]", descs, c1.ID, c2.ID)
	}

	waitCtx, cancelWait := context.WithTimeout(ctx, 10*time.Second)
	defer cancelWait()
	if _, err := holAwaitEventType(waitCtx, subP, protocol.EventExecutionInterrupted); err != nil {
		t.Fatalf("parent interrupted: %v", err)
	}
	if _, err := holAwaitEventType(waitCtx, subC, protocol.EventExecutionInterrupted); err != nil {
		t.Fatalf("child interrupted: %v", err)
	}
	if model.callCount(c2.ID) != 0 || rt.Active(c2.ID) {
		t.Fatalf("idle child started an execution: calls=%d active=%v", model.callCount(c2.ID), rt.Active(c2.ID))
	}

	// Unrelated running session must not be cancelled by parent interrupt.
	if !rt.Active(unrel.ID) {
		t.Fatal("unrelated session was marked inactive by tree interrupt")
	}
	select {
	case <-uHold.cancelled:
		t.Fatal("unrelated running execution received cancel from tree interrupt")
	case <-time.After(100 * time.Millisecond):
	}

	// Second call on now-stopped tree reports open=false and same descendants.
	descs2, open2 := rt.InterruptTree(parent.ID)
	if open2 {
		t.Fatal("second InterruptTree reported stopped parent open=true")
	}
	if len(descs2) != 2 {
		t.Fatalf("second InterruptTree descendants len = %d, want 2", len(descs2))
	}

	// Clean unrelated session deterministically.
	model.releaseHold(unrel.ID)
	rt.Interrupt(unrel.ID)
}

// TestSchedulerSingleSessionAtMostOneProbeDuringStorm proves the strict
// one-in-flight-probe-per-session rule: while session V's first probe SQL is
// held on a closed gate, hammering V with hundreds of concurrent wakes must
// never spawn a second overlapping probe for V, must leave the other 3 workers
// available so unrelated sessions still complete before V's gate opens, and
// must coalesce the entire post-stall intent delta into exactly one follow-up
// check once V's first probe returns.
func TestSchedulerSingleSessionAtMostOneProbeDuringStorm(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	tap := &benchSQLTap{}
	store, ws, _ := openIntBenchStore(t, t.TempDir(), tap)
	t.Cleanup(func() { _ = store.Close() })

	victim, err := store.CreateSession(ctx, ws.ID, "storm-victim")
	if err != nil {
		t.Fatal(err)
	}
	const otherCount = 4
	others := make([]*state.Session, otherCount)
	otherSubs := make([]*state.Subscription, otherCount)
	for i := range others {
		others[i], err = store.CreateSession(ctx, ws.ID, "storm-other")
		if err != nil {
			t.Fatal(err)
		}
		otherSubs[i] = store.SubscribeSession(others[i].ID)
	}
	defer func() {
		for _, sub := range otherSubs {
			sub.Close()
		}
	}()
	victimSub := store.SubscribeSession(victim.ID)
	defer victimSub.Close()

	victimGate := make(chan struct{})
	var openOnce sync.Once
	openVictim := func() { openOnce.Do(func() { close(victimGate) }) }
	t.Cleanup(openVictim)

	var vProbeCalls atomic.Int64
	var vActive atomic.Int64
	var vMaxActive atomic.Int64
	vProbe1Entered := make(chan struct{})
	var enterOnce sync.Once

	tap.beforeHook = func(hctx context.Context, query string, args []driver.NamedValue, isExec bool) error {
		if isExec || !strings.HasPrefix(strings.TrimSpace(query), state.ScheduleProbeSQLComment) ||
			!holArgsContainString(args, victim.ID) {
			return nil
		}
		n := vProbeCalls.Add(1)
		cur := vActive.Add(1)
		defer vActive.Add(-1)
		// Track observed max simultaneous probe invocations for victim.
		for {
			prev := vMaxActive.Load()
			if cur <= prev || vMaxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
		if n == 1 {
			enterOnce.Do(func() { close(vProbe1Entered) })
			select {
			case <-victimGate:
			case <-hctx.Done():
			}
		}
		return nil
	}

	model := newHolModel()
	rt := holStartRuntime(t, store, Options{Provider: model.provider()})

	for _, s := range append([]*state.Session{victim}, others...) {
		if _, _, err := store.AdmitPrompt(ctx, s.ID,
			state.Prompt{Text: "storm work", Delivery: protocol.InboxDeliveryQueue},
			state.DefaultInboxLimit); err != nil {
			t.Fatal(err)
		}
	}

	rt.Wake(ctx, victim.ID, ws.ID)
	holWaitClosed(t, vProbe1Entered, 5*time.Second, "victim's first probe to block on gate")

	// Hammer victim with 200 concurrent wakes while its probe 1 is held.
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				rt.Wake(ctx, victim.ID, ws.ID)
			}
		}()
	}
	wg.Wait()

	// Wake 4 unrelated sessions while victim probe 1 is still gated.
	for _, o := range others {
		rt.Wake(ctx, o.ID, ws.ID)
	}

	waitCtx, cancelWait := context.WithTimeout(ctx, 4*time.Second)
	othersDone := make(chan error, 1)
	go func() {
		for _, sub := range otherSubs {
			if _, err := holAwaitEventType(waitCtx, sub, protocol.EventExecutionSucceeded); err != nil {
				othersDone <- err
				return
			}
		}
		othersDone <- nil
	}()
	select {
	case err := <-othersDone:
		if err != nil {
			openVictim()
			t.Fatalf("unrelated sessions failed while victim storm probe still gated: %v", err)
		}
	case <-time.After(4 * time.Second):
		openVictim()
		t.Fatal("unrelated sessions blocked during victim wake storm on a slow probe")
	}
	cancelWait()

	// Give loop ample chance to (wrongly) dispatch a second victim probe if
	// serialization is broken; victim probe 1 is still held on gate.
	time.Sleep(100 * time.Millisecond)
	if got := vMaxActive.Load(); got != 1 {
		openVictim()
		t.Fatalf("concurrent probes for one slow victim reached %d, want strictly 1", got)
	}
	if got := vProbeCalls.Load(); got != 1 {
		openVictim()
		t.Fatalf("victim probes started while probe 1 still blocked = %d, want exactly 1", got)
	}
	if rt.Active(victim.ID) {
		openVictim()
		t.Fatal("victim started an actor before its probe 1 gate was released")
	}

	// Release gate: all 200 coalesced newer intents must trigger exactly one
	// fresh follow-up check. Hold victim's model stream so its turn-1 doneCmd
	// cannot fire yet while we count probes.
	xHold := model.hold(victim.ID)
	openVictim()

	holWaitClosed(t, xHold.entered, 10*time.Second, "victim model stream hold entered after storm")
	if probes := vProbeCalls.Load(); probes != 2 {
		t.Fatalf("victim probes while turn 1 still held = %d, want exactly 2 (1 initial + 1 coalesced follow-up for 200 newer wakes)", probes)
	}
	if got := vMaxActive.Load(); got != 1 {
		t.Fatalf("lifetime max concurrent victim probes = %d, want 1", got)
	}
	if got := model.callCount(victim.ID); got != 1 {
		t.Fatalf("victim model calls while turn 1 held = %d, want 1", got)
	}
	if !rt.Active(victim.ID) {
		t.Fatal("victim not active while held turn 1 stream is running")
	}

	model.releaseHold(victim.ID)
	rt.Interrupt(victim.ID)
	endCtx, endCancel := context.WithTimeout(ctx, 10*time.Second)
	defer endCancel()
	if _, err := holAwaitEventType(endCtx, victimSub, protocol.EventExecutionInterrupted); err != nil {
		t.Fatalf("victim interrupted at storm test cleanup: %v", err)
	}
}

// TestSchedulerResumeIntentSurvivesMidProbeWake reproduces the lost recovery
// intent race: resumeCmd is dispatched into probe 1 (SQL in flight, actor not
// started yet), then an ordinary non-recovery wake arrives while probe 1 is
// still blocked on a gate (bumping gen so probe 1's result is stale). The
// session's recovery intent must survive that stale-result requeue and start
// ONE recovery actor that injects the restart prompt — never degrade into a
// plain non-recovery check that finds an empty inbox and never starts.
func TestSchedulerResumeIntentSurvivesMidProbeWake(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	tap := &benchSQLTap{}
	store, ws, s := openIntBenchStore(t, t.TempDir(), tap)
	t.Cleanup(func() { _ = store.Close() })

	gate1 := make(chan struct{})
	var openOnce sync.Once
	openGate := func() { openOnce.Do(func() { close(gate1) }) }
	t.Cleanup(openGate)

	probe1Entered := make(chan struct{})
	var p1Once sync.Once
	var probeCalls atomic.Int64
	tap.beforeHook = func(hctx context.Context, query string, args []driver.NamedValue, isExec bool) error {
		if isExec || !strings.HasPrefix(strings.TrimSpace(query), state.ScheduleProbeSQLComment) ||
			!holArgsContainString(args, s.ID) {
			return nil
		}
		if probeCalls.Add(1) == 1 {
			p1Once.Do(func() { close(probe1Entered) })
			select {
			case <-gate1:
			case <-hctx.Done():
			}
		}
		return nil
	}

	model := newHolModel()
	rt := holStartRuntime(t, store, Options{Provider: model.provider()})
	sub := store.SubscribeSession(s.ID)
	defer sub.Close()

	// Inbox intentionally empty: a recovery actor runs a restart continuation
	// turn, whereas a degraded non-recovery hasRunnable check would find no
	// runnable item and never start an actor (so hang = lost recovery intent).
	rt.cmds <- resumeCmd{sessionID: s.ID, workspaceID: ws.ID}
	holWaitClosed(t, probe1Entered, 5*time.Second, "recovery probe 1 to block in flight")

	// Ordinary wake arrives while probe 1 is still in flight and no actor active.
	rt.Wake(ctx, s.ID, ws.ID)
	time.Sleep(60 * time.Millisecond)
	if rt.Active(s.ID) {
		openGate()
		t.Fatal("actor started before probe 1 gate released (non-vacuity failed)")
	}

	openGate()

	waitCtx, cancelWait := context.WithTimeout(ctx, 8*time.Second)
	defer cancelWait()
	if _, err := holAwaitEventType(waitCtx, sub, protocol.EventExecutionStarted); err != nil {
		t.Fatalf("recovery execution did not start after stale probe requeue (resume intent lost?): %v", err)
	}
	if _, err := holAwaitEventType(waitCtx, sub, protocol.EventExecutionSucceeded); err != nil {
		t.Fatalf("recovery execution did not succeed: %v", err)
	}

	messages, err := store.ListMessages(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	restartCount := 0
	for _, m := range messages {
		if m.Text == ContinueAfterServerRestart {
			restartCount++
		}
	}
	if restartCount != 1 {
		t.Fatalf("durable restart continuation prompts = %d, want exactly 1 (actor did not run as recovery)", restartCount)
	}
	if got := model.callCount(s.ID); got != 1 {
		t.Fatalf("model calls = %d, want exactly 1 recovery turn", got)
	}
}
