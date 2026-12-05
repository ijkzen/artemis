package sdk

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	ht "github.com/ogen-go/ogen/http"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

// ExportSession streams the session's archive to w. By default the archive
// carries the session's descendant sessions; exporting a child session also
// includes its ancestor chain so parent links stay resolvable. The server
// refuses a busy session with a 409 APIError and an oversized archive with a
// 413 APIError.
func (c *Client) ExportSession(ctx context.Context, id protocol.ID, includeChildren bool, w io.Writer) error {
	c.mu.Lock()
	switch {
	case c.closed:
		c.mu.Unlock()
		return ErrClosed
	case !c.connected:
		c.mu.Unlock()
		return ErrNotConnected
	}
	baseURL, httpClient := c.baseURL, c.http
	c.mu.Unlock()

	endpoint := strings.TrimRight(baseURL, "/") + "/api/v1/sessions/" +
		url.PathEscape(string(id)) + "/export?includeChildren=" + strconv.FormatBool(includeChildren)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return fmt.Errorf("sdk: build export request: %w", err)
	}
	request.Header.Set("Accept", "application/zip")

	response, err := httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("sdk: export session: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return toAPIError(clientkit.APIErrorFromResponse(response))
	}
	if _, err := io.Copy(w, response.Body); err != nil {
		return fmt.Errorf("sdk: read session archive: %w", err)
	}
	return nil
}

// ImportSessions imports a session archive into the explicit workspace and
// returns its result. An identical re-import is a no-op; different content
// under an existing session ID is a 409 APIError with code `id_conflict`.
func (c *Client) ImportSessions(ctx context.Context, workspaceID protocol.ID, filename string, archive io.Reader, size int64) (*protocol.ImportResult, error) {
	api, err := c.generated()
	if err != nil {
		return nil, err
	}
	result, err := api.ImportSessions(ctx, &protocol.ImportSessionsReq{
		File: []ht.MultipartFile{{
			Name: filename,
			File: archive,
			Size: size,
		}},
		WorkspaceID: workspaceID,
	})
	return result, publicError(err)
}
