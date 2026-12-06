package clientkit

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/version"
	"github.com/ijkzen/artemis/protocol"
)

// maxMetaBytes bounds the /meta response.
const maxMetaBytes = 1 << 20

// maxJSONBodyBytes bounds every decoded JSON body: twice the server's event
// payload limit, so a focused session at its documented message bound fits.
const maxJSONBodyBytes = 4 << 20

// DefaultRequestTimeout bounds every non-stream request, including the /meta
// handshake: the server cuts requests at 30 seconds, and a client that waits
// longer waits on a dead peer.
const DefaultRequestTimeout = 30 * time.Second

// IncompatibleError reports that the server speaks a different protocol major,
// requires a newer client, or reported metadata the client cannot act on.
type IncompatibleError struct {
	ServerProtocol   string
	ClientProtocol   string
	MinClientVersion string
	Reason           string
}

func (e *IncompatibleError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("clientkit: incompatible server: %s", e.Reason)
	}
	return fmt.Sprintf("clientkit: incompatible server protocol %s (client speaks %s)", e.ServerProtocol, e.ClientProtocol)
}

// MissingCapabilityError reports capabilities the connection requires that the
// server does not advertise in /meta.
type MissingCapabilityError struct {
	Missing    []string
	Advertised []string
}

func (e *MissingCapabilityError) Error() string {
	return fmt.Sprintf("clientkit: server is missing required capabilities %v", e.Missing)
}

// ErrCapabilityAbsent reports a call the capability gate refused because the
// server does not advertise the capability. Endpoints behind an absent
// capability are never called.
var ErrCapabilityAbsent = fmt.Errorf("clientkit: the server does not advertise this capability")

// fetchMeta performs the unauthenticated GET /meta with the connection's
// client. The handshake is bounded like every non-stream request, so a peer
// that black-holes it cannot hold the machine in connecting.
func (c *Connection) fetchMeta(ctx context.Context) (*protocol.Meta, error) {
	reqCtx, cancel := context.WithTimeout(ctx, c.requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, c.base+"/meta", nil)
	if err != nil {
		return nil, fmt.Errorf("clientkit: build handshake request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("clientkit: handshake with %s: %w", c.base, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUpgradeRequired {
			return nil, &IncompatibleError{
				ClientProtocol: protocol.ProtocolVersion,
				Reason:         APIErrorFromResponse(resp).Message,
			}
		}
		return nil, APIErrorFromResponse(resp)
	}

	var meta protocol.Meta
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxMetaBytes)).Decode(&meta); err != nil {
		return nil, fmt.Errorf("clientkit: decode server metadata: %w", err)
	}
	return &meta, nil
}

// validateMeta rejects a server the connection must not authenticate to: a
// reported fingerprint that does not match the pin, a different protocol
// major, a minimum client version above this build, or a missing required
// capability. Every failure here is terminal.
func (c *Connection) validateMeta(meta *protocol.Meta) error {
	if c.direct {
		reported, err := protocol.ParseFingerprint(meta.Fingerprint)
		if err != nil {
			return &IncompatibleError{
				ServerProtocol: meta.ProtocolVersion,
				Reason:         "server reported an invalid certificate fingerprint",
			}
		}
		if subtle.ConstantTimeCompare(reported[:], c.cfg.Pin[:]) != 1 {
			return &PinMismatchError{
				Expected: protocol.FormatFingerprint(c.cfg.Pin),
				Actual:   meta.Fingerprint,
			}
		}
	}

	serverMajor, ok := protocol.MajorVersion(meta.ProtocolVersion)
	clientMajor, clientOK := protocol.MajorVersion(protocol.ProtocolVersion)
	if !ok || !clientOK || serverMajor != clientMajor {
		return &IncompatibleError{
			ServerProtocol:   meta.ProtocolVersion,
			ClientProtocol:   protocol.ProtocolVersion,
			MinClientVersion: meta.MinClientVersion,
			Reason: fmt.Sprintf("server speaks protocol %s, client speaks %s",
				meta.ProtocolVersion, protocol.ProtocolVersion),
		}
	}

	if !version.AtLeast(c.clientVersion, meta.MinClientVersion) {
		return &IncompatibleError{
			ServerProtocol:   meta.ProtocolVersion,
			ClientProtocol:   protocol.ProtocolVersion,
			MinClientVersion: meta.MinClientVersion,
			Reason: fmt.Sprintf("server requires client version %s or newer (this client is %s)",
				meta.MinClientVersion, c.clientVersion),
		}
	}

	if missing := missingCapabilities(c.cfg.RequiredCapabilities, meta.Capabilities); len(missing) > 0 {
		return &MissingCapabilityError{
			Missing:    missing,
			Advertised: append([]string(nil), meta.Capabilities...),
		}
	}
	return nil
}

