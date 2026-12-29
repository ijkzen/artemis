package agent

import (
	"container/list"
	"context"
	"errors"
	"io"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/telemetry"
)

// Provider admission (Phase 3 P1-4, ADR-0036).
//
// `limits.executionsProvider` caps concurrent PHYSICAL model stream attempts
// per provider for STRICT (delegated: subagent, automation, headless) work.
// Interactive root user turns (and their session sidecars outside a turn) use
// ZCode-style observer admission: never queued and never blocked by cap or
// cooldown before opening the first request, but ALWAYS counted in bucket
// inFlight, feeding 429/cooldown signals into the shared bucket, and their
// retries respect the shared Retry-After cooldown. See ADR-0036 for the full
// contract and reference citations.

const (
	// DefaultExecutionsProvider matches config.Limits.ExecutionsProvider default
	// and ZCode's floor D=4.
	DefaultExecutionsProvider = 4

	// subagentPoolRunPrefix groups all fan-out children of one parent session
	// into a single FIFO fairness queue within the shared provider bucket
	// (mirrors ZCode SESSION_SUBAGENTS_RUN_PREFIX + parentSessionId).
	subagentPoolRunPrefix = "\x00subagents:"
	observerRunID         = "\x00observer"

	admissionDecreaseFactor         = 0.75
	admissionIncreaseStep           = 1
	admissionIncreaseAfterSuccesses = 4
	admissionConcurrencyFloor       = 1
	admissionIdleReset              = 300 * time.Second
)

var errProviderAdmissionClosed = errors.New("agent: provider admission closed")

type admissionSettleSignal uint8

const (
	admitSettleSucceeded admissionSettleSignal = iota
	admitSettleThrottled
	admitSettleTransient
	admitSettleEnded
)

type admissionClass uint8

const (
	admissionObserver admissionClass = iota
	admissionStrict
)

// requestKindIndex maps the four hook.SessionRequestKind values to stable
// slots 0..3 for fixed-size per-kind accounting (no per-attempt map writes).
func requestKindIndex(kind string) int {
	switch kind {
	case "primary":
		return 0
	case "compaction":
		return 1
	case "title":
		return 2
	case "generate":
		return 3
	default:
		return 0
	}
}

// turnAdmissionMeta carries per-turn provider admission and tree budget
// context so providerStream never needs per-attempt SQL lookups.
type turnAdmissionMeta struct {
	class   admissionClass
	runID   string
	wsID    string
	wsLimit int
	budget  *treeBudget
}

type turnAdmissionMetaContextKey struct{}

func withTurnAdmissionMeta(ctx context.Context, m *turnAdmissionMeta) context.Context {
	return context.WithValue(ctx, turnAdmissionMetaContextKey{}, m)
}

func turnAdmissionMetaFromContext(ctx context.Context) *turnAdmissionMeta {
	if m, ok := ctx.Value(turnAdmissionMetaContextKey{}).(*turnAdmissionMeta); ok {
		return m
	}
	return nil
}

type providerBucket struct {
	providerID string
	initial    int
	// growthLimit equals initial so effective cap NEVER exceeds the configured
	// executionsProvider ceiling (ADR-0036; differs deliberately from ZCode's
	// 2*D growth ceiling which would break Artemis's hard-cap invariant).
	growthLimit int
	cap         int
	epoch       uint64

	inFlight       int // all un-settled admitted attempts (strict + observer)
	strictInFlight int // un-settled strict attempts only
	maxStrict      int // lifetime high-water of strictInFlight on this bucket
	maxTotal       int // lifetime high-water of inFlight on this bucket
	wsStrict       map[string]int
	activeByKind   [4]int

	waiters         int // total queued waiters (sum of queue lengths)
	queues          map[string]*list.List
	runOrder        []string // non-empty runIDs in first-enqueue order (ZCode Map key order)
	lastGrantedRun  string
	lastRequestAt   time.Time
	hasLastRequest  bool
	cooldownUntil   time.Time
	successStreak   int
	lastGood        int // 0 = unset
	lastBad         int // 0 = unset
	lastThrottledAt time.Time
	hasThrottled    bool

	timer           *time.Timer
	timerGen        uint64
	timerArmedUntil time.Time

	admittedTotal     uint64
	queuedTotal       uint64
	queueAbortedTotal uint64
	succeededTotal    uint64
	throttledTotal    uint64
	transientTotal    uint64
	endedTotal        uint64
}

