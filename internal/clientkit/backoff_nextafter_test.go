package clientkit_test

import (
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
)

// NextAfter must never wait less than the server's Retry-After, and must not
// collapse a Retry-After floor into one lockstep constant shared by every
// client that failed together.
func TestBackoffNextAfterNeverUndercutsAndSpreads(t *testing.T) {
	t.Parallel()

	b := clientkit.NewBackoff(10*time.Millisecond, time.Second)
	const retryAfter = time.Second
	var minD, maxD time.Duration = retryAfter * 10, 0
	for i := 0; i < 200; i++ {
		d := b.NextAfter(retryAfter)
		if d < retryAfter {
			t.Fatalf("draw %d = %s, shorter than Retry-After %s", i, d, retryAfter)
		}
		if d >= retryAfter+retryAfter/5 {
			t.Fatalf("draw %d = %s, beyond Retry-After + 20%% bound (%s)", i, d, retryAfter+retryAfter/5)
		}
		if d < minD {
			minD = d
		}
		if d > maxD {
			maxD = d
		}
	}
	if maxD-minD < 50*time.Millisecond {
		t.Fatalf("NextAfter returned nearly constant values (min=%s max=%s): Retry-After jitter was flattened", minD, maxD)
	}

	// When the ordinary jittered schedule already exceeds retryAfter, the
	// schedule's own delay wins (bounded by base/2..base on the first draw).
	b2 := clientkit.NewBackoff(2*time.Second, 5*time.Second)
	d := b2.NextAfter(10 * time.Millisecond)
	if d < time.Second || d > 2*time.Second {
		t.Fatalf("schedule-dominated NextAfter = %s, want [1s, 2s]", d)
	}
}
