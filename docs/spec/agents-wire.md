# Agents wire

The Agents settings page reads the workspace's resolved agent profiles and
manages the user agent files. The wire contract lives in `api/openapi.yaml`
under `/api/v1/workspaces/{id}/agents`; this note records the semantics the
schema cannot.

## The listing

`GET /api/v1/workspaces/{id}/agents` returns every profile the turn's context
snapshot resolves through, merged by ID in the loader's order: the built-in
profiles, then the definition files, then the inline configuration agents.
Each entry carries its `scope` (`global` / `project`), `source` (`builtin` /
`file` / `config`), `path` for file profiles, and `enabled`.

- Hidden maintenance profiles (`compaction`, `title`) are never listed.
- A profile the global configuration's `disabled` list removes is still
  listed with `enabled: false`: the page shows it and offers to re-enable.
  The listing re-reads such files directly, because the disabled list removes
  them before the merge.
- A definition file that fails to load is dropped with a diagnostic, as the
  commands and skills listings are.

## The writable surface

With no `root` query parameter, only a **global definition file** is writable
for update/delete: a profile whose source is `file` and scope is `global`,
living in `<ConfigHome>/agents`. When `root` names one of the workspace's
canonical project roots (otherwise `400 invalid_root`), project Markdown
files directly inside `<root>/.artemis/agents` are also writable for update
and delete, and project file profiles in that root may be toggled via the
global `disabled` list (`PATCH` `enabled`); `model`/`thoughtLevel` overrides on
`PATCH` remain refused for definition files. A built-in or an inline
configuration agent is refused for file writes with `409 config_conflict`; an
unknown ID is `404 agent_not_found`. Every write resolves the ID through the
config resolution for `root` (`GET` listing, `PATCH`, `PUT`, `DELETE` all
accept optional `root`) and uses the file path it discovered — no path is
ever built from request input.

`POST /agents` accepts optional `scope` (`global` default, or `project`) and
optional `root` query parameter: `scope: "project"` requires a non-empty
`selectedRoot` (one of the workspace roots, or `400 invalid_root`) and writes
`<selectedRoot>/.artemis/agents/<name>.md` with `scope: project` in the
response; otherwise it writes `<ConfigHome>/agents` as before. Settings pages
show a folder selector when a project has multiple roots (ADR-0043).

On session turns, subagent profiles also come from the session's additional
directories (`additionalDirectories`): their top-level `.artemis/agents`
files are loaded with `ScopeProject` tighten-only constraints and IDs prefixed
`<namespace>/<id>` (`namespace` = token-safe root basename). They appear under
those namespaced IDs in `task` tool descriptions, permission pre-checks, and
subagent start (all resolved against the calling session ID), and slash
`/command` tokens allow `/` inside namespaced IDs.

- `POST /agents` renders and parses back the file before writing it
  (`definition.RenderAgentMarkdown` + `ValidateDefinition`), then writes
  atomically. A name colliding case-insensitively with an existing profile or
  reserved by a built-in is `409`.
- `PUT /agents/{agent}` rewrites the file. Fields the request does not edit —
  permission rules, hidden, denied tools — are carried over from the file
  being replaced; a legacy `steps` key is dropped. A rename moves the file
  and migrates the profile's `disabled` entry, because the state is keyed by
  ID.
- `PATCH /agents/{agent}` splices the global configuration's `disabled`
  array (`config.Manager.SetAgentDisabled`). The list is monotonic across
  layers: a project-disabled profile cannot be lifted from here.
- `DELETE /agents/{agent}` removes the file and its `disabled` entry.

