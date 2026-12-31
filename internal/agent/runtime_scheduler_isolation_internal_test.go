package agent

import (
	"context"
	"database/sql/driver"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// P2-1 (scheduler store-I/O head-of-line blocking) tests, fixtures and
// benchmarks. This file is written against exported Runtime/store behavior plus
// the test-only benchSQLTap so the exact same sources compile and run on both the
// pre-change baseline binary and the post-change binary:
//   - Fault injection for victim eligibility delays exactly one scheduler read
//     probe per eligibility evaluation in both binaries: on baseline the unique
//     HasPendingSessionCompactionControl SQL (never called by actors), after the
//     fix the /*schedule-elig*/ single-session combined probe. Actor queries never
//     match either marker.
//   - Fixture contract tests run in make check under -race and prove fault
//     injection and exact execution counts without asserting performance
//     thresholds, so the baseline binary passes them too.

const holScheduleProbeMarker = "/*schedule-elig*/"

func holArgsContainString(args []driver.NamedValue, want string) bool {
	for _, a := range args {
		if s, ok := a.Value.(string); ok && s == want {
			return true
		}
	}
	return false
}

// holIsSessionEligProbe matches exactly one scheduler eligibility read query for
// sessionID in both pre-change and post-change builds.
func holIsSessionEligProbe(query string, args []driver.NamedValue, sessionID string) bool {
	if !holArgsContainString(args, sessionID) {
		return false
	}
	q := strings.TrimSpace(query)
	return strings.HasPrefix(q, "SELECT 1 FROM session_compaction_controls") ||
		strings.HasPrefix(q, holScheduleProbeMarker)
}

type holHoldState struct {
	entered    chan struct{}
	cancelled  chan struct{}
	enterOnce  sync.Once
	cancelOnce sync.Once
}

func newHolHoldState() *holHoldState {
	return &holHoldState{entered: make(chan struct{}), cancelled: make(chan struct{})}
}

type holHoldStream struct{ st *holHoldState }

func (s *holHoldStream) Next(ctx context.Context) (provider.Event, error) {
	s.st.enterOnce.Do(func() { close(s.st.entered) })
	<-ctx.Done()
	s.st.cancelOnce.Do(func() { close(s.st.cancelled) })
	return nil, ctx.Err()
}

func (s *holHoldStream) Close() error { return nil }

// holModel is an in-memory provider harness: sessions in holds block in Next
// until their execution context is cancelled (recording cancel delivery via
// holHoldState.cancelled); all other sessions complete immediately with fast
// deterministic text. Counts model stream calls per session ID.
type holModel struct {
	mu     sync.Mutex
	holds  map[string]*holHoldState
	calls  map[string]int
	notify chan struct{}
}

func newHolModel() *holModel {
	return &holModel{
		holds:  map[string]*holHoldState{},
		calls:  map[string]int{},
		notify: make(chan struct{}, 1),
	}
}

func (m *holModel) hold(sid string) *holHoldState {
	st := newHolHoldState()
	m.mu.Lock()
	m.holds[sid] = st
	m.mu.Unlock()
	return st
}

func (m *holModel) releaseHold(sid string) {
	m.mu.Lock()
	delete(m.holds, sid)
	m.mu.Unlock()
}

func (m *holModel) callCount(sid string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls[sid]
}

func (m *holModel) drainNotify() {
	for {
		select {
		case <-m.notify:
		default:
			return
		}
	}
}

func (m *holModel) provider() *intBenchProvider {
	fallback := intBenchDefaultProvider()
	return &intBenchProvider{fn: func(ctx context.Context, call int, req provider.Request) (provider.Stream, error) {
		sid := ""
		if scope, ok := provider.HTTPHookScopeFromContext(ctx); ok {
			sid = scope.SessionID
		}
		m.mu.Lock()
		m.calls[sid]++
		st := m.holds[sid]
		m.mu.Unlock()
		select {
		case m.notify <- struct{}{}:
		default:
		}
		if st != nil {
			return &holHoldStream{st: st}, nil
		}
		return fallback.fn(ctx, call, req)
	}}
}

func holDiscardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func holStartRuntime(tb testing.TB, store *state.Store, opts Options) *Runtime {
	tb.Helper()
	if opts.Logger == nil {
		opts.Logger = holDiscardLogger()
	}
	if opts.Model == "" {
		opts.Model = "bench/model"
	}
	if opts.RetryDelay == nil {
		opts.RetryDelay = func(int) time.Duration { return time.Millisecond }
	}
	rt := New(store, opts)
	rt.Start(context.Background())
	tb.Cleanup(func() {
		shCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := rt.Shutdown(shCtx); err != nil {
			tb.Errorf("runtime shutdown in cleanup: %v", err)
		}
	})
	return rt
}

func holWaitClosed(t *testing.T, ch <-chan struct{}, timeout time.Duration, what string) {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
		t.Fatalf("timed out after %s waiting for %s", timeout, what)
	}
}

// holNextExecEvent returns the next lifecycle event whose type equals want,
// skipping non-execution events and failing fast on any other execution
// lifecycle transition (which would break the expected turn sequence).
func holNextExecEvent(ctx context.Context, sub *state.Subscription, want string) (state.Event, error) {
	for {
		ev, ok := sub.Recv(ctx)
		if !ok {
			return state.Event{}, fmt.Errorf("subscription ended while waiting for %s (ctx err=%v)", want, ctx.Err())
		}
		if ev.Type == want {
			return ev, nil
		}
		switch ev.Type {
		case protocol.EventExecutionStarted, protocol.EventExecutionSucceeded,
			protocol.EventExecutionFailed, protocol.EventExecutionInterrupted:
			return state.Event{}, fmt.Errorf("unexpected lifecycle event %s while waiting for %s", ev.Type, want)
		}
	}
}

// holAwaitEventType skips all other events until want arrives (used by drain
// loops where intervening executions emit their own execution.started).
func holAwaitEventType(ctx context.Context, sub *state.Subscription, want string) (state.Event, error) {
	for {
		ev, ok := sub.Recv(ctx)
		if !ok {
			return state.Event{}, fmt.Errorf("subscription ended while waiting for %s (ctx err=%v)", want, ctx.Err())
		}
		if ev.Type == want {
			return ev, nil
		}
	}
}

type holLockTable struct {
	mu   sync.Mutex
	held map[string]string
}

func (l *holLockTable) Held(sessionID, itemID string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.held[sessionID+"\x1f"+itemID]
}

func (l *holLockTable) lock(sessionID, itemID, editor string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.held == nil {
		l.held = map[string]string{}
	}
	l.held[sessionID+"\x1f"+itemID] = editor
}

func (l *holLockTable) unlock(sessionID, itemID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.held, sessionID+"\x1f"+itemID)
}