func (b *providerBucket) idleResetLocked(now time.Time) {
	if !b.hasLastRequest || b.inFlight != 0 || now.Sub(b.lastRequestAt) < admissionIdleReset {
		return
	}
	if b.cap == b.initial && b.successStreak == 0 && b.cooldownUntil.IsZero() &&
		b.lastGood == 0 && b.lastBad == 0 && !b.hasThrottled {
		return
	}
	b.cap = b.initial
	b.successStreak = 0
	b.cooldownUntil = time.Time{}
	b.lastGood = 0
	b.lastBad = 0
	b.lastThrottledAt = time.Time{}
	b.hasThrottled = false
	b.epoch++
}

func (b *providerBucket) canAdmitBucketLocked(now time.Time) bool {
	return b.inFlight < b.cap && !now.Before(b.cooldownUntil)
}

// admissionTicket tracks one admitted physical model attempt. settle is
// exactly-once via sync.Once (mirrors ZCode mintTicket's settled flag).
type admissionTicket struct {
	limiter *providerLimiter
	b       *providerBucket
	wsID    string // strict workspace sub-cap key ("" for observer)
	strict  bool
	epoch   uint64
	kind    string
	kindIdx int
	once    sync.Once
}

func (t *admissionTicket) settle(sig admissionSettleSignal, retryAfter time.Duration) {
	t.once.Do(func() {
		if t == nil {
			return
		}
		g := t.limiter
		now := g.now()
		g.mu.Lock()
		b := t.b
		b.idleResetLocked(now)
		if b.inFlight > 0 {
			b.inFlight--
		}
		if b.activeByKind[t.kindIdx] > 0 {
			b.activeByKind[t.kindIdx]--
		}
		if t.strict {
			if b.strictInFlight > 0 {
				b.strictInFlight--
			}
			if n := b.wsStrict[t.wsID]; n <= 1 {
				delete(b.wsStrict, t.wsID)
			} else {
				b.wsStrict[t.wsID] = n - 1
			}
		}

		label := ""
		switch sig {
		case admitSettleSucceeded:
			label = "succeeded"
			b.succeededTotal++
			if !g.disableAIMD && t.epoch == b.epoch {
				b.successStreak++
				if b.successStreak >= admissionIncreaseAfterSuccesses {
					if b.lastGood == 0 || b.cap > b.lastGood {
						b.lastGood = b.cap
					}
					if b.waiters > 0 && b.cap < b.growthLimit {
						b.cap = min(b.growthLimit, b.cap+admissionIncreaseStep)
						b.successStreak = 0
					}
				}
			}
		case admitSettleThrottled:
			label = "throttled"
			b.throttledTotal++
			b.successStreak = 0
			if !g.disableCooldown {
				b.lastThrottledAt = now
				b.hasThrottled = true
				if retryAfter > 0 {
					capped := min(retryAfter, maxRetryAfterHonored)
					if until := now.Add(capped); until.After(b.cooldownUntil) {
						b.cooldownUntil = until
					}
				}
			}
			if !g.disableAIMD && t.epoch == b.epoch {
				if b.lastGood != 0 && b.cap > b.lastGood {
					b.lastBad = b.cap
					b.cap = b.lastGood
				} else {
					b.lastBad = b.cap
					b.cap = max(admissionConcurrencyFloor, int(math.Floor(float64(b.cap)*admissionDecreaseFactor)))
					b.lastGood = 0
				}
				// Epoch advances even when cap is already at floor so one batch of
				// concurrent 429s triggers at most one cap verdict per epoch.
				b.epoch++
			}
		case admitSettleTransient:
			label = "failed_transient"
			b.transientTotal++
			b.successStreak = 0
		case admitSettleEnded:
			label = "ended"
			b.endedTotal++
		}

		g.drainBucketLocked(b, now)
		g.mu.Unlock()

		g.rec.AddProviderAdmissionAttempt(t.kind, label)
	})
}

