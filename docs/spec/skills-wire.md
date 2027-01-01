# Skills wire

The Skills settings page reads the workspace's skill catalog and manages the
skills the server owns. The wire contract lives in `api/openapi.yaml` under
`/api/v1/workspaces/{id}/skill-definitions`; this note records the semantics
the schema cannot. The slash menu's `GET /skills` stays separate: it is the
activation catalog the skill tool resolves through, by ID alone.

## The listing

`GET /api/v1/workspaces/{id}/skill-definitions` returns the skills the turn's
context snapshot resolves through, sorted by ID, plus the disabled entries
the global configuration's `disabled` list removed. Each entry carries its
`scope` (`global` / `project`), `source` (`file` / `compat` / `config`),
`path` for file- and compat-sourced skills, and `enabled`.

- `file` is a skill in a definition directory the server owns:
  `<ConfigHome>/skills` (global) or `<root>/.artemis/skills` (project). An
  optional `root` query parameter selects which of the workspace's project
  roots is the `<root>` for listing and for item `PATCH`/`DELETE` (validated
  against the workspace's canonical roots, else `400 invalid_root`; default
  is the primary root). Sessions also load skills from their
  `additionalDirectories`' top-level `.claude/skills`, `.agents/skills`, and
  `.artemis/skills` as `<namespace>/<skillID>` without merging those
  directories' `artemis.json`. `GET /api/v1/workspaces/{id}/skills` accepts an
  optional `sessionID` query parameter and returns the session's activation
  catalog (including those namespaced skills; without `sessionID` it uses the
  primary root's additional roots).
- `compat` is a skill read in place from a compatibility directory —
  `~/.claude/skills`, `~/.agents/skills`, and their workspace counterparts.
  It is never writable: the file belongs to the other tool.
- `config` is a skill the configuration's `skills` list loads from a path,
  glob, or URL. It is never writable from the page; the entry lives in a
  configuration document.
- A skill the global `disabled` list removes is still listed with
  `enabled: false`, re-read directly from its `Discovered` definition —
  the disabled list removes it before the merge, as the agents listing
  does.
- `diagnostics` carries the skill findings: a `config_skill_unavailable`
  for a skill that failed to load, in resolution order. The page renders
  them as the amber diagnostics banner.

## The writable surface

Only a **file-sourced skill** is writable: one whose source is `file`, top
level in its definition directory, with the ID the `SkillDefinitionID`
pattern allows. A deeper-nested `SKILL.md` — its ID carries a slash — is
listed but refused with `409 config_conflict`. Every write resolves the ID
through the config resolution and uses the file path it discovered; no path
is ever built from request input.

Create also accepts optional `scope` (`global` default or `project`): `scope: "project"` with a non-empty `root` query parameter writes `<selectedRoot>/.artemis/skills/<name>/SKILL.md`. Settings pages expose a root selector when a project has more than one root (ADR-0043).

- `POST /skill-definitions` renders `<name>/SKILL.md` — YAML frontmatter
  with `name` and `description` over the body — and parses it back before
  writing, then creates the directory atomically. The name lowercases into
  the directory name and ID; a collision with an existing file or directory
  is `409`.
- `PATCH /skill-definitions/{skill}` splices the global configuration's
  `disabled` array (`config.Manager.SetAgentDisabled`, ID-generic). The
  list is monotonic across layers, so a project-disabled skill cannot be
  lifted from here.
- `DELETE /skill-definitions/{skill}` removes the skill's file — the whole
  directory when it is a `SKILL.md` directory — and its `disabled` entry.

After any write, the config manager republishes `config.updated`, and the
next step resolves and pins the new revision.
Open Agents/Commands/Skills settings lists on both shells also refetch
silently through a single-flight gate when `ConfigStamp` advances on
`config.updated` (and on feed reconnect), without touching open form drafts
(ADR-0026).

## The file format

A user skill is a directory under the skills root with a `SKILL.md`: YAML
frontmatter with `name` and `description`, then the instructions as the
body. The loader also accepts a flat top-level Markdown file, and the
discoverer treats a `SKILL.md` at any depth as its enclosing folder's skill,
but the page's writes always produce the directory form.
