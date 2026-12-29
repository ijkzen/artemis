package agent

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

type strictAsyncResult struct {
	tk  *admissionTicket
	err error
}

type strictAsyncHandle struct {
	cancel context.CancelFunc
	done   chan strictAsyncResult
}

func startStrictAsync(g *providerLimiter, providerID, runID, wsID string, wsLimit int) *strictAsyncHandle {
	ctx, cancel := context.WithCancel(context.Background())
	h := &strictAsyncHandle{cancel: cancel, done: make(chan strictAsyncResult, 1)}
	go func() {
		tk, err := g.acquireStrict(ctx, providerID, runID, wsID, "primary", wsLimit)
		h.done <- strictAsyncResult{tk: tk, err: err}
	}()
	return h
}

func (h *strictAsyncHandle) recv(t *testing.T) strictAsyncResult {
	t.Helper()
	select {
	case r := <-h.done:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for async strict acquire result")
		return strictAsyncResult{}
	}
}

func paWaitCond(t *testing.T, msg string, cond func() bool, stateFn ...func() string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	if len(stateFn) > 0 {
		t.Fatalf("condition not met within 3s: %s; state=%s", msg, stateFn[0]())
	}
	t.Fatalf("condition not met within 3s: %s", msg)
}

func paBucketState(g *providerLimiter, pid string) func() string {
	return func() string {
		g.mu.Lock()
		defer g.mu.Unlock()
		b := g.buckets[pid]
		if b == nil {
			return "bucket nil"
		}
		return fmt.Sprintf("cap=%d epoch=%d inFlight=%d strict=%d waiters=%d coolUntil=%v hasTimer=%v",
			b.cap, b.epoch, b.inFlight, b.strictInFlight, b.waiters, b.cooldownUntil, b.timer != nil)
	}
}