// TestSchedulerEligibilitySQLDoesNotBlockUnrelatedSessions protects the core
// P2-1 invariant: while one session's eligibility SQL is deterministically
// blocked on a closed test gate, unrelated sessions' wakes must still be
// admitted and start executions before that gate is ever opened (full turn
// completion and single-model-call checks run after gate release). It fails on
// a scheduler loop that runs eligibility SQL synchronously.
func TestSchedulerEligibilitySQLDoesNotBlockUnrelatedSessions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	tap := &benchSQLTap{}
	store, ws, _ := openIntBenchStore(t, t.TempDir(), tap)
	t.Cleanup(func() { _ = store.Close() })

	victim, err := store.CreateSession(ctx, ws.ID, "victim")
	if err != nil {
		t.Fatal(err)
	}
	const otherCount = 7
	others := make([]*state.Session, otherCount)
	for i := range others {
		others[i], err = store.CreateSession(ctx, ws.ID, fmt.Sprintf("other-%d", i))
		if err != nil {
			t.Fatal(err)
		}
	}

	gate := make(chan struct{})
	var openOnce sync.Once
	openGate := func() { openOnce.Do(func() { close(gate) }) }
	t.Cleanup(openGate)
	entered := make(chan struct{})
	var enterOnce sync.Once
	var gateHits atomic.Int64
	var probeExited atomic.Bool

	tap.beforeHook = func(hctx context.Context, query string, args []driver.NamedValue, isExec bool) error {
		if isExec || !holIsSessionEligProbe(query, args, victim.ID) {
			return nil
		}
		gateHits.Add(1)
		enterOnce.Do(func() { close(entered) })
		select {
		case <-gate:
		case <-hctx.Done():
		}
		probeExited.Store(true)
		return hctx.Err()
	}

	model := newHolModel()
	p := model.provider()
	rt := holStartRuntime(t, store, Options{Provider: p})

	subs := make([]*state.Subscription, otherCount)
	for i := range others {
		subs[i] = store.SubscribeSession(others[i].ID)
	}
	t.Cleanup(func() {
		for _, s := range subs {
			s.Close()
		}
	})
	victimSub := store.SubscribeSession(victim.ID)
	t.Cleanup(victimSub.Close)

	for _, s := range append([]*state.Session{victim}, others...) {
		if _, _, err := store.AdmitPrompt(ctx, s.ID,
			state.Prompt{Text: "independent work", Delivery: protocol.InboxDeliveryQueue},
			state.DefaultInboxLimit); err != nil {
			t.Fatalf("AdmitPrompt(%s): %v", s.ID, err)
		}
	}

	rt.Wake(ctx, victim.ID, ws.ID)
	holWaitClosed(t, entered, 5*time.Second, "victim eligibility SQL probe to enter the blocking gate")
	if gateHits.Load() < 1 {
		t.Fatal("victim eligibility probe gate recorded zero hits")
	}

	for _, s := range others {
		rt.Wake(ctx, s.ID, ws.ID)
	}

	// Window (4s) stays below the probe's 5s SQL context timeout so a blocked
	// global loop cannot release the probe and catch up. Assert admission and
	// execution START here (7 claim commits); requiring all 7 full turns to
	// finish here coupled non-blocking admission to Windows Defender fsync
	// throughput of ~40 serialized write transactions. Full completion and
	// model.callCount == 1 checks run right after gate release.
	otherCtx, cancelOthers := context.WithTimeout(ctx, 4*time.Second)
	othersDone := make(chan error, 1)
	go func() {
		for i, sub := range subs {
			if _, err := holNextExecEvent(otherCtx, sub, protocol.EventExecutionStarted); err != nil {
				othersDone <- fmt.Errorf("other[%d] start: %w", i, err)
				return
			}
		}
		othersDone <- nil
	}()

	select {
	case err := <-othersDone:
		if err != nil {
			openGate()
			t.Fatalf("unrelated sessions were blocked behind one session's in-flight eligibility SQL on the scheduler: %v", err)
		}
	case <-time.After(4500 * time.Millisecond):
		openGate()
		t.Fatal("unrelated sessions were blocked behind one session's in-flight eligibility SQL on the scheduler")
	}
	cancelOthers()

	if probeExited.Load() {
		openGate()
		t.Fatal("victim eligibility probe exited before unrelated sessions started; non-vacuity failed")
	}

	select {
	case <-gate:
		t.Fatal("victim eligibility gate was opened prematurely")
	default:
	}

	// Release the victim's store gate and verify all 7 unrelated turns finish
	// with exactly one model call each and no duplicate execution actor (any
	// extra execution.started in a queue fails holNextExecEvent).
	openGate()
	doneCtx, cancelDone := context.WithTimeout(ctx, 30*time.Second)
	defer cancelDone()
	for i, sub := range subs {
		if _, err := holNextExecEvent(doneCtx, sub, protocol.EventExecutionSucceeded); err != nil {
			t.Fatalf("other[%d] succeeded after gate release: %v", i, err)
		}
		if got := model.callCount(others[i].ID); got != 1 {
			t.Fatalf("other[%d] model calls = %d, want exactly 1", i, got)
		}
	}
	victimCtx, cancelVictim := context.WithTimeout(ctx, 30*time.Second)
	defer cancelVictim()
	if _, err := holNextExecEvent(victimCtx, victimSub, protocol.EventExecutionStarted); err != nil {
		t.Fatalf("victim start after gate release: %v", err)
	}
	if _, err := holNextExecEvent(victimCtx, victimSub, protocol.EventExecutionSucceeded); err != nil {
		t.Fatalf("victim succeeded after gate release: %v", err)
	}
	if got := model.callCount(victim.ID); got != 1 {
		t.Fatalf("victim model calls = %d, want exactly 1", got)
	}
}

// TestInterruptCancelsTargetBeforeDescendantTreeSQL protects the stop contract:
// the target execution's in-memory cancel must be delivered BEFORE any slow
// descendant-tree SQLite walk, while Interrupt's ack return must still wait for
// tree resolution and durable claim releases to finish.
func TestInterruptCancelsTargetBeforeDescendantTreeSQL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	tap := &benchSQLTap{}
	store, ws, _ := openIntBenchStore(t, t.TempDir(), tap)
	t.Cleanup(func() { _ = store.Close() })

	target, err := store.CreateSession(ctx, ws.ID, "target")
	if err != nil {
		t.Fatal(err)
	}
	// One real child so the descendant walk is non-trivial.
	child, err := store.CreateChildSession(ctx, target.ID, "child", "")
	if err != nil {
		t.Fatal(err)
	}

	descGate := make(chan struct{})
	var openOnce sync.Once
	openDescGate := func() { openOnce.Do(func() { close(descGate) }) }
	t.Cleanup(openDescGate)
	descEntered := make(chan struct{})
	var descOnce sync.Once
	var descHits atomic.Int64

	tap.beforeHook = func(hctx context.Context, query string, args []driver.NamedValue, isExec bool) error {
		if isExec || !strings.Contains(query, "WITH RECURSIVE tree(id, depth)") ||
			!holArgsContainString(args, target.ID) {
			return nil
		}
		descHits.Add(1)
		descOnce.Do(func() { close(descEntered) })
		select {
		case <-descGate:
			return nil
		case <-hctx.Done():
			return hctx.Err()
		}
	}

	model := newHolModel()
	targetHold := model.hold(target.ID)
	childHold := model.hold(child.ID)
	rt := holStartRuntime(t, store, Options{Provider: model.provider()})

	subT := store.SubscribeSession(target.ID)
	defer subT.Close()
	subC := store.SubscribeSession(child.ID)
	defer subC.Close()

	for _, s := range []*state.Session{target, child} {
		if _, _, err := store.AdmitPrompt(ctx, s.ID,
			state.Prompt{Text: "hold", Delivery: protocol.InboxDeliveryQueue},
			state.DefaultInboxLimit); err != nil {
			t.Fatal(err)
		}
		rt.Wake(ctx, s.ID, ws.ID)
	}
	holWaitClosed(t, targetHold.entered, 10*time.Second, "target model stream to enter hold")
	holWaitClosed(t, childHold.entered, 10*time.Second, "child model stream to enter hold")
	preCtx, cancelPre := context.WithTimeout(ctx, 5*time.Second)
	if _, err := holNextExecEvent(preCtx, subT, protocol.EventExecutionStarted); err != nil {
		cancelPre()
		t.Fatalf("target started event before interrupt: %v", err)
	}
	if _, err := holNextExecEvent(preCtx, subC, protocol.EventExecutionStarted); err != nil {
		cancelPre()
		t.Fatalf("child started event before interrupt: %v", err)
	}
	cancelPre()

	ackCh := make(chan bool, 1)
	go func() { ackCh <- rt.Interrupt(target.ID) }()

	holWaitClosed(t, descEntered, 5*time.Second, "descendant tree SQL query to block on gate")
	if descHits.Load() < 1 {
		t.Fatal("descendant SQL delay gate recorded zero hits")
	}

	// Both target and active child must have their in-memory cancel delivered
	// while descendant tree SQL is still blocked. Baseline blocks cancel behind
	// this exact SQL; post-change target cancel precedes it and child follows.
	select {
	case <-targetHold.cancelled:
	case <-time.After(2 * time.Second):
		openDescGate()
		t.Fatal("target execution cancel was not delivered while descendant tree SQL was still blocked")
	}

	// Ack contract: Interrupt must not report completion before the descendant
	// tree query it uses for claim releases has completed.
	select {
	case <-ackCh:
		t.Fatal("Interrupt ack returned while descendant tree SQL was still blocked")
	default:
	}

	openDescGate()
	select {
	case open := <-ackCh:
		if !open {
			t.Fatal("Interrupt returned open=false for a running target execution")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Interrupt did not return after descendant SQL gate release")
	}

	waitCtx, cancelWait := context.WithTimeout(ctx, 10*time.Second)
	defer cancelWait()
	if _, err := holNextExecEvent(waitCtx, subT, protocol.EventExecutionInterrupted); err != nil {
		t.Fatalf("target interrupted event: %v", err)
	}
	// Child must also be interrupted once descendant SQL resolves (in baseline
	// child was already cancelled inside Interrupt; in post-change Interrupt
	// cancels descendants before returning so child cancel has been delivered).
	holWaitClosed(t, childHold.cancelled, 5*time.Second, "child cancel delivery after tree resolution")
	if _, err := holNextExecEvent(waitCtx, subC, protocol.EventExecutionInterrupted); err != nil {
		t.Fatalf("child interrupted event: %v", err)
	}
}