After any write, the config manager republishes `config.updated`, and the
next step resolves and pins the new revision (each step re-resolves context;
retries within a step keep that step's selection).
Open Agents/Commands/Skills settings lists on both shells also refetch
silently through a single-flight gate when `ConfigStamp` advances on
`config.updated` (and on feed reconnect), without touching open form drafts
(ADR-0026).

## The file format

A user agent file is the loader's agent Markdown: YAML frontmatter with
`name`, `description` (both required), `model`, `thoughtLevel`, `mode` (`primary` /
`subagent` / `all`), `hidden`, `tools`, and `permission`, with the prompt as
the body. The file name and ID lowercase the name, so two spellings are one
profile. The renderer writes the tools section as a list while only the
allowlist is set, and as a name-to-flag map once a deny entry exists — the
map form is the only one that carries both.

## Model and thought-level pair contract

`model` (`provider/model`) and `thoughtLevel` (a reasoning variant ID offered by
that exact model, empty for the model's default variant) form **one coupled
pair**, never two independent channels:

- The effective pair always travels as one model reference
  `provider/model` or `provider/model#<thoughtLevel>` and resolves through the
  catalog's own model variant (`model.Variant`, protocol-validated
  `variant.Settings`). Profile `thoughtLevel` is never applied as a separate
  `RequestOptions.ReasoningEffort` override on top of another variant.
- `thoughtLevel` must belong to `model`'s `variants`: patch and write requests
  reject an unsupported pair with `400 model_variant_unavailable` (or
  `400 model_unavailable`), and `model: ""` always clears `thoughtLevel` too.
- **Session turns (`contextsnapshot`)**: with no command model override and
  `req.AgentID` empty, the candidate order is `session.model` (the session's
  own pair: a manual selection, the project pair seeded at creation, or a child
  pin) first, then the profile default pair `agent.ModelReference()`, then
  config `model` (`settings.model`), then the newest available text+tools
  catalog model. A session whose `session.model` is non-empty uses that pair's
  variant alone — the profile's `thoughtLevel` is not mixed in. Auxiliary
  profiles resolved via `req.AgentID` (for example `title`) take the profile
  default pair before the session pair.
- **Project last manual pair (`Workspace.model`)**: the server stores the
  project's most recent manual model + thought-level pair outside the session
  event log (`workspaces.model`, migration `0037`). It is written by
  `PUT /api/v1/workspaces/{id}/model` (also covers draft picks before a session
  exists) and by `PATCH /api/v1/sessions/{id}` with a non-empty `model` on a
  non-override session. Both publish `workspace.updated` carrying the updated
  `Workspace` so all attached clients see it. `POST /api/v1/sessions` seeds the
  new session's `session.model` from `Workspace.model` once at creation when
  non-empty; **existing sessions are never modified** by later manual picks or
  by profile override changes. Manual selection is always validated by
  `catalog.Lookup`, including that the variant belongs to the model.
- **Composer chip display (`GET /api/v1/workspaces/{id}/resolved-model`)**: for a
  session whose `session.model` is empty, or a draft whose `draft.model` and
  project pair are both empty, the chip displays the server's resolved model
  pair from `contextsnapshot.Manager.EffectiveModel`, which runs the exact
  `modelRequestFor` + `ModelResolver` pipeline used by `Resolve` (including
  catalog `SortModels` `ReleaseDate`/reference ordering and the
  `SupportsTextAndTools` filter). When resolution reaches that pure catalog
  fallback (all four reference inputs empty on a non-auxiliary turn), the pair
  selects the fallback model's **highest reasoning variant** (`#max`/`#high`/
  `ultra` by effort rank, largest `thinkingBudgetTokens` for budget models, or
  `thinking` for toggle-only models; bare reference when the model has no
  reasoning variants). Explicit bare model picks and slider default level do
  not hit the fallback and keep the model's default variant, and auxiliary
  profiles (`req.AgentID` such as `title`) never set this preference. Explicit `session.model` values, explicit
  draft picks, and non-empty project pairs are shown verbatim as they are
  stored/seeded. The client never substitutes its local cross-workspace recent
  list into fallback display and fetches this resolution off the UI thread
  keyed by workspace/session/agent, config revision, and model-catalog
  generation.
- **No composer agent picker; Build default**: neither shell's composer shows
  an agent dropdown or a current-agent indicator — the action row's left side
  holds only the attach button. A new session (and every draft) runs `build`
  (`session.AgentID` is `build` at creation and `sendDraft` never PATCHes an
  agent override); the configured `defaultAgent` setting is ignored by
  `contextsnapshot`. The slash panel has no Agents section (`SlashKindAgent`
  removed; only Commands and Skills remain), so subagent profiles are never
  offered as main-agent picks there either. If a stored `session.agent` names a
  profile that no longer exists (for example a historical `"plan"` session after
  plan mode was removed), `selectAgent` falls back to `build` with a
  `config_definition_invalid` warning diagnostic rather than failing the turn.

## Built-in tool and permission sets and prompts

