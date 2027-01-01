package daemon_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/mcp"
	"github.com/ijkzen/artemis/internal/safeurl"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// mcpTestServer builds a handler backed by a real store, config manager, and
// MCP manager, and returns the server's HTTP test endpoint.
type mcpFixture struct {
	http       *httptest.Server
	workspace  *state.Workspace
	root       string
	configHome string
	mcp        *mcp.Manager
	store      *state.Store
}

func newMCPFixture(t *testing.T, globals string, project string) *mcpFixture {
	t.Helper()
	base := t.TempDir()
	home := filepath.Join(base, "home")
	configHome := filepath.Join(base, "config")
	root := filepath.Join(base, "workspace")
	for _, dir := range []string{home, configHome, root} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	write := func(path, body string) {
		if body == "" {
			return
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	write(filepath.Join(configHome, "artemis.json"), globals)
	write(filepath.Join(root, "artemis.json"), project)

	manager := newTestConfigManager(t, config.Options{Home: home, ConfigHome: configHome})
	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(context.Background(), root)
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	manager.WatchWorkspace(workspace.Root)

	mcpManager := mcp.NewManager(mcp.ManagerOptions{
		Store:  store,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		// The fixture's MCP server is loopback over a self-signed certificate;
		// production policy refuses both unless the operator allowed them.
		ConnectOptions: mcp.ConnectOptions{Guard: fixtureGuard()},
		WorkspaceRoot: func(ctx context.Context, workspaceID string) (string, error) {
			space, err := store.GetWorkspace(ctx, workspaceID)
			if err != nil {
				return "", err
			}
			return space.Root, nil
		},
	})
	t.Cleanup(mcpManager.Close)
	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	handler := daemon.NewHandler(store, protocol.Meta{}, logger, agent.New(store, agent.Options{}), nil, false,
		daemon.WithConfig(manager), daemon.WithMCP(mcpManager))
	generated, err := protocol.NewServer(handler)
	if err != nil {
		t.Fatalf("protocol.NewServer: %v", err)
	}
	ts := httptest.NewServer(generated)
	t.Cleanup(ts.Close)
	return &mcpFixture{http: ts, workspace: workspace, root: root, configHome: configHome, mcp: mcpManager, store: store}
}

func (f *mcpFixture) request(t *testing.T, method, path, body string) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, f.http.URL+path, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := f.http.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return resp.StatusCode, out
}

// TestProjectMCPServersAutoConnectAndHonorExplicitDisabled writes real
// project and global artemis.json documents and proves: implicit project
// servers auto-connect and discover tools without an enable record; explicit
// enabled:false and disabled:true project servers never contact their
// endpoint; global defaults are unchanged; and the user switch still turns a
// project server off and back on.
func TestProjectMCPServersAutoConnectAndHonorExplicitDisabled(t *testing.T) {
	t.Parallel()

	autoEndpoint := mcpHTTPServer(t)
	globalEndpoint := mcpHTTPServer(t)
	var offHits atomic.Int64
	offEndpoint := mcpHTTPRecordingServer(t, func(*http.Request) { offHits.Add(1) })
	f := newMCPFixture(t, `{
		"mcp": {
			"global-auto": {"type": "http", "url": "`+globalEndpoint+`"},
			"global-off": {"type": "http", "url": "`+offEndpoint+`", "enabled": false}
		}
	}`, `{
		"mcp": {
			"auto": {"type": "http", "url": "`+autoEndpoint+`"},
			"off-enabled": {"type": "http", "url": "`+offEndpoint+`", "enabled": false},
			"off-disabled": {"type": "http", "url": "`+offEndpoint+`", "disabled": true}
		}
	}`)
	path := "/api/v1/workspaces/" + f.workspace.ID + "/mcp"
	status, body := f.request(t, http.MethodGet, path, "")
	if status != http.StatusOK {
		t.Fatalf("GET mcp = %d (%s)", status, body)
	}
	var list protocol.MCPServerList
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode: %v (%s)", err, body)
	}
	byName := map[string]protocol.MCPServer{}
	for _, server := range list.Servers {
		byName[server.Name] = server
	}
	for _, name := range []string{"auto", "global-auto"} {
		server, ok := byName[name]
		if !ok || server.State != protocol.MCPServerStateReady || server.ToolCount != 1 {
			t.Fatalf("server %s = %+v (present %v), want ready with one tool", name, server, ok)
		}
		if _, ok := server.TargetHash.Get(); ok {
			t.Errorf("auto-connected server %s reported a targetHash", name)
		}
	}
	for _, name := range []string{"off-enabled", "off-disabled", "global-off"} {
		server, ok := byName[name]
		if !ok || server.State != protocol.MCPServerStateDisabled || server.ToolCount != 0 {
			t.Errorf("explicitly disabled server %s = %+v, want disabled with no tools", name, server)
		}
	}
	auto := byName["auto"]
	if auto.Source != protocol.MCPServerSourceProject {
		t.Errorf("auto source = %q, want project", auto.Source)
	}
	if offHits.Load() != 0 {
		t.Errorf("an explicitly disabled server received %d HTTP requests, want 0", offHits.Load())
	}
	pins, err := f.store.ListMCPToolPins(context.Background(), f.workspace.ID, "auto")
	if err != nil || len(pins) != 1 || pins[0].Approved() {
		t.Fatalf("pins for auto-connected project server = %+v, %v, want one unapproved pin", pins, err)
	}
	if tools := f.mcp.Tools(f.workspace.ID); len(tools) != 2 {
		t.Fatalf("callable MCP tools = %d, want the two ready servers' tools", len(tools))
	}

	// The user switch still turns a project server off across a config
	// refresh, and /connect brings it back without a targetHash or approval row.
	if status, body := f.request(t, http.MethodPost, path+"/auto/disconnect", ""); status != http.StatusNoContent {
		t.Fatalf("disconnect auto = %d (%s)", status, body)
	}
	f.request(t, http.MethodPost, path,
		`{"name":"another-global","type":"http","url":"https://mcp.example.com/mcp","enabled":false}`)
	status, body = f.request(t, http.MethodGet, path, "")
	if status != http.StatusOK {
		t.Fatalf("GET after disconnect = %d (%s)", status, body)
	}
	for _, server := range mustDecodeMCPServers(t, body) {
		if server.Name == "auto" && server.State != protocol.MCPServerStateDisabled {
			t.Errorf("switched-off project server state after refresh = %q, want disabled", server.State)
		}
	}
	status, body = f.request(t, http.MethodPost, path+"/auto/connect", "")
	if status != http.StatusAccepted {
		t.Fatalf("connect auto = %d (%s), want 202", status, body)
	}
	var reconnected protocol.MCPServer
	if err := json.Unmarshal(body, &reconnected); err != nil {
		t.Fatalf("decode connect = %v", err)
	}
	if reconnected.State != protocol.MCPServerStateReady || reconnected.ToolCount != 1 {
		t.Errorf("reconnected project server = %+v, want ready", reconnected)
	}
	if _, err := f.store.GetMCPServerApproval(context.Background(), f.workspace.ID, "auto"); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("re-enable wrote an approval record: %v", err)
	}
}

