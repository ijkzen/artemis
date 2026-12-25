package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/credential"
	"github.com/ijkzen/artemis/internal/mcp"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// WithMCP attaches the MCP client manager. Without it the MCP endpoints report
// the feature as unavailable and no MCP tool is advertised.
func WithMCP(manager *mcp.Manager) HandlerOption {
	return func(h *Handler) { h.mcp = manager }
}

// mcpUnavailable is the uniform answer when no manager is attached.
func mcpUnavailable() error {
	return apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
		"mcp_unavailable", "the MCP client is unavailable")
}

// mcpNotFound is the answer for an unknown server name.
func mcpNotFound() error {
	return apierr.New(http.StatusNotFound, apierr.TypeNotFound,
		"mcp_server_not_found", "MCP server not found")
}

// mcpNotReady is the answer for a call against a server with no connection.
func mcpNotReady() error {
	return apierr.New(http.StatusConflict, apierr.TypeConflict,
		"mcp_server_not_ready", "the MCP server is not ready")
}

// mcpTargetChanged is the answer for an enable whose hash no longer matches.
func mcpTargetChanged() error {
	return apierr.New(http.StatusConflict, apierr.TypeConflict,
		"mcp_target_changed", "the MCP server declaration changed; reload and enable it again")
}

// workspaceForMCP resolves the path's workspace or answers 404.
func (h *Handler) workspaceForMCP(ctx context.Context, id protocol.ID) (*state.Workspace, error) {
	workspace, err := h.store.GetWorkspace(ctx, string(id))
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	return workspace, nil
}

// ListMCPServers implements GET /api/v1/workspaces/{id}/mcp.
func (h *Handler) ListMCPServers(ctx context.Context, params protocol.ListMCPServersParams) (*protocol.MCPServerList, error) {
	workspace, err := h.workspaceForMCP(ctx, params.ID)
	if err != nil {
		return nil, err
	}
	if h.mcp == nil {
		return nil, mcpUnavailable()
	}
	h.ensureMCP(ctx, workspace)
	statuses := h.mcp.Servers(workspace.ID)
	list := &protocol.MCPServerList{Servers: make([]protocol.MCPServer, 0, len(statuses))}
	for _, status := range statuses {
		list.Servers = append(list.Servers, toProtocolMCPServer(status))
	}
	return list, nil
}

// CreateMCPServer implements POST /api/v1/workspaces/{id}/mcp. It writes a
// global declaration and hot-reloads it.
func (h *Handler) CreateMCPServer(ctx context.Context, req *protocol.MCPServerWriteRequest, params protocol.CreateMCPServerParams) (*protocol.MCPServerList, error) {
	workspace, err := h.workspaceForMCP(ctx, params.ID)
	if err != nil {
		return nil, err
	}
	if h.config == nil {
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"config_unavailable", "configuration manager unavailable")
	}
	if h.mcp == nil {
		return nil, mcpUnavailable()
	}
	if req == nil {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_body", "invalid request body")
	}
	declaration := config.MCPServer{
		Type:       string(req.Type),
		Command:    append([]string(nil), req.Command...),
		URL:        req.URL.Or(""),
		Cwd:        req.Cwd.Or(""),
		Credential: req.Credential.Or(""),
		TimeoutMs:  req.TimeoutMs.Or(0),
		Enabled:    req.Enabled.Or(true),
		// The write request carries the schema's three-value protocol enum;
		// `auto` stores as empty, which is what negotiation reads.
		ProtocolVersion: protocolVersionOf(string(req.ProtocolVersion.Or(""))),
		Isolation:       string(req.Isolation.Or("")),
	}
	if declaration.Isolation == string(protocol.MCPServerWriteRequestIsolationSession) {
		declaration.Isolation = ""
	}
	if env, ok := req.Env.Get(); ok {
		declaration.Env = map[string]string(env)
	}
	if headers, ok := req.Headers.Get(); ok {
		declaration.Headers = map[string]string(headers)
	}
	if _, err := h.config.PutMCPServer(req.Name, declaration, params.Replace.Or(false)); err != nil {
		return nil, configError(err)
	}
	if err := h.refreshMCP(ctx, workspace); err != nil {
		h.logger.Warn("daemon: refresh MCP after a write", "workspace", workspace.ID, "error", err)
	}
	statuses := h.mcp.Servers(workspace.ID)
	list := &protocol.MCPServerList{Servers: make([]protocol.MCPServer, 0, len(statuses))}
	for _, status := range statuses {
		list.Servers = append(list.Servers, toProtocolMCPServer(status))
	}
	return list, nil
}

