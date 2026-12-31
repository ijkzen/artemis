package config

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestResolutionIsSingleFlightPerRoot(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	configHome := t.TempDir()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(configHome, "artemis.json")), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(configHome, "artemis.json"), []byte(`{"model": "local/main"}`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	release := make(chan struct{})
	var calls, inFlight, maxInFlight atomic.Int64
	manager := New(Options{
		Home:         home,
		ConfigHome:   configHome,
		ScanInterval: time.Hour,
	})
	t.Cleanup(manager.Close)
	// The resolve hook records how many resolutions overlap. Single-flight is
	// the claim that this never exceeds one for a given root; the total call
	// count is a scheduling detail, not the contract under test.
	manager.onResolve = func() {
		calls.Add(1)
		current := inFlight.Add(1)
		for {
			peak := maxInFlight.Load()
			if current <= peak || maxInFlight.CompareAndSwap(peak, current) {
				break
			}
		}
		<-release
		inFlight.Add(-1)
	}
	// The constructor resolved once; reset the counters so the concurrent
	// calls are the only ones observed.
	calls.Store(0)

	const workers = 32
	var wg sync.WaitGroup
	results := make([]string, workers)
	started := make(chan struct{}, workers)
	for i := range results {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			started <- struct{}{}
			results[index] = manager.Resolve(root).Revision
		}(i)
	}
	// Wait for every worker to reach the call, so the release cannot land
	// before the last one has had a chance to join the in-flight resolution.
	for range results {
		<-started
	}
	callDeadline := time.Now().Add(10 * time.Second)
	for calls.Load() == 0 && time.Now().Before(callDeadline) {
		time.Sleep(time.Millisecond)
	}
	close(release)
	wg.Wait()

	if peak := maxInFlight.Load(); peak != 1 {
		t.Errorf("concurrent resolutions = %d, want at most one in flight per root", peak)
	}
	if calls.Load() < 1 {
		t.Fatalf("resolution calls = %d, want at least one", calls.Load())
	}
	for _, revision := range results {
		if revision != results[0] {
			t.Errorf("concurrent results differ: %q vs %q", revision, results[0])
		}
	}
}