func missingCapabilities(required, advertised []string) []string {
	if len(required) == 0 {
		return nil
	}
	have := make(map[string]struct{}, len(advertised))
	for _, capability := range advertised {
		have[capability] = struct{}{}
	}
	var missing []string
	for _, capability := range required {
		if _, ok := have[capability]; !ok {
			missing = append(missing, capability)
		}
	}
	return missing
}

// fetchWorkspaces reads every workspace page.
func (c *Connection) fetchWorkspaces(ctx context.Context) (*protocol.WorkspaceList, error) {
	var all []protocol.Workspace
	cursor := ""
	for {
		var page protocol.WorkspaceList
		query := url.Values{}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		if err := c.getJSON(ctx, "/api/v1/workspaces?"+query.Encode(), &page); err != nil {
			return nil, err
		}
		all = append(all, page.Items...)
		next, ok := page.NextCursor.Get()
		if !ok || next == "" {
			return &protocol.WorkspaceList{Items: all}, nil
		}
		cursor = next
	}
}

// fetchSessions reads every session summary page.
func (c *Connection) fetchSessions(ctx context.Context) (*protocol.SessionList, error) {
	var all []protocol.Session
	cursor := ""
	for {
		var page protocol.SessionList
		query := url.Values{}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		if err := c.getJSON(ctx, "/api/v1/sessions?"+query.Encode(), &page); err != nil {
			return nil, err
		}
		all = append(all, page.Items...)
		next, ok := page.NextCursor.Get()
		if !ok || next == "" {
			return &protocol.SessionList{Items: all}, nil
		}
		cursor = next
	}
}

// fetchSessionSync performs the session's sync read.
func (c *Connection) fetchSessionSync(ctx context.Context, id protocol.ID) (*protocol.SessionSync, error) {
	var sync protocol.SessionSync
	path := "/api/v1/sessions/" + url.PathEscape(string(id)) + "/sync"
	if err := c.getJSON(ctx, path, &sync); err != nil {
		return nil, err
	}
	return &sync, nil
}

// fetchPermissions reads the session's pending permission requests. Pending
// requests are memory-only, so a reconnect refetches them with the sync read.
func (c *Connection) fetchPermissions(ctx context.Context, id protocol.ID) (*protocol.PermissionRequestList, error) {
	var list protocol.PermissionRequestList
	path := "/api/v1/sessions/" + url.PathEscape(string(id)) + "/permissions"
	if err := c.getJSON(ctx, path, &list); err != nil {
		return nil, err
	}
	return &list, nil
}

// getJSON issues an authenticated GET and decodes the JSON body.
func (c *Connection) getJSON(ctx context.Context, path string, into any) error {
	reqCtx, cancel := context.WithTimeout(ctx, c.requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return fmt.Errorf("clientkit: build request %s: %w", path, err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("clientkit: GET %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUpgradeRequired {
			return &IncompatibleError{
				ClientProtocol: protocol.ProtocolVersion,
				Reason:         APIErrorFromResponse(resp).Message,
			}
		}
		return APIErrorFromResponse(resp)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSONBodyBytes)).Decode(into); err != nil {
		return fmt.Errorf("clientkit: decode %s: %w", path, err)
	}
	return nil
}

// openStream attaches to one event stream path.
func (c *Connection) openStream(ctx context.Context, path string) (*EventStream, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return nil, fmt.Errorf("clientkit: build stream request: %w", err)
	}
	return OpenEventStream(ctx, c.client, req, c.heartbeat)
}

// sessionLogPath builds the durable log attach path.
func sessionLogPath(id protocol.ID, after int64, follow bool) string {
	query := url.Values{"after": {strconv.FormatInt(after, 10)}}
	if follow {
		query.Set("follow", "true")
	}
	return "/api/v1/sessions/" + url.PathEscape(string(id)) + "/log?" + query.Encode()
}

// trimEndpoint normalizes an endpoint the same way every caller does.
func trimEndpoint(endpoint string) string {
	return strings.TrimRight(strings.TrimSpace(endpoint), "/")
}