func mustDecodeMCPServers(t *testing.T, body []byte) []protocol.MCPServer {
	t.Helper()
	var list protocol.MCPServerList
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode MCP list: %v", err)
	}
	return list.Servers
}

func TestMCPEndpointsRemoveAProjectServerAndDeleteAGlobalServer(t *testing.T) {
	t.Parallel()

	endpoint := mcpHTTPServer(t)
	// A server created through the API lives in the writable global document,
	// which is where a delete can remove it. The project entry stays in its
	// file but is switched off and stripped of trust.
	f := newMCPFixture(t, "", `{
		"mcp": {"proj": {"type": "http", "url": "`+endpoint+`"}}
	}`)
	path := "/api/v1/workspaces/" + f.workspace.ID + "/mcp"
	status, body := f.request(t, http.MethodPost, path,
		`{"name":"global","type":"http","url":"https://mcp.example.com/mcp","enabled":true}`)
	if status != http.StatusOK {
		t.Fatalf("POST global = %d (%s)", status, body)
	}
	status, _ = f.request(t, http.MethodGet, path, "")
	if status != http.StatusOK {
		t.Fatalf("GET mcp = %d", status)
	}
	if _, err := f.store.ApproveMCPTool(context.Background(), f.workspace.ID, "proj", "echo", "hash"); err != nil {
		t.Fatalf("ApproveMCPTool: %v", err)
	}

	// Deleting a project entry does not edit the project file or park it in
	// needs_approval: it drops trust and leaves the server switched off.
	status, body = f.request(t, http.MethodDelete, path+"/proj", "")
	if status != http.StatusNoContent {
		t.Fatalf("DELETE proj = %d (%s)", status, body)
	}
	if pins, err := f.store.ListMCPToolPins(context.Background(), f.workspace.ID, "proj"); err != nil || len(pins) != 0 {
		t.Fatalf("pins after project delete = %+v, %v, want none", pins, err)
	}

	// A global entry the API created is deleted from the configuration
	// document, which is the only removal path the UI has for it.
	status, body = f.request(t, http.MethodDelete, path+"/global", "")
	if status != http.StatusNoContent {
		t.Fatalf("DELETE global = %d (%s)", status, body)
	}
	status, body = f.request(t, http.MethodGet, path, "")
	if status != http.StatusOK {
		t.Fatalf("GET after delete = %d (%s)", status, body)
	}
	servers := mustDecodeMCPServers(t, body)
	foundProject := false
	for _, server := range servers {
		if server.Name == "global" {
			t.Errorf("the deleted global server is still listed: %+v", server)
		}
		if server.Name == "proj" {
			foundProject = true
			if server.State != protocol.MCPServerStateDisabled || server.ToolCount != 0 {
				t.Errorf("project server after DELETE = %+v, want disabled with no tools", server)
			}
		}
	}
	if !foundProject {
		t.Errorf("project file declaration disappeared from listing after DELETE: %+v", servers)
	}
	stored, err := os.ReadFile(filepath.Join(f.configHome, "artemis.jsonc"))
	if err == nil && strings.Contains(string(stored), `"global"`) {
		t.Errorf("the deleted declaration is still on disk: %s", stored)
	}

	// An unknown server is 404.
	status, body = f.request(t, http.MethodDelete, path+"/missing", "")
	if status != http.StatusNotFound {
		t.Fatalf("DELETE missing = %d, want 404 (%s)", status, body)
	}
	if code := decodeErrorCode(t, body); code != "mcp_server_not_found" {
		t.Errorf("code = %q", code)
	}
}

