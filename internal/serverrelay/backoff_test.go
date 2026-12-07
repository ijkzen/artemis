package serverrelay

import (
	"testing"
	"time"
)

// TestScheduleGrowsAtDoubleRateWithJitter checks the documented server
// reconnect schedule: 1 second ×2, 30-second cap, equal jitter — every delay
// sits between half and all of the exponential value.
func TestScheduleGrowsAtDoubleRateWithJitter(t *testing.T) {
	t.Parallel()

	schedule := newSchedule(time.Second, 30*time.Second)
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second}
	for i, exponential := range want {
		delay := schedule.next()
		if delay < exponential/2 || delay > exponential {
			t.Fatalf("delay %d = %v, want within [%v, %v]", i, delay, exponential/2, exponential)
		}
	}
	// The cap holds: further attempts never exceed 30 seconds.
	for range 8 {
		if delay := schedule.next(); delay > 30*time.Second {
			t.Fatalf("delay = %v, want at most the 30-second cap", delay)
		}
	}
}

// TestScheduleNeverExceedsMaxForOddBases keeps a test-tuned base inside the
// cap even when the doubling overshoots it on the first step.
func TestScheduleNeverExceedsMaxForOddBases(t *testing.T) {
	t.Parallel()

	schedule := newSchedule(9*time.Second, 10*time.Second)
	for range 5 {
		if delay := schedule.next(); delay > 10*time.Second || delay < 4500*time.Millisecond {
			t.Fatalf("delay = %v, want within [4.5s, 10s]", delay)
		}
	}
}

// TestScheduleReset returns the schedule to its first delay.
func TestScheduleReset(t *testing.T) {
	t.Parallel()

	schedule := newSchedule(time.Second, 30*time.Second)
	for range 4 {
		schedule.next()
	}
	schedule.reset()
	if delay := schedule.next(); delay > time.Second {
		t.Fatalf("delay after reset = %v, want back at the first second", delay)
	}
}
