# Session memory cache lifecycle via refcounted lock and repository leases

**Status:** accepted (2026-12-29, Phase 2 P2-5 implementation under user-confirmed scope: complete all five Phase 2 items sequentially, one commit per item on `main`). Independent of ADR-0021's disk-snapshot retention policy: ADR-0021 governs shadow Git objects/trees on disk; this ADR governs **in-memory map entries** in `Runtime` and `snapshot.Manager`.

## Context

P2-5 identified three per-session in-memory caches that accumulated without a reclamation lifecycle on a long-lived server:

1. `Runtime.compactLocks` (`sync.Map` of `*sync.Mutex` keyed by session ID): only `LoadOrStore`, never `Delete` (`compaction.go`). Every session that ever compacted (or ran a manual/auto threshold check that loaded the lock) kept one heap mutex + map entry forever, even after its execution ended and even after the session was deleted.
2. `Runtime.snapshotDisabled` (`sync.Map` markers for non-Git session directories so the warning is logged once per session, not every step): deleted only when a later `Capture` succeeded; session deletion never removed it.
3. `internal/snapshot.Manager.repos` (`map[string]*repository` keyed by shadow repo path derived from canonical directory): cached per session directory without removal on session or workspace delete.

Audit of `Runtime`'s other per-session maps (`instructionInFlight`, `titling`, `streaming`, `compactInflight`, `fgSubagents`, `bgSubagentWatchers`, `active`, `deleting`) confirmed they already clean up their keys on settle/release — no change needed there.

## Concurrency hazards that naive `Delete` would introduce (why we do not do `sync.Map.Delete`)

### Hazard A: double-lock ABA on `compactLocks`

A naive fix `r.compactLocks.Delete(sessionID)` when a mutex looks idle races with goroutines that **already loaded `*sync.Mutex` from the map and have not yet called `Lock()`**:

- Goroutine A loads pointer `M1`, gets preempted before `M1.Lock()`. Goroutine H locks `M1` then unlocks and deletes `sessionID` from map. Goroutine B now `LoadOrStore`s a fresh `M2` and locks `M2`. Meanwhile A resumes and locks `M1`. **Both A and B are inside the "per-session compaction lock" simultaneously** — two concurrent compactions on one session, violating one-session-at-most-one-summary.

### Hazard B: dual `*repository` instances and live `index.lock` removal on `snapshot.Manager.repos`

`Capture` (`internal/snapshot/snapshot.go`) locks `repo.mu` and removes `index.lock` under a stated invariant: *"In-process index writers all hold `repo.mu` ... a lock found under `repo.mu` is stale and safe to remove."* `repository` instances are also passed to other callers that run without holding `m.mu` for the whole operation. If `ForgetScope` simply deleted `m.repos[key]` while an in-flight capture used `repo1`, a concurrent `Capture` would create a fresh `repo2` with a **different `repo2.mu`** for the **same shadow git directory**. Both would believe they held the exclusive lock and could remove each other's live `index.lock` or corrupt index writes.

## Decision

### 1. Refcounted compaction lock entries (`internal/agent/compaction.go`)

`Runtime` now holds `compactLockMu sync.Mutex` and `compactLocks map[string]*compactLockEntry`, where `compactLockEntry{ mu sync.Mutex; refs int }` is always heap-allocated by pointer (embedded `sync.Mutex` never copied).

- `lockCompaction(sessionID) (unlock func())`:
  - Under `compactLockMu`: create entry if absent, **`entry.refs++` BEFORE returning from critical section**, then release `compactLockMu`.
  - Call `entry.mu.Lock()`.
  - Return closure `unlock` that: calls `entry.mu.Unlock()` **first**, then locks `compactLockMu`, decrements `entry.refs--`, and **`delete(r.compactLocks, sessionID)` only when `entry.refs == 0`**.