// Invariant: AIMD controller (ZCode concurrency.ts) respects epoch gating,
// cooldown extension from Retry-After even on stale-epoch 429, shared cooldown
// gate for strict only, idle reset idempotence, and NEVER exceeds the
// configured executionsProvider hard ceiling N during recovery.
func TestProviderLimiterAIMDHardCeilingAndEpochGate(t *testing.T) {
	t.Parallel()
	g := newProviderLimiter(8, nil)
	defer g.close()
	cur := time.Unix(1_700_000_000, 0)
	g.nowFunc = func() time.Time { return cur }

	held := make([]*admissionTicket, 0, 8)
	for i := 0; i < 8; i++ {
		tk, err := g.acquireStrict(context.Background(), "p1", "runA", "w1", "primary", 8)
		if err != nil {
			t.Fatalf("acquire %d: %v", i, err)
		}
		held = append(held, tk)
	}
	g.mu.Lock()
	b := g.bucketLocked("p1")
	g.mu.Unlock()

	held[0].settle(admitSettleThrottled, 200*time.Millisecond) // epoch 0 -> 1, cap 8 -> 6
	held[1].settle(admitSettleThrottled, 300*time.Millisecond) // stale epoch 0: no cap cut, cooldown extends
	g.mu.Lock()
	if b.cap != 6 || b.epoch != 1 {
		t.Fatalf("after current+stale throttle: cap=%d epoch=%d, want cap=6 epoch=1", b.cap, b.epoch)
	}
	if !b.cooldownUntil.Equal(cur.Add(300 * time.Millisecond)) {
		t.Errorf("cooldownUntil = %v, want %v", b.cooldownUntil, cur.Add(300*time.Millisecond))
	}
	if b.inFlight != 6 || b.strictInFlight != 6 {
		t.Errorf("after 2 settles inFlight=%d strict=%d, want 6/6", b.inFlight, b.strictInFlight)
	}
	g.mu.Unlock()

	for _, tk := range held[2:] {
		tk.settle(admitSettleEnded, 0)
	}
	g.mu.Lock()
	if b.inFlight != 0 || b.strictInFlight != 0 || len(b.wsStrict) != 0 {
		t.Fatalf("after settling all held: inFlight=%d strict=%d ws=%d, want 0", b.inFlight, b.strictInFlight, len(b.wsStrict))
	}
	g.mu.Unlock()

	// Strict queues during active cooldown; observer admits immediately.
	strictDuringCool := startStrictAsync(g, "p1", "runB", "w1", 8)
	paWaitCond(t, "strict queued during cooldown", func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return b.waiters == 1
	}, paBucketState(g, "p1"))
	obs, err := g.acquireObserver("p1", "primary")
	if err != nil {
		t.Fatalf("observer must not block on cooldown: %v", err)
	}
	obs.settle(admitSettleEnded, 0)

	// Advance fake clock past cooldown and drain (same work timer callback runs).
	cur = cur.Add(350 * time.Millisecond)
	g.mu.Lock()
	g.drainBucketLocked(b, g.now())
	g.mu.Unlock()
	gotCool := strictDuringCool.recv(t)
	if gotCool.err != nil {
		t.Fatalf("strict waiter after cooldown: %v", gotCool.err)
	}
	gotCool.tk.settle(admitSettleSucceeded, 0)

	// Hold cap=6 full with 6 real tickets so a real waiter queues for growth check.
	six := make([]*admissionTicket, 0, 6)
	for i := 0; i < 6; i++ {
		tk, err := g.acquireStrict(context.Background(), "p1", "probeFill", "w1", "primary", 8)
		if err != nil {
			t.Fatal(err)
		}
		six = append(six, tk)
	}
	// Queue 12 waiters so demand persists across all recovery steps (ZCode
	// decision 15: additive increase only fires while waiters exist).
	sharedResults := make(chan strictAsyncResult, 12)
	for i := 0; i < 12; i++ {
		go func() {
			tk, err := g.acquireStrict(context.Background(), "p1", "growPool", "w1", "primary", 8)
			sharedResults <- strictAsyncResult{tk: tk, err: err}
		}()
	}
	paWaitCond(t, "12 growth waiters queued", func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return b.waiters == 12
	}, paBucketState(g, "p1"))

	// Drive 4+ successes per cap step; cap must climb 6 -> 7 -> 8 and NEVER exceed 8.
	for round := 0; round < 10; round++ {
		probes := make([]*admissionTicket, 0, 4)
		g.mu.Lock()
		for i := 0; i < 4; i++ {
			probes = append(probes, g.grantLocked(b, "probe", "w1", "primary", 0, true, g.now()))
		}
		g.mu.Unlock()
		for _, p := range probes {
			p.settle(admitSettleSucceeded, 0)
		}
		g.mu.Lock()
		capNow := b.cap
		g.mu.Unlock()
		if capNow > 8 {
			t.Fatalf("cap %d exceeded hard ceiling 8 in round %d", capNow, round)
		}
	}
	// Drain remaining fill tickets and collect all 12 granted waiters, settling
	// each so every one completes and slots release cleanly.
	for _, tk := range six {
		tk.settle(admitSettleSucceeded, 0)
	}
	for i := 0; i < 12; i++ {
		select {
		case wt := <-sharedResults:
			if wt.err != nil {
				t.Fatalf("waiter never admitted during recovery: %v", wt.err)
			}
			wt.tk.settle(admitSettleSucceeded, 0)
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out collecting waiter %d/12 during recovery", i+1)
		}
	}
	g.mu.Lock()
	finalCap := b.cap
	if b.inFlight != 0 || b.strictInFlight != 0 || b.waiters != 0 {
		t.Fatalf("leftover bucket counters: inFlight=%d strict=%d waiters=%d", b.inFlight, b.strictInFlight, b.waiters)
	}
	g.mu.Unlock()
	if finalCap != 8 {
		t.Errorf("recovered cap = %d, want ceiling 8 reached", finalCap)
	}

	// Idle reset: 5m idle with zero in-flight resets to initial cap and is idempotent.
	g.mu.Lock()
	b.cap = 3
	b.successStreak = 2
	cur = cur.Add(admissionIdleReset + time.Second)
	b.idleResetLocked(g.now())
	epochOnce := b.epoch
	b.idleResetLocked(g.now())
	if b.cap != 8 || b.successStreak != 0 || b.epoch != epochOnce {
		t.Errorf("idle reset not clean/idempotent: cap=%d streak=%d epoch=%d (was %d)", b.cap, b.successStreak, b.epoch, epochOnce)
	}
	g.mu.Unlock()
}

