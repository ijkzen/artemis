package mobileui

import (
	"context"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// The mobile shell's activity capsule: the shared clientui pill summarizes
// the session's background jobs and subagent child sessions, and this shell
// owns its popover identity, stop requests, and the job-output dialog.

// pruneActivityPending drops pending stop marks whose item the projection
// has already settled.
func (co *mobileComposer) pruneActivityPending() {
	for id := range co.activityPendingJobs {
		running := false
		for _, job := range co.activity.Jobs {
			if job.ID == id && job.Status == clientcore.ActivityRunning {
				running = true
				break
			}
		}
		if !running {
			delete(co.activityPendingJobs, id)
		}
	}
	for id := range co.activityPendingSubagents {
		running := false
		for _, agent := range co.activity.Subagents {
			if agent.ChildSessionID == id && agent.Status == clientcore.ActivityRunning {
				running = true
				break
			}
		}
		if !running {
			delete(co.activityPendingSubagents, id)
		}
	}
}

// activityPopoverOverlay floats the aggregated activity rows above the
// capsule through the shared status panel.
func (co *mobileComposer) activityPopoverOverlay(c *ui.Context, capsule ui.Element) {
	now := time.Now()
	view := clientui.DeriveActivity(co.activity)
	if view.Running > 0 {
		c.After(time.Second)
	}
	clientui.ActivityPopoverOverlay(c, capsule, clientui.ActivityPopoverOptions{
		Activity:             co.activity,
		Now:                  now,
		PendingJobStops:      co.activityPendingJobs,
		PendingSubagentStops: co.activityPendingSubagents,
		OnDismiss:            func() { co.activityOpen = false },
		OnCancelJob:          co.cancelActivityJob,
		OnOpenJob: func(job clientcore.ActivityJob) {
			co.activityOpen = false
			if action := co.actions.Activity.OnOpenJob; action != nil {
				action(job)
			}
		},
		OnCancelSubagent: co.cancelActivitySubagent,
		OnOpenSubagent: func(agent clientcore.ActivitySubagent) {
			co.activityOpen = false
			if action := co.actions.Activity.OnOpenSubagent; action != nil {
				action(agent)
			}
		},
	})
}

func (co *mobileComposer) cancelActivityJob(job clientcore.ActivityJob) {
	if co.activityPendingJobs == nil {
		co.activityPendingJobs = map[string]bool{}
	}
	if co.activityPendingJobs[job.ID] {
		return
	}
	co.activityPendingJobs[job.ID] = true
	if action := co.actions.Activity.OnCancelJob; action != nil {
		action(job)
	}
}

func (co *mobileComposer) cancelActivitySubagent(agent clientcore.ActivitySubagent) {
	if co.activityPendingSubagents == nil {
		co.activityPendingSubagents = map[string]bool{}
	}
	if co.activityPendingSubagents[agent.ChildSessionID] {
		return
	}
	co.activityPendingSubagents[agent.ChildSessionID] = true
	if action := co.actions.Activity.OnCancelSubagent; action != nil {
		action(agent)
	}
}

func (co *mobileComposer) clearActivityJobStop(id string) { delete(co.activityPendingJobs, id) }

func (co *mobileComposer) clearActivitySubagentStop(id string) {
	delete(co.activityPendingSubagents, id)
}

func (m *Mobile) cancelActivityJob(job clientcore.ActivityJob) {
	server, proj, ok := m.activeSession()
	if !ok {
		m.composer.clearActivityJobStop(job.ID)
		return
	}
	go func() {
		err := server.Connection().CancelJob(context.Background(), proj.Session.ID,
			clientcore.ParseID(job.ID))
		if err != nil {
			m.onMain(func() { m.composer.clearActivityJobStop(job.ID) })
		}
	}()
}

func (m *Mobile) cancelActivitySubagent(agent clientcore.ActivitySubagent) {
	server, _, ok := m.activeSession()
	if !ok {
		m.composer.clearActivitySubagentStop(agent.ChildSessionID)
		return
	}
	go func() {
		if err := <-server.Interrupt(context.Background(), clientcore.ParseID(agent.ChildSessionID)); err != nil {
			m.onMain(func() { m.composer.clearActivitySubagentStop(agent.ChildSessionID) })
		}
	}()
}

// openActivitySubagent opens the child session: on a tablet the right
// panel carries its read-only conversation alongside the parent's, the
// desktop side pane's parity; on a phone the child's own page opens, the
// navigation pattern a narrow screen affords.
func (m *Mobile) openActivitySubagent(agent clientcore.ActivitySubagent) {
	_, proj, ok := m.activeSession()
	if !ok {
		return
	}
	m.mu.Lock()
	tablet := m.viewWidth >= tabletMinWidth
	m.mu.Unlock()
	if tablet {
		m.openPanelSubagent(agent.ChildSessionID, agent.Title)
		return
	}
	m.selectSession(string(proj.Session.WorkspaceID), agent.ChildSessionID)
}

type mobileJobOutput struct {
	open       bool
	seq        uint64
	session    string
	job        clientcore.ActivityJob
	detail     *clientcore.JobDetail
	loading    bool
	err        string
	cancelBusy bool
}

func (m *Mobile) openActivityJob(job clientcore.ActivityJob) {
	server, proj, ok := m.activeSession()
	if !ok {
		return
	}
	seq := m.jobDialog.seq + 1
	m.jobDialog = mobileJobOutput{
		open: true, seq: seq, session: string(proj.Session.ID), job: job, loading: true,
	}
	go func() {
		detail, err := server.Connection().GetJob(context.Background(),
			proj.Session.ID, clientcore.ParseID(job.ID))
		m.onMain(func() {
			if m.jobDialog.seq != seq || !m.jobDialog.open {
				return
			}
			m.jobDialog.loading = false
			if err != nil {
				m.jobDialog.err = err.Error()
				return
			}
			m.jobDialog.detail = detail
			m.jobDialog.job.Command = detail.Command
			m.jobDialog.job.Status = mobileJobResultOf(string(detail.Status))
			m.jobDialog.job.StartedAt = detail.Started
			m.jobDialog.job.EndedAt = detail.Ended.Or(0)
		})
	}()
}

func mobileJobResultOf(status string) clientcore.ActivityResult {
	switch status {
	case "running":
		return clientcore.ActivityRunning
	case "completed":
		return clientcore.ActivityCompleted
	case "failed":
		return clientcore.ActivityFailed
	default:
		return clientcore.ActivityStopped
	}
}

func (m *Mobile) jobOutputDialogView(c *ui.Context) {
	if !m.jobDialog.open {
		return
	}
	if _, proj, ok := m.activeSession(); ok && string(proj.Session.ID) == m.jobDialog.session {
		for _, job := range proj.Activity.Jobs {
			if job.ID != m.jobDialog.job.ID || job.Status == m.jobDialog.job.Status {
				continue
			}
			m.jobDialog.job.Status = job.Status
			m.jobDialog.job.EndedAt = job.EndedAt
			if job.Status != clientcore.ActivityRunning {
				m.jobDialog.cancelBusy = false
			}
		}
	}
	open := true
	opts := clientui.JobOutputDialogOptions{
		Command:       m.jobDialog.job.Command,
		Status:        m.jobDialog.job.Status,
		StartedAt:     m.jobDialog.job.StartedAt,
		EndedAt:       m.jobDialog.job.EndedAt,
		Loaded:        m.jobDialog.detail != nil,
		Loading:       m.jobDialog.loading,
		Error:         m.jobDialog.err,
		PendingCancel: m.jobDialog.cancelBusy,
		OnCancel: func() {
			if m.jobDialog.cancelBusy {
				return
			}
			m.jobDialog.cancelBusy = true
			m.cancelActivityJob(m.jobDialog.job)
		},
	}
	if detail := m.jobDialog.detail; detail != nil {
		opts.Output = detail.Output
		opts.Truncated = detail.Truncated
	}
	dismissed := clientui.JobOutputDialog(c, "job-output", &open, opts)
	if dismissed || !open {
		m.jobDialog.open = false
		m.jobDialog.detail = nil
	}
}
