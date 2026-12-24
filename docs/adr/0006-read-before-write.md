# Read before overwrite

**Status:** superseded (2026-12-25, ticket #15 — user decision after reviewing OpenCode V2 source; history below kept unchanged). Formerly accepted 2026-12-04 and amended by [ADR-0020](0020-server-memory-non-resident-catalog-and-file-backed-writes.md) and the alignment item #16 lossy UTF-8 amendment at the bottom (2026-12-25).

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

## Supersession (2026-12-25, #15)

The user reviewed OpenCode V2's implementation and explicitly chose full alignment with V2
blind writes over Artemis's read-before-write guard:

- `packages/core/src/tool/plugin/write.ts:71-87` performs no read-tool prerequisite check; it
  reads the current text only to compute the approval preview diff and then calls
  `fileMutation.writeTextPreservingBom`.
- `packages/core/src/file-mutation.ts:62-65` states that mutation locking is process-local and
  serializes cooperating writes while external writes can still race.
- `packages/core/src/tool/plugin/edit.ts:149-188` reads the current file only to match
  `oldString` and compute the preview diff.

Removed with the tracker: `tool.Tracker`/`Identity` (including platform `identityOf` helpers),
`Env.Tracker` and `Runtime.Tracker`, `read`/`write`/`edit`/`patch` tracker `Record`/`Lookup` calls,
session/workspace tracker cleanup and the 4 096-path cap, `enforcePatchTracker`, and the
`read_before_write` and `file_changed` tool failure contracts. `read`'s `os.SameFile` guard, when
tripped, now reports ordinary `read_failed` instead of `file_changed`.

Remaining protections: `PathLocks` per canonical path (`LockAll` for patch), `os.Root`-relative
access and escape refusal, permission checks (`edit` action, `external_directory`, sensitive-file
rules), `read_only_root`, non-regular/directory refusals, handle `fstat`/`Chmod`/`Truncate(0)` direct
in-place writes, and BOM/CRLF normalization. `edit` and `patch` read and re-match/re-derive the
latest on-disk content under path locks after any approval wait; stale hunks fail with
`old_string_not_found` / `old_string_not_unique` or `patch_verification_failed`.

Recovery after a blind write: Artemis snapshots are read-only step snapshots retained for change
display/records only — the former post-hoc revert capability was removed (#11), so snapshots do not
restore files. Recovery relies on the user's own version control/backups or manual restoration
from change records and any retained read-only snapshots.

## Amendment: lossy UTF-8 text decoding (2026-12-25, alignment item #16)

The user explicitly chose OpenCode V2's lossy text handling over Artemis's former strict UTF-8
refusal (alignment item #16 — the V2-alignment checklist number, not GitHub issue #16):

- Upstream evidence (checkout `b020f1018b`):
  - `packages/core/src/tool/read-filesystem.ts` rejects only media overflow and NUL-containing
    files (`bytes.includes(0)` → `BinaryFileError`); text pages use `new TextDecoder().decode(bytes)`
    (default `fatal: false`), which replaces invalid UTF-8 with U+FFFD rather than returning an
    encoding error. There is no `unsupported_encoding` or UTF-16/UTF-32 BOM branch.
  - `packages/core/src/file-mutation.ts` (`readText` → `Bom.decodeBytes`) decodes existing file
    text with `new TextDecoder("utf-8", {ignoreBOM: true}).decode` (`packages/util/src/bom.ts`),
    then splits the BOM and re-encodes with `new TextEncoder().encode(...)` (UTF-8) on write.
  - `packages/core/src/environment/local.ts` supplies raw bytes via `fs.readFile` or positional
    `handle.read` without any UTF-8 validation and throws `WrongKind` for non-regular files.
- Behavior adopted: `read`, `write`, `edit`, and `patch` decode existing non-NUL file bytes
  lossily with WHATWG `TextDecoder` maximal-subpart U+FFFD replacement (not Go's one-byte-step
  `utf8.DecodeRune` loop and not `string(bytes)`, both of which disagree on truncated sequences).
  Mutations write the derived string back as UTF-8, preserving BOM, dominant CRLF, permissions,
  `PathLocks`, `os.Root`, and permission checks, and skipping `WriteDirect` when the encoded
  output bytes are byte-identical to the on-disk bytes.
- What is deliberately **not** changed: files containing NUL are still refused as `binary_file`
  (stricter than upstream `Bom.decodeBytes`, which ignores NUL; typical UTF-16/UTF-32 text
  contains NUL and therefore stays binary), media sniffing and non-regular refusals are
  unchanged, model-supplied NUL stays `content_not_text`, and there is **no UTF-16/UTF-32 to
  UTF-8 transcoding**. `unsupported_encoding` is deleted entirely.
- Explicitly accepted consequence: this is **lossy replacement, not safe encoding conversion**.
  Once a `write`, `edit`, or `patch` produces changed bytes for a Latin-1 or otherwise non-UTF-8
  file, the original invalid byte sequences are irreversibly replaced by UTF-8 `EF BF BD`
  (U+FFFD). Snapshots remain read-only change records, so recovery relies on user git/backups
  (threat-model WS-12 / ST-73, `docs/spec/core-tools.md` §2.2/§3.2/§4/§6A.4/§10).