// DeleteMCPServer implements DELETE /api/v1/workspaces/{id}/mcp/{server}. A
// project entry is disconnected, loses its legacy approval, pins, and saved
// rules, and stays switched off for this process while its file declaration
// stays; a global entry is removed from the global configuration document,
// which is the only way the UI can delete a server it created.
func (h *Handler) DeleteMCPServer(ctx context.Context, params protocol.DeleteMCPServerParams) error {
	workspace, err := h.workspaceForMCP(ctx, params.ID)
	if err != nil {
		return err
	}
	if h.mcp == nil {
		return mcpUnavailable()
	}
	h.ensureMCP(ctx, workspace)
	status := h.mcp.Server(workspace.ID, params.Server)
	if status == nil {
		return mcpNotFound()
	}
	if status.Source == mcp.SourceGlobal {
		return h.deleteGlobalMCPServer(ctx, workspace, params.Server)
	}
	err = h.mcp.Remove(ctx, workspace.ID, params.Server)
	switch {
	case err == nil:
		h.publishMCPStatus(workspace.ID, params.Server)
		return nil
	case isMCPMessage(err, "unknown server"):
		return mcpNotFound()
	default:
		return err
	}
}

// deleteGlobalMCPServer removes a global declaration and its connection. The
// write goes through the config manager, so the change is atomic and the
// watcher publishes the new revision.
func (h *Handler) deleteGlobalMCPServer(ctx context.Context, workspace *state.Workspace, name string) error {
	if h.config == nil {
		return apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"config_unavailable", "configuration manager unavailable")
	}
	if err := h.config.DeleteMCPServer(name); err != nil {
		return configError(err)
	}
	if err := h.refreshMCP(ctx, workspace); err != nil {
		h.logger.Warn("daemon: refresh MCP after a delete", "workspace", workspace.ID, "error", err)
	}
	h.security("mcp.removed", "server", name, "workspace", workspace.ID)
	return nil
}

// ConnectMCPServer implements POST /api/v1/workspaces/{id}/mcp/{server}/connect.
func (h *Handler) ConnectMCPServer(ctx context.Context, req protocol.OptMCPConnectRequest, params protocol.ConnectMCPServerParams) (*protocol.MCPServer, error) {
	workspace, err := h.workspaceForMCP(ctx, params.ID)
	if err != nil {
		return nil, err
	}
	if h.mcp == nil {
		return nil, mcpUnavailable()
	}
	h.ensureMCP(ctx, workspace)
	status := h.mcp.Server(workspace.ID, params.Server)
	if status == nil {
		return nil, mcpNotFound()
	}
	target, _ := req.Get()
	var status2 *mcp.ServerStatus
	if status.State == mcp.StateNeedsApproval && status.Source == mcp.SourceProject {
		hash := target.TargetHash.Or("")
		status2, err = h.mcp.Enable(ctx, workspace.ID, params.Server, hash)
	} else {
		// A manual connect clears the off switch a disconnect recorded, so a
		// switched-off global or project server comes back without a restart.
		status2, err = h.mcp.Connect(ctx, workspace.ID, params.Server)
	}
	if err != nil {
		if isMCPMessage(err, "declaration changed") || isMCPMessage(err, "enable it again") {
			return nil, mcpTargetChanged()
		}
		if isMCPMessage(err, "unknown server") {
			return nil, mcpNotFound()
		}
		return nil, err
	}
	if status2 == nil {
		status2 = h.mcp.Server(workspace.ID, params.Server)
	}
	if status2 == nil {
		return nil, mcpNotFound()
	}
	h.publishMCPStatus(workspace.ID, params.Server)
	h.security("mcp.connected", "server", params.Server, "workspace", workspace.ID,
		"state", string(status2.State))
	out := toProtocolMCPServer(*status2)
	return &out, nil
}

