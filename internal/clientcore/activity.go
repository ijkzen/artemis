package clientcore

import "github.com/ijkzen/artemis/protocol"

// ActivityResult is one activity item's lifecycle state in the composer's
// activity capsule: a background shell job or a subagent child session.
type ActivityResult string

// Activity item states. A stopped item stays in the detail list but carries
// no count, matching the reference's activity capsule.
const (
	ActivityRunning   ActivityResult = "running"
	ActivityCompleted ActivityResult = "completed"
	ActivityFailed    ActivityResult = "failed"
	ActivityStopped   ActivityResult = "stopped"
)

// ActivityJob is one background shell job the activity capsule tracks.
type ActivityJob struct {
	ID          string
	Command     string
	Status      ActivityResult
	StartedAt   int64
	EndedAt     int64
	TimedOut    bool
	OutputBytes int64
}

// ActivitySubagent is one child session the activity capsule tracks. The
// title is the child session's title, and the identity is its session ID.
type ActivitySubagent struct {
	ChildSessionID string
	Title          string
	Status         ActivityResult
	StartedAt      int64
	EndedAt        int64
}

// SessionActivity is the live batch the composer's activity capsule shows:
// background shell jobs and direct subagent child sessions, running and
// ended. It is a client projection of the session's job.updated events,
// child-session execution events, and the jobs carried by a sync read.
type SessionActivity struct {
	Jobs      []ActivityJob
	Subagents []ActivitySubagent
	// SummaryDismissedAt is the creation time of the last real user prompt
	// admitted to the session. Ended items whose EndedAt is at or before it
	// stay out of the detail list; they keep counting until a new activity
	// starts and advances the batch boundary.
	SummaryDismissedAt int64
}

// HasContent reports whether the capsule has anything to show: a running
// item or a visible ended item. Ended items hidden by the user-message
// boundary do not show on their own.
func (a SessionActivity) HasContent() bool {
	for _, job := range a.Jobs {
		if job.Status == ActivityRunning || !a.hidden(job.EndedAt) {
			return true
		}
	}
	for _, agent := range a.Subagents {
		if agent.Status == ActivityRunning || !a.hidden(agent.EndedAt) {
			return true
		}
	}
	return false
}

// hidden reports whether an ended item predates the current user-message
// boundary.
func (a SessionActivity) hidden(endedAt int64) bool {
	return a.SummaryDismissedAt > 0 && endedAt <= a.SummaryDismissedAt
}

// noteActivityStarted advances the batch when an item begins running after
// a user message dismissed the previous batch: the dismissed ended items
// leave the batch so their counts reset.
func (a *SessionActivity) noteActivityStarted() {
	if a.SummaryDismissedAt <= 0 {
		return
	}
	cutoff := a.SummaryDismissedAt
	jobs := a.Jobs[:0]
	for _, job := range a.Jobs {
		if job.Status == ActivityRunning || job.EndedAt > cutoff {
			jobs = append(jobs, job)
		}
	}
	a.Jobs = jobs
	agents := a.Subagents[:0]
	for _, agent := range a.Subagents {
		if agent.Status == ActivityRunning || agent.EndedAt > cutoff {
			agents = append(agents, agent)
		}
	}
	a.Subagents = agents
	a.SummaryDismissedAt = 0
}

// upsertJob records one job snapshot in the batch. A terminal status ends
// the job; a running snapshot starts a new activity only when the job was
// not already running.
func (a *SessionActivity) upsertJob(job ActivityJob, announce bool) {
	for i := range a.Jobs {
		if a.Jobs[i].ID != job.ID {
			continue
		}
		wasRunning := a.Jobs[i].Status == ActivityRunning
		a.Jobs[i] = job
		if job.Status == ActivityRunning && !wasRunning && announce {
			a.noteActivityStarted()
		}
		return
	}
	if job.Status == ActivityRunning && announce {
		a.noteActivityStarted()
	}
	a.Jobs = append(a.Jobs, job)
}

