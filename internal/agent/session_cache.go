package agent

import "context"

// CleanupSessionCaches releases session-scoped in-memory cache entries for
// sessions being deleted (or already deleted): snapshotDisabled diagnostic
// markers and the snapshot Manager's cached repository handles. Compaction
// locks do not need manual deletion here: lockCompaction's refcounted entries
// self-remove at refs == 0 and must never be forcibly deleted while holders or
// waiters exist (P2-5).
//
// Best called before store.DeleteSession while BeginDeleteTree's reservation is
// held (then GetSession still resolves session.Directory for repo-cache eviction
// and no new execution can start on those sessions). Safe to call after rows are
// gone too: snapshotDisabled cleanup still runs and session lookups just skip.
// Only rebuildable memory caches are evicted; durable state and snapshot shadow
// git objects on disk are untouched (ADR-0021).
func (r *Runtime) CleanupSessionCaches(ctx context.Context, ids []string) {
	if r == nil || len(ids) == 0 {
		return
	}
	r.getMemoryExtractionManager().cancelSessions(ids)
	for _, id := range ids {
		r.snapshotDisabled.Delete(id)
	}
	if r.opts.Snapshots == nil {
		return
	}
	for _, id := range ids {
		s, err := r.store.GetSession(ctx, id)
		if err != nil || s == nil {
			continue
		}
		r.opts.Snapshots.ForgetScope(s.WorkspaceID, s.Directory)
	}
}

// CleanupWorkspaceCaches releases workspace-scoped memory cache entries after
// a workspace is deleted (or being deleted): snapshot Manager cached repository
// handles for all scopes of the workspace (retired via refs lease, never pulled
// out from under an active capture) and all snapshotDisabled markers whose
// workspaceID matches. Pure memory operation — no store reads required.
func (r *Runtime) CleanupWorkspaceCaches(workspaceID string) {
	if r == nil || workspaceID == "" {
		return
	}
	r.getMemoryExtractionManager().cancelWorkspace(workspaceID)
	if r.opts.Snapshots != nil {
		r.opts.Snapshots.ForgetWorkspace(workspaceID)
	}
	r.snapshotDisabled.Range(func(k, v any) bool {
		if w, ok := v.(string); ok && w == workspaceID {
			if key, ok := k.(string); ok {
				r.snapshotDisabled.Delete(key)
			}
		}
		return true
	})
}
