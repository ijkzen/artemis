package agent

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/snapshot"
	"github.com/ijkzen/artemis/internal/state"
)

func snapshotDisabledCount(r *Runtime) int {
	n := 0
	r.snapshotDisabled.Range(func(_, _ any) bool {
		n++
		return true
	})
	return n
}

// Adversarial race test for refcounted per-session compaction locks:
// (a) 32 goroutines x 60 iterations across 4 shared session IDs must NEVER
// observe more than one holder inside the critical section at once, and map
// length after all finish must be 0 (self-cleaning entries).
// (b) 1,000 distinct session IDs used sequentially leave ZERO map entries
// (the pre-P2-5 LoadOrStore sync.Map would leave 1,000 and fail this).
// (c) While a holder holds the lock and 16 waiters block inside Lock(), the
// holder's release must let all 16 acquire and still leave zero map entries.
func TestRefcountedCompactionLockRaceSafetyAndSelfClean(t *testing.T) {
	t.Parallel()

	r := &Runtime{}
	sessionIDs := []string{"s-1", "s-2", "s-3", "s-4"}
	var active [4]atomic.Int32
	var violations atomic.Int32

	var wg sync.WaitGroup
	for w := 0; w < 32; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				idx := (w + i) % len(sessionIDs)
				unlock := r.lockCompaction(sessionIDs[idx])
				if active[idx].Add(1) != 1 {
					violations.Add(1)
				}
				time.Sleep(20 * time.Microsecond) // widen overlap window
				active[idx].Add(-1)
				unlock()
			}
		}(w)
	}
	wg.Wait()

	if violations.Load() != 0 {
		t.Fatalf("compaction lock mutual exclusion violated %d times (two locks existed for one session!)", violations.Load())
	}
	r.compactLockMu.Lock()
	lockMapLen := len(r.compactLocks)
	r.compactLockMu.Unlock()
	if lockMapLen != 0 {
		t.Fatalf("compactLocks entries after concurrent use = %d, want 0 (self-cleaned at refs==0)", lockMapLen)
	}

	for i := 0; i < 1000; i++ {
		unlock := r.lockCompaction(fmt.Sprintf("churn-session-%d", i))
		unlock()
	}
	r.compactLockMu.Lock()
	lockMapLen = len(r.compactLocks)
	r.compactLockMu.Unlock()
	if lockMapLen != 0 {
		t.Fatalf("compactLocks entries after 1,000 sequential session locks = %d, want 0 (P2-5 leak)", lockMapLen)
	}

	holderUnlock := r.lockCompaction("shared-hot-session")
	doneUnlocking := make(chan struct{})
	go func() {
		defer close(doneUnlocking)
		var wwg sync.WaitGroup
		for i := 0; i < 16; i++ {
			wwg.Add(1)
			go func() {
				defer wwg.Done()
				u := r.lockCompaction("shared-hot-session")
				u()
			}()
		}
		wwg.Wait()
	}()
	time.Sleep(50 * time.Millisecond)
	holderUnlock()
	select {
	case <-doneUnlocking:
	case <-time.After(5 * time.Second):
		t.Fatal("blocked compaction waiters did not all acquire lock after holder released")
	}
	r.compactLockMu.Lock()
	finalMapLen := len(r.compactLocks)
	r.compactLockMu.Unlock()
	if finalMapLen != 0 {
		t.Fatalf("compactLocks map len after hot session holder+16 waiters drained = %d, want 0", finalMapLen)
	}
}

func initCacheTestGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
			"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	runGit("init", "--quiet")
	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("hello snapshot\n"), 0o600); err != nil {
		t.Fatalf("write tracked.txt: %v", err)
	}
	runGit("add", "tracked.txt")
	runGit("commit", "--quiet", "-m", "initial")
	return dir
}

