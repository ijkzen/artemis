# Stable workspace identity with root relocation

**Status:** accepted (2026-12-08); amended by [ADR-0043](0043-multi-directory-projects.md) (2027-01-01)

A workspace has a stable ID independent of its canonical root path. Renaming its optional, non-unique display name and relocating its root are updates to that same workspace, not delete-and-recreate operations. Relocation preserves configuration and history, does not move user files, rebases session directories beneath the old root by relative path, and leaves sessions outside it unchanged. The old root may be missing, but the new root must be an existing, unregistered directory; active executions, jobs, and PTYs block relocation. Updates carry the workspace revision they read so concurrent clients cannot silently overwrite one another.

Workspace changes are published as global events so every connected client observes the same identity and paths. Root relocation therefore changes current paths only: historical event payloads and message text remain immutable.

Deleting a workspace is deliberately different: after ordinary confirmation it stops managed work and deletes sessions and their history, while the registered root, worktree directories, and user files remain on disk. Clients clear navigation into the deleted workspace rather than silently selecting another one.

## Consequences

The wire model gains workspace revisions and update operations, storage performs relocation and session rebasing atomically, and client projections consume workspace lifecycle events. Treating relocation as registration of an unrelated directory was rejected because it would discard the workspace's durable identity and history; allowing active work during relocation was rejected because running processes would retain old-path assumptions.