type admissionWaiter struct {
	runID   string
	wsID    string
	wsLimit int
	kind    string
	kindIdx int

	ready   chan struct{}
	elem    *list.Element
	granted bool // all fields below guarded by g.mu
	ticket  *admissionTicket
	err     error
}

type providerLimiter struct {
	mu       sync.Mutex
	capLimit int
	buckets  map[string]*providerBucket
	rec      *telemetry.Recorder
	closed   bool

	// Ablation flags (set only by unexported Options test/bench knobs):
	disableAIMD     bool
	disableCooldown bool

	// nowFunc is an optional test clock for deterministic controller tests.
	nowFunc func() time.Time
	// onQueueWait (optional, unexported; tests/benchmarks only) observes exact
	// strict queue wait durations outside g.mu. Nil in production: zero cost.
	onQueueWait func(d time.Duration, granted bool)
}

func newProviderLimiter(capLimit int, rec *telemetry.Recorder) *providerLimiter {
	if capLimit <= 0 {
		capLimit = DefaultExecutionsProvider
	}
	return &providerLimiter{
		capLimit: capLimit,
		buckets:  make(map[string]*providerBucket),
		rec:      rec,
	}
}

func (g *providerLimiter) now() time.Time {
	if g.nowFunc != nil {
		return g.nowFunc()
	}
	return time.Now()
}

func (g *providerLimiter) bucketLocked(providerID string) *providerBucket {
	b := g.buckets[providerID]
	if b == nil {
		n := g.capLimit
		b = &providerBucket{
			providerID:  providerID,
			initial:     n,
			growthLimit: n, // hard ceiling N: never grow above configured limit
			cap:         n,
			wsStrict:    make(map[string]int),
			queues:      make(map[string]*list.List),
		}
		g.buckets[providerID] = b
	}
	return b
}

// grantLocked books a permit on bucket b. Caller holds g.mu.
func (g *providerLimiter) grantLocked(b *providerBucket, runID, wsID, kind string, kindIdx int, strict bool, now time.Time) *admissionTicket {
	b.idleResetLocked(now)
	b.lastRequestAt = now
	b.hasLastRequest = true
	b.inFlight++
	if b.inFlight > b.maxTotal {
		b.maxTotal = b.inFlight
	}
	b.activeByKind[kindIdx]++
	if strict {
		b.strictInFlight++
		if b.strictInFlight > b.maxStrict {
			b.maxStrict = b.strictInFlight
		}
		b.wsStrict[wsID]++
	}
	b.admittedTotal++
	b.lastGrantedRun = runID
	return &admissionTicket{
		limiter: g,
		b:       b,
		wsID:    wsID,
		strict:  strict,
		epoch:   b.epoch,
		kind:    kind,
		kindIdx: kindIdx,
	}
}

// queueHasRunnableFrontLocked reports whether at least one non-empty queue has
// a head waiter whose workspace strict sub-cap has room.
func (b *providerBucket) queueHasRunnableFrontLocked() bool {
	for _, r := range b.runOrder {
		q := b.queues[r]
		if q == nil || q.Len() == 0 {
			continue
		}
		w := q.Front().Value.(*admissionWaiter)
		if w.wsLimit <= 0 || b.wsStrict[w.wsID] < w.wsLimit {
			return true
		}
	}
	return false
}

func (g *providerLimiter) armCooldownTimerLocked(b *providerBucket, now time.Time) {
	// Timer is needed only while waiters exist, cooldown is still in the future,
	// and at least one queue could run once cooldown expires (i.e. it is not
	// merely blocked by its own per-workspace sub-cap).
	needTimer := b.waiters > 0 && now.Before(b.cooldownUntil) && b.inFlight < b.cap && b.queueHasRunnableFrontLocked()
	if !needTimer {
		if b.timer != nil {
			b.timer.Stop()
			b.timer = nil
		}
		b.timerArmedUntil = time.Time{}
		b.timerGen++
		return
	}
	if b.timer != nil && b.timerArmedUntil.Equal(b.cooldownUntil) {
		return
	}
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	b.timerGen++
	gen := b.timerGen
	d := max(time.Millisecond, b.cooldownUntil.Sub(now))
	b.timerArmedUntil = b.cooldownUntil
	b.timer = time.AfterFunc(d, func() { g.fireCooldownTimer(b, gen) })
}

