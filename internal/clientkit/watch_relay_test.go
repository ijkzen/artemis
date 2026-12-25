package clientkit_test

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// Terminal relay refusals (401 spent ticket, 403 revoked grant, 426 version)
// must stop the watcher's inner loop immediately and surface the RelayError
// to the connection owner instead of retrying forever.
func TestWatcherStopsOnTerminalRelayError(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusUpgradeRequired} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var calls atomic.Int32
			w := &clientkit.Watcher{
				Backoff: clientkit.NewBackoff(time.Millisecond, 2*time.Millisecond),
				Sync: func(context.Context) (*protocol.SessionSync, error) {
					calls.Add(1)
					return nil, &clientkit.RelayError{
						Status: status, Code: "relay_ticket_refused",
						Message: "refused", RetryAfter: time.Second,
					}
				},
				OpenStream: func(context.Context, int64) (*clientkit.EventStream, error) {
					return nil, errors.New("OpenStream must not run when Sync failed")
				},
			}

			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			var yielded error
			for _, err := range w.Watch(ctx) {
				if err != nil {
					yielded = err
					break
				}
			}

			var relayErr *clientkit.RelayError
			if !errors.As(yielded, &relayErr) {
				t.Fatalf("Watch yielded %v, want the terminal *RelayError (watcher kept retrying?)", yielded)
			}
			if relayErr.Status != status {
				t.Fatalf("yielded status = %d, want %d", relayErr.Status, status)
			}
			if got := calls.Load(); got != 1 {
				t.Fatalf("Sync calls = %d, want exactly 1 for terminal status %d", got, status)
			}
		})
	}
}

// A relay 429 carrying Retry-After must make the watcher's inner loop wait at
// least Retry-After (not its small schedule backoff), never exceeding the
// bounded jitter window.
func TestWatcherHonorsRelayRateLimitRetryAfter(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	var times []time.Time
	n := 0
	w := &clientkit.Watcher{
		Backoff: clientkit.NewBackoff(2*time.Millisecond, 5*time.Millisecond),
		Sync: func(context.Context) (*protocol.SessionSync, error) {
			mu.Lock()
			times = append(times, time.Now())
			n++
			if n == 3 {
				cancel()
			}
			mu.Unlock()
			return nil, &clientkit.RelayError{
				Status: http.StatusTooManyRequests, Code: relayproto.CodeRateLimited,
				Message: "rate limited", RetryAfter: 250 * time.Millisecond,
			}
		},
		OpenStream: func(context.Context, int64) (*clientkit.EventStream, error) {
			return nil, errors.New("unexpected OpenStream")
		},
	}

	var yielded []error
	for _, err := range w.Watch(ctx) {
		if err != nil {
			yielded = append(yielded, err)
		}
	}
	if len(yielded) == 0 || !errors.Is(yielded[len(yielded)-1], context.Canceled) {
		t.Fatalf("Watch terminal errors = %v, want context.Canceled after test cancellation", yielded)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(times) != 3 {
		t.Fatalf("Sync attempts = %d, want 3", len(times))
	}
	for i := 1; i < len(times); i++ {
		gap := times[i].Sub(times[i-1])
		if gap < 250*time.Millisecond {
			t.Errorf("watcher retry gap %d = %s, shorter than RelayError Retry-After 250ms", i, gap)
		}
		if gap >= time.Second {
			t.Errorf("watcher retry gap %d = %s, unreasonably long", i, gap)
		}
	}
}
