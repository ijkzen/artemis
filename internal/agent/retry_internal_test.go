package agent

import (
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/provider"
)

func TestRetryDelayHonorsRetryAfterWithPositiveJitter(t *testing.T) {
	t.Parallel()

	runtime := &Runtime{opts: Options{RetryDelay: func(int) time.Duration { return time.Second }}}
	for i := 0; i < 50; i++ {
		// Retry-After 5s: delay in [5s, 6s] (positive spread min(20%, 5s) = 1s),
		// never earlier than the server's ask.
		got := runtime.retryDelay(1, &provider.Error{RetryAfter: 5 * time.Second})
		if got < 5*time.Second || got > 6*time.Second {
			t.Fatalf("delay = %v, want within [5s, 6s] for Retry-After 5s", got)
		}
	}
	// Small Retry-After (10ms + tiny jitter) loses to longer base delay (1s).
	if got := runtime.retryDelay(1, &provider.Error{RetryAfter: 10 * time.Millisecond}); got != time.Second {
		t.Errorf("delay = %v, want the longer base delay", got)
	}
	if got := runtime.retryDelay(2, nil); got != time.Second {
		t.Errorf("delay = %v, want the configured delay", got)
	}
	// Retry-After beyond 15m cap is never stretched past the cap.
	huge := runtime.retryDelay(1, &provider.Error{RetryAfter: 2 * time.Hour})
	if huge > 16*time.Minute {
		t.Errorf("delay for 2h Retry-After = %v, want capped near 15m", huge)
	}
}

func TestDefaultRetryDelayBacksOffOpenCodeSchedule(t *testing.T) {
	t.Parallel()

	// OpenCode retry.ts: 2s, 4s, 8s, then capped at 10s, jittered 0.8x-1.2x.
	want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 10 * time.Second, 10 * time.Second, 10 * time.Second}
	for idx, base := range want {
		attempt := idx + 1
		for i := 0; i < 50; i++ {
			delay := defaultRetryDelay(attempt)
			if delay < base*8/10 || delay > base*12/10 {
				t.Fatalf("attempt %d: delay = %v, want within [%v, %v]", attempt, delay, base*8/10, base*12/10)
			}
		}
	}
}
