package clientcore

import (
	"context"
	"sort"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// inboxSourceSubagent names an inbox item a background child session's
// result produced, the fact a subagent-returned intent reports.
const inboxSourceSubagent = "subagent"

// summaryList is one server's bounded session summary list, newest first.
type summaryList struct {
	items []protocol.Session
}

// replace adopts a fetched list, bounded to the documented summary count.
func (l *summaryList) replace(list []protocol.Session, cap int) {
	l.items = append(l.items[:0], list...)
	l.sortAndTrim(cap)
}

// upsert inserts or replaces one row by session ID and re-bounds the list.
func (l *summaryList) upsert(session protocol.Session, cap int) {
	for i, item := range l.items {
		if item.ID == session.ID {
			l.items[i] = session
			l.sortAndTrim(cap)
			return
		}
	}
	l.items = append(l.items, session)
	l.sortAndTrim(cap)
}

// remove drops one row.
func (l *summaryList) remove(id protocol.ID) {
	kept := l.items[:0]
	for _, item := range l.items {
		if item.ID != id {
			kept = append(kept, item)
		}
	}
	l.items = kept
}

// refresh folds a projection's session row into the list, so the summary of
// a focused session keeps up with its events.
func (l *summaryList) refresh(session protocol.Session, cap int) {
	for i, item := range l.items {
		if item.ID == session.ID {
			l.items[i] = session
			l.sortAndTrim(cap)
			return
		}
	}
}

// sortAndTrim orders newest first and drops the rows past the bound.
func (l *summaryList) sortAndTrim(cap int) {
	sort.SliceStable(l.items, func(i, j int) bool {
		if l.items[i].Updated != l.items[j].Updated {
			return l.items[i].Updated > l.items[j].Updated
		}
		return l.items[i].ID < l.items[j].ID
	})
	if cap > 0 && len(l.items) > cap {
		l.items = l.items[:cap]
	}
}

// copy returns the rows in order.
func (l *summaryList) copy() []protocol.Session {
	return append([]protocol.Session(nil), l.items...)
}

// hookState records a connection state change and fires the connection's
// attention intents. A live connection that loses its fast path (degraded)
// or stops working (a failure state) is lost; a lost one that works again is
// restored. An app-driven suspend or close is neither, and the documented
// connect sequence — connecting, authenticating, syncing — is not a
// restoration.
func (s *ServerCore) hookState(from, to clientkit.State, err error) {
	s.enqueue(func() { s.applyStateChange(from, to) })
}

func (s *ServerCore) applyStateChange(from, to clientkit.State) {
	lost := (from == clientkit.StateLive && to == clientkit.StateDegraded) ||
		((from == clientkit.StateLive || from == clientkit.StateDegraded) && isLostState(to))
	s.mu.Lock()
	wasLost := s.connLost
	if lost || to == clientkit.StateDegraded || isLostState(to) {
		s.connLost = true
	}
	restored := to == clientkit.StateLive &&
		(wasLost || from == clientkit.StateDegraded || isLostState(from))
	if to == clientkit.StateLive || to == clientkit.StateDisconnected || to == clientkit.StateSuspended {
		s.connLost = false
	}
	if restored {
		// A re-attached global feed cannot replay the transient invalidations
		// published while it was down; invalidate every settings stamp once so
		// open pages refetch the current server state.
		s.bumpAllSettingsStampsLocked()
	}
	s.mu.Unlock()
	if lost || restored {
		kind := AttentionConnectionLost
		if restored {
			kind = AttentionConnectionRestored
		}
		s.core.fireAttention(s, "", kind, "")
	}
	if to == clientkit.StateLive && s.device.ID != "" && s.device.Info != nil {
		// A live connection is the moment the device's facts refresh: every
		// connect, and every recovery, reports them once more. The report
		// leaves the owner goroutine — hooks must not block on the network.
		s.reportDeviceInfo()
	}
	s.core.changed()
}

// reportDeviceInfo pushes the device's facts to the server. Best effort:
// a failure waits for the next live transition, which every reconnect
// produces, and a detached server's closed connection just refuses.
func (s *ServerCore) reportDeviceInfo() {
	device := s.device
	go func() {
		info := device.Info()
		if info == (clientkit.DeviceInfo{}) {
			return
		}
		_, _ = s.Connection().ReportDevice(context.Background(), device.ID, info)
	}()
}

// isLostState reports whether the state means a working connection stopped
// working. The retry states and the parked terminal states all count; the
// app-driven suspend and close do not.
func isLostState(st clientkit.State) bool {
	switch st {
	case clientkit.StateUnreachable, clientkit.StateServerOffline,
		clientkit.StateRelayUnreachable, clientkit.StateRelayDenied,
		clientkit.StateUnauthorized, clientkit.StateIncompatible,
		clientkit.StateTLSMismatch:
		return true
	}
	return false
}

// hookWorkspaces adopts the workspace list read during the sync.
func (s *ServerCore) hookWorkspaces(ctx context.Context, list *protocol.WorkspaceList) {
	if list == nil {
		return
	}
	s.enqueue(func() {
		s.mu.Lock()
		s.workspaces = append([]protocol.Workspace(nil), list.Items...)
		s.mu.Unlock()
		s.core.changed()
	})
}

// hookSummaries adopts the fetched session summary list.
func (s *ServerCore) hookSummaries(ctx context.Context, list *protocol.SessionList) {
	if list == nil {
		return
	}
	s.enqueue(func() {
		s.mu.Lock()
		s.summaries.replace(list.Items, s.core.limits.SummariesPerServer)
		s.mu.Unlock()
		s.core.changed()
	})
}

// hookSync adopts a focused session's sync read: the snapshot replaces the
// projection wholesale and sets the apply cursor the durable dedupe reads.
func (s *ServerCore) hookSync(ctx context.Context, sync *protocol.SessionSync) {
	if sync == nil {
		return
	}
	s.enqueue(func() {
		s.mu.Lock()
		id := sync.Session.ID
		state := s.sessionStateLocked(id)
		previous, had := s.activity[id]
		state.projection = projectionFromSync(sync, s.core.limits)
		state.turnBook = protocol.NewTurnTimingBookFromTimings(sync.TurnTimings)
		state.projection.Activity = mergeSyncedActivity(previous, had, sync.Jobs,
			sync.Subagents, sync.Subagents != nil, s.summaries.items, id)
		s.activity[id] = copyActivity(state.projection.Activity)
		state.appliedSeq = sync.Watermark
		delete(s.syncErrors, id)
		delete(s.interrupting, id) // the snapshot is authoritative
		s.reconcileApprovalIntentLocked(id)
		// A session created and focused in one shell may have its
		// session.created event applied after the focus lands; the focused
		// path has no summary-level case for it, so the sync read is what
		// puts the row in the list.
		s.summaries.upsert(state.projection.Session, s.core.limits.SummariesPerServer)
		s.mu.Unlock()
		s.core.changed()
	})
}

// hookPermissions adopts a focused session's pending permission requests,
// fetched with its sync read because pending requests are memory-only.
func (s *ServerCore) hookPermissions(ctx context.Context, id protocol.ID, list *protocol.PermissionRequestList) {
	if list == nil {
		return
	}
	s.enqueue(func() {
		s.mu.Lock()
		state := s.sessionStateLocked(id)
		state.projection.Permissions = append([]protocol.PermissionRequest(nil), list.Requests...)
		for _, request := range state.projection.Permissions {
			if request.Required {
				state.projection.markAlwaysUnavailable(request.ID)
			}
		}
		state.projection.AlwaysUnavailable = retainRequestIDs(state.projection.AlwaysUnavailable, state.projection.Permissions)
		s.reconcileApprovalIntentLocked(id)
		s.mu.Unlock()
		s.core.changed()
	})
}

// hookEvent routes one global-feed event: a focused session's event reduces
// into its projection, an unfocused session's event only touches its summary
// row and the attention intents.
func (s *ServerCore) hookEvent(ctx context.Context, envelope protocol.EventEnvelope) {
	s.enqueue(func() { s.applyDeliveredEvent(envelope) })
}

// hookSessionEvent routes one focused session's ledger event the same way.
func (s *ServerCore) hookSessionEvent(ctx context.Context, id protocol.ID, envelope protocol.EventEnvelope) {
	s.enqueue(func() { s.applyDeliveredEvent(envelope) })
}

// hookStale marks a session the connection stopped following as stale.
func (s *ServerCore) hookStale(ctx context.Context, id protocol.ID, reason error) {
	s.enqueue(func() { s.markStale(id, reason) })
}

// applyDeliveredEvent reduces one envelope, whatever stream delivered it.
// Durable events apply once per sequence; transient events apply as they
// come. A session the connection stopped following because its versions are
// unknown is stale, not crashed.
func (s *ServerCore) applyDeliveredEvent(envelope protocol.EventEnvelope) {
	switch envelope.Type {
	case protocol.EventSessionCreated, protocol.EventSessionForked, protocol.EventSessionDeleted,
		protocol.EventSessionMoved, protocol.EventExecutionStarted, protocol.EventExecutionSucceeded,
		protocol.EventExecutionFailed, protocol.EventExecutionInterrupted, protocol.EventJobUpdated:
		// Coarse lifecycle facts move the workspace overview counters; token
		// deltas and tool progress deliberately do not bump workspaceStamp.
		s.mu.Lock()
		s.workspaceStamp++
		s.mu.Unlock()
	}
	switch envelope.Type {
	case protocol.EventWorkspaceCreated, protocol.EventWorkspaceUpdated, protocol.EventWorkspaceDeleted:
		s.mu.Lock()
		s.workspaceStamp++
		s.applyWorkspaceEventLocked(envelope)
		s.mu.Unlock()
		s.core.changed()
		return
	case protocol.EventKanbanChanged:
		// Kanban invalidations are workspace-scoped and sessionless; they
		// advance a domain stamp only, never a session projection.
		s.mu.Lock()
		s.kanbanStamp++
		s.mu.Unlock()
		s.core.changed()
		return
	case protocol.EventConfigUpdated, protocol.EventMCPStatus, protocol.EventMCPToolsChanged,
		protocol.EventMCPResourcesChanged, protocol.EventServerRestarted,
		protocol.EventDevicesChanged, protocol.EventCredentialsChanged, protocol.EventAutomationsChanged,
		protocol.EventWorktreeCreationUpdated:
		// Server-scoped events carry no session: they feed the stamps and
		// marks the settings pages and the shells read.
		s.mu.Lock()
		s.applyServerEventLocked(envelope)
		s.mu.Unlock()
		s.core.changed()
		return
	}
	session, hasSession := envelope.SessionID.Get()
	if !hasSession || session == "" {
		return // an event with no session has no client-side effect here
	}
	s.mu.Lock()
	if envelope.Type == protocol.EventSessionUnreadChanged {
		s.applyUnreadChangedLocked(envelope)
		s.mu.Unlock()
		s.core.changed()
		return
	}
	if !s.isFocused(session) {
		// Unfocused sessions keep summaries only; transient asks and
		// terminal executions always feed attention. Child-session execution
		// events also advance the focused parent's activity capsule, and a
		// session's retained batch keeps up while it is unfocused.
		if _, durable := envelope.Durable.Get(); durable &&
			(envelope.Type == protocol.EventExecutionSucceeded || envelope.Type == protocol.EventExecutionFailed) {
			s.markUnreadFromTerminalLocked(session, envelope.Created)
		}
		s.applySummaryLevelEventLocked(session, envelope)
		s.applyChildActivityLocked(session, envelope)
		if envelope.Type == protocol.EventJobUpdated {
			if data, err := protocol.DecodeEventData(envelope.Type, protocol.EventVersion1, envelope.Data); err == nil {
				if payload, ok := data.(*protocol.JobUpdatedData); ok {
					if stored, ok := s.activity[session]; ok {
						stored.upsertJob(activityJobFromEvent(payload), true)
						s.activity[session] = stored
					}
				}
			}
		}
		s.mu.Unlock()
		s.core.changed()
		return
	}
	state := s.sessionStateLocked(session)
	deleted := false
	if meta, durable := envelope.Durable.Get(); durable {
		if protocol.UnknownEventVersion(envelope.Type, meta.Version) {
			state.projection.Stale = true
			s.mu.Unlock()
			s.core.changed()
			return
		}
		if meta.Seq <= state.appliedSeq {
			s.mu.Unlock()
			return // already applied through the other stream
		}
		deleted = s.applyEventLocked(state, envelope, meta.Version)
		state.appliedSeq = meta.Seq
		if state.appliedSeq > state.projection.Watermark {
			state.projection.Watermark = state.appliedSeq
		}
	} else {
		if !state.firstTransient(envelope.ID) {
			s.mu.Unlock()
			return // already applied through the other stream
		}
		deleted = s.applyEventLocked(state, envelope, protocol.EventVersion1)
	}
	if !deleted {
		// The focused session's summary row keeps up with its events.
		s.summaries.refresh(state.projection.Session, s.core.limits.SummariesPerServer)
		s.activity[session] = copyActivity(state.projection.Activity)
	} else {
		delete(s.activity, session)
	}
	s.mu.Unlock()
	s.core.changed()
}

// applyServerEventLocked consumes the server-scoped feed events: the config
// revision, the MCP activity stamp, and the restart mark. The caller holds
// the store lock.
func (s *ServerCore) applyServerEventLocked(envelope protocol.EventEnvelope) {
	data, err := protocol.DecodeEventData(envelope.Type, protocol.EventVersion1, envelope.Data)
	if err != nil {
		return
	}
	switch payload := data.(type) {
	case *protocol.ConfigUpdatedData:
		s.cfgRevision = payload.Revision
		s.configStamp++
	case *protocol.MCPStatusData, *protocol.MCPToolsChangedData, *protocol.MCPResourcesChangedData:
		s.mcpStamp++
	case *protocol.ServerRestartedData:
		s.restartedAt = envelope.Created
		s.worktreeCreations = nil
		s.bumpAllSettingsStampsLocked()
	case *protocol.DevicesChangedData:
		s.devicesStamp++
	case *protocol.CredentialsChangedData:
		s.credentialsStamp++
	case *protocol.AutomationsChangedData:
		s.automationsStamp++
	case *protocol.WorktreeCreationUpdatedData:
		if s.worktreeCreations == nil {
			s.worktreeCreations = make(map[string]protocol.WorktreeCreation)
		}
		c := payload.Creation
		if c.Phase == protocol.WorktreeCreationPhaseDone || c.Phase == protocol.WorktreeCreationPhaseDismissed {
			delete(s.worktreeCreations, c.ID)
		} else {
			s.worktreeCreations[c.ID] = c
		}
		s.worktreesStamp++
	}
}

// bumpAllSettingsStampsLocked invalidates every settings domain after a feed
// gap or server restart. The caller holds s.mu.
func (s *ServerCore) bumpAllSettingsStampsLocked() {
	s.configStamp++
	s.devicesStamp++
	s.credentialsStamp++
	s.automationsStamp++
	s.kanbanStamp++
	s.workspaceStamp++
	s.worktreesStamp++
}

func (s *ServerCore) applyWorkspaceEventLocked(envelope protocol.EventEnvelope) {
	data, err := protocol.DecodeEventData(envelope.Type, protocol.EventVersion1, envelope.Data)
	if err != nil {
		return
	}
	switch payload := data.(type) {
	case *protocol.WorkspaceCreatedData:
		for _, workspace := range s.workspaces {
			if workspace.ID == payload.Workspace.ID {
				return
			}
		}
		s.workspaces = append(s.workspaces, payload.Workspace)
	case *protocol.WorkspaceUpdatedData:
		updated := payload.Workspace
		found := false
		for i, workspace := range s.workspaces {
			if workspace.ID == updated.ID {
				if workspace.Revision > updated.Revision {
					return
				}
				s.workspaces[i] = updated
				found = true
				break
			}
		}
		if !found {
			s.workspaces = append(s.workspaces, updated)
		}
	case *protocol.WorkspaceDeletedData:
		workspaceID := protocol.ID(payload.WorkspaceID)
		kept := s.workspaces[:0]
		for _, workspace := range s.workspaces {
			if workspace.ID != workspaceID {
				kept = append(kept, workspace)
			}
		}
		s.workspaces = kept
		s.summaries.items = sessionsWithoutWorkspace(s.summaries.items, workspaceID)
		for id, state := range s.sessions {
			if state.projection.Session.WorkspaceID == workspaceID {
				delete(s.sessions, id)
				delete(s.syncErrors, id)
			}
		}
		for id := range s.activity {
			known := false
			for _, state := range s.sessions {
				if state.projection.Session.ID == id {
					known = true
					break
				}
			}
			if !known {
				// Only sessions in this workspace were dropped above; keep
				// other workspaces' retained batches.
				for _, summary := range s.summaries.items {
					if summary.ID == id {
						known = true
						break
					}
				}
			}
			if !known {
				delete(s.activity, id)
			}
		}
	}
}

func sessionsWithoutWorkspace(sessions []protocol.Session, workspaceID protocol.ID) []protocol.Session {
	kept := sessions[:0]
	for _, session := range sessions {
		if session.WorkspaceID != workspaceID {
			kept = append(kept, session)
		}
	}
	return kept
}

// applySummaryLevelEventLocked updates an unfocused session's summary row
// and fires the intents transient asks and terminal executions always feed.
func (s *ServerCore) applySummaryLevelEventLocked(session protocol.ID, envelope protocol.EventEnvelope) {
	_, durable := envelope.Durable.Get()
	switch envelope.Type {
	case protocol.EventSessionCreated, protocol.EventSessionForked:
		s.upsertSummaryFromEventLocked(session, envelope)
	case protocol.EventSessionMoved:
		var moved protocol.SessionMovedData
		if decodeInto(envelope, &moved) {
			for i := range s.summaries.items {
				if s.summaries.items[i].ID == session {
					s.summaries.items[i].Directory = moved.Directory
					s.summaries.items[i].WorktreeRoot = protocol.OptString{}
					s.summaries.items[i].DirectoryAvailable = protocol.OptBool{}
					s.summaries.items[i].Updated = envelope.Created
				}
			}
			if st, ok := s.sessions[session]; ok {
				st.projection.Session.Directory = moved.Directory
				st.projection.Session.WorktreeRoot = protocol.OptString{}
				st.projection.Session.DirectoryAvailable = protocol.OptBool{}
			}
		}
	case protocol.EventSessionRenamed:
		var renamed protocol.SessionRenamedData
		if decodeInto(envelope, &renamed) {
			for i, item := range s.summaries.items {
				if item.ID == session {
					s.summaries.items[i].Title = renamed.Title
					s.summaries.items[i].Updated = envelope.Created
				}
			}
		}
	case protocol.EventSessionDeleted:
		s.summaries.remove(session)
		delete(s.sessions, session)
		delete(s.syncErrors, session)
		delete(s.activity, session)
		// The ask dies with its session: the summary badge must not
		// outlive the row it sat on.
		s.core.clearAttentionKind(s.id, session, AttentionApproval)
	case protocol.EventExecutionStarted:
		setSummaryStatus(session, s, protocol.SessionStatusBusy, envelope)
	case protocol.EventExecutionFailed:
		setSummaryStatus(session, s, protocol.SessionStatusFailed, envelope)
	case protocol.EventExecutionSucceeded, protocol.EventExecutionInterrupted:
		setSummaryStatus(session, s, protocol.SessionStatusIdle, envelope)
	case protocol.EventPermissionAsked:
		// The pending asks are the server's memory-only state, so their
		// events are transient on the feed: the intent rides the event,
		// whatever wire shape carries it. Opening the session repairs the
		// count from the projection's exact asks.
		var asked protocol.PermissionAskedData
		if decodeInto(envelope, &asked) {
			s.core.fireAttention(s, session, AttentionApproval, protocol.ID(asked.Request.ID))
		}
	case protocol.EventQuestionAsked:
		var asked protocol.QuestionAskedData
		if decodeInto(envelope, &asked) {
			s.core.fireAttention(s, session, AttentionApproval, protocol.ID(asked.Question.ID))
		}
	case protocol.EventPermissionReplied, protocol.EventPermissionCancelled,
		protocol.EventQuestionReplied, protocol.EventQuestionCancelled:
		// One ask's reply clears the session's intent; the summary level
		// carries no ask count, and a still-live sibling ask re-fires only
		// through a new event.
		s.core.clearAttentionKind(s.id, session, AttentionApproval)
	}
	if durable {
		switch envelope.Type {
		case protocol.EventExecutionSucceeded:
			s.core.fireAttention(s, session, AttentionExecutionFinished, "")
		case protocol.EventExecutionFailed:
			s.core.fireAttention(s, session, AttentionExecutionFailed, "")
		case protocol.EventExecutionInterrupted:
			s.core.fireAttention(s, session, AttentionExecutionInterrupted, "")
		case protocol.EventInboxEnqueued:
			var enqueued protocol.InboxEnqueuedData
			if decodeInto(envelope, &enqueued) && enqueued.SourceType == inboxSourceSubagent {
				s.core.fireAttention(s, session, AttentionSubagentReturned, "")
			}
		}
	}
}

// applyUnreadChangedLocked folds a transient session.unread.changed event
// into the summaries and any focused projection. A session one of this
// client's windows is watching right now is read by definition: the client
// opposes the marker with its own compare-and-clear read, so no shell ever
// shows an unread dot on the row the user has open.
func (s *ServerCore) applyUnreadChangedLocked(envelope protocol.EventEnvelope) {
	var changed protocol.SessionUnreadChangedData
	if !decodeInto(envelope, &changed) {
		return
	}
	session, ok := envelope.SessionID.Get()
	if !ok || session == "" {
		return
	}
	for i := range s.summaries.items {
		if s.summaries.items[i].ID == session {
			s.summaries.items[i].UnreadAt = optUnreadAt(changed.UnreadAt)
			break
		}
	}
	if state, ok := s.sessions[session]; ok {
		state.projection.Session.UnreadAt = optUnreadAt(changed.UnreadAt)
	}
	if changed.UnreadAt > 0 && s.isFocused(session) {
		if conn := s.conn; conn != nil {
			go func() {
				_, _ = conn.MarkSessionRead(context.Background(), session, changed.UnreadAt)
			}()
		}
	}
}

// markUnreadFromTerminalLocked is this client's writer half of the unread
// state: an execution that finished or failed outside the session the user
// has open becomes an unread marker, the way the reference shell turns a
// background terminal phase into one. An interrupted execution is the user's
// own stop and never marks, and a subagent child ends without its own unread
// row. The call leaves the owner goroutine, so it never blocks the event
// stream.
func (s *ServerCore) markUnreadFromTerminalLocked(session protocol.ID, at int64) {
	for _, summary := range s.summaries.items {
		if summary.ID != session {
			continue
		}
		if parent, ok := summary.ParentID.Get(); ok && parent != "" {
			return
		}
		if conn := s.conn; conn != nil {
			go func() {
				_, _ = conn.MarkSessionUnread(context.Background(), session, at)
			}()
		}
		return
	}
}

func optUnreadAt(at int64) protocol.OptInt64 {
	if at > 0 {
		return protocol.NewOptInt64(at)
	}
	return protocol.OptInt64{}
}

// upsertSummaryFromEventLocked adds an unfocused session's summary row from
// its created or forked event.
func (s *ServerCore) upsertSummaryFromEventLocked(session protocol.ID, envelope protocol.EventEnvelope) {
	summary := protocol.Session{
		ID:      session,
		Status:  protocol.SessionStatusIdle,
		Created: envelope.Created,
		Updated: envelope.Created,
	}
	switch envelope.Type {
	case protocol.EventSessionCreated:
		var created protocol.SessionCreatedData
		if !decodeInto(envelope, &created) {
			return
		}
		summary.WorkspaceID = protocol.ID(created.WorkspaceID)
		summary.Directory = created.Directory
		summary.Title = created.Title
		if created.ParentID != "" {
			summary.ParentID = protocol.NewOptID(protocol.ID(created.ParentID))
		}
		if created.Depth != 0 {
			summary.Depth = protocol.NewOptInt64(created.Depth)
		}
		if created.AgentID != "" {
			summary.AgentID = protocol.NewOptString(created.AgentID)
		}
	case protocol.EventSessionForked:
		var forked protocol.SessionForkedData
		if !decodeInto(envelope, &forked) {
			return
		}
		summary.WorkspaceID = protocol.ID(forked.WorkspaceID)
		summary.Directory = forked.Directory
		summary.Title = forked.Title
		if forked.AgentID != "" {
			summary.AgentID = protocol.NewOptString(forked.AgentID)
		}
	default:
		return
	}
	s.summaries.upsert(summary, s.core.limits.SummariesPerServer)
}

// decodeInto decodes a version-1 payload into its typed shape, reporting
// whether it did.
func decodeInto(envelope protocol.EventEnvelope, into protocol.EventData) bool {
	data, err := protocol.DecodeEventData(envelope.Type, protocol.EventVersion1, envelope.Data)
	if err != nil {
		return false
	}
	// Both point at the same concrete struct; the two-step assignment keeps
	// the types honest without a reflect round trip.
	switch from := data.(type) {
	case *protocol.SessionCreatedData:
		if target, ok := into.(*protocol.SessionCreatedData); ok {
			*target = *from
			return true
		}
	case *protocol.SessionForkedData:
		if target, ok := into.(*protocol.SessionForkedData); ok {
			*target = *from
			return true
		}
	case *protocol.SessionRenamedData:
		if target, ok := into.(*protocol.SessionRenamedData); ok {
			*target = *from
			return true
		}
	case *protocol.PermissionAskedData:
		if target, ok := into.(*protocol.PermissionAskedData); ok {
			*target = *from
			return true
		}
	case *protocol.QuestionAskedData:
		if target, ok := into.(*protocol.QuestionAskedData); ok {
			*target = *from
			return true
		}
	case *protocol.InboxEnqueuedData:
		if target, ok := into.(*protocol.InboxEnqueuedData); ok {
			*target = *from
			return true
		}
	case *protocol.SessionUnreadChangedData:
		if target, ok := into.(*protocol.SessionUnreadChangedData); ok {
			*target = *from
			return true
		}
	}
	return false
}

func setSummaryStatus(session protocol.ID, s *ServerCore, status protocol.SessionStatus, envelope protocol.EventEnvelope) {
	for i, item := range s.summaries.items {
		if item.ID == session {
			s.summaries.items[i].Status = status
			s.summaries.items[i].Updated = envelope.Created
		}
	}
}

// sessionStateLocked returns the session's state, creating an empty one when
// absent. The caller holds the store lock.
func (s *ServerCore) sessionStateLocked(id protocol.ID) *sessionState {
	state, ok := s.sessions[id]
	if !ok {
		state = &sessionState{}
		s.sessions[id] = state
	}
	return state
}

// projectionFromSync builds a projection from one sync read, bounding the
// messages.
func projectionFromSync(sync *protocol.SessionSync, limits Limits) SessionProjection {
	out := SessionProjection{
		Session:           sync.Session,
		Watermark:         sync.Watermark,
		Messages:          trimMessages(append([]protocol.Message(nil), sync.Messages...), limits),
		Inbox:             append([]protocol.InboxItem(nil), sync.Inbox...),
		Questions:         append([]protocol.Question(nil), sync.Questions...),
		Todos:             append([]protocol.TodoItem(nil), sync.Todos...),
		Compactions:       append([]protocol.Compaction(nil), sync.Compactions...),
		WorktreeMarkers:   append([]protocol.WorktreeMarker(nil), sync.WorktreeMarkers...),
		AlwaysUnavailable: map[protocol.ID]struct{}{},
	}
	for _, message := range out.Messages {
		if source := message.Source.Or(""); source != "" {
			if out.CommandSources == nil {
				out.CommandSources = map[protocol.ID]string{}
			}
			out.CommandSources[message.ID] = source
		}
	}
	if execution, ok := sync.Execution.Get(); ok {
		value := execution
		out.Execution = &value
	}
	if len(sync.TurnTimings) > 0 {
		out.TurnTimings = make(map[string]protocol.TurnTiming, len(sync.TurnTimings))
		for _, timing := range sync.TurnTimings {
			out.TurnTimings[string(timing.MessageID)] = timing
		}
	}
	if streaming, ok := sync.Streaming.Get(); ok {
		value := streaming
		out.Streaming = &value
	}
	for _, request := range out.Permissions {
		if request.Required {
			out.markAlwaysUnavailable(request.ID)
		}
	}
	// The sync's pending queue items ride with their messages: the queue
	// panel renders the joined text and attachments. The join is by the
	// item's message ID; the preview is keyed by the item's own ID.
	for _, item := range out.Inbox {
		if item.State != protocol.InboxStatePending {
			continue
		}
		for _, message := range out.Messages {
			if message.ID == item.MessageID {
				if out.InboxPreviews == nil {
					out.InboxPreviews = map[protocol.ID]InboxPreview{}
				}
				out.InboxPreviews[item.ID] = InboxPreview{
					Text:        message.Text,
					Attachments: append([]protocol.Attachment(nil), message.Attachments...),
				}
				break
			}
		}
	}
	return out
}

// retainRequestIDs keeps only the Always-disabled entries whose request is
// still pending.
func retainRequestIDs(keys map[protocol.ID]struct{}, requests []protocol.PermissionRequest) map[protocol.ID]struct{} {
	if len(keys) == 0 {
		return keys
	}
	live := make(map[protocol.ID]struct{}, len(requests))
	for _, request := range requests {
		live[request.ID] = struct{}{}
	}
	out := make(map[protocol.ID]struct{}, len(keys))
	for id := range keys {
		if _, ok := live[id]; ok {
			out[id] = struct{}{}
		}
	}
	return out
}
