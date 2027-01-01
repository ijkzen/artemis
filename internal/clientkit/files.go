package clientkit

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ijkzen/artemis/protocol"
)

// The workspace files API backs the desktop's read-only file tree and
// viewer. Both reads ride the connection's pinned client like every other
// command.

// FileScope optionally selects a project root (and session context) for the
// workspace files endpoints. Zero value uses the workspace primary root.
type FileScope struct {
	Root      string
	SessionID string
}

func (s FileScope) apply(query url.Values) {
	if s.Root != "" {
		query.Set("root", s.Root)
	}
	if s.SessionID != "" {
		query.Set("sessionID", s.SessionID)
	}
}

// ListWorkspaceFiles lists one directory inside a workspace root (or an
// explicit project root from scope), directories first then files. An empty
// path lists the root. A non-empty cursor continues a page; limit is the page
// size, 0 the server default.
func (c *Connection) ListWorkspaceFiles(ctx context.Context, workspace protocol.ID, path, cursor string, limit int, scope ...FileScope) (*protocol.WorkspaceFileList, error) {
	query := url.Values{}
	if path != "" {
		query.Set("path", path)
	}
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	if limit > 0 {
		query.Set("limit", strconv.Itoa(limit))
	}
	for _, sc := range scope {
		sc.apply(query)
	}
	var out protocol.WorkspaceFileList
	endpoint := "/api/v1/workspaces/" + url.PathEscape(string(workspace)) + "/files?" + query.Encode()
	if err := c.sendJSON(ctx, "GET", endpoint, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SearchWorkspaceFiles searches files inside one project root (default
// primary root when root is empty) matching query, returning up to limit
// (0 -> server default 50).
func (c *Connection) SearchWorkspaceFiles(ctx context.Context, workspace protocol.ID, root, query string, limit int, sessionID ...string) (*protocol.WorkspaceFileSearchList, error) {
	q := url.Values{}
	if root != "" {
		q.Set("root", root)
	}
	if query != "" {
		q.Set("query", query)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if len(sessionID) > 0 && sessionID[0] != "" {
		q.Set("sessionID", sessionID[0])
	}
	var out protocol.WorkspaceFileSearchList
	endpoint := "/api/v1/workspaces/" + url.PathEscape(string(workspace)) + "/files/search?" + q.Encode()
	if err := c.sendJSON(ctx, "GET", endpoint, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WorkspaceFileContent reads one file's text as UTF-8, byte-paged: an empty
// cursor reads the first page, the returned cursor continues where it
// ended, and an absent cursor ends the file.
func (c *Connection) WorkspaceFileContent(ctx context.Context, workspace protocol.ID, path, cursor string, limit int, scope ...FileScope) (*protocol.WorkspaceFileContent, error) {
	query := url.Values{}
	query.Set("path", path)
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	if limit > 0 {
		query.Set("limit", strconv.Itoa(limit))
	}
	for _, sc := range scope {
		sc.apply(query)
	}
	var out protocol.WorkspaceFileContent
	endpoint := "/api/v1/workspaces/" + url.PathEscape(string(workspace)) + "/files/content?" + query.Encode()
	if err := c.sendJSON(ctx, "GET", endpoint, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// workspaceTextMaxBytes bounds one assembled preview so a multi-gigabyte
// log file cannot exhaust a phone's memory; a file cut there reports Partial.
const workspaceTextMaxBytes = 32 << 20

// WorkspaceFileText is a workspace file read to its end by ReadWorkspaceFileText.
type WorkspaceFileText struct {
	Text    string
	Binary  bool
	Partial bool
	Size    int64
}

// ReadWorkspaceFileText pages WorkspaceFileContent until the last page so the
// preview shows the whole file rather than the tool call's snippet. A NUL byte
// in the sniffed prefix stops after the first page and marks the file binary.
func ReadWorkspaceFileText(ctx context.Context, conn *Connection, workspace protocol.ID, path string, scope ...FileScope) (WorkspaceFileText, error) {
	const pageBytes = 1 << 20
	var out WorkspaceFileText
	var b strings.Builder
	cursor := ""
	for pageNum := 0; ; pageNum++ {
		page, err := conn.WorkspaceFileContent(ctx, workspace, path, cursor, pageBytes, scope...)
		if err != nil {
			return WorkspaceFileText{}, err
		}
		out.Size = page.Size
		if pageNum == 0 {
			prefix := page.Text
			if len(prefix) > 8192 {
				prefix = prefix[:8192]
			}
			if strings.ContainsRune(prefix, 0) {
				out.Binary = true
				return out, nil
			}
		}
		b.WriteString(page.Text)
		if !page.NextCursor.Set || page.NextCursor.Value == "" || page.NextCursor.Value == cursor {
			break
		}
		if b.Len() >= workspaceTextMaxBytes {
			out.Partial = true
			break
		}
		cursor = page.NextCursor.Value
	}
	out.Text = b.String()
	return out, nil
}

// WorkspaceRelativePath normalizes a tool call's path (relative to the
// workspace or absolute inside it) to a clean slash-separated relative path
// so both spellings resolve and dedupe to the same workspace file tab.
func WorkspaceRelativePath(root, filePath string) string {
	clean := filepath.Clean(filePath)
	// On Windows a rooted path without a drive, such as "/repo/src/main.go",
	// is not IsAbs (only a leading "\\" or a drive makes it absolute), but it
	// still names a location outside the current directory that Rel can
	// compare against a rooted workspace root. Treat any leading separator as
	// rooted so POSIX-spelled and Windows-spelled roots normalize alike.
	rooted := filepath.IsAbs(clean) || strings.HasPrefix(clean, string(filepath.Separator))
	if root != "" && rooted {
		target := clean
		// A volume-less rooted path like \repo\src names the root of the
		// current drive on Windows; pair it with root's drive letter so
		// filepath.Rel can compare the two spellings.
		if vol := filepath.VolumeName(root); vol != "" && filepath.VolumeName(clean) == "" {
			target = vol + clean
		}
		if rel, err := filepath.Rel(root, target); err == nil &&
			rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			clean = rel
		}
	}
	return filepath.ToSlash(clean)
}

// maxWorkspaceFileMediaBytes mirrors the server's image media byte bound.
const maxWorkspaceFileMediaBytes = 20 << 20

// WorkspaceFileMediaContent is one image file's raw bytes and Content-Type.
type WorkspaceFileMediaContent struct {
	Mime string
	Data []byte
}

// GetWorkspaceFileMedia downloads one image inside an approved workspace or
// session root, riding the connection's pinned (or relayed) HTTP transport.
func (c *Connection) GetWorkspaceFileMedia(ctx context.Context, workspace protocol.ID, path string, scope ...FileScope) (*WorkspaceFileMediaContent, error) {
	query := url.Values{}
	query.Set("path", path)
	for _, sc := range scope {
		sc.apply(query)
	}
	timeout := max(c.requestTimeout, 30*time.Second)
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	endpoint := c.base + "/api/v1/workspaces/" + url.PathEscape(string(workspace)) + "/files/media?" + query.Encode()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("clientkit: build workspace image request: %w", err)
	}
	req.Header.Set("Accept", "application/octet-stream, image/*")
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("clientkit: fetch workspace image: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, APIErrorFromResponse(resp)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxWorkspaceFileMediaBytes+1))
	if err != nil {
		return nil, fmt.Errorf("clientkit: read workspace image: %w", err)
	}
	if len(data) > maxWorkspaceFileMediaBytes {
		return nil, fmt.Errorf("clientkit: workspace image exceeds %d bytes", maxWorkspaceFileMediaBytes)
	}
	return &WorkspaceFileMediaContent{Mime: resp.Header.Get("Content-Type"), Data: data}, nil
}
