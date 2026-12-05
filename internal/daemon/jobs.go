package daemon

import (
	"context"
	"errors"
	"net/http"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/jobs"
	"github.com/ijkzen/artemis/protocol"
)

// ListJobs implements GET /api/v1/sessions/{id}/jobs.
func (h *Handler) ListJobs(ctx context.Context, params protocol.ListJobsParams) (*protocol.JobList, error) {
	sessionID := string(params.ID)
	if _, err := h.store.GetSession(ctx, sessionID); err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	list := &protocol.JobList{Items: []protocol.JobSummary{}}
	if h.jobs == nil {
		return list, nil
	}
	snapshots := h.jobs.List(sessionID)
	list.Items = make([]protocol.JobSummary, len(snapshots))
	for i := range snapshots {
		list.Items[i] = toJobSummary(snapshots[i])
	}
	return list, nil
}

// GetJob implements GET /api/v1/sessions/{id}/jobs/{jobID}.
func (h *Handler) GetJob(ctx context.Context, params protocol.GetJobParams) (*protocol.JobDetail, error) {
	sessionID := string(params.ID)
	if _, err := h.store.GetSession(ctx, sessionID); err != nil {
		return nil, notFound(err, "session_not_found", "session not found")
	}
	if h.jobs == nil {
		return nil, jobNotFound()
	}
	detail, err := h.jobs.Get(sessionID, string(params.JobID))
	if err != nil {
		if errors.Is(err, jobs.ErrNotFound) {
			return nil, jobNotFound()
		}
		return nil, err
	}
	return toJobDetail(*detail), nil
}

// CancelJob implements POST /api/v1/sessions/{id}/jobs/{jobID}/cancel. It
// answers 202 whether or not the job was still running.
func (h *Handler) CancelJob(ctx context.Context, params protocol.CancelJobParams) error {
	sessionID := string(params.ID)
	if _, err := h.store.GetSession(ctx, sessionID); err != nil {
		return notFound(err, "session_not_found", "session not found")
	}
	jobID := string(params.JobID)
	if h.jobs == nil {
		return jobNotFound()
	}
	h.jobs.Cancel(sessionID, jobID)
	if _, err := h.jobs.Get(sessionID, jobID); err != nil {
		if errors.Is(err, jobs.ErrNotFound) {
			return jobNotFound()
		}
		return err
	}
	return nil
}

// jobNotFound is the error for a job this session does not know.
func jobNotFound() error {
	return apierr.New(http.StatusNotFound, apierr.TypeNotFound, "job_not_found", "job not found")
}

func toJobSummary(job jobs.Snapshot) protocol.JobSummary {
	summary := protocol.JobSummary{
		ID:          protocol.ID(job.ID),
		SessionID:   protocol.ID(job.SessionID),
		WorkspaceID: protocol.ID(job.WorkspaceID),
		ToolCallID:  protocol.ID(job.ToolCallID),
		Command:     job.Command,
		Workdir:     job.Workdir,
		Shell:       job.Shell,
		Status:      protocol.JobStatus(job.Status),
		Started:     job.StartedMs,
		OutputBytes: job.OutputBytes,
		Truncated:   job.Truncated,
		TimedOut:    job.TimedOut,
	}
	if job.OutputPath != "" {
		summary.OutputPath = protocol.NewOptString(job.OutputPath)
	}
	if job.EndedMs != 0 {
		summary.Ended = protocol.NewOptInt64(job.EndedMs)
	}
	if job.ExitCode != nil {
		summary.ExitCode = protocol.NewOptInt64(int64(*job.ExitCode))
	}
	if job.Signal != "" {
		summary.Signal = protocol.NewOptString(job.Signal)
	}
	return summary
}

func toJobDetail(job jobs.Detail) *protocol.JobDetail {
	summary := toJobSummary(job.Snapshot)
	return &protocol.JobDetail{
		ID:          summary.ID,
		SessionID:   summary.SessionID,
		WorkspaceID: summary.WorkspaceID,
		ToolCallID:  summary.ToolCallID,
		Command:     summary.Command,
		Workdir:     summary.Workdir,
		Shell:       summary.Shell,
		Status:      summary.Status,
		Started:     summary.Started,
		Ended:       summary.Ended,
		ExitCode:    summary.ExitCode,
		Signal:      summary.Signal,
		OutputBytes: summary.OutputBytes,
		OutputPath:  summary.OutputPath,
		Truncated:   summary.Truncated,
		TimedOut:    summary.TimedOut,
		Output:      job.Output,
	}
}