func (g *providerLimiter) fireCooldownTimer(b *providerBucket, gen uint64) {
	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed || b.timerGen != gen {
		return
	}
	b.timer = nil
	b.timerArmedUntil = time.Time{}
	g.drainBucketLocked(b, now)
}

func removeRunOrder(b *providerBucket, runID string) {
	for i, r := range b.runOrder {
		if r == runID {
			b.runOrder = append(b.runOrder[:i], b.runOrder[i+1:]...)
			return
		}
	}
}

// drainBucketLocked admits as many queued strict waiters as capacity, cooldown,
// and per-workspace sub-caps allow, rotating round-robin across runID queues.
// Caller holds g.mu. Closes ready channels (non-blocking) under g.mu.
func (g *providerLimiter) drainBucketLocked(b *providerBucket, now time.Time) {
	if g.closed {
		g.armCooldownTimerLocked(b, now)
		return
	}
	for {
		b.idleResetLocked(now)
		if !b.canAdmitBucketLocked(now) {
			break
		}
		// Round-robin over runOrder starting after lastGrantedRun (ZCode
		// nextRunWithWaiters on Map key insertion order). Skip queues whose
		// head is held by a per-workspace sub-cap so other workspaces proceed.
		lastIdx := -1
		if b.lastGrantedRun != "" {
			for i, r := range b.runOrder {
				if r == b.lastGrantedRun {
					lastIdx = i
					break
				}
			}
		}
		n := len(b.runOrder)
		var chosen *list.List
		var chosenRun string
		for step := 1; step <= n; step++ {
			pos := (lastIdx + step) % n
			r := b.runOrder[pos]
			q := b.queues[r]
			if q == nil || q.Len() == 0 {
				continue
			}
			w := q.Front().Value.(*admissionWaiter)
			if w.wsLimit > 0 && b.wsStrict[w.wsID] >= w.wsLimit {
				continue
			}
			chosen = q
			chosenRun = r
			break
		}
		if chosen == nil {
			break
		}
		front := chosen.Front()
		w := front.Value.(*admissionWaiter)
		chosen.Remove(front)
		w.elem = nil
		if chosen.Len() == 0 {
			delete(b.queues, chosenRun)
			removeRunOrder(b, chosenRun)
		}
		b.waiters--

		t := g.grantLocked(b, chosenRun, w.wsID, w.kind, w.kindIdx, true, now)
		w.granted = true
		w.ticket = t
		close(w.ready)
	}
	g.armCooldownTimerLocked(b, now)
}

func (g *providerLimiter) canStrictAdmitNowLocked(b *providerBucket, wsID string, wsLimit int, now time.Time) bool {
	if !b.canAdmitBucketLocked(now) {
		return false
	}
	if wsLimit > 0 && b.wsStrict[wsID] >= wsLimit {
		return false
	}
	return true
}

// acquireObserver grants immediately for interactive root turns (and their
// session sidecars): never queues, never checks cooldown before first send, but
// counts in bucket inFlight and feeds controller signals on settle.
func (g *providerLimiter) acquireObserver(providerID, kind string) (*admissionTicket, error) {
	now := g.now()
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return nil, errProviderAdmissionClosed
	}
	b := g.bucketLocked(providerID)
	t := g.grantLocked(b, observerRunID, "", kind, requestKindIndex(kind), false, now)
	g.mu.Unlock()
	return t, nil
}

