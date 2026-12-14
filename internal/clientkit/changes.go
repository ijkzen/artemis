package clientkit

import (
	"context"
	"net/url"

	"github.com/ijkzen/artemis/protocol"
)

// SessionChanges reads the session directory's current file changes against
// a snapshot baseline: the latest turn's start when scope is "turn", the
// session's first snapshot when it is "session". Empty scope means the
// server's default, "turn".
func (c *Connection) SessionChanges(ctx context.Context, session protocol.ID, scope string) (*protocol.SessionChanges, error) {
	path := "/api/v1/sessions/" + url.PathEscape(string(session)) + "/changes"
	if scope != "" {
		path += "?scope=" + url.QueryEscape(scope)
	}
	var changes protocol.SessionChanges
	if err := c.getJSON(ctx, path, &changes); err != nil {
		return nil, err
	}
	return &changes, nil
}
