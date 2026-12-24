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
`name`, `description` (both required), `model`, `mode` (`primary` /
`subagent` / `all`), `hidden`, `tools`, and `permission`, with the prompt as
the body. The file name and ID lowercase the name, so two spellings are one
profile. The renderer writes the tools section as a list while only the
allowlist is set, and as a name-to-flag map once a deny entry exists — the
map form is the only one that carries both.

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
  `model` (validated for provider/model availability and variant) wins; otherwise
  V2's agent-model rules apply (profile model on create/switch, parent fallback on
  create, unchanged child model when an unmodelled profile is switched in).
- Requests that advertise `subagent` carry a dynamic `Available subagents:` list
  sorted by ID containing non-primary, non-hidden profiles not denied by
  `subagent` rules for the calling agent.