// acquireStrict acquires a strict slot with fair round-robin FIFO queueing
// across runIDs. Honors ctx cancellation with O(1) list removal and zero slot
// leaks (a grant racing with cancel is immediately released as ended).
func (g *providerLimiter) acquireStrict(ctx context.Context, providerID, runID, wsID, kind string, wsLimit int) (*admissionTicket, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if wsLimit <= 0 || wsLimit > g.capLimit {
		wsLimit = g.capLimit
	}
	enqueueStart := time.Now()
	kindIdx := requestKindIndex(kind)
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return nil, errProviderAdmissionClosed
	}
	b := g.bucketLocked(providerID)
	now := g.now()
	b.idleResetLocked(now)
	if b.waiters == 0 && g.canStrictAdmitNowLocked(b, wsID, wsLimit, now) {
		t := g.grantLocked(b, runID, wsID, kind, kindIdx, true, now)
		g.mu.Unlock()
		return t, nil
	}

	w := &admissionWaiter{
		runID: runID, wsID: wsID, wsLimit: wsLimit, kind: kind, kindIdx: kindIdx,
		ready: make(chan struct{}),
	}
	q := b.queues[runID]
	if q == nil {
		q = list.New()
		b.queues[runID] = q
		b.runOrder = append(b.runOrder, runID)
	}
	w.elem = q.PushBack(w)
	b.waiters++
	b.queuedTotal++
	g.drainBucketLocked(b, now)
	if w.granted {
		t := w.ticket
		g.mu.Unlock()
		waited := time.Since(enqueueStart)
		g.rec.ObserveProviderAdmissionWait("granted", waited)
		g.emitQueueWaitHook(waited, true)
		return t, nil
	}
	g.mu.Unlock()

	select {
	case <-w.ready:
		g.mu.Lock()
		t, err := w.ticket, w.err
		g.mu.Unlock()
		if err != nil {
			return nil, err
		}
		waited := time.Since(enqueueStart)
		g.rec.ObserveProviderAdmissionWait("granted", waited)
		g.emitQueueWaitHook(waited, true)
		return t, nil
	case <-ctx.Done():
		g.mu.Lock()
		if w.granted {
			t := w.ticket
			g.mu.Unlock()
			// Ticket was already granted concurrently with cancellation:
			// release its permit immediately so the slot is never leaked.
			t.settle(admitSettleEnded, 0)
			return nil, ctx.Err()
		}
		if w.elem != nil {
			if queue := b.queues[w.runID]; queue != nil {
				queue.Remove(w.elem)
				if queue.Len() == 0 {
					delete(b.queues, w.runID)
					removeRunOrder(b, w.runID)
				}
			}
			w.elem = nil
			if b.waiters > 0 {
				b.waiters--
			}
		}
		b.queueAbortedTotal++
		g.armCooldownTimerLocked(b, g.now())
		g.mu.Unlock()

		waited := time.Since(enqueueStart)
		g.rec.ObserveProviderAdmissionWait("aborted", waited)
		g.emitQueueWaitHook(waited, false)
		return nil, ctx.Err()
	}
}

func (g *providerLimiter) emitQueueWaitHook(d time.Duration, granted bool) {
	if g.onQueueWait != nil {
		g.onQueueWait(d, granted)
	}
}

// retryCooldownRemaining returns max(0, cooldownUntil - now) for providerID.
// Read-only: does not create buckets or run idle reset (ZCode retryCooldownMs).
func (g *providerLimiter) retryCooldownRemaining(providerID string) time.Duration {
	if g == nil || g.disableCooldown {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	b := g.buckets[providerID]
	if b == nil || b.cooldownUntil.IsZero() {
		return 0
	}
	rem := b.cooldownUntil.Sub(g.now())
	if rem < 0 {
		return 0
	}
	return rem
}

// close stops all cooldown timers and fails all queued waiters so Shutdown
// never hangs behind a cooldown or queued provider admission.
func (g *providerLimiter) close() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return
	}
	g.closed = true
	for _, b := range g.buckets {
		if b.timer != nil {
			b.timer.Stop()
			b.timer = nil
		}
		b.timerGen++
		for runID, q := range b.queues {
			for e := q.Front(); e != nil; e = e.Next() {
				w := e.Value.(*admissionWaiter)
				w.err = errProviderAdmissionClosed
				close(w.ready)
			}
			delete(b.queues, runID)
		}
		b.runOrder = nil
		b.waiters = 0
	}
}