// TestInterruptHoldsQueueUntilResume protects the durable stop-and-pause queue
// contract: user interrupt resets the interrupted item back to pending and, when
// work still remains, pauses the inbox durably (EventInboxPaused). Neither
// doneCmd auto-start nor a bare Wake may bypass that pause; ResumeInbox plus Wake
// (the daemon ResumeInbox endpoint sequence) drains the remaining items.
// Passes on baseline and post-change builds.
func TestInterruptHoldsQueueUntilResume(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	store, ws, s := openIntBenchStore(t, t.TempDir(), nil)
	t.Cleanup(func() { _ = store.Close() })

	model := newHolModel()
	st := model.hold(s.ID)
	rt := holStartRuntime(t, store, Options{Provider: model.provider()})

	sub := store.SubscribeSession(s.ID)
	defer sub.Close()

	_, firstItem, err := store.AdmitPrompt(ctx, s.ID,
		state.Prompt{Text: "first", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatal(err)
	}
	rt.Wake(ctx, s.ID, ws.ID)
	holWaitClosed(t, st.entered, 10*time.Second, "first model stream to enter hold")

	_, secondItem, err := store.AdmitPrompt(ctx, s.ID,
		state.Prompt{Text: "second", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatal(err)
	}
	// Deliberately NO Wake for the second item: wokeWhileActive stays false.

	if open := rt.Interrupt(s.ID); !open {
		t.Fatal("Interrupt reported running session as idle")
	}
	waitCtx, cancelWait := context.WithTimeout(ctx, 15*time.Second)
	defer cancelWait()
	if _, err := holNextExecEvent(waitCtx, sub, protocol.EventExecutionStarted); err != nil {
		t.Fatalf("execution started event: %v", err)
	}
	if _, err := holNextExecEvent(waitCtx, sub, protocol.EventExecutionInterrupted); err != nil {
		t.Fatalf("execution interrupted event: %v", err)
	}

	if !store.InboxPaused(ctx, s.ID) {
		t.Fatal("session inbox not durably paused after user interrupt with remaining work")
	}
	pending, err := store.ListPendingItems(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	gotPendingIDs := make([]string, len(pending))
	for i, it := range pending {
		gotPendingIDs[i] = it.ID
	}
	pairOK := len(pending) == 2 && ((pending[0].ID == firstItem.ID && pending[1].ID == secondItem.ID) ||
		(pending[0].ID == secondItem.ID && pending[1].ID == firstItem.ID))
	if !pairOK {
		t.Fatalf("pending items after interrupt = %v, want reset first item %s and queued second item %s",
			gotPendingIDs, firstItem.ID, secondItem.ID)
	}
	model.drainNotify()
	select {
	case <-model.notify:
		t.Fatal("queued item auto-started a model call after interrupt hold")
	case <-time.After(200 * time.Millisecond):
	}
	// A bare Wake without ResumeInbox must also respect the durable inbox pause.
	rt.Wake(ctx, s.ID, ws.ID)
	model.drainNotify()
	select {
	case <-model.notify:
		t.Fatal("bare Wake bypassed durable inbox pause after interrupt")
	case <-time.After(150 * time.Millisecond):
	}
	if got := model.callCount(s.ID); got != 1 {
		t.Fatalf("model calls while durably paused = %d, want 1", got)
	}

	// ResumeInbox + Wake (exact daemon ResumeInbox endpoint order) resumes work.
	model.releaseHold(s.ID)
	if err := store.ResumeInbox(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	rt.Wake(ctx, s.ID, ws.ID)

	// Drain until all pending items are consumed and a turn succeeds. Because a
	// multi-item execution may consume several queued items before succeeded,
	// watch succeeded events and check ListPendingItems on each.
	drained := false
	for !drained {
		if _, err := holAwaitEventType(waitCtx, sub, protocol.EventExecutionSucceeded); err != nil {
			t.Fatalf("succeeded while draining resumed queue: %v", err)
		}
		// ListInbox counts pending and delivering (unconsumed) items: an item
		// already claimed by the next execution has left 'pending' but its
		// model call may not have started yet, so ListPendingItems can read 0
		// before that turn runs. Consumption commits after the turn finishes.
		rem, err := store.ListInbox(ctx, s.ID)
		if err != nil {
			t.Fatal(err)
		}
		drained = len(rem) == 0
	}
	if got := model.callCount(s.ID); got < 3 {
		t.Fatalf("total model calls after resume = %d, want >= 3 (interrupted turn + >=2 remaining items)", got)
	}
}

// TestSchedulerEditLocksHoldAndReleaseDelivery protects InboxLocks.Held gating
// both before and after the eligibility check moves off the loop. Passes on
// baseline and post-change builds.
func TestSchedulerEditLocksHoldAndReleaseDelivery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	store, ws, s := openIntBenchStore(t, t.TempDir(), nil)
	t.Cleanup(func() { _ = store.Close() })

	locks := &holLockTable{}
	model := newHolModel()
	rt := holStartRuntime(t, store, Options{Provider: model.provider(), Locks: locks})

	sub := store.SubscribeSession(s.ID)
	defer sub.Close()

	item, _, err := store.AdmitPrompt(ctx, s.ID,
		state.Prompt{Text: "locked item", Delivery: protocol.InboxDeliveryQueue}, state.DefaultInboxLimit)
	if err != nil {
		t.Fatal(err)
	}
	locks.lock(s.ID, item.ID, "editor-a")
	rt.Wake(ctx, s.ID, ws.ID)

	model.drainNotify()
	select {
	case <-model.notify:
		t.Fatal("edit-locked item started a model call despite held lock")
	case <-time.After(150 * time.Millisecond):
	}
	if got := model.callCount(s.ID); got != 0 {
		t.Fatalf("model calls while edit-locked = %d, want 0", got)
	}

	locks.unlock(s.ID, item.ID)
	rt.Wake(ctx, s.ID, ws.ID)
	waitCtx, cancelWait := context.WithTimeout(ctx, 10*time.Second)
	defer cancelWait()
	if _, err := holNextExecEvent(waitCtx, sub, protocol.EventExecutionStarted); err != nil {
		t.Fatalf("execution started after lock release: %v", err)
	}
	if _, err := holNextExecEvent(waitCtx, sub, protocol.EventExecutionSucceeded); err != nil {
		t.Fatalf("execution succeeded after lock release: %v", err)
	}
	if got := model.callCount(s.ID); got != 1 {
		t.Fatalf("model calls after lock release = %d, want exactly 1", got)
	}
	pending, err := store.ListPendingItems(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("pending items after delivered turn = %d, want 0", len(pending))
	}
}

// TestSchedulerWakeStormStartsEachSessionOnce proves wake coalescing and
// single-actor-per-session admission under concurrent multi-wake storms.
func TestSchedulerWakeStormStartsEachSessionOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	store, ws, _ := openIntBenchStore(t, t.TempDir(), nil)
	t.Cleanup(func() { _ = store.Close() })

	const n = 16
	sessions := make([]*state.Session, n)
	subs := make([]*state.Subscription, n)
	for i := 0; i < n; i++ {
		s, err := store.CreateSession(ctx, ws.ID, fmt.Sprintf("storm-%d", i))
		if err != nil {
			t.Fatal(err)
		}
		sessions[i] = s
		subs[i] = store.SubscribeSession(s.ID)
	}
	defer func() {
		for _, sub := range subs {
			sub.Close()
		}
	}()

	model := newHolModel()
	rt := holStartRuntime(t, store, Options{Provider: model.provider()})

	for _, s := range sessions {
		if _, _, err := store.AdmitPrompt(ctx, s.ID,
			state.Prompt{Text: "storm item", Delivery: protocol.InboxDeliveryQueue},
			state.DefaultInboxLimit); err != nil {
			t.Fatal(err)
		}
	}

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for r := 0; r < 40; r++ {
				for j := 0; j < n; j++ {
					s := sessions[(j*7+g*3+r)%n]
					rt.Wake(ctx, s.ID, ws.ID)
				}
			}
		}(g)
	}
	wg.Wait()

	waitCtx, cancelWait := context.WithTimeout(ctx, 30*time.Second)
	defer cancelWait()
	for i, sub := range subs {
		starts := 0
		for {
			ev, ok := sub.Recv(waitCtx)
			if !ok {
				t.Fatalf("session %d subscription ended before succeeded: %v", i, waitCtx.Err())
			}
			switch ev.Type {
			case protocol.EventExecutionStarted:
				starts++
			case protocol.EventExecutionSucceeded:
				if starts != 1 {
					t.Fatalf("session %d saw %d execution.started before first succeeded, want 1", i, starts)
				}
				goto doneSession
			case protocol.EventExecutionFailed:
				row, lerr := store.LatestExecution(ctx, sessions[i].ID)
				t.Fatalf("session %d unexpected execution.failed during storm (exec=%+v lerr=%v)", i, row, lerr)
			case protocol.EventExecutionInterrupted:
				t.Fatalf("session %d unexpected %s during storm", i, ev.Type)
			}
		}
	doneSession:
	}

	// Bounded settle check: no extra actor may start once all sessions succeeded.
	time.Sleep(100 * time.Millisecond)
	for i, s := range sessions {
		if got := model.callCount(s.ID); got != 1 {
			t.Fatalf("session %d model calls after storm = %d, want exactly 1", i, got)
		}
	}
}