// DisconnectMCPServer implements
// POST /api/v1/workspaces/{id}/mcp/{server}/disconnect. A server of either
// source keeps its declaration, switches off for this process, and comes back
// on an explicit connect.
func (h *Handler) DisconnectMCPServer(ctx context.Context, params protocol.DisconnectMCPServerParams) error {
	workspace, err := h.workspaceForMCP(ctx, params.ID)
	if err != nil {
		return err
	}
	if h.mcp == nil {
		return mcpUnavailable()
	}
	h.ensureMCP(ctx, workspace)
	if h.mcp.Server(workspace.ID, params.Server) == nil {
		return mcpNotFound()
	}
	if err := h.mcp.Disable(ctx, workspace.ID, params.Server); err != nil {
		if isMCPMessage(err, "unknown server") {
			return mcpNotFound()
		}
		return err
	}
	h.publishMCPStatus(workspace.ID, params.Server)
	h.security("mcp.disabled", "server", params.Server, "workspace", workspace.ID)
	return nil
}

// ListMCPResources implements GET
// /api/v1/workspaces/{id}/mcp/{server}/resources.
func (h *Handler) ListMCPResources(ctx context.Context, params protocol.ListMCPResourcesParams) (*protocol.MCPResourceList, error) {
	workspace, err := h.workspaceForMCP(ctx, params.ID)
	if err != nil {
		return nil, err
	}
	if h.mcp == nil {
		return nil, mcpUnavailable()
	}
	h.ensureMCP(ctx, workspace)
	if h.mcp.Server(workspace.ID, params.Server) == nil {
		return nil, mcpNotFound()
	}
	resources, err := h.mcp.ListResources(ctx, workspace.ID, params.Server)
	if err != nil {
		return nil, mcpError(err)
	}
	list := &protocol.MCPResourceList{Items: make([]protocol.MCPResource, 0, len(resources))}
	for _, resource := range resources {
		item := protocol.MCPResource{URI: resource.URI, Name: resource.Name}
		if resource.Description != "" {
			item.Description = protocol.NewOptString(resource.Description)
		}
		if resource.MIMEType != "" {
			item.MimeType = protocol.NewOptString(resource.MIMEType)
		}
		list.Items = append(list.Items, item)
	}
	return list, nil
}

// ReadMCPResource implements POST
// /api/v1/workspaces/{id}/mcp/{server}/resources/read.
func (h *Handler) ReadMCPResource(ctx context.Context, req *protocol.MCPReadResourceRequest, params protocol.ReadMCPResourceParams) (*protocol.MCPResourceContents, error) {
	workspace, err := h.workspaceForMCP(ctx, params.ID)
	if err != nil {
		return nil, err
	}
	if h.mcp == nil {
		return nil, mcpUnavailable()
	}
	if req == nil || req.URI == "" {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_body", "uri is required")
	}
	h.ensureMCP(ctx, workspace)
	if h.mcp.Server(workspace.ID, params.Server) == nil {
		return nil, mcpNotFound()
	}
	contents, err := h.mcp.ReadResource(ctx, workspace.ID, params.Server, req.URI)
	if err != nil {
		if errors.Is(err, mcp.ErrUnknownResource) {
			return nil, apierr.New(http.StatusConflict, apierr.TypeConflict,
				"mcp_resource_not_found", "the MCP server does not expose this resource")
		}
		return nil, mcpError(err)
	}
	// A resource read is not bound to a session, so its bytes have no
	// attachment owner: text within the cap rides inline, and larger text
	// arrives capped with the truncation marker. Binary content has no
	// inline form, so the read is refused instead of corrupting it through a
	// JSON string.
	out := &protocol.MCPResourceContents{Contents: make([]protocol.MCPResourceContentsContentsItem, 0, len(contents))}
	for _, content := range contents {
		if content.Type != "text" {
			return nil, apierr.New(http.StatusUnprocessableEntity, apierr.TypeInvalidRequest,
				"mcp_binary_content", "the resource's content is binary; this endpoint serves text inline only")
		}
		item := protocol.MCPResourceContentsContentsItem{URI: req.URI}
		if content.MIME != "" {
			item.MimeType = protocol.NewOptString(content.MIME)
		}
		item.Text = protocol.NewOptString(content.Text)
		out.Contents = append(out.Contents, item)
	}
	return out, nil
}

