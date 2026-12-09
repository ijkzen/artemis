package mobileui

import (
	"context"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clientcore"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The jobs page: one session's background jobs, oldest first, each with its
// state and — opened — its recent output and its cancel.

// jobList is one session's fetched jobs, with the details their outputs
// opened and the error the last fetch reported.
type jobList struct {
	items  []clientcore.JobSummary
	detail map[string]*clientcore.JobDetail
	err    string
}

// openJobs pushes the jobs page for the open session.
func (m *Mobile) openJobs() {
	server, proj, ok := m.activeSession()
	if !ok {
		return
	}
	top := m.topRoute()
	m.pushRoute(route{kind: routeJobs, workspace: top.workspace, session: proj.Session.ID})
	m.fetchJobs(server, string(proj.Session.ID))
}

// fetchJobs reads one session's jobs, once per entry: the tried mark goes on
// before the fetch leaves, so a rebuild during the fetch does not start a
// second one, and a failed fetch takes the mark back off, so a later entry
// retries.
func (m *Mobile) fetchJobs(server *clientcore.ServerCore, sessionID string) {
	m.mu.Lock()
	if m.jobsTried == nil {
		m.jobsTried = map[string]bool{}
	}
	tried := m.jobsTried[sessionID]
	if !tried {
		m.jobsTried[sessionID] = true
	}
	m.mu.Unlock()
	if tried {
		return
	}
	go func() {
		list, err := server.Connection().ListJobs(context.Background(), clientcore.ParseID(sessionID))
		m.onMain(func() {
			m.mu.Lock()
			fresh := jobList{detail: map[string]*clientcore.JobDetail{}}
			if err != nil {
				fresh.err = err.Error()
				delete(m.jobsTried, sessionID)
			} else {
				fresh.items = list.Items
			}
			if m.jobs == nil {
				m.jobs = map[string]jobList{}
			}
			m.jobs[sessionID] = fresh
			m.mu.Unlock()
		})
	}()
}

// jobsView builds the jobs page for the stack's current session.
func (m *Mobile) jobsView(c *ui.Context) {
	t := c.Theme()
	top := m.topRoute()
	m.mu.Lock()
	state := m.jobs[string(top.session)]
	m.mu.Unlock()
	ui.Column(c.Key("jobs-page")).Fill().Background(t.Background).Children(func() {
		ui.Row(c.Key("jobs-header")).Height(pageHeaderHeight).Padding(0, 12).Gap(8).
			AlignItems(ui.Center).
			BorderWidth(0, 0, 1, 0).BorderColor(t.Border).
			Children(func() {
				if ui.Button(c, "").Label(msg(c, "common.back", nil)).Children(func() {
					ui.Icon(c, icons.ArrowLeft)
				}).Clicked() {
					m.popRoute()
				}
				ui.Text(c, msg(c, "mobile.jobs.title", nil)).Bold()
			})
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).Padding(12, 16).Gap(8).FillWidth().Children(func() {
				switch {
				case state.err != "":
					ui.Text(c, state.err).TextColor(t.Danger)
				case len(state.items) == 0:
					ui.Text(c, msg(c, "mobile.jobs.none", nil)).TextColor(t.TextMuted)
				default:
					for _, job := range state.items {
						job := job
						m.jobRow(c, top.session, job)
					}
				}
			})
		})
	})
}

// jobRow is one job's row: command, state, and duration; opened, its recent
// output and its cancel.
func (m *Mobile) jobRow(c *ui.Context, session clientcore.ID, job clientcore.JobSummary) {
	t := c.Theme()
	open := m.jobsOpen == string(job.ID)
	ui.Column(c.Key("job-"+string(job.ID))).FillWidth().Padding(10, 12).Gap(4).
		Background(t.Surface).Radius(8).
		Role(ui.RoleListItem).Label(msg(c, "mobile.jobs.row", map[string]any{"command": job.Command})).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Column(c).Gap(2).Grow(1).Children(func() {
				ui.Text(c, job.Command)
				ui.Text(c, jobStatusLine(c, job)).TextColor(t.TextMuted).FontSize(12)
			})
			expand := msg(c, "mobile.jobs.open", nil)
			if open {
				expand = msg(c, "mobile.jobs.close", nil)
			}
			if ui.Button(c, expand).Label(msg(c, "mobile.jobs.output", nil)).Clicked() {
				m.toggleJobOutput(job)
			}
			if string(job.Status) == "running" {
				if ui.Button(c, msg(c, "common.cancel", nil)).
					Label(msg(c, "mobile.jobs.cancelHint", nil)).Clicked() {
					m.cancelJob(session, job.ID)
				}
			}
		})
		if open {
			m.jobOutput(c, session, job)
		}
	})
}

