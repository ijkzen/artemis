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

- Hidden maintenance profiles (`compaction`, `title`, `summary`) are never
  listed.
- A profile the global configuration's `disabled` list removes is still
  listed with `enabled: false`: the page shows it and offers to re-enable.
  The listing re-reads such files directly, because the disabled list removes
  them before the merge.
- A definition file that fails to load is dropped with a diagnostic, as the
  commands and skills listings are.

## The writable surface

Only a **global definition file** is writable: a profile whose source is
`file` and scope is `global`, living in `<ConfigHome>/agents`. A built-in, a
project file, or an inline configuration agent is refused with
`409 config_conflict`; an unknown ID is `404 agent_not_found`. Every write
resolves the ID through the config resolution and uses the file path it
discovered — no path is ever built from request input.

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
- **No composer agent picker; Build default; `/plan` and `/build` commands**:
  neither shell's composer shows an agent dropdown or a current-agent
  indicator — the action row's left side holds only the attach button. A new
  session (and an unpicked draft) defaults to `build` (`session.AgentID` is
  `build` at creation); explicit agent picks happen through the client-local
  `/plan` and `/build` slash commands in the `/` panel's Commands section,
  which switch the draft's pending agent or PATCH the open session's `agent`.
  Following OpenCode's `switchAgent` contract, `/plan` sticks to the session
  across turns until `/build` (or a new session, which starts on Build);
  sending the command itself never posts a prompt. The slash panel has no
  Agents section (`SlashKindAgent` removed; only Commands and Skills remain),
  so subagent profiles are never offered as main-agent picks there either.

## Built-in tool and permission sets (OpenCode V2 alignment)

Built-in profiles mirror OpenCode V2's `agent.ts` / `plan.ts` permission rules
(mapped onto Artemis's tool inventory and permission actions; Artemis has no
`webfetch`/`websearch` tool, so `explore`'s allowlist names them for
compatibility but only `read`, `grep`, `glob` are advertised today):

- `build` (`primary`): no deny rules; `question *` allowed; every tool is
  advertised (except `CronPauseSelf` outside automation turns).
- `plan` (`primary`): pushes, in order, `question *` allow, `edit *` deny,
  `edit <planDir>/*` allow, and `external_directory <planDir>/*` allow, where
  `planDir` is `PlanDirectory(Home)` = `<Home>/.artemis/plan` (mirroring V2's
  `<home>/.opencode/plan` under Artemis's own folder; Home's symlinks are
  resolved via `filepath.EvalSymlinks` when Home exists so patterns match
  pathjail's canonical paths, e.g. macOS `/var` → `/private/var`). Because the last action
  rule for `edit` is a resource-narrow allow rather than a `*` deny, `edit`,
  `write`, and `patch` remain advertised (`WhollyDenied(edit)` is false); calls
  outside `<planDir>` are denied by the gate and calls inside it are allowed.
  `shell` and `subagent` are allowed by the base `* *` allow rule (subagent
  nesting depth is still bounded by `MaxSubagentDepth`, default 1, matching V2's
  default `subagent_depth: 1`). Plan's `Prompt` carries V2's plan-mode
  instruction text with `<planDir>` substituted (Artemis delivers profile
  instructions through the per-turn system prefix rather than transcript
  `<system-reminder>` messages, so switching agents needs no enter/leave
  synthetic messages). A rule-denied `edit`/`write`/`patch` call under Plan
  reports `Cannot use <tool> to modify files outside the Plan directory: <planDir>`
  to the model, matching V2's `BlockedError` message rewrite.
- `general` (`subagent`): profile rules `question *` deny and `subagent *` deny
  (V2 parity), so both tools are omitted from advertised tools and denied at
  execution; other tools follow the base policy.
- `explore` (`subagent`): `Tools` allowlist `read, grep, glob, webfetch, websearch`
  and profile rules in V2's exact order: `* *` deny, then `grep`/`glob`/
  `webfetch`/`websearch`/`read` `*` allow, then `read` env rules (`*.env` and
  `*.env.*` ask, `*.env.example` allow — re-added at the agent layer so they
  override the agent-layer blanket `read` allow, since agent layer follows base
  layer), then `subagent *` deny, then `external_directory *` ask. Consequently
  only `read`, `grep`, `glob` are advertised in Artemis today; `shell`,
  `skill`, `todo`, `question`, `subagent`, and Cron tools are neither advertised
  nor executable.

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
  subagent. `mode: primary` (`build`, `plan`, custom primary) and hidden profiles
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