// mcpError maps a transport failure to the wire envelope.
func mcpError(err error) error {
	switch {
	case errors.Is(err, mcp.ErrNotConnected):
		return mcpNotReady()
	case errors.Is(err, mcp.ErrServerLost):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"mcp_server_lost", "the MCP server connection was lost")
	case errors.Is(err, mcp.ErrResponseTooLarge):
		return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"mcp_response_too_large", "the MCP server returned a response over the size cap")
	case errors.Is(err, mcp.ErrInputUnsupported):
		return apierr.New(http.StatusConflict, apierr.TypeConflict,
			"mcp_input_unsupported", "the MCP server asked for client input")
	default:
		return err
	}
}

// isMCPMessage reports whether err's text names a condition. The manager's
// refusals are the only ones this handler classifies by text; a typed error
// per refusal would put wire concerns in the MCP client.
func isMCPMessage(err error, needle string) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), needle)
}

// toProtocolMCPServer converts one manager status into the wire shape.
func toProtocolMCPServer(status mcp.ServerStatus) protocol.MCPServer {
	out := protocol.MCPServer{
		Name:   status.Name,
		Source: protocol.MCPServerSource(status.Source),
		State:  protocol.MCPServerState(status.State),
		Tools:  make([]protocol.MCPTool, 0, len(status.Tools)),
	}
	if len(status.Command) > 0 {
		out.Command = status.Command
	}
	if status.URL != "" {
		out.URL = protocol.NewOptString(status.URL)
	}
	if status.Error != "" {
		out.Error = protocol.NewOptString(status.Error)
	}
	if status.ProtocolVersion != "" {
		out.ProtocolVersion = protocol.NewOptString(status.ProtocolVersion)
	}
	if status.DeclaredProtocolVersion != "" {
		out.DeclaredProtocolVersion = protocol.NewOptMCPServerDeclaredProtocolVersion(
			protocol.MCPServerDeclaredProtocolVersion(status.DeclaredProtocolVersion))
	}
	if status.Isolation != "" {
		out.Isolation = protocol.NewOptMCPServerIsolation(protocol.MCPServerIsolation(status.Isolation))
	}
	if status.Diagnostics != "" {
		out.Diagnostics = protocol.NewOptString(status.Diagnostics)
	}
	if status.ResourcesKnown {
		out.ResourcesKnown = protocol.NewOptBool(true)
	}
	if status.TargetHash != "" {
		out.TargetHash = protocol.NewOptString(status.TargetHash)
	}
	if status.OmittedTools > 0 {
		out.OmittedTools = protocol.NewOptInt64(int64(status.OmittedTools))
	}
	out.ToolCount = int64(len(status.Tools))
	for _, item := range status.Tools {
		tool := protocol.MCPTool{
			Name:           item.Name,
			ModelName:      item.ModelName,
			DefinitionHash: item.DefinitionHash,
			Changed:        item.Changed,
			ReadOnly:       item.ReadOnly,
		}
		if item.Description != "" {
			tool.Description = protocol.NewOptString(item.Description)
		}
		out.Tools = append(out.Tools, tool)
	}
	return out
}

// publishMCPStatus emits the transient status event for one server.
func (h *Handler) publishMCPStatus(workspaceID, name string) {
	if h.mcp == nil || h.publish == nil {
		return
	}
	status := h.mcp.Server(workspaceID, name)
	if status == nil {
		return
	}
	h.publish(protocol.EventMCPStatus, "", workspaceID, &protocol.MCPStatusData{
		Server:          status.Name,
		WorkspaceID:     workspaceID,
		State:           string(status.State),
		Error:           status.Error,
		ToolCount:       int64(len(status.Tools)),
		ProtocolVersion: status.ProtocolVersion,
	})
}

