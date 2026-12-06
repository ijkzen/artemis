package daemon

import (
	"math"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/ijkzen/artemis/internal/apierr"
)

// rateLimiter is a keyed token bucket. The PTY attach route keys it on the
// remote IP to bound ticket probing; the pairing routes key it on the remote
// IP and on the presented code to bound pairing floods and code guessing.
// The ticket or code remains the credential; the limiter only slows probing.
type rateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*tokenBucket
	rate    float64 // tokens per second
	burst   float64
	now     func() time.Time
}

type tokenBucket struct {
	tokens float64
	last   time.Time
}

// newAttachLimiter rate-limits perMinute attempts per IP with the given burst.
func newRateLimiter(perMinute, burst int) *rateLimiter {
	rate := float64(perMinute) / 60
	return &rateLimiter{
		buckets: map[string]*tokenBucket{},
		rate:    rate,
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

// limitIP wraps a route with the per-IP limiter.
func limitIP(next http.Handler, limiter *rateLimiter) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}
		if !limiter.Allow(host) {
			w.Header().Set("Retry-After", "1")
			apierr.Write(w, apierr.New(http.StatusTooManyRequests, apierr.TypeTooManyRequests,
				"too_many_requests", "too many PTY attach attempts"))
			return
		}
		next.ServeHTTP(w, r)
	})
}
