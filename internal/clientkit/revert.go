package clientkit

import (
	"context"
	"net/http"
	"net/url"

	"github.com/ijkzen/artemis/protocol"
)

// The revert commands the Changes tab's banner posts. Staging happens in
// the transcript's revert flow; the panel only commits or cancels a staged
// plan.

// CommitRevert commits a staged revert: the boundary truncates the session
// and the files stay restored.
func (c *Connection) CommitRevert(ctx context.Context, session, snapshot protocol.ID) error {
	path := "/api/v1/sessions/" + url.PathEscape(string(session)) + "/revert/commit"
	return c.postJSON(ctx, path, &protocol.RevertRequest{SnapshotID: snapshot}, nil)
}

// ClearRevert clears a staged revert, restoring the files the stage
// captured. Clearing with none staged succeeds.
func (c *Connection) ClearRevert(ctx context.Context, session protocol.ID) error {
	path := "/api/v1/sessions/" + url.PathEscape(string(session)) + "/revert"
	return c.sendJSON(ctx, http.MethodDelete, path, nil, nil)
}
