# Bounded tool cancellation grace, outcome_unknown terminals, and straggler tracking

**Status:** accepted (2026-12-29, Phase 2 P1-2 implementation under user-confirmed scope: complete all five Phase 2 items sequentially, one commit per item on `main`). Supersedes the open uncooperative-wait behavior characterized in Phase 0 (`TestInterruptUncooperativeToolWaitsForRunReturn`, now target test `TestInterruptUncooperativeToolSettlesBoundedUnknownBeforeRunReturn`) and amends ADR-0030's telemetry allowlists (adds bounded `outcome_unknown` value and `artemis.outcome_unknown_tools` root attribute). No OpenAPI/wire enum change.

## Context

Before P1-2, `stepTools` used `t.cancel()` + unbounded `t.wg.Wait()` in `stop()`, and `wait()`/`controlInterrupt()` also called unbounded `t.wg.Wait()`:

- On user `Interrupt`, the provider stream's context cancelled promptly, but `runStep` could not close `execution.interrupted` until every started tool goroutine returned. A single tool `Run` (or hook/`Authorize` stage) ignoring `ctx` held execution `running` and its tool call open forever. `Runtime.Shutdown` and daemon's ~10s graceful-shutdown budget then timed out and returned an error **without** persisting an execution terminal, leaving live actors and tools racing subsequent store close or post-restart recovery.
- Phase 1 `BenchmarkRuntimeCancellation` measured the current facts (`uncooperative` measured only cancel delivery ~0.032ms while terminal waited untimed on `Run` return; cooperative exec terminal p50 ~0.48ms, permission-wait ~0.46–0.48ms, real shell `sleep 30` termination p50 ~23.65ms / p95 <25ms).

## Reference grounding and why Go differs from Codex

- **ZCode** (`/Users/ijkzen/Projects/FRONT-Project/ZCode`): `STREAMING_TOOL_CANCEL_DRAIN_TIMEOUT_MS = 250` (`apps/zcode-cli/packages/core/src/runtime/methods/streaming-tool-coordinator.ts:45`) bounds the drain race (`raceWithTimeout`, `Promise.race` at lines 424–436 — never cancels the losing promise). Unsettled calls on recovery/fallback receive `createSyntheticStreamedToolResult(..., "unknown_execution_state")` (`:78-94`), whose message states side effects may be unknown and instructs inspecting state before retrying (`streaming-tool-synthetic-result.ts:15-19`). Still-running promises are tracked in `residencyBlockingWork` with a counter (`runtime/methods/residency.ts:11-37`) so work is not forgotten when abandoned.
  - **ZCode limitation we deliberately do not copy**: ZCode's `raceWithTimeout` drops the late result reference, and `streaming-tool-coordinator.ts` comments acknowledge the durable tool part can still be overwritten by the underlying executor later. In Artemis a late `tool.success` event would also overwrite `ToolExchanges` replay state (`toolExchanges` indexes by `ToolCallID` and applies `ToolSuccess` onto the slot), violating our once-only ledger.
- **Codex** (`/Users/ijkzen/Projects/RUST-Project/codex`): `GRACEFULL_INTERRUPTION_TIMEOUT_MS = 100` (`codex-rs/core/src/tasks/mod.rs:71,915-1008`) waits 100ms and then calls `JoinHandle::abort()` (drops the tokio future, running `Drop` cleanup), and per-tool `dispatch_handle.abort()` (`tools/parallel.rs:248-273`); missing outputs are lazily backfilled by `ensure_call_outputs_present` (`context_manager/normalize.rs:20-120`).

Go has **no safe goroutine kill** (`JoinHandle::abort` equivalent): `context.Cancel` is cooperative only. Therefore Artemis adopts ZCode's **250ms cooperative grace + explicit `unknown_execution_state`-style warning + straggler tracking** model, adds a **stronger atomic single-terminal commit** so late results can never write a second durable terminal, and explicitly does **not** claim Codex's 100ms future-drop guarantee or use `aborted` wording for abandoned side effects.

## Decision

### 1. Bounded cancellation grace (`ToolCancelGrace`, default 250ms)

