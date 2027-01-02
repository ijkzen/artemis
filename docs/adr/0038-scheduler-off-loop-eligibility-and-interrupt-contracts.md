# ADR-0038: SQL-free scheduler loop, bounded per-session eligibility probes, and explicit interrupt contracts

- Status: Accepted (stop-and-pause durable detail amended 2027-01-02 by [ADR-0045](0045-user-stop-queue-and-transcript-zcode-alignment.md): user stop consumes the started item instead of `inbox.reset` and pauses only while other pending queue items remain; the non-`bypass` scheduler `InboxPaused` gating, cancel-dispatch and claim-release contracts below stand)
- Date: 2026-12-29
- Scope: Phase 3 sub-item 3 (report item P2-1, `docs/research/agent-runtime-review.md` §P2-1, acceptance §5). Zero OpenAPI/`protocol/`, wire, migration, or `internal/config` key changes; `go.mod` unchanged.

## Context

Before this change `Runtime.loop` (`internal/agent/agent.go`, formerly lines 1108–1220) was a single global goroutine shared by every session in the server. On that one goroutine it ran synchronous SQLite reads on **every** command:

- `wakeCmd` / `startReady`: `hasRunnable` issued up to **4 sequential SQL round trips per session** (`HasSessionMoveControl`, `HasPendingSessionCompactionControl`, `InboxPaused`, `ListPendingItems` — plus full `InboxItem` row scan and payload decode in `ListPendingItems`) with a 5s timeout context per `hasRunnable`.
- `doneCmd` ran `hasRunnable` **twice** on the happy path: once inline (`if !hold && !r.Active && hasRunnable(...)`) and a second time inside `startReady` immediately afterwards — up to **8 sequential SQL round trips on the global loop per completed execution**.
- `r.cmds` (buffer 1024) only postponed producer blocking: while `loop` sat in a slow query, unrelated sessions' `wake` and `done` commands sat in `r.cmds`, inflating unrelated `wake→active` and `done→successor` latencies by the slow session's delay rather than their own work.
- Phase 1 measured the amplification directly (`BenchmarkRuntimeScheduling` `store-fault`, report §4.2 / §7): delaying each `inbox_items` query by `0 / 5 / 20ms` inflated 8-session round wall from `13.07ms` to `302.11ms` and `1,021.98ms` (`admit→started` p50 `2ms → 104ms → 363ms`, throughput `612.0 → 26.5 → 7.8 execs/s`).
- Why per-query sleeps multiply so strongly: `state.Store.s.Read` pool is capped at **4 connections** (`internal/state/db.go:280`, `db.SetMaxOpenConns(4)`), and a slow read (or test delay in `benchSQLConn.QueryContext`, which runs inside `QueryContext` **after** `database/sql` has checked out a pooled connection) holds its pool connection for the duration. Synchronous eligibility checks serialize those waits onto one loop goroutine and contend with session actors' own inbox reads.
- `Runtime.Interrupt` ran `DescendantSessionIDs` (`WITH RECURSIVE`) **before** `execution.cancel()` of the target execution, so stopping a running target waited on a store read. `daemon.Handler.InterruptSession` then ran a **second** `DescendantSessionIDs` query solely to pass child IDs to `jobs.CancelSession`.
- `Runtime.Shutdown` cancelled `r.ctx` and waited on `r.wg` (actors and title jobs), **not** on `loop` itself. Baseline `-race` runs of `TestSchedulerShutdownCancelsInFlightEligibilityChecks` observed `Shutdown` returning a few instructions before the blocked `hasRunnable` query's hook observed `ctx.Done()`.

## Reference findings (read at report §1.1 commits)

- **OpenCode V2** (`b020f1018b69dc539d11f7822a52ddaf5d792888`) — per-key fibers, no cross-session scheduler loop, explicit interrupt phases:
  - `packages/core/src/session/run-coordinator.ts`: `SessionRunCoordinator.make` keeps `executions: Map<Key, Execution>` manipulated only by synchronous `Effect.sync` steps. `wake` is pure `Effect.sync`: if an execution exists it sets the in-memory doorbell `execution.pendingWake` (coalesced, `"input"` subsumes `"steer"`), otherwise `start(key, ...)` forks a **new fiber per key**. There is **no global loop across keys** doing eligibility I/O. `pendingWake` is the doorbell closing the race between the last drain check and idle transition (`settle` restarts when `pendingWake` is set); comment: *"The doorbell closes the gap between a drain's last eligibility check and the idle transition, since those cannot be one atomic step."*
  - `run-coordinator.ts` `interrupt`: pure `Effect.sync` — sets `execution.stopping = true`, clears `pendingWake` (claims wakes belonging to the interrupted intent; wakes arriving *during* cleanup are new admissions and ring the doorbell again), and `fork(Fiber.interrupt(execution.owner))` fire-and-forget. Verbatim comment: *"Fire and forget: nobody benefits from waiting out cleanup here, and callers like the interrupt endpoint must acknowledge immediately even when finalizers are slow."* Interface exposes separate `interrupt` (accepted), `awaitSettlement` (`options.awaitSettlement` awaits `execution.done` of that execution only), and `awaitIdle` (follows successors).
  - `packages/core/src/session/execution.ts:111-172`: `drain` runs `store.get` and `runner.drain` (SQLite eligibility/item work) **inside that session's own fiber**; non-shutdown interrupt claim release happens in the execution's `settled` commit (`releaseOnCommit(sessionID)`), not in the interrupt ack. `SessionInbox` serializes per session with `KeyedMutex` (`inbox.ts:47` `inboxLocks`), never a global inbox mutex.
