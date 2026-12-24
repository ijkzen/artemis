package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ijkzen/artemis/internal/jobs"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// ForegroundJobBackgrounder converts a session's currently blocking foreground
// shell processes into background jobs without restarting or killing them.
// *jobs.Manager satisfies it.
type ForegroundJobBackgrounder interface {
	BackgroundAll(sessionID string) ([]jobs.Snapshot, error)
}

// foregroundSubagent tracks one in-flight foreground subagent tool wait that a
// session Background control may hand off. All mutable fields and map membership
// are guarded by Runtime.fgSubagentMu; handoff is closed exactly once on handoff.
type foregroundSubagent struct {
	child       *state.Session
	agentID     string
	description string
	handoff     chan struct{}
	converted   bool
}

func subagentStartedOutcome(childID string) *tool.SubagentOutcome {
	return &tool.SubagentOutcome{SessionID: childID, State: tool.SubagentStateStarted}
}

func (r *Runtime) registerForegroundSubagent(parentID string, entry *foregroundSubagent) {
	r.fgSubagentMu.Lock()
	defer r.fgSubagentMu.Unlock()
	if r.fgSubagents[parentID] == nil {
		r.fgSubagents[parentID] = make(map[*foregroundSubagent]struct{})
	}
	r.fgSubagents[parentID][entry] = struct{}{}
}

// releaseForegroundSubagent removes entry from the blocking set and reports
// whether a background handoff already claimed it. Once removed, a concurrent
// BackgroundSession can no longer convert it, so a finished child's result is
// never reported both to the tool call and to a background notification.
func (r *Runtime) releaseForegroundSubagent(parentID string, entry *foregroundSubagent) bool {
	r.fgSubagentMu.Lock()
	defer r.fgSubagentMu.Unlock()
	converted := entry.converted
	delete(r.fgSubagents[parentID], entry)
	if len(r.fgSubagents[parentID]) == 0 {
		delete(r.fgSubagents, parentID)
	}
	return converted
}

// BackgroundSession moves every blocking foreground shell and subagent tool
// call of sessionID to background (OpenCode V2 Session.background):
//   - already-background jobs and subagents are left untouched (no duplicate
//     marker or watcher);
//   - no blocking work is an idempotent no-op (no synthetic prompt, no marker);
//   - converted shells/subagents keep running, and their calls unblock with a
//     running/started result;
//   - when at least one task converted, one durable synthetic prompt lists them
//     and tells the model to continue without waiting, sleeping, polling, or
//     repeating that work. Each converted task's completion is delivered once
//     by its durable background notification marker (#5).
func (r *Runtime) BackgroundSession(ctx context.Context, sessionID string) ([]protocol.BackgroundWorkItem, error) {
	if _, err := r.store.GetSession(ctx, sessionID); err != nil {
		return nil, err
	}
	items := make([]protocol.BackgroundWorkItem, 0)

	if r.opts.ForegroundJobs != nil {
		shells, err := r.opts.ForegroundJobs.BackgroundAll(sessionID)
		if err != nil && !errors.Is(err, jobs.ErrClosed) {
			r.log.Warn("agent: background foreground shells", "session", sessionID, "error", err)
		}
		for _, shell := range shells {
			items = append(items, protocol.BackgroundWorkItem{
				ID: shell.ID, Type: protocol.BackgroundWorkItemTypeShell, Title: shell.Command,
			})
		}
	}

	items = append(items, r.backgroundForegroundSubagents(ctx, sessionID)...)
	if len(items) == 0 {
		return items, nil
	}

	lines := []string{
		"User requested that active blocking work be moved to the background.",
		"",
		"Backgrounded work:",
	}
	for _, item := range items {
		title := item.Title
		if strings.TrimSpace(title) == "" {
			title = item.ID
		}
		lines = append(lines, fmt.Sprintf("- %s: %s", item.Type, title))
	}
	lines = append(lines, "",
		"The backgrounded work is still unfinished. Move on to other work if you can. If there is nothing else useful to do, finish your response. Do not wait, sleep, poll, or report the backgrounded work as complete until a later completion notification is added to the conversation. Do not repeat the backgrounded work.")
	if _, err := r.appendEvents(ctx, sessionID, eventInput(protocol.EventMessageCreated, &protocol.MessageCreatedData{
		MessageID: protocol.NewID(protocol.PrefixMessage),
		Role:      protocol.MessageRoleUser,
		Text:      strings.Join(lines, "\n"),
		Notice:    protocol.MessageNoticeSynthetic,
	})); err != nil {
		return items, fmt.Errorf("agent: persist background synthetic prompt: %w", err)
	}
	return items, nil
}

func (r *Runtime) backgroundForegroundSubagents(ctx context.Context, parentID string) []protocol.BackgroundWorkItem {
	out := make([]protocol.BackgroundWorkItem, 0)
	r.fgSubagentMu.Lock()
	defer r.fgSubagentMu.Unlock()
	entries := make([]*foregroundSubagent, 0, len(r.fgSubagents[parentID]))
	for entry := range r.fgSubagents[parentID] {
		entries = append(entries, entry)
	}
	for _, entry := range entries {
		if entry.converted {
			continue
		}
		// startBackgroundChild reuses a running child marker and its single live
		// watcher, persists the marker before waking the watcher, and starts the
		// watcher at most once. Holding fgSubagentMu serializes the handoff flag
		// and channel close with the foreground waiter's exit paths.
		if err := r.startBackgroundChild(entry.child, entry.agentID, entry.description); err != nil {
			r.log.Warn("agent: persist background subagent handoff", "session", parentID, "child", entry.child.ID, "error", err)
			continue
		}
		entry.converted = true
		close(entry.handoff)
		delete(r.fgSubagents[parentID], entry)
		out = append(out, protocol.BackgroundWorkItem{
			ID: entry.child.ID, Type: protocol.BackgroundWorkItemTypeSubagent, Title: entry.description,
		})
	}
	if len(r.fgSubagents[parentID]) == 0 {
		delete(r.fgSubagents, parentID)
	}
	return out
}