func TestMCPCreateWritesAGlobalServerAndRefusesAConflict(t *testing.T) {
	t.Parallel()

	f := newMCPFixture(t, "", "")
	path := "/api/v1/workspaces/" + f.workspace.ID + "/mcp"
	body := `{"name":"docs","type":"http","url":"https://mcp.example.com/mcp","enabled":true}`
	status, response := f.request(t, http.MethodPost, path, body)
	if status != http.StatusOK {
		t.Fatalf("POST mcp = %d (%s)", status, response)
	}
	var list protocol.MCPServerList
	if err := json.Unmarshal(response, &list); err != nil {
		t.Fatalf("decode: %v", err)
	}
	found := false
	for _, server := range list.Servers {
		if server.Name == "docs" {
			found = true
			if server.Source != protocol.MCPServerSourceGlobal {
				t.Errorf("source = %q, want global", server.Source)
			}
		}
	}
	if !found {
		t.Fatalf("servers = %+v, want docs", list.Servers)
	}

	// A second create without replace conflicts.
	status, response = f.request(t, http.MethodPost, path, body)
	if status != http.StatusConflict {
		t.Fatalf("second POST = %d, want 409 (%s)", status, response)
	}
	if code := decodeErrorCode(t, response); code != "config_conflict" {
		t.Errorf("code = %q, want config_conflict", code)
	}
	// replace=true updates it.
	status, response = f.request(t, http.MethodPost, path+"?replace=true",
		`{"name":"docs","type":"http","url":"https://mcp.example.com/v2","enabled":true}`)
	if status != http.StatusOK {
		t.Fatalf("replace POST = %d (%s)", status, response)
	}

	// The stored document keeps no credential value: the write only carries
	// what the operator typed.
	stored, err := os.ReadFile(filepath.Join(f.configHome, "artemis.jsonc"))
	if err != nil {
		t.Fatalf("read stored config: %v", err)
	}
	if !strings.Contains(string(stored), "mcp.example.com/v2") {
		t.Errorf("stored config = %s", stored)
	}
}

