package snapshot_test

import (
	"context"
	"sync"
	"testing"

	"github.com/ijkzen/artemis/internal/snapshot"
)

// Concurrent Capture alongside ForgetScope / ForgetWorkspace on the same repo
// must never pull the cached repository out from active users, never create two
// concurrent *repository instances against one shadow index, and must return
// CachedRepositories() to 0 once all operations finish and ForgetScope runs.
func TestRepositoryCacheLeaseEvictionConcurrentWithCapture(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := initGitRepo(t)
	mgr, err := snapshot.New(snapshot.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("snapshot.New: %v", err)
	}
	// Warm capture creates cache entry.
	art, err := mgr.Capture(ctx, testWorkspace, dir)
	if err != nil || art.TreeID == "" {
		t.Fatalf("warm Capture: %v", err)
	}
	if mgr.CachedRepositories() != 1 {
		t.Fatalf("CachedRepositories after warm Capture = %d, want 1", mgr.CachedRepositories())
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := mgr.Capture(ctx, testWorkspace, dir); err != nil {
					t.Errorf("concurrent Capture during ForgetScope failed: %v", err)
					return
				}
			}
		}()
	}

	for i := 0; i < 30; i++ {
		mgr.ForgetScope(testWorkspace, dir)
		mgr.ForgetWorkspace(testWorkspace)
	}
	close(stop)
	wg.Wait()

	// Final ForgetScope with all operations finished removes entry to 0.
	mgr.ForgetScope(testWorkspace, dir)
	if got := mgr.CachedRepositories(); got != 0 {
		t.Fatalf("CachedRepositories after ForgetScope + all ops done = %d, want 0", got)
	}
	// A subsequent Capture re-creates cleanly from existing disk shadow repo/index.
	art2, err := mgr.Capture(ctx, testWorkspace, dir)
	if err != nil || art2.TreeID == "" {
		t.Fatalf("Capture after ForgetScope: art=%+v err=%v", art2, err)
	}
	if mgr.CachedRepositories() != 1 {
		t.Fatalf("CachedRepositories after post-forget Capture = %d, want 1", mgr.CachedRepositories())
	}
	mgr.ForgetWorkspace(testWorkspace)
	if got := mgr.CachedRepositories(); got != 0 {
		t.Fatalf("CachedRepositories after ForgetWorkspace = %d, want 0", got)
	}
}