Artemis has no built-in `plan` profile, no plan mode, and no `summary` or
`generate` profile (`plan` and `summary` are not reserved names, so users may
still define custom profiles with those IDs). Non-hidden built-ins are `build`,
`general`, and `explore`; hidden maintenance built-ins are `compaction` and
`title`. Because `Tools` is an explicit allowlist when non-nil, `Tools` and
permission rules must both allow a tool for it to be advertised and executable.

System prompts follow OpenCode v1.19.4 V1 (`packages/opencode/src/agent/agent.ts`
and its prompt files) with OpenCode-only passages omitted where noted:

- `build` and `general` share one `defaultSystemPrompt` constant — OpenCode's
  `session/prompt/default.txt` with only `opencode` renamed to `Artemis` and
  OpenCode-only blocks omitted (help/feedback docs block, WebFetch docs-lookup
  rule, `ls tool` watch-files example, and `<system-reminder>` note line).
  `general` has no custom subagent paragraph; OpenCode v1.19.4's `general` and
  `plan` likewise fall back to the model's default prompt.
- `explore` uses `agent/prompt/explore.txt` verbatim (including `- Use Bash for
  file operations like copying, moving, or listing directory contents`).
- Hidden `compaction` uses `agent/prompt/compaction.txt` verbatim. Compaction
  requests send **only** this resolved profile prompt as `System` (never the
  running session's `build` prefix and without `<env>`, instruction files, MCP,
  or skills). Summary instructions stay in `buildSummaryPrompt` appended as the
  trailing user message, and the summarized history messages are unchanged.
- Hidden `title` uses `agent/prompt/title.txt` verbatim. Title requests send
  **only** this resolved profile prompt as `System` (no `<env>`/instructions/MCP/
  skills); the user message stays the first user prompt text and title
  normalization/truncation is unchanged.
- Normal turns of `build`, `general`, and `explore` assemble the outer prefix in
  OpenCode's order — `agent.Prompt`, `<env>` environment block, global/workspace/
  configured `Instructions from: ...` blocks, MCP guidance, permitted skills —
  joined by single `\n` without outer markdown headers.

Built-in tool and permission rules (permission actions use canonical `bash` and
`task` names):

- `build` (`primary`): `question *` allowed; every tool is advertised (except
  `CronPauseSelf` outside automation turns).
- `general` (`subagent`): profile rules `question *` deny and `task *` deny, so
  both tools are omitted from advertised tools and denied at execution; other
  tools follow the base policy.
- `explore` (`subagent`): `Tools` allowlist `read, grep, glob, bash` and profile
  rules in order: `* *` deny, `grep`/`glob`/`bash` `*` allow, `read` `*` allow,
  `read` env rules (`*.env` and `*.env.*` ask, `*.env.example` allow — re-asserted
  at the agent layer after `read * allow`), `task *` deny, then
  `external_directory *` ask. Consequently `read`, `grep`, `glob`, and `bash` are
  advertised and executable; `edit`, `write`, `patch`, `skill`, `todo`,
  `question`, `task`, and Cron tools are neither advertised nor executable.
  Artemis has no `list`/`webfetch`/`websearch` tools, so those names do not appear
  as dead allowlist or permission-rule entries.

## Settings page grouping and effective tool display

