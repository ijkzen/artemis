package clientcore

import (
	"sort"

	"github.com/ijkzen/artemis/protocol"
)

// Worktree-related wire aliases and constants so shells never import protocol.
type (
	WorktreeRefs                  = protocol.WorktreeRefs
	WorktreeHead                  = protocol.WorktreeHead
	WorktreeCreation              = protocol.WorktreeCreation
	WorktreeCreationList          = protocol.WorktreeCreationList
	WorktreeCreationPhase         = protocol.WorktreeCreationPhase
	StartWorktreeCreationRequest  = protocol.StartWorktreeCreationRequest
	WorktreeCreationActionRequest = protocol.WorktreeCreationActionRequest
	WorktreeCreationActionKind    = protocol.WorktreeCreationActionRequestAction
	WorktreeMarker                = protocol.WorktreeMarker
)

const CapabilityWorktrees = protocol.CapabilityWorktrees

const (
	WorktreePhaseCreating            = protocol.WorktreeCreationPhaseCreating
	WorktreePhaseStartingSession     = protocol.WorktreeCreationPhaseStartingSession
	WorktreePhaseAwaitingAttachments = protocol.WorktreeCreationPhaseAwaitingAttachments
	WorktreePhaseFailed              = protocol.WorktreeCreationPhaseFailed
	WorktreePhaseDone                = protocol.WorktreeCreationPhaseDone
	WorktreePhaseDismissed           = protocol.WorktreeCreationPhaseDismissed

	WorktreeActionRetry           = protocol.WorktreeCreationActionRequestActionRetry
	WorktreeActionWithoutWorktree = protocol.WorktreeCreationActionRequestActionWithoutWorktree
	WorktreeActionDismiss         = protocol.WorktreeCreationActionRequestActionDismiss
	WorktreeActionSubmitPrompt    = protocol.WorktreeCreationActionRequestActionSubmitPrompt
)

// WorktreesStamp advances on worktree creation progress events, server
// restart, and feed reconnect. Open creation views and refetches compare it.
func (s *ServerCore) WorktreesStamp() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.worktreesStamp
}

// WorktreeCreations returns a snapshot of active/failed creation records,
// sorted oldest first; workspaceID empty returns all workspaces' records.
func (s *ServerCore) WorktreeCreations(workspaceID string) []WorktreeCreation {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]WorktreeCreation, 0, len(s.worktreeCreations))
	for _, c := range s.worktreeCreations {
		if workspaceID != "" && string(c.WorkspaceID) != workspaceID {
			continue
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Created != out[j].Created {
			return out[i].Created < out[j].Created
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// ReplaceWorktreeCreations adopts an HTTP list snapshot (via FetchGate apply)
// and bumps the worktree stamp when it differs, notifying observers once.
func (s *ServerCore) ReplaceWorktreeCreations(items []WorktreeCreation) {
	s.enqueue(func() {
		s.mu.Lock()
		next := make(map[string]protocol.WorktreeCreation, len(items))
		for _, c := range items {
			next[c.ID] = c
		}
		s.worktreeCreations = next
		s.worktreesStamp++
		s.mu.Unlock()
		s.core.changed()
	})
}