// Invariant: strict queues rotate round-robin across runIDs on release (no
// runID starvation or monopolization) and cancelled waiters unlink cleanly.
func TestProviderLimiterRoundRobinFairnessAndCancelUnlink(t *testing.T) {
	t.Parallel()
	g := newProviderLimiter(2, nil)
	defer g.close()

	// lastGrantedRun is "runA" after these two initial grants.
	h1, err := g.acquireStrict(context.Background(), "p", "runA", "w", "primary", 2)
	if err != nil {
		t.Fatal(err)
	}
	h2, err := g.acquireStrict(context.Background(), "p", "runA", "w", "primary", 2)
	if err != nil {
		t.Fatal(err)
	}

	a1 := startStrictAsync(g, "p", "runA", "w", 2)
	paWaitCond(t, "a1 queued so runA is first queue", func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return len(g.bucketLocked("p").runOrder) == 1
	})
	b1 := startStrictAsync(g, "p", "runB", "w", 2)
	paWaitCond(t, "both runIDs queued in order", func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		b := g.bucketLocked("p")
		return len(b.runOrder) == 2 && b.waiters == 2
	})

	// Free slot 1: must go to runB (rotate after lastGrantedRun=runA), NOT a2.
	h1.settle(admitSettleEnded, 0)
	rb1 := b1.recv(t)
	if rb1.err != nil {
		t.Fatalf("b1 grant error: %v", rb1.err)
	}
	// Free slot 2: must go to runA next (rotate after lastGrantedRun=runB).
	h2.settle(admitSettleEnded, 0)
	ra1 := a1.recv(t)
	if ra1.err != nil {
		t.Fatalf("a1 grant error: %v", ra1.err)
	}
	ra1.tk.settle(admitSettleEnded, 0)
	rb1.tk.settle(admitSettleEnded, 0)

	// Remaining in-flight zero; now test 4 cancelled queued waiters leave 0 queues.
	hh1, err := g.acquireStrict(context.Background(), "p", "holder", "w", "primary", 2)
	if err != nil {
		t.Fatal(err)
	}
	hh2, err := g.acquireStrict(context.Background(), "p", "holder", "w", "primary", 2)
	if err != nil {
		t.Fatal(err)
	}
	var pending []*strictAsyncHandle
	for i := 0; i < 4; i++ {
		pending = append(pending, startStrictAsync(g, "p", "cancelRun", "w", 2))
	}
	paWaitCond(t, "4 cancel-test waiters queued", func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.bucketLocked("p").waiters == 4
	}, paBucketState(g, "p"))
	for _, p := range pending {
		p.cancel()
	}
	for _, p := range pending {
		r := p.recv(t)
		if !errors.Is(r.err, context.Canceled) {
			t.Errorf("cancelled waiter err = %v, want context.Canceled", r.err)
		}
	}
	g.mu.Lock()
	b := g.bucketLocked("p")
	if b.waiters != 0 || b.queueAbortedTotal != 4 || len(b.queues) != 0 || len(b.runOrder) != 0 {
		t.Errorf("after cancels: waiters=%d aborted=%d queues=%d runOrder=%d, want all 0",
			b.waiters, b.queueAbortedTotal, len(b.queues), len(b.runOrder))
	}
	g.mu.Unlock()
	hh1.settle(admitSettleEnded, 0)
	hh2.settle(admitSettleEnded, 0)
}

// Invariant: racing ctx cancellation against permit grant never leaks a slot
// and never double-releases another slot. Non-vacuous: proves both immediate
// grants and cancellations occurred.
func TestProviderLimiterCancelGrantRaceNeverLeaksSlots(t *testing.T) {
	t.Parallel()
	g := newProviderLimiter(1, nil)
	defer g.close()

	grantedCount, cancelledCount := 0, 0
	for i := 0; i < 120; i++ {
		held, err := g.acquireStrict(context.Background(), "p", "base", "w", "primary", 1)
		if err != nil {
			t.Fatalf("iter %d base acquire: %v", i, err)
		}
		start := make(chan struct{})
		resCh := make(chan strictAsyncResult, 1)
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			<-start
			tk, err := g.acquireStrict(ctx, "p", "racer", "w", "primary", 1)
			resCh <- strictAsyncResult{tk: tk, err: err}
		}()
		close(start)
		if i%2 == 0 {
			held.settle(admitSettleEnded, 0)
			cancel()
		} else {
			cancel()
			held.settle(admitSettleEnded, 0)
		}
		res := <-resCh
		if res.err == nil {
			grantedCount++
			res.tk.settle(admitSettleEnded, 0)
		} else {
			cancelledCount++
			if !errors.Is(res.err, context.Canceled) {
				t.Fatalf("unexpected error: %v", res.err)
			}
		}
	}
	g.mu.Lock()
	b := g.bucketLocked("p")
	if b.inFlight != 0 || b.strictInFlight != 0 || len(b.wsStrict) != 0 || b.waiters != 0 {
		t.Fatalf("slot leak after 120 cancel/grant races: inFlight=%d strict=%d ws=%d waiters=%d",
			b.inFlight, b.strictInFlight, len(b.wsStrict), b.waiters)
	}
	g.mu.Unlock()
	if grantedCount+cancelledCount != 120 || cancelledCount == 0 {
		t.Fatalf("race conservation failed: granted=%d cancelled=%d (sum must be 120, cancellations >0)", grantedCount, cancelledCount)
	}
	// Non-vacuous guarantee of the non-cancelled grant+release path through
	// the same limiter (100% deterministic, zero timing probability).
	guaranteedGrants := 0
	for i := 0; i < 20; i++ {
		tk, err := g.acquireStrict(context.Background(), "p", "plain", "w", "primary", 1)
		if err != nil {
			t.Fatalf("guaranteed grant %d: %v", i, err)
		}
		guaranteedGrants++
		tk.settle(admitSettleEnded, 0)
	}
	if guaranteedGrants != 20 {
		t.Fatalf("guaranteedGrants = %d, want 20", guaranteedGrants)
	}
	g.mu.Lock()
	if b.inFlight != 0 || b.strictInFlight != 0 {
		t.Fatalf("after guaranteed grants inFlight=%d strict=%d, want 0", b.inFlight, b.strictInFlight)
	}
	g.mu.Unlock()
}

