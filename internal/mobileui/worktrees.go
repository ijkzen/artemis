package mobileui

import (
	"context"

	"github.com/ijkzen/artemis/internal/clientcore"
)

// The worktrees the action menu's move-to-worktree step offers, fetched once
// per workspace and kept until the menu closes.

// fetchWorktrees reads one workspace's worktrees for the move sheet, once
// per workspace: the tried mark goes on before the fetch leaves, so a
// rebuild during the fetch does not start a second one, and a failed fetch
// takes the mark back off, so a later open retries.
func (m *Mobile) fetchWorktrees(workspaceID string) {
	m.mu.Lock()
	m.menuFor = "worktrees"
	if m.worktreesTried == nil {
		m.worktreesTried = map[string]bool{}
	}
	tried := m.worktreesTried[workspaceID]
	if !tried {
		m.worktreesTried[workspaceID] = true
	}
	m.mu.Unlock()
	if tried {
		return
	}
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	go func() {
		list, err := server.Connection().ListWorktrees(context.Background(), clientcore.ParseID(workspaceID))
		m.onMain(func() {
			m.mu.Lock()
			if err != nil {
				delete(m.worktreesTried, workspaceID)
				logf("list the worktrees: %v", err)
			} else {
				if m.worktrees == nil {
					m.worktrees = map[string]worktreeList{}
				}
				m.worktrees[workspaceID] = worktreeList{items: list.Items}
			}
			m.mu.Unlock()
		})
	}()
}

// worktreeList is one workspace's fetched worktrees.
type worktreeList struct {
	items []clientcore.Worktree
}
