package clientkit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"reflect"
	"strings"
	"time"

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

// ListPermissions reads one session's pending permission requests. Pending
// asks are memory-only on the server, so a volatile feed reconnect or an
// unfocused child session must refetch them rather than wait for replay.
func (c *Connection) ListPermissions(ctx context.Context, id protocol.ID) (*protocol.PermissionRequestList, error) {
	return c.fetchPermissions(ctx, id)
}

// ListQuestions reads one session's pending question requests.
func (c *Connection) ListQuestions(ctx context.Context, id protocol.ID) (*protocol.QuestionList, error) {
	var list protocol.QuestionList
	path := "/api/v1/sessions/" + url.PathEscape(string(id)) + "/questions"
	if err := c.getJSON(ctx, path, &list); err != nil {
		return nil, err
	}
	return &list, nil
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

// MarkSessionRead clears a session's unread marker. A positive
// expectedUnreadAt is a compare-and-clear: the clear lands only while the
// stored marker still equals it.
func (c *Connection) MarkSessionRead(ctx context.Context, id protocol.ID, expectedUnreadAt int64) (*protocol.Session, error) {
	req := &protocol.SessionReadRequest{}
	if expectedUnreadAt > 0 {
		req.ExpectedUnreadAt = protocol.NewOptInt64(expectedUnreadAt)
	}
	var out protocol.Session
	path := "/api/v1/sessions/" + url.PathEscape(string(id)) + "/read"
	if err := c.postJSON(ctx, path, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MarkSessionUnread writes a session's unread marker. The marker never moves
// backward; an at of zero uses the server's current time.
func (c *Connection) MarkSessionUnread(ctx context.Context, id protocol.ID, at int64) (*protocol.Session, error) {
	req := &protocol.SessionUnreadRequest{}
	if at > 0 {
		req.At = protocol.NewOptInt64(at)
	}
	var out protocol.Session
	path := "/api/v1/sessions/" + url.PathEscape(string(id)) + "/unread"
	if err := c.postJSON(ctx, path, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateSession applies a session update — a rename or a durable model
// selection — and returns the updated session. Failures carry the server's
// Error envelope.
func (c *Connection) UpdateSession(ctx context.Context, id protocol.ID, req *protocol.UpdateSessionRequest) (*protocol.Session, error) {
	var out protocol.Session
	path := "/api/v1/sessions/" + url.PathEscape(string(id))
	if err := c.sendJSON(ctx, http.MethodPatch, path, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// compactRequestTimeout bounds one manual compaction request. The endpoint is
// blocking while the model generates the summary, which can take far longer
// than the default non-stream request timeout.
const compactRequestTimeout = 10 * time.Minute

// CompactSession admits a durable manual compaction control and waits for its
// outcome. An active session compacts at its next safe Step boundary. A session
// with nothing to compact or a failed summary returns a typed *APIError.
func (c *Connection) CompactSession(ctx context.Context, id protocol.ID) (*protocol.Compaction, error) {
	var out protocol.Compaction
	path := "/api/v1/sessions/" + url.PathEscape(string(id)) + "/compact"
	if err := c.sendJSONWithTimeout(ctx, http.MethodPost, path, nil, &out, compactRequestTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

// ReloadConfig forces configuration re-resolution for one workspace. An empty
// workspaceID reloads the global configuration and every watched workspace.
func (c *Connection) ReloadConfig(ctx context.Context, workspace protocol.ID) (*protocol.ConfigRevision, error) {
	var out protocol.ConfigRevision
	path := "/api/v1/config/reload"
	if workspace != "" {
		path += "?workspaceID=" + url.QueryEscape(string(workspace))
	}
	if err := c.postJSON(ctx, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Models reads the merged model catalog: the effective configuration over the
// embedded catalog snapshot, in stable reference order. A workspace names the
// project whose config overlays the global one — the composer's picker asks
// for its session's workspace, and the empty ID lists the global catalog.
// includeUnavailable adds disabled and uncredentialed entries with their
// reasons, which the model picker asks for so it can say why a model cannot
// be chosen.
func (c *Connection) Models(ctx context.Context, workspace protocol.ID, includeUnavailable bool) (*protocol.ModelList, error) {
	query := url.Values{}
	if workspace != "" {
		query.Set("workspaceID", string(workspace))
	}
	if includeUnavailable {
		query.Set("includeUnavailable", "true")
	}
	path := "/api/v1/models"
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	var out protocol.ModelList
	if err := c.sendJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListCommands reads a workspace's command definitions — the same catalog a
// prompt's slash command expands through — by ID. The slash menu's entries
// come from here.
func (c *Connection) ListCommands(ctx context.Context, workspace protocol.ID, sessionID ...string) (*protocol.CommandList, error) {
	var out protocol.CommandList
	path := "/api/v1/workspaces/" + url.PathEscape(string(workspace)) + "/commands"
	if len(sessionID) > 0 && sessionID[0] != "" {
		path += "?sessionID=" + url.QueryEscape(sessionID[0])
	}
	if err := c.sendJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListSkills reads a workspace's skill definitions — the same catalog the
// skill tool activates through — by ID. The slash menu's skills section
// comes from here.
func (c *Connection) ListSkills(ctx context.Context, workspace protocol.ID, sessionID ...string) (*protocol.SkillList, error) {
	var out protocol.SkillList
	path := "/api/v1/workspaces/" + url.PathEscape(string(workspace)) + "/skills"
	if len(sessionID) > 0 && sessionID[0] != "" {
		path += "?sessionID=" + url.QueryEscape(sessionID[0])
	}
	if err := c.sendJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateSession opens one session in a workspace and returns it.
func (c *Connection) CreateSession(ctx context.Context, req *protocol.CreateSessionRequest) (*protocol.Session, error) {
	var out protocol.Session
	if err := c.postJSON(ctx, "/api/v1/sessions", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// maxAttachmentBytes is the server's decoded-upload bound; the client
// refuses a larger stream before the server does.
const maxAttachmentBytes = 20 << 20

// UploadAttachment uploads one attachment for a session and returns the
// stored attachment's metadata. The multipart body carries exactly one
// `file` part and the session ID, streamed without buffering. The caller
// names the file; the server classifies the content by its bytes.
func (c *Connection) UploadAttachment(ctx context.Context, session protocol.ID, filename, mimeType string, content io.Reader) (*protocol.Attachment, error) {
	pr, pw := io.Pipe()
	writer := multipart.NewWriter(pw)
	go func() {
		header := textproto.MIMEHeader{}
		header.Set("Content-Disposition",
			fmt.Sprintf(`form-data; name="file"; filename="%s"`, escapeQuotes(filename)))
		if mimeType != "" {
			header.Set("Content-Type", mimeType)
		} else {
			header.Set("Content-Type", "application/octet-stream")
		}
		part, err := writer.CreatePart(header)
		if err == nil {
			var copied int64
			copied, err = io.Copy(part, io.LimitReader(content, maxAttachmentBytes+1))
			if err == nil && copied > maxAttachmentBytes {
				err = fmt.Errorf("clientkit: attachment exceeds %d bytes", maxAttachmentBytes)
			}
		}
		if err == nil {
			err = writer.WriteField("sessionID", string(session))
		}
		if err == nil {
			err = writer.Close()
		}
		if err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		_ = pw.Close()
	}()

	reqCtx, cancel := context.WithTimeout(ctx, c.requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.base+"/api/v1/attachments", pr)
	if err != nil {
		return nil, fmt.Errorf("clientkit: build attachment upload: %w", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Accept", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("clientkit: upload attachment: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, APIErrorFromResponse(resp)
	}
	var out protocol.Attachment
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxCommandBodyBytes)).Decode(&out); err != nil {
		return nil, fmt.Errorf("clientkit: decode attachment: %w", err)
	}
	return &out, nil
}

// AttachmentContent is one stored attachment's bytes as the server holds
// them. Mime is the server's classified type, the same header the chips'
// viewers decode by; the caller already knows the filename it asked for.
type AttachmentContent struct {
	Mime string
	Data []byte
}

// GetAttachment downloads one stored attachment's bytes, as the composer's
// attachment viewers and the transcript's do. The server answers with the
// raw bytes and no JSON envelope; a body past the upload bound is refused
// before it is buffered whole.
func (c *Connection) GetAttachment(ctx context.Context, id string) (*AttachmentContent, error) {
	reqCtx, cancel := context.WithTimeout(ctx, c.requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet,
		c.base+"/api/v1/attachments/"+url.PathEscape(id), nil)
	if err != nil {
		return nil, fmt.Errorf("clientkit: build attachment download: %w", err)
	}
	req.Header.Set("Accept", "*/*")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("clientkit: download attachment: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, APIErrorFromResponse(resp)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAttachmentBytes+1))
	if err != nil {
		return nil, fmt.Errorf("clientkit: read attachment: %w", err)
	}
	if len(data) > maxAttachmentBytes {
		return nil, fmt.Errorf("clientkit: attachment exceeds %d bytes", maxAttachmentBytes)
	}
	return &AttachmentContent{Mime: resp.Header.Get("Content-Type"), Data: data}, nil
}

// escapeQuotes makes a filename safe inside a quoted Content-Disposition
// parameter: quotes are escaped, and a CR or LF is replaced with a space —
// a raw line break would end the part header early, inject header lines,
// and mangle the upload.
func escapeQuotes(s string) string {
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

// postJSON issues an authenticated POST with a JSON body and decodes a JSON
// response when into is not nil. The body must be a pointer to a request
// struct: ogen wire types marshal through a pointer-receiver MarshalJSON, so
// a value would emit every optional field as a rejected null. A non-success
// status becomes the typed *APIError from the server's Error envelope.
func (c *Connection) postJSON(ctx context.Context, path string, body any, into any) error {
	return c.sendJSON(ctx, http.MethodPost, path, body, into)
}

// sendJSON issues an authenticated request with an optional JSON body and
// decodes a JSON response when into is not nil. A non-success status becomes
// the typed *APIError from the server's Error envelope.
func (c *Connection) sendJSON(ctx context.Context, method, path string, body any, into any) error {
	return c.sendJSONWithTimeout(ctx, method, path, body, into, c.requestTimeout)
}

// sendJSONWithTimeout is sendJSON with an explicit request timeout, for
// endpoints whose blocking work can outlive the connection's default bound.
func (c *Connection) sendJSONWithTimeout(ctx context.Context, method, path string, body any, into any, timeout time.Duration) error {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var reader io.Reader
	if body != nil {
		if reflect.ValueOf(body).Kind() != reflect.Pointer {
			return fmt.Errorf("clientkit: %s %s body must be a pointer", method, path)
		}
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("clientkit: encode %s: %w", path, err)
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, c.base+path, reader)
	if err != nil {
		return fmt.Errorf("clientkit: build request %s: %w", path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("clientkit: %s %s: %w", method, path, err)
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

// importMaxBytes is the server's archive upload bound: 250 MiB. The copy
// reads one byte past it so an oversized archive fails here, before the
// server refuses the whole request.
const importMaxBytes = 250 << 20

// importTimeout bounds one archive upload: a local POST of a large archive
// can outlive the default request bound.
const importTimeout = 5 * time.Minute

// ImportSession uploads one session archive into the explicit workspace:
// POST /api/v1/sessions/import. The server validates the archive before it
// commits anything; an identical re-import is a no-op, and differing
// content under a known session ID is a 409 id_conflict. The result names
// the imported root and the created and skipped counts.
func (c *Connection) ImportSession(ctx context.Context, workspace protocol.ID, filename string, archive io.Reader) (*protocol.ImportResult, error) {
	pr, pw := io.Pipe()
	writer := multipart.NewWriter(pw)
	go func() {
		header := textproto.MIMEHeader{}
		header.Set("Content-Disposition",
			fmt.Sprintf(`form-data; name="file"; filename="%s"`, escapeQuotes(filename)))
		header.Set("Content-Type", "application/zip")
		part, err := writer.CreatePart(header)
		if err == nil {
			_, err = io.Copy(part, io.LimitReader(archive, importMaxBytes+1))
		}
		if err == nil {
			err = writer.WriteField("workspaceID", string(workspace))
		}
		if err == nil {
			err = writer.Close()
		}
		if err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		_ = pw.Close()
	}()

	reqCtx, cancel := context.WithTimeout(ctx, importTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.base+"/api/v1/sessions/import", pr)
	if err != nil {
		return nil, fmt.Errorf("clientkit: build session import: %w", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Accept", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("clientkit: import session: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, APIErrorFromResponse(resp)
	}
	var out protocol.ImportResult
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxCommandBodyBytes)).Decode(&out); err != nil {
		return nil, fmt.Errorf("clientkit: decode import result: %w", err)
	}
	return &out, nil
}
