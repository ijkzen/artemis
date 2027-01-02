package agent

import (
	"context"
	"time"

	"github.com/ijkzen/artemis/internal/state"
)

const (
	// scheduleEligibilityTimeout bounds one off-loop eligibility SQL probe. It
	// matches the legacy per-check 5s context budget used by hasRunnable and
	// canRecover.
	scheduleEligibilityTimeout = 5 * time.Second
	// maxConcurrentScheduleChecks caps concurrent per-session eligibility SQL
	// probes. Together with strict at-most-one-probe-per-session serialization
	// (state[sid] == 2 below), one slow session's query occupies at most ONE of
	// these workers and ONE connection from s.Read's 4-connection pool
	// (internal/state/db.go) no matter how many wakes it receives while stalled.
	maxConcurrentScheduleChecks = 4
	// scheduleCmdDrainBurst caps non-blocking command/result draining per loop
	// iteration so bursts coalesce into single checks per session without
	// starving result application under a continuous command stream.
	scheduleCmdDrainBurst = 256
)

type wakeCmd struct {
	sessionID   string
	workspaceID string
	// bypassItemID names one pending item allowed to run despite a paused
	// queue (ZCode keepQueueAndSend); empty is an ordinary wake.
	bypassItemID string
}

// resumeCmd asks the scheduler to start a recovery actor for a claimed
// session, even when no pending inbox item remains to deliver.
type resumeCmd struct {
	sessionID   string
	workspaceID string
}

type doneCmd struct {
	sessionID   string
	workspaceID string
	// pause keeps the session from auto-starting pending items after an
	// interruption; a later wake resumes it.
	pause bool
}

type scheduleCheckItem struct {
	sessionID    string
	workspaceID  string
	recovery     bool
	bypassItemID string
	gen          uint64
}

type scheduleCheckResult struct {
	item scheduleCheckItem
	elig state.ScheduleEligibility
	err  error
}

// scheduleItemRunnable applies admission eligibility to one snapshot with pure
// in-memory state, mirroring legacy hasRunnable / canRecover precedence:
//   - recovery (resumeCmd): starts unless InboxPaused (legacy canRecover).
//   - non-recovery: pending move or compaction control wins first (even while
//     paused or edit-locked, so execute can apply the control). Otherwise a
//     non-empty bypassItemID may run through InboxPaused when it is itself an
//     unlocked pending item; all other cases stop at InboxPaused.
//
// Locks are evaluated NOW on the loop goroutine, never snapshotted in SQL.
func scheduleItemRunnable(elig state.ScheduleEligibility, recovery bool, locks InboxLocks, sessionID string, bypassItemID ...string) bool {
	if recovery {
		return !elig.InboxPaused
	}
	if elig.MoveControl || elig.CompactionControl {
		return true
	}
	if len(bypassItemID) > 0 && bypassItemID[0] != "" {
		want := bypassItemID[0]
		for _, itemID := range elig.PendingItemIDs {
			if itemID == want && (locks == nil || locks.Held(sessionID, itemID) == "") {
				return true
			}
		}
		return false
	}
	if elig.InboxPaused {
		return false
	}
	for _, itemID := range elig.PendingItemIDs {
		if locks == nil || locks.Held(sessionID, itemID) == "" {
			return true
		}
	}
	return false
}

// runScheduleCheck performs one session's single-SQL eligibility read off the
// loop. Its result channel is buffered above the maximum worker count so this
// send can never block, even if loop already exited on shutdown. All SQL and
// payload-free row scanning finish before the result is sent.
func (r *Runtime) runScheduleCheck(item scheduleCheckItem, results chan<- scheduleCheckResult) {
	defer r.schedCheckWG.Done()
	ctx, cancel := context.WithTimeout(r.ctx, scheduleEligibilityTimeout)
	elig, err := r.store.ReadScheduleEligibility(ctx, item.sessionID)
	cancel()
	results <- scheduleCheckResult{item: item, elig: elig, err: err}
}