// upsertSubagent records one child session's state in the batch. A running
// snapshot starts a new activity unless the child was already running.
func (a *SessionActivity) upsertSubagent(agent ActivitySubagent, announce bool) {
	for i := range a.Subagents {
		if a.Subagents[i].ChildSessionID != agent.ChildSessionID {
			continue
		}
		wasRunning := a.Subagents[i].Status == ActivityRunning
		a.Subagents[i] = agent
		if agent.Status == ActivityRunning && !wasRunning && announce {
			a.noteActivityStarted()
		}
		return
	}
	if agent.Status == ActivityRunning && announce {
		a.noteActivityStarted()
	}
	a.Subagents = append(a.Subagents, agent)
}

// activityResult maps a job status onto the capsule's result vocabulary.
func activityJobResult(status protocol.JobStatus) ActivityResult {
	switch status {
	case protocol.JobStatusRunning:
		return ActivityRunning
	case protocol.JobStatusCompleted:
		return ActivityCompleted
	case protocol.JobStatusFailed:
		return ActivityFailed
	default:
		return ActivityStopped
	}
}

// activityJobFromSummary converts a wire job summary into the capsule's
// activity row.
func activityJobFromSummary(job protocol.JobSummary) ActivityJob {
	return ActivityJob{
		ID:          string(job.ID),
		Command:     job.Command,
		Status:      activityJobResult(job.Status),
		StartedAt:   job.Started,
		EndedAt:     job.Ended.Or(0),
		TimedOut:    job.TimedOut,
		OutputBytes: job.OutputBytes,
	}
}

// activityJobFromEvent converts a job.updated payload into the capsule's
// activity row.
func activityJobFromEvent(job *protocol.JobUpdatedData) ActivityJob {
	endedAt := job.EndedAt
	if job.Status == string(protocol.JobStatusRunning) {
		endedAt = 0
	}
	result := ActivityStopped
	switch protocol.JobStatus(job.Status) {
	case protocol.JobStatusRunning:
		result = ActivityRunning
	case protocol.JobStatusCompleted:
		result = ActivityCompleted
	case protocol.JobStatusFailed:
		result = ActivityFailed
	}
	return ActivityJob{
		ID:        job.JobID,
		Command:   job.Command,
		Status:    result,
		StartedAt: job.StartedAt,
		EndedAt:   endedAt,
	}
}

// applyActivityEvent updates one focused session's activity projection from
// its own events: job updates and real user prompt admission. It reports
// whether the activity changed.
func (sp *SessionProjection) applyActivityEvent(payload any, created int64) bool {
	switch event := payload.(type) {
	case *protocol.JobUpdatedData:
		job := activityJobFromEvent(event)
		// A job.updated event that names another session is not ours.
		if event.SessionID != "" && event.SessionID != string(sp.Session.ID) {
			return false
		}
		sp.Activity.upsertJob(job, true)
		return true
	case *protocol.InboxEnqueuedData:
		// Only a real user prompt admitted by the session closes the
		// previous batch's detail list; completion notes from jobs and
		// subagents are system input and leave it alone.
		if event.SourceType == "job" || event.SourceType == "subagent" {
			return false
		}
		sp.Activity.SummaryDismissedAt = created
		return true
	}
	return false
}

// copyActivity deep-copies the activity's slices so a saved batch never
// aliases a projection that later events replace.
func copyActivity(a SessionActivity) SessionActivity {
	out := a
	out.Jobs = append([]ActivityJob(nil), a.Jobs...)
	out.Subagents = append([]ActivitySubagent(nil), a.Subagents...)
	return out
}

// activitySubagentFromSync converts a sync read's durable subagent row into
// the capsule's activity row.
func activitySubagentFromSync(item protocol.SubagentActivity) ActivitySubagent {
	status := ActivityStopped
	switch item.Status {
	case protocol.SubagentActivityStatusRunning:
		status = ActivityRunning
	case protocol.SubagentActivityStatusCompleted:
		status = ActivityCompleted
	case protocol.SubagentActivityStatusFailed:
		status = ActivityFailed
	}
	return ActivitySubagent{
		ChildSessionID: string(item.ChildSessionID),
		Title:          item.Title,
		Status:         status,
		StartedAt:      item.StartedAt,
		EndedAt:        item.EndedAt.Or(0),
	}
}