// TestSchedulerShutdownCancelsInFlightEligibilityChecks proves Shutdown cancels
// in-flight eligibility store queries via context cancellation and returns
// cleanly without hanging on a blocked store read.
func TestSchedulerShutdownCancelsInFlightEligibilityChecks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	tap := &benchSQLTap{}
	store, ws, s := openIntBenchStore(t, t.TempDir(), tap)
	t.Cleanup(func() { _ = store.Close() })

	entered := make(chan struct{})
	ctxDone := make(chan struct{})
	var enterOnce, doneOnce sync.Once
	tap.beforeHook = func(hctx context.Context, query string, args []driver.NamedValue, isExec bool) error {
		if isExec || !holIsSessionEligProbe(query, args, s.ID) {
			return nil
		}
		enterOnce.Do(func() { close(entered) })
		<-hctx.Done()
		doneOnce.Do(func() { close(ctxDone) })
		return hctx.Err()
	}

	model := newHolModel()
	rt := holStartRuntime(t, store, Options{Provider: model.provider()})

	if _, _, err := store.AdmitPrompt(ctx, s.ID,
		state.Prompt{Text: "shutdown while checking", Delivery: protocol.InboxDeliveryQueue},
		state.DefaultInboxLimit); err != nil {
		t.Fatal(err)
	}
	rt.Wake(ctx, s.ID, ws.ID)
	holWaitClosed(t, entered, 5*time.Second, "victim eligibility query to block until ctx cancellation")

	shCtx, cancelSh := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelSh()
	if err := rt.Shutdown(shCtx); err != nil {
		t.Fatalf("Shutdown with in-flight eligibility query: %v", err)
	}
	// Legacy Shutdown waits on actor wg rather than the loop goroutine, so the
	// hook may run close(ctxDone) a few instructions after stopped closes. A
	// 3s bound proves r.ctx cancellation released the SQL (not the 5s timer).
	holWaitClosed(t, ctxDone, 3*time.Second, "cancelled eligibility query ctx.Done to unblock after Shutdown")
}

// TestSchedulerFiveSecondStoreStallRecoversAfterTimeout covers a store stall that
// exceeds the 5s eligibility SQL budget itself (scheduleEligibilityTimeout and
// legacy hasRunnable both use 5s query contexts, which is also why completion
// latency cells use <=3s rather than racing the exact 5s timer boundary). It
// asserts: (1) unrelated sessions complete within 3s while victim's probe is
// still inside its 5s stall (red on legacy loop, green off-loop); (2) the
// stalled probe actually exits on context cancellation (not a fake short
// error); (3) before any explicit retry, no hot-retry storm issues extra probes;
// (4) one fresh Wake after the stall cleanly runs and completes the victim.
func TestSchedulerFiveSecondStoreStallRecoversAfterTimeout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	tap := &benchSQLTap{}
	store, ws, _ := openIntBenchStore(t, t.TempDir(), tap)
	t.Cleanup(func() { _ = store.Close() })

	victim, err := store.CreateSession(ctx, ws.ID, "stall-victim")
	if err != nil {
		t.Fatal(err)
	}
	const otherCount = 5
	others := make([]*state.Session, otherCount)
	for i := range others {
		others[i], err = store.CreateSession(ctx, ws.ID, fmt.Sprintf("stall-other-%d", i))
		if err != nil {
			t.Fatal(err)
		}
	}

	var probeCount atomic.Int64
	entered := make(chan struct{})
	probeCtxDone := make(chan struct{})
	var enterOnce, doneOnce sync.Once
	tap.beforeHook = func(hctx context.Context, query string, args []driver.NamedValue, isExec bool) error {
		if isExec || !holIsSessionEligProbe(query, args, victim.ID) {
			return nil
		}
		n := probeCount.Add(1)
		if n != 1 {
			return nil
		}
		enterOnce.Do(func() { close(entered) })
		// Hold until the query's own context deadline (5s budget) cancels it.
		<-hctx.Done()
		doneOnce.Do(func() { close(probeCtxDone) })
		return hctx.Err()
	}

	model := newHolModel()
	rt := holStartRuntime(t, store, Options{Provider: model.provider()})

	subs := make([]*state.Subscription, otherCount)
	for i := range others {
		subs[i] = store.SubscribeSession(others[i].ID)
	}
	victimSub := store.SubscribeSession(victim.ID)
	defer victimSub.Close()
	defer func() {
		for _, sub := range subs {
			sub.Close()
		}
	}()

	for _, s := range append([]*state.Session{victim}, others...) {
		if _, _, err := store.AdmitPrompt(ctx, s.ID,
			state.Prompt{Text: "work during 5s store stall", Delivery: protocol.InboxDeliveryQueue},
			state.DefaultInboxLimit); err != nil {
			t.Fatal(err)
		}
	}

	rt.Wake(ctx, victim.ID, ws.ID)
	holWaitClosed(t, entered, 3*time.Second, "first victim eligibility probe to enter 5s stall hook")
	for _, s := range others {
		rt.Wake(ctx, s.ID, ws.ID)
	}

	otherCtx, cancelOthers := context.WithTimeout(ctx, 3*time.Second)
	othersDone := make(chan error, 1)
	go func() {
		for i, sub := range subs {
			if _, err := holAwaitEventType(otherCtx, sub, protocol.EventExecutionSucceeded); err != nil {
				othersDone <- fmt.Errorf("other[%d] did not succeed within 3s of victim stall: %w", i, err)
				return
			}
		}
		othersDone <- nil
	}()
	select {
	case err := <-othersDone:
		if err != nil {
			t.Fatalf("unrelated sessions blocked during one victim's 5s store stall: %v", err)
		}
	case <-time.After(3500 * time.Millisecond):
		t.Fatal("unrelated sessions blocked behind victim's 5s store stall")
	}
	cancelOthers()

	// Victim's own stalled query must actually be released by ctx cancellation
	// (5s budget), and must not have spawned internal hot-retry probes.
	holWaitClosed(t, probeCtxDone, 6*time.Second, "stalled victim probe to exit via its 5s context cancellation")
	if got := probeCount.Load(); got != 1 {
		t.Fatalf("probe count during stall before explicit retry = %d, want exactly 1 (no hot retry)", got)
	}

	// Explicit fresh wake after stall resumes victim cleanly; stale probe error
	// arriving before or after this wake is handled by generation / error rules.
	rt.Wake(ctx, victim.ID, ws.ID)
	waitCtx, cancelWait := context.WithTimeout(ctx, 10*time.Second)
	defer cancelWait()
	if _, err := holNextExecEvent(waitCtx, victimSub, protocol.EventExecutionStarted); err != nil {
		t.Fatalf("victim started after stall recovery wake: %v", err)
	}
	if _, err := holNextExecEvent(waitCtx, victimSub, protocol.EventExecutionSucceeded); err != nil {
		t.Fatalf("victim succeeded after stall recovery wake: %v", err)
	}
	// Once recovery started, probes only ever run for explicit wakes or the
	// benign doneCmd eligibility check after execution end (whose arrival can
	// race this subscriber's receipt of EventExecutionSucceeded). No-hot-retry
	// before the explicit retry is pinned by probeCount == 1 above; here the
	// single victim turn proves probes never spawned duplicate executions.
	if got := model.callCount(victim.ID); got != 1 {
		t.Fatalf("victim model calls = %d, want exactly 1", got)
	}
	for i, o := range others {
		if got := model.callCount(o.ID); got != 1 {
			t.Fatalf("other[%d] model calls = %d, want exactly 1", i, got)
		}
	}
}

