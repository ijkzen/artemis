# Core tool semantics

Status: locked 2026-12-04 as the resolution of [#24](https://github.com/ijkzen/artemis/issues/24);
extended 2026-12-25 with local search (`glob`, `grep`), `patch`, and MCP resource discovery.
This document is the model-facing contract for the five core tools — `read`, `write`, `edit`,
`shell`, and `question` — the local search/patch tools, MCP resource discovery/read, and the
file-mutation, job, and question flows behind them.

It refines, and does not reopen, [#9](https://github.com/ijkzen/artemis/issues/9) (loop,
streaming, result caps), [#10](https://github.com/ijkzen/artemis/issues/10) (permissions and
shell scanner), [#8](https://github.com/ijkzen/artemis/issues/8) (job supervision), [#22](https://github.com/ijkzen/artemis/issues/22)
(attachments, `rg`) and [#21](https://github.com/ijkzen/artemis/issues/21) (path jail, TOCTOU,
child environment). Where this document and an earlier ticket differ, this document wins for
the five core tools and the earlier ticket is amended in §9.

Tool invocation is **direct tool calling** only: every available tool is advertised and
invoked by name as a named function tool that Artemis executes locally (built-in or MCP).
Provider-hosted / provider-executed tools (such as hosted `web_search`) are not adopted
(OpenCode V2 alignment #22, §10), and OpenCode V2's Code Mode (an `execute` tool, Code
Mode catalog/namespace search, and calling tools from code inside a script) is not adopted
— there is no `execute` tool, JS engine, or Code Mode namespace layer (§1.1, §10).

Related: [Memory (always-on persistent memory)](memory.md) (memory-directory gates for `write`/`edit`/`patch`/`bash` and background extraction), [ADR-0006 read-before-write (superseded)](../adr/0006-read-before-write.md),
[threat model §4.1–4.2](../security/threat-model.md), [GLOSSARY](../../GLOSSARY.md).

## 1. Common contract

### 1.1 Definitions

- **Tool definition**: `{name, description, inputSchema}`. Definitions are static per server
  version except for dynamic (MCP) tool sets and the `subagent` description's available-profile
  suffix (§1.6), sorted by name, and only advertised when the step's resolved agent profile and
  effective permissions allow the tool; a wholly denied tool is omitted (#9 §2). The
  scheduled-task tools add one automation-run boundary on top of effective permissions:
  `CronCreate`, `CronUpdate`, and `CronDelete` are omitted during a scheduled automation run
  (including child sessions spawned from it), while `CronPauseSelf` is omitted outside that
  run. The tool runtime still rejects direct calls to a tool omitted for the step.
  Definitions are exposed for direct tool calling only; an `execute` Code Mode wrapper is
  never registered or advertised.
- **Tool call**: one model-emitted invocation, identified by a server-assigned `call_` UUIDv7.
  The provider's own call ID is stored as `providerCallID` for replay but is never the public ID.
- **Tool result**: the bounded content array and metadata returned to the model. Oversized text
  becomes a truncation marker plus a **tool-output file**.
- **Blind write**: `write` may overwrite an existing file and `edit` may change it without a prior
  `read` in the session; neither emits `read_before_write` or `file_changed` (OpenCode V2 parity;
  ADR-0006 superseded by #15). See §7.
- **Question request**: a pending model-to-user question with one or more prompts, answered once,
  never persisted.

### 1.2 Schema and input validation

- Inputs are JSON Schema objects with `additionalProperties: false`; every field is described in
  the schema. Unknown fields, wrong types, and out-of-range values fail the call with
  `invalid_tool_input` before any side effect (#9 §4).
- The model-facing input is stored durably in `session.tool.called`; the event `data_json` stays
  under [#11](https://github.com/ijkzen/artemis/issues/11)'s 2 MiB cap because §1.5 bounds each
  input.
- Tool names are lowercase ASCII: `read`, `write`, `edit`, `glob`, `grep`, `patch`, `shell`,
  `question` (plus `todo`, `skill`, `subagent`, `mcp_list_resources`, `mcp_read_resource`, and
  `<server>_<tool>` MCP tool names). The scheduled-task tools are the one
  documented exception: they keep ZCode's CamelCase names `CronCreate`, `CronUpdate`, `CronList`,
  `CronDelete`, and `CronPauseSelf` so reference-trained models call the same names.

### 1.2A Output schema and structured results

- `Tool` stays unchanged for existing tools. A tool opts into a structured output contract
  by implementing the optional `OutputSchemaProvider` interface (`OutputSchema() json.RawMessage`,
  returning a non-empty JSON Schema). `Result.Output` (`json.RawMessage`) carries the structured
  JSON value; empty `Output` means the result has no structured output. Both static and
  workspace-dynamic (MCP) tools advertise `provider.ToolDefinition.OutputSchema` through
  `definitionsOf` only when they declare a non-empty schema.
- Built-in `subagent` declares V2's output shape `{sessionID, status: "completed"|"running",
  output}` and populates `Result.Output` while keeping its existing model-facing text `Content`
  and metadata unchanged. An MCP server that advertises `outputSchema` has it encoded (bounded by
  `MaxSchemaBytes`) on `mcp.Tool.OutputSchema`, and `CallToolResult.structuredContent` is carried
  as `mcp.ToolResult.StructuredContent` into `Result.Output` by `ToolAdapter` (which also reports
  a `status: "running"` progress update before `CallTool`).
- Runtime validation uses `github.com/google/jsonschema-go/jsonschema` (already linked via the
  MCP Go SDK and listed in `scripts/license-allowlist.txt` as MIT, promoted from indirect to
  direct in `go.mod`). It supports draft 2020-12 (also when `$schema` is omitted) and draft-07;
  unresolvable remote `$ref`s, malformed schemas, and unsupported `$schema` drafts fail closed.
  On a successful `plan.Run`, validation enforces all three fail-closed rules as model-facing
  `tool_error` failures: declared schema with missing `Output` (`Tool did not return its declared
  output.`), undeclared schema with present `Output` (`Tool result declared output without an
  output schema.`), and `Output` that fails the schema. Validation runs once after `plan.Run`
  before `tool.execute.after` (so the after hook observes a schema failure as `status: "error"`,
  and a tool-name rewrite by `tool.execute.before` resolves the rewritten tool's schema) and
  again after `tool.execute.after` so hook replacements, in-place map edits, cleared `Output`,
  or non-JSON `Output` are likewise validated. On failure the model receives the error text in
  `Failure.Content`.
- `normalizeContent` matches V2: non-empty `Content` is preserved verbatim; when `Content` is
  empty and `Output` is present, `Content` becomes one `text` part holding the string itself
  (for JSON strings) or compact JSON text (for other JSON values). When neither `Content` nor
  `Output` is present, `Content` stays empty as before. Durable `session.tool.success` continues
  to carry bounded `Content` and `Metadata`; `Result.Output` itself is not added to the log.
- `OutputSchema` on `provider.ToolDefinition` is an internal contract. Provider wire adapters
  emit it on the wire only if the provider's tool protocol supports it; the current Anthropic
  Messages, OpenAI Chat, and OpenAI Responses adapters do not support it and never emit it or
  fold it into `input_schema`/`parameters`. Output Schema and Progress support do not introduce
  Code Mode or any Code Mode `toolCalls` progress.

### 1.3 Lifecycle events

```
session.tool.input.started (transient) → input.delta* (transient) → input.ended (transient)
  → tool.called      (durable, final parsed input)
  → permission.asked | question.asked (transient, if needed)
  → tool.progress*   (transient, live status/output progress)
  → tool.success | tool.failed (durable, exactly one)
```

The lifecycle above is one call's view. Across one model response, `tool.called` and local
execution overlap the provider stream rather than waiting for it to finish.

- One terminal event per call. A user denial, a policy denial, an interrupt, a validation error,
  or a crash all produce a terminal `tool.failed`; no call is left open (#9 §15, #11 §5).
- Streaming start and order: each call (including calls grouped in one `ToolCalls` event) has its
  `tool.called` persisted in provider arrival order and then starts executing immediately, before
  the provider stream emits `Finish` or ends. A call's execution and its terminal fact always come
  after its own `tool.called`.
- Local concurrency: local calls in the same response may run concurrently regardless of tool name,
  with `Prepare`, permission-gate authorization, execution, and the single terminal fact happening
  once per call. Per-source event order is deterministic; cross-source completion order need not
  match call order. Durable conversation and next-request tool calls and results follow
  `tool.called` (`seq`) order via `ToolExchanges`, not terminal completion order.
- Per-path serialization still applies under concurrency: `write` and `edit` serialize on the
  canonical path through `PathLocks` across the read/check/write transaction (§7.3), `read` holds
  the shared read lock (`PathLocks.RLock`) across its open/stat/page-read transaction so a
  concurrent mutation cannot tear a page, and `patch`
  locks all its target paths in sorted canonical order via `PathLocks.LockAll` (§6A.4), never during
  permission asks. `shell`, `question`, `glob`, and `grep` are not global serial barriers.
- Step boundary: the next Step starts only after the provider stream has finished and every started
  tool has reached a terminal state with its terminal fact durable. `step.started` and `step.ended`
  (with its end snapshot) wrap the whole step, including all tool side effects and terminal facts.
- Step context resolution: before each new Step's `step.started`, the runtime re-resolves the
  workspace context snapshot (system prefix/instructions, agent profile `AgentID`, model/variant,
  context/output limits, thought level, skills, tool allow/deny filter and `AgentRules`, dynamic MCP
  tools, `Available subagents:` suffix, and automation source markers) using the turn's
  `TurnRequest`, so a command's agent/model override applies to every Step of its own turn only.
  Config edits, session agent/model changes, instruction/skill edits, and permission changes take
  effect at the next Step. All retry attempts of one Step (and its compaction summary requests)
  reuse that Step's resolved selection and never re-deliver the inbox item. `inbox.delivered`
  records the first Step's model and the delivery-time config revision once per turn. If Step
  resolution fails, the failure closes before `step.started` and before a snapshot is taken through
  the existing turn failure (`inbox.consumed` once + `execution.failed`) or interrupt
  (`inbox.consumed` + `execution.interrupted` for user reason, `inbox.reset` + `execution.interrupted`
  for non-user reasons such as inactivity) rules. Reasoning/provider metadata replay stays gated
  on exact provider/model match, so a Step-level model switch never replays foreign metadata.
- An ordinary failed tool call does not fail its siblings or the turn; it is written as `tool.failed`
  and fed back to the model as that call's tool result in the next Step. This includes ordinary
  `Tool.Error` failures, rule denials (`permission_denied`, upstream `Permission.BlockedError`),
  policy denials (`policy_denied`), permission rejections **with** a message (`permission_rejected`,
  upstream `Permission.CorrectedError`), and question dismissals **with** a message
  (`question_dismissed`, upstream `ToolFailure`).
- User control declines follow OpenCode V2 and interrupt the Step instead of opening another model
  request: a permission-gate user reject **without** a message (upstream `Permission.DeclinedError`)
  or a question dismissal **without** a message (upstream `QuestionTool.CancelledError`). The
  declining call's terminal fact is `tool.failed` with type `aborted`; unfinished sibling tools and
  the provider stream reader are cancelled; already-completed calls keep their results. Each
  started `tool.called` has exactly one durable terminal fact before `step.ended`. The assistant
  message is flushed, the step ends with its end snapshot, and the execution takes the existing
  interrupt path (`execution.interrupted`, reason `user` unless an external shutdown/interrupt won):
  following ZCode (ADR-0045) the started inbox item is consumed (`inbox.consumed`, never re-run or
  re-queued), a hidden model-only interrupt marker message is persisted, remaining pending queue
  items are held (`inbox.paused` only when other `delivery=queue` pending items remain), and no
  automatic re-execution or next Step happens.
- Interrupt and failure cleanup: user cancel, shutdown, a control decline, or a provider stream
  failure (including inactivity) cancels unfinished local tools and joins all started ones. Each
  `tool.called` keeps exactly one terminal fact, written with a cancellation-detached context before
  `step.ended`.
  Once an attempt has started any tool call, that attempt never retries or compacts-and-retries the
  provider request, so already accepted calls never execute twice.
- The message projection stores the tool call as a content part:

```jsonc
{
  "type": "tool",
  "id": "call_…",
  "name": "read",
  "title": "src/main.go",                 // short display argument, optional
  "state": {
    "status": "completed",                // streaming | waiting | running | completed | error
    "input": { "path": "src/main.go" },
    "content": [{ "type": "text", "text": "Read file src/main.go, lines 1-40\n…" }],
    "metadata": { "path": "src/main.go", "lines": 40, "truncated": false }
  },
  "time": { "created": 1764800000000, "ran": 1764800000012, "completed": 1764800000040 }
}
```

`waiting` covers a pending permission or question; `error` is a `tool.failed`; `streaming` is
input accumulation.

### 1.4 Result content and status rules

- A **successful** call returns a content array: text parts, optionally followed by `file` parts
  that reference attachments (`{type: "file", attachmentID, mime, name}`; #22 §8).
- A **failed** call returns the model-facing error message as its content (text). The model reads
  it like any tool result; the failure type is in `error.type` for the UI and logs.
- Exit status is not tool status for `shell`: a command that ran and exited non-zero is a
  successful tool call with an exit-code notice. A timeout is also a successful tool call
  (with `timedOut: true` metadata and a retry hint; OpenCode V2 parity, alignment #18). A
  signal or a spawn failure is a tool failure.
- All tool output is untrusted content (#21 INJ-3). It is never promoted into the system prompt,
  never parsed as a rule, and never authorizes an action.

### 1.5 Shared limits

| Limit | Value |
|---|---|
| Text result per tool call | 2 000 lines and 50 KiB |
| Individual line in a text result | 2 000 characters, then `... (line truncated to 2000 chars)` |
| `read` page | 2 000 lines / 50 KiB (same limits) |
| `glob`/`grep` limit (default / max) | 100 / 2 000 (values above 2 000 are clamped); 30 s ripgrep timeout |
| `glob`/`grep` inline text / grep line | 50 KiB total (no tool-output spill); grep lines 2 000 runes |
| Tool input: `patch.patchText` | 1 MiB |
| Tool input: `write` content | 1 MiB |
| Tool input: `edit` `oldString` + `newString` | 1 MiB combined |
| Tool input: `shell.command` | 64 KiB |
| Tool input: path strings | 4 KiB |
| Tool input: question payload | 32 KiB total; 8 KiB per answer |
| Media read from disk | 20 MiB |
| Diff metadata (`files[].patch`) | 100 KiB per call |

Truncation: when the text exceeds `toolOutput.maxLines` / `toolOutput.maxBytes` (defaults
2 000 lines / 50 KiB), the full text is written to
`<state-dir>/tool-output/<callID>` (0600, 7-day retention). **Shell** results keep **both head and
tail** inline within budget (pinned status line 1 stays outside the window) with a middle marker
`[... N lines omitted (showing head and tail); full output saved to <path>. Read or grep that file for omitted lines.]`;
other prefix-truncated tools (`subagent`) keep the head plus `[showing lines 1-N of M; full output saved to <path>]`.
The path is readable through `read`
because the tool-output root is a trusted read-only root (#10 §3). A result that already fits is
never written to disk. `glob`, `grep`, and `mcp_list_resources` instead cap inline output at 50 KiB
with an inline truncation marker plus `Metadata.truncated` and narrow-by-pattern/path guidance.

`read` pages and the shared cap are the same numbers, so a normal read never truncates; the cap
still protects against pathological single-line content.

### 1.6 `subagent` delegation

The `subagent` tool follows OpenCode V2's `tool/plugin/subagent.ts` selection and continuation
contract, keeping Artemis's `<subagent>` result envelope and #2/#3 event ordering:

- **Input** (`additionalProperties: false`): required `agent` (profile ID), `description`
  (1–120 runes), and `prompt` (non-blank, at most 64 KiB); optional `sessionID`, `background`
  (default `false`), and `model` (`provider/model` or `provider/model#variant`, at most 512
  bytes). Unknown fields fail with `invalid_tool_input` before any side effect. The schema is
  the tool's embedded JSON Schema, not an HTTP schema in `api/openapi.yaml`.
- **Profile selection**: `agent` must resolve to a loaded, enabled workspace profile whose mode
  is `subagent` or `all` and whose `hidden` flag is false. Missing profiles fail with
  `unknown_agent`; primary (`build`, or custom primary) and hidden profiles fail with
  `invalid_agent` (`Agent <id> cannot run as a subagent`) before the permission gate. Profiles
  removed by `disabled` do not load and are unknown.
- **Permission**: `Subagent.PrepareContext` validates the profile before the gate and emits
  one check `action="subagent"`, `resource=<selected agent ID>` — never the parent's agent ID.
  Gate `AgentRules` are the calling profile's rules. Rule denial fails with `permission_denied`,
  policy denial with `policy_denied`, and no child session is created before authorization.
- **Child profile and context**: `CreateChildSession(parent, description, selectedAgentID)`
  records the selected agent on the child. Its turns resolve that profile through the normal
  workspace context snapshot: the selected profile's prompt, tool allow/deny rules, agent-layer
  permission rules, and the coupled model+thought-level pair (as one
  `provider/model[#variant]` reference). The parent's transcript is never copied. Automation
  turns pass `AutomationTurn` to the child as the existing automation-source prompt marker, so
  scheduled-run mutation-tool restrictions and `CronPauseSelf` visibility rules still apply.
- **Continuation (`sessionID`)**: without `sessionID` a new direct child session is created with
  title `description`. With `sessionID`, the target must exist (`subagent_not_found` otherwise)
  and its `parentID` must equal the calling session's ID (`invalid_child_session` otherwise — a
  sibling, grandchild, unrelated root, or descendant is refused). Continuation retains the
  child's messages and history, keeps its existing title, and may switch `AgentID` via
  `session.agent.changed`. It clears a prior `inbox.paused` queue hold via `ResumeInbox` before
  admitting the new prompt. The new prompt is admitted with `steer` delivery so a running child
  picks it up at a turn boundary (or starts normally when idle); a fresh child uses `queue`.
- **Model precedence and validation**:
  - Model and thought level travel as **one pair** inside a single
    `provider/model[#variant]` reference. The child turn applies that variant's
    own catalog settings; profile `thoughtLevel` is never layered on afterward
    as an independent `ReasoningEffort` override.
  - Explicit `model` is validated first and always wins when present (it also
    overrides the profile's `thoughtLevel` as one pair).
  - New child without explicit `model`: selected profile's pair
    (`profile.model` with `#profile.thoughtLevel` when `thoughtLevel` is
    non-empty) when `profile.model` is non-empty; otherwise the profile is
    inheriting and uses the parent session's pair (`parent.session.model`, else
    the variant-qualified pair from `ModelForSession`).
  - Continuation with a different `agent` and no explicit `model`: the new profile's
    pair is pinned when the new profile has `model` set; when the new profile has
    no `model`, the child's stored model is left unchanged. Continuation with
    the same `agent` and no explicit `model` also leaves the child's stored model
    unchanged.
  - Child model pins write `SetSessionOverrideModel` (`model_override = true`) with the
    normalized `provider/model[#variant]` reference. Because a non-empty
    `session.model` is the session's own pair in the turn resolver, that pin is
    what every child turn resolves (profile `thoughtLevel` no longer overrides
    it independently). Subagent pins never update the project's
    `Workspace.model` last-manual record.
  - When the model catalog is active (configured provider sources exist), provider/model
    availability and variant validity are checked **before** any session creation, agent/model
    switch, or prompt admission. Bad syntax fails with `model_reference_invalid`, unavailable
    model/provider with `model_unavailable`, and an unknown or invalid variant with
    `model_variant_unavailable`. With no provider sources configured (embedded/test fake
    providers), reference syntax is still checked and the reference is pinned as written, as for
    ordinary turn resolution. Any later admission/marker failure on a freshly created child
    deletes that child, so failed spawns never leave an orphan session row.
- **Depth, fan-out, and limits**: child depth (`parent.depth + 1`) must not exceed
  `MaxSubagentDepth` (default 1) for both new spawns and continuations; new children also check
  `ActiveChildCount` against `MaxSubagentFanOut` (default 4) atomically under the spawn lock.
  These limits remain under OpenCode V2 scheduler semantics: global and per-workspace execution
  quotas (formerly 8 and 2) and cross-workspace round-robin were an Artemis local extension and are
  removed, so every idle session with runnable work starts immediately and only same-session
  executions serialize. Legacy `limits.executionsGlobal` and `limits.executionsWorkspace` keys are
  `subagentDepth` (default 1) and `subagentFanOut` (default 4) are the **only** active
  `limits` configuration keys (ADR-0040). Legacy `limits.executionsGlobal` and
  `limits.executionsWorkspace` plus removed `limits.executionsProvider`,
  `limits.jobsSession`, `limits.jobsGlobal`, `limits.ptysWorkspace`,
  `limits.ptysGlobal`, and `limits.inbox` keys are dropped with a `config_unknown_key`
  **warning** (never a load failure, never a scope violation, never present in
  `Settings.Limits` or `GET /config` `values.limits`).
  Project-sourced `subagentDepth`/`subagentFanOut` values must be integers **`>= 1`**
  (project `< 1` → `config_project_scope_violation`, non-integer → `config_invalid_type`),
  because `0` resets to the built-in default downstream rather than tightening; global
  user configuration is **not** subject to that `< 1` rejection rule (ADR-0002 amendment,
  ADR-0040). There is **no per-provider model request concurrency cap** and **no default
  automation/headless token/cost/wall-clock budget** (`harness.maxSteps` remains optional,
  `0` = unlimited). PTY limits remain fixed built-in defaults `8`/workspace and `16`/global
  (`pty.ErrLimit` / `429 pty_limit`); inbox pending-item limit remains fixed
  `DefaultInboxLimit = 100` (neither is configurable via `limits`).
- **Foreground, background, and Job join**:
  - Foreground creates or joins the child's execution and blocks the tool call until the admitted
    inbox item reaches a consumed terminal boundary and the child actor has flushed its terminal
    execution facts, then returns `SubagentResultText` (`state="completed"`, `failed`, or
    `interrupted`, bounded by the shared 2 000-line / 50 KiB cap and spilled to the tool-output
    file when truncated). Foreground actors start directly from the parent's blocking call outside
    the scheduler wake queue, so a waiting parent never needs a scheduler slot to run its child. A caller-context interrupt cascades `Interrupt` to
    the child and fails the tool call as `aborted`; an already-existing child session is never
    deleted by a continuation interrupt. Joining a child that already owns a running background
    marker returns the running (`started`) result rather than starting a second actor or racing
    a second completion report. A foreground call registers in the parent's in-process
    foreground-blocker set; `POST /api/v1/sessions/{id}/background` (§5.5) can hand it off while
    it is still blocking: the handoff persists (or reuses) the running child marker and the
    single live watcher before closing the handoff signal, the tool call returns the `started`
    result with metadata `background: true`, and the child keeps running without interruption.
    Handoff vs. completion is serialized under the registry lock: once handed off, only the
    background watcher reports the outcome; once finished and unregistered, it can no longer be
    handed off. A caller-context interrupt after handoff does not kill the child from the tool
    path (a user session `Interrupt` still cascades by session tree as usual).
  - Background persists the recoverable `kind="subagent"` marker before waking the child and
    returns immediately with `<subagent id="…" state="started" description="…">` and metadata
    `{"sessionID","state":"started","background":true,"description"}` (`job_id` = child ID).
    The marker stores the **selected agent ID** in `agent` and the call's `description` in
    `description`. Repeating or continuing a background call on a child that already has a
    running marker reuses that marker's `notification_id` and updates `agent`, `description`, and
    `status=running`; at most one live completion watcher runs per child, and it delivers once
    only after the child has no open inbox work (or a paused queue) and no active actor. A
    user-stopped child or suspended recovery parent is admitted without waking the parent, as
    specified in §5.5. Background notifications keep the §5.5
    `<subagent id="…" state="completed|error|cancelled" description="…">` format and bounded
    outcome persistence, and restart recovery resumes/records using the persisted marker.
- **Dynamic tool description**: when `subagent` itself is allowed by the calling profile's tool
  filter, every advertised `subagent` definition (primary model steps and the `session.context`
  hook's tool map) appends, if non-empty, a sorted list of callable subagent profiles:

  ```text
  Available subagents:
  - <agent ID>: <description>
  ```

  Profiles with `mode="primary"`, `hidden=true`, or a `subagent` rule/policy effect of `deny` for
  `<agent ID>` under the calling profile's `AgentRules` are omitted (`ask` remains listed, as in
  V2). Fallback description when a profile description is blank is `This subagent should only be
  called when explicitly requested.` When no callable profile remains, the base description is
  unchanged. Artemis compaction summary requests remain no-tool (no `subagent` definition is
  added to them). The suffix is recomputed when each Step's context is resolved, so profile or
  rule edits between Steps change the next Step's advertised list.

## 2. `read`

### 2.1 Input

```jsonc
{
  "path":   "string",              // required: file or directory
  "offset": "integer, min 1",      // optional: 1-based line or directory entry
  "limit":  "integer, min 1"       // optional: max lines/entries, default and cap 2000
}
```

- `path` is resolved against the session directory. An absolute path is accepted. A leading `~/`
  or `~` is expanded. The result is canonicalized and jailed (§7).
- A path inside a trusted root needs the `read` permission; a path outside needs
  `external_directory` then `read` (#10 §4). Sensitive files (`.env`, keys) hit the built-in asks.
  Session trusted roots (`pathjail.Options`) comprise the session `directory`, the workspace
  `root` (unless excluded for worktree sessions), `AdditionalRoots` derived from the project's
  current roots minus session cwd (worktree-mapped additional roots for worktree sessions),
  read-only Artemis roots, and writable memory roots (ADR-0043). Additional roots are trusted
  writable roots (`RootAdditional`): read/write/edit/patch/glob/grep and shell workdir/`cd`
  checks treat them as internal for `external_directory` purposes, while `read`/`edit`/`shell`
  rules, sensitive-file rules, hard-deny policy, and `PathLocks` still apply.
- Additional roots never contribute `AGENTS.md`/`CLAUDE.md` instructions (preload or lazy discovery),
  `artemis.json` permissions/MCP/hooks, or project memory. They contribute only top-level skills,
  subagents, and commands namespaced `<basename>/<id>` plus, for root sessions only, an
  `Additional working directories:` path list inside `<env>` (re-resolved at each Step boundary;
  no separate environment-update event; ADR-0043). Roots edits apply on the next Step without
  moving `session.directory` or requiring an active-execution stop. `/sessions/{id}/move` still
  changes `session.directory` and re-derives additional directories against the new cwd.
- `offset` is 1-based. `limit` values above 2 000 are clamped to 2 000.
- Only regular files and directories are accepted. FIFOs, sockets, devices, and other special
  files fail with `not_a_regular_file` (#21 WS-5).

### 2.2 File kind detection

Detection is on bytes, not on the extension:

| Detected | Kind | Result |
|---|---|---|
| PNG, JPEG, GIF, WebP magic | image | Attachment, model sees a text notice plus the file part |
| `%PDF-` | pdf | Attachment, same shape |
| Valid UTF-8 (optional BOM), no NUL | text | Numbered text page |
| Non-UTF-8 bytes (Latin-1, invalid sequences, BOM-less UTF-16/32 without NUL), no NUL | text | Numbered text page; invalid sequences replaced with U+FFFD via WHATWG `TextDecoder` non-fatal replacement |
| NUL byte in head or any scanned line (including typical UTF-16/UTF-32 text) | binary | `binary_file` |
| Directory | listing | One entry per line |

A file whose magic looks like media but is larger than 20 MiB fails with `media_too_large`.
A UTF-8 BOM is stripped from text; the `write`/`edit`/`patch` paths preserve it (§4, §3).
The UTF-16/UTF-32 BOM special case and `unsupported_encoding` error were removed (alignment
#16, 2026-12-25): text is **lossily decoded**, never transcoded. UTF-16/UTF-32 text is not
converted from UTF-16/32 to UTF-8; files containing NUL bytes (as ASCII-bearing UTF-16/32
typically do) fail as `binary_file`. Decoding matches JavaScript `new TextDecoder().decode`
(maximal ill-formed subsequence → one U+FFFD, e.g. `E9 82` before a newline → one U+FFFD,
surrogate bytes `ED A0 80` → three U+FFFD), not Go's one-byte-per-error `utf8.DecodeRune` loop.

### 2.3 Text format

```
Read file src/main.go, lines 1-120
1: package main
2:
3: func main() {
...
120: }
[Output truncated. Continue reading with offset: 121]
```

- The header reports the requested path and the 1-based inclusive range actually returned.
- Each line is prefixed with `<line>: `; the prefix is for reference and is not file content.
  The description tells the model never to include the prefix in `oldString`/`newString`.
- Lines are returned without their terminating newline and without a trailing `\r` (CRLF files
  read as `\n`). An empty file is `Read file <path>, 0 lines`.
- A line longer than 2 000 characters (counted after lossy decoding, so each U+FFFD counts as
  one character) is clamped with the marker above; a later `edit` must not
  use a clamped line as `oldString` (the tool cannot detect this; the description warns).
  Scanning a multi-megabyte invalid line checks NUL over the whole line while capturing only
  the first 2 001 decoded runes (≤ 8 004 bytes), so memory stays bounded and U+FFFD is never
  split mid-rune.
- The page stops at 2 000 lines, 50 KiB, or EOF, whichever comes first. The trailing marker
  carries the next 1-based offset when more content remains.
- `offset` past EOF fails with `Offset N is out of range for this file (M lines)`, except
  `offset: 1` on an empty file, which returns `0 lines`.
- A missing path fails with `File not found: <path>` plus up to three suggestions whose names
  contain, or are contained by, the requested basename (case-insensitive).
  On macOS, an exact name mismatch caused by NFC/NFD normalization or a unique
  case-insensitive/canonical-equivalent sibling is retried once against that sibling; the result
  reports the actual name. The permission check uses the resolved target.

### 2.4 Media

- The file is stored as an `att_` attachment (content-addressed, #22 §8) referenced by the tool
  call, and the model receives:

```
Image read successfully: assets/logo.png
PDF read successfully: docs/spec.pdf
```

followed by a `file` content part `{attachmentID, mime, name}`. Request-time lowering and image
normalization are #22's (2 000 px / 5 MiB base64; Chat protocols get a PDF placeholder).
- The result metadata carries `attachmentID`, `mime`, `size`, and `sha256`.

### 2.5 Directory format

```
Read directory src, entries 1-12
cmd/
internal/
README.md
.env
link@
```

- Directories sort before files; each group sorts by name; a directory ends with `/` and a
  symlink with `@`.
- Entries are not followed: a symlinked directory is listed as a link, not expanded (#21 WS-9).
- `.` and `..` are never listed. Hidden entries are listed.
- Pagination uses the same `offset`/`limit` semantics over the sorted entry list; the trailing
  marker points at the next entry index. 2 000 entries per page.

### 2.6 Result metadata and side effects

```jsonc
{
  "path": "src/main.go", "kind": "text", "offset": 1, "lines": 120,
  "bytes": 3120, "truncated": true, "nextOffset": 121
}
```

For media: `{path, kind, mime, size, sha256, attachmentID}`. For a directory: `{path, kind:
"directory", offset, entries, truncated, nextOffset?}`.

A `read` records no prerequisite state for later mutations (§7.2). It does trigger **lazy
`AGENTS.md` instruction discovery** after a successful read (alignment #17, 2026-12-25; §10):

- **Baseline vs. lazy**: initial instructions (`instruction.Build`, re-resolved at each Step
  boundary) preload global instructions plus the workspace root's instruction file and, when
  nested inside the workspace root, the Session directory's instruction file (`AGENTS.md`
  preferred over `CLAUDE.md` at each root; a Session outside the workspace root, such as a
  worktree, preloads only its own Session directory). Intermediate directories between the
  workspace root and Session root are **not** preloaded. Lazy discovery considers only
  `AGENTS.md` (not `CLAUDE.md`).
- **Walk bounds**: for a file read the walk starts at the canonical file's parent directory;
  for a directory listing it starts at the directory itself (so the directory's own
  `AGENTS.md` is included). It walks upward through directories strictly below the current
  Session root (`session.Directory`), collecting regular `AGENTS.md` files nearest-first and
  **stopping before the Session root** (root `AGENTS.md` is already in the baseline and is
  never injected lazily). Paths outside the Session root and external targets (`External`,
  gated by `external_directory`) are skipped, so an external or workspace-sibling read never
  scans above or outside the Session boundary. Discovery runs only after the read itself
  produces a successful result (before the tool result is recorded): `file_not_found`, `binary_file`,
  `offset_out_of_range`, non-regular refusals,
  permission/policy refusals, and media failures inject nothing. Discovery and loader errors
  are swallowed and never fail an otherwise successful read.
- **Safety and budgets**: candidate files are read through `pathjail.Document` (`os.Root`) with
  `permission.SensitivePath` checks on both the lexical and symlink-resolved canonical path, so
  an `AGENTS.md` symlink pointing at `.env`/keys is refused. Each file is capped at 8 KiB at a
  line boundary and wrapped as untrusted data in a random-nonce `<untrusted-…>` delimiter
  (INJ-1). Lazy loading never modifies permission rules or project configuration, so
  project tighten-only posture (ADR-0002) is unchanged.
- **Durable message, no inbox or wake**: all newly injected readable files of one `load` call
  become one durable `message.created` event with `role: "user"`, `notice: "synthetic"`,
  `source` omitted, `description: "Loaded <p1>, <p2>"` (paths relative to the workspace root,
  or the absolute path when outside it so there are no `..` chains), `text` containing one
  `Instructions from: <absolute path>\n<body>` block per file joined by `\n\n`, and
  `metadata: {"instruction": {"paths": ["<canonical absolute file path>", ...]}}`.
  `Description` and `Metadata` on `MessageCreatedData` are additive optional fields of
  `protocol/event.go` (`EventVersion1` unchanged); legacy payloads decode with zero values,
  plain prompts omit both, and OpenAPI is unaffected because event `data` is open. The append
  writes no `inbox.enqueued`, never calls `Wake`, and opens no execution. It is durable before
  the `read` tool call returns its result, so once the current Step's tools terminate, the next
  Provider request rebuilt from `ListMessages` includes it at the conversation tail.
- **Discovery / dedup state machine**: per `Runtime` and per `sessionID`, an in-memory
  `inFlight` set of canonical `AGENTS.md` paths is updated atomically under a mutex:
  1. **Claim**: input paths already in `inFlight` (or repeated in the batch) are filtered out;
     newly claimed paths are inserted before any I/O. If nothing new is claimed, return.
  2. **Durable active-context filter**: query `ActiveInstructionPaths(sessionID)` — paths from
     `metadata.instruction.paths` on `notice: "synthetic"` user messages that still exist in
     `messages` projection and replay as structured messages after the newest completed
     compaction's boundary (`start_seq` event sequence: only message creation events with
     `seq > start_seq` count). Checkpoint `<recent-context>` is serialized inside the single
     checkpoint user message, so pre-compaction messages (including those serialized into
     recent) are not active structured dedup entries; if no completed compaction exists, the
     whole projected conversation counts.
     Already-active claimed paths are dropped.
  3. **Read and publish**: surviving candidates are read with the safety rules above; only
     readable files are included in one `message.created` append. If none survive or the append
     fails, nothing is published for them.
  4. **Release**: `defer` removes exactly the claimed paths from `inFlight` (and deletes the
     session entry when empty) after the durable publish returns or fails. The in-flight set
     is never a permanent ledger.

  Because the ledger is only metadata on messages in active model context: restart starts with
  an empty `inFlight` and still dedups against durable metadata (SQLite state is shared); once a
  compaction's checkpoint start boundary passes the synthetic message (so it is no longer
  replayed as a structured message — or a replayed historical
  `session.revert.committed` removes it from the projection — the current Runtime never emits
  revert), the path is absent from `ActiveInstructionPaths` and a later read re-discovers and
  re-injects it. Import copies `message.created` payloads byte-for-byte; fork remaps `messageID`
  and copies `notice`/`description`/`metadata`, so deduplication holds in both. Historical
  `inbox.removed` rows also disappear from the projection and thus from the active set.

- **Session move**: move controls execute at safe Step boundaries, never mid-tool. After a move,
  the next attempt's `tool.Env` jail is built from the new `session.Directory`, and lazy walks
  stop before that new Session root. Metadata keys are canonical absolute paths, not relative
  names, so a previously injected old-root path never falsely dedups a different file at the
  same relative path in the new root. A new root's own `AGENTS.md` is supplied by the next
  baseline prefix and excluded from its lazy walk.

## 3. `write`

### 3.1 Input

```jsonc
{ "path": "string", "content": "string" }
```

`content` is at most 1 MiB and must not contain NUL; otherwise `content_too_large` or
`content_not_text`. The content is written as UTF-8; the BOM rule below applies.

### 3.2 Behavior

- Missing parent directories are created inside the trusted root with `0777 &^ umask`.
- A new file is created with mode `0666 &^ umask` (usually 0644; applied to the opened handle).
- An existing regular file is overwritten directly without requiring a prior `read` in the
  session. External changes made after any earlier read — including changes made while the
  permission ask waits — are overwritten by the approved `content` (OpenCode V2 blind write).
- A path that is a directory fails with `path_is_directory`. A FIFO/device fails with
  `not_a_regular_file`. A path under the Artemis tool-output or attachment roots fails with
  `read_only_root`.
- An existing file that §2.2 classifies as binary (contains NUL, or is media) is refused with
  `binary_file`; deleting or replacing it is an explicit shell action. An existing non-UTF-8
  file without NUL is lossily decoded (invalid bytes → U+FFFD) for the preview diff and
  dominant-CRLF check. When the resulting output bytes differ from the on-disk bytes, they
  are written back as UTF-8 — so untouched non-UTF-8 bytes in the file are irreversibly
  replaced by U+FFFD once written. This is lossy replacement, not safe encoding conversion
  (user decision #16, OpenCode V2 parity).
- BOM: if the existing file starts with a UTF-8 BOM, or `content` starts with U+FEFF, exactly one
  BOM is emitted.
- Line endings: if the existing file's line endings are dominantly CRLF and `content` contains no
  `\r`, every `\n` is converted to `\r\n`. Otherwise bytes are written as given. New files keep
  the model's line endings.
- The write goes through the direct in-place mutation path (§7.3, ADR-0020): open through the
  same `Root` without `O_TRUNC`, verify `fstat` regular type, set mode via handle `Chmod`, then
  `Truncate(0)` and write in place. Inode, hardlinks, and existing permissions are preserved; no
  temp file, fsync, or rename is used, so there are no crash-left `.artemis-tmp-*` files and no
  startup temp sweep. A kill mid-write can leave a partially written target (accepted OpenCode
  parity tradeoff; §7.3).
- The permission request uses the `edit` action on the canonical path, with a unified-diff
  preview in `metadata.files` (§8). The diff is computed against the current content.

### 3.3 Result

```
Created file successfully: src/new.go
Wrote file successfully: src/main.go
```

Metadata: `{path, existed, changed, bytes, lines, files: [FileDiff]}`. `changed` is false when
the encoded new bytes equal the current on-disk bytes (e.g. re-writing content that already
contains U+FFFD after a lossy conversion), in which case `WriteDirect` is skipped and mtime
is untouched. `files[]` carries `{file, status: "added"|"modified",
additions, deletions, patch, patchTruncated?}` (100 KiB cap; status `added` for a new file).

## 4. `edit`

### 4.1 Input

```jsonc
{
  "path": "string",
  "oldString": "string",
  "newString": "string",
  "replaceAll": "boolean"      // optional, default false
}
```

`oldString` must be non-empty (`old_string_empty`) and different from `newString` (`no_change`).
Combined size is capped at 1 MiB.

### 4.2 Preconditions

- No prior `read` is required. A file the session never read can be edited if its current content
  matches `oldString`.
- The file must exist (`file_not_found`), be a regular file (`not_a_regular_file`), and be
  text without NUL bytes (`binary_file` for NUL-containing or media files; non-UTF-8 bytes
  without NUL are accepted and lossily decoded). It must not live under
  the read-only Artemis roots (`read_only_root`).
- Permission: `external_directory` (when outside trusted roots) then `edit` on the canonical
  path; sensitive-file rules and policy denies apply (#10).

### 4.3 Matching

The search runs on the file decoded lossily as UTF-8 (invalid sequences → U+FFFD, WHATWG
`TextDecoder` replacement) with the BOM removed, and with `oldString`/`newString`
line endings normalized to the file's dominant ending (CRLF vs LF). Passes run in order, first
non-empty result wins:

1. **Exact**: every byte-equal occurrence.
2. **Typography-normalized**: smart quotes → `'`/`"`, Unicode dashes → `-`, NBSP/en/em/thin
   spaces → ` `, applied to both file and search string; offsets map 1:1.
3. **Line-based**: compare line-by-line after `trimEnd` on each line (leading indentation still
   matters); a trailing newline in `oldString` requires the file's last matched line to end with
   one; overlapping candidates are de-duplicated.
4. **Line-number-prefix-stripped** (default on; `harness.editPrefixStrip: false` disables,
   global config only): when every line of `oldString` matches `<digits>: <rest>` or
   `<digits>\t<rest>`, strip those prefixes and run exact substring match on the stripped text.
   A line lacking both prefixes (or a trailing empty line from a final `\n`) skips this pass.
   Allowed with `replaceAll: true` (exact match after stripping, not a broad matcher).
5. **Line-trimmed** (opt-in `harness.editLineTrimmed: true`, default off; never used with
   `replaceAll: true`): compare lines after `strings.TrimSpace` on both sides. Applied **only when
   exactly one window in the file matches**; otherwise it produces no match rather than editing
   an ambiguous location.

Rules:

- Zero matches → `old_string_not_found`: `Could not find oldString in <path>. It must match
  exactly, including whitespace and indentation.` If every line of `oldString` begins with
  `^\s*\d+: `, the message adds a hint to remove read's line-number prefix (mainly seen when
  prefix stripping is disabled or stripped text also missed). When a related file line scores
  above the resemblance floor, the message appends that closest line's 1-based line number and
  a bounded ±2 line snippet with `>` marking the best line, read-only and without changing the file.
- More than one match with `replaceAll: false` → `old_string_not_unique` with the count and the
  advice to add context or set `replaceAll` (applies to passes 1–4 equally).
- `replaceAll: true` replaces every match (of the winning pass) in document order; the result
  reports the count.
- Replacement preserves everything outside the matched ranges, including a BOM and the final
  newline — except that lossily decoded U+FFFD replacements for original non-UTF-8 bytes are
  written back as UTF-8 (`EF BF BD`) on every write, so a successful edit converts the whole
  file's encoding-ambiguous bytes to UTF-8 irreversibly. If the encoded result equals the
  original file bytes, `WriteDirect` is skipped.

### 4.4 Concurrency and staleness

- The read, match, and write happen under the per-path mutation lock (§7.3), and the file is
  re-read after the permission reply (approval can take minutes). If the content changed since
  the pre-approval preview, the match runs against the latest content and proceeds if the match
  rules hold (a unique match, or `replaceAll`); otherwise it fails with `old_string_not_found` or
  `old_string_not_unique` (never `file_changed`). The approved resource is the path (#10), so no
  second approval is requested.
- If the file was replaced by a non-regular file or gained NUL bytes (became binary) in the
  meantime, the call fails with `not_a_regular_file` or `binary_file` rather than writing.

### 4.5 Result

Line 1 is the summary; up to 2 lines above and 2 lines below the replaced span follow as numbered
context (`<n>: <text>`, bounded to ≤20 lines, ≤2 KiB total and ≤160 runes per line):

```
Edited src/main.go (1 replacement)
42: previous line
43: new first line
44: next line
```

Metadata is unchanged: `{path, replacements, files: [FileDiff]}` with the same diff shape and cap
as §3.3.

## 5. `shell`

### 5.1 Input

```jsonc
{
  "command":   "string",              // required, <= 64 KiB
  "workdir":   "string",              // optional, defaults to the session directory
  "timeout":   "integer, min 0",      // optional, milliseconds
  "background": "boolean"             // optional, default false
}
```

- `workdir` is resolved like a tool path (session-relative, absolute, `~/`) and must be an
  existing directory. It is checked as `external_directory` when outside the trusted roots before
  the shell check, and re-validated after approval (#21 WS-3).
- `timeout` defaults to `shell.defaultTimeoutMs` (120 000) for foreground and to 0
  (no timeout) for background. `0` disables the timeout. A value above
  `shell.maxTimeoutMs` (600 000, 0 meaning no maximum) fails with
  `timeout_exceeds_max`, not a silent clamp.
- There is no `env`, no `shell` override, and no persistent working directory or shell state.
  Each call is a fresh process; use `workdir` rather than `cd`, and `cd` inside a single command
  when needed.

### 5.2 Shell selection

| Platform | Default | Scanner language | Notes |
|---|---|---|---|
| Linux/macOS | first of `bash`, `sh` on `PATH`, resolved absolute | `bash` → LangBash, `sh` → LangPOSIX | `zsh` configured explicitly parses as LangBash (#10) |
| Windows | `bash.exe` (Git Bash) if found on `PATH`; else `cmd.exe` | `bash` → LangBash; `cmd.exe` → unanalyzable | `cmd.exe` fails the call with `invalid_command` |

`shell.path` (global config only) overrides the shell. A resolved shell whose language the
scanner cannot analyze (fish, `cmd.exe`, unknown) makes every command unanalyzable: the call fails
with `invalid_command` before permissions or execution, matching OpenCode's fail-on-parse behavior
(ADR-0016). The scanner language always matches the execution shell; the tool never scans bash and
executes with `cmd.exe`.

The shell is invoked non-interactively with no rc files (`--noprofile --norc` for bash, `-f` for
zsh, no rc for POSIX sh), as #21 SH-3 requires.

### 5.3 Environment, process, and I/O

- Environment: the #21 SH-3 sanitized builder, plus `ARTEMIS=1`, `ARTEMIS_SESSION_ID`,
  `ARTEMIS_WORKSPACE_ID`, `ARTEMIS_AGENT`, `TERM=dumb`, `PAGER=cat`, `GIT_PAGER=cat`,
  `GIT_TERMINAL_PROMPT=0`, `NO_COLOR=1`, and for non-interactive children also `MANPAGER=cat`,
  `LESS=-R`, `PIP_PROGRESS_BAR=off`, `TQDM_DISABLE=1`, `PYTHONUNBUFFERED=1`. The bundled `rg` directory is prepended to `PATH`
  (#22 §9). No Artemis-owned secret is ever present (#21 SEC-3).
- Process: its own process group on Unix; a job object on Windows. stdin is `/dev/null`.
  A command that needs interactivity must use a PTY from the client; the model has no PTY tool.
- Output: stdout and stderr share one capture stream, preserving arrival order. Bytes are
  decoded as UTF-8 with replacement; NULs are dropped; ANSI CSI/OSC sequences are stripped;
  `\r\n` becomes `\n`; for each remaining line, everything before the last bare `\r` is dropped
  (terminal progress collapse); individual lines are clamped at 2 000 characters.
- The normalized output is written to the job log file for job-backed and background calls.
  Job-backed shells also publish transient `session.tool.progress` status updates
  (`phase: "status"`, `metadata` carrying `shellID` (the job ID; the call ID for an unmanaged
  direct foreground run), `jobID` when job-backed, `status: "running"`, and `background`); a
  foreground call handed off to background (`POST .../background`, §5.5) publishes an updated
  progress status with `background: true` before its running acknowledgement returns.

### 5.4 Foreground result

Status line on **line 1** (outside the truncation window), then output and optional trailing hint:

| Condition | Line 1 / structure | Tool status |
|---|---|---|
| exit 0, non-empty output | `<output>` (no extra status line) | success |
| exit 0, empty output | `Command ran successfully with exit code 0 and produced no output.` | success |
| exit non-zero | `Exit code: <N>` on line 1, then output (or `(command produced no output)` when empty); exit 127 appends a `PATH` hint line naming up to 5 PATH directories | success |
| killed by a signal | `Killed by SIGSEGV` on line 1 then output | failure `shell_signal` |
| timeout | `Timed out after <N> ms (process group terminated)` on line 1, then partial output, then `Command exceeded timeout of <N> ms. Retry with a larger timeout if the command is expected to take longer.` | success |
| spawn failure | `Unable to start the shell: …` | failure `spawn_failed` |

- Timeout kills the process group: SIGTERM, 2 s, SIGKILL (#8 §5). The bounded partial output
  and the timeout retry hint above are returned in a successful `Result` with `timedOut: true`
  metadata (OpenCode V2 `shell.ts:198-230`, alignment #18); `shell_timeout` failure is retired.
- The result is truncated per §1.5 (shell head+tail); the full output goes to the tool-output file.
- Metadata: `{command, workdir, shell, exitCode?, signal?, timedOut, truncated, outputPath?,
  outputBytes, durationMs}`.

### 5.5 Background jobs

- `background: true` starts a **job** and returns immediately:

```
Command moved to the background (job ID: job_…).
Output is streaming to: <state-dir>/tool-output/job_….log
You will be notified when it completes. Do not poll.
```

Metadata adds `{jobID, outputPath, status: "running"}`. The tool call completes; the job runs on.
- Job output is file-backed (OpenCode parity, ADR-0020): it is written to a log file capped at
  50 MiB; when the cap is reached the file ends with `[output truncated]` and the job keeps
  running. There is no per-job in-memory output ring on the Go heap. `GET .../jobs/{jobID}` reads
  up to the last `RingBytes` (default 1 MiB) window from the log file via `ReadAt`, and the
  completion `<tail>` is computed from a transient bounded read of that log file window.
- Active counts: background shell jobs have **no per-session or server-wide active-count
  limit** (OpenCode V2 `Job.start` parity, ADR-0040). The former local 16-per-session / 64-global
  caps, the `job_limit` shell tool error, and `limits.jobsSession`/`limits.jobsGlobal` config keys
  are removed; `jobs.Limits` configures only output bounds and `RecentFinished` history size.
- Completion delivery: when the job exits, times out, or is cancelled, the server injects a
  session inbox item with `source: {type: "job", jobID}`, `delivery: "steer"` and a text body:

```
<shell id="job_…" state="completed" command="npm test">
<tail: up to 2 000 lines / 50 KiB>
Exited with code 1
</shell>
```

  If the session is idle the item starts an execution; if a turn is running it is delivered at
  the next safe step boundary (#9 §1). The model is told in the background result not to poll.
  The `message.created` payload for a shell completion (live admission, legacy `AdmitNote`,
  and restart recovery) also carries `notice: "job_notification"`, `description` (the command),
  and `metadata: {"jobID", "toolCallID"?, "status": "completed"|"error"|"cancelled"}`. The model
  still receives the `<shell>` text as a user-role message (provider role alternation), while
  `SessionSync.Messages` and `clientcore` preserve `notice`/`description`/`metadata` on
  `protocol.Message` so clients never render it as a user bubble: `clientui.BuildTranscript`
  starts a promptless background-result turn headed by a subtle inline command title row, and
  folds the terminal status (`completed` → success, `error` → failed) and body into the original
  `bash` tool card matched by `metadata.jobID` (job completion itself never mutates the earlier
  tool success fact for the model).
  A job killed by its timeout settles with job status `completed` and `timedOut: true`, and its
  completion note/marker uses `state="completed"` (`BackgroundStatusCompleted`, body = bounded
  tail + `Timed out.`) rather than `error` (#18). Timeout `0` still disables the timer.
- Transient `session.job.updated {jobID, sessionID, status, command, exitCode?, signal?,
  startedAt, endedAt?}` lets clients render job cards. The in-memory job registry is
  process-local: a restart drops `ListJobs`/`GetJob` entries and never revives a running
  process, while the already-completed tool call stays successful. In-memory retention uses
  **consumed history** (OpenCode V2 `Job.consume`, ADR-0040): up to `RecentFinished` (default 25,
  process-wide across sessions) finished jobs marked `consumed` and with no undelivered
  background completion (`deliveryPending == false`), ordered by first consumption/delivery.
  A foreground result becomes consumed only when `Block` hands it to the caller; a background
  result becomes consumed only after `OnComplete` durably admits its completion to the inbox
  (marker deleted in the same transaction; `OnComplete` returns `false` on delivery failure so
  it stays protected). Running jobs, undelivered background completions, and unconsumed
  foreground results are **never** evicted by `RecentFinished`. Pure foreground jobs never
  appear in `ListJobs`/`SessionSync.Jobs` even while retained in consumed history. Evicted
  entries lose only their in-memory index entry (no output buffer is retained in memory);
  their log files stay on disk for the tool-output retention sweep.
- **Session background control (`POST /api/v1/sessions/{id}/background`, `sdk.Client.BackgroundSession`)**:
  Moves every currently **blocking foreground** shell and subagent tool call of the session to
  background without killing the process or child and without interrupting the current
  Execution (OpenCode V2 `Session.background` / `Job.backgroundAll` / `Job.block`). Returns
  `200 {items: [{id, type: "shell"|"subagent", title}]}` listing what this call converted (`[]`
  on a no-op). With no blocking foreground work it is an idempotent no-op: no marker, no
  message, no wake. Already-background jobs/subagents are untouched and never gain a second
  marker or watcher.
  - Foreground shells run under the job manager's process-group, log-file, and timeout lifecycle
    (`StartForeground`) but create **no marker** and stay **out of `ListJobs`/`WorkspaceCount`**
    until handed off. If one finishes before handoff, the shell tool returns its ordinary
    foreground result/failure and never emits `OnComplete` notification delivery or marker
    writes. If context is cancelled while still foreground, `Block` kills and joins the process
    group as before. Unconverted foreground jobs are never evicted before `Block` consumes them.
  - On handoff, each foreground shell persists its `running` marker **before** setting
    `isBackground` / closing the handoff channel (`block` reads `isBackground` under the job
    lock after waking on `backgrounded` or `done`), disables its foreground timeout
    (V2 `shell.timeout(id, 0)`), marks delivery pending (`deliveryPending = true`), and unblocks
    `Block` with the standard `background: true` running result (`status: "running"` metadata).
    Conversion is unconditional with respect to job count (no capacity check, never partial on
    capacity); a process that finishes concurrently with handoff is serialized under `m.mu` /
    `j.mu` (handoff only converts `status == running` jobs under `j.mu`, and settle reads terminal
    status and `isBackground` in the same `j.mu` section), so every converted job has its terminal
    marker update before `done` closes and delivers `OnComplete` exactly once unless shutdown or
    delivery-failure retention protection intervenes (restart marker recovery still owns any
    unadmitted marker).
  - When at least one task converted (shell + subagent combined), the server appends **one**
    durable user-role `message.created` with `notice: "synthetic"` and no inbox item, so the next
    Step's rebuilt provider request carries it directly after the Step's assistant/tool-result
    batch without scheduling an extra turn. Its text is OpenCode V2's prompt verbatim plus the
    explicit no-repeat sentence:
    `User requested that active blocking work be moved to the background.` / `Backgrounded work:`
    with `- <type>: <title or id>` lines, then `The backgrounded work is still unfinished. Move
    on to other work if you can. If there is nothing else useful to do, finish your response. Do
    not wait, sleep, poll, or report the backgrounded work as complete until a later completion
    notification is added to the conversation. Do not repeat the backgrounded work.`
  - User `Interrupt` (`InterruptSession` plus descendant job cancellation) and server shutdown
    still terminate processes/children under the existing rules; restart recovery replays any
    unadmitted converted-shell markers through the same §5.5 marker recovery. Errors: `404
    session_not_found`, `503 background_unavailable`.
- **Recoverable background notification markers (OpenCode V2 `job.ts` / `restart.ts`)**:
  - Every `background: true` shell start persists one `background_notifications` row **before**
    the process is spawned, and a handed-off foreground shell persists its row **before** the
    handoff is published to the waiting tool (`notification_id` a fresh `msg_` UUIDv7 that is
    also the admitted `message.created` and inbox item ID, `job_id`, `kind` = `shell`, target
    `session_id`, `command`, `status` = `running`). If persisting fails, a `background: true`
    shell does not start; if process spawn fails after persisting, the marker is deleted.
  - On job settle, the marker's `status` (`completed` / `error` / `cancelled`, mapping job
    `failed` → `error`; job timeout settles `completed`, not `error`) and bounded result (file-backed log tail + timeout/signal/exit notice,
    capped) are persisted before shutdown's job drain can finish. Live delivery admits the
    `<shell id="…" state="completed|error|cancelled" command="…">` note and deletes the marker
    in **one SQLite transaction**; on any admission failure (e.g. `inbox` full) the transaction
    rolls back and the marker remains. A repeated admission with the same `notification_id`
    returns the existing message/item and never inserts a second copy.
  - At startup, `ResumeSuspended` processes pending background markers **before** resuming root
    execution claims: all `shell` markers first, then `subagent` markers. A shell marker is
    never revived as a process: `running` becomes `state="cancelled"` with body
    `Command cancelled because the server restarted`; `completed` / `error` / `cancelled` use
    the persisted `output` / `error` (with `Command completed` / `Command failed` /
    `Command cancelled` fallbacks). Recovered shell notices are always admitted with
    **`resume: false`** (no `Wake`): they never wake an idle owner of a long-lived shell; a root
    interrupted by the restart resumes through its own execution claim afterwards. Repeated
    restarts never duplicate a notification once admitted.
  - Background **subagents** persist a `kind="subagent"` marker at spawn (before `Wake`) with
    `session_id` = `parent_id` = parent session, `child_id`, `job_id` = child ID, `agent` = the
    selected subagent profile ID (including after a continuation switch), `description` = the
    call's task label, `status` = `running`. Background continuations reuse a running marker for
    the same child and share one live watcher (§1.6). The completion watcher persists `status`
    (`completed` / `error` / `cancelled`), bounded `output` (child final assistant text), and
    `error`, then delivers `<subagent id="child" state="…" description="…">…</subagent>` and
    clears the marker atomically, waking the parent after commit unless the child was
    interrupted by a user stop (or the parent is in the startup suspended set). Its
    `message.created` carries `notice: "subagent_notification"`, `description` (the task
    label), and `metadata: {"sessionID": childID, "status": "completed"|"error"|"cancelled"}`:
    the model still receives the `<subagent>` text as a user-role message, while
    `clientui.BuildTranscript` never renders it as a user bubble or exposes its body in the
    main transcript — it renders only a promptless background-result turn with a subtle
    subagent header (and treats legacy unmarked `<subagent …>` user notes the same way).
    During server shutdown the watcher does not persist a fake cancellation or deliver: the marker stays
    `running` and the child's shutdown interrupt preserves its execution claim.
  - Subagent restart recovery: a marker whose parent or child session is missing, or whose
    `parent_id` does not equal the child's actual parent, is deleted (and an unowned child claim
    released) without notifying any session; deleting a session also cascades marker deletion
    by foreign key. A non-`running` marker is admitted from its persisted result without
    re-executing the child. A `running` marker with an existing child claim keeps that claim
    (`Recover` releases only non-recoverable child claims), re-registers a completion watcher,
    and resumes the child via the durable execution-claim recovery path — incrementing the same
    `session_execution_claims.resume_attempts` budget (default max 10; the 11th attempt
    terminalizes the child with `execution.failed` code `resume_exhausted`, releases its claim,
    and notifies the parent of the error once). A `running` marker with no child claim but an
    already-terminal latest child execution delivers the durable child outcome without
    re-running; one with no execution row at all (crash before first claim) is woken normally.
  - Parent `resume` rule matches OpenCode V2's `suspended` set: during startup recovery the set
    holds non-active root claim session IDs plus running recoverable subagent child IDs. A
    subagent completion admitted while its parent is in that set uses `resume: false`; after the
    background pass clears the set (or for parents outside it), completions wake the parent
    normally. Recovery never auto-approves pending permission/question asks and never re-runs
    open tool calls closed as `server_restarted`.
- Cancellation: `POST /sessions/{id}/jobs/{jobID}/cancel` terminates the group and injects the
  completion item with `state="cancelled"`. Legacy bodyless session interrupt (or a
  generation-*matched* targeted Stop carrying `expectedExecutionId` equal to the open
  execution's ID) and session delete cancel all of the session's jobs (#8, #9 §14, ADR-0039).
  A targeted Stop that mismatches the current execution (or arrives while the session is
  idle) is a `202` no-op and cancels **none** of its jobs.
- PTYs are separate: the `shell` tool never allocates a PTY and a background job is not a PTY.

## 6. `question`

### 6.1 Input

```jsonc
{
  "questions": [                       // 1 or more (non-empty; no count cap)
    {
      "header": "string",              // 1..30 characters, short label
      "question": "string",            // 1..2000 characters, markdown allowed
      "options": [                     // 0 or more (no count cap)
        { "label": "string",           // 1..60 characters, ideally 1-5 words
          "description": "string" }    // 0..200 characters
      ],
      "multiple": false                // optional, default false
    }
  ]
}
```

- Question and option counts have no maximum (OpenCode V2 parity, alignment #19). The per-field
  rune limits above, strict unknown-field rejection, non-empty `questions`, and the byte safety
  caps (32 KiB input payload, 8 KiB per answer, 32 KiB total answer payload, §1.5) still apply.
  Answers remain index-aligned (`answers[i]` answers `questions[i]`); a shorter reply is padded
  with empty arrays, more answers than questions or multiple values for a `multiple: false`
  prompt are rejected.
- A free-text answer is always available; the model must not add an "Other" option.
- If the model recommends an option, it puts it first and ends its label with `(Recommended)`
  (V2/Claude Code convention; the client renders it as a badge, not as special data).
- `options` may be empty: the sheet then shows only the free-text field.
- Payload/answer caps are §1.5; over them fails with `content_too_large` / `invalid_answers`.

### 6.2 Permission and blocking

- The call checks the `question` permission action with resource `*` (default allow; profiles may
  deny, #10 §2). A configured rule denial fails the tool with `permission_denied` and a policy denial
  with `policy_denied` (both model-facing, like upstream `Permission.BlockedError`). A user reject
  with a message fails with model-facing `permission_rejected`; a user reject without a message is
  a control interrupt (§1.3).
- The call then blocks the step like a permission ask (#9 §4, §13) until one of: a reply, an
  interrupt, or shutdown. There is no timeout unless `tools.question.timeoutMs` (global, default
  0 = none) is set; on expiry the request is cancelled with `question_timeout` and the model is
  told to continue without the answer. A server shutdown cancels it with `shutdown`. An execution
  interrupt (`CancelInterrupted`, whether the broker resolves it or `ctx` cancels first) is always
  classified in `questionFailure` as an ordinary `aborted` failure with `ErrControlInterrupt` **absent**
  — never as a bare-dismiss control decline and independent of outer `ctx.Err()` timing; the session
  still closes with `execution.interrupted` (reason `user`) and no subsequent Step. Only a bare user
  dismissal (`dismissed: true` with no `message`) produces `aborted` **with** `ErrControlInterrupt`.

### 6.3 Wire flow

Pending questions are memory-only, like pending permissions (#10 §7, #11 §5).

Transient `question.asked`:

```jsonc
{
  "question": {
    "id": "qst_…",
    "sessionID": "ses_…",
    "callID": "call_…",
    "messageID": "msg_…",
    "workspaceID": "ws_…",
    "questions": [ /* the input array */ ],
    "createdAt": 1764800000000
  }
}
```

Transient `question.replied` (broadcast to every client, including the winner):

```jsonc
{
  "questionID": "qst_…", "sessionID": "ses_…",
  "answers": [["Postgres"], []],        // index-aligned; [] = unanswered
  "dismissed": false,
  "message": null,                      // optional note from a dismissed reply
  "actor": "dev_…", "clientID": "…", "at": 1764800000100
}
```

Transient `question.cancelled {questionID, sessionID, reason: "interrupted"|"shutdown"|"timeout"}`.

Endpoints:

- `GET /api/v1/sessions/{id}/questions` → `{questions: [ … ]}` in creation order (resync).
- `POST /api/v1/sessions/{id}/questions/{questionID}/reply` with
  `{answers: string[][], dismissed?: boolean, message?: string}`. Actor and client come from the
  token and connection.
- First valid reply wins; a later reply returns `409 already_replied` with the winning answers.
  An unknown/expired request returns `404 question_not_pending`.
- `answers` shorter than `questions` is padded with empty arrays; a non-array entry or a
  non-string value returns `400 invalid_answers`.
- `dismissed: true` is an explicit skip with V2 type splitting: **without** a `message` it is a
  control decline (`QuestionTool.CancelledError`, §1.3) — the call's terminal fact is `aborted`,
  unfinished siblings are cancelled, and the step/execution interrupt without a next Step. **With**
  a `message` it is ordinary model feedback (`ToolFailure`): the tool fails with
  `question_dismissed`, content `The user dismissed the question.` plus the message, and the model
  continues in the next Step. The dock card's Esc steps back a question; at the first question, or
  via the Dismiss action, it sends `dismissed`.

### 6.4 Resolution

- Answered: the tool returns

```
User has answered your questions: "Which database?"="Postgres", "Migrate now?"="No".
You can now continue with the user's answers in mind.
```

  Metadata `{answers}`. The answers are durable through the tool result; the events above are
  transient. The read model carries the metadata on the wire `ToolCall` as `metadata`
  (`{"answers": [["a"], []]}`, index-aligned with the input), through both the sync projection
  and the real-time `session.tool.success` event, so every client can render each answer next
  to its prompt.
- Interrupt: the tool fails with `interrupted`; shutdown with `shutdown`; a crash marks it
  `server_restarted` (#9 §14, #8 §8). No answer is ever invented.

### 6.5 UI contract

The ask renders as a bottom dock card in the conversation column — the same slot and composer
hiding as the approval card, never a modal over the page. For each prompt the card shows the
header as a chip, the question text, single-select options as numbered rows and multi-select
options as checkbox rows (label with an inline description), and an always-present free-text
row after the options. With more than one question the card paginates one prompt at a time
with previous/next controls and a count (for any number of prompts, uncapped). A long option
list scrolls inside the card body within the window/sheet height while the skip note and the
footer's Dismiss and Continue/Submit actions stay fixed outside the scroll (LAY-05).
Keyboard: arrows/Tab move across the options and the free-text row, Space selects
(single-select advances immediately, multi-select only toggles),
Enter confirms, Esc steps back a question and then dismisses. The footer carries the skip
note, a Dismiss button that sends `dismissed`, and a Continue/Submit button that returns the
index-aligned answers; `409 already_replied` applies the winning answers with a "Handled on
another device" notice. The transcript's tool row closes as "Asked" with the question count,
and unfolds to each prompt with its answer; a dismissed or interrupted ask reads as
unanswered. The pending chip counts questions separately from approvals.

## 6A. Local search, patch, and MCP resource tools

Added 2026-12-25 from OpenCode V2 checkout `b020f1018b` (local V2-alignment checklist item #12).
Here and in §10, `#12`/`#13`/`#14` name local V2-alignment checklist items, **not** GitHub issues
(GitHub issue #13 is Config in §9.3). Results use Artemis's existing `Content` + `Metadata`
tool-result shape (no Output Schema field, no Progress reporting). `webfetch`/`websearch`
remain out of scope here. Code Mode (item #13: `execute`, catalog/directory search, in-code
tool calls) is **not adopted** — Artemis uses direct tool calling (§1.1, §10). Item #12's local
tools above and item #14's Output Schema / Progress are orthogonal to invocation mode and do
not imply or introduce Code Mode.

### 6A.1 Correspondence with OpenCode V2

| Artemis tool | V2 source (`b020f10`) and name | Key Artemis differences |
|---|---|---|
| `glob` | `packages/core/src/tool/plugin/glob.ts`, name `glob`; runner `ripgrep.ts` `Ripgrep.glob` | Static builtin (`Builtins`); also checks `read` on search root; `--sort=path` + Go sort for deterministic order; `Content` text + `Metadata` instead of Output |
| `grep` | `packages/core/src/tool/plugin/grep.ts`, name `grep`; runner `ripgrep.ts` `Ripgrep.grep` | Static builtin; also checks `read` on search root; `--sort=path`; `Content` text + `Metadata` (`items`) instead of Output |
| `patch` | `packages/core/src/tool/plugin/patch.ts`, name `patch`, parser `packages/util/src/patch.ts` | Static builtin advertised alongside `write`/`edit` (no V2 model-ID session-hook swapping); `edit` permission checks per canonical target with `files` diff preview; no read-before-write requirement; two-phase Prepare + locked Run revalidation; `Metadata` `{applied, files}` |
| `mcp_list_resources` | `packages/core/src/tool/plugin/mcp-resource.ts`, V2 name `list_mcp_resources`, action `opencode_list_mcp_resources`, `mcp.resourceCatalog()` / `mcp.resources({server})` | Keeps Artemis's existing dynamic name `mcp_list_resources` (matching `mcp_read_resource`); dynamic tool while any server is ready; checks `mcp_list_resources` per server (resource = server name, `AskByDefault`); `Metadata` `{resources, templates}` + `<server>` text |
| `mcp_read_resource` | `mcp-resource.ts` V2 `read_mcp_resource`, action `opencode_read_mcp_resource` | Existing Artemis name/action `mcp_read_resource`, resource `<server>:<uri>`, save `<server>:*`; `Conn.ReadResource` accepts concrete listed URIs and URIs matching an advertised `uriTemplate` |

### 6A.2 `glob`

- **Input** (`additionalProperties: false`): `pattern` (string, required, non-empty, ≤ 4 096 bytes,
  no NUL), `path` (optional directory, default session directory `.`; literal `"undefined"`/`"null"`
  treated as omitted), `hidden` (boolean, default `false`), `limit` (integer ≥ 1, default `100`,
  above `2 000` clamped to `2 000`).
- **Permission checks** (single Plan, order preserved): `external_directory` (only when search root
  is outside trusted roots) → `read` on the search root (`pathPermissionChecks`) → `glob` with
  `Resource` = `pattern` and saved pattern `["*"]` (V2's action/resource/save). Approval `Metadata`:
  `{root, path?, hidden, limit}`.
- **Execution**: runs the bundled `rg` link inside `env.SearchBinDir` (`searchbin.LinkName`)
  directly via `os/exec` — never a shell — with `cwd` = canonical search root, sanitized child
  environment (`childenv.Build` via `shellChildEnv`), process group (`procgroup.Configure`), and a
  30 s timeout (process group SIGTERM then SIGKILL; caller cancellation kills group and reports
  `aborted`). Missing `SearchBinDir` or binary fails with `search_unavailable`; timeout fails with
  `search_timeout`.
- **Arguments**: `rg --no-config --sort=path --files [--hidden] --glob=<pattern> [--glob=!**/.* when !hidden] --glob=!**/.git/** -- .`.
  `--no-config` ignores user ripgrep config files; `.gitignore` and other ripgrep ignore rules apply;
  `--hidden` includes dotfiles while `.git/**` stays excluded; the `!**/.*` exclusion when `hidden`
  is false keeps dotfiles out even when a positive glob would match them. `pattern` is passed as
  `--glob=<pattern>` (a single `=` argument), never as a flag or shell text.
- **Validation in Run**: non-existent root fails `file_not_found` (`Search path does not exist: <path>`);
  a non-directory fails `not_a_directory` (`Search path is not a directory: <path>`). An invalid glob
  (rg exit 2 with `error parsing glob`) fails `invalid_pattern`.
- **Result**: entries normalized (strip leading `./`, slash separators), deduplicated, sorted by path;
  model `Content` is one absolute path per line (or `No files found`) followed when truncated by
  `(Results are truncated: showing first N results. Consider using a more specific path or pattern.)`.
  Total inline text is bounded to 50 KiB. `Metadata` is `{count, total, totalExact, truncated, entries: [{path (session-relative slash path or absolute external), type: "file"}]}`.

### 6A.3 `grep`

- **Input**: `pattern` (string, required, non-empty, no NUL), `path` (optional file or directory,
  default `.`; `"undefined"`/`"null"` treated as omitted), `include` (optional glob string,
  ≤ 1 024 bytes, no NUL), `literal` (boolean, default `false`), `caseSensitive` (boolean, default
  `true`), `limit` (default `100`, ≥ 1, above `2 000` clamped to `2 000`).
- **Permission checks**: `external_directory`? → `read` on `path` → `grep` with `Resource` = `pattern`,
  saved pattern `["*"]`. Approval `Metadata`: `{root: ".", path?, include?, literal, caseSensitive, limit}`.
- **Arguments** (direct bundled `rg`, cwd = canonical `path` when directory, else parent directory):
  `rg --no-config --json --hidden --no-messages --sort=path [--fixed-strings] [--ignore-case] [--glob=<include>] --glob=!**/.git/** -- <pattern> <fileBaseName or .>`.
  Hidden files are searched (matching V2 grep's `--hidden`), `.git/**` is excluded, ignore rules
  apply, `pattern` and the file argument always follow `--` so a pattern starting with `-` or
  containing `$(...)`, quotes, or spaces is never interpreted as a flag or shell syntax.
- **Errors**: invalid regex (rg exit 2 with `regex parse error` / `error parsing regex`) and invalid
  `include` glob return model-facing `invalid_pattern` failures with `Invalid regex pattern: ...` /
  `Invalid include glob pattern: ...` and text `Content`. Missing `path` fails `file_not_found`
  (`Search path does not exist: <path>`); a non-regular/non-directory path fails `not_a_regular_file`.
- **Result**: matches normalized to session-relative slash `path` in metadata and absolute file
  path in `Content`, ordered deterministically by file path then line/offset. Each line has ANSI
  escapes and NULs stripped and is clamped to 2 000 runes via `shelltext.Normalize` (suffix
  `... (line truncated to 2000 chars)`). `Content` is `Found <shown> matches` (or `No matches found`)
  grouped by file (`<absPath>:` then `  Line <n>: <text>`), plus the same truncation footer as `glob`
  when `limit` or the 50 KiB inline byte budget is exceeded. After collecting `limit` matches the
  runner keeps counting further JSON `match` events (without retaining them) up to a 4 MiB drain
  budget so `Metadata.total` is exact whenever `totalExact` is `true`:
  `{matches, total, totalExact, truncated, items: [{path, line, offset, text}]}`.

### 6A.4 `patch`

- **Input**: `{patchText}` (required non-empty string, ≤ 1 MiB, no NUL bytes). Supports V2's stripped
  envelope: `*** Begin Patch` and `*** End Patch` boundary lines, optional leading heredoc wrapper
  (`cat <<'EOF' ... EOF` / `<<EOF ... EOF`) and a first-section `*** Environment ID: <id>` line, and
  sections:
  - `*** Add File: <path>` followed by `+` lines;
  - `*** Delete File: <path>` with no body lines;
  - `*** Update File: <path>` with optional `*** Move to: <new path>` and one or more chunks of
    `@@` or `@@ <context>` markers, `' '` context lines, `-` removed lines, `+` added lines, and
    optional `*** End of File` markers.
  Empty patches (`Begin` immediately followed by `End`) fail with `patch rejected: empty patch`.
  Parse, context-derivation (`failed to find ...`), and missing-file verification failures return
  typed `patch_verification_failed` (`patch verification failed: ...`); move destination equal to
  the source's canonical path is rejected at verification.
- **Matching and text encoding**: chunk seeking ports V2 `computeReplacements`/`seek` (context marker
  seek; pure-insertion chunks insert at EOF; exact → trailing-whitespace-trimmed → fully-trimmed →
  typography-normalized comparison; trailing blank-line fallback; `*** End of File` seeks at EOF;
  all-blank-line diagnostics). Existing files decode through the same lossy UTF-8 / no-NUL rules
  as `write`/`edit` (`binary_file` on NUL-containing or media content; non-regular targets refused;
  non-UTF-8 bytes become U+FFFD); line endings and a single BOM are preserved via `buildWriteContent`
  (update derives on LF-normalized text and converts back to dominant CRLF), and derived UTF-8
  bytes (with U+FFFD for former invalid bytes) are written back on change. Multiple hunks on the
  same canonical path chain against the simulated post-patch state so later sections validate
  against earlier sections' output.
- **Phase 1 — `Prepare` (no locks held, no side effects)**: resolves every path via `env.Jail.Resolve`
  (rejecting `read_only_root`, directories, non-regular files, invalid paths) without any
  prior-read or tracker check, derives every hunk against current file contents (including
  existing `update`/`delete`/`add`-over targets and existing move destinations), and builds the
  approval checks and combined `FileDiff` preview. Any failure here produces **zero permission
  requests and zero writes**.
- **Permissions**: `Plan.Stages` has two stages: (1) deduplicated `external_directory` checks when
  any source or move-destination target is external (metadata `{filepath}`); (2) one deduplicated
  `edit` check per canonical target path (`Candidates` relative + canonical, `FoldCase` from jail),
  with `Metadata` `{filepath (comma-joined target resources), diff (joined patches), files: [FileDiff]}`.
  Like V2 (`options.permission: "edit"`, action `"edit"`), `patch` consults the `edit` action, so
  the `explore` profile's blanket `* *` deny hides it (`contextsnapshot.toolActions`) and denies its calls.
- **Phase 2 — `Run`**: acquires `env.Locks.LockAll` on all source and destination canonical paths in
  sorted order (deduplicated; never held during permission asks), then **re-reads and re-derives all
  hunks from current disk under those locks before any write**. An external change during the
  approval wait that breaks hunk context fails derivation with `patch_verification_failed` before
  the first write (zero partial writes from stale previews); a change that still matches derives
  and applies against the latest content. Only after every re-derived item is ready does it
  execute sequentially in patch section order:
  - `add` / `update` write with `Target.WriteDirect` (in-place `os.Root` handle fstat/Chmod/Truncate,
    missing parent directories created) only when the derived bytes differ from the target's
    current pre-image bytes; byte-identical targets skip `WriteDirect` (mtime/inode preserved)
    and are still listed in `applied` (move destinations likewise skip an identical write
    before removing the source);
  - `delete` removes via `pathjail.Target.Remove` (`os.Root.Remove` inside the target's `RootPath`);
  - `update` with move writes destination first, then removes source; if removal fails after the
    destination write, the failure reports `Wrote <dst> but failed to remove <src>`.
- **Result and partial failure**: model `Content` is `Success. Updated the following files:` followed
  by one `A <resource>` / `M <resource>` / `D <resource>` line per applied item (a move is reported
  as `M <destResource>`, matching V2); `Metadata` is `{applied: [{type, resource, target}], files: [FileDiff]}`
  where `resource` is session-relative slash path for internal paths and slash canonical absolute
  path for external ones, and `target` is the canonical absolute path. If execution fails after `k > 0`
  items applied, the tool fails with `patch_partial_failure` (`patch_failed` when `k == 0`), message
  `<operation>: <cause>. Completed before failure: <comma-separated resources>`, and `Failure.Metadata`
  `{applied, files}` describing the completed subset. Application is non-atomic across files by design
  (same tradeoff as V2's `Effect.forEach` apply loop), and no formatter post-pass runs.

### 6A.5 MCP resource discovery and read

- **Advertisement**: `mcpTools.Tools` (daemon dynamic provider) advertises `mcp_list_resources` and
  `mcp_read_resource` whenever the workspace has at least one ready MCP server. Both are also part
  of the static/dynamic conflict rule: a static tool name always wins over an MCP tool name.
- **`mcp_list_resources` input**: optional `server` (1–64 characters, no NUL, trimmed). Unknown
  fields fail `invalid_tool_input`.
- **Permission checks**: one check per server — `Action` = `mcp_list_resources`, `Resource` = server
  name, `Candidates` = `[server]`, `AskByDefault` = `true`, `ReasonHint` = `mcp_tool`,
  `SavedPatterns` = `[server]`. With `server` set, the single server is checked even if currently
  disconnected (so a rule denial wins over a runtime connectivity failure and `always` patterns are
  deterministic). With `server` omitted, checks cover all currently ready servers sorted by name;
  when no server is ready there are no checks and `Run` returns `No MCP server is ready.` with an
  empty catalog. A rule `deny` on any checked server blocks the whole call before listing begins.
- **Listing and results**:
  - Single server calls `Manager.Resources` (which re-lists through `Conn.refreshResources` on the
    ready connection). `ErrNotConnected` (unknown, disconnected, or closed server) becomes model-facing
    `mcp_server_not_ready` (`MCP server "<name>" is not connected or does not expose resources.`); other
    listing errors become `mcp_list_resources_failed` with a sanitized, bounded message.
  - Omitted `server` calls `Manager.ResourceCatalog`, which lists every ready server and skips a
    server whose listing fails (matching V2 `resourceCatalog`'s per-server fallback to empty).
  - Connection-level storage separates concrete resources (`resources`) from templates (`templates`);
    template listing failure degrades to zero templates rather than failing resources (matching V2
    `resourceTemplates().pipe(Effect.orElseSucceed(() => []))`), each capped at `MaxResourcesPerServer`
    (200) per server. `Conn.ListResources` / `Manager.ListResources` still return the combined
    projection for the existing HTTP settings API and UI.
  - Entries sort by `(server, name, uri)` and templates by `(server, name, uriTemplate)`. Each entry
    carries `server` so the model can pass it directly to `mcp_read_resource`. `Result.Metadata` is
    `{resources: [{server, uri, name, description?, mimeType?}], templates: [{server, uriTemplate, name, description?, mimeType?}]}`
    (empty slices encode as `[]`, never `null`). Model `Content` is `<server name="...">` blocks with
    `Resources:` and `Templates:` sections plus a closing instruction to read via `mcp_read_resource`
    (filling `uriTemplate` placeholders first), bounded to 50 KiB with a `[truncated]` marker.
- **`mcp_read_resource`**: unchanged tool name, `<server>:<uri>` permission resource, and `<server>:*`
  saved pattern. `Conn.ReadResource` admits a URI when it exactly matches a listed concrete resource
  or matches any advertised template via `uritemplate.New(uriTemplate).Regexp()`; otherwise it fails
  `ErrUnknownResource` before making a network call.

## 7. File mutation model

### 7.1 One jail

Every core file tool goes through the single path-jail package (#21 §6): lexical clean, refusal
of NUL/non-local/reserved/absolute-escape names, `os.Root`-relative access, `fstat` type
verification, symlink rules, and the case-insensitive volume probe. External paths, after an
`external_directory` approval, open a new `Root` at the approved directory and resolve the
relative name inside it. No tool builds a path with `filepath.Join` + `EvalSymlinks` on its own.
Writes to the Artemis tool-output/attachment roots are rejected (`read_only_root`).
`glob` and `grep` pass the jail-resolved canonical root to bundled `rg` as the child working
directory (or parent directory for a single-file grep) and pass rg's output paths only to compute
display/metadata strings; `patch` writes and removes exclusively through `Target.WriteDirect` and
`Target.Remove` inside `os.Root`.

### 7.2 Blind writes (no read tracker)

- `write`, `edit`, and `patch` align with OpenCode V2 blind writes (`write.ts:71-87`,
  `file-mutation.ts:62-65`, `edit.ts:149-188`): **no prior `read` is required**, there is no
  session read-identity tracker, and no file tool emits `read_before_write` or `file_changed`.
  (ADR-0006 was superseded by user decision on 2026-12-25 in #15.)
- `write` overwrites current content directly under the path lock, preserving BOM, dominant CRLF,
  mode, and inode. `edit` and `patch` read existing files solely to match `oldString` or derive
  hunks; Run re-reads and re-matches/re-derives under `PathLocks` after the approval wait and
  reports `old_string_not_found`/`old_string_not_unique` or `patch_verification_failed` when the
  latest content no longer matches.
- `read`'s transient `os.SameFile` stat/open race check, when tripped, fails as ordinary
  `read_failed` rather than a separate identity contract.
- `PathLocks` is process-local: external writes by the same user or other tools can still race
  (#21 S12, OpenCode `file-mutation.ts`). Recovery after a blind overwrite relies on the user's
  version control/backups or manual restoration from change records and read-only step
  snapshots — Artemis snapshots are retained for change display/records and do **not** provide
  file revert (#11 removed revert).
- Lossy UTF-8 text decoding (alignment #16, user decision 2026-12-25): `read`, `write`, `edit`,
  and `patch` decode existing non-NUL text lossily (`TextDecoder` U+FFFD replacement). This is
  deliberately lossy and not a safe encoding conversion: the first `write`/`edit`/`patch` that
  produces new bytes writes UTF-8 back and permanently replaces original non-UTF-8 byte
  sequences with U+FFFD. Byte-identical outputs are not rewritten.

### 7.3 Per-path serialization and direct replacement

- `write` and `edit` take a process-local keyed mutex on the canonical path for the whole
  read/check/write transaction. The lock is not held while waiting for a permission decision;
  §4.4 re-validates afterward. `patch` acquires all of its canonical source/destination paths
  through `PathLocks.LockAll` (deduplicated and sorted ascending, released in reverse order) so
  concurrent multi-path patches with opposite hunk orders cannot deadlock.
- Replacement is direct in-place write (ADR-0020, aligned with OpenCode `FileMutation`):
  `Root.OpenFile` opens the target inside `os.Root` without `O_TRUNC`, `fstat` on the opened
  handle verifies a regular file before truncating (directories and non-regular files fail
  untouched), mode is applied on the handle via `Chmod` (never path-based `Root.Chmod`, #21
  WS-3), then `Truncate(0)` and a full write. Inodes and hardlinks are preserved across
  overwrite (changing #21 WS-4's prior rename-breaks-hardlinks note). No temp file, `fsync`, or
  rename is created, so direct writes produce no `.artemis-tmp-*` litter.
- Accepted tradeoff vs the former #21 WS-3 temp+rename path: if the process is SIGKILLed or the
  machine loses power after truncation and before the write completes, the target can contain
  partial bytes (matching OpenCode's direct write). Normal error paths still close and report
  `write_failed`; BOM/CRLF rules, per-path serialization, and `os.Root`
  containment are unchanged.
- There is no startup `.artemis-tmp-*` workspace sweep (the former `SweepTempFiles` WalkDir pass
  was removed along with temp-file creation).
- Diffs for `metadata.files` are computed in-process (bounded line count; beyond the bound the
  patch is omitted with `patchTruncated: true` and only counts are reported).

## 8. Permissions and approval metadata

| Tool | Permit checks (in order) | `always` pattern (#10) |
|---|---|---|
| `read` | `external_directory`? → `read(path)` | exact canonical path |
| `write` | `external_directory`? → `edit(path)` | exact canonical path |
| `edit` | `external_directory`? → `edit(path)` | exact canonical path |
| `glob` | `external_directory`? → `read(searchRoot)` → `glob(pattern)` | pattern check saves `*`; path checks save exact canonical path |
| `grep` | `external_directory`? → `read(searchPath)` → `grep(pattern)` | pattern check saves `*`; path checks save exact canonical path |
| `patch` | stage 1: `external_directory` (deduplicated); stage 2: `edit(path)` per deduplicated canonical target | exact canonical path |
| `mcp_list_resources` | one `mcp_list_resources(server)` per target server (`AskByDefault`) | `<server>` |
| `mcp_read_resource` | `mcp_read_resource(<server>:<uri>)` (`AskByDefault`) | `<server>:*` |
| `shell` | `external_directory` (cwd and `cd` targets) → `shell(command)` per simple command, as separate requests | OpenCode ARITY prefix per command (ADR-0016) |
| `question` | `question(*)` | `*` |

Tool-supplied `permission.asked.metadata`:

- `read`: `{path, kind}`.
- `write` / `edit` / `patch` stage 2: `{files: [FileDiff]}` — the unified-diff preview (bounded, §1.5);
  `patch` also carries `{filepath, diff}` and uses stage-1 metadata `{filepath}` for external asks.
- `glob`: `{root, path?, hidden, limit}`; `grep`: `{root, path?, include?, literal, caseSensitive, limit}`.
- `mcp_list_resources`: `{server}` or `{servers}`; `mcp_read_resource`: `{server, uri}`.
- `shell`: `{program, workdir, shell}` — the raw program text so the approval sheet can show the
  exact command (#15 §5), plus the resolved workdir.
- `question`: `{}`.

A rejection with a message becomes the model-facing failure text (`permission_rejected`,
upstream `Permission.CorrectedError`); a bare rejection interrupts the Step as `aborted` (§1.3,
upstream `Permission.DeclinedError`). A rule denial is model-facing `permission_denied` (upstream
`Permission.BlockedError`); a policy denial is `policy_denied` and never produces a request (#10 §6).
The approval UI is #15/#16's; this section only fixes the payload.

## 9. Protocol, storage, config, and UI amendments

### 9.1 Protocol v1 (#7)

- ID prefixes: add `call_` (tool call) and `qst_` (question request).
- Durable events: `session.tool.called {toolCallID, tool, title?, input, messageID,
  providerCallID?}`, `session.tool.success {toolCallID, tool, content, metadata?, durationMs}`,
  `session.tool.failed {toolCallID, tool, error: {type, message, metadata?}, content?,
  durationMs}`.
- Transient events: `session.tool.progress {toolCallID, tool, messageID?, phase, delta?, metadata?}`,
  `session.job.updated`, `question.asked`, `question.replied`, `question.cancelled`.
  `session.tool.progress` (`EventToolProgress`, version 1) is live-only: published through
  `store.PublishTransient` with no SQLite write, `Seq == 0` on the internal bus, and no
  `durable` field on the SSE `EventEnvelope` (wire shape reuses the generic envelope in
  `api/openapi.yaml`, so no OpenAPI schema change is needed). `phase` is `"output"` when the
  update carries a text `delta` (or when `phase` is omitted for a delta) and `"status"` for
  structured `metadata` updates (shell `shellID`/`status`, subagent `{sessionID, status:
  "running"}` via `SubagentRequest.OnStarted` when the child is admitted and running, MCP start
  status). Tools call `Env.Progress` with phase/delta/metadata; `tool.Runtime.Execute` wraps it
  in a per-call mutex gate that overwrites `toolCallID`/`tool`/`messageID` with the executing
  call's authoritative values, defaults an empty `phase`, and drops updates once the call
  context is cancelled or once `Execute` is returning. Because the gate closes before `Execute`
  returns and `tool.success`/`tool.failed` is persisted afterwards, per-call live broker/SSE
  order is `tool.called` → `session.tool.progress*` → exactly one terminal fact. Each SSE frame
  is bounded to a 32 KiB `delta` per event. Progress is never written to the durable log and
  never replayed on `GET .../log?follow=false` or on reconnect catch-up; `sdk.Client` delivers
  live progress envelopes on `Events` and `SessionLog(..., follow=true)` and `protocol.DecodeEventData`
  decodes `ToolProgressData`. In `clientcore`, the transient reducer applies progress by
  `toolCallID` onto running `ToolCall` parts only: `metadata` keys merge into `call.Metadata`
  and `delta` appends to the trailing text entry in `call.Content` (accumulated live preview
  capped at 256 KiB per call), deduplicated by envelope ID across streams. Progress for an
  unknown call or a call that is no longer `running` (terminal already applied) is ignored, and
  terminal `tool.success`/`tool.failed` replaces `Content` (and `Metadata` when non-empty) as
  before. Unfocused sessions do not project per-call progress.
- Content part: the `tool` part in §1.3 (statuses `streaming|waiting|running|completed|error`).
- Endpoints: `GET /api/v1/sessions/{id}/questions`,
  `POST /api/v1/sessions/{id}/questions/{questionID}/reply`; the existing job list/cancel
  endpoints return the §5.5 fields. Session controls add `POST
  /api/v1/sessions/{id}/background` (§5.5) and directory-aware `POST
  /api/v1/sessions/{id}/move` (`worktreeID` or `directory`, §5.5 move controls).
- Inbox `source` types: add `{type: "job", jobID}` and `{type: "subagent", subagentID}`.
- HTTP error codes: `question_not_pending` (404), `already_replied` (409), `invalid_answers`
  (400). Job endpoints have no count-cap `429 job_limit` (removed in ADR-0040; `job_limit` is
  not produced by the server or shell tool); PTY creation retains `429 pty_limit`.
- Session revert is removed from current capability boundaries: `POST /api/v1/sessions/{id}/revert/stage`,
  `POST /api/v1/sessions/{id}/revert/commit`, and `DELETE /api/v1/sessions/{id}/revert` are not routed,
  and `RevertRequest`/`RevertFile`/`Revert`, the sync `revert` field, the `revert` meta capability, and
  `sdk.Client`/clientkit revert methods are absent. Step snapshot capture, read-only `GET .../changes`,
  and the persistent shadow index remain. Historical `session.revert.committed` and
  `session.revert.cleared` events still decode and project on replay/import/fork; legacy `revert_json`,
  `revert_original` rows, and shadow objects are compatibility data only and never block move,
  compaction, fork, or execution.
- The media `file` content part uses `attachmentID` (the #22 shape), not an inline data URL;
  provider lowering resolves it.

### 9.2 Storage (#11)

- Tool calls are `call_` UUIDv7; the tool-output file key is the call ID
  (`<data>/tool-output/<callID>`).
- Background job output files are `<data>/tool-output/<jobID>.log` (50 MiB cap) and join the
  existing 7-day tool-output sweep; in-memory job metadata and log bytes are not persisted as a
  job table, only the recoverable `background_notifications` completion markers (migration
  `0034`), which are deleted once admitted or when any referenced session is deleted.
- Durable session move controls live in `session_move_controls` (migration `0035`, at most one
  row per session, cascade-deleted with the session, never exported or forked): `{session_id,
  directory, worktree_id, created_ms}`. `POST /api/v1/sessions/{id}/move` (and
  `sdk.Client.MoveSessionTo`) moves an idle session immediately (legacy idle `worktreeID`
  behavior and errors unchanged, including `409 busy` for a projected-busy legacy request), or
  registers a move control for an active session and wakes it. Controls apply only after a
  Step's provider stream and every started tool have joined and `step.ended` is durable (and
  before an empty/recovered execution closes); application commits `session.moved` (when the
  directory changed), worktree binding updates (detached for a plain `directory` move, attached
  for `worktreeID`), a durable user-role location notice `message.created` (`notice:
  "location"`), and control-row deletion in one SQLite transaction — crash-before-commit
  retries after restart, crash-after-commit never repeats. Startup `ResumeSuspended` wakes
  idle unclaimed sessions with leftover controls (claimed or active sessions apply them in
  their actor). A failed apply drops the row and fails the turn with `move_failed` rather than
  retry-looping. Subsequent Steps re-resolve `SystemPrompt` (including `Working directory`),
  `pathjail` (`SessionDir` becomes a new trusted root opened via `os.Root`, `WorkspaceRoot`
  remains), shell default cwd, and snapshots from the new `session.Directory` (each canonical
  session directory maps to its own shadow object store and persistent index scoped to that
  directory relative to its source worktree root). Request errors:
  `400 invalid_move_target` (both `worktreeID` and `directory`), `400 destination_not_found`,
  `400 destination_not_directory`; conflicts: `409 move_conflict` for a second pending control
  request, plus existing `busy`, `workspace_mismatch`, `worktree_in_use`,
  `worktree_not_ready`, `worktree_unavailable`. Legacy `revert_json` records never block a move.
- `read` media creates an `att_` attachment with an `attachment_refs` row owned by the tool-call
  event (#22 §7).
- `tool.success` carries the bounded content (≤50 KiB) or the truncation marker + path; diff
  metadata is capped at 100 KiB.

### 9.3 Config (#13)

- `shell.path` — absolute shell path, **global only**; invalid values fail config load.
- `shell.defaultTimeoutMs` (120000), `shell.maxTimeoutMs` (600000; 0 = no maximum).
- `tools.question.timeoutMs` (0 = no timeout).
- MCP server key `codemode` (from OpenCode config/import) stays parsed and inert: it never
  enables Code Mode or changes direct tool advertising.
- All other numbers in §1.5 are fixed protocol constants, not configuration.

### 9.4 UI (#15/#16, #18)

- Tool cards render the §1.3 part: tool name, `title`, status, input JSON, streamed output
  (ANSI-stripped), result text, and `metadata.files` as a unified inline diff; a job result shows
  a job card that opens the session job list.
- The question sheet is §6.5; add the explicit **Skip** action. The pending chip shows
  `N approvals · M questions`.
- Windows shell: Git Bash is used when present; otherwise a `cmd.exe` program is unanalyzable and
  the call fails with `invalid_command` (ADR-0016). This amends the deferred Windows-shell question
  in #10/#18.

### 9.5 Queue management (2026-12-15)

The composer's queue panel manages the pending inbox items. Every mutation is a durable event;
the edit lock alone is memory-only.

- Durable events: `inbox.removed {itemID, messageID}` (the projection drops the inbox row, the
  message, and the message's attachment references — the inbox row first, because its
  `message_id` cascades), `inbox.edited {itemID, messageID, text, attachments?}` (replaces a
  pending item's content in place), `inbox.promoted {itemID}` (sets `ord` one step before the
  smallest pending order, so the item delivers next), `inbox.reordered {items}` (assigns the
  listed pending items their positions; unnamed items keep their relative order),
  `inbox.paused {reason: stopped|error|manual}` and `inbox.resumed {}` (the session's queue
  pause). Per ZCode alignment (ADR-0045, 2027-01-02), the runtime pauses the queue on a user stop
  (`stopped`) only while **other** `delivery=queue` pending items remain (the interrupted item itself
  is consumed, never reset into the queue), and on turn failure (`error`) only while other pending
  queue items remain besides the item consumed in the failure batch; there is no endpoint to pause
  by hand. Held-queue `choice` sends use `PromptRequest.heldQueueDisposition`
  (`clearQueueAndSend|keepQueueAndSend`) plus optional `expectedHeldQueueItemIds` (`409
  held_queue_changed` on stale confirmation when an explicit disposition is sent; omitted
  disposition defaults to `keepQueueAndSend` so callers never wedge). `clearQueueAndSend` atomically
  withdraws pending queue items and resumes the queue before admitting the new prompt;
  `keepQueueAndSend` keeps old items and `inbox_paused` held while running the new item immediately
  (`Runtime.WakeItem` / `bypassItemID` scoped to that one actor).
- Transient events: `inbox.locked {itemID, editor}` and `inbox.unlocked {itemID}` — the edit
  lock is memory-only and disappears when the server restarts; any client may release it.
- Storage: `inbox_items.ord INTEGER NOT NULL DEFAULT 0` and
  `sessions.inbox_paused / inbox_pause_reason` (migration 0026). Pending reads order by
  `ord, created_ms, id`.
- Endpoints: `DELETE /api/v1/sessions/{id}/inbox/{itemID}` (404 `item_not_found`, 409
  `item_not_pending`), `PATCH …/inbox/{itemID}` (`InboxEditRequest{editor, text, attachments}`,
  409 `edit_not_held`), `POST …/inbox/{itemID}/lock` (`InboxEditLock{editor}`, 409
  `edit_locked`, 429 `edit_lock_busy`), `POST …/inbox/{itemID}/release` (idempotent), `POST
  …/inbox/{itemID}/promote` (202; the running execution closes as `superseded`), `POST
  …/inbox/reorder` (`InboxReorderRequest{items}`), `POST …/inbox/resume` (idempotent).
- The edit lock's atomicity: the ownership check, the durable append, and the lock's release
  run in one broker critical section (`EditAndRelease`), so a release cannot interleave
  between the check and the append, and another editor's lock cannot be taken and then
  mistakenly released.
- UI: the queue panel sits above the composer input (no header, no scroll, one truncated line
  per item plus a comma-joined attachment-filename line, drag reorder, steer/edit/remove
  per row), the paused banner with its resume button (rendered only when at least one pending
  queue item is shown), and the edit flow — lock, load the text
  into the composer ("editing below" placeholder on the row, "being edited in another window
  or device" + release elsewhere), submit replaces in place and frees the lock. Pending
  queue-delivery prompts leave the transcript and render in the panel only; pending steers
  keep rendering in the conversation immediately. Once delivered, a prompt never returns to
  the queue on a user stop: it stays in the transcript with the interrupted turn's forced-open
  `Stopped` header (`已停止`, no duration, also shown when the stopped turn has no assistant
  rows yet). Cancelled tool calls render `stopped` (`已停止`/`Stopped`, muted, not red `Failed`)
  via wire `ToolCallStatus.stopped` (`aborted` or `userStopped` metadata), while user-stopped
  `aborted` tools substitute ZCode's fixed `userStoppedToolResultText` only in model requests.
  User-stopped turns persist a hidden `notice: interrupt` user-role message
  (`[Request interrupted by user]` or `[Request interrupted by user for tool use]`) for model
  context only — never a bubble or turn row, and excluded from title/prompt-recall/compaction
  user-turn boundaries. Sending a new ordinary queue prompt while held (idle + paused + pending
  queue items) opens the shared ZCode confirmation dialog (`composer.queue.sendConfirm.*`:
  `清空队列` / `发送消息`) on both shells. When the projection goes stale, the panel
  withholds its rows like the transcript.

## 10. Divergences and rationale

From **OpenCode V2** (the capability benchmark):

| Topic | V2 | Artemis | Why |
|---|---|---|---|
| Tool invocation mode | Code Mode defaults on for tools (`execute`, catalog search, namespaces, in-code calls); `codemode: false` opts out | **Direct tool calling** for all built-in and MCP tools; no `execute`, JS engine, or namespaces | User decision 2026-12-25: alignment item #13 not adopted. Every model call is a named tool call with ordinary input validation, permission checks, and audit; MCP `codemode` config is inert. Local tools (item #12) and Output Schema / Progress (item #14) do not change this decision |
| Read line prefix | `<n>: ` | same | lean; fewer tokens than `cat -n` |
| Read line clamp | 2 000 chars | same | same limits as #9 |
| Read missing-file hint | similarity suggestions, Unicode alternate | same | real-world macOS/NFD ergonomics |
| Directory read | yes | yes | `glob` covers path-pattern search via bundled `rg --files`; `read` covers directory pages |
| Read lazy `AGENTS.md` injection | on read | aligned with V2: after successful internal read, walk up to Session root exclusive (§2.6) | User decision in alignment #17 (2026-12-25): replaces #9 eager intermediate discovery; root baseline preloaded, nested `AGENTS.md` injected as durable synthetic user message with in-flight claim + active-context metadata dedup, re-injected after compaction |
| Read-before-edit/write | none | none (aligned with V2; ADR-0006 superseded) | User decision #15 (2026-12-25): blind writes like V2; `PathLocks` + locked Run re-match still serialize Artemis mutations, permission checks still gate every call |
| Write path | direct truncate+write | same (aligned ADR-0020; `os.Root` + handle fstat/Chmod/Truncate) | #21 WS-3 fd-relative/handle-only mode safety kept; superseded temp+rename atomicity to avoid temp litter, startup full-tree sweeps, and rename breaking hardlinks |
| Edit matching | exact → typography → line trim | same | model ergonomics without inventing a fuzzy patch |
| Non-UTF-8 file text | lossy UTF-8 decode (`TextDecoder` replacement) + UTF-8 write-back | lossy read + write on `read`/`write`/`edit`/`patch` (aligned; `grep` binary-line handling still via `rg`) | User decision #16 (2026-12-25): full V2 lossy parity. Non-UTF-8 bytes without NUL become U+FFFD (maximal-subpart `TextDecoder` semantics), not encoding conversion. `unsupported_encoding` is removed; NUL-containing files (including typical UTF-16/32) still fail `binary_file` and are never UTF-16-transcoded. Any write/edit/patch that changes the file writes UTF-8 back, irreversibly replacing original invalid bytes with U+FFFD (accepted by user); byte-identical output skips `WriteDirect` |
| Shell timeout | success with timeout flag and retry hint (`shell.ts:198-230`) | same (aligned #18): `Result` success with `timedOut: true` metadata, process group killed, `Command exceeded timeout of <ms> ms. Retry with a larger timeout if the command is expected to take longer.` appended; background timeout settles `StatusCompleted` and marker/inbox state `completed` | User decision #18 (2026-12-25): V2 parity; replaces the former Claude Code parity `shell_timeout` failure |
| Background completion | synthetic inbox item | same | #9 inbox |
| Job output | file-backed | file-backed (aligned ADR-0020; bounded window read from log for `GetJob`/`<tail>`) | removes 1 MiB preallocated ring per job that survived completion in idle sessions |
| Question caps | `questions` non-empty, no question/option count cap (`tool/plugin/question.ts`, `schema/question.ts`) | aligned (#19): non-empty `questions`, no question/option count cap; per-field rune caps (30/2000/60/200), strict fields, 32 KiB input / 8 KiB per answer / 32 KiB answer-total safety caps kept | User decision #19 (2026-12-25): V2 parity removes only the question and option count limits; field-length and byte safety caps and `multiple`/free-text/`(Recommended)` semantics stay |
| Provider wire protocols and transport | V2 `packages/ai` route/provider packages across HTTP, SSE, and WebSocket transports (e.g. Responses WebSocket) | **Three HTTP/SSE wire protocols only**: OpenAI Chat (`openai-chat`), OpenAI Responses (`openai-responses`), Anthropic Messages (`anthropic-messages`); no V2 `packages/ai` Provider package adoption and no provider WebSocket transport | User decision V2 alignment #22 (2026-12-25): confirmed local boundary, independent of #20 and unchanged by #21 |
| Provider-executed / hosted tools | Hosted tools run on the provider (e.g. `web_search`) and return provider-side results | **Client-executed function tools only**: Artemis built-in and MCP tools advertised as `ToolDefinition{Name, Description, InputSchema}`, executed locally through the permission gate | User decision V2 alignment #22 (2026-12-25): tools execute under Artemis's permission gate and event log |
| Provider registration from models.dev | models.dev catalog entries surface as providers with credential or no-auth availability | **Explicit user configuration only** ([ADR-0012](../adr/0012-providers-come-only-from-user-configuration.md)): models.dev is model/pin metadata only; neither a catalog/env or stored credential nor no-auth summons an unconfigured provider (no-auth is an explicit setting on a configured entry) | User re-confirmation V2 alignment #23 (2026-12-25, OpenCode V2 alignment numbering, distinct from GitHub issue #23): status quo kept; independent of #22's three-protocol boundary |
| Provider compaction policy | `settings.compaction: {type: "native"}` branches to `compactNatively`; top-level `compaction: {auto, buffer, keep: {tokens}}` configures text summary | **Text summary only, V2 algorithm** (#20 no native + #21 text alignment): top-level `compaction.auto` (default `true`), `buffer`, `keep.tokens` (default `15000`); 7 headings + Work State subsections with any-heading acceptance and one nudge; `<conversation-checkpoint><summary>…</summary><recent-context>…</recent-context></conversation-checkpoint>` replay; durable `running`/`completed`/`failed` rows, usage/cost, stale-running settlement, per-session locks, durable manual controls at safe Step boundaries. Native declarations never call `/compact` or send `compaction_trigger` | User decisions #20/#21 (2026-12-25): native Provider compaction is deferred; text-summary compaction follows V2 `session/compaction.ts` at `b020f10` |
| Question skip | dismissal with optional message | same (`dismissed`) | avoids deadlocking a run |
| Auto-background on timeout | no (kill) | no (kill) | predictable; no orphaned servers |
| Search execution | bundled `rg` spawn; parallel walker order | bundled `rg` spawn with `--no-config --sort=path` and Go sort | deterministic result prefix and truncation |
| Search permission | `glob`/`grep` on pattern only + external dir | `external_directory`? → `read(searchRoot)` → `glob`/`grep` on pattern | `read` rules on the search root are not bypassed by search tools |
| `patch` advertising | session hook swaps `edit`/`write` out for GPT models and `patch` out for others | `patch` advertised alongside `write`/`edit` for every profile allowed `edit` | no model-ID-based tool swapping hooks |
| `patch` apply | sequential non-atomic writes after lock+prepare | sequential non-atomic apply after locked Run re-derivation; partial failures report `applied` in `Failure.Metadata` | keeps zero writes on stale-hunk revalidation while reporting true partial state on mid-apply failure |
| MCP list tool name / action | `list_mcp_resources` / `opencode_list_mcp_resources` | `mcp_list_resources` (matches `mcp_read_resource`) | consistent Artemis naming with existing resource tools |
| MCP list permission resource | server names in one assert (`save: servers`) | per-server checks on server names with `AskByDefault: true` and `SavedPatterns: [server]` | matches Artemis's ask-by-default MCP posture and per-server rules |
| MCP resource read allowlist | `mcp.readResource` reads any requested URI | concrete listed URI or URI matching an advertised `uriTemplate` | enables expanded-template reads while refusing unadvertised arbitrary URIs |

**Provider protocol, transport, and tool scope (V2 alignment #22) — user-confirmed local boundary.**

User decision #22 (2026-12-25, OpenCode V2 alignment numbering — distinct from GitHub issue
#22 on attachments/MCP below) confirms that Artemis keeps only OpenAI Chat, OpenAI Responses,
and Anthropic Messages over HTTP, and does not extend V2 Provider packages, provider
WebSocket transport, or provider-executed tools:

- **Protocols**: `providerProtocols` in `internal/config/providers.go` and
  `canonicalProtocol` in `internal/provider/registry/registry.go` accept only `openai-chat`
  (aliases `openai`, `chat`), `openai-responses` (`responses`), and `anthropic-messages`
  (`anthropic`); anything else is `provider_unsupported_protocol`. `registry.adapter`
  builds only `internal/provider/wire/{openaichat,openairesponses,anthropicmessages}`.
  All three stream inference over HTTP/SSE via the shared client in `internal/provider/wire`;
  there is no WebSocket model transport. WebSockets in `internal/pty` (PTY attach) and
  `internal/relay` / `protocol/relay` (relay control/tunnel) are client/server transports
  and are outside this decision.
- **Provider packages**: the `packages/ai/...` paths cited in §10 and §11 (including the
  #20 reference-only native route notes) are upstream OpenCode V2 source references read for
  parity analysis, not vendored code, linked dependencies, or an adoption roadmap.
- **No provider-executed / hosted tools**: `provider.ToolDefinition` describes only named
  function tools (`Name`, `Description`, `InputSchema`; `OutputSchema` is internal-only and
  never emitted by the three adapters). Artemis neither advertises hosted/provider-builtin
  tools nor executes provider-side tool items. OpenAI Responses tool advertising emits only
  `{"type": "function", ...}` definitions, and request input lowering replays user/assistant
  text, attachments, reasoning items, and `function_call`/`function_call_output` items only.
  Its stream `applyItem` handles only `function_call`, `reasoning`, and `message`, so other
  output item types (such as `web_search_call` or `type: "compaction"`) never become a
  `ToolCall` or start a local tool execution. Every model tool call Artemis acts on is a
  built-in or MCP tool run locally through the permission gate.
- **Schema-only WebSocket hooks**: `SessionWebSocketHandshake`/`Send`/`Receive`
  (`experimental.ws.*` in `internal/hook`) exist solely for OpenCode plugin-hook schema
  parity (ADR-0017). Nothing in the runtime triggers them, and #22 rules out a provider
  WebSocket transport as their execution point.
- **Independence from #20 and #21**: #20 (deferring Provider native compaction) and #22
  (wire protocol / transport / tool-execution boundary) are separate user decisions.
  #20 alone is the compaction-routing decision (never choose native compaction from
  config); #22 fixes the three-protocol HTTP and client-executed tool boundary regardless
  of compaction policy and also leaves no room for `/compact` side routes or WebSocket
  transports. #21 aligned only the text-summary compaction algorithm, hooks, and replay;
  it calls `Provider.Stream` on the same three HTTP adapters and does not expand Provider
  scope.

**Provider native compaction (#20) — decision and verified config behavior.**

Artemis compacts only via a model-generated text summary (`internal/agent/compaction.go`
`runCompaction` → `compaction_summary.go` `deliverSummary` → `streamSummary` →
`Provider.Stream` on the ordinary inference endpoint). Neither `config.Settings`/`config.Provider` nor `provider.RequestOptions`
nor the wire adapters carry a compaction policy. Native declarations therefore cannot select
Provider native compaction, `/compact` calls, `compaction_trigger` items, or opaque native
context replay (`openairesponses` ignores `type: "compaction"` output items when rebuilding
provider messages). What each configuration location actually does today:

- Top-level `"compaction"`: in `normalizeKey` for typed policy `auto` (boolean),
  `buffer` (non-negative integer tokens kept free), and `keep.tokens` (non-negative
  integer tokens kept verbatim in serialized recent), recursively merged across
  config layers including project config (ADR-0002 scope rules unchanged). Native
  routing keys such as `compaction.type` are dropped with `config_unknown_key` and
  never select native compaction. Default policy: `auto=true`, `keep.tokens=15000`;
  default ceiling = `window - max(floor(window*0.1), window >= 32000 ? 16000 : 0)`.
  Unknown context window (`<= 0`) never auto-compacts (only overflow can trigger);
  `auto=false` disables both auto and overflow compaction while manual still runs.
- Provider-level `providers.<id>.settings` (including `settings.compaction`) or
  `providers.<id>.compaction`: `decodeProviders` ignores these keys. They do not enter typed
  `Provider`, `Provider.Body`, or any request body, and they produce **no dedicated config
  diagnostic** — silence here means "ignored", never "native compaction enabled". A raw
  `body` overlay (`providers.<id>.body`, model `body`, variant `settings.body`) is only a
  verbatim JSON merge onto the ordinary inference request body; putting compaction-related
  fields there still does not give Artemis native compaction or opaque checkpoint replay.
- Model-level `providers.<id>.models.<model>.compaction` or `.settings` (V2's
  `settings.compaction` nesting): neither key is in `mergeConfigModel`'s allowlist, so catalog
  merge emits a `model_config_invalid` diagnostic (`GET /models` diagnostics,
  `unknown model setting ...`) and skips the key. Note that `catalog.Service.Lookup` and
  `Resolve` discard merge diagnostics: a turn or `Compact` still resolves the base model and
  runs text-summary compaction rather than failing closed. Users must not read that success
  as native support.
- Variant-level `variants[].settings.compaction`: `catalog.ParseSettings` rejects `compaction`
  as an unknown variant setting (`model_variant_invalid` diagnostic) and drops that variant.

**V2 text-summary mapping (#21, `b020f10` `session/compaction.ts`):**

- `estimatePrompt` / `estimateContext` (lines 856-885): newest assistant usage with matching
  `providerID`/`modelID` and input+cache > 0 is the measured anchor (`input + cache.read +
  cache.write + output + reasoning`); its own assistant output is not re-estimated, while its
  local tool results and later messages plus image (`1500`) / PDF (`2000`) parts are estimated.
  Only with no anchor are `system` and `tools` included in the estimate. `outputLimit`
  (`model-request.ts:88-98`) leaves `15%` margin on estimated input (`ESTIMATE_ERROR = 0.15`).
- `splitConversation` / `recentStart` / `messageToText` (lines 690-808): serializes recent text,
  always keeps the newest text entry within `keep`, prefers a real user boundary, and keeps
  prior recent when needed. Tool results truncate at 1,250 code points with `\n[truncated]`;
  tool media is described as `[Attached mime: name]` without base64. Pending (not yet delivered)
  inbox prompt messages stay outside the snapshot's contiguous covered prefix and replay after
  the checkpoint, so Artemis's admission-time `message.created` never double-delivers a prompt.
- `buildPrompt(update, legacy)`, `SUMMARY_RULES`, `NUDGE` (lines 101-176, 257-295): `prompt` is
  appended as a trailing user message **after** `session.compaction` and `model.request` hooks
  see the history request. Any exact line from `SUMMARY_TEMPLATE` starting with `##` (including
  `### Completed`/`Active`/`Blocked`) satisfies the template; otherwise one user nudge follows.
  Hook-supplied `result.summary` bypasses model calls and template checking, and is still
  recorded with `recent` and any supplied token usage.
- `deliver` / `flattenAndDropOldest` / `stream` (lines 369-553): ordinary provider errors use
  Artemis's `MaxRetries` and `session.retry` hook policy. Summary-request context overflow or
  text-request payload-too-large shrinks the target to 70%, 50%, then 35% of the first rejected
  request's estimate (initial overflow compaction budget is also `min(cap, 0.7 * estimate)`);
  payload-too-large on the unchanged request switches to flattened text once without counting
  a shrink rejection. Flattening drops whole exchanges oldest-first and never drops the newest
  group (when none fit, it falls back or fails rather than silently losing the latest exchange).
  Summary finish `length` (`compaction.failed`, non-retry) and `content-filter`/`content_filter`
  (`provider.content-filter`, non-retry) fail; `unknown`/`error` finish and incomplete streams
  go through the ordinary provider retry policy. Each model call's usage/cost is accumulated
  into the compaction row even when the compaction ultimately fails.
- Lifecycle and manual controls (`schema/session-message.ts:238-281`, `runner/llm.ts:88-160,
  299-327`): `session.compaction.started` opens a `running` row whose `start_seq` is its event
  sequence; `session.compacted` completes it (`completed`, summary, recent, model, usage/cost);
  `session.compaction.failed` marks `failed` with error code/message and accumulated usage.
  `session_compaction_controls` rows coalesce per session (`pending` → `running` → terminal).
  Idle manual controls execute before an execution claim is opened and write no execution rows
  when nothing else is runnable. Active manual controls execute at safe boundaries (no open
  step, all tools joined). `Recover` marks every `running` compaction `failed`
  (`compaction.interrupted`) and fails its control, and `ResumeSuspended` wakes only `pending`
  controls, so a crash never repeats a started compaction. Per-session mutexes (`compactLocks`)
  serialize one session's compactions while allowing different sessions to compact concurrently.

**Reference-only upstream native routes (not implemented in Artemis, #20 not adopted).**
In OpenCode V2 (`b020f1018b`), `settings.compaction.type === "native"` selects
`compactNatively` (`packages/core/src/session/compaction.ts`), which prefers the route's
`compact.trigger` when present and otherwise its `compact.endpoint` (and `model-resolver.ts`
rejects a native policy up front only when neither exists). The Responses-family upstream
wiring is recorded here solely as reference for a possible future decision:

- **OpenAI Responses**: both `endpoint` (`POST <base>/compact` returning replacement items
  including an encrypted `type: "compaction"` item) and `trigger` (ordinary `/responses`
  stream with `input` plus `{type: "compaction_trigger"}`, whose encrypted checkpoint upstream
  keeps together with retained recent user messages). `packages/ai/src/protocols/openai-responses.ts:325-329`.
- **Azure Responses**: `compact` narrowed to `{ endpoint }` only (`/compact`, no trigger).
  `packages/ai/src/providers/azure.ts:40-42`.
- **xAI Responses**: `compact` with `endpoint` only (`XAIResponses.compact` → `/compact`).
  `packages/ai/src/providers/xai.ts:36-38`, `packages/ai/src/protocols/xai-responses.ts:97`.
- **Cloudflare Responses (AI Gateway)**: `cloudflare-ai-gateway` `responsesRoute` is derived
  via `OpenAIResponses.route.with({...})` without overriding `compact`, so route `.with`
  preserves OpenAI's `compact` operations (`endpoint` and `trigger`); its baseURL/passthrough
  endpoint shape differs per gateway configuration.
  `packages/ai/src/providers/cloudflare-ai-gateway.ts:63-67`,
  `packages/ai/src/route/client.ts:394-399`.

From **Claude Code**:

- Adopted: exact-match edit with uniqueness and `replace_all`,
  120 s default / 600 s max shell timeout, signal as failure
  (Claude Code's timeout-as-failure was dropped in #18 for V2 timeout-as-completed parity;
  Claude Code's read-before-edit/write was formerly adopted and dropped in #15 for V2 parity;
  Claude Code's UTF-8-only file-tool refusal was likewise dropped in #16 for V2 lossy parity;
  Claude Code's question/option count limits of 1–4 questions and up to 4 options were dropped
  in #19 for V2 count parity),
  `background` with a completion notification, free-text/"Other" and `(Recommended)` conventions.
- Not adopted: absolute-path requirement (Artemis accepts session-relative paths), `cat -n`
  prefixes, 25k-token read paging (Artemis pages by lines/bytes), auto-move-to-background on
  timeout, a separate `BashOutput`/`Monitor` tool (the job inbox item replaces them), and
  per-command descriptions (the command is its own label).

## 11. Evidence

- OpenCode V2 checkout at `/Users/ijkzen/Projects/FRONT-Project/opencode` (`v2`,
  `b020f1018b`): `packages/core/src/tool/plugin/{read,write,edit,shell,question,subagent}.ts`,
  `packages/core/src/session/{subagent-job,subagent-completion}.ts`,
  `tool/read-filesystem.ts`, `tool-output.ts`, `file-mutation.ts`, `shell/result.ts`, `job.ts`,
  `packages/schema/src/{tool,question,session-message}.ts`.
- OpenCode V2 search/patch/MCP-resource additions (checkout `b020f1018b`): `packages/core/src/tool/plugin/{glob,grep,patch,mcp-resource}.ts`,
  `packages/core/src/tool/patch.txt`, `packages/core/src/{ripgrep.ts,file-access.ts,filesystem.ts}`,
  `packages/core/src/mcp/{index.ts,client.ts}`, and `packages/util/src/patch.ts`.
- Alignment #17 lazy `AGENTS.md` checks (2026-12-25, checkout `b020f1018b`): `packages/core/src/tool/plugin/read.ts:82-102`
  (post-read discovery for non-external targets from file dirname or listed directory up to
  Location root exclusive, root `dirname` filter, errors caught) and
  `packages/core/src/session/instructions.ts:35-112` (per-session/path in-flight claim released
  on settle, `store.context` active-history metadata ledger `{instruction:{paths}}`,
  `Instructions from:` text, `Loaded <relative>` description, no inbox/wake via direct synthetic
  publish). Artemis adapts the model-context ledger to its `ListMessages`/latest-compaction
  window, bounds walks to `session.Directory`, and keeps its 8 KiB per-file budget, untrusted
  nonce wrapper, and `pathjail`/`SensitivePath` rules.
- ADR-0020 storage alignment checks (2026-12-24) additionally read OpenCode checkout files:
  `packages/core/src/environment/local.ts` (`fs.mkdir` + `fs.writeFile` direct write),
  `packages/core/src/environment/exec-defaults.ts` (`cat >` direct redirect write),
  `packages/core/src/tool/plugin/write.ts`, `edit.ts` (both route through `FileMutation`), and
  `job.ts` (`COMPLETED_LIMIT = 25`, consumed-only eviction nuance noted in ADR-0020).
- Claude Code tools reference: <https://code.claude.com/docs/en/tools-reference> (Read/Write/Edit/
  Bash/AskUserQuestion behavior, timeout and background rules; its read-before-edit rule is no longer adopted); tool schema
  descriptions from the public tools reference and the extracted-schema write-ups.
- Gemini CLI file-system and shell tool reference: <https://geminicli.com/docs/tools/file-system/>,
  <https://geminicli.com/docs/tools/shell/> (read_file offset/limit, replace with
  `old_string`/`new_string`/`allow_multiple`, approval-gated writes).
- Alignment #16 lossy UTF-8 checks (2026-12-25, checkout `b020f1018b`): `packages/core/src/tool/read-filesystem.ts`
  (NUL check `bytes.includes(0)` → `BinaryFileError`; `new TextDecoder().decode(bytes)` non-fatal
  replacement in both non-paged and paged paths, no encoding-error refusal), `file-mutation.ts`
  (`readText` → `Bom.decodeBytes`; `writeTextPreservingBom` → `TextEncoder` UTF-8 write-back),
  `environment/local.ts` (raw `fs.readFile` / positional `handle.read` bytes; wrong-kind checks on
  non-regular/non-directory), and `packages/util/src/bom.ts` (`new TextDecoder("utf-8", {ignoreBOM: true})`
  + leading U+FEFF split). Artemis intentionally differs from upstream V2 on binary refusal
  (upstream `read-filesystem`/`Bom.decodeBytes` do not refuse NUL in `edit`/`write`; Artemis keeps
  `binary_file` on NUL per user decision).
- Alignment #20 Provider native compaction checks (2026-12-25, checkout `b020f1018b`, read-only
  reference — not adopted): `packages/schema/src/provider.ts:35-55` (`Compaction` union
  `{type:"summary"|"native"}`, `Provider.Settings.compaction`), `packages/schema/src/model.ts:59-65`
  (`Model.Settings.compaction`), `packages/core/src/model-resolver.ts:121-122,182-192,391`
  (model overrides provider policy; `UnsupportedCompactionError` only when native route lacks
  both `compact.trigger` and `compact.endpoint`), `packages/core/src/session/compaction.ts:215-218,309-355`
  (`compactNatively` trigger vs endpoint selection and `providerContext` replacement window),
  `packages/ai/src/protocols/utils/responses-compaction.ts:86-110` (`/compact` URL derivation),
  `packages/ai/src/protocols/openai-responses.ts:225-245,325-329` (`compaction_trigger` item and
  dual `endpoint`/`trigger` route), `packages/ai/src/providers/azure.ts:40-42`,
  `packages/ai/src/providers/xai.ts:36-38`, `packages/ai/src/protocols/xai-responses.ts:97`,
  `packages/ai/src/providers/cloudflare-ai-gateway.ts:63-67`, `packages/ai/src/route/client.ts:394-399`.
  Artemis side checked: `internal/config/{jsonc.go,normalize.go,decode.go,config.go}`,
  `internal/catalog/{merge.go,variant.go,resolve.go}`,
  `internal/provider/registry/registry.go`, `internal/provider/wire/openairesponses/{responses.go,stream.go}`,
  and `internal/agent/{compaction.go,compaction_summary.go}`. Behavior pinned by
  `TestNativeCompactionConfigKeysAreNotTypedSettings` (config),
  `TestNativeCompactionModelSettingsAreRejected` (catalog), and
  `TestNativeCompactionDeclarationsStillUseTextSummary` (config → catalog → registry → real
  OpenAI Responses HTTP stream → manual compaction + next turn).
- V2 alignment #22 Provider boundary checks (2026-12-25, Artemis tree at `f03f91e`; user
  decision recorded, not an upstream parity port): `internal/config/providers.go`
  (`providerProtocols`), `internal/provider/provider.go` (`Protocol`, `ToolDefinition`,
  `RequestOptions`), `internal/provider/registry/registry.go` (`adapter`, `canonicalProtocol`),
  `internal/provider/wire/wire.go` (shared HTTP/SSE client),
  `internal/provider/wire/openairesponses/{responses.go,stream.go}` (`type: "function"` tools;
  `applyItem` handles `function_call`/`reasoning`/`message` only),
  `internal/hook/{session.go,registry.go}` (schema-only
  `experimental.ws.*` hooks with no runtime trigger). Upstream V2 WebSocket transport and
  hosted-tool surfaces in `packages/ai` / `packages/core` remain outside the local boundary.
- #8 (jobs, process groups), #9 (loop, streaming, truncation), #10 (permissions, scanner),
  #11 (storage, projection), #21 (jail, TOCTOU, child env), #22 (attachments, `rg` — GitHub
  issue #22, unrelated to V2 alignment #22 above).