- **Correctness proof**: A map lookup and `refs++` are atomic with respect to all other map accesses. Therefore, whenever an entry is removed from the map (`refs == 0` under `compactLockMu`), no goroutine holds a reference that has not been accounted in `refs` — i.e., **no goroutine holds `entry.mu` and no goroutine is about to call `entry.mu.Lock()` on that entry**. Any future acquirer arriving after deletion finds no map entry and creates a fresh one, and since the previous `entry.mu` was already unlocked *before* `refs` was decremented to 0, the new lock holder and any old holder are temporally disjoint. This eliminates Hazard A completely without sleeps, TTLs, or generation hacks.
- **Self-cleaning at idle**: Because entries are removed at `refs == 0` rather than only on session delete, **even sessions that are never deleted leave zero `compactLocks` entries once their compaction (and all waiters on its lock) settles**. Per-session compaction locking behavior itself is unchanged (`runCompactionWithSnapshot` calls `unlockCompaction := r.lockCompaction(sessionID); defer unlockCompaction()` — same lock span as before, including P1-1's `runCompactionWithSnapshot` wrapper).
- Unexported `compactionMutex` (which had zero test callers) is replaced by `lockCompaction`; no other callers exist.

### 2. Refcounted repository leases (`internal/snapshot/snapshot.go`)

`Manager.repos` becomes `map[string]*repoCacheEntry` (`repoCacheEntry{ repo *repository; workspaceID string; refs int; retire bool }`) guarded by `m.mu`. Private `m.repository(ctx, workspaceID, dir)` now returns `(repo *repository, release func(), err error)`:

- Under `m.mu`: look up `entry` (creating and `initRepository`-ing if absent); `entry.refs++`.
- Return `entry.repo` and a `release` closure that (idempotently via local `released` bool under `m.mu`) decrements `entry.refs` and, **only when `entry.refs == 0 && entry.retire`**, deletes `m.repos[key]` (guarded by `m.repos[key] == entry`).
- `Capture`, `ChangedFiles`, `Diff`, `Restore` (`snapshot.go`), and `Changes` (`changes.go`) — **all 5 callers** verified via grep — acquire the lease and `defer release()` before touching `repo`. In `Capture` defer LIFO order releases `repo.mu` before `release()` decrements `refs`, so `refs` never reaches 0 while `repo.mu` is held.
- `retire` semantics under concurrent arrivals: if `ForgetScope`/`ForgetWorkspace` marks `entry.retire = true` while `entry.refs > 0`, a **subsequent** `repository()` caller that arrives before `refs` reaches 0 leases **the SAME `entry`** (increments `refs`; `retire` remains set). This guarantees **at most one `*repository` instance ever exists per shadow key at any time** — eliminating Hazard B (never two different `repo.mu` mutexes on one shadow index) while still guaranteeing the entry is removed from the cache map the first moment `refs` hits 0. Once removed, a future `Capture` for a still-existing session re-creates `*repository` via the idempotent `initRepository` (`HEAD` exists → skip git init; `index` exists → `seedIndex` returns immediately without touching persistent index; config keys rewritten to identical values) — disk state and tree contents are preserved.

`Manager` gains three exported methods:
- `ForgetScope(workspaceID, dir string)` — computes the same `shadow` key via `shadowDirFor` (shared helper used by `repository`) with `EvalSymlinks` fallback to `filepath.Abs` if directory lookup fails; marks `retire` and removes immediately if `refs == 0`.
- `ForgetWorkspace(workspaceID string)` — marks all entries with matching `workspaceID` `retire` in one `m.mu` pass and deletes idle ones.
- `CachedRepositories() int` — O(1) current `len(m.repos)` under `m.mu` (nil-receiver safe; used by lifecycle tests and `BenchmarkRuntimeSessionChurn`).

### 3. `snapshotDisabled` marker cleanup and Runtime/daemon hooks

- `snapshotDisabled` value changed from `bool(true)` to `session.WorkspaceID` (`string`). Purpose is unchanged (dedup per-session warning while session alive; removed if directory becomes a Git work tree and capture later succeeds). Storing `workspaceID` lets workspace cleanup remove matching markers by pure in-memory `Range` with zero DB queries.
- `Runtime.CleanupSessionCaches(ctx, ids []string)` (`internal/agent/session_cache.go`): deletes `snapshotDisabled` entries for `ids` and, for sessions still in `store`, calls `Snapshots.ForgetScope(s.WorkspaceID, s.Directory)`. It never touches `compactLocks` manually (lock entries self-clean at `refs == 0` and force-deleting them would break Hazard A safety). Only rebuildable memory caches are evicted — durable SQLite rows and shadow git objects on disk are untouched.
- `Runtime.CleanupWorkspaceCaches(workspaceID string)`: calls `Snapshots.ForgetWorkspace(workspaceID)` and deletes matching `snapshotDisabled` markers by stored `workspaceID`. Pure memory, safe to call after `store.DeleteWorkspace` succeeds.
- Wired into production deletion paths:
  - `daemon.Handler.DeleteSession` (`internal/daemon/session.go`): calls `h.runtime.CleanupSessionCaches(ctx, reserved)` (root session + subtree IDs from `BeginDeleteTree`) **before `h.store.DeleteSession`**, while `BeginDeleteTree`'s `deleting` reservation blocks new executions on those sessions (so `GetSession` still resolves `Directory` for `ForgetScope` and no wake can start an execution mid-delete). Idempotent and rebuildable if store delete subsequently fails.
  - `daemon.Handler.DeleteWorkspace` (`internal/daemon/workspace.go`): calls `h.runtime.CleanupWorkspaceCaches(workspaceID)` **after `h.store.DeleteWorkspace` succeeds**, before publishing `workspace.deleted`. Its `ForgetWorkspace` lease retire is safe even with still-draining async snapshot operations because `refs` leases protect active uses.

## Verification and measurement plan

- **Mutual-exclusion and ABA race test** (`TestRefcountedCompactionLockRaceSafetyAndSelfClean`, `-race` in `make check`): 32 goroutines × 60 iterations across 4 shared session IDs track concurrent occupants with `atomic.Int32` (`Add(1)` must be 1 inside critical section, `50µs` sleep window to widen overlap) and assert zero violations + map length 0 after completion; 1,000 sequential distinct session locks must leave map length 0 (red on pre-P2-5 code); holder + 16 concurrent waiters release/drain leaves map length 0.
- **Cache cleanup unit tests** (`TestCleanupSessionAndWorkspaceCaches`): real git workspace + non-git workspace verify `captureStep` populates `CachedRepositories() == 1` and `snapshotDisabled` markers == 2, and session cleanup and workspace cascade cleanup each return the exact expected counts back to 0 without touching other sessions' caches.
- **Churn tests in `make check`** (`TestSessionChurnReturnsCachesToBaseline` with warm-up + N=1,000 non-git sessions and `TestSessionChurnBenchmarkFixtureResiduesZero` running the benchmark's exact `runSessionChurnOps` helper for both `non-git` and `git`): **non-vacuous pre-checks** explicitly assert target caches are non-zero after a probe capture/lock before cleanup, then assert residual counts are 0 and goroutine count delta `<= 2` after forced GC.
- **Concurrent snapshot lease test** (`TestRepositoryCacheLeaseEvictionConcurrentWithCapture` in `package snapshot_test`, `-race`): 6 goroutines loop `Capture` continuously while main goroutine interleaves `ForgetScope` and `ForgetWorkspace` 30 rounds; all captures succeed without error; after stopping and calling `ForgetScope` map count is 0, and a subsequent `Capture` succeeds and re-caches cleanly.
- **`BenchmarkRuntimeSessionChurn`**: added to `make bench` default `BENCH` regex. `mode=non-git` populates `snapshotDisabled` + compaction lock per op; `mode=git` also runs real `captureStep` snapshots (real shadow git subprocesses per op) against a single pre-initialized git repo. Measures create → `captureStep` → compaction lock → `CleanupSessionCaches` → `DeleteSession` wall time (`ns/op`) and reports residual entries (hard-asserted `0` inside benchmark — non-vacuous probe before timer enforces caches are populated), heap `HeapAlloc` before and after loop with forced GC (`debug.FreeOSMemory()`), and `runtime.NumGoroutine()` before/after. Formal runs record N=1,000 and N=10,000 in `agent-runtime-review.md` §8.4.
