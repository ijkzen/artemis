# Conversation snapshot consistency, boundary-pushed reads, and per-step load deduplication

**Status:** accepted (2026-12-29, Phase 2 P1-1 implementation; scope user-confirmed: complete Phase 2 items sequentially with per-item commits on `main`). Builds on the Phase 1 observability and `BenchmarkRuntimeContextBuild` baseline in ADR-0030.

## Context

Before P1-1, `Runtime.loadConversation` issued six independent queries on the `s.Read` pool (`ListMessages` = messages + attachment queries, `ToolExchanges`, `LatestCompaction`, `MessageCreationSeqs`, `MessageNotices`) **without a surrounding read transaction**. Two costs followed:

1. **Torn cross-query cuts were possible**: external HTTP `AdmitPrompt`/`AdmitNote` and tool-side `LoadInstructions` append `message.created` concurrently while a turn executes. Because the six queries did not share a SQLite read mark, `messages` and `seqs`/`exchanges` could reflect different commit points.
2. **Compaction bounded tokens, not storage reads or decode**: `activeHistory` filtered by `seqs > boundary` only *after* `ListMessages` and `ToolExchanges` had read all rows and `ToolExchanges` had JSON-decoded every historical `tool.called`/`tool.success`/`tool.failed` payload. Even after a checkpoint compaction, each step scanned full pre-checkpoint history (Phase 1 formal baseline: `checkpoint=after` scanned `25,051` SQL rows per load at 10k pre-checkpoint history, vs `25,000` without a checkpoint — active context was bounded to ~20 tail messages while SQL rows were not).
3. **Duplicate loads per step**: pre-step `runStep` called `compactAndRebuild` (whose `runCompaction` called `loadConversation` once) and then called `providerRequest` (a second `loadConversation`) even when auto-compaction skipped. When compaction succeeded, `compactAndRebuild` rebuilt the request via `providerRequest` (load #2) and `runStep` discarded the returned messages and called `providerRequest` again (load #3). Phase 1 baseline: `context_loads` = 2 on `auto` skip, 3 on compacting step (1 only when `auto` was disabled).

## Reference grounding

- **OpenCode V2** (`/Users/ijkzen/Projects/FRONT-Project/opencode`, commit `b020f10`): `packages/core/src/session/history.ts:78-108` bounds the main message SQL read at the latest completed compaction's seq (`gte(SessionMessageTable.seq, compaction.seq)`), and `entriesForRunner` runs inside one `db.transaction()` (`history.ts:118-135`). Its runner reloads history per step from that boundary (`session/runner/llm.ts:162-182`), not from an authoritative in-memory cache.
- **Codex** (`/Users/ijkzen/Projects/RUST-Project/codex`): keeps an in-memory `ContextManager` and replaces it in place after compaction (`session/compact.rs:384` → `replace_compacted_history` → `state/session.rs:180-205`).
- **ZCode** (`/Users/ijkzen/Projects/FRONT-Project/ZCode`): hydrates disk history bounded to the last active compaction boundary on resume/rewind only (`apps/zcode-cli/packages/core/src/agent/session-history-hydrator.ts:511-565`) and uses in-memory `messageHistory` per step (`runtime/methods/turn-loop.ts:205-225`).

Artemis follows OpenCode's bounded-transactional-projection model rather than adopting Codex/ZCode's in-memory authoritative history cache: in Artemis, messages can be appended concurrently to SQLite by external `AdmitPrompt`/`AdmitNote` and by tool goroutines via `LoadInstructions`, so a memory-only cache would require a cross-writer invalidation bus or change steering visibility semantics. Deduplicating to **one consistent snapshot per step** and bounding **SQL reads to the active checkpoint boundary** delivers the storage win without changing external writer semantics.

## Decision

### 1. `state.Store.ReadConversation` — single read-only transaction

`internal/state/conversation_snapshot.go` adds `Store.ReadConversation(ctx, sessionID) (*ConversationSnapshot, error)`. It opens one `s.Read.BeginTx(ctx, nil)` on the reader pool (DSN includes `query_only(1)`), `defer` rolls it back on return to release the WAL read mark, and reads `LatestCompaction` and every other row **through `tx`**. Private `q queryRower`/`queryContexter` helpers (`latestCompaction`, `toolExchanges`, `messageCreationSeqs`, `messageNotices`) back both the public single-query methods (signatures unchanged, delegating with `afterSeq = 0` / `s.Read`) and the transactional `ReadConversation` path. Existing public storage callers and tests are untouched.

### 2. Checkpoint boundary push-down with an explicit legacy full branch

Inside the transaction, `boundarySeq` uses the exact formula of `agent.activeHistoryAfter`: `latest.ThroughSeq` when `latest.Mode == CompactionModeCheckpoint && latest.ThroughSeq > 0`, else `latest.StartSeq`.

When `latest != nil && latest.Mode == CompactionModeCheckpoint && boundarySeq > 0` (bounded branch), SQL restricts results to creation seq `> boundarySeq`:

- **Messages**: `messageSelect ... WHERE session_id = ? AND id IN (SELECT json_extract(events.data_json, '$.messageID') FROM events WHERE events.session_id = ? AND events.type IN (?, ?) AND events.seq > ?)` with fully qualified inner `events.` columns so nothing correlates to the outer table. Attachment refs use the existing `queryMessageAttachments` `extra` predicate with the same `events.seq > ?` subquery.
- **Tool exchanges**: `toolExchanges` scans `events` with `seq > boundarySeq` (and `ORDER BY seq`), then filters the decoded exchanges to `MessageID` present in the returned message set. Completeness argument: `activeHistoryAfter` only retains tail messages whose opening event seq is `> boundarySeq`. For a tail assistant message, `message.started` commits before `tool.called` in `runStep`, and `tool.success`/`tool.failed` commit after `tool.called`; hence all three event types of every tail exchange have `seq > boundarySeq`. Pre-boundary exchanges were never looked up (`byMessage[item.message.ID]` only reads tail IDs).
- **Creation seqs**: `seq > boundarySeq` in `WHERE` before `GROUP BY messageID` — every returned message's opening event is already `> boundarySeq`, so `MIN(seq)` over rows `> boundarySeq` equals the true creation seq; and `activeHistoryAfter` still applies its original Go `seq > boundarySeq` predicate on top (defense in depth).
- **Notices**: `message.created` `seq > boundarySeq` covers every tail user message's notice (`splitConversation` only reads `notices` for items, and short-circuits on `Role == user`); checkpoint `effectiveRecent` returns `compaction.Recent` and never reads historical notices.

`activeHistoryAfter`, `requestForSnapshot`, `historyProviderMessages`, `splitConversation`, and `estimatePrompt` keep their original code and predicates. On the legacy full branch (`latest == nil`, `Mode != checkpoint`, or `boundarySeq <= 0`), `ReadConversation` runs the historical full queries inside the same transaction — preserving `FirstKeptMessageID` index fallback and legacy `effectiveRecent` serialization of `[FirstKeptMessageID..StartSeq]` messages.

### 3. Per-step snapshot and request reuse (Step 1)

`runCompaction` delegates to `runCompactionWithSnapshot(..., snapshotOut **conversationSnapshot)`, which stores the `snapshot` loaded **inside the per-session `compactionMutex` lock** right after `loadConversation`. `runCompaction` never mutates `snapshot` itself (pending-suffix trimming slices a local `items` header; `splitConversation` builds new maps/slices).

`compactAndRebuild` now returns `(request []provider.Message, compacted bool, err error)` with the contract that `request` is non-nil on `err == nil`, on routine `errCompactionSkipped`, and on `ErrNothingToCompact` (when a pre-fail snapshot was loaded):

- **Routine skip with snapshot** (`preSnapshot != nil`): builds `requestForSnapshot(ctx, preSnapshot)` directly — zero extra `loadConversation` (auto-skip **2 → 1** loads). Because `preSnapshot` was loaded under the compaction lock, `snapshot.latest` is the latest completed compaction at evaluation time; manual compaction cannot interleave a newer checkpoint between lock release and request build *and* leave a stale boundary in `requestForSnapshot` because `requestForSnapshot` uses `preSnapshot.latest` consistently.
- **Skip before snapshot load** (`auto` disabled, or coalesced manual control): runs one `providerRequest` inside `compactAndRebuildInner` (1 load total, unchanged for `auto` off).
- **Actual compaction success** (`compacted=true, err=nil`): `compactAndRebuildInner` performs its single post-`CompleteCompaction` `providerRequest` rebuild and returns it; `runStep` reuses `request` after its unchanged `resolveTurnContext`/`pinTurnContext` block instead of discarding and reloading (full compacting step **3 → 2** loads: 1 pre-check snapshot + 1 post-compaction rebuild). `errConversationRebuild` wrapping on rebuild failure is preserved.
- **`ErrNothingToCompact`**: reuses `preSnapshot` request (the `status='failed'` row written by `FailCompaction` never becomes `LatestCompaction`, which filters `status='completed'`).
- **Fallback**: `runStep` retains a defensive `providerRequest` call only when `request == nil`. Overflow pre-step reuse (`request = rebuilt` at overflow recovery) is unchanged.

### 4. Consistency semantics and observability

A step's request is now bound to **one consistent snapshot cut** (the snapshot `runCompaction` examined on skip, or the post-compaction rebuild cut on compaction). A message appended by an external writer *between* snapshot cut and the provider HTTP call appears in the **next** step's request rather than tearing the current request's messages/exchanges/seqs tables — the same boundary that previously applied to appends arriving after `providerRequest` completed. Telemetry `artemis.agent.context_load.duration` and root `artemis.context_loads` still count real `loadConversation` calls, so the reduction is directly visible in metrics and spans: `auto` off = 1, `auto` skip = 1, compacting step = 2 `context_load` calls per step. Span tree change: on `auto` skip the request build now happens inside `compactAndRebuild`'s single outer `context.build` span rather than a second `context.build` span from `providerRequest` (which is avoided on skip), so a minimal auto-skip turn emits **14** spans instead of 15 (one fewer `context.build` span); `overheadExpectedSpansPerTurn` is updated to 14 and ADR-0030 carries an amendment pointer while keeping Phase 1 historical numbers intact.

## Consequences and non-goals

- Compacting a step still costs **2** full loads, not 1: Step 1 deliberately does not synthesize the post-compaction request from the old snapshot + new compaction record in memory (3→1 would require separate byte/hash proof against DB re-read after `CompleteCompaction` and any post-checkpoint message events). The post-compaction rebuild itself also benefits from checkpoint boundary SQL push-down, so its SQL row scan is bounded to the new tail.
- `ReadConversation` still issues 6 queries per load (`LatestCompaction` + messages + attachments + tool events + seqs + notices) — SQL query *count* per load is unchanged; result-set rows returned, JSON payload bytes decoded for tool exchanges/messages, and allocation bytes drop to tail size on checkpoint boundaries. For a step that skipped compaction, total SQL queries across the step drop because one whole `loadConversation` call is eliminated.
- No wire/OpenAPI/SDK change, no schema migration, no persistent cache or idle-session memory map introduced (ADR-0020). Legacy pre-checkpoint rows and `state` single-query public APIs are untouched.
- Verification gates: parity tests comparing bounded/legacy `loadConversation` + `requestForSnapshot` against a full-load reference built from public store getters (JSON byte equality + `activeHistory` item sequence equality), scaling test asserting SQL result rows and query count stay flat when pre-checkpoint history grows 200 → 4,000 while active tail is fixed, live turn trace assertions pinning `context_loads` 1 (skip) and 2 (compact), and `BenchmarkRuntimeContextBuild` before/after runs recorded in `docs/research/agent-runtime-review.md`.
