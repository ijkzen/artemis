package clientkit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/ijkzen/artemis/protocol"
)

// The PTY client: the drawer's HTTP lifecycle calls and the attach socket.
// The attach route is outside the bearer-token middleware — a WebSocket
// client cannot always set an Authorization header — and the single-use
// ticket in the socket path is its credential.

// CreatePTY starts a workspace PTY, optionally bound to a session whose
// directory becomes the working directory.
func (c *Connection) CreatePTY(ctx context.Context, workspace, session protocol.ID, title, command string, cols, rows int) (*protocol.PTY, error) {
	req := &protocol.CreatePTYRequest{}
	if session != "" {
		req.SessionID = protocol.NewOptID(session)
	}
	if title != "" {
		req.Title = protocol.NewOptString(title)
	}
	if command != "" {
		req.Command = protocol.NewOptString(command)
	}
	if cols > 0 {
		req.Cols = protocol.NewOptInt32(int32(cols))
	}
	if rows > 0 {
		req.Rows = protocol.NewOptInt32(int32(rows))
	}
	var out protocol.PTY
	path := "/api/v1/workspaces/" + url.PathEscape(string(workspace)) + "/ptys"
	if err := c.postJSON(ctx, path, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListPTYs lists a workspace's PTYs, newest first. A non-empty session
// narrows the list to one session's PTYs.
func (c *Connection) ListPTYs(ctx context.Context, workspace, session protocol.ID) (*protocol.PTYList, error) {
	query := url.Values{}
	if session != "" {
		query.Set("sessionID", string(session))
	}
	path := "/api/v1/workspaces/" + url.PathEscape(string(workspace)) + "/ptys"
	if encoded := query.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var out protocol.PTYList
	if err := c.sendJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeletePTY terminates a PTY's process group and removes it.
func (c *Connection) DeletePTY(ctx context.Context, workspace, pty protocol.ID) error {
	path := "/api/v1/workspaces/" + url.PathEscape(string(workspace)) +
		"/ptys/" + url.PathEscape(string(pty))
	return c.sendJSON(ctx, http.MethodDelete, path, nil, nil)
}

// PTYStream is one attached PTY: the server's replay and live output read
// through Read, the user's input written through Write, and the window
// resized over HTTP. The socket's close code is kept for the caller.
type PTYStream struct {
	ws        *wsClient
	conn      *Connection
	workspace protocol.ID
	pty       protocol.ID
}

// AttachPTYStream exchanges the attach ticket and opens the socket in one
// call: the drawer's only attach path.
func (c *Connection) AttachPTYStream(ctx context.Context, workspace, pty protocol.ID) (*PTYStream, error) {
	path := "/api/v1/workspaces/" + url.PathEscape(string(workspace)) +
		"/ptys/" + url.PathEscape(string(pty)) + "/attach"
	var attach protocol.PTYAttach
	if err := c.postJSON(ctx, path, nil, &attach); err != nil {
		return nil, err
	}
	wsPath := attach.WsPath
	if wsPath == "" {
		return nil, errors.New("clientkit: the attach ticket carried no socket path")
	}
	stream, err := c.DialPTY(ctx, wsPath)
	if err != nil {
		return nil, err
	}
	stream.workspace = workspace
	stream.pty = pty
	return stream, nil
}

// DialPTY opens the attach socket at one wsPath from an attach ticket.
// The ticket is the credential; no Authorization and no Origin header ride
// the upgrade.
func (c *Connection) DialPTY(ctx context.Context, wsPath string) (*PTYStream, error) {
	var dial wsDialer
	var host string
	if c.cfg.Transport != nil {
		transportDial, ok := transportDialer(c.cfg.Transport)
		if !ok {
			return nil, errors.New("clientkit: the PTY attach is not available on this link")
		}
		dial = transportDial
		host = "artemis.invalid"
	} else {
		parsed, err := url.Parse(c.base)
		if err != nil {
			return nil, fmt.Errorf("clientkit: parse the endpoint for the attach dial: %w", err)
		}
		host = parsed.Host
		transportDial, err := directDialer(c.base, c.cfg.Pin)
		if err != nil {
			return nil, err
		}
		dial = transportDial
	}
	ws, err := dialWebSocket(ctx, dial, host, wsPath)
	if err != nil {
		return nil, err
	}
	return &PTYStream{ws: ws, conn: c}, nil
}

// Read implements io.Reader over the socket.
func (s *PTYStream) Read(p []byte) (int, error) { return s.ws.Read(p) }

// Write implements io.Writer over the socket.
func (s *PTYStream) Write(p []byte) (int, error) { return s.ws.Write(p) }

// Close closes the socket with a normal close frame.
func (s *PTYStream) Close() error { return s.ws.Close() }

// CloseCode is the code the peer closed with, 1000 when none arrived.
func (s *PTYStream) CloseCode() int { return s.ws.CloseCode() }

// Resize applies a terminal window size over HTTP, never over the socket.
// It is safe from any goroutine; a failed resize only means the PTY keeps
// its old size.
func (s *PTYStream) Resize(cols, rows int) error {
	if s.conn == nil || s.workspace == "" || s.pty == "" {
		return errors.New("clientkit: resize needs an attached PTY")
	}
	path := "/api/v1/workspaces/" + url.PathEscape(string(s.workspace)) +
		"/ptys/" + url.PathEscape(string(s.pty)) + "/resize"
	return s.conn.postJSON(context.Background(), path,
		&protocol.ResizePTYRequest{Cols: int32(cols), Rows: int32(rows)}, nil)
}