- **Codex** (`18131270fe82ef947830840eb5d6923d4b82609f`) — per-session submission loops and post-async identity re-validation:
  - `codex-rs/core/src/session/mod.rs:504` `SUBMISSION_CHANNEL_CAPACITY: usize = 512` is a **per-session** channel; `session/mod.rs:930-938` spawns `submission_loop` as a separate `tokio::spawn` **per Session**, so one session's slow handler never blocks other sessions' submission loops.
  - `codex-rs/core/src/tasks/mod.rs:537-565` `abort_all_tasks`: takes active turn under the per-session lock and calls `handle_task_abort` (cancellation) **before** clearing pending queue / follow-up scheduling; `session/mod.rs:4998-5005` `interrupt_task` aborts first and only cancels MCP startup when idle.
  - `tasks/mod.rs:452-490` `maybe_start_turn_for_pending_work_with_sub_id`: checks per-session `input_queue` in memory, and **after an async await gap re-locks `active_turn` and verifies `Arc::ptr_eq(&turn.turn_state, &turn_state)`** before committing admission — direct precedent for stamping an intent generation before async work and re-validating it before applying its result.
- **ZCode** (`82a618d43999f50b22115cfba5d602ec2c6b9e8b`): `apps/zcode-cli/packages/core/src/runtime/methods/runtime-command-queue.ts` `enqueueRuntimeCommand` only enqueues into an in-memory queue and kicks `void this.drainRuntimeCommandQueue()` guarded by a re-entrancy flag; queue admission itself is synchronous memory work, and each ZCode `AgentRuntime` owns its own queue (not one cross-session SQL-polling loop).

We adopt OpenCode's per-session isolation and doorbell discipline and Codex's post-async generation re-validation **within** Artemis's existing cross-session actor scheduler topology (`r.active` under `r.mu`, one actor per session, durable inbox claims, `doneCmd.pause` + `wokeWhileActive`), rather than replacing session actors or durable claims with OpenCode's fiber model.

## Decision

### 1. `Runtime.loop` executes zero SQL (moved to `internal/agent/scheduler.go`)

`loop` owns all scheduling bookkeeping in plain local variables touched only by its goroutine (no locks): a per-session three-state map `stateMap` (`absent` = idle/untracked, `schedQueued=1` = one entry in FIFO `checkQueue` awaiting dispatch, `schedProbing=2` = one probe goroutine currently running for this session), `gen` (per-tracked-session monotonic intent generation), `lastWS` (latest coalesced workspaceID), `recovering` (sticky resume intent kept on loop until an untracked-idle transition — never cleared at probe dispatch or stale requeue), `wokeWhileActive` (doorbell for wakes during an active execution), and `inflightChecks`.

**Per-session three-state invariant (why one slow session can never monopolize workers even under a wake storm)**:

- `enqueue` increments `gen[sid]` (and `lastWS[sid]`, plus sticky `recovering[sid]` if `recovery`) and then switches on `stateMap[sid]`:
  - `schedQueued`: return immediately — `sid` already has **one** entry in `checkQueue`, now carrying the bumped `gen`.
  - `schedProbing`: return immediately — a probe for `sid` is already in flight; **do not append to `checkQueue` and do not spawn a concurrent second probe for `sid`**. `gen[sid]` was bumped, so the in-flight probe's result will be recognized as superseded at completion.
  - `absent` (idle): set `stateMap[sid] = schedQueued`, record `gen`/`lastWS`, and append **one** entry to `checkQueue`.
- `dispatch` runs on `loop` while `inflightChecks < maxConcurrentScheduleChecks (4)` and `checkQueue` non-empty: pops one FIFO item; if `r.Active(sid)` calls `clearIdleMaps` (which deletes `stateMap`, `gen`, `lastWS` **and `recovering`** to untracked idle; ABA-safe since no probe was in flight) and continues; otherwise reads `isRecovery := recovering[sid]` **without deleting `recovering`** (recovery intent stays sticky while probe SQL is still in flight and no recovery actor has started yet), sets `stateMap[sid] = schedProbing`, stamps `item.gen = gen[sid]`, increments `inflightChecks`, does `schedCheckWG.Add(1)` and spawns an **on-demand goroutine** `go r.runScheduleCheck(...)` (never resident parked workers: zero probe goroutines when idle).
- `applyResult` runs only on `loop` when a worker's result arrives (the worker has **already finished all SQL** and sent its single result on buffered `resultsCh` before `Done`): decrements `inflightChecks`, clears `stateMap[sid]` out of `schedProbing`, then:
  - if `r.ctx.Err() != nil`: `clearIdleMaps` and return (loop is exiting).
  - if `gen[sid] != res.item.gen`: newer intent(s) arrived while this probe was in flight → **re-queue exactly one fresh check directly from the completion handler** (`stateMap[sid] = schedQueued`, append `{sid, lastWS[sid]}` to `checkQueue`, keeping latest `gen` and preserving sticky `recovering` on the map — never deleted at dispatch or during requeue) and never apply the stale snapshot.
  - otherwise (`gen[sid] == res.item.gen`): capture `recFlag := res.item.recovery` and call `clearIdleMaps(sid)` (deleting `stateMap`, `gen`, `lastWS` and `recovering` now so session returns to untracked idle with **zero** map entries left; ABA-safe because no probe for `sid` remains in flight anywhere and its SQL already completed before its result was sent), then handle `res.err` (log Warn, no start, no hot-retry) or `scheduleItemRunnable(res.elig, recFlag, ...)` → `startActorMode(sid, ws, recFlag)`.

