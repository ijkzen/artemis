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
- **Composer agent menu**: the primary agent picker in both shells lists only
  `build` and `plan`. `general` and `explore` are subagent profiles and are
  selected by the `subagent` tool (or custom `subagent`/`all` profiles where
  offered), not offered as main-agent picks in the composer popup.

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
