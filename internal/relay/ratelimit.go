package relay

import (
	"math"
	"sync"
	"time"
)

// rateLimiter is the per-IP token bucket for connect attempts: perMinute
// attempts per minute with a fixed burst, keyed by the untruncated client
// IP. It only slows probing; the ticket remains the credential.
type rateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*tokenBucket
	rate    float64
	burst   float64
	now     func() time.Time
}

type tokenBucket struct {
	tokens float64
	last   time.Time
}

func newRateLimiter(perMinute, burst int) *rateLimiter {
	return &rateLimiter{
		buckets: make(map[string]*tokenBucket),
		rate:    float64(perMinute) / 60,
		burst:   float64(burst),
		now:     time.Now,
	}
}

// Allow consumes one token for key, reporting whether it was available.
func (l *rateLimiter) Allow(key string) bool {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(now)
	bucket := l.buckets[key]
	if bucket == nil {
		bucket = &tokenBucket{tokens: l.burst, last: now}
		l.buckets[key] = bucket
	}
	elapsed := now.Sub(bucket.last).Seconds()
	bucket.tokens = math.Min(l.burst, bucket.tokens+elapsed*l.rate)
	bucket.last = now
	if bucket.tokens < 1 {
		return false
	}
	bucket.tokens--
	return true
}

// pruneLocked keeps a spoofed-IP flood from growing the map without bound.
func (l *rateLimiter) pruneLocked(now time.Time) {
	if len(l.buckets) <= 4096 {
		return
	}
	for key, bucket := range l.buckets {
		if now.Sub(bucket.last) > 10*time.Minute {
			delete(l.buckets, key)
		}
	}
}