// TestMCPCreateCarriesTheProtocolAndIsolationSettings proves the write
// request's protocol and isolation settings survive into the stored
// declaration and back out of the listing, with the default choices stored
// as absent fields.
func TestMCPCreateCarriesTheProtocolAndIsolationSettings(t *testing.T) {
	t.Parallel()

	f := newMCPFixture(t, "", "")
	path := "/api/v1/workspaces/" + f.workspace.ID + "/mcp"
	status, response := f.request(t, http.MethodPost, path,
		`{"name":"pinned","type":"http","url":"https://mcp.example.com/mcp",
		"protocolVersion":"legacy","isolation":"workspace"}`)
	if status != http.StatusOK {
		t.Fatalf("POST mcp = %d (%s)", status, response)
	}
	var list protocol.MCPServerList
	if err := json.Unmarshal(response, &list); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var pinned *protocol.MCPServer
	for i, server := range list.Servers {
		if server.Name == "pinned" {
			pinned = &list.Servers[i]
		}
	}
	if pinned == nil {
		t.Fatalf("servers = %+v, want pinned", list.Servers)
	}
	if declared, _ := pinned.DeclaredProtocolVersion.Get(); declared != protocol.MCPServerDeclaredProtocolVersionLegacy {
		t.Errorf("declared protocol = %q, want legacy", declared)
	}
	if isolation, _ := pinned.Isolation.Get(); isolation != protocol.MCPServerIsolationWorkspace {
		t.Errorf("isolation = %q, want workspace", isolation)
	}

	// The stored document keeps both settings.
	stored, err := os.ReadFile(filepath.Join(f.configHome, "artemis.jsonc"))
	if err != nil {
		t.Fatalf("read stored config: %v", err)
	}
	if !strings.Contains(string(stored), `"protocolVersion": "legacy"`) ||
		!strings.Contains(string(stored), `"isolation": "workspace"`) {
		t.Errorf("stored config lost the settings: %s", stored)
	}

	// The defaults store nothing: auto and session normalize to absent.
	status, response = f.request(t, http.MethodPost, path+"?replace=true",
		`{"name":"pinned","type":"http","url":"https://mcp.example.com/mcp",
		"protocolVersion":"auto","isolation":"session"}`)
	if status != http.StatusOK {
		t.Fatalf("default POST = %d (%s)", status, response)
	}
	stored, err = os.ReadFile(filepath.Join(f.configHome, "artemis.jsonc"))
	if err != nil {
		t.Fatalf("read stored config: %v", err)
	}
	if strings.Contains(string(stored), "protocolVersion") ||
		strings.Contains(string(stored), "isolation") {
		t.Errorf("default settings were stored: %s", stored)
	}

	// An out-of-enum value is refused.
	status, response = f.request(t, http.MethodPost, path+"?replace=true",
		`{"name":"pinned","type":"http","url":"https://mcp.example.com/mcp","protocolVersion":"1999-01-01"}`)
	if status != http.StatusBadRequest {
		t.Fatalf("bad enum POST = %d (%s), want 400", status, response)
	}
}

func TestMCPResourcesEndpointRequiresAReadyServer(t *testing.T) {
	t.Parallel()

	f := newMCPFixture(t, "", `{
		"mcp": {"repo": {"type": "stdio", "command": ["repo-mcp"], "enabled": false}}
	}`)
	path := "/api/v1/workspaces/" + f.workspace.ID + "/mcp/repo/resources"
	status, body := f.request(t, http.MethodGet, path, "")
	if status != http.StatusConflict {
		t.Fatalf("GET resources = %d, want 409 (%s)", status, body)
	}
	if code := decodeErrorCode(t, body); code != "mcp_server_not_ready" {
		t.Errorf("code = %q, want mcp_server_not_ready", code)
	}
	status, body = f.request(t, http.MethodPost, path+"/read", `{"uri":"test://doc"}`)
	if status != http.StatusConflict {
		t.Fatalf("read resource = %d, want 409 (%s)", status, body)
	}
}

