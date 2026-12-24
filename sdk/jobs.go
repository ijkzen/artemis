package sdk

import (
	"context"

	"github.com/ijkzen/artemis/protocol"
)

// ListJobs returns a session's background jobs, oldest first. Jobs are
// memory-only: a restart drops them while the completed tool call remains.
func (c *Client) ListJobs(ctx context.Context, sessionID protocol.ID) (*protocol.JobList, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	list, err := api.ListJobs(ctx, protocol.ListJobsParams{ID: sessionID})
	return list, publicError(err)
}

// GetJob returns one job and the last 1 MiB of its merged output.
func (c *Client) GetJob(ctx context.Context, sessionID, jobID protocol.ID) (*protocol.JobDetail, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	job, err := api.GetJob(ctx, protocol.GetJobParams{ID: sessionID, JobID: jobID})
	return job, publicError(err)
}

// CancelJob terminates a job's process group. It is safe to repeat: a job
// that already finished is left as it is.
func (c *Client) CancelJob(ctx context.Context, sessionID, jobID protocol.ID) error {
	api, err := c.generated()
	if err != nil {
		return err
	}
	return publicError(api.CancelJob(ctx, protocol.CancelJobParams{ID: sessionID, JobID: jobID}))
}

// BackgroundSession moves every blocking foreground shell and subagent tool
// call of the session to the background without killing the process or child
// and without interrupting the session's execution. Converted tool calls
// return running/started results so the model can continue; their completions
// arrive later through the durable background notification mechanism. When at
// least one blocking task converts, one durable synthetic prompt lists them.
// Calling it with no blocking foreground work is an idempotent no-op returning
// an empty Items list. A session Interrupt or shutdown still stops work under
// the normal rules. Errors: 404 session_not_found, 503 background_unavailable.
func (c *Client) BackgroundSession(ctx context.Context, sessionID protocol.ID) (*protocol.BackgroundSessionResult, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	result, err := api.BackgroundSession(ctx, protocol.BackgroundSessionParams{ID: sessionID})
	return result, publicError(err)
}