// Invariant: per-workspace strict sub-cap never exceeds project-lowered limit
// AND a workspace at its sub-cap does NOT head-of-line block other workspaces.
func TestProviderLimiterWorkspaceSubCapNoCrossWorkspaceHeadBlock(t *testing.T) {
	t.Parallel()
	g := newProviderLimiter(4, nil)
	defer g.close()

	wsA1, err := g.acquireStrict(context.Background(), "p", "runA", "wsA", "primary", 2)
	if err != nil {
		t.Fatal(err)
	}
	wsA2, err := g.acquireStrict(context.Background(), "p", "runA", "wsA", "primary", 2)
	if err != nil {
		t.Fatal(err)
	}
	// 3rd wsA exceeds wsA sub-cap 2 (even though global bucket cap is 4): queues.
	wsA3Async := startStrictAsync(g, "p", "runA", "wsA", 2)
	g.mu.Lock()
	b := g.bucketLocked("p")
	g.mu.Unlock()
	paWaitCond(t, "wsA 3rd waiter queued", func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return b.waiters == 1
	})

	// wsB acquire on THIS goroutine must complete promptly via drain (skipping
	// wsA's sub-cap-blocked queue). Wrap with 2s ctx guard against deadlock.
	ctxB, cancelB := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelB()
	wsB1, err := g.acquireStrict(ctxB, "p", "runB", "wsB", "primary", 4)
	if err != nil {
		t.Fatalf("wsB acquire blocked behind wsA workspace sub-cap: %v", err)
	}
	g.mu.Lock()
	if b.wsStrict["wsA"] != 2 || b.wsStrict["wsB"] != 1 || b.strictInFlight != 3 || b.waiters != 1 {
		t.Fatalf("mid state: wsA=%d wsB=%d strict=%d waiters=%d, want 2/1/3/1",
			b.wsStrict["wsA"], b.wsStrict["wsB"], b.strictInFlight, b.waiters)
	}
	g.mu.Unlock()

	// Release one wsA slot -> wsA's 3rd waiter proceeds (wsA count stays <=2).
	wsA1.settle(admitSettleEnded, 0)
	gotA3 := wsA3Async.recv(t)
	if gotA3.err != nil {
		t.Fatalf("wsA 3rd waiter not granted after slot freed: %v", gotA3.err)
	}
	g.mu.Lock()
	if b.wsStrict["wsA"] != 2 {
		t.Errorf("wsA strict after refill = %d, want 2 (sub-cap never exceeded)", b.wsStrict["wsA"])
	}
	g.mu.Unlock()

	gotA3.tk.settle(admitSettleEnded, 0)
	wsA2.settle(admitSettleEnded, 0)
	wsB1.settle(admitSettleEnded, 0)
	g.mu.Lock()
	if b.inFlight != 0 || b.strictInFlight != 0 || len(b.wsStrict) != 0 {
		t.Fatalf("final counters not zero: %+v", b)
	}
	g.mu.Unlock()
}