Consequences of these invariants:
- **Strictly serial probe SQL per session**: a new probe for session `s` can never be spawned until the previous probe's result has been received on `loop` — which happens strictly after that worker's SQL has finished. Two probes' SQL for the same session never overlap in time. Combined with the global cap of 4 workers, **one slow session occupies at most ONE of the 4 workers and ONE of `s.Read`'s 4 connections for the entire stall duration, no matter how many wakes it receives** (leaving 3 workers and 3 read connections for unrelated sessions). Proven adversarially by `TestSchedulerSingleSessionAtMostOneProbeDuringStorm` (200 concurrent wakes while probe 1 held on a gate → probe count stays exactly 1 while gate closed, 4 unrelated sessions finish first, then after gate release exactly 1 coalesced follow-up probe).
- Command handling on `loop` is pure memory:
  - `wakeCmd` while `r.Active`: sets `wokeWhileActive[sid] = true` (unchanged). Otherwise `enqueue(..., recovery=false)`.
  - `resumeCmd` while `!r.Active`: `enqueue(..., recovery=true)`.
  - `doneCmd`: `woke := wokeWhileActive[sid]` (cleared); `hold := cmd.pause && !woke`; if `!hold && !r.Active` then `enqueue` **one** eligibility check — replacing legacy's two synchronous `hasRunnable` calls with at most one off-loop probe.
- After receiving a command (or one probe result), `loop` runs a **non-blocking burst drain** (`scheduleCmdDrainBurst = 256` iterations max) of `r.cmds`, `resultsCh`, and `r.ctx.Done()` so wake/done storms coalesce and ready results apply promptly. The outer `select` has **no `default` branch**, so when idle the loop blocks with zero busy-polling.
- Why per-session probes on 4 workers instead of multi-session `IN (...)` SQL batches: a multi-session batch's result only returns when its slowest member branch finishes, so one stalled session would still delay every unrelated session bundled into that `IN` list. Per-session probes keep each unrelated session's query and result independent of other sessions' latencies, and match OpenCode's per-key fibers / Codex's per-session `submission_loop` isolation model.

### 2. One SQL round trip per eligibility check (`state.Store.ReadScheduleEligibility`)

New method `ReadScheduleEligibility(ctx, sessionID) (ScheduleEligibility, error)` in `internal/state/schedule_eligibility.go`:

- Issues **one** `s.Read.QueryContext` (`UNION ALL` of at most 4 indexed branches): `session_move_controls` (`session_id = ?`), `session_compaction_controls` (`session_id = ? AND state = 'pending'`), `sessions` (`id = ?` reading `inbox_paused`), and `inbox_items` (`session_id = ? AND state = 'pending'` returning **only** `id`, `ord`, `created_ms` — no item payload columns and no JSON decoding), with outer `ORDER BY kind, ord, ms, item_id` so `PendingItemIDs` preserves exact `pendingOrder` (`ord, created_ms, id`).
- Honors `SchemaVersion` gates identically to `HasSessionMoveControl` (`>= 35`) and `HasPendingSessionCompactionControl` (`>= 36`), omitting the corresponding `UNION ALL` branch below gate versions (2, 3, or 4 branches → 2, 3, or 4 bind args).
- Missing session returns `false` flags and empty `PendingItemIDs` (matching legacy `Has*`/`InboxPaused`/`ListPendingItems`). SQL errors are returned wrapped; `state` never silently converts an SQL error into a boolean.
- Query text starts with stable marker `state.ScheduleProbeSQLComment` (`/*schedule-elig*/`). No new index or migration is needed: `session_move_controls` PK (`session_id`), `session_compaction_controls_pending`/`_active` indexes, `sessions` PK (`id`), and `inbox_items` `inbox_by_session`/`inbox_open` indexes cover all four branches (asserted with `EXPLAIN QUERY PLAN`).

### 3. Applying probe results safely (no stale negatives, no stale locks)

`scheduleItemRunnable(elig, recovery, locks, sessionID)` runs on the loop with pure in-memory inputs and exact legacy precedence:

- `recovery` (`resumeCmd`): `!elig.InboxPaused` (legacy `canRecover`).
- Non-recovery: `elig.MoveControl || elig.CompactionControl` → `true` first (controls bypass inbox pause and item edit locks so `execute` can apply them); else `elig.InboxPaused` → `false`; else any `PendingItemIDs` entry with `r.opts.Locks == nil || r.opts.Locks.Held(sid, itemID) == ""` → `true`.

Three independent guards prevent stale probe snapshots from mis-scheduling:

1. **Generation check with completion-side requeue**: results carry the `gen` stamped at dispatch. If `gen[sid]` has advanced when the result lands on `loop`, `applyResult` never applies the snapshot and directly re-queues one fresh check with the latest generation in the same loop tick (plus any sticky `recovering` flag set while probing). A stale `false` can never swallow a wake that arrived while SQL was in flight, and no dropped result relies on a separately tracked queue entry still existing. When a result matches `gen` or a queued entry is skipped because `r.Active` is true, `clearIdleMaps` deletes `stateMap`/`gen`/`lastWS`/`recovering` together so **idle sessions leave zero scheduler map entries** (deleting `gen` is ABA-safe because no probe for that session is outstanding). `startActorMode` additionally re-checks `r.active` atomically under `r.mu`.
2. **Apply-time lock check**: `InboxLocks.Held` is evaluated in memory **when the result lands on loop**, never cached from SQL time. Locks acquired or released during the SQL read take effect on that decision; lock releases also re-check via subsequent `doneCmd`/inbox signals and `execute`'s own pickup checks. `InboxLocks` godoc now explicitly requires `Held` to be a non-blocking in-memory lookup with no store I/O.
3. **Actor-side re-validation (existing)**: `startActorMode` re-checks `r.active`, `r.closed`, `r.paused`, `r.deleting` under `r.mu`; `execute` already re-reads `InboxPaused`, `ListPendingItems` and `locked` on first pickup (`execution.go:264-291`) and applies pending move/compaction controls before delivery.

