package clientkit_test

import (
	"context"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
)

// TestBackoffCutWakesAWaitInProgress drives the schedule from a fast base so
// the cut is observed quickly: a wait that the owner cuts must end at once
// instead of running out its delay.
func TestBackoffCutWakesAWaitInProgress(t *testing.T) {
	t.Parallel()

	backoff := clientkit.NewBackoff(time.Second, 30*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ended := make(chan bool, 1)
	go func() {
		// A delay the wait could not finish on its own inside the test window.
		ended <- backoff.Wait(ctx, 10*time.Second)
	}()

	// Let the wait arm, then cut it.
	time.Sleep(50 * time.Millisecond)
	backoff.Cut()

	select {
	case elapsed := <-ended:
		if elapsed {
			t.Fatal("a cut wait reported that it elapsed")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Cut did not wake the wait in progress")
	}
}

// TestBackoffCutWithoutAWaitDoesNothing fires a cut while nothing waits: the
// next wait must still run its full delay, so a stray cut cannot fast-forward
// a later reconnect.
func TestBackoffCutWithoutAWaitDoesNothing(t *testing.T) {
	t.Parallel()

	backoff := clientkit.NewBackoff(time.Second, 30*time.Second)
	backoff.Cut()
	backoff.Cut() // repeated stray cuts are equally inert

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	start := time.Now()
	if !backoff.Wait(ctx, 150*time.Millisecond) {
		t.Fatal("an uncut wait did not elapse")
	}
	if elapsed := time.Since(start); elapsed < 150*time.Millisecond {
		t.Errorf("wait returned after %s, want the full delay", elapsed)
	}
}

// TestBackoffCutNilIsSafe: the zero schedule has nothing to wake, and a nil
// pointer must not panic.
func TestBackoffCutNilIsSafe(t *testing.T) {
	t.Parallel()

	var backoff *clientkit.Backoff
	backoff.Cut()
}

// TestBackoffWaitHonorsContext keeps the schedule cancellable through Wait,
// which is what the watcher's ctx end has always relied on.
func TestBackoffWaitHonorsContext(t *testing.T) {
	t.Parallel()

	backoff := clientkit.NewBackoff(time.Second, 30*time.Second)
	ctx, cancel := context.WithCancel(context.Background())

	ended := make(chan bool, 1)
	go func() {
		ended <- backoff.Wait(ctx, 10*time.Second)
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case elapsed := <-ended:
		if elapsed {
			t.Fatal("a cancelled wait reported that it elapsed")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Wait did not honor the cancelled context")
	}
}