// jobStatusLine is a job's state line: the status, its duration or exit, and
// the timeout marks.
func jobStatusLine(c *ui.Context, job clientcore.JobSummary) string {
	line := jobStatusText(c, string(job.Status))
	if ended, ok := job.Ended.Get(); ok {
		line += " · " + relativeTime(c, ended)
	}
	if job.TimedOut {
		line += " · " + msg(c, "mobile.jobs.timedOut", nil)
	}
	return line
}

// jobStatusText is a job's status in the user's words.
func jobStatusText(c *ui.Context, status string) string {
	switch status {
	case "running":
		return msg(c, "mobile.jobs.running", nil)
	case "completed":
		return msg(c, "mobile.jobs.completed", nil)
	case "failed":
		return msg(c, "mobile.jobs.failed", nil)
	case "cancelled":
		return msg(c, "mobile.jobs.cancelled", nil)
	}
	return status
}

// toggleJobOutput opens or closes one job's output, fetching the detail the
// first time.
func (m *Mobile) toggleJobOutput(job clientcore.JobSummary) {
	id := string(job.ID)
	m.mu.Lock()
	if m.jobsOpen == id {
		m.jobsOpen = ""
		m.mu.Unlock()
		return
	}
	m.jobsOpen = id
	m.mu.Unlock()
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	session := string(job.SessionID)
	go func() {
		detail, err := server.Connection().GetJob(context.Background(),
			clientcore.ParseID(session), job.ID)
		m.onMain(func() {
			m.mu.Lock()
			if err != nil {
				logf("read the job output: %v", err)
			} else if m.jobs != nil {
				state := m.jobs[session]
				state.detail[id] = detail
				m.jobs[session] = state
			}
			m.mu.Unlock()
		})
	}()
}

// jobOutput renders one job's recent output, fetched once and kept until the
// page leaves.
func (m *Mobile) jobOutput(c *ui.Context, session clientcore.ID, job clientcore.JobSummary) {
	t := c.Theme()
	m.mu.Lock()
	state := m.jobs[string(session)]
	detail, ok := state.detail[string(job.ID)]
	m.mu.Unlock()
	ui.Column(c.Key("job-output-" + string(job.ID))).FillWidth().Gap(4).Children(func() {
		if !ok {
			ui.Text(c, msg(c, "mobile.jobs.loading", nil)).TextColor(t.TextMuted).FontSize(12)
			return
		}
		if detail.Output == "" {
			ui.Text(c, msg(c, "mobile.jobs.noOutput", nil)).TextColor(t.TextMuted).FontSize(12)
			return
		}
		if detail.Truncated {
			ui.Text(c, msg(c, "mobile.jobs.bounded", nil)).
				TextColor(t.TextMuted).FontSize(12)
		}
		ui.Box(c).FillWidth().Padding(8, 10).Background(t.Background).Radius(6).Children(func() {
			ui.Text(c, detail.Output).FontSize(12)
		})
	})
}

// cancelJob cancels one job; the server's 202 is safe to repeat.
func (m *Mobile) cancelJob(session clientcore.ID, job clientcore.ID) {
	server, _, ok := m.activeServer()
	if !ok {
		return
	}
	go func() {
		if err := server.Connection().CancelJob(context.Background(), session, job); err != nil {
			logf("cancel the job: %v", err)
		}
	}()
}