Error handling on a failed probe: when `r.ctx` is still live, log `Warn("agent: read schedule eligibility", ...)` and **do not start and do not hot-retry**. A later `wake`/`done`/`resume` re-runs the check (same retry trigger timing as legacy `hasRunnable` returning false on SQL error). One deliberate error-path tightening over legacy: legacy `canRecover` computed `!InboxPaused`, and legacy `InboxPaused` returned `false` on SQL error, so a DB error during `resumeCmd` could blind-start a recovery actor; here a failed probe never starts a blind recovery turn during a store outage (normal non-error behavior is bit-for-bit equivalent).

### 4. `Shutdown` joins loop and all probe goroutines

`Runtime` adds `loopDone chan struct{}` (allocated in `New`) and `schedCheckWG sync.WaitGroup`.

- Only `loop` calls `schedCheckWG.Add` (inside `dispatch`), and `loop` runs `r.schedCheckWG.Wait()` followed by `close(r.loopDone)` in its exit defer **after** leaving the command loop (no more `Add` possible). This is the canonical single-goroutine `Add`/`Wait` `WaitGroup` discipline — `Add` can never race `Wait`.
- Probe contexts derive from `r.ctx` with `scheduleEligibilityTimeout = 5s` (legacy budget), so `Shutdown` calling `r.cancel()` cancels in-flight probe SQL immediately. `resultsCh` is buffered (`4 * maxConcurrentScheduleChecks`) above maximum outstanding workers, so workers' final `results <-` send never blocks even after `loop` has exited.
- `Shutdown` captures `started` under `r.mu` and in its `first` completion goroutine waits `r.wg.Wait()` **and** (`if started`) `<-r.loopDone` before closing `r.stopped`. Because `r.closed = true` is set under `r.mu` before any post-shutdown `Wait`, no new actor can be added to `r.wg` afterwards.

Guarantee: once `Runtime.Shutdown(ctx)` returns `nil`, **no** scheduler loop, eligibility probe worker, or execution actor goroutine remains that can issue SQL on `r.store` — safe for daemon `store.CloseContext` and stricter than legacy (which never waited for `loop`).

### 5. Interrupt contracts and single descendant-tree walk

`Runtime.InterruptTree(sessionID) ([]string, bool)` implements the logic and returns resolved descendant IDs; `Interrupt(sessionID string) bool` delegates (`_, open := r.InterruptTree(...); return open`) so all existing callers and signatures stay unchanged. Three explicit contracts:

