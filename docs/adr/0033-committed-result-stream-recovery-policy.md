# Committed-result stream recovery policy and bounded read-only continuation

**Status:** accepted (2026-12-29, Phase 2 P1-3 implementation under user-confirmed scope: complete all five Phase 2 items sequentially, one commit per item on `main`). Supersedes Phase 1's "never retry once any tool started" fallback *only* for the explicitly proven safe read-only, fully settled policy below; P1-1's cancellation and Phase 2 P1-2's `outcome_unknown` rules (ADR-0032) are preserved and tightened into policy guards.

## Context

Artemis starts tool execution mid-stream as soon as `ToolCalls` arrives. Before P1-3, `runStep` explicitly forbade retry/compaction once any tool had started (`attemptTools.len() > 0`), because blindly retrying the pre-tool `request` would replay the model's earlier `ToolCalls` and execute already-accepted tools a second time. That protected against duplicate tool side effects, but it also turned **every** retryable network/rate-limit break occurring after a read-only tool's `tool.success` was durably committed into a terminal `failed` turn (`rate_limited`).

The first-half durability needed for recovery already existed: each started tool writes its terminal fact (`tool.success`/`tool.failed`), and `runStep`/`execute` flushes assistant message text. What was missing was using the durable paired history to issue a **follow-up model request** in the same execution/claim instead of failing. Phase 0 pinned this gap with `TestRetryableStreamFailureAfterCommittedToolResultStopsExecution` (waits on live durable `tool.success` before injecting `rate_limited`, then validated that a second provider request would only be answered if its tail preserved the original user message, the assistant `ToolCalls`, and the paired `RoleTool` result).

## Reference grounding (primary source)

- **ZCode** (`/Users/ijkzen/Projects/FRONT-Project/ZCode`):
  - `apps/zcode-cli/packages/core/src/runtime/methods/turn-model-step.ts:362-374`: in the model step catch block it calls `streamingToolCoordinator.recoverFromModelFailure(...)` and on `true` returns `"continue"` into `turn-loop.ts` **without** setting `normalInputPreparationPending` — the loop does not drain new input and does **not** append any continuation/user prompt; the next request is built from committed `turnRequestState.entries` ending in tool results.
  - `streaming-tool-coordinator.ts:78-126` (`prepareAcceptedToolSettlement`/`commitAcceptedToolSettlement`) and `turn-tools.ts:87-139`: already-streamed results in `streamedResultsById` close their ledger and are **never** passed back to the executor (`pendingToolCalls` filters them out); non-streamed/accepted-but-unexecuted calls get synthetic `"not_executed"` error results rather than being silently dropped.
  - `streaming-tool-coordinator.ts:399-422` (`shouldExecuteToolDuringStream`): ZCode only runs tools mid-stream that declare `readOnly`, `concurrentSafe`, non-destructive, no approval, no user interaction, `sideEffectScope === "none"`. Artemis Phase 1/P2-2 has **not** added mid-stream capability gating (`Runtime` still starts all tools mid-stream), so Artemis must not claim ZCode's mid-stream safety; it enforces safety at **recovery eligibility** instead.
- **Codex** (`/Users/ijkzen/Projects/RUST-Project/codex`):
  - `codex-rs/core/src/session/turn.rs:1618-1750` (`run_sampling_request` inner retry loop): `initial_input` is taken on the first attempt and set to `None` afterwards, so retried sampling requests build their prompt from `sess.clone_history().await.for_prompt()` — the current in-memory history which already contains tool outputs committed during streaming (`turn.rs:2780`, `stream_events_utils.rs:95-102` via `record_conversation_items`). Retrying a model request after tool outputs are committed simply re-issues the model call against updated history with tool results at the tail — **no tool re-execution and no extra user prompt**.

Artemis adopts the exact **request shape** shared by ZCode and Codex: **rebuild from durable conversation history ending in `RoleTool` results, with no synthetic user continuation nudge, and never re-run already-committed tools.**

## Decision