// loop owns all scheduling state. State lives in this goroutine, so no lock
// guards scheduling maps, generations or in-flight counts, and loop itself
// executes zero SQL (P2-1, ADR-0038). Durable eligibility snapshots are fetched
// by bounded off-loop probes and applied back on this goroutine.
//
// Per-session scheduling state is one of three states:
//   - untracked (absent from state map): no queued entry and no probe in flight.
//     gen, state and lastWS entries are all deleted in this state, so idle
//     sessions leave zero scheduler bookkeeping map entries (and deleting gen
//     is ABA-safe precisely because no probe for that session is in flight).
//   - state == 1 (queued): exactly one entry in checkQueue (FIFO); new wakes
//     only bump gen (and set sticky recovering if resumeCmd) and coalesce into
//     that one entry.
//   - state == 2 (probing): exactly one probe goroutine running for this
//     session. New wakes only bump gen and DO NOT append to checkQueue or spawn
//     a concurrent probe. Because loop only spawns the next probe for this
//     session after receiving and handling the prior probe's result on loop
//     (after the prior worker's SQL already finished), SQL probes for the same
//     session never overlap in time — strictly serial per session.
//
// Admission semantics are unchanged from OpenCode V2 / legacy Artemis: no
// global or per-workspace execution quota and no cross-workspace round-robin;
// every idle session with runnable work starts immediately. Only one execution
// runs per session; `r.active` under `r.mu` in startActorMode enforces that
// single-actor bound atomically.
func (r *Runtime) loop() {
	defer func() {
		// Only loop ever calls schedCheckWG.Add (inside dispatch below), and
		// loop stops dispatching before entering this defer, so Wait can never
		// race a concurrent Add. Every worker sends exactly one buffered result
		// before Done, so close(r.loopDone) implies all probe SQL has returned.
		r.schedCheckWG.Wait()
		close(r.loopDone)
	}()

	const (
		schedQueued  uint8 = 1
		schedProbing uint8 = 2
	)
	stateMap := map[string]uint8{} // absent = idle/untracked
	gen := map[string]uint64{}     // intent generation per tracked session (deleted when idle)
	lastWS := map[string]string{}  // latest workspaceID for coalesced/requeued checks
	recovering := map[string]bool{}
	bypassItem := map[string]string{}
	wokeWhileActive := map[string]bool{}
	checkQueue := make([]scheduleCheckItem, 0, 64)
	inflightChecks := 0
	// Buffer comfortably above maxConcurrentScheduleChecks: a worker only sends
	// once and at most inflightChecks (<= maxConcurrentScheduleChecks) results
	// can be outstanding, so workers never block on this send.
	resultsCh := make(chan scheduleCheckResult, maxConcurrentScheduleChecks*4)

	clearIdleMaps := func(sessionID string) {
		// Transition to untracked idle: all five per-session bookkeeping maps
		// are cleared together. recovering and bypassItem stay sticky across
		// queued, probing and stale-requeue transitions and are consumed ONLY
		// on an untracked idle transition (gen-matched result, r.Active skip,
		// or shutdown), never at probe dispatch.
		delete(stateMap, sessionID)
		delete(gen, sessionID)
		delete(lastWS, sessionID)
		delete(recovering, sessionID)
		delete(bypassItem, sessionID)
	}

	enqueue := func(workspaceID, sessionID string, recovery bool, bypassItemID string) {
		// A newer intent supersedes any in-flight probe's generation. At most
		// one queue entry and at most one in-flight probe per session.
		gen[sessionID]++
		lastWS[sessionID] = workspaceID
		if recovery {
			recovering[sessionID] = true
		}
		if bypassItemID != "" {
			bypassItem[sessionID] = bypassItemID
		}
		switch stateMap[sessionID] {
		case schedQueued:
			return // already one entry in checkQueue; gen bumped above
		case schedProbing:
			// Probe already in flight for this session: do not queue or spawn
			// a concurrent probe. When that probe's result arrives on loop,
			// gen[sid] != dispatched gen re-queues one fresh check.
			return
		default:
			stateMap[sessionID] = schedQueued
			checkQueue = append(checkQueue, scheduleCheckItem{sessionID: sessionID, workspaceID: workspaceID, bypassItemID: bypassItem[sessionID]})
		}
	}

	dispatch := func() {
		for inflightChecks < maxConcurrentScheduleChecks && len(checkQueue) > 0 {
			next := checkQueue[0]
			checkQueue[0] = scheduleCheckItem{} // drop string refs from backing array
			checkQueue = checkQueue[1:]
			if len(checkQueue) == 0 {
				checkQueue = checkQueue[:0]
			}
			if r.Active(next.sessionID) {
				// Running actor owns the session (legacy startReady skipped
				// active sessions after consuming recovering). clearIdleMaps
				// consumes recovering; ABA-safe (no probe in flight).
				clearIdleMaps(next.sessionID)
				continue
			}
			// Do NOT delete recovering at probe dispatch: SQL is still in
			// flight and no recovery actor has started yet.
			isRecovery := recovering[next.sessionID]
			stateMap[next.sessionID] = schedProbing
			item := scheduleCheckItem{
				sessionID:    next.sessionID,
				workspaceID:  next.workspaceID,
				recovery:     isRecovery,
				bypassItemID: bypassItem[next.sessionID],
				gen:          gen[next.sessionID],
			}
			inflightChecks++
			r.schedCheckWG.Add(1)
			go r.runScheduleCheck(item, resultsCh)
		}
	}

	applyResult := func(res scheduleCheckResult) {
		inflightChecks--
		sid := res.item.sessionID
		// This session's only probe has finished all SQL and delivered its
		// result: it is no longer probing. Only loop mutates stateMap here.
		delete(stateMap, sid)

		if r.ctx.Err() != nil {
			clearIdleMaps(sid)
			return
		}
		if gen[sid] != res.item.gen {
			// Newer intent arrived while the probe was in flight: never apply
			// the stale snapshot; re-queue exactly one fresh check with the
			// latest generation and workspace (and any sticky recovering flag
			// that was set by a resumeCmd while probing).
			stateMap[sid] = schedQueued
			checkQueue = append(checkQueue, scheduleCheckItem{
				sessionID: sid, workspaceID: lastWS[sid], bypassItemID: bypassItem[sid],
			})
			return
		}
		// No newer intent since this probe was dispatched: authoritative
		// decision point. Clear tracking (including sticky recovering) into
		// untracked idle before applying its snapshotted recovery flag.
		recFlag := res.item.recovery
		clearIdleMaps(sid)
		if res.err != nil {
			// Match legacy failure behavior: do not start on a failed read and
			// do not hot-retry. A later wake/done/resume re-runs the check.
			r.log.Warn("agent: read schedule eligibility", "session", sid, "error", res.err)
			return
		}
		if scheduleItemRunnable(res.elig, recFlag, r.opts.Locks, sid, res.item.bypassItemID) {
			// startActorMode atomically re-checks r.active, r.closed, r.paused
			// and r.deleting under r.mu; execute also re-checks InboxPaused,
			// bypassItemID, pending items and edit locks inside the actor.
			r.startActorMode(sid, res.item.workspaceID, recFlag, res.item.bypassItemID)
		}
	}

	handleCmd := func(command any) {
		switch cmd := command.(type) {
		case wakeCmd:
			if r.Active(cmd.sessionID) {
				// The running actor picks steers up itself; remember the wake so
				// an interrupt or drain boundary does not strand the new item.
				wokeWhileActive[cmd.sessionID] = true
				return
			}
			enqueue(cmd.workspaceID, cmd.sessionID, false, cmd.bypassItemID)
		case resumeCmd:
			if r.Active(cmd.sessionID) {
				return
			}
			enqueue(cmd.workspaceID, cmd.sessionID, true, "")
		case doneCmd:
			woke := wokeWhileActive[cmd.sessionID]
			delete(wokeWhileActive, cmd.sessionID)
			// An interrupt without a new wake holds remaining work until the
			// next explicit resume/wake. Unlike legacy doneCmd (which ran
			// hasRunnable twice: once inline and once in startReady), enqueue
			// schedules at most one off-loop eligibility check.
			hold := cmd.pause && !woke
			if !hold && !r.Active(cmd.sessionID) {
				enqueue(cmd.workspaceID, cmd.sessionID, false, "")
			}
		}
	}

	for {
		dispatch()
		select {
		case <-r.ctx.Done():
			return
		case res := <-resultsCh:
			applyResult(res)
		case command := <-r.cmds:
			handleCmd(command)
			// Non-blocking burst drain: coalesces wake/done bursts into one
			// queued check per session and applies ready results promptly.
		drainLoop:
			for n := 0; n < scheduleCmdDrainBurst; n++ {
				select {
				case <-r.ctx.Done():
					return
				case res := <-resultsCh:
					applyResult(res)
				case next := <-r.cmds:
					handleCmd(next)
				default:
					break drainLoop
				}
			}
		}
	}
}
