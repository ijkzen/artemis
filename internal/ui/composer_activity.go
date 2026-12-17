package ui

import (
	"context"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui"
)

// The composer's activity capsule: the shared clientui pill summarizes the
// session's background jobs and subagent child sessions, and the desktop
// shell owns its popover identity, stop requests, and the job-output dialog.

// pruneActivityPending drops pending stop marks whose item the projection
// has already settled, so a finished row can never stay disabled.
func (co *composer) pruneActivityPending() {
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
func (co *composer) activityPopoverOverlay(c *ui.Context, capsule ui.Element) {
	now := time.Now()
	view := clientui.DeriveActivity(co.activity)
	if view.Running > 0 {
		// The running rows carry live elapsed text; one tick a second keeps
		// that text honest while the panel is open.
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

func (co *composer) cancelActivityJob(job clientcore.ActivityJob) {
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

func (co *composer) cancelActivitySubagent(agent clientcore.ActivitySubagent) {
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

// clearActivityJobStop clears one pending stop mark after a failed request.
func (co *composer) clearActivityJobStop(id string) { delete(co.activityPendingJobs, id) }

// clearActivitySubagentStop clears one pending stop mark after a failed
// request.
func (co *composer) clearActivitySubagentStop(id string) {
	delete(co.activityPendingSubagents, id)
}

// cancelActivityJob posts the job's cancel; a failed request releases the
// row's pending mark, and a successful one is settled by job.updated.
func (d *Desktop) cancelActivityJob(job clientcore.ActivityJob) {
	server, proj, ok := d.activeSession()
	if !ok {
		d.composer.clearActivityJobStop(job.ID)
		return
	}
	go func() {
		err := server.Connection().CancelJob(context.Background(), proj.Session.ID,
			clientcore.ParseID(job.ID))
		if err != nil {
			d.onMain(func() { d.composer.clearActivityJobStop(job.ID) })
		}
	}()
}

// cancelActivitySubagent interrupts the child session; a failed request
// releases the row's pending mark and a successful one is settled by the
// child's terminal execution event.
func (d *Desktop) cancelActivitySubagent(agent clientcore.ActivitySubagent) {
	server, _, ok := d.activeSession()
	if !ok {
		d.composer.clearActivitySubagentStop(agent.ChildSessionID)
		return
	}
	go func() {
		if err := <-server.Interrupt(context.Background(), clientcore.ParseID(agent.ChildSessionID)); err != nil {
			d.onMain(func() { d.composer.clearActivitySubagentStop(agent.ChildSessionID) })
		}
	}()
}

// openActivitySubagent opens the child session in a read-only side pane tab,
// matching ZCode's subagent side tab; the main conversation stays put.
func (d *Desktop) openActivitySubagent(agent clientcore.ActivitySubagent) {
	d.openPaneSubagent(agent)
}

// The job-output dialog's state, UI-thread only like the failure banner's.
// openActivityJob starts a detail fetch tagged with jobOutputSeq so a late
// answer for a closed or replaced job cannot land in the shown dialog.
type desktopJobOutput struct {
	open       bool
	seq        uint64
	session    string
	job        clientcore.ActivityJob
	detail     *clientcore.JobDetail
	loading    bool
	err        string
	cancelBusy bool
}

// openActivityJob opens the shared output dialog on one background job and
// fetches its bounded output.
func (d *Desktop) openActivityJob(job clientcore.ActivityJob) {
	server, proj, ok := d.activeSession()
	if !ok {
		return
	}
	seq := d.jobOutput.seq + 1
	d.jobOutput = desktopJobOutput{
		open: true, seq: seq, session: string(proj.Session.ID), job: job, loading: true,
	}
	go func() {
		detail, err := server.Connection().GetJob(context.Background(),
			proj.Session.ID, clientcore.ParseID(job.ID))
		d.onMain(func() {
			if d.jobOutput.seq != seq || !d.jobOutput.open {
				return
			}
			d.jobOutput.loading = false
			if err != nil {
				d.jobOutput.err = err.Error()
				return
			}
			d.jobOutput.detail = detail
			d.jobOutput.job.Command = detail.Command
			d.jobOutput.job.Status = activityJobResultOf(string(detail.Status))
			d.jobOutput.job.StartedAt = detail.Started
			d.jobOutput.job.EndedAt = detail.Ended.Or(0)
		})
	}()
}

// activityJobResultOf maps a wire job status onto the capsule's result
// vocabulary for the dialog's status line.
func activityJobResultOf(status string) clientcore.ActivityResult {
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

// jobOutputDialogView shows the shared background-task output modal while
// one is open. The backdrop, Escape, and close button all dismiss it.
func (d *Desktop) jobOutputDialogView(c *ui.Context) {
	if !d.jobOutput.open {
		return
	}
	// The dialog's status follows the projection while it is open: a job
	// that finishes or is cancelled updates its status line, and a settled
	// job clears the dialog's pending cancel mark.
	if _, proj, ok := d.activeSession(); ok && string(proj.Session.ID) == d.jobOutput.session {
		for _, job := range proj.Activity.Jobs {
			if job.ID != d.jobOutput.job.ID || job.Status == d.jobOutput.job.Status {
				continue
			}
			d.jobOutput.job.Status = job.Status
			d.jobOutput.job.EndedAt = job.EndedAt
			if job.Status != clientcore.ActivityRunning {
				d.jobOutput.cancelBusy = false
			}
		}
	}
	open := true
	opts := clientui.JobOutputDialogOptions{
		Command:       d.jobOutput.job.Command,
		Status:        d.jobOutput.job.Status,
		StartedAt:     d.jobOutput.job.StartedAt,
		EndedAt:       d.jobOutput.job.EndedAt,
		Output:        "",
		Loaded:        d.jobOutput.detail != nil,
		Loading:       d.jobOutput.loading,
		Error:         d.jobOutput.err,
		PendingCancel: d.jobOutput.cancelBusy,
		OnCancel: func() {
			if d.jobOutput.cancelBusy {
				return
			}
			d.jobOutput.cancelBusy = true
			d.cancelActivityJob(d.jobOutput.job)
		},
	}
	if detail := d.jobOutput.detail; detail != nil {
		opts.Output = detail.Output
		opts.Truncated = detail.Truncated
	}
	dismissed := clientui.JobOutputDialog(c, "job-output", &open, opts)
	if dismissed || !open {
		d.jobOutput.open = false
		d.jobOutput.detail = nil
	}
}
