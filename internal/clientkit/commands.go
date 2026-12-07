package clientkit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"

	"github.com/ijkzen/artemis/protocol"
)

// maxCommandBodyBytes bounds a decoded command response body. Command replies
// are small documents; a response larger than the event payload limit is
// rejected rather than buffered.
const maxCommandBodyBytes = 4 << 20

// Commands are the authenticated mutations a client core posts over its
// connection. They reuse the connection's pinned-TLS client, token source,
// and request timeout, and never follow redirects.

// SendPrompt admits a prompt into a session's inbox. A non-empty req.ID makes
// the call idempotent: a repeated call with the same ID returns the stored
// message and inbox item instead of admitting a second one.
func (c *Connection) SendPrompt(ctx context.Context, id protocol.ID, req *protocol.PromptRequest) (*protocol.Prompt, error) {
	var out protocol.Prompt
	if err := c.postJSON(ctx, "/api/v1/sessions/"+url.PathEscape(string(id))+"/prompt", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Interrupt asks the session to stop its running execution. The server
// acknowledges with 202 whether or not an execution is running.
func (c *Connection) Interrupt(ctx context.Context, id protocol.ID) error {
	return c.postJSON(ctx, "/api/v1/sessions/"+url.PathEscape(string(id))+"/interrupt", nil, nil)
}

// ReplyPermission answers a pending permission request. Failures carry the
// server's Error envelope: an *APIError with its status, code, and details.
func (c *Connection) ReplyPermission(ctx context.Context, id, requestID protocol.ID, req *protocol.PermissionReplyRequest) (*protocol.PermissionReply, error) {
	var out protocol.PermissionReply
	path := "/api/v1/sessions/" + url.PathEscape(string(id)) +
		"/permissions/" + url.PathEscape(string(requestID)) + "/reply"
	if err := c.postJSON(ctx, path, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ReplyQuestion answers a pending question request. Failures carry the
// server's Error envelope: an *APIError with its status, code, and details.
func (c *Connection) ReplyQuestion(ctx context.Context, id, questionID protocol.ID, req *protocol.QuestionReplyRequest) (*protocol.QuestionReply, error) {
	var out protocol.QuestionReply
	path := "/api/v1/sessions/" + url.PathEscape(string(id)) +
		"/questions/" + url.PathEscape(string(questionID)) + "/reply"
	if err := c.postJSON(ctx, path, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// postJSON issues an authenticated POST with a JSON body and decodes a JSON
// response when into is not nil. The body must be a pointer to a request
// struct: ogen wire types marshal through a pointer-receiver MarshalJSON, so
// a value would emit every optional field as a rejected null. A non-success
// status becomes the typed *APIError from the server's Error envelope.
func (c *Connection) postJSON(ctx context.Context, path string, body any, into any) error {
	reqCtx, cancel := context.WithTimeout(ctx, c.requestTimeout)
	defer cancel()
	var reader io.Reader
	if body != nil {
		if reflect.ValueOf(body).Kind() != reflect.Pointer {
			return fmt.Errorf("clientkit: POST %s body must be a pointer", path)
		}
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("clientkit: encode %s: %w", path, err)
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.base+path, reader)
	if err != nil {
		return fmt.Errorf("clientkit: build request %s: %w", path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("clientkit: POST %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode == http.StatusUpgradeRequired {
			return &IncompatibleError{
				ClientProtocol: protocol.ProtocolVersion,
				Reason:         APIErrorFromResponse(resp).Message,
			}
		}
		return APIErrorFromResponse(resp)
	}
	if into == nil {
		_, err := io.Copy(io.Discard, io.LimitReader(resp.Body, maxCommandBodyBytes))
		if err != nil {
			return fmt.Errorf("clientkit: read %s: %w", path, err)
		}
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxCommandBodyBytes)).Decode(into); err != nil {
		return fmt.Errorf("clientkit: decode %s: %w", path, err)
	}
	return nil
}