- `agent.Options.ToolCancelGrace` (`<= 0` normalized by `withDefaults` to `DefaultToolCancelGrace = 250 * time.Millisecond`) is a **Go `Options` setting only** — no `internal/config` key is added, so project config cannot alter it (ADR-0002).
- 250ms is validated against Phase 1's own measured baselines: cooperative cancellation terminal p50 is ~0.48ms and real shell process termination p50 is ~23.65ms (p95 <25ms), giving **>10× headroom** over real process cleanup while bounding genuinely stuck code to a quarter second.
- Bounded drain runs in `stepTools.stop()` (`cancel()` first, idempotent via `stopped` bool so deferred repeat calls return immediately) **and** in `stepTools.wait()` when `t.ctx` is cancelled while tools are still running (user Interrupt after normal stream end, or sibling `controlInterrupt` cancel).
- `drain` waits on per-slot `done` channels (`doneOnce`), never unbounded `wg.Wait()`. A single `time.Timer(grace)` starts on first cancel observation; after it starts, the `ctx.Done()` select case is set to `nil` so a closed context channel never causes a busy spin. On timer expiry `closeRemainingOutcomeUnknown` closes every still-unfinished slot **before `stop()`/`wait()` returns**, so the execution can immediately close its own terminal with every `tool.called` already paired.

### 2. Atomic per-slot terminal commit — exactly one durable terminal fact

`executeToolCall` now computes and returns `(out, terminalToolFact, callErr)` **without writing durable events itself**. Its sole caller (the slot goroutine in `start`) commits through `slot.commitTerminal` under `slot.mu`; the panic recovery `defer` uses `slot.commitPanic` under the same mutex.

- Both commit paths check `if s.finished || s.closedUnknown { return }` **inside `s.mu`**, execute the single SQLite append (`failTool`/`recordToolSuccess` → `appendEvents` → `persistContext`, which detaches cancel and preserves trace values so `event.append` spans stay in the execution trace) while holding `s.mu`, and then set `s.finished = true` and slot `outcome`/`err`.
- Because a single SQLite append on the writer pool takes sub-millisecond/millisecond time (far inside grace), holding `s.mu` across it is safe and means the grace sweeper and the tool finisher serialize with **no race window**: either the real terminal commits first (sweeper sees `finished` and does nothing) or `closeSlotOutcomeUnknown` commits `tool.failed(outcome_unknown)` first (`closedUnknown=true`), after which the straggler's later commit returns immediately **without touching `r.store` or slot fields**.
- Consequence: `OpenToolCalls` is empty once the execution terminal commits, `ToolExchanges` replay can never flip an `outcome_unknown` error into a later `tool.success`, and exactly one `tool.failed`/`tool.success` exists per `tool.called` forever — even after straggler release or during daemon store close.

### 3. `outcome_unknown` tool failure shape vs execution status

- Synthetic terminal event is a normal `session.tool.failed` (`protocol.ToolFailedData` is unchanged on the wire) with:
  - `Error.Type = "outcome_unknown"` (new model-facing error type string; `ToolErrorData.Type` is a plain string in `protocol/event.go`, not an OpenAPI enum),
  - `Message`/`Content` stating explicitly that the tool did not finish within the grace after cancellation, its outcome and external side effects are **unknown** and it may still be running in the background, it is **not** known to be aborted, and the model should inspect state before retrying and avoid blindly repeating side-effecting actions.
- Cooperative tools that respond to `ctx` cancellation inside grace keep their existing `"aborted"` (`failureOf` mapping `context.Canceled` → `aborted`) or permission/control failure types — they never become `outcome_unknown`.
- Execution status/terminal events are **unchanged** and require no wire enum edits:
  - User `Interrupt` (and interrupt cancelling `wait()`): execution still commits `execution.interrupted` with `reason=user` (`closeInterrupted` unchanged) once tool terminals are durable, releasing the durable claim exactly as before.
  - Model/provider failure path (`defer attemptTools.stop()`): execution closes its normal `execution.failed` (or non-retry error path) once tool terminals are durable — verified by test with `tool.failed` count 1 (`outcome_unknown`) and `execution.failed` count 1 before `Run` release.
  - Bare permission reject / question dismissal (`controlInterrupt`): a cooperative control-decline slot commits its real `aborted` `tool.failed` and sets `slot.err = ErrControlInterrupt` (never overwritten by `closeSlotOutcomeUnknown` since `finished=true`), so `controlInterrupt()` still detects it and `runStep` follows the existing `errInterrupted` user-control path. `controlInterrupt()` and `outcomes()` now read slot fields under `slot.mu` and never call `wg.Wait()`.