// Invariant: limiter close stops armed cooldown timers and wakes queued
// waiters with an explicit error rather than leaving them blocked forever.
func TestProviderLimiterCloseStopsTimersAndWakesWaiters(t *testing.T) {
	t.Parallel()
	g := newProviderLimiter(1, nil)
	held, err := g.acquireStrict(context.Background(), "p", "h", "w", "primary", 1)
	if err != nil {
		t.Fatal(err)
	}
	w1 := startStrictAsync(g, "p", "w1", "w", 1)
	w2 := startStrictAsync(g, "p", "w2", "w", 1)
	paWaitCond(t, "2 waiters before throttle", func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.bucketLocked("p").waiters == 2
	})
	// Throttle settles held (inFlight -> 0) and opens a 30s cooldown with waiters
	// present: arms the bucket cooldown timer.
	held.settle(admitSettleThrottled, 30*time.Second)
	g.mu.Lock()
	b := g.bucketLocked("p")
	armedBefore := b.timer != nil
	g.mu.Unlock()
	if !armedBefore {
		t.Fatal("expected cooldown timer armed before close (non-vacuous pre-check)")
	}

	g.close()
	r1, r2 := w1.recv(t), w2.recv(t)
	if !errors.Is(r1.err, errProviderAdmissionClosed) || !errors.Is(r2.err, errProviderAdmissionClosed) {
		t.Fatalf("waiters after close = (%v, %v), want errProviderAdmissionClosed", r1.err, r2.err)
	}
	g.mu.Lock()
	timerNonNil := b.timer != nil
	waiters := b.waiters
	g.mu.Unlock()
	if timerNonNil || waiters != 0 {
		t.Fatalf("after close timerNonNil=%v waiters=%d, want false/0", timerNonNil, waiters)
	}
	g.close() // second close no-op
}

// Invariant (distinguishes global bucket cap from per-workspace sub-cap):
// global cap = 3 while two workspaces each have sub-cap = 4. Sum of concurrent
// strict attempts across BOTH workspaces must never exceed global cap 3
// (removing only the global inFlight < cap check fails this test red).
func TestProviderLimiterGlobalBucketCapBoundsSumOfWorkspaceSubCaps(t *testing.T) {
	t.Parallel()
	g := newProviderLimiter(3, nil)
	defer g.close()

	var held []*admissionTicket
	// Acquire in order A, B, A, B... so both workspaces are below their own
	// sub-cap of 4 on the 4th acquisition while global cap is 3.
	for i := 0; i < 3; i++ {
		ws := "wsA"
		if i == 1 {
			ws = "wsB"
		}
		tk, err := g.acquireStrict(context.Background(), "p", "run-"+ws, ws, "primary", 4)
		if err != nil {
			t.Fatalf("acquire %d: %v", i, err)
		}
		held = append(held, tk)
	}
	// 4th across wsB (wsB strict=1 < sub-cap 4; global inFlight=3 == global cap):
	// must QUEUE, never grant until a slot releases.
	wsB4 := startStrictAsync(g, "p", "runB", "wsB", 4)
	g.mu.Lock()
	b := g.bucketLocked("p")
	g.mu.Unlock()
	paWaitCond(t, "4th waiter enqueued behind global cap", func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return b.waiters == 1
	}, paBucketState(g, "p"))
	g.mu.Lock()
	bA, bB := b.wsStrict["wsA"], b.wsStrict["wsB"]
	waiters, inFlight := b.waiters, b.strictInFlight
	g.mu.Unlock()
	if inFlight != 3 || waiters != 1 || bA != 2 || bB != 1 {
		t.Fatalf("after 3 held + 4th queued: strictInFlight=%d (want 3) waiters=%d (want 1) wsA=%d wsB=%d",
			inFlight, waiters, bA, bB)
	}
	// Negative observation window: 4th must not be granted while global cap full.
	select {
	case early := <-wsB4.done:
		t.Fatalf("global cap breached: 4th stream granted (inFlight=4 > 3): tk=%p err=%v", early.tk, early.err)
	case <-time.After(30 * time.Millisecond):
	}
	// Release one -> 4th admitted, total still <=3.
	held[0].settle(admitSettleEnded, 0)
	got := wsB4.recv(t)
	if got.err != nil {
		t.Fatal(got.err)
	}
	held[1].settle(admitSettleEnded, 0)
	held[2].settle(admitSettleEnded, 0)
	got.tk.settle(admitSettleEnded, 0)
	g.mu.Lock()
	if b.inFlight != 0 || b.strictInFlight != 0 || len(b.wsStrict) != 0 {
		t.Fatalf("final counters leaked: inFlight=%d strict=%d", b.inFlight, b.strictInFlight)
	}
	g.mu.Unlock()
}
