package sdk

import (
	"context"

	"github.com/ijkzen/artemis/protocol"
)

// CreatePTYRequest starts a workspace terminal. The zero value runs the
// discovered shell interactively at 80x24 in the workspace root.
type CreatePTYRequest struct {
	// SessionID optionally associates the PTY with a session, whose directory
	// becomes the working directory.
	SessionID protocol.ID
	// Title is the display title; empty uses the shell's base name.
	Title string
	// Command runs one command through the shell instead of an interactive
	// shell. Its exit ends the PTY.
	Command string
	// Cols and Rows default to 80x24.
	Cols int
	Rows int
}

// CreatePTY starts a PTY owned by the workspace.
func (c *Client) CreatePTY(ctx context.Context, workspaceID protocol.ID, req CreatePTYRequest) (*protocol.PTY, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	body := &protocol.CreatePTYRequest{}
	if req.SessionID != "" {
		body.SessionID = protocol.NewOptID(req.SessionID)
	}
	if req.Title != "" {
		body.Title = protocol.NewOptString(req.Title)
	}
	if req.Command != "" {
		body.Command = protocol.NewOptString(req.Command)
	}
	if req.Cols > 0 {
		body.Cols = protocol.NewOptInt32(int32(req.Cols))
	}
	if req.Rows > 0 {
		body.Rows = protocol.NewOptInt32(int32(req.Rows))
	}
	pty, err := api.CreatePTY(ctx, body, protocol.CreatePTYParams{ID: workspaceID})
	return pty, publicError(err)
}

// ListPTYs returns a workspace's PTYs, newest first. An empty sessionID lists
// every PTY in the workspace.
func (c *Client) ListPTYs(ctx context.Context, workspaceID, sessionID protocol.ID) (*protocol.PTYList, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	params := protocol.ListPTYsParams{ID: workspaceID}
	if sessionID != "" {
		params.SessionID = protocol.NewOptID(sessionID)
	}
	list, err := api.ListPTYs(ctx, params)
	return list, publicError(err)
}

// GetPTY returns one PTY.
func (c *Client) GetPTY(ctx context.Context, workspaceID, ptyID protocol.ID) (*protocol.PTY, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	pty, err := api.GetPTY(ctx, protocol.GetPTYParams{ID: workspaceID, PtyID: ptyID})
	return pty, publicError(err)
}

// DeletePTY terminates a PTY and ends attached sockets with close code 1000.
func (c *Client) DeletePTY(ctx context.Context, workspaceID, ptyID protocol.ID) error {
	api, err := c.generated()
	if err != nil {
		return err
	}
	return publicError(api.DeletePTY(ctx, protocol.DeletePTYParams{ID: workspaceID, PtyID: ptyID}))
}

// ResizePTY applies a terminal window size over HTTP.
func (c *Client) ResizePTY(ctx context.Context, workspaceID, ptyID protocol.ID, cols, rows int) error {
	api, err := c.generated()
	if err != nil {
		return err
	}
	return publicError(api.ResizePTY(ctx, &protocol.ResizePTYRequest{
		Cols: int32(cols),
		Rows: int32(rows),
	}, protocol.ResizePTYParams{ID: workspaceID, PtyID: ptyID}))
}

// AttachPTY exchanges a single-use WebSocket attach token valid for 60
// seconds. The returned WsPath includes the token; the caller opens it with
// the server's pin. A token is consumed by one connection.
func (c *Client) AttachPTY(ctx context.Context, workspaceID, ptyID protocol.ID) (*protocol.PTYAttach, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	attach, err := api.AttachPTY(ctx, protocol.AttachPTYParams{ID: workspaceID, PtyID: ptyID})
	return attach, publicError(err)
}
