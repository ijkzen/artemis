//go:build unix

package jobs_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/jobs"
)

func startShellJob(t *testing.T, m *jobs.Manager, fg bool, session, cmd string) *jobs.Snapshot {
	t.Helper()
	req := jobs.StartRequest{
		SessionID: session, WorkspaceID: "ws-envelope", Command: cmd,
		ShellPath: shellPath(t), ShellArgs: []string{"-c"}, Workdir: t.TempDir(),
	}
	var snap *jobs.Snapshot
	var err error
	if fg {
		snap, err = m.StartForeground(req)
	} else {
		snap, err = m.Start(req)
	}
	if err != nil {
		t.Fatalf("start job (fg=%v): %v", fg, err)
	}
	return snap
}

func blockForeground(t *testing.T, m *jobs.Manager, session string, snap *jobs.Snapshot) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	got, bg, err := m.Block(ctx, session, snap.ID)
	if err != nil || bg {
		t.Fatalf("Block(fg) = bg=%v err=%v, want clean foreground completion", bg, err)
	}
	if got.Status == jobs.StatusRunning {
		t.Fatalf("Block returned running snapshot: %+v", got)
	}
}

// Invariant: foreground shell processes are tracked in the process envelope
// without consuming background job slots, their counts settle before Block
// unblocks, and finished foreground jobs obey RecentFinished retention so
// m.byID/m.bySession do not accumulate them unboundedly per session.
func TestForegroundProcessEnvelopeCountsAndRecentFinishedRetention(t *testing.T) {
	t.Parallel()
	m := jobs.New(jobs.Options{Limits: jobs.Limits{ActivePerSession: 2, ActiveGlobal: 2, RecentFinished: 2}})
	defer func() { _ = m.Shutdown(context.Background()) }()
	const sid = "ses_fg_envelope"

	// 3 concurrent foreground processes exceed ActiveGlobal=2 (background slots)
	// without failing, and are visible in process stats.
	running := []*jobs.Snapshot{
		startShellJob(t, m, true, sid, "sleep 30"),
		startShellJob(t, m, true, sid, "sleep 30"),
		startShellJob(t, m, true, sid, "sleep 30"),
	}
	ps := m.ProcessStats()
	if ps.ForegroundGlobal != 3 || ps.BackgroundGlobal != 0 || ps.TotalGlobal != 3 || ps.ForegroundBySession[sid] != 3 {
		t.Fatalf("ProcessStats with 3 foreground = %+v, want fg=3 bg=0 total=3", ps)
	}
	// Background cap is NOT eaten by foreground jobs: 2 background jobs still fit.
	startShellJob(t, m, false, sid, "sleep 30")
	startShellJob(t, m, false, sid, "sleep 30")
	if _, err := m.Start(jobs.StartRequest{
		SessionID: sid, WorkspaceID: "ws-envelope", Command: "sleep 30",
		ShellPath: shellPath(t), ShellArgs: []string{"-c"}, Workdir: t.TempDir(),
	}); !errors.Is(err, jobs.ErrLimit) {
		t.Fatalf("3rd background job error = %v, want ErrLimit (ActiveGlobal=2 background slots)", err)
	}
	ps = m.ProcessStats()
	if ps.ForegroundGlobal != 3 || ps.BackgroundGlobal != 2 || ps.TotalGlobal != 5 {
		t.Fatalf("ProcessStats after 2 background = %+v, want fg=3 bg=2 total=5", ps)
	}

	m.CancelSession(sid)
	for _, snap := range running {
		// Unconverted foreground Block after cancel joins its exit.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, _, _ = m.Block(ctx, sid, snap.ID)
		cancel()
	}
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 10*time.Second)
	if err := m.Shutdown(shutCtx); err != nil {
		shutCancel()
		t.Fatalf("Shutdown after cancel: %v", err)
	}
	shutCancel()
	ps = m.ProcessStats()
	if ps.ForegroundGlobal != 0 || ps.BackgroundGlobal != 0 || ps.TotalGlobal != 0 {
		t.Fatalf("ProcessStats after Shutdown = %+v, want all 0 (no leaked counts)", ps)
	}

	// Fresh manager for RecentFinished retention check on foreground jobs.
	m2 := jobs.New(jobs.Options{Limits: jobs.Limits{RecentFinished: 2}})
	defer func() { _ = m2.Shutdown(context.Background()) }()
	const sid2 = "ses_fg_retention"
	var snaps []*jobs.Snapshot
	for i := 0; i < 5; i++ {
		s := startShellJob(t, m2, true, sid2, "true")
		snaps = append(snaps, s)
		blockForeground(t, m2, sid2, s)
		// Counter for this foreground job must already be zero on Block return.
		if got := m2.ProcessStats().ForegroundGlobal; got != 0 {
			t.Fatalf("after Block #%d returned, ForegroundGlobal = %d, want 0 (settled before done close)", i, got)
		}
	}
	// Oldest 3 must be forgotten from byID (Get returns ErrNotFound); newest 2 readable.
	for i := 0; i < 3; i++ {
		if _, err := m2.Get(sid2, snaps[i].ID); !errors.Is(err, jobs.ErrNotFound) {
			t.Errorf("Get(old finished foreground #%d) err = %v, want ErrNotFound (RecentFinished=2 retention)", i, err)
		}
	}
	for i := 3; i < 5; i++ {
		if _, err := m2.Get(sid2, snaps[i].ID); err != nil {
			t.Errorf("Get(recent finished foreground #%d) err = %v, want nil", i, err)
		}
	}
	// Finished unconverted foreground jobs still never appear in background List.
	if got := m2.List(sid2); len(got) != 0 {
		t.Errorf("List(session) = %v, want empty for unconverted foreground jobs", got)
	}
}