- `AgentDefinition` carries the profile's raw configured `tools` (allowlist;
  absent = every tool) and `denyTools`, **plus** the runtime-derived summary:
  - `effectiveTools`: the exact tool names a normal (non-automation) turn of
    this profile advertises to the model, computed by filtering the
    workspace's tool inventory (`Runtime.AdvertisedToolNames`, sharing the
    request path's tool filter) with `agent.Tools` and `contextsnapshot`'s
    derived `denyTools` (`DenyTools` plus `WhollyDenied` permission actions).
    Sent as `[]` (never `null`) when no tools are advertised.
  - `allTools`: true iff `effectiveTools` contains every tool a no-filter
    profile would advertise in that workspace (MCP tools included in both).
  - `toolAccess`: per-advertised built-in tool summary from the same
    permission evaluator: `allow`, `ask`, or `partial` (general resource
    denied while narrower resources allow, e.g. Plan's `edit` family).
- Both shells group the page by usage, not by source: **Primary agents**
  (`mode` `primary` or `all`, and empty mode treated per OpenCode V2 selector
  semantics) and **Subagents** (`mode` `subagent` or `all`), matching OpenCode
  V2's `mode !== "subagent"` main-selector filter and `mode !== "primary"`
  subagent-candidate filter (so `all` appears in both groups). Source
  (`Built-in` / `User` / `Project` / `from config`) is shown as a per-row
  badge. Each group header carries a short hint explaining when that kind of
  agent runs (main conversation vs `subagent` tool delegation); create and
  refresh actions live in the page's top bar so they exist even when a group
  is empty.
- Above both groups sits the session-defaults card — it now carries only
  **Default model**, the same model + thought-level picker as the agent form,
  with an automatic (unset) row. It is a selector, never text input; each
  choice is one `PATCH /api/v1/config` on the global scope (`model` as
  `provider/model[#level]`, empty meaning unset), shown at once and resynced
  by the read the completed write orders — so a refused write rolls the
  control back as the card's error. The card also refetches when the feed's
  `config.updated` revision moves past the one it shows (another client's
  edit), at most one read at a time. **Default agent has been removed from
  both shells' settings pages, settings search, and runtime resolution:**
  the `defaultAgent` config key and `PATCH` field remain parseable for
  compatibility with existing config files and external API callers, but
  `contextsnapshot.selectAgent` and both clients ignore it (empty session or
  draft agent always resolves to `build`).
- The tools count badge (`All tools` iff `allTools`, `No tools` when
  `effectiveTools` is empty, otherwise `{count, plural, one {# tool} other {# tools}}`)
  is a `CollapsibleBase` disclosure trigger. Clicking it expands a borderless
  flow-wrap (`Row.Wrap().Gap(8)`) of compact tag chips — no outer box (no card
  nested in a card, SHP-01 background contrast over border): each chip is a
  fixed-height 24 tag at Radius 4 with `SurfaceHover` fill and `Padding(0, 8)`,
  holding its tool name in `Font("monospace")` 12pt `Text` plus, inside the same
  chip, an inline `· ask` / `· 询问` or `· limited` / `· 受限` suffix from
  `toolAccess` (`TextMuted`, 11pt desktop / 12pt mobile). Both expansion and
  collapse animate height and clipping through `CollapsibleParts.Progress`
  and `Panel` (200ms); clicking again collapses and unbuilds the chips. Each row's interactive controls
  (tools disclosure, enable switch, edit, delete, model picker) carry unique
  accessible names scoped by agent and group so no duplicate-name audit waiver
  is needed.

Artemis does not implement a step budget. A legacy `steps` key in an agent
definition file (frontmatter or JSONC) or inline `agents.<id>.steps` config
entry is ignored without dropping the agent or config; loading emits a
`config_unknown_key` warning diagnostic at `agents.<id>.steps`, and file
rewrites never write `steps`.

## Subagent tool profile selection

The model-facing `subagent` tool resolves `input.agent` against the same
resolved workspace profile set this listing uses (built-ins, enabled definition
files, then enabled inline `agents` config; entries removed by `disabled` are
absent). Its full contract is in [core-tools §1.6](core-tools.md#16-subagent-delegation):

- Only profiles with `mode` `subagent` or `all` and `hidden: false` may run as a
  subagent. `mode: primary` (`build`, custom primary) and hidden profiles
  are rejected before permission authorization; unknown or disabled IDs are
  `unknown_agent`.
- The permission check is action `subagent` with resource **the selected profile
  ID**, evaluated with the calling profile's `AgentRules`. The child session's
  `agentID` is the selected profile ID, and each child turn resolves that
  profile's prompt, tools, agent permission rules, and model — never the parent
  profile by inheritance and never a copy of the parent's messages.
- `sessionID` continues only a **direct child** of the calling session and keeps
  its message history; the profile may be switched on continuation. Explicit
  `model` (validated for provider/model availability and variant) wins as one
  model+level pair; otherwise a profile with `model` set contributes its pair
  `model` + `#thoughtLevel` on create/switch, and an unmodelled profile
  (`model` empty, inheriting) falls back on create to the parent session's
  pair (`session.model`, or the variant-qualified `ModelForSession` pair).
  Unchanged child pins are kept on continuation of the same profile.
- Requests that advertise `subagent` carry a dynamic `Available subagents:` list
  sorted by ID containing non-primary, non-hidden profiles not denied by
  `subagent` rules for the calling agent.