func cacheTestRuntime(t *testing.T) (*Runtime, *state.Store, *snapshot.Manager) {
	t.Helper()
	ctx := context.Background()
	store, err := state.Open(ctx, filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	mgr, err := snapshot.New(snapshot.Options{Dir: filepath.Join(t.TempDir(), "snapshots")})
	if err != nil {
		t.Fatalf("snapshot.New: %v", err)
	}
	rt := New(store, Options{
		Provider:  intBenchDefaultProvider(),
		Model:     "bench/model",
		Snapshots: mgr,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	return rt, store, mgr
}

func TestCleanupSessionAndWorkspaceCaches(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	rt, store, mgr := cacheTestRuntime(t)

	gitDir := initCacheTestGitRepo(t)
	gitWS, err := store.RegisterWorkspace(ctx, gitDir)
	if err != nil {
		t.Fatalf("RegisterWorkspace git: %v", err)
	}
	gitSess, err := store.CreateSession(ctx, gitWS.ID, "")
	if err != nil {
		t.Fatalf("CreateSession git: %v", err)
	}
	if art := rt.captureStep(ctx, gitSess.ID); art == nil {
		t.Fatal("captureStep on real git repo returned nil artifact, want snapshot")
	}
	if got := mgr.CachedRepositories(); got != 1 {
		t.Fatalf("snapshot Manager cached repos = %d after git capture, want 1", got)
	}

	nonGitWS, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("RegisterWorkspace non-git: %v", err)
	}
	s1, _ := store.CreateSession(ctx, nonGitWS.ID, "")
	s2, _ := store.CreateSession(ctx, nonGitWS.ID, "")
	_ = rt.captureStep(ctx, s1.ID)
	_ = rt.captureStep(ctx, s2.ID)
	if got := snapshotDisabledCount(rt); got != 2 {
		t.Fatalf("snapshotDisabled count = %d after 2 non-git captures, want 2", got)
	}

	rt.CleanupSessionCaches(ctx, []string{s1.ID})
	if err := store.DeleteSession(ctx, s1.ID); err != nil {
		t.Fatalf("DeleteSession s1: %v", err)
	}
	if got := snapshotDisabledCount(rt); got != 1 {
		t.Errorf("snapshotDisabled after s1 cleanup = %d, want 1", got)
	}
	if got := mgr.CachedRepositories(); got != 1 {
		t.Errorf("git repo cache disturbed by s1 cleanup: got %d, want 1", got)
	}

	if err := store.DeleteWorkspace(ctx, nonGitWS.ID); err != nil {
		t.Fatalf("DeleteWorkspace non-git: %v", err)
	}
	rt.CleanupWorkspaceCaches(nonGitWS.ID)
	if got := snapshotDisabledCount(rt); got != 0 {
		t.Fatalf("snapshotDisabled after workspace cleanup = %d, want 0", got)
	}

	rt.CleanupSessionCaches(ctx, []string{gitSess.ID})
	if err := store.DeleteSession(ctx, gitSess.ID); err != nil {
		t.Fatalf("DeleteSession git: %v", err)
	}
	if got := mgr.CachedRepositories(); got != 0 {
		t.Fatalf("CachedRepositories after git session cache cleanup = %d, want 0", got)
	}
	g2, err := store.RegisterWorkspace(ctx, initCacheTestGitRepo(t))
	if err != nil {
		t.Fatal(err)
	}
	gs2, _ := store.CreateSession(ctx, g2.ID, "")
	_ = rt.captureStep(ctx, gs2.ID)
	if mgr.CachedRepositories() != 1 {
		t.Fatal("expected 1 repo cached before workspace repo cleanup")
	}
	if err := store.DeleteWorkspace(ctx, g2.ID); err != nil {
		t.Fatalf("DeleteWorkspace git: %v", err)
	}
	rt.CleanupWorkspaceCaches(g2.ID)
	if got := mgr.CachedRepositories(); got != 0 {
		t.Fatalf("CachedRepositories after workspace cleanup = %d, want 0", got)
	}
}

// N create -> capture/compact-lock -> delete cycles must leave all targeted
// Runtime cache maps at baseline (0), with no goroutine growth. Runs in make check
// with N=1,000 (non-git) and N=150 (git snapshot repos).
func TestSessionChurnReturnsCachesToBaseline(t *testing.T) {
	// Intentionally NOT t.Parallel: process-wide runtime.NumGoroutine delta is
	// asserted, so run sequentially while parallel tests are paused to avoid
	// other tests' transient goroutines polluting the count. Cache assertions unchanged.

	ctx := context.Background()
	rt, store, mgr := cacheTestRuntime(t)
	nonGitWS, err := store.RegisterWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// One warm-up cycle warms SQLite database/sql background cleaner goroutines.
	warm, err := store.CreateSession(ctx, nonGitWS.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	_ = rt.captureStep(ctx, warm.ID)
	rt.CleanupSessionCaches(ctx, []string{warm.ID})
	if err := store.DeleteSession(ctx, warm.ID); err != nil {
		t.Fatal(err)
	}
	baseGoroutines := goroutinesSettled()

	for i := 0; i < 1000; i++ {
		sess, err := store.CreateSession(ctx, nonGitWS.ID, "")
		if err != nil {
			t.Fatalf("CreateSession %d: %v", i, err)
		}
		_ = rt.captureStep(ctx, sess.ID)
		unlock := rt.lockCompaction(sess.ID)
		unlock()
		rt.CleanupSessionCaches(ctx, []string{sess.ID})
		if err := store.DeleteSession(ctx, sess.ID); err != nil {
			t.Fatalf("DeleteSession %d: %v", i, err)
		}
	}
	assertBaselineCaches(t, rt, mgr, baseGoroutines)
}

func assertBaselineCaches(t *testing.T, rt *Runtime, mgr *snapshot.Manager, baseGoroutines int) {
	t.Helper()
	rt.compactLockMu.Lock()
	nLocks := len(rt.compactLocks)
	rt.compactLockMu.Unlock()
	if nLocks != 0 {
		t.Errorf("compactLocks residual entries = %d, want 0", nLocks)
	}
	if n := snapshotDisabledCount(rt); n != 0 {
		t.Errorf("snapshotDisabled residual entries = %d, want 0", n)
	}
	if mgr != nil {
		if n := mgr.CachedRepositories(); n != 0 {
			t.Errorf("snapshot Manager repos residual entries = %d, want 0", n)
		}
	}
	afterG := goroutinesSettled()
	if afterG > baseGoroutines+2 {
		t.Errorf("goroutines grew after churn: before=%d after=%d (want delta <= 2)", baseGoroutines, afterG)
	}
}

func goroutinesSettled() int {
	runtime.GC()
	debug.FreeOSMemory()
	time.Sleep(20 * time.Millisecond)
	runtime.GC()
	return runtime.NumGoroutine()
}

// TestSessionChurnBenchmarkFixtureResiduesZero runs the benchmark's exact helper
// inside make check (-race) for both non-git and git modes so benchmarks cannot
// silently exercise a broken cache-leak path.
func TestSessionChurnBenchmarkFixtureResiduesZero(t *testing.T) {
	// Sequential (and sequential subtests) so NumGoroutine is process-clean;
	// delta <= 2 and cache == 0 assertions are unchanged.
	for _, mode := range []string{"non-git", "git"} {
		mode := mode
		t.Run(mode, func(t *testing.T) {
			rt, store, mgr := cacheTestRuntime(t)
			wsDir := t.TempDir()
			if mode == "git" {
				if out, err := runGitInitOnce(wsDir); err != nil {
					t.Fatalf("git init: %v (%s)", err, out)
				}
			}
			ws, err := store.RegisterWorkspace(context.Background(), wsDir)
			if err != nil {
				t.Fatal(err)
			}
			// Non-vacuous precondition: prove target cache actually gets populated
			// before cleanup removes it (0 residual must never pass via empty cache).
			probe, err := store.CreateSession(context.Background(), ws.ID, "")
			if err != nil {
				t.Fatal(err)
			}
			_ = rt.captureStep(context.Background(), probe.ID)
			if mode == "git" && mgr.CachedRepositories() == 0 {
				t.Fatal("git churn fixture failed to populate snapshot repo cache (repos == 0 after capture)")
			}
			if mode == "non-git" && snapshotDisabledCount(rt) == 0 {
				t.Fatal("non-git churn fixture failed to populate snapshotDisabled markers")
			}
			rt.CleanupSessionCaches(context.Background(), []string{probe.ID})
			if err := store.DeleteSession(context.Background(), probe.ID); err != nil {
				t.Fatal(err)
			}
			assertBaselineCaches(t, rt, mgr, goroutinesSettled())

			ops := 200
			if mode == "git" {
				ops = 20
			}
			runSessionChurnOps(t, rt, store, ws.ID, ops)
			assertBaselineCaches(t, rt, mgr, goroutinesSettled())
		})
	}
}