### 1. Explicit read-only capability opt-in, never name-based trust

- New interface in `internal/tool/tool.go`: `type ReadOnlyTool interface { ReadOnly() bool }` — explicit opt-in for built-in tools proven pure read-only/idempotent. Only `*tool.Read` implements it in this batch (`internal/tool/read.go`, `ReadOnly() bool { return true }`). Embedding wrappers (like tests' `countingReadTool{*tool.Read}`) inherit it.
- Custom tools merely *named* `"read"`, MCP tools, `shell`, `write`, `edit`, `patch` do **not** implement `ReadOnlyTool` and therefore never qualify (verified by an adversarial spoof test using `planTool{name: "read"}`).
- `(*tool.Runtime).SafeForCommittedRecovery(env, name, input)` (`internal/tool/read_only_recovery.go`) checks:
  1. `len(input) > 0 && json.Valid(input)` (incomplete/invalid arguments refused).
  2. `tool.Runtime.resolve(env.WorkspaceID, name)` (same workspace registry resolution `Execute` uses, including workspace tools) returns a value implementing `ReadOnlyTool` with `ReadOnly() == true`.
  3. **No `HookExecuteBefore` hook present** on `env.Hooks` or `r.hooks` (`Has(hook.DomainTool, hook.HookExecuteBefore, "")`). Reason: `Execute` runs `HookExecuteBefore` *before* resolution (`internal/tool/tool.go:584-601`) and allows it to rename `event.Tool` or change input — checking only `call.Name` would risk a renamed hook turning a `"read"` into `"write"`. Rather than re-running hooks (hooks are user code and must not run twice) or mirroring partial hook state, the presence of such hooks conservatively disables committed-result auto-recovery (documented tradeoff).

### 2. Three explicit recovery policies (`internal/agent/tool_recovery.go`)

After `stop()` settles per-slot terminal accounting (`stepTools.stop()` runs in the attempt closure's defer before `runStep` inspects errors), `classifyCommittedRecovery(attemptTools, calls)` classifies into three disjoint policies:

| Policy | Condition | Recovery behavior | Error/UX on non-recovery |
|---|---|---|---|
| **`recoverable`** | `attemptTools.len() > 0` AND `total == len(calls)` (every stream-emitted `calls` entry got a durable `tool.called` — catches partial `start` failure); every call passes `SafeForCommittedRecovery`; **every** slot passes `isCleanlySettled()` | Auto-recovery within `MaxRetries` budget, 0 tool re-runs | N/A (or budget-exhausted note below) |
| **`partial_unsettled`** | All calls pass `SafeForCommittedRecovery`, but `cleanCount < total` — at least one started slot ended as `aborted` (cancelled by `stop()`), `outcome_unknown` (P1-2 grace close), or its store append failed (`!durableWritten`) | **No auto-recovery.** Never washes `aborted`/`outcome_unknown` into "safe settled" | `ExecutionFailedData.Code` unchanged (e.g. `rate_limited`); `Message` appends explicit suffix `stream interrupted after partial/uncertain tool settlement: K of N read-only calls cleanly settled... no tools re-run` |
| **`ineligible`** | Any call not `SafeForCommittedRecovery` (mutation/write/shell/custom same-name/hook-rename/invalid input) OR `total != len(calls)` (partial announcement/`start` failure) | **No auto-recovery.** Runtime never re-executes the batch | `Code` unchanged; `Message` appends explicit non-read-only/unverified suffix (`committed results kept paired and runtime did not re-run tools — review side effects before retrying`) |

Slot `isCleanlySettled()` reads under `slot.mu` and requires `s.durableWritten && !s.closedUnknown && s.failureType != "aborted"`, backed by fields `durableWritten`/`failureType` recorded in `commitTerminal` only when the durable append returned `nil` (`failureType` = `""` for `tool.success`, `term.failureType` for failure). A genuine non-abort read failure (e.g. `file_not_found` durable `tool.failed` committed naturally before failure) counts as settled because its terminal outcome is a real committed tool fact; cancellation-produced `aborted` and `outcome_unknown` never do.

Mapping to report §P1-3's four injection boundaries (all covered by tests and benchmark scenarios):

- **`ToolCalled 后`（结果前断流）**：工具仍在 `Run` → `stop()` cancels it to `aborted` → `partial_unsettled` → no auto-recovery, runs == 1, 0 re-runs, no open tools, message explains partial settlement.
- **`tool success 后`**：read-only `tool.success` durable before failure → `recoverable` → 100% recovery within budget, provider called twice, read `Run` count stays **1**.
- **`部分 sibling 完成后`**：A's `tool.success` durable, sibling B still parked in `Run` and cancelled to `aborted` → `partial_unsettled` → policy enforced (no auto continuation), A's result and B's `aborted` stay paired (`OpenToolCalls` 0), total runs == 2 (zero re-runs).
- **`Finish 前`（所有 call 已 commit 后、Finish 前断流）**：all read-only settled → `recoverable` → 100% recovery with tail containing all `RoleTool` results paired to their call IDs (tested with two read calls).
- **Mutation 已提交（补充明确策略边界）**：`write` committed `tool.success` then stream fails → `ineligible` → no auto-recovery, file written once, `write` `Run` == 1, `model` called once, non-read-only policy note present.

### 3. Recovery mechanics and ledger invariants in `runStep`

Recovery trigger inside `runStep`'s loop: `kind == retry` (from `classify` of a `provider.Error` with `Retryable == true`) AND `code != provider.CodeRepetitionLoop` (repetition-loop resend semantics are separate and intentionally not mixed) AND `ctx.Err() == nil` (not user/shutdown interrupted) AND `policy == recoveryPolicyRecoverable` AND `canRetry` (`attempts < r.opts.MaxRetries`). `failureInactivity` (`errInactivity`) and non-retry terminal errors are **not** auto-recovered in this batch (`inactivity` sentinel behavior preserved). Sharing `attempts`/`MaxRetries` guarantees that a stream failing repeatedly after tools always terminates rather than looping forever.

Recovery block execution order (mirrors existing partial-output continuation at `execution.go` so P0-1 once-per-message ledger is preserved):

1. `attempts++`, increment `execTrace` atomic `committedRecoveries` (`artemis.committed_result_recoveries` root span attr, allowlisted non-negative int), emit transient `session.retry` via `r.publishRetryScheduled` (UI retry visibility with `MaxRetries` budget).
2. `r.sleepRetryTraced(callCtx, delay, "primary", mcs)` backoff (`delay = r.retryDelay(attempts, err)`, respects `Retry-After` and interrupt). **Slept BEFORE `completeMessage`**: if sleep is interrupted by user cancel, `closeOpenMessage` flushes the still-open streaming assistant `messageID` exactly once and returns `errInterrupted` — never double-completing a message.
3. `r.completeMessage(ctx, sessionID, messageID, ...)` completes the tool-calling assistant message (`status='complete'`) once. This is required because `buildProviderMessages` skips non-`complete` messages; completing pairs `assistant(ToolCalls)` with its committed `RoleTool` exchanges structurally.
4. Rebuild `request` via `r.providerRequest(ctx, sessionID)` (now using P1-1's single-transaction snapshot loader) → tail is the committed `RoleTool` result(s). **No `persistTurnNudge` user prompt** (ZCode/Codex parity and Phase 0 `committedReadContinuation` validator).
5. Allocate a new assistant `messageID`, append `EventMessageStarted{MessageID, Step: step}` (same local `step` and `execution.step`), `setStreaming`. Reset `text`, `rawUsage`, `usage`, `calls` (`= nil`), `reasoning`, `finishReason`; set `nextCause = "continuation"`. `continue` `runStep`'s `for` loop.

Invariants guaranteed and tested:

- **Step boundary**: one `step.started` and one `step.ended` per step (`execution.step` not incremented by recovery; `runTurn` calls `endStep` once after `runStep` returns). Snapshots (`captureStep` start/end of step) still bracket the whole step's side effects.
- **Message completion once**: first assistant message completed exactly once in step 3; recovery answer message completed exactly once at normal `runStep` completion. With 1 recovery, `message.started` == 2 and `message.completed` == 2 across **2 distinct MessageIDs**, each count 1 (`P0-1` `clearStreamingMessage` contract intact).
- **Turn loop convergence**: `calls` reset to `nil` so after recovered model answer (text + `Finish`, no new tool calls) `runStep` returns `stepResult{calls: nil, text: ...}` and `runTurn` finishes the turn cleanly on `succeeded` instead of opening a spurious extra tool step — verified by exact `model` provider calls == **2** and `execution.succeeded` == 1.
- **Telemetry identity & spans**: recovery stays inside the same logical `model.call` span (1 primary `model.call` span for the step) and emits one `model.attempt` span per physical stream (2 primary attempts: initial `cause="initial"` + recovery `cause="continuation"`). Using `"continuation"` reuses the bounded `causeNormalizer` allowlist and preserves `modelAttempts == modelCalls + retries + continuations + repetitionResends + overflowCompactions` exactly (reported `continuations` in `run --json` includes both partial-output and committed-result continuations; root `artemis.committed_result_recoveries` disambiguates tool-result recoveries). `phaseTool`/`phaseRetryBackoff`/`phaseModel` stack phases and `assertSingleRootConservedTrace` pass unchanged.

## Non-recovery failure compatibility

`ExecutionFailedData.Code` is **not changed** (`rate_limited` etc. stay stable for clients and tests — e.g. `TestProviderFailureCancelsToolsWithoutRetry` on custom `"hanging"` non-read-only tools keeps asserting 1 model call and `code == rate_limited`). Distinguishing "断流发生在已有工具之后" is done via the deterministic `Message` suffix policy note from `committedRecoveryNote` plus existing durable tool pairings. `localFailure` (store append failure), `failureInterrupted` (`errInterrupted`) and `failureInactivity` (`errInactivity`) paths are unchanged.

## Benchmark and observability (`BenchmarkRuntimeStreamRecovery`)

- Added to `make bench` default `BENCH` regex (`...|StreamRecovery`) in `Makefile` — it was one of §4.2's deferred suites intentionally assigned to the P1-3 phase. 3 scenarios (`read-committed-success`, `partial-sibling-abort`, `mutation-write-committed`) × `telemetry` off/on = 6 sub-benchmarks.
- Every op uses a fresh store/session/`Runtime` created **outside** the timer (`prepareRecoveryRun` drives event-driven `sub.Recv(ctx)` to the exact pre-injection durable boundary: `tool.success` durable, or A `tool.success` + B `bParked` for partial). Timer measures ONLY `close(failCh)` → execution terminal event via subscription (`ns/op` equals mean `recover_to_terminal` ms; `recover_to_terminal_p50_ms`/`p95_ms` also reported). `cleanup` (releasing failCh, `Shutdown`, closing store, removing dir) runs outside timer.
- Fixed fake providers do not retain request slices (`extBenchProvider` + `scriptedStream`/`extSliceStream`); token costs recorded via `usageTrackingStream` wrapping `Next` to sum `*provider.Usage` per physical `call` index and summing indices ≥1 (`recovery_input_tokens_mean`/`recovery_output_tokens_mean` = input/output tokens of continuation model calls). Per-op `policyOK` is **hard-asserted** inside the benchmark (`b.Fatalf` on mismatch), and reported metrics include `recover_success_rate`, `policy_compliance_rate`, `tool_reruns_per_turn` (`runsTotal - expectedInitialRuns` clamped ≥0 — catches any runtime batch re-execution independent of new model `ToolCalls`), `orphan_open_calls_mean`, `unknown_outcomes_mean`.
- Fixture test `TestStreamRecoveryBenchmarkScenariosMeetPolicies` runs all 6 scenario/telemetry cells in `make check` under `-race`.
