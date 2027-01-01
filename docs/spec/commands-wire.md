# Commands wire

The Commands settings page reads the workspace's command definitions and
manages the user command files. The wire contract lives in `api/openapi.yaml`
under `/api/v1/workspaces/{id}/command-definitions`; this note records the
semantics the schema cannot. The composer's slash menu keeps its own catalog:
`GET /api/v1/workspaces/{id}/commands` is the resolved set, built-ins
included. With optional `sessionID` query parameter it resolves for that
session's additional directories; without `sessionID` it resolves project
additional roots relative to the primary root. Additional-root commands come
from top-level `<dir>/.artemis/commands` with IDs `<namespace>/<name>`.

All `command-definitions` endpoints (and item routes) accept an optional
`root` query parameter that must match one of the workspace's canonical
project roots (`400 invalid_root` otherwise): listing resolves against that
root, and `scope: "project"` creates/updates/deletes in `<selectedRoot>/.artemis/commands`.
Settings pages expose a root selector when a project has more than one root
(ADR-0043).

## The listing

`GET /api/v1/workspaces/{id}/command-definitions` returns the workspace's
command definitions for the settings page: the definition files and the
inline configuration commands merged by ID, with the built-in commands
excluded — the built-ins stay in the composer's menu, never on the page. Each
entry carries its `scope` (`global` / `project`), `source` (`file` /
`config`), `path` for file commands, `prompt` (the template), and `enabled`.

- A command the global configuration's `disabled` list removes is still
  listed with `enabled: false` when it is a discovered file: the listing
  re-reads it directly, because the disabled list removes files before the
  merge.
- An inline configuration command the disabled list removes leaves the
  resolution entirely, so it is not listed at all — the same vanish the
  disabled inline agents live under.
- A definition file that fails to load is dropped with a diagnostic.

## The writable surface

Only a **Markdown definition file** is writable — global
(`<ConfigHome>/commands`) or project (`<workspace root>/.artemis/commands`).
A JSON or JSONC file, an inline configuration command, or a built-in ID is
refused with `409 config_conflict`; an unknown ID is `404 command_not_found`.
Every write resolves the ID through the config resolution and uses the file
path it discovered — no path is ever built from request input beyond the
validated name.

- `POST /command-definitions` validates the name (`[A-Za-z0-9_-]{1,50}`, the
  built-in IDs reserved), refuses an ID a discovered file or an inline
  command already owns, renders and parses back the file
  (`definition.RenderCommandMarkdown` + `ValidateDefinition`), then writes it
  atomically into the scope the request picks.
- `PUT /command-definitions/{command}` rewrites the file. The name may not
  change — the composer's slash token and the file name are the same string —
  so a request renaming the command is `409`. The file's `agent` and `model`
  frontmatter are carried over, since the page does not edit them.
- `PATCH /command-definitions/{command}` splices the global configuration's
  `disabled` array (`config.Manager.SetAgentDisabled`). Every entry the page
  lists may toggle — a file in either scope, or an inline configuration
  command. The list is monotonic across layers: a project-disabled command
  cannot be lifted from here.
- `DELETE /command-definitions/{command}` removes the Markdown file — global
  or project — and its `disabled` entry.

A nested command ID (`fix/bug`, the file's relative path without its
extension) is a legal disabled entry and routes through its escaped form on
the item path; `SetAgentDisabled` accepts slash-separated IDs but no other
path escape (`..`, backslashes, empty segments).

## The file format

A user command file is the loader's command Markdown: YAML frontmatter with
`description`, `argument-hint`, `agent`, and `model` (all optional), with the
template as the body. A file without frontmatter is the bare template. The
file name and ID are the name as written — commands are case-sensitive, and
the renderer writes a frontmatter-less command as the bare body.

After any write, the config manager republishes `config.updated`, and the
next step resolves and pins the new revision.
Open Agents/Commands/Skills settings lists on both shells also refetch
silently through a single-flight gate when `ConfigStamp` advances on
`config.updated` (and on feed reconnect), without touching open form drafts
(ADR-0026). A command's agent and model
override applies to every step of the turn its expanded item runs, not to
later turns.

## Client-local slash actions (`/compact`, `/reload`)

The composer also appends client-local action rows to the `/` panel's
Commands section (server commands with the same ID win). `/compact` is offered
only on an idle open session (no running execution) and calls `CompactSession`
for that session without posting a prompt; if a compaction is already in
flight the client shows a compacting notice instead of sending a second request.
`/reload` is offered while a workspace is focused and calls `ReloadConfig` for
that workspace, refreshing its commands/skills and MCP connections. Neither
local action switches the agent — there are no `/plan` or `/build` local
actions, and new sessions always start on Build. Choosing a local action row
clears the typed slash trigger from the draft and returns focus to the editor.

