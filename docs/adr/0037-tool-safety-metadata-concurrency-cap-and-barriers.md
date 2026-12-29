# Tool safety metadata, concurrency cap, and serial barriers for streaming tool calls

**Status:** accepted (2026-12-29). Implements Phase 3 item 2 (P2-2) of `docs/research/agent-runtime-review.md` §3 P2-2 and §5 Phase 3 bullet 2 ("引入工具安全元数据、并发 cap 和串行屏障；保留只读并行与现有 provider-order 结果语义"), and lands `BenchmarkRuntimeToolScheduling` — the **eighth and final** matrix suite in report §4.2 (all eight matrix suites are now implemented and included in the default `make bench` regex). Amends [ADR-0030](0030-runtime-observability-opt-in-and-label-allowlists.md) (benchmark list note) and adds context on [ADR-0036](0036-provider-admission-budget-and-envelope.md) (P1-4 shell benchmark/fixture cells that previously assumed concurrent shells within one turn). No OpenAPI/wire/schema changes, no config file keys, no new third-party dependencies.

## Context

Before P2-2, `internal/agent/tools.go` `stepTools.start` launched one goroutine per tool call immediately as `ToolCalls` events arrived during `readStream`. Two properties already worked and had explicit tests:

- `tool.called` was persisted in provider emission order, and `stepTools.slots` order plus conversation assembly fed tool results back to the model in provider order even when completion order differed (`TestConcurrentToolsOverlapAndNextStepWaitsForAll`, `TestConcurrentResultsPreserveProviderConversationOrder`). Report §6 lists this as non-defect to preserve.
- `PathLocks` (`internal/tool/locks.go`) already protects same-path read vs write/edit/patch transactions (`read` takes `RLock`, `write`/`edit`/`patch` take `Lock`, `LockAll` sorts paths to avoid deadlock) with refcounted self-cleaning `pathLock` map entries.

Two real gaps remained (`agent-runtime-review.md` §3 P2-2):

1. **PathLocks prevents byte tearing, not cross-tool causal ordering or verification staleness**: `shell` verification commands and external process/network effects never touch `PathLocks`; even a `read(x)` holding `PathLocks.RLock` can acquire its lock *before* an earlier-emitted `write(x)` acquires `PathLocks.Lock` (lock acquisition order is not provider emission order), so a `write(x)` → `read(x)` verification batch can observe the **old** file version. Two ordered mutations `edit(x)` #1 then `edit(x)` #2 can likewise apply in inverted order under lock contention (producing wrong merged content despite no byte-torn write).
2. **Unbounded fan-out per attempt**: one model response with `b` tool calls spawned `b` goroutines immediately, with no concurrency cap and no side-effect grouping metadata.

## Reference findings (local source checkouts, verified wired vs unwired)

### Codex (`/Users/ijkzen/Projects/RUST-Project/codex`)

- Parallel capability trait default is **`false`** (`codex-rs/tools/src/tool_executor.rs:106-124` `fn supports_parallel_tool_calls(&self) -> bool { false }`); unknown tools resolve to `false` (`core/src/tools/router.rs:236-240` `.unwrap_or(false)`).
- Execution gate (`core/src/tools/parallel.rs:36-46, 140, 196-245`): spawns every tool future via `tokio::spawn` (wrapped `AbortOnDropHandle`) with **no concurrency semaphore cap**; each future acquires either `parallel_execution.read()` (parallel-safe tools share read lock and overlap freely) or `parallel_execution.write()` (non-parallel tools take exclusive write lock, which blocks subsequent read/write acquisitions via fair/write-preferring `tokio::sync::RwLock` until prior holders finish). This is a dynamic **RwLock barrier** (readers before a queued writer do not all need to belong to a precomputed batch, whereas new readers behind a writer queue).
- Which tools are parallel: `apply_patch` (`handlers/apply_patch.rs:80`, no override → false), `update_plan` (no override → false), multi-agent spawn/wait/send/interrupt handlers (no override → false), `request_user_input` (default false). `exec_command` (unified exec) returns **`true` unconditionally** (`handlers/unified_exec/exec_command.rs:142-144`) — Codex does **not** use shell read-only command analysis for concurrency; `command_safety` (`shell-command/src/command_safety/is_dangerous_command.rs`) governs approval/rejection only. MCP tools are parallel if server opt-in flag or `readOnlyHint` annotation is true (`handlers/mcp.rs:148-159`). Results are collected in provider order via `FuturesOrdered` (`session/turn.rs:2589, 2787-2789`, `drain_in_flight` `:2472-2500`).

### ZCode (`/Users/ijkzen/Projects/FRONT-Project/ZCode`) — verified wired live path