// --- Benchmarks and fixture contract tests ---

type holEligSessionOut struct {
	start1Ms int64
	succ1Ms  int64
	start2Ms int64
	succ2Ms  int64
	err      error
}

type holEligFixture struct {
	store       *state.Store
	ws          *state.Workspace
	runtime     *Runtime
	tap         *benchSQLTap
	model       *holModel
	sessions    []*state.Session
	subs        []*state.Subscription
	delay       time.Duration
	wakeBuf     []float64
	doneSuccBuf []float64
	roundWall   []float64
	wakeCall    []float64
}

func buildHolEligFixture(tb testing.TB, sessionCount int, delay time.Duration) *holEligFixture {
	tb.Helper()
	if sessionCount < 2 {
		tb.Fatalf("holEligFixture requires sessionCount >= 2, got %d", sessionCount)
	}
	tap := &benchSQLTap{}
	dir := tb.TempDir()
	store, ws, _ := openIntBenchStore(tb, dir, tap)
	tb.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	sessions := make([]*state.Session, sessionCount)
	subs := make([]*state.Subscription, sessionCount)
	for i := 0; i < sessionCount; i++ {
		s, err := store.CreateSession(ctx, ws.ID, fmt.Sprintf("elig-%d", i))
		if err != nil {
			tb.Fatalf("CreateSession[%d]: %v", i, err)
		}
		sessions[i] = s
		subs[i] = store.SubscribeSession(s.ID)
	}
	tb.Cleanup(func() {
		for _, sub := range subs {
			sub.Close()
		}
	})

	victimID := sessions[0].ID
	tap.matchDelay = func(query string, args []driver.NamedValue, isExec bool) bool {
		return !isExec && holIsSessionEligProbe(query, args, victimID)
	}
	tap.delayNS.Store(int64(delay))

	model := newHolModel()
	runtime := holStartRuntime(tb, store, Options{Provider: model.provider()})

	return &holEligFixture{
		store: store, ws: ws, runtime: runtime, tap: tap, model: model,
		sessions: sessions, subs: subs, delay: delay,
		wakeBuf:     make([]float64, sessionCount-1),
		doneSuccBuf: make([]float64, sessionCount-1),
		roundWall:   make([]float64, 1),
		wakeCall:    make([]float64, sessionCount),
	}
}

type holEligRoundStats struct {
	wakeMS      []float64 // unrelated turn-1 wake -> execution.started (ms, CreatedMs clock)
	doneSuccMS  []float64 // unrelated turn-1 succeeded -> successor started (ms, CreatedMs clock)
	wakeCallMS  []float64 // per-Wake API duration (ms)
	victimStart int64     // victim turn-1 started CreatedMs
	victimWake  int64     // victim Wake initiation wall ms
	totalMS     float64   // round wall from first Wake to all collectors done (ms)
}

func runHolEligRound(ctx context.Context, fx *holEligFixture) (holEligRoundStats, error) {
	n := len(fx.sessions)
	admitCtx, cancelAdmit := context.WithTimeout(ctx, 20*time.Second)
	for i, s := range fx.sessions {
		if _, _, err := fx.store.AdmitPrompt(admitCtx, s.ID,
			state.Prompt{Text: fmt.Sprintf("round prompt %d", i), Delivery: protocol.InboxDeliveryQueue},
			state.DefaultInboxLimit); err != nil {
			cancelAdmit()
			return holEligRoundStats{}, fmt.Errorf("AdmitPrompt[%d]: %w", i, err)
		}
	}
	cancelAdmit()

	rctx, cancelRound := context.WithTimeout(ctx, 60*time.Second)
	defer cancelRound()

	out := make([]holEligSessionOut, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sub := fx.subs[i]
			ev1, err := holNextExecEvent(rctx, sub, protocol.EventExecutionStarted)
			if err != nil {
				out[i].err = fmt.Errorf("turn1 started: %w", err)
				return
			}
			out[i].start1Ms = ev1.CreatedMs
			evSucc1, err := holNextExecEvent(rctx, sub, protocol.EventExecutionSucceeded)
			if err != nil {
				out[i].err = fmt.Errorf("turn1 succeeded: %w", err)
				return
			}
			out[i].succ1Ms = evSucc1.CreatedMs
			if i == 0 {
				// Victim runs one turn per round so its own model work stays bounded.
				return
			}
			// Admit turn 2 only after turn 1's succeeded is durable so it is
			// guaranteed to run in a separate successor execution.
			if _, _, err := fx.store.AdmitPrompt(rctx, fx.sessions[i].ID,
				state.Prompt{Text: "successor prompt", Delivery: protocol.InboxDeliveryQueue},
				state.DefaultInboxLimit); err != nil {
				out[i].err = fmt.Errorf("successor AdmitPrompt: %w", err)
				return
			}
			fx.runtime.Wake(rctx, fx.sessions[i].ID, fx.sessions[i].WorkspaceID)
			ev2, err := holNextExecEvent(rctx, sub, protocol.EventExecutionStarted)
			if err != nil {
				out[i].err = fmt.Errorf("turn2 started: %w", err)
				return
			}
			out[i].start2Ms = ev2.CreatedMs
			evSucc2, err := holNextExecEvent(rctx, sub, protocol.EventExecutionSucceeded)
			if err != nil {
				out[i].err = fmt.Errorf("turn2 succeeded: %w", err)
				return
			}
			out[i].succ2Ms = evSucc2.CreatedMs
		}(i)
	}

	tRound0 := time.Now()
	wakeWallMs := make([]int64, n)
	for i, s := range fx.sessions {
		wStart := time.Now()
		wakeWallMs[i] = wStart.UnixMilli()
		fx.runtime.Wake(rctx, s.ID, s.WorkspaceID)
		fx.wakeCall[i] = float64(time.Since(wStart).Nanoseconds()) / 1e6
	}

	doneCh := make(chan struct{})
	go func() {
		wg.Wait()
		close(doneCh)
	}()
	select {
	case <-doneCh:
	case <-rctx.Done():
		return holEligRoundStats{}, fmt.Errorf("round timed out waiting for collectors: %w", rctx.Err())
	}
	totalMS := float64(time.Since(tRound0).Nanoseconds()) / 1e6

	for i := 0; i < n; i++ {
		if out[i].err != nil {
			return holEligRoundStats{}, fmt.Errorf("session[%d]: %w", i, out[i].err)
		}
	}
	for i := 1; i < n; i++ {
		w := float64(out[i].start1Ms - wakeWallMs[i])
		if w < 0 {
			w = 0
		}
		d := float64(out[i].start2Ms - out[i].succ1Ms)
		if d < 0 {
			d = 0
		}
		fx.wakeBuf[i-1] = w
		fx.doneSuccBuf[i-1] = d
	}
	fx.roundWall[0] = totalMS
	return holEligRoundStats{
		wakeMS:      fx.wakeBuf,
		doneSuccMS:  fx.doneSuccBuf,
		wakeCallMS:  fx.wakeCall,
		victimStart: out[0].start1Ms,
		victimWake:  wakeWallMs[0],
		totalMS:     totalMS,
	}, nil
}

