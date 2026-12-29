//go:build unix

package jobs_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/jobs"
	"github.com/ijkzen/artemis/internal/state"
)

func writeMarker(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func waitFilesExist(t *testing.T, paths []string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		missing := 0
		for _, p := range paths {
			if _, err := os.Stat(p); err != nil {
				missing++
			}
		}
		if missing == 0 {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d marker files", len(paths))
}

func startForegroundGated(t *testing.T, m *jobs.Manager, sessionID, wsID, tag string, timeoutMs int64) (*jobs.Snapshot, string, string) {
	t.Helper()
	dir := t.TempDir()
	startedFile := filepath.Join(dir, "started")
	releaseFile := filepath.Join(dir, "release")
	cmd := fmt.Sprintf("touch '%s'; while [ ! -f '%s' ]; do sleep 0.01; done; printf 'payload-%s'", startedFile, releaseFile, tag)
	snap, err := m.StartForeground(jobs.StartRequest{
		SessionID: sessionID, WorkspaceID: wsID, Command: cmd,
		ShellPath: shellPath(t), ShellArgs: []string{"-c"}, Workdir: dir, TimeoutMs: timeoutMs,
	})
	if err != nil {
		t.Fatalf("StartForeground(%s): %v", tag, err)
	}
	return snap, startedFile, releaseFile
}

func startSimpleBg(t *testing.T, m *jobs.Manager, sessionID, wsID, command string) *jobs.Snapshot {
	t.Helper()
	snap, err := m.Start(jobs.StartRequest{
		SessionID: sessionID, WorkspaceID: wsID, Command: command,
		ShellPath: shellPath(t), ShellArgs: []string{"-c"}, Workdir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("background Start(%q): %v", command, err)
	}
	return snap
}

func startSimpleFg(t *testing.T, m *jobs.Manager, sessionID, wsID, command string) *jobs.Snapshot {
	t.Helper()
	snap, err := m.StartForeground(jobs.StartRequest{
		SessionID: sessionID, WorkspaceID: wsID, Command: command,
		ShellPath: shellPath(t), ShellArgs: []string{"-c"}, Workdir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("StartForeground(%q): %v", command, err)
	}
	return snap
}

// Invariant (OpenCode V2 Job.backgroundAll, ADR-0040): converting foreground
// shells to background never consults an active-job count cap and never fails
// partway on capacity. With 20 background jobs already running in the session
// (above retired 16/session cap) all 30 foreground jobs convert in one call,
// Block callers unblock with running background acks, and all 30 complete with
// exactly one marker Put and one completed marker Update each.
func TestOpenCodeBackgroundAllConvertsAllForegroundJobsWithoutCountLimit(t *testing.T) {
	t.Parallel()
	store := &recordingBackgroundStore{}
	completions := make(chan jobs.Completion, 256)
	m := jobs.New(jobs.Options{
		Dir:             t.TempDir(),
		BackgroundStore: store,
		OnComplete: func(c jobs.Completion) bool {
			completions <- c
			return true
		},
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = m.Shutdown(ctx)
	})

	const bgBlockers = 20
	const fgJobs = 30
	for i := 0; i < bgBlockers; i++ {
		startSimpleBg(t, m, "ses_cap", "ws_cap", "sleep 30")
	}
	if got := len(m.List("ses_cap")); got != bgBlockers {
		t.Fatalf("List with %d blockers = %d, want %d", bgBlockers, got, bgBlockers)
	}

	fgSnaps := make([]*jobs.Snapshot, 0, fgJobs)
	startedFiles := make([]string, 0, fgJobs)
	releaseFiles := make([]string, 0, fgJobs)
	for i := 0; i < fgJobs; i++ {
		snap, sf, rf := startForegroundGated(t, m, "ses_cap", "ws_cap", fmt.Sprint(i), 60_000)
		fgSnaps = append(fgSnaps, snap)
		startedFiles = append(startedFiles, sf)
		releaseFiles = append(releaseFiles, rf)
	}
	waitFilesExist(t, startedFiles, 10*time.Second)

	type blockRes struct {
		snap *jobs.Snapshot
		bg   bool
		err  error
	}
	blockCh := make(chan blockRes, fgJobs)
	for _, snap := range fgSnaps {
		id := snap.ID
		go func() {
			got, bg, err := m.Block(context.Background(), "ses_cap", id)
			blockCh <- blockRes{snap: got, bg: bg, err: err}
		}()
	}

	converted, err := m.BackgroundAll("ses_cap")
	if err != nil {
		t.Fatalf("BackgroundAll returned error with %d background jobs already running: %v", bgBlockers, err)
	}
	if len(converted) != fgJobs {
		t.Fatalf("converted = %d, want all %d (no partial handoff on capacity)", len(converted), fgJobs)
	}
	convertedIDs := make(map[string]bool, fgJobs)
	convertedNotif := make(map[string]bool, fgJobs)
	for _, s := range converted {
		if s.NotificationID == "" {
			t.Fatalf("converted job %s missing NotificationID", s.ID)
		}
		convertedIDs[s.ID] = true
		convertedNotif[s.NotificationID] = true
	}
	if got := m.WorkspaceCount("ws_cap"); got != bgBlockers+fgJobs {
		t.Fatalf("WorkspaceCount after handoff = %d, want %d live background jobs", got, bgBlockers+fgJobs)
	}

	for i := 0; i < fgJobs; i++ {
		select {
		case r := <-blockCh:
			if r.err != nil || !r.bg || r.snap.Status != jobs.StatusRunning || !convertedIDs[r.snap.ID] {
				t.Fatalf("Block result = bg=%v err=%v snap=%+v, want converted running ack", r.bg, r.err, r.snap)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Block did not unblock after handoff")
		}
	}

	again, err := m.BackgroundAll("ses_cap")
	if err != nil || len(again) != 0 {
		t.Fatalf("second BackgroundAll = %d (%v), want 0 no-op", len(again), err)
	}

	for _, rf := range releaseFiles {
		writeMarker(t, rf)
	}

	gotDone := make(map[string]jobs.Completion, fgJobs)
	for i := 0; i < fgJobs; i++ {
		select {
		case c := <-completions:
			if c.Status != jobs.StatusCompleted || !strings.Contains(c.Tail, "payload-") {
				t.Fatalf("completion = %+v, want completed with payload tail", c)
			}
			if !convertedIDs[c.ID] {
				t.Fatalf("unexpected completion for non-converted job %s", c.ID)
			}
			if _, dup := gotDone[c.ID]; dup {
				t.Fatalf("duplicate OnComplete for converted job %s", c.ID)
			}
			gotDone[c.ID] = c
		case <-time.After(10 * time.Second):
			t.Fatalf("timed out waiting for converted completions (%d/%d)", i, fgJobs)
		}
	}

	// Blockers are still sleeping on sleep 30, so every marker Update recorded
	// so far belongs to the 30 converted jobs: exactly one per converted marker.
	_, puts, updates, deletes := store.snapshot()
	if len(puts) != bgBlockers+fgJobs {
		t.Fatalf("marker puts = %d, want %d (%d blocker + %d handoff)", len(puts), bgBlockers+fgJobs, bgBlockers, fgJobs)
	}
	updatesPerNotif := make(map[string]int, fgJobs)
	for _, u := range updates {
		if !convertedNotif[u.notificationID] {
			t.Fatalf("unexpected marker update for non-converted marker %s", u.notificationID)
		}
		if u.status != state.BackgroundStatusCompleted {
			t.Fatalf("converted marker update status = %s, want completed", u.status)
		}
		updatesPerNotif[u.notificationID]++
	}
	if len(updates) != fgJobs {
		t.Fatalf("marker updates before blocker cancel = %d, want %d", len(updates), fgJobs)
	}
	for notif := range convertedNotif {
		if updatesPerNotif[notif] != 1 {
			t.Fatalf("marker %s updates = %d, want 1", notif, updatesPerNotif[notif])
		}
	}
	if len(deletes) != 0 {
		t.Fatalf("manager deleted background markers itself: %v", deletes)
	}

	m.CancelSession("ses_cap")
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && m.WorkspaceCount("ws_cap") != 0 {
		time.Sleep(2 * time.Millisecond)
	}
	if got := m.WorkspaceCount("ws_cap"); got != 0 {
		t.Fatalf("WorkspaceCount after cancelling all = %d, want 0 (no leaked active count)", got)
	}
}

// Invariant (OpenCode V2 consume() retention eligibility, ADR-0040): while
// background completions have not confirmed durable delivery
// (deliveryPending == true, including failed OnComplete results), the
// RecentFinished cap never evicts them even under 30 consumed foreground
// results in the same session. Once delivered, consumed background history IS
// trimmed to RecentFinished while failed-delivery jobs still stay, and log
// files of evicted entries remain on disk.
func TestOpenCodeRetentionProtectsUndeliveredBackgroundAndTrimsOnlyConsumed(t *testing.T) {
	t.Parallel()

	const recentCap = 3
	store := &recordingBackgroundStore{}
	enteredCB := make(chan string, 128)
	phaseGate := make(chan struct{})
	var gateOnce sync.Once
	closeGate := func() { gateOnce.Do(func() { close(phaseGate) }) }

	var failMu sync.RWMutex
	failIDs := map[string]bool{}

	m := jobs.New(jobs.Options{
		Dir:             t.TempDir(),
		Limits:          jobs.Limits{RecentFinished: recentCap},
		BackgroundStore: store,
		OnComplete: func(c jobs.Completion) bool {
			enteredCB <- c.ID
			<-phaseGate
			failMu.RLock()
			fail := failIDs[c.ID]
			failMu.RUnlock()
			return !fail
		},
	})
	t.Cleanup(func() {
		closeGate()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = m.Shutdown(ctx)
	})

	bgSnaps := make([]*jobs.Snapshot, 0, 5)
	bgIDs := make(map[string]bool, 5)
	for i := 0; i < 5; i++ {
		s := startSimpleBg(t, m, "ses_mix", "ws_mix", "printf bg-out")
		bgSnaps = append(bgSnaps, s)
		bgIDs[s.ID] = true
	}
	// All 5 background jobs must have entered OnComplete and be blocked on
	// phaseGate before phase 1 assertions, so all 5 are provably undelivered.
	seenEntered := make(map[string]bool, 5)
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	for len(seenEntered) < 5 {
		select {
		case id := <-enteredCB:
			if !bgIDs[id] {
				t.Fatalf("OnComplete for unknown background job %s", id)
			}
			seenEntered[id] = true
		case <-timer.C:
			t.Fatalf("only %d/5 background jobs entered OnComplete before deadline", len(seenEntered))
		}
	}

	// 30 foreground jobs finish AND are consumed via Block in the same session.
	for i := 0; i < 30; i++ {
		fg := startSimpleFg(t, m, "ses_mix", "ws_mix", "printf fg-out")
		snap, bg, err := m.Block(context.Background(), "ses_mix", fg.ID)
		if err != nil || bg || snap.Status != jobs.StatusCompleted {
			t.Fatalf("foreground Block #%d = bg=%v err=%v status=%v", i, bg, err, snap)
		}
	}

	// Pure foreground jobs must never appear in List; all 5 background jobs must
	// still be readable even though consumed foreground history overflowed 3.
	list := m.List("ses_mix")
	if len(list) != 5 {
		t.Fatalf("List after 30 consumed foreground jobs = %d entries, want 5 background jobs only", len(list))
	}
	for _, item := range list {
		if !bgIDs[item.ID] {
			t.Fatalf("List contains unexpected item %s", item.ID)
		}
	}
	for _, s := range bgSnaps {
		detail, err := m.Get("ses_mix", s.ID)
		if err != nil || detail.Status != jobs.StatusCompleted || !strings.Contains(detail.Output, "bg-out") {
			t.Fatalf("protected undelivered background Get(%s) = %+v err=%v", s.ID, detail, err)
		}
	}
	_, _, updates, deletes := store.snapshot()
	if len(updates) != 5 || len(deletes) != 0 {
		t.Fatalf("store calls during phase 1: updates=%d (want 5) deletes=%d (want 0)", len(updates), len(deletes))
	}

	// Choose 3 jobs whose OnComplete will report failed delivery (returns false)
	// and 2 that report successful delivery, then release OnComplete.
	protectedIDs := []string{bgSnaps[0].ID, bgSnaps[1].ID, bgSnaps[2].ID}
	protectedSet := map[string]bool{}
	failMu.Lock()
	for _, id := range protectedIDs {
		protectedSet[id] = true
		failIDs[id] = true
	}
	failMu.Unlock()
	closeGate()

	// Six additional background jobs whose delivery all succeeds.
	deliveredIDs := make([]string, 0, 8)
	for id := range bgIDs {
		if !protectedSet[id] {
			deliveredIDs = append(deliveredIDs, id)
		}
	}
	morePaths := make(map[string]string, 6)
	for i := 0; i < 6; i++ {
		s := startSimpleBg(t, m, "ses_mix", "ws_mix", "printf bg-more")
		deliveredIDs = append(deliveredIDs, s.ID)
		morePaths[s.ID] = s.OutputPath
	}

	// Poll until consumed delivered history trims List to exact steady state:
	// 3 protected undelivered + RecentFinished(3) delivered consumed = 6.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if len(m.List("ses_mix")) == recentCap+len(protectedIDs) {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	finalList := m.List("ses_mix")
	if len(finalList) != recentCap+len(protectedIDs) {
		t.Fatalf("final List len = %d, want %d (3 protected + 3 consumed cap)", len(finalList), recentCap+len(protectedIDs))
	}
	present := make(map[string]bool, len(finalList))
	for _, item := range finalList {
		present[item.ID] = true
	}
	for _, id := range protectedIDs {
		if !present[id] {
			t.Fatalf("failed-delivery background job %s was evicted from List", id)
		}
		if _, err := m.Get("ses_mix", id); err != nil {
			t.Fatalf("failed-delivery background job %s Get err = %v, want readable", id, err)
		}
	}
	survivingDelivered, evictedDelivered := 0, 0
	for _, id := range deliveredIDs {
		_, err := m.Get("ses_mix", id)
		switch {
		case err == nil:
			survivingDelivered++
		case errors.Is(err, jobs.ErrNotFound):
			evictedDelivered++
		default:
			t.Fatalf("unexpected Get error for %s: %v", id, err)
		}
	}
	if survivingDelivered != recentCap || evictedDelivered != len(deliveredIDs)-recentCap {
		t.Fatalf("delivered consumed survival = %d, evicted = %d, want %d and %d (cap actually enforced)",
			survivingDelivered, evictedDelivered, recentCap, len(deliveredIDs)-recentCap)
	}

	// Evicted entries leave their log files on disk (never unlinked by forget).
	checkedDiskFiles := 0
	for _, id := range deliveredIDs {
		if present[id] {
			continue
		}
		path := morePaths[id]
		if path == "" {
			continue
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("evicted job log file %s removed from disk: %v", path, err)
		}
		checkedDiskFiles++
	}
	if checkedDiskFiles == 0 {
		t.Fatal("vacuous disk-retention check: expected at least one evicted job with known log path")
	}
	_, _, _, deletesAfter := store.snapshot()
	if len(deletesAfter) != 0 {
		t.Fatalf("manager deleted durable background markers: %v", deletesAfter)
	}
}

// Invariant (OpenCode Job.block consume-on-finished): a foreground result is
// consumed only when Block hands it to a caller, never at process exit, and
// consumed history order is first-consumption order (not start/exit order).
func TestOpenCodeForegroundConsumedInBlockOrderNotExitOrder(t *testing.T) {
	t.Parallel()

	var fgNotifies atomic.Int64
	m := jobs.New(jobs.Options{
		Dir:    t.TempDir(),
		Limits: jobs.Limits{RecentFinished: 2},
		OnComplete: func(c jobs.Completion) bool {
			fgNotifies.Add(1)
			return true
		},
	})
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	const n = 5
	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		s := startSimpleFg(t, m, "ses_order", "ws_order", fmt.Sprintf("printf 'v%d'", i))
		ids = append(ids, s.ID)
	}

	// All 5 processes must reach terminal state BEFORE any Block call.
	deadline := time.Now().Add(10 * time.Second)
	for {
		terminal := 0
		for _, id := range ids {
			detail, err := m.Get("ses_order", id)
			if err != nil {
				t.Fatalf("Get(%s) before consumption failed (unconsumed result evicted at exit?): %v", id, err)
			}
			if detail.Status != jobs.StatusRunning {
				terminal++
			}
		}
		if terminal == n {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d/%d foreground processes reached terminal state", terminal, n)
		}
		time.Sleep(2 * time.Millisecond)
	}

	// With RecentFinished=2 and 5 finished-but-unconsumed results, ALL 5 must
	// still be readable with exact output (exit must not consume/trim them).
	for i, id := range ids {
		detail, err := m.Get("ses_order", id)
		if err != nil {
			t.Fatalf("unconsumed finished foreground #%d evicted by RecentFinished=2: %v", i, err)
		}
		if want := fmt.Sprintf("v%d", i); detail.Output != want {
			t.Fatalf("Get(%s) output = %q, want exact %q", id, detail.Output, want)
		}
	}

	// Consume in reverse order [4,3,2,1,0]. consumeForegroundLocked runs
	// synchronously inside Block before it returns, so after all 5 Block calls
	// the only remaining IDs are the last two consumed: ids[1] then ids[0].
	for _, idx := range []int{4, 3, 2, 1, 0} {
		snap, bg, err := m.Block(context.Background(), "ses_order", ids[idx])
		if err != nil || bg || snap.Status != jobs.StatusCompleted {
			t.Fatalf("Block(ids[%d]) = status=%v bg=%v err=%v", idx, snap, bg, err)
		}
	}
	for _, idx := range []int{1, 0} {
		detail, err := m.Get("ses_order", ids[idx])
		if err != nil || detail.Output != fmt.Sprintf("v%d", idx) {
			t.Fatalf("expected surviving last-consumed ids[%d] missing or wrong: %+v err=%v", idx, detail, err)
		}
	}
	for _, idx := range []int{4, 3, 2} {
		if _, err := m.Get("ses_order", ids[idx]); !errors.Is(err, jobs.ErrNotFound) {
			t.Fatalf("expected trimmed earlier-consumed ids[%d] Get err = %v, want ErrNotFound", idx, err)
		}
	}
	if got := m.List("ses_order"); len(got) != 0 {
		t.Fatalf("pure foreground jobs listed as background: %+v", got)
	}
	if got := fgNotifies.Load(); got != 0 {
		t.Fatalf("unconverted foreground emitted %d OnComplete calls, want 0", got)
	}
}

// Invariant: under concurrent BackgroundAll calls, natural fast process exit,
// and concurrent Block callers, every job converted by at least one
// BackgroundAll produces exactly one OnComplete and exactly one completed
// marker update, and no unconverted job emits OnComplete.
func TestOpenCodeConcurrentHandoffExitAndBlockDeliverEachConvertedOnce(t *testing.T) {
	t.Parallel()

	store := &recordingBackgroundStore{}
	cbDone := make(chan string, 512)
	m := jobs.New(jobs.Options{
		Dir:             t.TempDir(),
		Limits:          jobs.Limits{RecentFinished: 5},
		BackgroundStore: store,
		OnComplete: func(c jobs.Completion) bool {
			cbDone <- c.ID
			return true
		},
	})
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	const rounds = 10
	const gatedPerRound = 6
	const perRound = 12
	allConvIDs := make(map[string]bool, rounds*perRound)
	for round := 0; round < rounds; round++ {
		sessionID := fmt.Sprintf("ses_race_%d", round)
		jobsInRound := make([]*jobs.Snapshot, 0, perRound)
		startedFiles := make([]string, 0, gatedPerRound)
		releaseFiles := make([]string, 0, gatedPerRound)
		for i := 0; i < gatedPerRound; i++ {
			s, sf, rf := startForegroundGated(t, m, sessionID, "ws_race", fmt.Sprintf("g%d_%d", round, i), 60_000)
			jobsInRound = append(jobsInRound, s)
			startedFiles = append(startedFiles, sf)
			releaseFiles = append(releaseFiles, rf)
		}
		for i := gatedPerRound; i < perRound; i++ {
			jobsInRound = append(jobsInRound, startSimpleFg(t, m, sessionID, "ws_race",
				fmt.Sprintf("printf 'r%d_%d'", round, i)))
		}
		waitFilesExist(t, startedFiles, 10*time.Second)

		convMu := sync.Mutex{}
		convSet := make(map[string]bool, perRound)
		runHandoff := func(wg *sync.WaitGroup) {
			defer wg.Done()
			converted, err := m.BackgroundAll(sessionID)
			if err != nil {
				t.Errorf("BackgroundAll: %v", err)
				return
			}
			convMu.Lock()
			for _, s := range converted {
				convSet[s.ID] = true
			}
			convMu.Unlock()
		}
		var convWG sync.WaitGroup
		convWG.Add(3)
		go runHandoff(&convWG)
		go runHandoff(&convWG)
		go runHandoff(&convWG)

		var blockWG sync.WaitGroup
		blockErrMu := sync.Mutex{}
		blockErrs := make(map[string]error, perRound)
		for _, s := range jobsInRound {
			id := s.ID
			blockWG.Add(1)
			go func() {
				defer blockWG.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				snap, _, err := m.Block(ctx, sessionID, id)
				if err == nil && snap == nil {
					err = errors.New("Block returned nil snapshot with nil error")
				}
				blockErrMu.Lock()
				blockErrs[id] = err
				blockErrMu.Unlock()
			}()
		}
		// All three BackgroundAll calls complete BEFORE gated jobs are released,
		// so all gatedPerRound gated jobs are provably converted every round.
		convWG.Wait()
		for _, rf := range releaseFiles {
			writeMarker(t, rf)
		}
		blockWG.Wait()

		// Block was called in goroutines without a start-order guarantee. If a
		// job already converted, delivered its completion, and aged out of the
		// 5-entry consumed history before its goroutine first looked it up,
		// Block legitimately reports ErrNotFound. ErrNotFound for a job NOT in
		// convSet would mean an unconverted foreground job vanished — fatal.
		for id, err := range blockErrs {
			if err == nil {
				continue
			}
			if errors.Is(err, jobs.ErrNotFound) && convSet[id] {
				continue
			}
			t.Fatalf("round %d: Block(%s) err=%v (in converted set=%v), want nil or post-delivery trim", round, id, err, convSet[id])
		}

		// All 12 processes reach terminal status.
		deadline := time.Now().Add(10 * time.Second)
		for {
			terminal := 0
			for _, s := range jobsInRound {
				detail, err := m.Get(sessionID, s.ID)
				if errors.Is(err, jobs.ErrNotFound) {
					// Already consumed via Block and trimmed from memory history.
					terminal++
					continue
				}
				if err == nil && detail.Status != jobs.StatusRunning {
					terminal++
				}
			}
			if terminal == perRound {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("round %d: only %d/%d processes terminal", round, terminal, perRound)
			}
			time.Sleep(2 * time.Millisecond)
		}

		// Every job in convSet must deliver OnComplete once and only once.
		gotIDs := make(map[string]int, len(convSet))
		for i := 0; i < len(convSet); i++ {
			select {
			case id := <-cbDone:
				gotIDs[id]++
			case <-time.After(10 * time.Second):
				t.Fatalf("round %d: received %d/%d converted OnComplete callbacks", round, i, len(convSet))
			}
		}
		for id, count := range gotIDs {
			if !convSet[id] || count != 1 {
				t.Fatalf("round %d: OnComplete id=%s count=%d (converted=%v)", round, id, count, convSet[id])
			}
		}
		select {
		case extra := <-cbDone:
			t.Fatalf("round %d: extra unexpected OnComplete for unconverted job %s", round, extra)
		default:
		}

		if len(convSet) < gatedPerRound {
			t.Fatalf("round %d: converted %d jobs, want at least %d gated jobs", round, len(convSet), gatedPerRound)
		}
		if m.WorkspaceCount("ws_race") != 0 {
			t.Fatalf("round %d: WorkspaceCount for ws_race != 0 with all processes terminal", round)
		}
		convMu.Lock()
		for id := range convSet {
			allConvIDs[id] = true
		}
		convMu.Unlock()
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if countCompletedMarkerUpdates(store) >= len(allConvIDs) {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	if got := countCompletedMarkerUpdates(store); got != len(allConvIDs) || len(allConvIDs) == 0 {
		t.Fatalf("completed marker updates across rounds = %d, want exact %d distinct converted jobs", got, len(allConvIDs))
	}
	for jobID, count := range completedMarkerUpdatesByJob(store) {
		if count != 1 || !allConvIDs[jobID] {
			t.Fatalf("job %s completed marker updates = %d (converted=%v), want 1", jobID, count, allConvIDs[jobID])
		}
	}
}

func completedMarkerUpdatesByJob(store *recordingBackgroundStore) map[string]int {
	_, puts, updates, _ := store.snapshot()
	putJobByNotif := make(map[string]string, len(puts))
	for _, p := range puts {
		putJobByNotif[p.NotificationID] = p.JobID
	}
	out := make(map[string]int)
	for _, u := range updates {
		jobID := putJobByNotif[u.notificationID]
		if jobID != "" && u.status == state.BackgroundStatusCompleted {
			out[jobID]++
		}
	}
	return out
}

func countCompletedMarkerUpdates(store *recordingBackgroundStore) int {
	return len(completedMarkerUpdatesByJob(store))
}
