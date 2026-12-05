package agent

import (
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/provider"
)

func TestRetryDelayHonorsRetryAfterOverJitter(t *testing.T) {
	t.Parallel()

	runtime := &Runtime{opts: Options{RetryDelay: func(int) time.Duration { return time.Second }}}
	if got := runtime.retryDelay(1, &provider.Error{RetryAfter: 5 * time.Second}); got != 5*time.Second {
		t.Errorf("delay = %v, want the 5s Retry-After", got)
	}
	if got := runtime.retryDelay(1, &provider.Error{RetryAfter: 10 * time.Millisecond}); got != time.Second {
		t.Errorf("delay = %v, want the longer jittered delay", got)
	}
	if got := runtime.retryDelay(2, nil); got != time.Second {
		t.Errorf("delay = %v, want the configured delay", got)
	}
}

func TestDefaultRetryDelayBacksOffWithEqualJitter(t *testing.T) {
	t.Parallel()

	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}
	for attempt, base := range want {
		attempt++
		for i := 0; i < 50; i++ {
			delay := defaultRetryDelay(attempt)
			if delay < base/2 || delay >= base {
				t.Fatalf("attempt %d: delay = %v, want within [%v, %v)", attempt, delay, base/2, base)
			}
		}
	}
}