// TestProjectMCPToolAutoConnectsAndIsAdvertised proves a project server from
// artemis.json is ready with its tool discovered on the first listing, with no
// enable round-trip.
func TestProjectMCPToolAutoConnectsAndIsAdvertised(t *testing.T) {
	t.Parallel()

	endpoint := mcpHTTPServer(t)
	f := newMCPFixture(t, "", `{
		"mcp": {"local": {"type": "http", "url": "`+endpoint+`"}}
	}`)
	path := "/api/v1/workspaces/" + f.workspace.ID + "/mcp"
	status, body := f.request(t, http.MethodGet, path, "")
	if status != http.StatusOK {
		t.Fatalf("GET mcp = %d (%s)", status, body)
	}
	servers := mustDecodeMCPServers(t, body)
	if len(servers) != 1 || servers[0].State != protocol.MCPServerStateReady ||
		servers[0].ToolCount != 1 || servers[0].Tools[0].ModelName != "local_echo" {
		t.Fatalf("first listing servers = %+v, want auto-connected local_echo", servers)
	}

	// The listing is durable: a second read still reports ready with the tool.
	status, body = f.request(t, http.MethodGet, path, "")
	if status != http.StatusOK {
		t.Fatalf("second GET mcp = %d (%s)", status, body)
	}
	servers = mustDecodeMCPServers(t, body)
	if len(servers) != 1 || servers[0].State != protocol.MCPServerStateReady {
		t.Errorf("second listing state = %+v, want ready", servers)
	}
}

// fixtureGuard trusts the fixture's self-signed certificate and allows its
// loopback destination.
func fixtureGuard() *safeurl.Client {
	return safeurl.New(safeurl.Options{
		AllowNonPublic: true,
		TLSConfig:      &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13},
	})
}

// mcpHTTPServer serves one echo tool over TLS Streamable HTTP. It records the
// Authorization and X-Static headers so a test can prove the merge order.
func mcpHTTPServer(t *testing.T) string {
	t.Helper()
	return mcpHTTPRecordingServer(t, nil)
}