// Invariant: BackgroundAll enforces background active caps and transfers slot
// counts from foreground to background atomically; rejected conversions leave
// the foreground job untouched, and converted completions release bg counts.
func TestBackgroundAllEnforcesCapsAndTransfersCounts(t *testing.T) {
	t.Parallel()
	m := jobs.New(jobs.Options{Limits: jobs.Limits{ActivePerSession: 2, ActiveGlobal: 2, RecentFinished: 5}})
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = m.Shutdown(ctx)
	}()
	const sid = "ses_handoff_caps"

	startShellJob(t, m, false, sid, "sleep 30") // bg = 1
	startShellJob(t, m, true, sid, "sleep 30")
	fg2 := startShellJob(t, m, true, sid, "sleep 30")

	converted, err := m.BackgroundAll(sid)
	if !errors.Is(err, jobs.ErrLimit) {
		t.Fatalf("BackgroundAll error = %v, want ErrLimit (1 bg already running, ActivePerSession=2)", err)
	}
	if len(converted) != 1 {
		t.Fatalf("converted count = %d, want 1 before hitting cap", len(converted))
	}
	ps := m.ProcessStats()
	if ps.ForegroundGlobal != 1 || ps.BackgroundGlobal != 2 || ps.TotalGlobal != 3 || ps.ForegroundBySession[sid] != 1 {
		t.Fatalf("ProcessStats after partial handoff = %+v, want fg=1 bg=2 total=3", ps)
	}
	if list := m.List(sid); len(list) != 2 {
		t.Fatalf("background List len = %d, want 2 (original bg + converted fg)", len(list))
	}

	// Unconverted foreground job must still be running in foreground state.
	fgBlockCtx, fgCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	_, bg, blockErr := m.Block(fgBlockCtx, sid, fg2.ID)
	// Note: Block's 50ms deadline cancels fg2 by design; verify it reported
	// backgrounded=false (it was never handed off) and now exits.
	if bg || !errors.Is(blockErr, context.DeadlineExceeded) {
		t.Errorf("Block on unconverted fg = (bg=%v, err=%v), want (false, DeadlineExceeded)", bg, blockErr)
	}
	fgCancel()
	blockForeground(t, m, sid, fg2) // joins exit (already cancelled)

	// Verify remaining 2 background slots clean up via Shutdown and release counts.
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 10*time.Second)
	if err := m.Shutdown(shutCtx); err != nil {
		shutCancel()
		t.Fatalf("Shutdown: %v", err)
	}
	shutCancel()
	if ps := m.ProcessStats(); ps.TotalGlobal != 0 {
		t.Fatalf("ProcessStats after Shutdown = %+v, want all 0", ps)
	}
}

// Invariant: DeleteSession releases running foreground process counts from the
// manager envelope immediately (even though process kill is asynchronous).
func TestDeleteSessionReleasesForegroundCountsImmediately(t *testing.T) {
	t.Parallel()
	m := jobs.New(jobs.Options{})
	defer func() { _ = m.Shutdown(context.Background()) }()
	const sid = "ses_fg_delete"
	startShellJob(t, m, true, sid, "sleep 30")
	startShellJob(t, m, true, sid, "sleep 30")
	if got := m.ProcessStats().ForegroundGlobal; got != 2 {
		t.Fatalf("before DeleteSession ForegroundGlobal = %d, want 2", got)
	}
	m.DeleteSession(sid)
	if ps := m.ProcessStats(); ps.ForegroundGlobal != 0 || len(ps.ForegroundBySession) != 0 {
		t.Fatalf("immediately after DeleteSession ProcessStats = %+v, want fg=0 and empty session map", ps)
	}
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.Shutdown(shutCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}
