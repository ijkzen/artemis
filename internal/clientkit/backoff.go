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
}

// NewBackoff returns a schedule that starts at base and never exceeds max.
func NewBackoff(base, max time.Duration) *Backoff {
	return &Backoff{base: base, max: max}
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
