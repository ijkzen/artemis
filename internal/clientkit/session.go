package clientkit

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/ijkzen/artemis/protocol"
)

// Session lifecycle and background-job commands, on top of the connection's
// pinned transport. They follow the commands.go pattern: hand-built request
// paths, a bounded JSON decode, and the server's Error envelope surfaced as
// the typed APIError.

// maxExportBytes is the documented export cap, plus one byte so a larger
// archive is refused here before the caller buffers it.
const maxExportBytes = 250 << 20

// ForkSession copies one session's durable history into a new, independent
// root session and returns it. The server refuses a busy or revert-staged
// source with 409.
func (c *Connection) ForkSession(ctx context.Context, id protocol.ID) (*protocol.Session, error) {
	var out protocol.Session
	if err := c.postJSON(ctx, "/api/v1/sessions/"+url.PathEscape(string(id))+"/fork", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteSession removes one session with its event log and projections. The
// server refuses a busy session with 409; interrupt it first.
func (c *Connection) DeleteSession(ctx context.Context, id protocol.ID) error {
	return c.sendJSON(ctx, http.MethodDelete, "/api/v1/sessions/"+url.PathEscape(string(id)), nil, nil)
}

// MoveSession moves a session to a worktree or canonical directory. Idle
// sessions move at once; active sessions register a durable move control that
// executes at a safe Step boundary and reports through session.moved.
func (c *Connection) MoveSession(ctx context.Context, id protocol.ID, req *protocol.MoveSessionRequest) (*protocol.Session, error) {
	var out protocol.Session
	if err := c.postJSON(ctx, "/api/v1/sessions/"+url.PathEscape(string(id))+"/move", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// BackgroundSession moves every blocking foreground shell and subagent call of
// a session to background without interrupting its execution. With no blocking
// foreground work it is an idempotent no-op and returns an empty Items list.
func (c *Connection) BackgroundSession(ctx context.Context, id protocol.ID) (*protocol.BackgroundSessionResult, error) {
	var out protocol.BackgroundSessionResult
	if err := c.postJSON(ctx, "/api/v1/sessions/"+url.PathEscape(string(id))+"/background", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// StageRevert stages the file plan that restores one step snapshot and
// returns it. The staged revert stays until CommitRevert applies it or
// ClearRevert drops it.
func (c *Connection) StageRevert(ctx context.Context, session, snapshot protocol.ID) (*protocol.Revert, error) {
	var out protocol.Revert
	path := "/api/v1/sessions/" + url.PathEscape(string(session)) + "/revert/stage"
	if err := c.postJSON(ctx, path, &protocol.RevertRequest{SnapshotID: snapshot}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListWorktrees reads the workspace's Artemis-created worktrees, oldest
// first. An empty workspace reads every workspace's worktrees.
func (c *Connection) ListWorktrees(ctx context.Context, workspace protocol.ID) (*protocol.WorktreeList, error) {
	var out protocol.WorktreeList
	path := "/api/v1/worktrees"
	if workspace != "" {
		path += "?workspaceID=" + url.QueryEscape(string(workspace))
	}
	if err := c.sendJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListJobs reads a session's background jobs, oldest first, including the
// completed ones. The job registry is in-memory on the server: a restart drops
// it (completion notifications are recovered from durable markers instead).
func (c *Connection) ListJobs(ctx context.Context, session protocol.ID) (*protocol.JobList, error) {
	var out protocol.JobList
	if err := c.sendJSON(ctx, http.MethodGet,
		"/api/v1/sessions/"+url.PathEscape(string(session))+"/jobs", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetJob reads one background job with the last 1 MiB of its merged output.
func (c *Connection) GetJob(ctx context.Context, session, job protocol.ID) (*protocol.JobDetail, error) {
	var out protocol.JobDetail
	path := "/api/v1/sessions/" + url.PathEscape(string(session)) +
		"/jobs/" + url.PathEscape(string(job))
	if err := c.sendJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CancelJob terminates one background job's process group. The server
// acknowledges with 202 whether or not the job was still running, so the
// request is safe to repeat.
func (c *Connection) CancelJob(ctx context.Context, session, job protocol.ID) error {
	path := "/api/v1/sessions/" + url.PathEscape(string(session)) +
		"/jobs/" + url.PathEscape(string(job)) + "/cancel"
	return c.postJSON(ctx, path, nil, nil)
}

// ExportSession streams one idle session's versioned zip archive and returns
// its bytes with the filename the Content-Disposition named. includeChildren
// adds the session's descendants. An archive above the documented 250 MiB is
// refused before it is buffered.
func (c *Connection) ExportSession(ctx context.Context, session protocol.ID, includeChildren bool) ([]byte, string, error) {
	path := "/api/v1/sessions/" + url.PathEscape(string(session)) + "/export?includeChildren="
	if includeChildren {
		path += "true"
	} else {
		path += "false"
	}
	reqCtx, cancel := context.WithTimeout(ctx, c.requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return nil, "", fmt.Errorf("clientkit: build export request: %w", err)
	}
	req.Header.Set("Accept", "application/zip")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("clientkit: export session: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", APIErrorFromResponse(resp)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxExportBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("clientkit: read the export archive: %w", err)
	}
	if int64(len(data)) > maxExportBytes {
		return nil, "", fmt.Errorf("clientkit: export exceeds %d bytes", maxExportBytes)
	}
	return data, exportFilename(resp.Header.Get("Content-Disposition")), nil
}

// exportFilename reads an attachment Content-Disposition's filename, empty
// when the header carries none or does not parse.
func exportFilename(disposition string) string {
	if strings.TrimSpace(disposition) == "" {
		return ""
	}
	_, params, err := mime.ParseMediaType(disposition)
	if err != nil {
		return ""
	}
	return params["filename"]
}
