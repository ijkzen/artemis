package daemon

import (
	"testing"
	"time"
)

func TestAttachLimiterBurstAndRefill(t *testing.T) {
	t.Parallel()
	now := time.Unix(0, 0)
	limiter := newAttachLimiter(60, 2)
	limiter.now = func() time.Time { return now }

	first := limiter.Allow("192.0.2.1")
	second := limiter.Allow("192.0.2.1")
	if !first || !second {
		t.Fatal("the first two attempts were refused")
	}
	if limiter.Allow("192.0.2.1") {
		t.Fatal("the burst was not enforced")
	}
	if !limiter.Allow("192.0.2.2") {
		t.Fatal("one IP's limit affected another")
	}
	now = now.Add(time.Second)
	if !limiter.Allow("192.0.2.1") {
		t.Fatal("a token did not refill after one second")
	}
	if limiter.Allow("192.0.2.1") {
		t.Fatal("the refilled token was not spent")
	}
}