// ensureMCP brings a workspace the manager has never seen to its resting
// state. A workspace registered before the listener started, or one resolved
// by a test harness, is configured and its enabled servers connected on its
// first MCP request rather than requiring a restart. The connect is bounded by
// the startup timeout, so a broken server answers with `failed` instead of
// hanging the request.
func (h *Handler) ensureMCP(ctx context.Context, workspace *state.Workspace) {
	if h.mcp == nil || h.mcp.Configured(workspace.ID) {
		return
	}
	globals, projects := h.mcpDeclarations(ctx, workspace)
	if err := h.mcp.Configure(ctx, workspace.ID, globals, projects); err != nil {
		h.logger.Warn("daemon: configure MCP servers", "workspace", workspace.ID, "error", err)
		return
	}
	if err := h.mcp.ConnectWorkspace(ctx, workspace.ID); err != nil {
		h.logger.Warn("daemon: connect MCP servers", "workspace", workspace.ID, "error", err)
	}
	// The connect is the status change a client waits for, so it is published
	// even when the request that triggered it was a listing.
	for _, status := range h.mcp.Servers(workspace.ID) {
		h.publishMCPStatus(workspace.ID, status.Name)
	}
}

// refreshMCP re-resolves the workspace's servers and connects the ones that
// may connect. It is called after a configuration write and at startup.
func (h *Handler) refreshMCP(ctx context.Context, workspace *state.Workspace) error {
	if h.mcp == nil {
		return nil
	}
	globals, projects := h.mcpDeclarations(ctx, workspace)
	if err := h.mcp.Configure(ctx, workspace.ID, globals, projects); err != nil {
		return err
	}
	return h.mcp.ConnectWorkspace(ctx, workspace.ID)
}

// mcpDeclarations resolves the configured servers for one workspace, merging
// the credential-store object under the explicit values. It never logs or
// returns a credential.
func (h *Handler) mcpDeclarations(ctx context.Context, workspace *state.Workspace) ([]mcp.ServerConfig, []mcp.ManagerServer) {
	resolved := h.resolveConfig(workspace.Root)
	settings := resolved.Settings
	names := make([]string, 0, len(settings.MCP))
	for name := range settings.MCP {
		names = append(names, name)
	}
	sort.Strings(names)
	var globals []mcp.ServerConfig
	var projects []mcp.ManagerServer
	for _, name := range names {
		declaration := settings.MCP[name]
		cfg := mcp.ServerConfig{
			Name:             name,
			Disabled:         declaration.EnabledSet && !declaration.Enabled,
			Type:             mcpServerType(declaration.Type, declaration.URL),
			Command:          append([]string(nil), declaration.Command...),
			URL:              declaration.URL,
			Headers:          maps.Clone(declaration.Headers),
			Env:              maps.Clone(declaration.Env),
			Workdir:          declaration.Cwd,
			ExecutionTimeout: time.Duration(declaration.TimeoutMs) * time.Millisecond,
			ProtocolVersion:  declaration.ProtocolVersion,
			Isolation:        declaration.Isolation,
		}
		if declaration.Project {
			// Project servers auto-connect by default like global ones; an
			// explicit off switch (enabled: false or disabled: true) still
			// keeps the server disabled.
			projects = append(projects, mcp.ManagerServer{Config: cfg, Disabled: cfg.Disabled})
			continue
		}
		h.mergeMCPCredential(ctx, name, declaration.Credential, &cfg)
		// A global server is the user's own configuration, so it connects
		// unless the document explicitly switches it off; cfg.Disabled carries
		// that decision to the manager.
		globals = append(globals, cfg)
	}
	return globals, projects
}