func BenchmarkRuntimeSchedulingIsolation(b *testing.B) {
	type eligCell struct {
		name     string
		sessions int
		delay    time.Duration
	}
	eligCells := []eligCell{
		{name: "victim-elig/sessions=8/delay=0ms", sessions: 8, delay: 0},
		{name: "victim-elig/sessions=8/delay=50ms", sessions: 8, delay: 50 * time.Millisecond},
		{name: "victim-elig/sessions=8/delay=200ms", sessions: 8, delay: 200 * time.Millisecond},
		{name: "victim-elig/sessions=8/delay=1s", sessions: 8, delay: time.Second},
		// 3s stays well inside the 5s probe SQL timeout; see TestSchedulerFiveSecondStoreStallRecoversAfterTimeout for >=5s stalls.
		{name: "victim-elig/sessions=8/delay=3s", sessions: 8, delay: 3 * time.Second},
		{name: "victim-elig/sessions=32/delay=50ms", sessions: 32, delay: 50 * time.Millisecond},
		{name: "victim-elig/sessions=32/delay=200ms", sessions: 32, delay: 200 * time.Millisecond},
		{name: "victim-elig/sessions=32/delay=1s", sessions: 32, delay: time.Second},
	}
	for _, cell := range eligCells {
		cell := cell
		b.Run(cell.name, func(b *testing.B) {
			fx := buildHolEligFixture(b, cell.sessions, cell.delay)
			ctx := context.Background()

			n := b.N
			perRoundUnrel := cell.sessions - 1
			wakeSamples := make([]float64, 0, n*perRoundUnrel)
			doneSamples := make([]float64, 0, n*perRoundUnrel)
			roundSamples := make([]float64, 0, n)
			wakeCallSamples := make([]float64, 0, n*cell.sessions)
			victimSamples := make([]float64, 0, n)
			execs := 0

			delayed0 := fx.tap.delayed.Load()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				st, err := runHolEligRound(ctx, fx)
				if err != nil {
					b.Fatalf("round %d: %v", i, err)
				}
				wakeSamples = append(wakeSamples, st.wakeMS...)
				doneSamples = append(doneSamples, st.doneSuccMS...)
				roundSamples = append(roundSamples, st.totalMS)
				wakeCallSamples = append(wakeCallSamples, st.wakeCallMS...)
				vw := float64(st.victimStart - st.victimWake)
				if vw < 0 {
					vw = 0
				}
				victimSamples = append(victimSamples, vw)
				execs += 1 + 2*perRoundUnrel
			}
			b.StopTimer()
			delayedDelta := fx.tap.delayed.Load() - delayed0
			if cell.delay > 0 && delayedDelta < int64(b.N) {
				b.Fatalf("fault injection non-vacuity failed: delayed queries=%d over %d rounds (want >= %d)", delayedDelta, b.N, b.N)
			}
			if cell.delay == 0 && delayedDelta != 0 {
				b.Fatalf("zero-delay cell recorded %d delayed queries", delayedDelta)
			}

			// Verify exact per-session model call counts (no missing or duplicate actors).
			for i, s := range fx.sessions {
				want := 2
				if i == 0 {
					want = 1
				}
				if got := fx.model.callCount(s.ID); got != want*b.N {
					b.Fatalf("session[%d] model calls = %d, want exactly %d (no duplicate/missing turns)", i, got, want*b.N)
				}
			}

			w50, w95 := percentilePair(wakeSamples)
			d50, d95 := percentilePair(doneSamples)
			r50, r95 := percentilePair(roundSamples)
			c50, c95 := percentilePair(wakeCallSamples)
			v50, v95 := percentilePair(victimSamples)

			b.ReportMetric(w50, "wake_to_active_p50_ms")
			b.ReportMetric(w95, "wake_to_active_p95_ms")
			b.ReportMetric(d50, "done_to_successor_p50_ms")
			b.ReportMetric(d95, "done_to_successor_p95_ms")
			b.ReportMetric(c50, "wake_call_p50_ms")
			b.ReportMetric(c95, "wake_call_p95_ms")
			b.ReportMetric(v50, "victim_wake_to_active_p50_ms")
			b.ReportMetric(v95, "victim_wake_to_active_p95_ms")
			b.ReportMetric(r50, "round_wall_p50_ms")
			b.ReportMetric(r95, "round_wall_p95_ms")
			b.ReportMetric(float64(delayedDelta)/float64(b.N), "delayed_queries_per_round")
			if sec := b.Elapsed().Seconds(); sec > 0 {
				b.ReportMetric(float64(execs)/sec, "execs_per_s")
			}
		})
	}

	for _, d := range []struct {
		label string
		delay time.Duration
	}{
		{label: "0ms", delay: 0},
		{label: "50ms", delay: 50 * time.Millisecond},
		{label: "200ms", delay: 200 * time.Millisecond},
		{label: "1s", delay: time.Second},
		{label: "3s", delay: 3 * time.Second},
	} {
		d := d
		b.Run("interrupt-tree/children=3/delay="+d.label, func(b *testing.B) {
			fx := buildHolInterruptFixture(b, d.delay)
			ctx := context.Background()

			ackS := make([]float64, b.N)
			cancelS := make([]float64, b.N)
			termS := make([]float64, b.N)
			ackTermS := make([]float64, b.N)
			unrelS := make([]float64, b.N)

			b.StopTimer()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				prep, err := fx.prepare(ctx)
				if err != nil {
					b.Fatalf("interrupt prep %d: %v", i, err)
				}
				b.StartTimer()
				res, err := prep.measure(ctx)
				b.StopTimer()
				cerr := prep.cleanup()
				if err != nil {
					b.Fatalf("interrupt measure %d: %v", i, err)
				}
				if cerr != nil {
					b.Fatalf("interrupt cleanup %d: %v", i, cerr)
				}
				ackS[i] = res.ackMS
				cancelS[i] = res.cancelMS
				termS[i] = res.termMS
				ackTermS[i] = res.ackTermMS
				unrelS[i] = res.unrelMS
			}

			a50, a95 := percentilePair(ackS)
			c50, c95 := percentilePair(cancelS)
			t50, t95 := percentilePair(termS)
			at50, at95 := percentilePair(ackTermS)
			if d.delay > 0 && fx.delayedPerIter() < 1 {
				b.Fatalf("interrupt fault injection non-vacuity failed: delayedPerIter=%v, want >= 1", fx.delayedPerIter())
			}
			if d.delay == 0 && fx.delayedPerIter() != 0 {
				b.Fatalf("zero-delay interrupt cell delayed queries per iter = %v, want 0", fx.delayedPerIter())
			}
			u50, u95 := percentilePair(unrelS)

			b.ReportMetric(a50, "interrupt_ack_p50_ms")
			b.ReportMetric(a95, "interrupt_ack_p95_ms")
			b.ReportMetric(c50, "cancel_delivery_p50_ms")
			b.ReportMetric(c95, "cancel_delivery_p95_ms")
			b.ReportMetric(t50, "stop_to_terminal_p50_ms")
			b.ReportMetric(t95, "stop_to_terminal_p95_ms")
			b.ReportMetric(at50, "ack_to_terminal_p50_ms")
			b.ReportMetric(at95, "ack_to_terminal_p95_ms")
			b.ReportMetric(u50, "unrelated_wake_to_active_p50_ms")
			b.ReportMetric(u95, "unrelated_wake_to_active_p95_ms")
			b.ReportMetric(fx.delayedPerIter(), "delayed_queries_per_iter")
		})
	}
}