- **Metadata** (`packages/core/src/tool/types.ts:82-99` `ToolMetadata`): `readOnly`, `destructive`, `concurrentSafe`, `sideEffectScope` (`"none" | "session" | "workspace" | "network" | "system" | "userInteraction"`), `needsApproval`, etc.
- **Scheduler cap and rule** (`packages/core/src/tool/scheduler.ts`):
  - `DEFAULT_MAX_CONCURRENCY = 10` (`:48`), constructor `options.maxConcurrency ?? DEFAULT_MAX_CONCURRENCY` (`:55-58`).
  - `canRunInParallel` (`:85-107`): if `destructive` → false; else if `concurrentSafe === true` → true; else if `concurrentSafe === false` → false; else if `readOnly` → true; else `sideEffectScope === "none"`. Real wiring fills `readOnly` into scheduler as `metadata.readOnly && sideEffectScope === "none"` (`runtime/methods/tools.ts:36-58`) and passes `concurrentSafe` and `destructive` explicitly.
  - `groupByParallel` (`:154-202`): for each dependency level (all `dependsOn` are `[]` in current callers, so one level), iterate items in order: parallel items append to current group, **flushing group first when size reaches `maxConcurrency`** (`:185-190`); non-parallel items `flushParallelGroup()` then emit as a **singleton group `[item]`** (`:194-195`). `executionOrder = groups.flat()` (`:78-80`).