// mergeMCPCredential applies an mcp/<server> credential object under the
// explicit values. A missing or unreadable object is reported at debug without
// its content: the server still runs with what configuration supplies.
func (h *Handler) mergeMCPCredential(ctx context.Context, name, key string, cfg *mcp.ServerConfig) {
	if key == "" || h.credentials == nil {
		return
	}
	storeKey, err := credential.NewKey(string(credential.ScopeMCP), name)
	if err != nil {
		h.logger.Warn("daemon: invalid MCP credential key", "server", name)
		return
	}
	value, err := h.credentials.Get(ctx, storeKey)
	if err != nil {
		h.logger.Debug("daemon: MCP credential unavailable", "server", name, "error", errClass(err))
		return
	}
	var object struct {
		Headers     map[string]string `json:"headers"`
		Environment map[string]string `json:"environment"`
	}
	if err := json.Unmarshal([]byte(value.Value()), &object); err != nil {
		h.logger.Warn("daemon: MCP credential is not valid JSON", "server", name)
		return
	}
	if len(object.Headers) > 0 {
		merged := make(map[string]string, len(object.Headers)+len(cfg.Headers))
		for header, headerValue := range object.Headers {
			merged[header] = headerValue
		}
		for header, headerValue := range cfg.Headers {
			merged[header] = headerValue
		}
		cfg.Headers = merged
	}
	if len(object.Environment) > 0 {
		merged := make(map[string]string, len(object.Environment)+len(cfg.Env))
		for envName, envValue := range object.Environment {
			merged[envName] = envValue
		}
		for envName, envValue := range cfg.Env {
			merged[envName] = envValue
		}
		cfg.Env = merged
	}
}

// errClass names an error's class without its detail, so a credential failure
// is loggable.
func errClass(err error) string {
	switch {
	case errors.Is(err, credential.ErrNotFound):
		return "not_found"
	case errors.Is(err, credential.ErrUnavailable):
		return "unavailable"
	default:
		return "read_failed"
	}
}

// mcpServerType normalizes a declaration's type. A declaration with a URL and
// no type is Streamable HTTP; everything else is stdio.
func mcpServerType(kind, url string) string {
	switch kind {
	case "http", "remote", "streamable":
		return mcp.TypeHTTP
	case "stdio", "local":
		return mcp.TypeStdio
	case "":
		if url != "" {
			return mcp.TypeHTTP
		}
		return mcp.TypeStdio
	default:
		return kind
	}
}

// protocolVersionOf normalizes the write request's protocol enum: `auto`
// stores as empty, which the connection reads as "negotiate".
func protocolVersionOf(value string) string {
	if value == string(protocol.MCPServerWriteRequestProtocolVersionAuto) {
		return ""
	}
	return value
}

// mcpTools is the tool runtime's dynamic provider: the workspace's ready MCP
// tools plus the two resource tools while any server is ready.
type mcpTools struct {
	manager     *mcp.Manager
	credentials *credential.Store
}

// Tools implements tool.DynamicTools.
func (m mcpTools) Tools(workspaceID string) []tool.Tool {
	if m.manager == nil {
		return nil
	}
	callable := m.manager.Tools(workspaceID)
	out := make([]tool.Tool, 0, len(callable)+2)
	for _, item := range callable {
		out = append(out, mcp.NewToolAdapter(workspaceID, m.manager, item.Server, item.Tool))
	}
	if m.manager.AnyReady(workspaceID) {
		out = append(out,
			mcp.NewListResourcesTool(workspaceID, m.manager),
			mcp.NewReadResourceTool(workspaceID, m.manager),
		)
	}
	return out
}

// connectMCPWorkspaces connects every registered workspace's MCP servers at
// startup. It runs in the background so a slow server never delays the
// listener, and it re-runs the connection whenever a workspace is created or
// its configuration reloads.
func connectMCPWorkspaces(ctx context.Context, store *state.Store, handler *Handler, logger *slog.Logger) {
	cursor := ""
	for {
		workspaces, next, err := store.ListWorkspaces(ctx, cursor, 200)
		if err != nil {
			logger.Warn("daemon: list workspaces for MCP", "error", err)
			return
		}
		for i := range workspaces {
			workspace := &workspaces[i]
			if err := handler.refreshMCP(ctx, workspace); err != nil {
				logger.Warn("daemon: connect MCP servers", "workspace", workspace.ID, "error", err)
			}
			for _, status := range handler.mcp.Servers(workspace.ID) {
				handler.publishMCPStatus(workspace.ID, status.Name)
			}
		}
		if next == "" {
			return
		}
		cursor = next
	}
}

// WithPublisher attaches the transient event publisher the MCP status events
// use. Without it a status change is reported only by the REST listing.
func WithPublisher(publish func(eventType, sessionID, workspaceID string, data protocol.EventData)) HandlerOption {
	return func(h *Handler) { h.publish = publish }
}