// --- Interrupt benchmark fixture ---

type holInterruptFixture struct {
	store        *state.Store
	ws           *state.Workspace
	runtime      *Runtime
	tap          *benchSQLTap
	model        *holModel
	delay        time.Duration
	delayedTotal atomic.Int64
	measuredIter atomic.Int64
}

func buildHolInterruptFixture(tb testing.TB, descDelay time.Duration) *holInterruptFixture {
	tb.Helper()
	tap := &benchSQLTap{}
	store, ws, _ := openIntBenchStore(tb, tb.TempDir(), tap)
	tb.Cleanup(func() { _ = store.Close() })

	tap.matchDelay = func(query string, _ []driver.NamedValue, isExec bool) bool {
		return !isExec && strings.Contains(query, "WITH RECURSIVE tree(id, depth)")
	}
	tap.delayNS.Store(int64(descDelay))

	model := newHolModel()
	runtime := holStartRuntime(tb, store, Options{Provider: model.provider()})
	return &holInterruptFixture{
		store: store, ws: ws, runtime: runtime, tap: tap, model: model,
		delay: descDelay,
	}
}

func (fx *holInterruptFixture) delayedPerIter() float64 {
	n := fx.measuredIter.Load()
	if n == 0 {
		return 0
	}
	return float64(fx.delayedTotal.Load()) / float64(n)
}

type holInterruptPrepared struct {
	fx            *holInterruptFixture
	target        *state.Session
	children      []*state.Session
	unrel         *state.Session
	subT          *state.Subscription
	subC1         *state.Subscription
	subU          *state.Subscription
	stT           *holHoldState
	stC1          *holHoldState
	delayedBefore int64
	measured      atomic.Bool
	uDoneObserved bool
	cleanupOnce   sync.Once
	cleanupErr    error
}

type holInterruptResult struct {
	ackMS     float64
	cancelMS  float64
	termMS    float64
	ackTermMS float64
	unrelMS   float64
}

func (fx *holInterruptFixture) prepare(ctx context.Context) (*holInterruptPrepared, error) {
	pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	p := &holInterruptPrepared{fx: fx}
	target, err := fx.store.CreateSession(pctx, fx.ws.ID, "interrupt-target")
	if err != nil {
		return nil, err
	}
	p.target = target

	c1, err := fx.store.CreateChildSession(pctx, target.ID, "running child", "")
	if err != nil {
		return nil, err
	}
	c2, err := fx.store.CreateChildSession(pctx, target.ID, "idle child 2", "")
	if err != nil {
		return nil, err
	}
	c3, err := fx.store.CreateChildSession(pctx, target.ID, "idle child 3", "")
	if err != nil {
		return nil, err
	}
	u, err := fx.store.CreateSession(pctx, fx.ws.ID, "unrelated interrupt probe")
	if err != nil {
		return nil, err
	}
	p.children = []*state.Session{c1, c2, c3}
	p.unrel = u

	p.subT = fx.store.SubscribeSession(target.ID)
	p.subC1 = fx.store.SubscribeSession(c1.ID)
	p.subU = fx.store.SubscribeSession(u.ID)
	p.stT = fx.model.hold(target.ID)
	p.stC1 = fx.model.hold(c1.ID)

	for _, s := range []*state.Session{p.target, c1, u} {
		if _, _, err := fx.store.AdmitPrompt(pctx, s.ID,
			state.Prompt{Text: "interrupt round item", Delivery: protocol.InboxDeliveryQueue},
			state.DefaultInboxLimit); err != nil {
			_ = p.cleanup()
			return nil, fmt.Errorf("AdmitPrompt %s: %w", s.ID, err)
		}
	}
	fx.runtime.Wake(pctx, target.ID, fx.ws.ID)
	fx.runtime.Wake(pctx, c1.ID, fx.ws.ID)
	// u intentionally NOT woken here: it is woken right after Interrupt starts.

	if err := holWaitChanErr(pctx, p.stT.entered, "target stream hold"); err != nil {
		_ = p.cleanup()
		return nil, err
	}
	if err := holWaitChanErr(pctx, p.stC1.entered, "child stream hold"); err != nil {
		_ = p.cleanup()
		return nil, err
	}
	return p, nil
}

func holWaitChanErr(ctx context.Context, ch <-chan struct{}, what string) error {
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("timed out waiting for %s: %w", what, ctx.Err())
	}
}

func (p *holInterruptPrepared) measure(ctx context.Context) (holInterruptResult, error) {
	fx := p.fx
	mctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	p.delayedBefore = fx.tap.delayed.Load()
	p.measured.Store(true)

	type termObs struct {
		at      time.Time
		created int64
	}
	termCh := make(chan termObs, 1)
	go func() {
		// Drain target events until interrupted (skipping started/step/message).
		for {
			ev, ok := p.subT.Recv(mctx)
			if !ok {
				return
			}
			if ev.Type == protocol.EventExecutionInterrupted {
				termCh <- termObs{at: time.Now(), created: ev.CreatedMs}
				return
			}
			if ev.Type == protocol.EventExecutionFailed {
				return
			}
		}
	}()

	type uObs struct {
		startAt time.Time
		err     error
	}
	uStartCh := make(chan uObs, 1)
	uDoneCh := make(chan error, 1)
	go func() {
		for {
			ev, ok := p.subU.Recv(mctx)
			if !ok {
				uStartCh <- uObs{err: fmt.Errorf("U subscription ended before start: %v", mctx.Err())}
				uDoneCh <- mctx.Err()
				return
			}
			if ev.Type == protocol.EventExecutionStarted {
				uStartCh <- uObs{startAt: time.Now()}
				break
			}
		}
		for {
			ev, ok := p.subU.Recv(mctx)
			if !ok {
				uDoneCh <- fmt.Errorf("U subscription ended before succeeded: %v", mctx.Err())
				return
			}
			if ev.Type == protocol.EventExecutionSucceeded {
				uDoneCh <- nil
				return
			}
		}
	}()

	type ackRes struct {
		open bool
		at   time.Time
	}
	ackCh := make(chan ackRes, 1)
	now := time.Now()
	t0 := now

	go func() {
		openB := fx.runtime.Interrupt(p.target.ID)
		ackCh <- ackRes{open: openB, at: time.Now()}
	}()

	uWakeT0 := time.Now()
	fx.runtime.Wake(mctx, p.unrel.ID, p.unrel.WorkspaceID)

	if err := holWaitChanErr(mctx, p.stT.cancelled, "target cancel delivery"); err != nil {
		return holInterruptResult{}, err
	}
	cancelAt := time.Now()

	var ack ackRes
	select {
	case ack = <-ackCh:
	case <-mctx.Done():
		return holInterruptResult{}, fmt.Errorf("timed out waiting for Interrupt ack: %w", mctx.Err())
	}
	if !ack.open {
		return holInterruptResult{}, fmt.Errorf("Interrupt reported target open=false, want true")
	}

	var uo uObs
	select {
	case uo = <-uStartCh:
	case <-mctx.Done():
		return holInterruptResult{}, fmt.Errorf("timed out waiting for unrelated session start: %w", mctx.Err())
	}
	if uo.err != nil {
		return holInterruptResult{}, uo.err
	}

	var to termObs
	select {
	case to = <-termCh:
	case <-mctx.Done():
		return holInterruptResult{}, fmt.Errorf("timed out waiting for target terminal event: %w", mctx.Err())
	}
	select {
	case uerr := <-uDoneCh:
		if uerr != nil {
			return holInterruptResult{}, fmt.Errorf("unrelated session completion: %w", uerr)
		}
		p.uDoneObserved = true
	case <-mctx.Done():
		return holInterruptResult{}, fmt.Errorf("timed out waiting for unrelated session completion: %w", mctx.Err())
	}

	ms := func(d time.Duration) float64 { return float64(d.Nanoseconds()) / 1e6 }
	return holInterruptResult{
		ackMS:     ms(ack.at.Sub(t0)),
		cancelMS:  ms(cancelAt.Sub(t0)),
		termMS:    ms(to.at.Sub(t0)),
		ackTermMS: ms(to.at.Sub(ack.at)),
		unrelMS:   ms(uo.startAt.Sub(uWakeT0)),
	}, nil
}

