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
	var calls atomic.Int64
	manager := New(Options{
		Home:         home,
		ConfigHome:   configHome,
		ScanInterval: time.Hour,
	})
	t.Cleanup(manager.Close)
	manager.onResolve = func() {
		calls.Add(1)
		<-release
	}
	// The constructor resolved once; reset the counter so the concurrent
	// calls are the only ones observed.
	calls.Store(0)

	var wg sync.WaitGroup
	results := make([]string, 32)
	for i := range results {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			results[index] = manager.Resolve(root).Revision
		}(i)
	}
	for calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()

	if calls.Load() != 1 {
		t.Errorf("resolution calls = %d, want one single-flight call", calls.Load())
	}
	for _, revision := range results {
		if revision != results[0] {
			t.Errorf("concurrent results differ: %q vs %q", revision, results[0])
		}
	}
}