- **Sequential group execution and result order**:
  - `executeToolSchedule` (`core/src/tool/executor/batch-runner.ts:61-160`) loops `schedule.parallelGroups` **sequentially**, awaiting `executeBatch(groupTools)` per group (`:75-100`); within a group `settleBatch` uses `Promise.allSettled` preserving input order (`:172-180`).
  - Turn loop `turn-tools.ts:148-184` calls `scheduleTools(coreToolCalls)` → `executeTools` (`agent-runtime.ts:346-349` constructs `new ToolScheduler({ maxConcurrency: config.toolConcurrency?.maxConcurrency })`); streaming path `streaming-tool-coordinator.ts:318-334` and project memory agent also call `executeSchedule` (`executor/impl.ts:189-215`). **Verified wired, not dead code** (also cross-checked by single-call streaming path calling same `executeSchedule`, and report's earlier un-wired coalescer lesson explicitly avoided here).
  - Results are re-mapped by `callID` onto `coreToolCalls` (provider order) before model settlement (`turn-tools.ts:265-278`); live per-tool completion events stream in actual finish order (`call-runner.ts:788`).
- **Built-in values** (verified in `core/src/tool/handlers/*.ts`): parallel (`readOnly`/`concurrentSafe` true): `Read`, `Glob`, `Grep`, `CronList`, `WebFetch`, `Skill`, `Agent` (`subagent`: `readOnly: true, concurrentSafe: true, sideEffectScope: "session"`), `ToolSearch`, etc. Non-parallel (`concurrentSafe: false`): `TodoWrite` (`true` readOnly / `false` concurrentSafe / `"session"`), `Bash` (`false`/`false`/`"system"` at `bash.ts:645-657`), `Edit` (`edit.ts:290-295`), `Write` (`write.ts:256-261`), `ApplyPatch` (`apply-patch.ts:404-409`), `CronCreate`/`Update`/`PauseSelf`, `CronDelete` (`destructive: true` at `cron.ts:397-402`).
- **Bash read-only analyzer NOT wired into scheduler**: `resolveBashPermissionCapability` (`bash.ts:124-156`) can classify provably read-only shell commands, but `scheduleTools` reads `entry.metadata` (`Bash` `concurrentSafe: false`), so Bash is **always a serial barrier** regardless of command text.
- **MCP metadata rule** (`packages/core/src/mcp/index.ts:175-265`): `readOnly = readOnlyHint === true` (`:176`), `destructive = destructiveHint === true` (`:178-179`), `concurrentSafe = readOnly || idempotentHint === true` (`:246`), `sideEffectScope = "network"` (`:189`); permission still `needsApproval = true` (`:197`).

### OpenCode V2 (`/Users/ijkzen/Projects/FRONT-Project/opencode`)

- `step.ts:116-129` forks each `"tool-call"` event immediately as a fiber (`Effect.forkScoped`), joining all fibers after stream end (`:143`) with **no concurrency cap and no serial barriers** (`step.ts:83-144`).
- File mutations use per-target locks in sorted resolved-path order (`file-mutation.ts:59-78` `transactionLocks` `KeyedMutex` + `withLock` sorted targets; `Edit`/`Patch`/`Write` use `withLock`, `shell` and `subagent` do not).
- Permission `ask` explicitly supports multiple concurrent pending asks (`permission.ts:289` comment `"parallel asks don't end the step"`).

## Decision

### 1. Safety metadata and `ParallelSafe` rule (`internal/tool/safety.go`, `safety_builtin.go`)

- Add `SideEffectScope` (`"none"`, `"session"`, `"workspace"`, `"system"`, `"network"`, `"userInteraction"`), `SafetyInfo{ReadOnly, Destructive, ConcurrentSafe, ConcurrentSafeSet bool; SideEffectScope}`, `SafetyProvider` interface (`ToolSafety() SafetyInfo`), and `SafetyInfo.ParallelSafe()` implementing **exact ZCode `scheduler.ts:85-107` branch order** (`Destructive` → false; `ConcurrentSafeSet` → `ConcurrentSafe`; `ReadOnly` → true; `SideEffectScope == ScopeNone`).
- **Strict separation from two other orthogonal axes**:
  - `ParallelSafe` never authorizes a call — permission `Gate.Authorize` runs on every call exactly as before (MCP `AskByDefault` stays true even when `readOnlyHint` is true — tested explicitly).
  - `SafetyProvider` is **distinct from P1-3's `ReadOnlyTool`** crash-recovery interface: only `*Read` implements `ReadOnly()` among all 16 built-ins (asserted by test), so parallel-safe `glob`/`grep`/`CronList` do **not** become eligible for committed-result stream recovery.
- **Built-in table (all 16 built-ins implement `SafetyProvider`, 5 parallel / 11 barrier)**:

| class | built-ins | rationale (reference comparison) |
|---|---|---|
| Parallel (`ConcurrentSafe: true`) | `read`, `glob`, `grep`, `CronList` (`ReadOnly: true`, `ScopeNone`) | ZCode `Read`/`Glob`/`Grep`/`CronList` all true/`none`. PathLocks retained inside `read` as inner lock. |
| Parallel explicit (`ConcurrentSafe: true`, `ScopeSession`) | `subagent` (`ReadOnly: false`) | Matches ZCode `Agent` `concurrentSafe: true` so parent fan-out stays parallel (bounded by per-parent `MaxSubagentFanOut` and group cap). `ReadOnly` field set honestly to `false` because child turns can mutate files; scheduling uses explicit `ConcurrentSafe`. |
| Serial barrier (`ConcurrentSafe: false`, `ScopeWorkspace`) | `write`, `edit`, `patch`, `CronCreate`, `CronUpdate`, `CronPauseSelf` (`Destructive: false`); `CronDelete` (`Destructive: true`) | Matches ZCode `Write`/`Edit`/`ApplyPatch`/Cron rows; serial barriers preserve provider-emitted mutation application order (`edit #1` finishes before `edit #2` starts). PathLocks still run inside file tools. |
| Serial barrier (`ScopeSystem`) | `shell` | Matches ZCode `Bash` (`false`/`false`/`system`). Never guesses command read-only from shell text (ZCode's own bash read-only analyzer is not wired to its scheduler; Codex's unconditional `exec_command` parallel=true is deliberately not copied because `shell` can write arbitrary files outside PathLocks). |
| Serial barrier (`ScopeSession`) | `todo`, `skill` | `todo` matches ZCode `TodoWrite` `concurrentSafe: false`. `skill` is a documented **Artemis-specific divergence** from ZCode (`Skill` concurrentSafe=true): Artemis `Skill` calls `env.Skills.Activate` (`skill.go:103`) which mutates session skill activation state, so serializing avoids concurrent session-skill-state races. |
| Serial barrier (`ScopeInteraction`) | `question` | Conservative UX divergence from ZCode `AskUserQuestion` (`concurrentSafe: true`): keeps user questions from interleaving with sibling permission prompts/modals. Documented tradeoff. |

- **Custom, unknown, MCP, and hook resolution** (`tool.Runtime.ConcurrencySafety(workspaceID, name)` using `r.resolve` — exact same built-in-first resolution order as `Execute`):
  1. If **`execute.before` hook** is registered (on `tool.Runtime.hooks` OR `agent.Options.Hooks` — `stepTools` helper checks both), return **serial barrier**: hooks can rename a tool or rewrite input after scheduling (same conservative guard as P1-3 `SafeForCommittedRecovery`, verified A/B test showing parallel pair serializes only when hook present).
  2. Explicit `SafetyProvider` wins; otherwise `ReadOnlyTool` (`ReadOnly() == true`) is parallel read-only.
  3. **Custom static `tool.Options.Tools` entries without metadata** keep **legacy parallel behavior** for compatibility (`tool_concurrency_test.go` `planTool` overlap/streaming tests pass unchanged). This is safe for production daemon because daemon always builds `tool.NewRuntime` with default `Builtins()` (`Options.Tools == nil` → `Builtins()`) and MCP tools via `Dynamic`, and daemon **overwrites** `agent.Options.Tools` at startup — no production built-in lacks explicit `SafetyProvider`.
  4. **Dynamic tools (MCP) without metadata fail closed to serial barrier** (`ScopeNetwork`). MCP `ToolAdapter` and MCP resource tools declare explicit `ToolSafety`:
     - `ToolAdapter`: `concurrentSafe = readOnlyHint || idempotentHint`, `destructive = destructiveHint === true` (ZCode rule; `destructive` vetoes in `ParallelSafe`), `SideEffectScope = ScopeNetwork`. Added `Idempotent`/`Destructive` fields to internal `mcp.Tool` populated from SDK annotations (`IdempotentHint bool`, `DestructiveHint *bool`) — **`DefinitionHash` and approval pins untouched**, `ReadOnly` field meaning/permission unchanged, permission `AskByDefault` unchanged (tested).
     - `ListResourcesTool` / `ReadResourceTool`: read-only network calls → parallel-safe (matches Codex `list_mcp_resources`/`read_mcp_resource` parallel=true and ZCode read-only semantics).
  - Unknown model-emitted tool names (will fail `unknown_tool` without side effects) are parallel-safe so failure feedback isn't serialized.

### 2. Streaming-safe incremental group planner (`agent.Options.ToolMaxConcurrency`, `internal/agent/tool_schedule.go`)

- **Parameter**: `agent.Options.ToolMaxConcurrency` (Go `Options` only — **not** added to `internal/config` keys, matching `DeltaBatchWindow` and `ToolCancelGrace` Options-only precedent and avoiding any project-config scope surface expansion under ADR-0002). `0` uses **`DefaultToolMaxConcurrency = 10`** (ZCode `DEFAULT_MAX_CONCURRENCY = 10`); `>0` uses that group size cap; **`< 0` explicitly disables tool scheduling entirely** (`off` — group stays nil in `start`, no planner/channel allocation, exact legacy immediate goroutine-per-call fan-out).
- **Why incremental instead of ZCode's post-stream batch groups**: Artemis executes tools **during** `readStream` (`readStream` calls `stepTools.start` on each `ToolCalls` event; `TestStreamingToolStartsBeforeStreamFinish` proves a tool runs before `Finish`). Deferring all tool execution to a post-stream `schedule.parallelGroups` pass would break streaming tool execution. Instead we compute the **exact ZCode `groupByParallel` grouping online in provider emission order**:
  - Planner state on `stepTools` (`curParallel`, `curPlanned`, `tailDone`) is touched **only by the single execution actor goroutine** in `start()`. For each incoming call:
    - parallel-safe → append to `curParallel` (if non-nil and `curPlanned < maxConcurrency`), else open a new parallel group (`prevDone = tailDone`, fresh `doneCh`), update `tailDone = new.doneCh`;
    - non-parallel (or hook-barrier) → create singleton barrier group (`prevDone = tailDone`, `plannedCount = 1`), set `tailDone = g.doneCh`, and set `curParallel = nil` (cutting parallel groups on both sides of the barrier — never grouping across a barrier).
  - Planner lazily created on first `start` with `toolMaxConcurrency > 0` (`tailDone` initialized to a pre-closed empty channel so group 0 has zero delay); `safetyMemo` per-attempt map avoids repeated `ConcurrencySafety`/dynamic slice lookups per tool name.
- **Worker execution and barrier chaining**:
  - In `start()`, `planner.assign(parallel, &t.schedMu)` increments `group.pending` **under `schedMu` before `go func(...)` is spawned** so a fast worker can never call `releaseGroup` before `pending` reaches 1.
  - Worker registers `defer t.releaseGroup(group)` **before** the existing outer recover/commit defer (so on LIFO unwind `releaseGroup` runs **after** `executeToolCall` returns, `commitTerminal` writes durable terminal facts, and panic recovery runs — meaning group `i` finishes only after its durable facts and side effects are complete, even on panic).
  - Worker then waits: `select { case <-group.prevDone: case <-t.ctx.Done(): }` before calling `executeToolCall`. Therefore group `i`'s `Prepare`/permission `Authorize`/`Run` never begin until all members of group `i-1` have finished.
  - **Mathematical guarantees**:
    - *DAG / no cycle*: every group depends only on strictly earlier groups (`prevDone` is an older group's `doneCh` or initial closed channel), in chain creation order on one goroutine.
    - *Peak concurrency cap by construction*: groups execute in sequence (`G_i` bodies start only after `G_{i-1}` `doneCh` closed, which closes only when `pending` hits 0 i.e. all `G_{i-1}` workers exited); at any instant only one group's bodies run and its size `<= maxConcurrency` → `maxConcurrentBodies <= maxConcurrency` always. (This also means groups are whole-group join barriers, **not** a global semaphore — tested explicitly: freeing 4 of 5 members never admits group 2 while the 5th member still runs.)
    - *Determinism*: group assignment and `prevDone`/`doneCh` wiring depend **only** on provider emission order, never on goroutine timing — overlap of parallel groups never races scheduler internals (only actual business overlap inside a parallel group is timing-dependent).
    - *Completion exactly once*: `doneCh` closed only inside `releaseGroup` on the `pending == 1 → 0` transition under `schedMu`; `releaseGroup` never double-closes even if called again.
  - **Cancellation and P1-2 `ToolCancelGrace` / `outcome_unknown` compatibility**: when `t.ctx` cancels, every queued group waiter unblocks immediately via `<-t.ctx.Done()` and enters `executeToolCall`, whose **existing pre-cancelled ctx branch** (`tools.go:701` `if ctx.Err() != nil` → `aborted` terminal without executing `Tools.Execute` or `Run`) settles every never-started tool as `aborted` (their tool bodies / external side effects **never run** — tested `qRan == 0`). Workers already in `Run` exit cooperatively or follow existing P1-2 `ToolCancelGrace` (`outcome_unknown` + straggler accounting). Late `releaseGroup` from a straggler still safely closes its group's `doneCh` once and never touches durable facts (`commitTerminal` already refuses closed slots). Tested `qRan == 0`, exactly 1 terminal per slot, 1 `step.ended`, 0 `outcome_unknown` on cooperative cancel.
  - **Ordering preserved unchanged**: `start` still writes `tool.called` synchronously in provider order before spawning goroutines; `t.slots` append order is unchanged; `outcomes()` and conversation assembly are unchanged. Tested `callIDs` and `results` exact order after out-of-order and multi-wave execution.

### 3. Consequences on P1-4 fixtures/benchmarks and unchanged surfaces

- P2-2 turns built-in `shell` into a serial barrier within one turn. Two P1-4 fixtures that had assumed 16/8 concurrent `shell` calls **within one session** overlapped were updated honestly (no assertion weakening — adapted to the new explicit shell contract):
  - `TestProviderEnvelopeFixtureForegroundProcessEnvelopeDuringTools` now runs **8 concurrent cross-session foreground shells** blocked on a deterministic filesystem gate (max ~5s self-termination guard): it still verifies 8 concurrent foreground processes counted in the process envelope with **0 model streams in flight** (structural invariant at the gate, zero sleep-timing race), plus proves P2-2's per-attempt scheduler does **not** serialize across independent sessions. All 8 sessions complete `succeeded` with exactly 1 `tool.success` each.
  - Benchmark cell `contract/toolbatch-fg16-cap2` in `BenchmarkRuntimeProviderEnvelope` became `contract/toolbatch-shell-barrier` (16 `shell` calls of `sleep 0.03` in one session → asserts `fgPeak == 1` foreground process peak and `fgAtZeroModel == 1`, proving serial shell barrier and zero provider permit held during tools). Cell count of `RuntimeProviderEnvelope` stays 30. Historical P1-4 measured numbers in ADR-0036/§9.1 remain unaltered and carry a provenance note.
- Zero OpenAPI/wire/DB migration changes; `tool.called`, `tool.success`/`tool.failed` payloads unchanged; `DurationMs` on tools unchanged (measures tool execution excluding scheduler queue wait — benchmark reports scheduler queue/start wait separately). `internal/tool` PathLocks unchanged. No new telemetry span/metric labels (zero ADR-0030 label allowlist changes); only `make bench` default regex adds `RuntimeToolScheduling` (benchmark count 115 + 23 = **138**; default regex now covers **all 8 §4.2 matrix suites** plus `RuntimeTelemetryOverhead` and `RuntimeProviderEnvelope`).

### 4. Default cap rationale and formal measurements

`DefaultToolMaxConcurrency = 10` is chosen from ZCode's wired `DEFAULT_MAX_CONCURRENCY` (`scheduler.ts:48`, cross-checked against Codex's uncapped RwLock and OpenCode's uncapped fibers — 10 is the only reference-shipped bounded cap). We additionally measured a cap sweep (`4/8/10/16` vs `off`) at pure read batch `b=64` so the choice is data-informed and its throughput tradeoff stated honestly rather than assumed. All numbers below come from one prebuilt non-`-race` binary (SHA-256 `e892c3840dd20e47b7e95b9b44fd47dd0d3dc9c8a9a935b33f9a6835e005d560`, Apple M4 Pro), `-test.benchtime=3x` fixed `b.N=3`, 5 samples per cell (**115 matrix rows, `matrix_rc=0`, `matrix_fail_lines=0` verified by script regex grep — never trusting benchmark binary exit code alone**), plus **24 `/usr/bin/time -l` independent processes** (8 modes × 3 rotated interleaved rounds, `b.N == 3` asserted, all rc 0, `time_all_ok=True`).

Fixture notes (exact scope of each metric):

- `readonly` and `mix/*` cells use tracked simulator tools implementing `tool.SafetyProvider` with the exact safety classes of built-ins (`ScopeNone` parallel reads; `ScopeWorkspace` writes; `ScopeSystem` simulated shells) that perform **real `os.ReadFile`/`os.WriteFile`** and a fixed **2ms simulated I/O hold** (`workDur=2ms`) so physical overlap is measurable rather than quantized by microsecond syscalls and the staggered `tool.called` SQLite write loop. Each op runs on a **fresh pre-cleaned session** so model history shape is constant; model emits prebuilt `ToolCalls` slice (never retained/mutated by runtime) and benchmark waits via broker subscription `Recv` (`SubscribeAll`) — zero SQLite polling inside timer. `max_concurrency` is measured by an atomic active-in-`Run` peak in tool bodies; `tool_wait` measures batch wake timestamp → `Prepare` entry (ms); `parallel_overlap_pairs` and `cross_class_overlaps` are exact pairwise interval overlaps of `Run` intervals computed after `b.StopTimer()`. Hard assertions on `on`: `maxPeak <= cap` (never breached in any of the 115 samples), `cross_class_overlaps == 0` on mixed cells (passed all samples), parallel overlap preserved.
- `stale/write-read` cells use **real built-in `write` and `read`** (`tool.Builtins()`, `allowAll` gate, real files on disk pre-seeded `"OLD-k"`) with pattern `[w0, r0, w1, r1, ...]` (`b/2` pairs = `b` calls). Because these are real uninstrumented built-ins (not `tsBenchTool`), `max_concurrency` is reported as `-1` and interval/wait columns are not instrumented (`-1` / 0) — non-vacuity is proven by **exact `verifyTotal == (batch/2)*b.N`** and **every read call having a durable `tool.success`** (hard-asserted in every op and in fixture tests). Staleness is judged on the **model-facing `read` tool result text** (whether the file still contains `"OLD-k"` instead of `"NEW-k"`). `stale_verify_rate` is stochastic on `off` (lock acquisition race) — per-sample lists/ranges reported below, never just median.

### RuntimeToolScheduling 矩阵中位数表（每格 5 样本 median，固定 b.N=3，无 -race）

| cell | batches/s (min–max) | ms/batch | max concurrency | tool wait p50/p95/p99 ms | parallel overlap pairs | cross-class overlaps | stale verify rate | B/op MiB | allocs/op |
|---|---|---|---:|---|---:|---:|---:|---:|---:|
| `mix/read-mut/b16/off` | 143.0 (116.3–154.1) | 6.995 | 16 | 1.654 / 2.280 / 2.400 | 56.0 | 64.0 | n/a | 1.233 | 8603 |
| `mix/read-mut/b16/on` | 35.5 (35.0–36.0) | 28.180 | 8 | 4.364 / 23.600 / 25.170 | 28.0 | 0.0 | n/a | 1.229 | 8597 |
| `mix/read-mut/b4/off` | 186.7 (176.0–192.0) | 5.357 | 4 | 1.339 / 1.651 / 1.706 | 2.0 | 4.0 | n/a | 0.588 | 5080 |
| `mix/read-mut/b4/on` | 94.2 (89.2–96.7) | 10.620 | 2 | 3.911 / 6.779 / 7.170 | 1.0 | 0.0 | n/a | 0.586 | 5048 |
| `mix/read-shell/b16/off` | 148.7 (146.7–156.1) | 6.727 | 16 | 1.627 / 2.156 / 2.471 | 56.0 | 64.0 | n/a | 1.229 | 8621 |
| `mix/read-shell/b16/on` | 35.5 (31.4–35.8) | 28.150 | 8 | 4.272 / 23.640 / 24.770 | 28.0 | 0.0 | n/a | 1.231 | 8615 |
| `mix/read-shell/b4/off` | 191.0 (186.8–197.0) | 5.236 | 4 | 1.383 / 1.505 / 1.522 | 2.0 | 4.0 | n/a | 0.592 | 5041 |
| `mix/read-shell/b4/on` | 93.2 (92.5–95.7) | 10.730 | 2 | 3.892 / 6.839 / 7.093 | 1.0 | 0.0 | n/a | 0.589 | 5056 |
| `readonly/b1/off` | 199.4 (192.1–207.2) | 5.016 | 1 | 1.232 / 1.287 / 1.287 | 0.0 | 0.0 | n/a | 0.425 | 4131 |
| `readonly/b1/on` | 196.2 (192.3–200.7) | 5.098 | 1 | 1.348 / 1.527 / 1.527 | 0.0 | 0.0 | n/a | 0.427 | 4139 |
| `readonly/b16/off` | 150.0 (109.3–152.8) | 6.667 | 16 | 1.732 / 2.310 / 2.436 | 120.0 | 0.0 | n/a | 1.239 | 8567 |
| `readonly/b16/on` | 104.5 (101.5–113.4) | 9.568 | 10 | 1.846 / 5.205 / 5.209 | 60.0 | 0.0 | n/a | 1.235 | 8552 |
| `readonly/b4/off` | 187.2 (180.3–187.9) | 5.342 | 4 | 1.298 / 1.600 / 1.669 | 6.0 | 0.0 | n/a | 0.586 | 5019 |
| `readonly/b4/on` | 191.1 (127.7–195.0) | 5.232 | 4 | 1.353 / 1.477 / 1.532 | 6.0 | 0.0 | n/a | 0.591 | 5044 |
| `readonly/b64/cap16` | 56.8 (56.0–57.2) | 17.600 | 16 | 7.974 / 12.670 / 12.680 | 480.0 | 0.0 | n/a | 3.833 | 22563 |
| `readonly/b64/cap4` | 19.9 (18.7–20.2) | 50.220 | 4 | 24.040 / 44.350 / 46.070 | 96.0 | 0.0 | n/a | 3.792 | 22504 |
| `readonly/b64/cap8` | 34.9 (31.7–35.9) | 28.620 | 8 | 13.230 / 23.170 / 23.880 | 224.0 | 0.0 | n/a | 3.813 | 22551 |
| `readonly/b64/off` | 82.7 (81.0–87.3) | 12.100 | 44 | 2.940 / 7.995 / 8.262 | 1081.0 | 0.0 | n/a | 3.797 | 22460 |
| `readonly/b64/on` | 38.4 (37.0–38.6) | 26.080 | 10 | 10.760 / 20.850 / 21.770 | 276.0 | 0.0 | n/a | 3.832 | 22552 |
| `stale/write-read/b16/off` | 164.9 (139.9–168.9) | 6.063 | -1 | -1.000 / -1.000 / -1.000 | 0.0 | 0.0 | 0.125 | 2.523 | 13109 |
| `stale/write-read/b16/on` | 137.0 (130.2–144.1) | 7.297 | -1 | -1.000 / -1.000 / -1.000 | 0.0 | 0.0 | 0.000 | 2.489 | 13064 |
| `stale/write-read/b4/off` | 264.5 (184.2–271.8) | 3.780 | -1 | -1.000 / -1.000 / -1.000 | 0.0 | 0.0 | 0.167 | 1.252 | 7602 |
| `stale/write-read/b4/on` | 254.6 (245.2–256.1) | 3.928 | -1 | -1.000 / -1.000 / -1.000 | 0.0 | 0.0 | 0.000 | 1.243 | 7590 |

### RuntimeToolScheduling 进程 CPU/RSS 表（每模式 3 交错进程 median (min–max)，固定 b.N=3）

| cell | batches/s (median) | user s | sys s | 总 CPU s | 峰值 RSS MiB | max concurrency | cross overlaps | stale rate |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| `readonly/b64/off` | 80.1 (80.1–82.6) | 0.080 | 0.060 | 0.140 (0.140–0.150) | 29.4 (29.0–29.7) | 37 | 0 | n/a |
| `readonly/b64/on` | 38.2 (29.8–39.8) | 0.090 | 0.070 | 0.160 (0.160–0.170) | 29.9 (29.8–30.1) | 10 | 0 | n/a |
| `readonly/b64/cap4` | 20.1 (20.0–20.3) | 0.100 | 0.070 | 0.170 (0.160–0.180) | 29.5 (29.3–29.8) | 4 | 0 | n/a |
| `readonly/b64/cap16` | 55.5 (55.0–55.8) | 0.090 | 0.070 | 0.160 (0.160–0.160) | 30.7 (30.4–30.7) | 16 | 0 | n/a |
| `mix/read-shell/b16/off` | 138.5 (137.0–148.7) | 0.050 | 0.040 | 0.090 (0.090–0.090) | 28.7 (28.5–28.9) | 16 | 64 | n/a |
| `mix/read-shell/b16/on` | 32.6 (32.4–34.7) | 0.060 | 0.040 | 0.100 (0.100–0.100) | 28.2 (28.0–28.3) | 8 | 0 | n/a |
| `stale/write-read/b16/off` | 157.6 (129.0–158.9) | 0.060 | 0.040 | 0.100 (0.100–0.110) | 29.3 (29.2–29.6) | -1 | 0 | 0.042 |
| `stale/write-read/b16/on` | 134.2 (130.4–141.9) | 0.060 | 0.040 | 0.100 (0.100–0.100) | 28.5 (28.3–28.7) | -1 | 0 | 0.000 |

**Decision and honest tradeoff summary**:

1. **P2-2 acceptance criteria met by measured invariants**: across all `on` matrix samples (`mix` and `stale`), `maxConcurrency` never exceeded cap (`10` default or explicit cap), `cross_class_overlaps` and dangerous shell/mutation interleavings were **0**, and stale verification reads dropped from `off` median **12.5% (`b16`, 4/5 samples non-zero: 0.083–0.208 range with one 0.0 outlier)** and **16.7% (`b4`, 4/5 non-zero: 0.0–0.5 range)** to **0.000 in all `on` samples**. Independent read-only batches keep real parallelism: pure `readonly/b4/on` overlaps all `C(4,2) = 6` pairs with throughput equivalent to `off` (191.1 vs 187.2 batches/s, overlapping ranges); mixed `read-mut`/`read-shell` `b16/on` overlaps all `C(8,2) = 28` read-cluster pairs (`max_concurrency = 8`) while achieving `cross_class_overlaps = 0` — safety barriers do not fall back to "everything serial" for reads.
2. **Throughput cost of barriers (explicitly not hidden)**: serializing unsafe/mutation/shell tools costs parallel overlap throughput on mixed batches (`read-mut/b16` 35.5 vs `off` 143.0 batches/s; `read-shell/b16` 35.5 vs 148.7) and on pure reads above cap (`readonly/b16/on` 104.5 at cap 10 vs `off` 150.0 uncapped; `readonly/b64/on` 38.4 vs `off` 82.7 at `workDur=2ms` fixed work). That is the deliberate price of ordering safety and bounded fan-out, measured directly — consistent with report's instruction not to equate shorter wall time with correctness or treat caps as free speedups.
3. **Default cap = 10 (not 4 or 16)**: at `b64` fixed 2ms work, throughput scales linearly with concurrency cap (`cap4` 19.9 batches/s / `max=4`; `cap8` 34.9 / 8; `cap10` 38.4 / 10 — note `cap10` is slightly above linear 4/8 trend due to group boundary rounding `ceil(64/cap)`; `cap16` 56.8 / 16; `off` 82.7 with observed peak 37–45 because `tool.called` SQLite serialization staggers goroutine starts). Cap 4 strangles parallel-safe read concurrency (19.9 batches/s) while cap 10 preserves strong parallel overlap (276 overlapping read pairs/batch, `max_concurrency=10` in every sample) and matches ZCode's wired default. Cap 16 gives higher synthetic fixed-work read throughput (56.8) at the cost of higher concurrent tool/process fan-out; we prefer ZCode's wired 10 for resource bounding and leave `Options.ToolMaxConcurrency` adjustable for Go embedders (`<0` off). Process CPU-s across `b64` modes (`0.14–0.17 CPU-s`) and RSS (`29–31 MiB`) are close/small-sample noisy for this tiny work volume — not over-interpreted.
4. **Barriers + PathLocks are complementary, not redundant**: PathLocks still protects same-path file transactions during execution (and against concurrent non-scheduled writers), while barriers add cross-tool causal order (`write→read` fresh verification, `shell-before-edit` reading pre-edit content) and fan-out cap. Non-parallel tool `DurationMs` semantics and model-facing result order are unchanged.

**Final gates and cross-platform checks (measured locally)**:

- Focused `golangci-lint@v2.15.0` on touched packages: **`0 issues.`** (`focused_lint_rc=0`).
- `make licenses`: **`licenses_exit=0`** (zero new modules; `go.mod`/`go.sum`/license allowlist untouched).
- `make check-cross`: **`check_cross_exit=0`** (darwin/linux/windows vet + test cross-compilation green).
- Default `make bench` regex smoke (without overriding `BENCH`): `make bench BENCHTIME=3x BENCH_COUNT=1 BENCH_PKG=./internal/agent` → **`make_bench_smoke_rc=0 lines=138 fail_lines=0`** (115 prior + 23 new `RuntimeToolScheduling` = **138 benchmark lines**; also confirms all 30 updated `RuntimeProviderEnvelope` cells pass under the default regex).
- Full `make check` (started at CPU busy 14.79% < 30%, log `/tmp/artemis-p3-2-make-check.log`): **`make_check_exit=0`**, **0** `--- FAIL`/`^FAIL` lines, full-repo lint **`0 issues.`**, all static targets green, test shards all `ok`:
  - `ok  	github.com/ijkzen/artemis/internal/clienttext	0.866s`
  - `ok   __internal_ui (15s)`
  - `ok   __internal_mobileui (15s)`
  - `ok   __internal_daemon (15s)`
  - `ok   __internal_state (15s)`
  - `ok   __sdk_server (18s)`
  - `ok   __internal_agent (98s)`
  - `ok   rest (93s)`
- Completion (local): `2026-12-29T16:18:14`. Zero OpenAPI/`protocol/`/migration/`internal/config` changes (`ToolMaxConcurrency` is a Go `Options` field only). All eight §4.2 matrix suites are now implemented and covered by the default `make bench` regex.