### 4. Straggler lifecycle and visibility (never forgotten, never touching closed store)

- `stepTools.wg` (`Add(1)` per started goroutine, `Done()` in its outer `defer`) is still maintained for goroutine accounting, but **no execution-actor path calls unbounded `wg.Wait()` on it**.
- `Runtime` gains `abandonedTools atomic.Int64` and exported method `RunningAbandonedTools() int64` (nil-receiver safe). It is incremented **inside `slot.mu`** when `closeSlotOutcomeUnknown` transitions a live slot and marked via `slot.abandonedCounted`; the goroutine's outer `defer` reads and clears `abandonedCounted` under `slot.mu` and decrements `abandonedTools` exactly once **after `commitTerminal` already refused to write its result**. Therefore `RunningAbandonedTools() == 0` is a strong signal: every abandoned goroutine has not only returned from `Run` but has passed its terminal-commit gate and written nothing.
- If a straggler never exits until process exit, Go cannot reclaim its stack/goroutine — but it is counted live for the process lifetime, has already been durably paired, and can never write to `store` after release. No per-session maps are added on `Runtime` (only one `atomic.Int64`, ADR-0020 compliant); all per-slot state becomes garbage once both the execution references and the goroutine closure drop it.

### 5. Telemetry and timing conservation

- `tool.call` span for an unknown-closed call is ended by `closeSlotOutcomeUnknown` as `outcome="failed"` with `artemis.error_type="outcome_unknown"` and `prepare_ms`/`permission_ms`/`run_ms` read from slot `atomic.Int64` stage accumulators (written by the existing stage observer). When the straggler's `executeToolCall` eventually returns, its `span.End(...)` defer runs as a once-only **no-op**, so span duration and `artemis.tool.execution.duration` metric are recorded exactly once and end **before** root span closes (`child duration <= root` and `tool.call` per-call pairing invariants hold — verified via `assertSingleRootConservedTrace`).
- Root `invoke_agent` span gains non-negative integer attribute `artemis.outcome_unknown_tools` (added to `normalizeSpanAttr`'s numeric key allowlist).
- `artemis.tool.cleanup.duration` is observed with outcome `"succeeded"` when all tools settled within grace and `"outcome_unknown"` when at least one slot closed unknown. `"outcome_unknown"` is added to `outcomeNormalizer` and `errorTypeNormalizer` bounded enum allowlists (`+1` fixed value each; cardinality remains mathematically bounded and canary tests pass).
- `phaseTool` push/pop around drain/stop/wait stays on the execution goroutine only, so seven-bucket integer-ms timing conservation (`sum == totalMs`, all buckets `>= 0`) is unchanged.

## Consequences and explicit boundaries

- **Not a sandbox and not a goroutine kill** (consistent with ADR-0001 permission posture): Go code that permanently refuses to return from `Run` still occupies its goroutine until it returns or the process exits. What changes is that it no longer blocks durable execution terminal, no longer leaves an open tool call, can never write a late result, and is continuously counted in `RunningAbandonedTools()`.
- A straggler's already-executing external code may still cause side effects after `outcome_unknown` (and after a subsequent execution starts on the same session). This is inherent to uncooperative Go code and is exactly what `outcome_unknown` communicates to the model and user; built-in file tools' `PathLocks` continue to serialize actual file operations they perform.
- Latency impact is zero-additional-wait for tools that settle within grace (verified on cooperative, permission-wait, and shell-process cancellation benchmarks); only genuinely non-cooperative tools pay up to the configured 250ms grace once per attempt instead of hanging the session indefinitely.