// mergeSyncedActivity folds one sync read into a session's activity batch.
// Previous activity survives a focus switch or reconnect; the sync's jobs
// are the server's current memory list, so they replace the job rows while a
// newly started job advances the dismissed boundary. When the sync carries
// durable subagent rows they are authoritative for the batch; an older
// server without the field falls back to the summary list's busy children.
func mergeSyncedActivity(previous SessionActivity, had bool, jobs []protocol.JobSummary, syncedSubagents []protocol.SubagentActivity, subagentsSynced bool, summaries []protocol.Session, sessionID protocol.ID) SessionActivity {
	var syncedAgents []ActivitySubagent
	if subagentsSynced {
		syncedAgents = make([]ActivitySubagent, 0, len(syncedSubagents))
		for _, item := range syncedSubagents {
			syncedAgents = append(syncedAgents, activitySubagentFromSync(item))
		}
	}
	if !had {
		var out SessionActivity
		for _, job := range jobs {
			out.Jobs = append(out.Jobs, activityJobFromSummary(job))
		}
		if subagentsSynced {
			out.Subagents = syncedAgents
			return out
		}
		for _, summary := range summaries {
			parent, ok := summary.ParentID.Get()
			if !ok || parent != sessionID || summary.Status != protocol.SessionStatusBusy {
				continue
			}
			out.Subagents = append(out.Subagents, ActivitySubagent{
				ChildSessionID: string(summary.ID),
				Title:          summary.Title,
				Status:         ActivityRunning,
				StartedAt:      summary.Updated,
			})
		}
		return out
	}

	out := copyActivity(previous)
	cutoff := out.SummaryDismissedAt
	restarted := false
	// Reconcile the job rows with the server's current list. A job absent
	// from the sync is no longer in the server's memory (forgotten past the
	// cap or lost to a restart), so its row leaves the batch.
	nextJobs := make([]ActivityJob, 0, len(jobs))
	for _, raw := range jobs {
		job := activityJobFromSummary(raw)
		oldIndex := -1
		for i := range previous.Jobs {
			if previous.Jobs[i].ID == job.ID {
				oldIndex = i
				break
			}
		}
		if oldIndex < 0 {
			if job.Status != ActivityRunning && out.SummaryDismissedAt > 0 {
				// A terminal job from a batch already dismissed is history.
				continue
			}
			if job.Status == ActivityRunning {
				restarted = true
			}
			nextJobs = append(nextJobs, job)
			continue
		}
		old := previous.Jobs[oldIndex]
		if job.Status == ActivityRunning && old.Status != ActivityRunning {
			restarted = true
		}
		if job.Status != ActivityRunning && job.EndedAt == 0 {
			job.EndedAt = old.EndedAt
		}
		nextJobs = append(nextJobs, job)
	}
	if restarted {
		kept := nextJobs[:0]
		for _, job := range nextJobs {
			if job.Status == ActivityRunning || job.EndedAt > cutoff {
				kept = append(kept, job)
			}
		}
		nextJobs = kept
		out.noteActivityStarted()
	}
	out.Jobs = nextJobs

	if subagentsSynced {
		// The durable rows are authoritative: the server already filtered
		// ended children to the current batch. A newly running child still
		// advances the dismissed boundary, as the live event would.
		subagentRestarted := false
		for _, next := range syncedAgents {
			if next.Status != ActivityRunning {
				continue
			}
			wasRunning := false
			for _, old := range previous.Subagents {
				if old.ChildSessionID == next.ChildSessionID && old.Status == ActivityRunning {
					wasRunning = true
					break
				}
			}
			if !wasRunning {
				subagentRestarted = true
				break
			}
		}
		if subagentRestarted {
			out.noteActivityStarted()
		}
		out.Subagents = syncedAgents
		return out
	}

	// Running children come from the summary list; a child already recorded
	// as running keeps its row identity, and a newly busy child starts work.
	busy := map[string]bool{}
	for _, summary := range summaries {
		parent, ok := summary.ParentID.Get()
		if !ok || parent != sessionID || summary.Status != protocol.SessionStatusBusy {
			continue
		}
		busy[string(summary.ID)] = true
		existing := -1
		for i := range out.Subagents {
			if out.Subagents[i].ChildSessionID == string(summary.ID) {
				existing = i
				break
			}
		}
		if existing >= 0 {
			if out.Subagents[existing].Status != ActivityRunning {
				out.noteActivityStarted()
			}
			out.Subagents[existing].Status = ActivityRunning
			out.Subagents[existing].Title = summary.Title
			out.Subagents[existing].StartedAt = summary.Updated
			out.Subagents[existing].EndedAt = 0
			continue
		}
		if out.SummaryDismissedAt > 0 {
			out.noteActivityStarted()
		}
		out.Subagents = append(out.Subagents, ActivitySubagent{
			ChildSessionID: string(summary.ID),
			Title:          summary.Title,
			Status:         ActivityRunning,
			StartedAt:      summary.Updated,
		})
	}
	// A tracked running child the summary now shows idle finished while this
	// client was away: settle it rather than leaving a running row forever.
	for i := range out.Subagents {
		if out.Subagents[i].Status != ActivityRunning || busy[out.Subagents[i].ChildSessionID] {
			continue
		}
		for _, summary := range summaries {
			if summary.ID != protocol.ID(out.Subagents[i].ChildSessionID) {
				continue
			}
			if summary.Status != protocol.SessionStatusBusy {
				out.Subagents[i].Status = ActivityStopped
				out.Subagents[i].EndedAt = summary.Updated
			}
			break
		}
	}
	return out
}