// classifyAdmissionError maps a stream/Next error to the ticket settle signal
// (ZCode mintTicket event mapping + ADR-0036 quota/cancel guard):
//   - caller context cancelled -> ended (user stop is not a provider signal)
//   - CodeRateLimited (NOT CodeQuota even on HTTP 429) -> throttled (+RetryAfter
//     cooldown; without RetryAfter no cooldown timer, only AIMD decrease)
//   - other Retryable provider errors / context deadline -> failed_transient
//   - non-retryable errors / quota_exceeded / io.EOF / unknown -> ended
func classifyAdmissionError(err error, ctxErr error) (admissionSettleSignal, time.Duration) {
	if err == nil {
		return admitSettleSucceeded, 0
	}
	if errors.Is(ctxErr, context.Canceled) || errors.Is(err, context.Canceled) {
		return admitSettleEnded, 0
	}
	if errors.Is(ctxErr, context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return admitSettleTransient, 0
	}
	if errors.Is(err, io.EOF) {
		return admitSettleEnded, 0
	}
	var pe *provider.Error
	if errors.As(err, &pe) && pe != nil {
		if pe.Code == provider.CodeRateLimited {
			return admitSettleThrottled, max(time.Duration(0), pe.RetryAfter)
		}
		if pe.Retryable {
			return admitSettleTransient, 0
		}
		return admitSettleEnded, 0
	}
	return admitSettleEnded, 0
}

// governedStream wraps a provider.Stream so the permit is held for the physical
// model stream lifetime only (never during tool execution or backoff sleep),
// released at the earliest of Finish / Next error / Close, and charges the
// stream's final cumulative Usage snapshot to its tree budget once.
type governedStream struct {
	inner     provider.Stream
	ticket    *admissionTicket
	baseCtx   context.Context
	workspace string
	model     string
	kind      string
	budget    *treeBudget

	// Single-goroutine fields: provider.Stream Next is called by one reader
	// goroutine; Close may also be called by that reader's defer (same
	// goroutine after Next returns) — closeOnce guards inner.Close regardless.
	lastUsage  *provider.Usage
	closeOnce  sync.Once
	closeErr   error
	settleOnce sync.Once
}

func newGovernedStream(inner provider.Stream, t *admissionTicket, baseCtx context.Context, workspace, model, kind string, budget *treeBudget) *governedStream {
	return &governedStream{
		inner: inner, ticket: t, baseCtx: baseCtx, workspace: workspace, model: model, kind: kind, budget: budget,
	}
}

func (s *governedStream) closeInner() {
	s.closeOnce.Do(func() {
		s.closeErr = s.inner.Close()
	})
}

// chargeBudgetOnce folds the final Usage snapshot into budget (if attached)
// exactly once and trips token/cost dimensions if they crossed their limit.
func (s *governedStream) chargeBudgetOnce() {
	if s.budget == nil || s.lastUsage == nil {
		return
	}
	u := s.lastUsage
	s.lastUsage = nil // prevent second fold even before settleOnce if logic changes
	// Normalize through the exact same runtime normalizer used for durable
	// message.completed usage so budget tokens/cost equal ledger totals.
	norm := s.budget.rt.normalizeUsage(s.baseCtx, s.workspace, s.model, u)
	s.budget.recordUsage(s.kind, norm)
}

func (s *governedStream) finish(sig admissionSettleSignal, retryAfter time.Duration) {
	s.settleOnce.Do(func() {
		s.chargeBudgetOnce()
		if s.ticket != nil {
			s.ticket.settle(sig, retryAfter)
		}
	})
}

func (s *governedStream) budgetFailure(reason string) error {
	s.closeInner()
	s.finish(admitSettleEnded, 0)
	return s.budget.newTurnFailure(reason)
}

