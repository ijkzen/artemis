package clientkit

import (
	"context"
	"math/rand/v2"
	"time"
)

// Default reconnect schedule: 500 ms growing by 1.5x with jitter, capped at
// 30 seconds.
const (
	DefaultBackoffBase time.Duration = 500 * time.Millisecond
	DefaultBackoffMax  time.Duration = 30 * time.Second
	DefaultBackoffStep               = 1.5
)

// SleepFor waits for d unless ctx ends first. It reports whether d elapsed.
// Callers that reconnect on a schedule use it so cancellation is always
// honored, including for the zero delay.
func SleepFor(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// Backoff is the reconnect schedule: an exponential delay with jitter. Each
// delay is between half and all of the exponential value for the attempt, so
// clients that drop together do not reconnect in lockstep, and no delay is
// shorter than half the schedule.
type Backoff struct {
	base    time.Duration
	max     time.Duration
	attempt int
	cut     chan struct{}
}

// NewBackoff returns a schedule that starts at base and never exceeds max.
func NewBackoff(base, max time.Duration) *Backoff {
	return &Backoff{
		base: base,
		max:  max,
		cut:  make(chan struct{}, 1),
	}
}

// Next returns the delay before the next attempt and advances the schedule.
func (b *Backoff) Next() time.Duration {
	delay := min(b.max, b.exponential())
	if delay <= 0 {
		return 0
	}
	// Equal jitter: half the delay is certain, half is spread.
	return delay/2 + time.Duration(rand.Float64()*float64(delay/2))
}

// NextAfter returns the next delay, never shorter than retryAfter. When
// retryAfter dominates the jittered schedule it still spreads the wait by
// up to a fifth (never below retryAfter), so clients rate limited together
// do not all wake on one exact Retry-After tick.
func (b *Backoff) NextAfter(retryAfter time.Duration) time.Duration {
	delay := b.Next()
	if retryAfter > delay {
		spread := retryAfter / 5
		if spread <= 0 {
			return retryAfter
		}
		return retryAfter + time.Duration(rand.Float64()*float64(spread))
	}
	return delay
}

// exponential is the unjittered delay for the current attempt.
func (b *Backoff) exponential() time.Duration {
	value := float64(b.base)
	for range b.attempt {
		value *= DefaultBackoffStep
		if value >= float64(b.max) {
			return b.max
		}
	}
	b.attempt++
	return time.Duration(value)
}

// Reset returns the schedule to its first delay.
func (b *Backoff) Reset() {
	b.attempt = 0
}

// Base is the first delay of the schedule.
func (b *Backoff) Base() time.Duration {
	return b.base
}

// Cut wakes a Wait this schedule started. It never blocks and is safe to call
// from any goroutine. A cut with no wait in flight does nothing: the signal
// cannot fire before its time, so a stray cut never fast-forwards a later
// reconnect.
func (b *Backoff) Cut() {
	if b == nil || b.cut == nil {
		return
	}
	select {
	case b.cut <- struct{}{}:
	default:
	}
}

// Wait sleeps d unless ctx ends or the schedule is cut, and reports whether d
// elapsed. A cut ends the wait at once, reporting false while ctx is still
// alive, so the caller knows to retry now rather than to give up. Callers that
// reconnect on a schedule use it so cancellation is always honored, including
// for the zero delay.
func (b *Backoff) Wait(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	if b == nil || b.cut == nil {
		return SleepFor(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	// A cut fired while nothing waited is spent, not pending.
	select {
	case <-b.cut:
	default:
	}
	select {
	case <-ctx.Done():
		return false
	case <-b.cut:
		return false
	case <-timer.C:
		return true
	}
}