1. **Cancel dispatch (memory, no SQL first)**: under `r.mu`, if `sessionID` has an active execution, call `cancelPending(sessionID, permission.CancelInterrupted)` and `execution.cancel()` **before** `DescendantSessionIDs` is queried. Target stop no longer waits on descendant-tree SQLite latency. A descendant spawned after the tree walk begins is still covered by the parent's already-cancelled execution context in `StartSubagent`.
2. **Ack (`Interrupt` / `POST /interrupt` 202 return)**: runs one `DescendantSessionIDs` walk (5s `stopDescendantTimeout`), then under one `r.mu` re-check cancels all active executions in `[sessionID, descendants...]` (catching any descendant that became active during the walk and keeping exact `open` semantics) and collects `idle` sessions; then runs durable per-session `ReleaseExecutionClaim` (`appendBatch` release, 5s release budget) for every idle session in that set before returning. We **do not** replace per-session `ReleaseExecutionClaim` with a raw bulk SQL `UPDATE` because claim releases emit durable per-session release records. Ack is therefore slower than pure cancel-dispatch by design (and bounded by store writes); callers wanting only in-process stop delivery should note target cancel was already dispatched before SQL.
3. **Terminal completion**: each actor flushes `execution.interrupted(reason)` and claim release on its own goroutine; completion is observed from durable event log events (`EventExecutionInterrupted`), never assumed from ack return. Measured `stop_to_terminal` and signed `ack_to_terminal` (negative when an actor's terminal event commits before ack finishes idle claim releases) are reported separately in benchmarks.

`daemon.Handler.InterruptSession` now calls `h.runtime.InterruptTree(sessionID)` and passes the returned `descendants` to `h.jobs.CancelSession` for both `sessionID` and children. `DescendantSessionIDs` in daemon runs **only** when `h.runtime == nil` (and `h.jobs != nil`), eliminating the duplicate tree query on every HTTP interrupt. HTTP status code (202), response body, and `jobs.CancelSession` coverage are unchanged.

## What does not change (compatibility)

- Zero wire/OpenAPI/`protocol/`/ogen/SDK changes, zero DB migrations, zero `internal/config` keys, zero new third-party modules (`go.mod`, `go.sum`, license allowlist untouched).
- Public `Runtime` method signatures (`Interrupt`, `Wake`, `Start`, `Shutdown`, etc.) and `doneCmd`/`wakeCmd`/`resumeCmd` struct fields unchanged.
- OpenCode V2 single-actor-per-session admission and the absence of global/per-workspace session execution quotas (`TestSchedulerRunsBeyondRetiredGlobalAndWorkspaceQuotas`) are preserved; `startActor` (foreground subagents) and `startActorMode` lock discipline are untouched.
- Durable interrupt queue pause (`EventInboxPaused` + `EventInboxReset` in `closeInterrupted`), `doneCmd.pause` hold logic (`hold := pause && !woke`), `wokeWhileActive` doorbell, and `ResumeInbox` + `Wake` resumption contract are preserved and pinned by cross-version tests.
- Trade-off accepted explicitly: idle `doneCmd` on a session with nothing runnable now performs one off-loop lightweight eligibility probe rather than legacy's up-to-two inline probes, and actor start occurs after an off-loop goroutine hop (sub-millisecond at baseline store latency — measured below) instead of inline on `loop`. In exchange, per-check SQL round trips drop from 3–4 (`wake`) / up to 8 (`doneCmd`) to **1**, all off-loop.

## Measured verification and benchmark results

### Benchmark protocol and fault-delay bounds

- **Matched benchmark/test sources**: `before.test` is compiled with `go test -buildvcs=false -c` from a clean `git archive HEAD` (`3e1131fd058a72eccfe7672b29c182acc1b38a39`, pre-P2-1) export with only the shared `*_test.go` files copied in; `after.test` is compiled with identical flags from the working tree excluding the post-only internal test file. Sorted `-test.list='.*'` output is **byte-identical (262 entries)**, and both benchmark code and fixture helper files are byte-identical between the two binaries. Binaries are built without `-race` (`CGO_ENABLED=0`) and run directly with fixed `-test.benchtime=Nx` (skips calibration), `-test.benchmem`, and `-test.count=5` (5 independent samples per cell; 26 cells, 130 rows total). `/usr/bin/time -l` process CPU/RSS measurements run 6 representative cells × 3 interleaved rounds = 18 process records.
- **Symmetric victim-only fault seam**: `benchSQLTap` (test-only) supports `matchDelay(query, args, isExec)`. For `victim-elig` it delays **only** read queries containing `victimID` among bind args and matching either legacy's scheduler-only `SELECT 1 FROM session_compaction_controls` probe (`HasPendingSessionCompactionControl` has zero actor callers in the repo) or post-change's `/*schedule-elig*/` single-session combined probe. Both sides therefore delay **exactly one eligibility SQL query per victim check** and **zero actor queries**. For `interrupt-tree` it delays `WITH RECURSIVE tree(id, depth)` (`DescendantSessionIDs`).
- **Why completion-latency delays are `0/50ms/200ms/1s/3s` (max `3s`), plus a separate real 5s+ stall test**: both legacy `hasRunnable` and post `runScheduleCheck` wrap eligibility SQL in a **5s query context timeout** (`stopDescendantTimeout` is also 5s), and `beforeQuery` sleeps while holding a checked-out `s.Read` pool connection. A literal `5.0s` timer races the 5s `ctx.Done()` deadline (an exact 5s stall is *supposed* to be context-aborted, not completed, and our first after run of `delay=5s` hit that exact boundary timeout and failed the round's 60s completion wait). Completion-latency cells therefore cap at `3s` (well inside the 5s budget; production 5s timeout budgets are unchanged). Store stalls **longer than** 5s are tested explicitly by cross-version `TestSchedulerFiveSecondStoreStallRecoversAfterTimeout`, which holds the victim probe until its real 5s `ctx.Done()` fires (red on baseline at 3s for unrelated work, green on post with timeout release, zero hot-retry, and clean recovery on one explicit post-stall `Wake`).
- **Metrics definitions**: unrelated `wake→active` = `execution.started.CreatedMs − Wake initiation wall ms` (clamped ≥0, unrelated sessions only); `done→successor` = successor `execution.started.CreatedMs − previous turn execution.succeeded.CreatedMs` (both from the same DB clock, prompt 2 admitted only after turn 1's `execution.succeeded` is durable so turn 2 is guaranteed a distinct execution); `wake_call` = duration of the `rt.Wake` call itself; `round wall` = first wake to all collectors finished (includes the victim's own turn). For interrupt: `cancel delivery` = monotonic time from `Interrupt` call to target provider stream observing `ctx.Done()`; `Interrupt ack` = monotonic time to `Interrupt` return; `stop→terminal` = monotonic time from `Interrupt` call to observing target's durable `execution.interrupted` event; `ack→terminal` is **signed** (`terminal observed − ack return`, negative when an actor's terminal event commits before ack finishes idle claim releases). Hard non-vacuity in the benchmarks themselves: exact per-session model call counts (`1×b.N` victim / `2×b.N` unrelated per round), `delayed queries >= b.N` when delay > 0 and `== 0` when delay = 0, descendant tree has 3 real child rows per iteration, and fixture contract tests run the same builders under `-race` in `make check`.

### Behavioral red/green proof on baseline vs post-change

Measured locally on `-race` prebuilt binaries (`GORACE=atexit_sleep_ms=0`, `GODEBUG=goindex=0`).

**Cross-version HOL and recovery contracts (before vs after):**

- **Baseline (`/tmp/p2-1-before.test` built from clean `git archive HEAD` = `3e1131f` export plus the identical shared test files; production zero change)** fails on **three** distinct mechanisms with exact target assertions:
  - `TestSchedulerEligibilitySQLDoesNotBlockUnrelatedSessions` — exact *"unrelated sessions were blocked behind one session's in-flight eligibility SQL on the scheduler"* (window `1.5s`, strictly inside legacy `hasRunnable`'s 5s query timeout, while victim probe still gated).
  - `TestInterruptCancelsTargetBeforeDescendantTreeSQL` — exact *"target execution cancel was not delivered while descendant tree SQL was still blocked"* (`2s` window while `DescendantSessionIDs` held on gate).
  - `TestSchedulerFiveSecondStoreStallRecoversAfterTimeout` — exact *"unrelated sessions blocked during one victim's 5s store stall"* (`3s` window while victim probe held until its real 5s `ctx.Done()`).
  - Five cross-version contracts and fixture contracts pass on baseline `-test.count=5`: **25/25** top-level `--- PASS` + **10/10** subtest `PASS`, **0** failures, **0** `DATA RACE`.
- **Post-change (`/tmp/p2-1-after.test`, final binary above)**:
  - `-test.list='.*'` sorted output **identical** to baseline (**262** entries, empty diff).
  - Same 8 shared tests on `-race` after binary `-test.count=3`: **24/24** top-level `--- PASS` (subtests all pass), **0** failures, **0** race reports.

**Bugs found and fixed during verification (honest engineering log, no hidden retries):**

1. **Real scheduler state-machine bug caught by the first full `make check` under parallel shard load**: in our first `loop` revision, `dispatch` deleted `recovering[sid]` when spawning probe 1, while probe 1 SQL was still in flight and before any actor was registered in `r.active`. A concurrent ordinary `Wake` arriving during that window bumped `gen`, made probe 1's result stale, and caused requeue — but because `recovering` had already been consumed at dispatch, the follow-up check ran with `recovery=false` and degraded a `resumeCmd` into a normal non-recovery admission (`TestRecoverResumesClaimedTurnWithPromptAndPriorWork` failed in `make check` shard 0 with `restart=0`). Fixed by making `recovering` sticky until an untracked-idle transition (`clearIdleMaps` deletes `stateMap`/`gen`/`lastWS`/`recovering` together only on gen-matched result, `r.Active` skip, or shutdown; completion-side requeue preserves `recovering`). Proof:
   - New deterministic test `TestSchedulerResumeIntentSurvivesMidProbeWake` (probe 1 held on gate → `resumeCmd` → mid-probe `Wake` while `!Active` → release gate) failed **3/3** on the unfixed code with exact *"recovery execution did not start after stale probe requeue (resume intent lost?)"* (log `/tmp/p2-1-resume-race-before-fix.log`), then passed **30/30** after fix (`-race -count=30`, log `resume-after-fix-30x.log`), and `TestRecoverResumesClaimedTurnWithPromptAndPriorWork` passed **15/15** (`-race -count=15`).
   - Added as mutant **M9** (`delete(recovering, ...)` re-inserted at dispatch): killed by the exact test assertion (see mutation table below).
2. **P2-2 `TestToolSchedulingIntervalBarriersParallelOverlapAndHookGuard` still had `time.Sleep(8ms)` in the file**: the earlier hardening summary said gates were used, but the file on disk still slept 8ms to try to make A and B overlap; under shard starvation B did not enter within 8ms and `make check` shard 0 failed at `parallel group 0 A and B did NOT overlap`. Replaced with deterministic **closed release gates per parallel pair + `entered` signals + live in-flight atomic counters + hook held-first-call negative window** (all original assertions kept and strengthened: cross-group overlaps asserted both via interval non-overlap and via entry counter reads `== 0`; hook serialization asserted both via window and lifetime `maxInRun == 1`). Passed `-race -count=50` (`ok ... 91.370s`), and **two-direction `-overlay` mutation proofs** on `tool_schedule.go` killed both over-parallelization (`toolCallParallelSafe` returning `true` inside hook guard → failed on hook negative window) and over-serialization (`assign` forcing `parallel=false` → failed on group 0 simultaneous-entry timeout).

**Post-only and full-package `-race` suites on final code:**

- Six post-only internal tests (truth table, worker-saturation coalescing, `Shutdown` probe-exit happens-before, `InterruptTree` descendants/isolation, 200-wake storm one-probe-per-session, mid-probe wake resume-intent survival) with `-race -count=20 -parallel=6`: **120 executions, 0 failures** (`ok ... 31.845s`).
- Full `-race` package runs on final code: `ok  	github.com/ijkzen/artemis/internal/agent	148.163s`, `ok  	github.com/ijkzen/artemis/internal/daemon	94.785s`, `ok  	github.com/ijkzen/artemis/sdk/server	48.704s` — all pass. `internal/state` full `-race` also passed earlier with zero subsequent production edits (`ok ... 95.699s`, including `ReadScheduleEligibility` legacy-equivalence, SchemaVersion 34/35 gates, and `EXPLAIN QUERY PLAN` index assertions). Full `make check` re-gates all shards.

### Formal before/after benchmark tables

#### Legacy `BenchmarkRuntimeScheduling` (identical benchmark sources; fixed `b.N` per cell; 5 samples median)

| cell | b.N | admit→started p50 ms (before→after) | admit→started p95 ms (before→after) | submit p95 ms (before→after) | execs/s (before→after) |
|---|---:|---:|---:|---:|---:|
| `fanout/sessions=1/telemetry=off` | 3 | 0.000 → 0.000 | 0.000 → 0.000 | 0.305 → 0.394 | 624.5 → 627.5 |
| `fanout/sessions=1/telemetry=on` | 3 | 0.000 → 0.000 | 0.000 → 0.000 | 0.306 → 0.337 | 635.2 → 607.3 |
| `fanout/sessions=128/telemetry=off` | 3 | 59.000 → 37.000 | 87.000 → 44.000 | 25.960 → 25.810 | 667.1 → 790.7 |
| `fanout/sessions=128/telemetry=on` | 3 | 59.000 → 38.000 | 88.000 → 44.000 | 25.700 → 25.960 | 664.5 → 784.9 |
| `fanout/sessions=32/telemetry=off` | 3 | 13.000 → 10.000 | 22.000 → 13.000 | 7.668 → 7.742 | 677.8 → 765.4 |
| `fanout/sessions=32/telemetry=on` | 3 | 13.000 → 10.000 | 22.000 → 13.000 | 7.844 → 7.824 | 671.0 → 747.7 |
| `fanout/sessions=8/telemetry=off` | 3 | 2.000 → 2.000 | 7.000 → 7.000 | 2.723 → 2.886 | 567.6 → 599.7 |
| `fanout/sessions=8/telemetry=on` | 3 | 2.000 → 3.000 | 6.000 → 6.000 | 2.644 → 2.686 | 581.3 → 608.9 |
| `store-fault/sessions=8/delay=0s` | 3 | 2.000 → 3.000 | 6.000 → 7.000 | 2.620 → 3.086 | 567.9 → 586.4 |
| `store-fault/sessions=8/delay=20ms` | 3 | 353.000 → 306.000 | 502.000 → 530.000 | 527.600 → 530.600 | 8.1 → 7.8 |
| `store-fault/sessions=8/delay=5ms` | 3 | 105.000 → 89.000 | 147.000 → 153.000 | 153.200 → 154.700 | 28.0 → 26.9 |
| `wake-storm/sessions=8/off` | 3 | 2.000 → 3.000 | 6.000 → 6.000 | 2.658 → 2.708 | 585.0 → 594.0 |
| `wake-storm/sessions=8/storm` | 3 | 2.000 → 3.000 | 7.000 → 7.000 | 2.778 → 3.067 | 582.4 → 560.8 |

#### `BenchmarkRuntimeSchedulingIsolation/victim-elig` (one slow victim session's eligibility probe delayed; unrelated latency reported separately from victim)

| cell | b.N | unrelated wake→active p50 ms (before→after) | unrelated wake→active p95 ms (before→after) | unrelated done→successor p50 ms (before→after) | unrelated done→successor p95 ms (before→after) | round wall p50 ms (before→after) | delayed probes/round (before→after) |
|---|---:|---:|---:|---:|---:|---:|---:|
| `victim-elig/sessions=32/delay=1s` | 2 | 1024.000 → 7.000 | 1040.000 → 11.000 | 1020.000 → 12.000 | 1036.000 → 14.000 | 2110.0 → 1007.0 | 2.00 → 2.00 |
| `victim-elig/sessions=32/delay=200ms` | 3 | 215.000 → 7.000 | 227.000 → 12.000 | 209.000 → 13.000 | 220.000 → 15.000 | 491.9 → 396.3 | 2.00 → 2.00 |
| `victim-elig/sessions=32/delay=50ms` | 3 | 64.000 → 6.000 | 75.000 → 10.000 | 57.000 → 13.000 | 69.000 → 15.000 | 186.3 → 96.4 | 2.00 → 2.00 |
| `victim-elig/sessions=8/delay=0ms` | 3 | 2.000 → 2.000 | 5.000 → 4.000 | 3.000 → 2.000 | 4.000 → 5.000 | 25.2 → 24.1 | 0.00 → 0.00 |
| `victim-elig/sessions=8/delay=1s` | 2 | 1007.000 → 3.000 | 1012.000 → 4.000 | 1002.000 → 3.000 | 1010.000 → 5.000 | 2040.0 → 1007.0 | 2.00 → 2.00 |
| `victim-elig/sessions=8/delay=200ms` | 3 | 205.000 → 3.000 | 209.000 → 4.000 | 6.000 → 3.000 | 205.000 → 4.000 | 425.1 → 401.8 | 2.00 → 2.00 |
| `victim-elig/sessions=8/delay=3s` | 1 | 3008.000 → 3.000 | 3011.000 → 3.000 | 3003.000 → 3.000 | 3009.000 → 4.000 | 6043.0 → 3007.0 | 2.00 → 2.00 |
| `victim-elig/sessions=8/delay=50ms` | 3 | 54.000 → 2.000 | 56.000 → 4.000 | 4.000 → 3.000 | 56.000 → 4.000 | 123.7 → 102.9 | 2.00 → 2.00 |

#### `BenchmarkRuntimeSchedulingIsolation/interrupt-tree` (descendant-tree SQL delayed; 1 running child + 2 idle children; target running)

| cell | b.N | target cancel delivery p50/p95 ms (before→after) | Interrupt ack p50/p95 ms (before→after) | stop→terminal p50 ms (before→after) | ack→terminal p50 ms (before→after, signed) | unrelated wake→active p95 ms (before→after) | delayed tree queries/iter (before→after) |
|---|---:|---:|---:|---:|---:|---:|---:|
| `interrupt-tree/children=3/delay=0ms` | 5 | 0.403/0.444 → 0.030/0.036 | 0.43/0.69 → 0.67/0.82 | 1.32 → 0.66 | 0.86 → -0.03 | 0.305 → 0.697 | 0.00 → 0.00 |
| `interrupt-tree/children=3/delay=1s` | 3 | 1004.000/1004.000 → 0.042/0.054 | 1004.00/1004.00 → 1004.00/1004.00 | 1007.00 → 1.16 | 3.60 → -1003.00 | 0.558 → 0.722 | 1.00 → 1.00 |
| `interrupt-tree/children=3/delay=200ms` | 5 | 203.300/203.700 → 0.037/0.047 | 203.40/203.90 → 203.70/204.00 | 207.10 → 1.25 | 3.45 → -202.50 | 0.770 → 1.044 | 1.00 → 1.00 |
| `interrupt-tree/children=3/delay=3s` | 1 | 3003.000/3003.000 → 0.037/0.037 | 3004.00/3004.00 → 3003.00/3003.00 | 3008.00 → 0.84 | 4.24 → -3003.00 | 0.360 → 0.532 | 1.00 → 1.00 |
| `interrupt-tree/children=3/delay=50ms` | 5 | 52.910/53.650 → 0.033/0.053 | 52.94/54.18 → 52.83/53.35 | 54.54 → 0.94 | 1.47 → -51.96 | 0.478 → 0.888 | 1.00 → 1.00 |

#### `/usr/bin/time -l` process CPU and max RSS (3 interleaved process runs per cell, median)

| group | b.N | real s (before→after) | total CPU s user+sys (before→after) | max RSS MiB (before→after) |
|---|---:|---:|---:|---:|
| `legacy_fanout32` | 3 | 0.230 → 0.220 | 0.590 → 0.520 | 34.5 → 34.3 |
| `legacy_fault5ms` | 3 | 1.360 → 1.390 | 0.560 → 0.570 | 29.6 → 29.6 |
| `legacy_fault20ms` | 3 | 4.460 → 4.530 | 0.860 → 0.800 | 29.4 → 29.8 |
| `iso_elig8_200ms` | 3 | 1.850 → 1.320 | 0.660 → 0.420 | 31.4 → 31.3 |
| `iso_elig32_200ms` | 2 | 1.610 → 0.920 | 1.440 → 0.720 | 34.1 → 34.4 |
| `iso_interrupt200ms` | 3 | 1.140 → 1.750 | 0.180 → 0.200 | 26.7 → 26.7 |

### Mutation and final gates

**Overlay mutation proof (Go `-overlay`, production tree never edited; clean `-race` control run of all target tests passed `exit=0` first; every mutant compiled cleanly and failed only via target assertions with `0` data-race reports)**:

| mutant | mutation applied via `-overlay` | killing test(s) | result |
|---|---|---|---|
| `M1-sync-probe-on-loop` | run probes synchronously on the loop goroutine (restores blocking loop SQL) | `TestSchedulerEligibilitySQLDoesNotBlockUnrelatedSessions` | killed (`rc=1`, exact unrelated-blocked assertion; `p2-1-mut-M1-sync-probe-on-loop.log`) |
| `M2-ignore-edit-locks` | ignore `Locks.Held` in `scheduleItemRunnable` | `TestSchedulerEditLocksHoldAndReleaseDelivery` + truth table | killed (`rc=1`, edit-lock behavior and truth-table failures; `p2-1-mut-M2-ignore-edit-locks.log`) |
| `M3-recovery-no-special-case` | remove recovery (`canRecover`) special branch | `TestScheduleItemRunnablePrecedenceAndLockTable` | killed (`rc=1`, recovery continuation and control-asymmetry rows fail; `p2-1-mut-M3-recovery-no-special-case.log`) |
| `M4-pause-before-control` | check `InboxPaused` before move/compaction control flags | `TestScheduleItemRunnablePrecedenceAndLockTable` | killed (`rc=1`, control-overrides-pause rows fail; `p2-1-mut-M4-pause-before-control.log`) |
| `M5-interrupt-cancel-after-tree-sql` | remove pre-SQL target cancel block in `InterruptTree` | `TestInterruptCancelsTargetBeforeDescendantTreeSQL` | killed (`rc=1`, exact cancel-blocked-by-tree-SQL assertion; `p2-1-mut-M5-interrupt-cancel-after-tree-sql.log`) |
| `M6-shutdown-skip-loopdone` | drop `<-r.loopDone` wait in `Shutdown` | `TestShutdownWaitsForInFlightProbeExitBeforeReturning` | killed (`rc=1`, exact Shutdown-before-probe-exit assertion; `p2-1-mut-M6-shutdown-skip-loopdone.log`) |
| `M7-no-queued-coalescing` | remove `schedQueued` early return in `enqueue` | `TestSchedulerCoalescesWakesWhileWorkersSaturated` | killed (`rc=1`, coalesced probe count / single-actor assertions fail; `p2-1-mut-M7-no-queued-coalescing.log`) |
| `M8-allow-concurrent-same-session-probe` | change `schedProbing` switch case label so state==2 falls into default | `TestSchedulerSingleSessionAtMostOneProbeDuringStorm` | killed (`rc=1`, extra/concurrent victim probe before gate release fails; `p2-1-mut-M8-allow-concurrent-same-session-probe.log`) |
| `M9-premature-recovering-delete-at-dispatch` | delete `recovering` at probe dispatch (exact bug caught in first make check run) | `TestSchedulerResumeIntentSurvivesMidProbeWake` | killed (`rc=1`, exact resume-intent-lost assertion; `p2-1-mut-M9-premature-recovering-delete-at-dispatch.log`) |

**Final gates and cross-platform checks (measured locally)**:

- Focused `golangci-lint@v2.15.0` on touched packages: **`0 issues.`** (`focused_lint_rc=0`).
- `make licenses`: **`licenses_exit=0`** (`go.mod`/`go.sum`/license allowlist untouched, zero new modules).
- `make check-cross`: **`check_cross_exit=0`** (darwin/linux/windows vet + test cross-compilation green).
- Default `make bench` regex smoke (default `BENCH` regex unchanged, only `BENCHTIME=3x`): `make bench BENCHTIME=3x BENCH_COUNT=1 BENCH_PKG=./internal/agent` → **`make_bench_smoke_rc=0 lines=151 fail_lines=0`** (138 prior rows + 13 new `BenchmarkRuntimeSchedulingIsolation` cells = **151 rows**; the existing unanchored `RuntimeScheduling` branch picks up the new suite automatically and all scheduling benchmark cells pass).
- Full `make check` (started at CPU busy 15.20% < 30%, log `/tmp/artemis-p3-3-make-check.log`): **`make_check_exit=0`**, **0** `--- FAIL`/`^FAIL` lines, full-repo lint **`0 issues.`**, all static targets green, all 7 `test-fast` groups `ok`:
  - `ok   __internal_ui (11s)`
  - `ok   __internal_mobileui (11s)`
  - `ok   __internal_daemon (69s)`
  - `ok   __internal_state (69s)`
  - `ok   __sdk_server (69s)`
  - `ok   __internal_agent (108s)`
  - `ok   rest (104s)`
- Completion (local): `2026-12-29T17:47:22`. Zero OpenAPI/`protocol/`/migration/`internal/config` changes; `go.mod`/`go.sum` untouched. P2-3 targeted Stop (`expectedExecutionId`) is intentionally out of scope here (sub-item 4).