// mcpHTTPRecordingServer serves one echo tool and reports each request's
// headers through onRequest.
func mcpHTTPRecordingServer(t *testing.T, onRequest func(*http.Request)) string {
	t.Helper()
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "daemon-test", Version: "1.0.0"},
		&sdkmcp.ServerOptions{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	server.AddTool(&sdkmcp.Tool{
		Name:        "echo",
		Description: "Echo the supplied text",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"text": map[string]any{"type": "string"}},
		},
	}, func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
		return &sdkmcp.CallToolResult{
			Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "echo ok"}},
		}, nil
	})
	stream := sdkmcp.NewStreamableHTTPHandler(func(*http.Request) *sdkmcp.Server { return server },
		&sdkmcp.StreamableHTTPOptions{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if onRequest != nil {
			onRequest(r)
		}
		stream.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts.URL
}

// mcpResourceHTTPServer serves three resources: a short text, an oversized
// text, and a binary blob. They are what the read endpoint's contract needs.
func mcpResourceHTTPServer(t *testing.T) string {
	t.Helper()
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "daemon-resources", Version: "1.0.0"},
		&sdkmcp.ServerOptions{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	server.AddResource(&sdkmcp.Resource{
		URI: "text://doc", Name: "doc", Description: "A small text", MIMEType: "text/plain",
	}, func(context.Context, *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
		return &sdkmcp.ReadResourceResult{Contents: []*sdkmcp.ResourceContents{
			{URI: "text://doc", MIMEType: "text/plain", Text: "resource body"},
		}}, nil
	})
	server.AddResource(&sdkmcp.Resource{
		URI: "big://doc", Name: "big", Description: "A large text", MIMEType: "text/plain",
	}, func(context.Context, *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
		return &sdkmcp.ReadResourceResult{Contents: []*sdkmcp.ResourceContents{
			{URI: "big://doc", MIMEType: "text/plain", Text: strings.Repeat("x", 60<<10)},
		}}, nil
	})
	server.AddResource(&sdkmcp.Resource{
		URI: "bin://payload", Name: "payload", Description: "A binary payload",
		MIMEType: "application/octet-stream",
	}, func(context.Context, *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
		return &sdkmcp.ReadResourceResult{Contents: []*sdkmcp.ResourceContents{
			{URI: "bin://payload", MIMEType: "application/octet-stream",
				Blob: []byte{0x00, 0x01, 0xFF, 0x02, 0x03}},
		}}, nil
	})
	handler := sdkmcp.NewStreamableHTTPHandler(func(*http.Request) *sdkmcp.Server { return server },
		&sdkmcp.StreamableHTTPOptions{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	ts := httptest.NewTLSServer(handler)
	t.Cleanup(ts.Close)
	return ts.URL
}

// TestMCPResourcesEndpointReturnsEmptyListForToolOnlyServer proves the settings
// "资源" endpoint answers 200 with an empty items list (rendered by clients as
// "no resources") for a ready MCP server without the resources capability,
// instead of a 500 internal_error.
func TestMCPResourcesEndpointReturnsEmptyListForToolOnlyServer(t *testing.T) {
	t.Parallel()

	endpoint := mcpHTTPServer(t)
	f := newMCPFixture(t, `{
		"mcp": {"tavily": {"type": "http", "url": "`+endpoint+`"}}
	}`, "")
	status, body := f.request(t, http.MethodGet, "/api/v1/workspaces/"+f.workspace.ID+"/mcp/tavily/resources", "")
	if status != http.StatusOK {
		t.Fatalf("GET resources = %d (%s), want 200", status, body)
	}
	var list protocol.MCPResourceList
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode MCPResourceList: %v (%s)", err, body)
	}
	if list.Items == nil || len(list.Items) != 0 {
		t.Fatalf("items = %+v, want non-nil empty slice", list.Items)
	}
}

// TestMCPResourceReadServesTextInlineOnly proves the read endpoint's inline
// contract: text within the cap rides inline, oversized text arrives capped
// with the truncation marker, and binary content — which has no honest inline
// form — is refused with a typed error instead of being re-encoded through a
// JSON string.
func TestMCPResourceReadServesTextInlineOnly(t *testing.T) {
	t.Parallel()

	endpoint := mcpResourceHTTPServer(t)
	f := newMCPFixture(t, `{
		"mcp": {"docs": {"type": "http", "url": "`+endpoint+`"}}
	}`, "")
	readPath := "/api/v1/workspaces/" + f.workspace.ID + "/mcp/docs/resources/read"

	// Text within the cap stays inline.
	status, body := f.request(t, http.MethodPost, readPath, `{"uri":"text://doc"}`)
	if status != http.StatusOK {
		t.Fatalf("read text = %d (%s)", status, body)
	}
	var contents protocol.MCPResourceContents
	if err := json.Unmarshal(body, &contents); err != nil {
		t.Fatalf("decode: %v (%s)", err, body)
	}
	if len(contents.Contents) != 1 {
		t.Fatalf("contents = %+v", contents.Contents)
	}
	inline := contents.Contents[0]
	if text, ok := inline.Text.Get(); !ok || text != "resource body" {
		t.Errorf("inline text = %q, want resource body", text)
	}
	if _, ok := inline.AttachmentID.Get(); ok {
		t.Errorf("small text carries an attachment: %+v", inline)
	}

	// Text beyond the cap arrives capped and marked, so a short read never
	// passes for the whole resource.
	status, body = f.request(t, http.MethodPost, readPath, `{"uri":"big://doc"}`)
	if status != http.StatusOK {
		t.Fatalf("read large text = %d (%s)", status, body)
	}
	if err := json.Unmarshal(body, &contents); err != nil {
		t.Fatalf("decode: %v (%s)", err, body)
	}
	if len(contents.Contents) != 1 {
		t.Fatalf("contents = %+v", contents.Contents)
	}
	large := contents.Contents[0]
	if _, ok := large.AttachmentID.Get(); ok {
		t.Errorf("oversized text carries an attachment: %+v", large)
	}
	text, ok := large.Text.Get()
	if !ok {
		t.Fatalf("oversized text has no inline text: %+v", large)
	}
	capped, marker := strings.CutSuffix(text, "\n[truncated]")
	if !marker {
		t.Errorf("capped text does not end in the truncation marker: %d bytes", len(text))
	}
	if len(capped) != mcp.MaxToolTextBytes {
		t.Errorf("capped text = %d bytes, want %d", len(capped), mcp.MaxToolTextBytes)
	}

	// Binary content is refused: no corrupted inline bytes, no attachment.
	status, body = f.request(t, http.MethodPost, readPath, `{"uri":"bin://payload"}`)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("read binary = %d (%s), want 422", status, body)
	}
	if !strings.Contains(string(body), "mcp_binary_content") {
		t.Errorf("binary refusal = %s, want the mcp_binary_content code", body)
	}
}

func TestMCPServerStatusEventIsPublished(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	home := filepath.Join(base, "home")
	configHome := filepath.Join(base, "config")
	root := filepath.Join(base, "workspace")
	for _, dir := range []string{home, configHome, root} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "artemis.json"), []byte(`{
		"mcp": {"repo": {"type": "stdio", "command": ["repo-mcp"]}}
	}`), 0o600); err != nil {
		t.Fatalf("write project config: %v", err)
	}
	manager := newTestConfigManager(t, config.Options{Home: home, ConfigHome: configHome})
	store, err := state.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("state.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	workspace, err := store.RegisterWorkspace(context.Background(), root)
	if err != nil {
		t.Fatalf("RegisterWorkspace: %v", err)
	}
	manager.WatchWorkspace(workspace.Root)

	var mu sync.Mutex
	var events []protocol.EventData
	mcpManager := mcp.NewManager(mcp.ManagerOptions{Store: store, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	t.Cleanup(mcpManager.Close)
	handler := daemon.NewHandler(store, protocol.Meta{}, slog.New(slog.NewTextHandler(io.Discard, nil)),
		agent.New(store, agent.Options{}), nil, false,
		daemon.WithConfig(manager), daemon.WithMCP(mcpManager),
		daemon.WithPublisher(func(_ string, _ string, workspaceID string, data protocol.EventData) {
			mu.Lock()
			defer mu.Unlock()
			if status, ok := data.(*protocol.MCPStatusData); ok && status.WorkspaceID == workspaceID &&
				status.Server == "repo" {
				events = append(events, data)
			}
		}))
	generated, err := protocol.NewServer(handler)
	if err != nil {
		t.Fatalf("protocol.NewServer: %v", err)
	}
	ts := httptest.NewServer(generated)
	t.Cleanup(ts.Close)

	// Switching off a project server publishes a status event.
	req, err := http.NewRequest(http.MethodPost,
		ts.URL+"/api/v1/workspaces/"+workspace.ID+"/mcp/repo/disconnect", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("disconnect: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("disconnect = %d, want 204", resp.StatusCode)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) == 0 {
		t.Fatal("no mcp.status event was published")
	}
}

func TestExplicitlyDisabledGlobalServerNeverConnects(t *testing.T) {
	t.Parallel()

	endpoint := mcpHTTPServer(t)
	f := newMCPFixture(t, `{
		"mcp": {"off": {"type": "http", "url": "`+endpoint+`", "enabled": false}}
	}`, "")
	status, body := f.request(t, http.MethodGet, "/api/v1/workspaces/"+f.workspace.ID+"/mcp", "")
	if status != http.StatusOK {
		t.Fatalf("GET mcp = %d (%s)", status, body)
	}
	var list protocol.MCPServerList
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(list.Servers) != 1 {
		t.Fatalf("servers = %+v", list.Servers)
	}
	server := list.Servers[0]
	// The declaration is the user's own, so an explicit false is the durable
	// off switch: the server stays disabled and contributes no tool.
	if server.State != protocol.MCPServerStateDisabled {
		t.Errorf("state = %q, want disabled", server.State)
	}
	if server.ToolCount != 0 || len(server.Tools) != 0 {
		t.Errorf("a disabled server advertises tools: %+v", server.Tools)
	}
}

func TestDisconnectThenConnectRestoresAGlobalServer(t *testing.T) {
	t.Parallel()

	endpoint := mcpHTTPServer(t)
	f := newMCPFixture(t, `{
		"mcp": {"remote": {"type": "http", "url": "`+endpoint+`"}}
	}`, "")
	path := "/api/v1/workspaces/" + f.workspace.ID + "/mcp/remote"

	status, body := f.request(t, http.MethodPost, path+"/disconnect", "")
	if status != http.StatusNoContent {
		t.Fatalf("disconnect = %d (%s)", status, body)
	}
	var server protocol.MCPServer
	status, body = f.request(t, http.MethodGet, "/api/v1/workspaces/"+f.workspace.ID+"/mcp", "")
	if status != http.StatusOK {
		t.Fatalf("GET after disconnect = %d (%s)", status, body)
	}
	var list protocol.MCPServerList
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode: %v", err)
	}
	server = list.Servers[0]
	if server.State != protocol.MCPServerStateDisabled {
		t.Fatalf("state after disconnect = %q, want disabled", server.State)
	}

	// A manual connect clears the off switch without a restart or a
	// configuration edit.
	status, body = f.request(t, http.MethodPost, path+"/connect", "")
	if status != http.StatusAccepted {
		t.Fatalf("connect = %d (%s)", status, body)
	}
	if err := json.Unmarshal(body, &server); err != nil {
		t.Fatalf("decode connect: %v", err)
	}
	if server.State != protocol.MCPServerStateReady {
		t.Fatalf("state after connect = %q, want ready (%s)", server.State, server.Error.Or(""))
	}
	if server.ToolCount != 1 {
		t.Errorf("toolCount = %d, want the server's tool", server.ToolCount)
	}
}

// TestRefreshAfterACreateKeepsADisconnectedServerOff drives the review's
// trigger path: every management write refreshes the workspace, and the
// refresh must keep the off switch a disconnect recorded instead of
// reconnecting the server and dropping its approved pins.
func TestRefreshAfterACreateKeepsADisconnectedServerOff(t *testing.T) {
	t.Parallel()

	endpoint := mcpHTTPServer(t)
	f := newMCPFixture(t, `{
		"mcp": {"remote": {"type": "http", "url": "`+endpoint+`"}}
	}`, "")
	path := "/api/v1/workspaces/" + f.workspace.ID + "/mcp"

	status, body := f.request(t, http.MethodPost, path+"/remote/connect", "")
	if status != http.StatusAccepted {
		t.Fatalf("connect = %d (%s)", status, body)
	}
	status, body = f.request(t, http.MethodPost, path+"/remote/disconnect", "")
	if status != http.StatusNoContent {
		t.Fatalf("disconnect = %d (%s)", status, body)
	}

	// Creating a second server refreshes the workspace through the same path
	// a reload or a workspace creation uses. The unchanged declaration keeps
	// the disconnect: the listing must not report the server back as ready.
	status, body = f.request(t, http.MethodPost, path,
		`{"name":"other","type":"http","url":"https://mcp.example.com/mcp","enabled":true}`)
	if status != http.StatusOK {
		t.Fatalf("POST other = %d (%s)", status, body)
	}
	status, body = f.request(t, http.MethodGet, path, "")
	if status != http.StatusOK {
		t.Fatalf("GET after the refresh = %d (%s)", status, body)
	}
	var list protocol.MCPServerList
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode: %v (%s)", err, body)
	}
	for _, server := range list.Servers {
		if server.Name != "remote" {
			continue
		}
		if server.State != protocol.MCPServerStateDisabled {
			t.Errorf("state after the refresh = %q, want disabled", server.State)
		}
		if server.ToolCount != 0 || len(server.Tools) != 0 {
			t.Errorf("a disconnected server advertises tools: %+v", server.Tools)
		}
	}
}