func (p *holInterruptPrepared) cleanup() error {
	p.cleanupOnce.Do(func() {
		p.cleanupErr = p.cleanupInner()
	})
	return p.cleanupErr
}

func (p *holInterruptPrepared) cleanupInner() error {
	fx := p.fx
	cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if p.measured.Load() {
		d := fx.tap.delayed.Load() - p.delayedBefore
		fx.delayedTotal.Add(d)
		fx.measuredIter.Add(1)
	}

	fx.model.releaseHold(p.target.ID)
	if len(p.children) > 0 {
		fx.model.releaseHold(p.children[0].ID)
	}
	if p.unrel != nil {
		fx.model.releaseHold(p.unrel.ID)
	}

	if fx.runtime.Active(p.target.ID) {
		fx.runtime.Interrupt(p.target.ID)
	}

	// C1's terminal event has not been consumed by measure: exactly one terminal
	// event for its in-flight execution is buffered or still arriving.
	if p.subC1 != nil && len(p.children) > 0 {
		c1 := p.children[0]
		if fx.runtime.Active(c1.ID) {
			fx.runtime.Interrupt(c1.ID)
		}
		for {
			ev, ok := p.subC1.Recv(cctx)
			if !ok {
				return fmt.Errorf("child C1 subscription ended before terminal: %v", cctx.Err())
			}
			if ev.Type == protocol.EventExecutionInterrupted || ev.Type == protocol.EventExecutionFailed ||
				ev.Type == protocol.EventExecutionSucceeded {
				break
			}
		}
	}

	// U's succeeded event was consumed by measure's collector only on the clean
	// success path (uDoneObserved); never wait for a second terminal event then.
	if p.subU != nil && p.unrel != nil && !p.uDoneObserved {
		if fx.runtime.Active(p.unrel.ID) {
			fx.runtime.Interrupt(p.unrel.ID)
		}
		for {
			ev, ok := p.subU.Recv(cctx)
			if !ok {
				break
			}
			if ev.Type == protocol.EventExecutionInterrupted || ev.Type == protocol.EventExecutionFailed ||
				ev.Type == protocol.EventExecutionSucceeded {
				break
			}
		}
	}

	if p.subT != nil {
		p.subT.Close()
	}
	if p.subC1 != nil {
		p.subC1.Close()
	}
	if p.subU != nil {
		p.subU.Close()
	}

	for _, s := range p.children {
		if err := fx.store.DeleteSession(cctx, s.ID); err != nil {
			return fmt.Errorf("DeleteSession %s: %w", s.ID, err)
		}
	}
	if p.unrel != nil {
		if err := fx.store.DeleteSession(cctx, p.unrel.ID); err != nil {
			return fmt.Errorf("DeleteSession %s: %w", p.unrel.ID, err)
		}
	}
	if p.target != nil {
		if err := fx.store.DeleteSession(cctx, p.target.ID); err != nil {
			return fmt.Errorf("DeleteSession target %s: %w", p.target.ID, err)
		}
	}
	return nil
}

// TestSchedulingIsolationBenchmarkFixtureContract runs the exact benchmark
// builders and measurement helpers under make check (-race) so fixtures cannot
// silently test an empty tree, an uninjected fault, or duplicate executions.
// Performance thresholds are intentionally NOT asserted here (baseline passes).
func TestSchedulingIsolationBenchmarkFixtureContract(t *testing.T) {
	t.Parallel()

	t.Run("victim-elig round plumbing and fault count", func(t *testing.T) {
		t.Parallel()
		fx := buildHolEligFixture(t, 4, 5*time.Millisecond)
		st, err := runHolEligRound(context.Background(), fx)
		if err != nil {
			t.Fatalf("runHolEligRound: %v", err)
		}
		if len(st.wakeMS) != 3 || len(st.doneSuccMS) != 3 {
			t.Fatalf("unrelated sample lengths = %d/%d, want 3/3", len(st.wakeMS), len(st.doneSuccMS))
		}
		if fx.tap.delayed.Load() < 1 {
			t.Fatal("victim-elig delay=5ms did not delay any eligibility probe")
		}
		if got := fx.model.callCount(fx.sessions[0].ID); got != 1 {
			t.Fatalf("victim calls = %d, want 1", got)
		}
		for i := 1; i < 4; i++ {
			if got := fx.model.callCount(fx.sessions[i].ID); got != 2 {
				t.Fatalf("unrelated[%d] calls = %d, want 2", i, got)
			}
		}
	})

	t.Run("interrupt-tree non-empty tree, cancel, ack, terminal", func(t *testing.T) {
		t.Parallel()
		for _, delay := range []time.Duration{0, 3 * time.Millisecond} {
			fx := buildHolInterruptFixture(t, delay)
			// Two iterations prove per-iteration state resets cleanly.
			for iter := 0; iter < 2; iter++ {
				prep, err := fx.prepare(context.Background())
				if err != nil {
					t.Fatalf("prepare iter %d: %v", iter, err)
				}
				descInFlight, err := fx.store.DescendantSessionIDs(context.Background(), prep.target.ID)
				if err != nil || len(descInFlight) != 3 {
					t.Fatalf("in-flight descendant count = %d (err=%v), want exactly 3 real children", len(descInFlight), err)
				}
				res, err := prep.measure(context.Background())
				if err != nil {
					_ = prep.cleanup()
					t.Fatalf("measure iter %d: %v", iter, err)
				}
				if err := prep.cleanup(); err != nil {
					t.Fatalf("cleanup iter %d: %v", iter, err)
				}
				if res.cancelMS < 0 || res.ackMS < 0 || res.termMS < 0 || res.unrelMS < 0 {
					t.Fatalf("negative primary durations: %+v", res)
				}
			}
			if delay > 0 {
				if got := fx.delayedPerIter(); got < 1 {
					t.Fatalf("delay=3ms interrupt fixture delayedPerIter = %v, want >= 1", got)
				}
			} else if got := fx.delayedPerIter(); got != 0 {
				t.Fatalf("delay=0 interrupt fixture delayedPerIter = %v, want 0", got)
			}
		}
	})
}
