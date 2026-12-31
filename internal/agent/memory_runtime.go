package agent

import (
	"context"

	"github.com/ijkzen/artemis/internal/instruction"
	"github.com/ijkzen/artemis/internal/memory"
)

func (r *Runtime) getMemoryStore() *memory.Store {
	if r.memoryStore != nil {
		return r.memoryStore
	}
	return memory.DefaultStore()
}

func (r *Runtime) memoryIndexReminder(sessionID string, execution *activeExecution) string {
	if execution == nil || len(execution.memoryRoots) == 0 {
		return ""
	}
	nonce := execution.memoryNonce
	if nonce == "" {
		nonce = r.sessionFallbackNonce(sessionID)
	}
	return r.getMemoryStore().RenderIndexReminder(memory.ScopeRootsFromList(execution.memoryRoots), nonce)
}

func (r *Runtime) sessionFallbackNonce(sessionID string) string {
	v, _ := r.memoryFallbackNonces.LoadOrStore(sessionID, instruction.NewNonce())
	return v.(string)
}

func (r *Runtime) reconcileMemoryForSession(ctx context.Context, sessionID string) {
	if ctx.Err() != nil {
		return
	}
	session, err := r.store.GetSession(ctx, sessionID)
	if err != nil || session.ParentID != "" || session.Depth != 0 {
		return
	}
	store := r.getMemoryStore()
	for _, root := range memory.RootsFor(r.store.Dir, session.WorkspaceID).List() {
		if _, err := store.Reconcile(ctx, root); err != nil {
			r.log.Debug("agent: memory index reconcile before compaction failed", "root", root, "error", err)
		}
	}
}
