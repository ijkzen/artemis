# Read before overwrite

**Status:** accepted (2026-12-04), amended by [ADR-0020](0020-server-memory-non-resident-catalog-and-file-backed-writes.md) (tracker entries are capped at 4 096 paths per session and cleared when a session is deleted; read-before-write and `file_changed` rules unchanged)

`write` may overwrite an existing file, and `edit` may change one, only after the session has
read that file successfully. The session keeps a memory-only map of canonical paths to the
identity observed at the last read (`device/inode/size/mtime`). A write also fails with
`file_changed` when the file's identity no longer matches, so a model that read a file before an
external change cannot silently clobber it. Subagents have their own map; a fork, an export, or a
server restart starts without one and must read again.

This diverges from OpenCode V2, which allows a blind overwrite and relies on snapshots and revert
for recovery. Artemis keeps step snapshots (now for change display; its former post-hoc revert
capability was removed on 2026-12-25), and its default permission set **allows** `write`/`edit`
inside the workspace without an approval (#10), so read-before-write guards against a model
overwriting a file it never saw before any external recovery step. Claude Code, the most-used coding agent, enforces
the same read-before-edit/write rule; Gemini CLI gates writes behind approval instead. Requiring
a read costs one extra call in the rare blind-write case and nothing in the normal case, where
the model has already read the file.

Consequences: the rule is enforced before the permission request (cheap failure), the tracker is
advisory rather than a security boundary (a same-user process can race any file, #21 S12), and
shell-based reads (`cat`, `rg`) do **not** satisfy it because the server cannot prove what the
command printed — the model must use `read`. A partial read counts, which is a deliberate
simplification from Claude Code's full-read rule and avoids tracking page coverage across
2 000-line windows. Relaxing the rule later is a server-side change with no protocol impact;
adding it later would break existing agent workflows.