// Next checks budget before reading, bounds inner read by remaining wall-clock
// budget when set, and releases the permit as soon as the physical stream
// reaches Finish or an error.
func (s *governedStream) Next(ctx context.Context) (provider.Event, error) {
	// Budget pre-check never masks caller cancellation: user stop wins.
	if s.budget != nil && ctx.Err() == nil {
		if reason := s.budget.exceededReason(time.Now()); reason != "" {
			return nil, s.budgetFailure(reason)
		}
	}

	nextCtx := ctx
	var cancel context.CancelFunc
	if s.budget != nil && s.budget.limits.MaxWallClock > 0 {
		rem := time.Until(s.budget.deadline)
		if rem <= 0 && ctx.Err() == nil {
			return nil, s.budgetFailure("wall_clock")
		}
		if rem > 0 {
			nextCtx, cancel = context.WithTimeout(ctx, rem)
		}
	}
	event, err := s.inner.Next(nextCtx)
	if cancel != nil {
		cancel()
	}
	if u, ok := event.(*provider.Usage); ok && u != nil {
		copied := *u
		s.lastUsage = &copied
	}

	// Check budget AFTER inner Next too so a budget deadline hit during a
	// silent read (or usage crossing before Finish) is reported explicitly.
	if s.budget != nil && ctx.Err() == nil {
		if reason := s.budget.exceededReason(time.Now()); reason != "" {
			return nil, s.budgetFailure(reason)
		}
	}

	if err != nil {
		sig, ra := classifyAdmissionError(err, ctx.Err())
		s.finish(sig, ra)
		return event, err
	}
	if _, ok := event.(*provider.Finish); ok {
		// Model generation complete: release attempt permit immediately (before
		// tool execution and before backoff/turn settlement) and charge usage.
		s.finish(admitSettleSucceeded, 0)
	}
	return event, nil
}

func (s *governedStream) Close() error {
	s.closeInner()
	s.finish(admitSettleEnded, 0)
	return s.closeErr
}

// ProviderBucketEnvelope is one provider's current admission/envelope view.
type ProviderBucketEnvelope struct {
	ProviderID                string
	InitialCap                int
	EffectiveCap              int
	InFlightTotal             int
	InFlightStrict            int
	ActivePrimary             int
	ActiveCompaction          int
	ActiveTitle               int
	ActiveGenerate            int
	Queued                    int
	CooldownRemainingMs       int64
	MaxStrictInFlight         int
	MaxInFlightTotal          int
	AdmittedTotal             uint64
	QueuedTotal               uint64
	QueueAbortedTotal         uint64
	SucceededTotal            uint64
	ThrottledTotal            uint64
	TransientFailedTotal      uint64
	EndedTotal                uint64
	StrictInFlightByWorkspace map[string]int
}

func (b *providerBucket) envelopeSnapshot(now time.Time) ProviderBucketEnvelope {
	ws := make(map[string]int, len(b.wsStrict))
	for k, v := range b.wsStrict {
		ws[k] = v
	}
	rem := int64(0)
	if !b.cooldownUntil.IsZero() {
		if d := b.cooldownUntil.Sub(now); d > 0 {
			rem = d.Milliseconds()
			if rem == 0 {
				rem = 1
			}
		}
	}
	return ProviderBucketEnvelope{
		ProviderID:                b.providerID,
		InitialCap:                b.initial,
		EffectiveCap:              b.cap,
		InFlightTotal:             b.inFlight,
		InFlightStrict:            b.strictInFlight,
		ActivePrimary:             b.activeByKind[0],
		ActiveCompaction:          b.activeByKind[1],
		ActiveTitle:               b.activeByKind[2],
		ActiveGenerate:            b.activeByKind[3],
		Queued:                    b.waiters,
		CooldownRemainingMs:       rem,
		MaxStrictInFlight:         b.maxStrict,
		MaxInFlightTotal:          b.maxTotal,
		AdmittedTotal:             b.admittedTotal,
		QueuedTotal:               b.queuedTotal,
		QueueAbortedTotal:         b.queueAbortedTotal,
		SucceededTotal:            b.succeededTotal,
		ThrottledTotal:            b.throttledTotal,
		TransientFailedTotal:      b.transientTotal,
		EndedTotal:                b.endedTotal,
		StrictInFlightByWorkspace: ws,
	}
}

func (g *providerLimiter) snapshot() []ProviderBucketEnvelope {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	out := make([]ProviderBucketEnvelope, 0, len(g.buckets))
	now := g.now()
	for _, b := range g.buckets {
		out = append(out, b.envelopeSnapshot(now))
	}
	g.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ProviderID < out[j].ProviderID })
	return out
}