// applyChildActivity folds one child session's lifecycle event into its
// parent's activity batch.
func applyChildActivity(a *SessionActivity, child protocol.ID, envelope protocol.EventEnvelope, title string) {
	switch envelope.Type {
	case protocol.EventExecutionStarted:
		a.upsertSubagent(ActivitySubagent{
			ChildSessionID: string(child),
			Title:          title,
			Status:         ActivityRunning,
			StartedAt:      envelope.Created,
		}, true)
	case protocol.EventExecutionSucceeded:
		settleChildActivity(a, child, title, ActivityCompleted, envelope.Created)
	case protocol.EventExecutionFailed:
		settleChildActivity(a, child, title, ActivityFailed, envelope.Created)
	case protocol.EventExecutionInterrupted:
		settleChildActivity(a, child, title, ActivityStopped, envelope.Created)
	case protocol.EventSessionRenamed:
		var renamed protocol.SessionRenamedData
		if decodeInto(envelope, &renamed) {
			for i := range a.Subagents {
				if a.Subagents[i].ChildSessionID == string(child) {
					a.Subagents[i].Title = renamed.Title
				}
			}
		}
	case protocol.EventSessionDeleted:
		for i := range a.Subagents {
			if a.Subagents[i].ChildSessionID == string(child) &&
				a.Subagents[i].Status == ActivityRunning {
				a.Subagents[i].Status = ActivityStopped
				a.Subagents[i].EndedAt = envelope.Created
			}
		}
	}
}

// settleChildActivity moves one tracked child from running to its terminal
// result. A child that was never tracked as running is not added after the
// fact: its history predates this batch.
func settleChildActivity(a *SessionActivity, child protocol.ID, title string,
	result ActivityResult, endedAt int64) {
	for i := range a.Subagents {
		if a.Subagents[i].ChildSessionID != string(child) {
			continue
		}
		if a.Subagents[i].Title == "" {
			a.Subagents[i].Title = title
		}
		a.Subagents[i].Status = result
		a.Subagents[i].EndedAt = endedAt
		return
	}
}

// applyChildActivityLocked routes one unfocused child session's lifecycle
// events into its parent's activity batch: the focused projection when the
// parent is open, and the retained batch when the user is viewing another
// session. The caller holds the store lock.
func (s *ServerCore) applyChildActivityLocked(child protocol.ID, envelope protocol.EventEnvelope) {
	var parent protocol.ID
	title := ""
	for _, summary := range s.summaries.items {
		if summary.ID == child {
			if id, ok := summary.ParentID.Get(); ok {
				parent = id
				title = summary.Title
			}
			break
		}
	}
	if parent == "" {
		return
	}
	if parentState, ok := s.sessions[parent]; ok {
		applyChildActivity(&parentState.projection.Activity, child, envelope, title)
		s.activity[parent] = copyActivity(parentState.projection.Activity)
		return
	}
	if stored, ok := s.activity[parent]; ok {
		applyChildActivity(&stored, child, envelope, title)
		s.activity[parent] = stored
	}
}
