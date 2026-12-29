package agent

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"testing"

	"github.com/ijkzen/artemis/internal/snapshot"
	"github.com/ijkzen/artemis/internal/state"
)

// runSessionChurnOps executes n create -> captureStep -> compact-lock ->
// CleanupSessionCaches -> store.DeleteSession cycles on a shared Runtime/Store.
// Uses the exact production cleanup hooks wired into daemon session deletion.
func runSessionChurnOps(tb testing.TB, rt *Runtime, store *state.Store, workspaceID string, n int) {
	tb.Helper()
	ctx := context.Background()
	for i := 0; i < n; i++ {
		sess, err := store.CreateSession(ctx, workspaceID, "")
		if err != nil {
			tb.Fatalf("CreateSession %d: %v", i, err)
		}
		_ = rt.captureStep(ctx, sess.ID)
		unlock := rt.lockCompaction(sess.ID)
		unlock()
		rt.CleanupSessionCaches(ctx, []string{sess.ID})
		if err := store.DeleteSession(ctx, sess.ID); err != nil {
			tb.Fatalf("DeleteSession %d: %v", i, err)
		}
	}
}

// BenchmarkRuntimeSessionChurn measures P2-5 session cache lifecycle across
// create -> step snapshot -> compaction lock -> delete cycles. mode=non-git
// populates snapshotDisabled markers every op; mode=git also captures real
// snapshots so Manager.repos holds repository entries. Reports residual cache
// entry counts after loop (hard-asserted 0), heap delta after forced GC and
// goroutine count delta. Run with fixed -benchtime=1000x / 10000x.
func BenchmarkRuntimeSessionChurn(b *testing.B) {
	for _, mode := range []string{"non-git", "git"} {
		b.Run("mode="+mode, func(b *testing.B) {
			ctx := context.Background()
			dir := b.TempDir()
			store, err := state.Open(ctx, filepath.Join(dir, "state"))
			if err != nil {
				b.Fatalf("state.Open: %v", err)
			}
			defer func() { _ = store.Close() }()
			mgr, err := snapshot.New(snapshot.Options{Dir: filepath.Join(dir, "snapshots")})
			if err != nil {
				b.Fatalf("snapshot.New: %v", err)
			}
			wsDir := filepath.Join(dir, "ws")
			if mode == "git" {
				// Initialize a single real git repo once outside the churn loop
				// (session creation itself must not measure git init).
				wsDir = b.TempDir()
				if out, err := runGitInitOnce(wsDir); err != nil {
					b.Fatalf("git init: %v (%s)", err, out)
				}
			}
			if err := os.MkdirAll(wsDir, 0o700); err != nil {
				b.Fatalf("MkdirAll wsDir: %v", err)
			}
			ws, err := store.RegisterWorkspace(ctx, wsDir)
			if err != nil {
				b.Fatalf("RegisterWorkspace: %v", err)
			}
			rt := New(store, Options{
				Provider:  intBenchDefaultProvider(),
				Model:     "bench/model",
				Snapshots: mgr,
				Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
			})

			// Non-vacuous probe: run one cycle and verify target cache becomes
			// non-empty before cleanup returns it to 0.
			probe, err := store.CreateSession(ctx, ws.ID, "")
			if err != nil {
				b.Fatalf("probe CreateSession: %v", err)
			}
			_ = rt.captureStep(ctx, probe.ID)
			if mode == "git" && mgr.CachedRepositories() == 0 {
				b.Fatal("git churn fixture produced 0 repo cache entries during capture")
			}
			if mode == "non-git" && snapshotDisabledCount(rt) == 0 {
				b.Fatal("non-git churn fixture produced 0 snapshotDisabled entries")
			}
			rt.CleanupSessionCaches(ctx, []string{probe.ID})
			if err := store.DeleteSession(ctx, probe.ID); err != nil {
				b.Fatalf("probe DeleteSession: %v", err)
			}

			// Warm-up cycle stabilizes SQLite pool and shadow repo initialization.
			runSessionChurnOps(b, rt, store, ws.ID, 2)
			runtime.GC()
			debug.FreeOSMemory()
			var before runtime.MemStats
			runtime.ReadMemStats(&before)
			gorosBefore := runtime.NumGoroutine()

			b.ResetTimer()
			runSessionChurnOps(b, rt, store, ws.ID, b.N)
			b.StopTimer()

			runtime.GC()
			debug.FreeOSMemory()
			runtime.GC()
			var after runtime.MemStats
			runtime.ReadMemStats(&after)
			gorosAfter := runtime.NumGoroutine()

			nLocks := func() int {
				rt.compactLockMu.Lock()
				defer rt.compactLockMu.Unlock()
				return len(rt.compactLocks)
			}()
			nDisabled := snapshotDisabledCount(rt)
			nRepos := mgr.CachedRepositories()

			b.ReportMetric(float64(nLocks), "residual_compact_locks")
			b.ReportMetric(float64(nDisabled), "residual_snapshot_disabled")
			b.ReportMetric(float64(nRepos), "residual_snapshot_repos")
			b.ReportMetric(float64(after.HeapAlloc)/1024.0, "heap_after_gc_kib")
			b.ReportMetric(float64(before.HeapAlloc)/1024.0, "heap_before_gc_kib")
			b.ReportMetric(float64(gorosAfter), "goroutines_after")
			b.ReportMetric(float64(gorosBefore), "goroutines_before")

			if nLocks != 0 || nDisabled != 0 || nRepos != 0 {
				b.Fatalf("residual cache entries after %d session deletions: compactLocks=%d snapshotDisabled=%d repos=%d (all must be 0)",
					b.N, nLocks, nDisabled, nRepos)
			}
		})
	}
}

func runGitInitOnce(dir string) (string, error) {
	run := func(args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
			"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
		)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run("init", "--quiet"); err != nil {
		return out, err
	}
	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("tracked content\n"), 0o600); err != nil {
		return err.Error(), err
	}
	if out, err := run("add", "tracked.txt"); err != nil {
		return out, err
	}
	return run("commit", "--quiet", "-m", "init")
}
