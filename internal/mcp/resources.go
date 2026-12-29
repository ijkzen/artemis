package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// CatalogResource is one concrete resource in a discovery result, naming the
// server to read it from (OpenCode V2's Mcp.Resource shape).
type CatalogResource struct {
	Server      string `json:"server"`
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mimeType,omitempty"`
}

// CatalogTemplate is one resource template in a discovery result. Fill its
// uriTemplate placeholders before reading with mcp_read_resource.
type CatalogTemplate struct {
	Server      string `json:"server"`
	URITemplate string `json:"uriTemplate"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mimeType,omitempty"`
}

// ResourceCatalog is the discovery output carried in Result.Metadata:
// separate resource and template collections (OpenCode V2's ResourceCatalog).
type ResourceCatalog struct {
	Resources []CatalogResource `json:"resources"`
	Templates []CatalogTemplate `json:"templates"`
}

func sortResourceCatalog(catalog *ResourceCatalog) {
	if catalog.Resources == nil {
		catalog.Resources = []CatalogResource{}
	}
	if catalog.Templates == nil {
		catalog.Templates = []CatalogTemplate{}
	}
	sort.SliceStable(catalog.Resources, func(i, j int) bool {
		a, b := catalog.Resources[i], catalog.Resources[j]
		if a.Server != b.Server {
			return a.Server < b.Server
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.URI < b.URI
	})
	sort.SliceStable(catalog.Templates, func(i, j int) bool {
		a, b := catalog.Templates[i], catalog.Templates[j]
		if a.Server != b.Server {
			return a.Server < b.Server
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.URITemplate < b.URITemplate
	})
}

// ResourceCaller is the resource half of a manager. *Manager satisfies it.
type ResourceCaller interface {
	// ReadyServers returns the workspace's ready server names in order.
	ReadyServers(workspaceID string) []string
	// ResourceCatalog returns concrete resources and templates from every
	// ready server, skipping servers that fail to list.
	ResourceCatalog(ctx context.Context, workspaceID string) ResourceCatalog
	// Resources re-lists one server's concrete resources and templates.
	Resources(ctx context.Context, workspaceID, server string) (ResourceCatalog, error)
	// ReadResource reads one resource.
	ReadResource(ctx context.Context, workspaceID, server, uri string) ([]Content, error)
}

// ListResourcesTool lists resources and resource templates across ready MCP
// servers or one named server. It checks permission once per server with
// action mcp_list_resources and resource <server>, so per-server rules apply.
type ListResourcesTool struct {
	workspaceID string
	caller      ResourceCaller
}

// NewListResourcesTool returns the list tool.
func NewListResourcesTool(workspaceID string, caller ResourceCaller) *ListResourcesTool {
	return &ListResourcesTool{workspaceID: workspaceID, caller: caller}
}

// Name implements tool.Tool.
func (*ListResourcesTool) Name() string { return permission.ActionMCPListResources }

// ToolSafety implements tool.SafetyProvider: listing resources is read-only
// (Codex list_mcp_resources supports_parallel_tool_calls = true, ADR-0037).
func (*ListResourcesTool) ToolSafety() tool.SafetyInfo {
	return tool.SafetyInfo{ReadOnly: true, ConcurrentSafe: true, ConcurrentSafeSet: true, SideEffectScope: tool.ScopeNetwork}
}

// Description implements tool.Tool.
func (*ListResourcesTool) Description() string {
	return "List documents, records, and other data exposed by MCP servers, plus resource " +
		"templates whose uriTemplate placeholders you fill before reading. Use this when the " +
		"user refers to something that is not a local file, such as a URI with a custom scheme. " +
		"Each entry names its server; read one with mcp_read_resource."
}

// InputSchema implements tool.Tool.
func (*ListResourcesTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "server": {"type": "string", "minLength": 1, "maxLength": 64, "description": "MCP server name as configured. Omit to list every ready server."}
  }
}`)
}

type listResourcesInput struct {
	Server *string `json:"server"`
}

// Prepare implements tool.Tool.
func (l *ListResourcesTool) Prepare(input json.RawMessage, env *tool.Env) (*tool.Plan, error) {
	var payload listResourcesInput
	trimmed := bytes.TrimSpace(input)
	if len(trimmed) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(trimmed))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			return nil, &tool.Error{
				Type:    "invalid_tool_input",
				Message: "Invalid input for tool mcp_list_resources: input must be a JSON object with an optional server field.",
			}
		}
		if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
			return nil, &tool.Error{
				Type:    "invalid_tool_input",
				Message: "Invalid input for tool mcp_list_resources: unexpected trailing data.",
			}
		}
	}
	workspaceID := ""
	if env != nil {
		workspaceID = env.WorkspaceID
	}
	if workspaceID == "" {
		workspaceID = l.workspaceID
	}

	var targetServer string
	if payload.Server != nil {
		targetServer = strings.TrimSpace(*payload.Server)
		if targetServer == "" || len(targetServer) > 64 || strings.ContainsRune(targetServer, 0) {
			return nil, &tool.Error{
				Type:    "invalid_tool_input",
				Message: "Invalid input for tool mcp_list_resources: server must be 1-64 characters.",
			}
		}
	}

	var checkServers []string
	if targetServer != "" {
		checkServers = []string{targetServer}
	} else {
		checkServers = append([]string(nil), l.caller.ReadyServers(workspaceID)...)
		sort.Strings(checkServers)
	}
	checks := make([]permission.Check, 0, len(checkServers))
	seen := make(map[string]bool, len(checkServers))
	uniqueServers := make([]string, 0, len(checkServers))
	for _, server := range checkServers {
		if seen[server] {
			continue
		}
		seen[server] = true
		uniqueServers = append(uniqueServers, server)
		checks = append(checks, permission.Check{
			Action:        permission.ActionMCPListResources,
			Resource:      server,
			Candidates:    []string{server},
			AskByDefault:  true,
			ReasonHint:    permission.ReasonMCPTool,
			SavedPatterns: []string{server},
		})
	}

	var metadata map[string]any
	if targetServer != "" {
		metadata = map[string]any{"server": targetServer}
	} else {
		metadata = map[string]any{"servers": uniqueServers}
	}
	rawMeta, _ := json.Marshal(metadata)

	return &tool.Plan{
		Checks:   checks,
		Metadata: rawMeta,
		Run: func(ctx context.Context) (*tool.Result, error) {
			return l.list(ctx, workspaceID, targetServer)
		},
	}, nil
}

func (l *ListResourcesTool) list(ctx context.Context, workspaceID, targetServer string) (*tool.Result, error) {
	catalog := ResourceCatalog{Resources: []CatalogResource{}, Templates: []CatalogTemplate{}}
	if targetServer != "" {
		fetched, err := l.caller.Resources(ctx, workspaceID, targetServer)
		if err != nil {
			if errors.Is(err, ErrNotConnected) {
				return nil, &tool.Error{
					Type:    "mcp_server_not_ready",
					Message: fmt.Sprintf("MCP server %q is not connected or does not expose resources.", targetServer),
				}
			}
			return nil, &tool.Error{
				Type:    "mcp_list_resources_failed",
				Message: fmt.Sprintf("Unable to list MCP resources for server %s: %s", targetServer, boundedError(err)),
			}
		}
		catalog = fetched
	} else {
		catalog = l.caller.ResourceCatalog(ctx, workspaceID)
	}
	sortResourceCatalog(&catalog)

	rawMeta, err := json.Marshal(catalog)
	if err != nil {
		return nil, &tool.Error{Type: "internal_error", Message: "Could not encode MCP resource catalog."}
	}
	if len(catalog.Resources) == 0 && len(catalog.Templates) == 0 {
		text := "No resources are available."
		if targetServer == "" && len(l.caller.ReadyServers(workspaceID)) == 0 {
			text = "No MCP server is ready."
		}
		return &tool.Result{
			Content:  []protocol.ToolContentPart{{Type: "text", Text: text}},
			Metadata: rawMeta,
		}, nil
	}

	text := renderCatalogText(catalog, targetServer)
	return &tool.Result{
		Content:  []protocol.ToolContentPart{{Type: "text", Text: text}},
		Metadata: rawMeta,
	}, nil
}

func renderCatalogText(catalog ResourceCatalog, targetServer string) string {
	serverSet := make(map[string]bool)
	for _, r := range catalog.Resources {
		serverSet[r.Server] = true
	}
	for _, t := range catalog.Templates {
		serverSet[t.Server] = true
	}
	if targetServer != "" {
		serverSet[targetServer] = true
	}
	servers := make([]string, 0, len(serverSet))
	for server := range serverSet {
		servers = append(servers, server)
	}
	sort.Strings(servers)

	var b strings.Builder
	for _, server := range servers {
		b.WriteString("<server name=\"" + sanitizeAttr(server) + "\">\n")
		b.WriteString("Resources:\n")
		resourceCount := 0
		for _, r := range catalog.Resources {
			if r.Server != server {
				continue
			}
			b.WriteString(catalogResourceLine(r.URI, r.Name, r.MIMEType, r.Description) + "\n")
			resourceCount++
		}
		if resourceCount == 0 {
			b.WriteString("No resources.\n")
		}
		b.WriteString("Templates:\n")
		templateCount := 0
		for _, t := range catalog.Templates {
			if t.Server != server {
				continue
			}
			b.WriteString(catalogResourceLine(t.URITemplate, t.Name, t.MIMEType, t.Description) + "\n")
			templateCount++
		}
		if templateCount == 0 {
			b.WriteString("No templates.\n")
		}
		b.WriteString("</server>\n")
	}
	b.WriteString("Use mcp_read_resource with an entry's server and uri to read it; for a template, fill in the uriTemplate placeholders first.")

	capped, truncated := capText(b.String())
	if truncated {
		capped += "\n[truncated]"
	}
	return capped
}

func catalogResourceLine(uri, name, mime, description string) string {
	line := "- " + uri
	if name != "" && name != uri {
		line += " (" + sanitizeText(name) + ")"
	}
	if mime != "" {
		line += " [" + sanitizeText(mime) + "]"
	}
	if text := strings.TrimSpace(sanitizeText(description)); text != "" {
		line += ": " + text
	}
	return line
}

// ReadResourceTool reads one resource. Its permission resource is
// "<server>:<uri>", so "<server>:*" is a valid saved rule.
type ReadResourceTool struct {
	workspaceID string
	caller      ResourceCaller
}

// NewReadResourceTool returns the read tool.
func NewReadResourceTool(workspaceID string, caller ResourceCaller) *ReadResourceTool {
	return &ReadResourceTool{workspaceID: workspaceID, caller: caller}
}

// Name implements tool.Tool.
func (*ReadResourceTool) Name() string { return permission.ActionMCPReadResource }

// ToolSafety implements tool.SafetyProvider: reading a resource is read-only
// (Codex read_mcp_resource supports_parallel_tool_calls = true, ADR-0037).
func (*ReadResourceTool) ToolSafety() tool.SafetyInfo {
	return tool.SafetyInfo{ReadOnly: true, ConcurrentSafe: true, ConcurrentSafeSet: true, SideEffectScope: tool.ScopeNetwork}
}

// Description implements tool.Tool.
func (*ReadResourceTool) Description() string {
	return "Read one MCP resource by server name and URI. Use mcp_list_resources to " +
		"discover resources and uriTemplates (fill uriTemplate placeholders first). " +
		"Text is returned inline up to 50 KiB; larger or binary content is attached."
}

// InputSchema implements tool.Tool.
func (*ReadResourceTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "server": {"type": "string", "minLength": 1, "maxLength": 64, "description": "The MCP server name."},
    "uri": {"type": "string", "minLength": 1, "maxLength": 2048, "description": "The resource URI."}
  },
  "required": ["server", "uri"]
}`)
}

type readResourcePayload struct {
	Server string `json:"server"`
	URI    string `json:"uri"`
}

// Prepare implements tool.Tool.
func (r *ReadResourceTool) Prepare(input json.RawMessage, env *tool.Env) (*tool.Plan, error) {
	var payload readResourcePayload
	if len(input) == 0 {
		return nil, &tool.Error{
			Type:    "invalid_tool_input",
			Message: "Invalid input for tool mcp_read_resource: server and uri are required.",
		}
	}
	if err := json.Unmarshal(input, &payload); err != nil {
		return nil, &tool.Error{
			Type:    "invalid_tool_input",
			Message: "Invalid input for tool mcp_read_resource: input must be a JSON object.",
		}
	}
	payload.Server = strings.TrimSpace(payload.Server)
	payload.URI = strings.TrimSpace(payload.URI)
	if payload.Server == "" || len(payload.Server) > 64 {
		return nil, &tool.Error{
			Type:    "invalid_tool_input",
			Message: "Invalid input for tool mcp_read_resource: server must be 1-64 characters.",
		}
	}
	if payload.URI == "" || len(payload.URI) > 2048 {
		return nil, &tool.Error{
			Type:    "invalid_tool_input",
			Message: "Invalid input for tool mcp_read_resource: uri must be 1-2048 characters.",
		}
	}
	ready := false
	for _, server := range r.caller.ReadyServers(env.WorkspaceID) {
		if server == payload.Server {
			ready = true
			break
		}
	}
	if !ready {
		return nil, &tool.Error{
			Type:    "unknown_mcp_server",
			Message: fmt.Sprintf("No ready MCP server is named %s.", payload.Server),
		}
	}
	resource := payload.Server + ":" + payload.URI
	workspaceID := env.WorkspaceID
	if workspaceID == "" {
		workspaceID = r.workspaceID
	}
	return &tool.Plan{
		Checks: []permission.Check{{
			Action:        permission.ActionMCPReadResource,
			Resource:      resource,
			AskByDefault:  true,
			ReasonHint:    permission.ReasonMCPTool,
			SavedPatterns: []string{payload.Server + ":*"},
		}},
		Metadata: readResourceMetadata(payload.Server, payload.URI),
		Run: func(ctx context.Context) (*tool.Result, error) {
			contents, err := r.caller.ReadResource(ctx, workspaceID, payload.Server, payload.URI)
			if err != nil {
				return nil, mcpToolError(payload.Server, payload.URI, err)
			}
			return readResourceResult(env, contents)
		},
	}, nil
}

// readResourceMetadata is the approval sheet's payload for a resource read.
func readResourceMetadata(server, uri string) json.RawMessage {
	raw, err := json.Marshal(map[string]any{"server": server, "uri": uri})
	if err != nil {
		return nil
	}
	return raw
}

// readResourceResult lowers read contents into a tool result. Text up to the
// cap is inline; anything larger or binary becomes an attachment. The inline
// text is a total: however many parts the server returns, the model reads at
// most MaxToolTextBytes of one read, the same budget the built-in tools bound.
func readResourceResult(env *tool.Env, contents []Content) (*tool.Result, error) {
	parts := make([]protocol.ToolContentPart, 0, len(contents))
	var text strings.Builder
	// over reports that the text budget is spent; later text parts are
	// dropped and the summary ends in the truncation marker.
	over := false
	for _, part := range contents {
		if part.Type != "file" {
			if over {
				continue
			}
			if text.Len() > 0 {
				text.WriteString("\n")
			}
			text.WriteString(part.Text)
			if text.Len() > MaxToolTextBytes {
				over = true
			}
			continue
		}
		if env.Attachments == nil {
			return nil, &tool.Error{
				Type:    "internal_error",
				Message: "The tool runtime has no attachment store.",
			}
		}
		stored, err := env.Attachments.StoreAttachment(context.Background(), tool.AttachmentInput{
			SessionID: env.SessionID,
			Filename:  part.Filename,
			Reader:    strings.NewReader(string(part.Data)),
			RefType:   tool.AttachmentRefToolCall,
			RefID:     env.CallID,
		})
		if err != nil {
			return nil, fmt.Errorf("tool: store MCP resource attachment: %w", err)
		}
		parts = append(parts, protocol.ToolContentPart{
			Type: "file", AttachmentID: stored.ID, MIME: stored.MIME, Name: stored.Filename,
		})
	}
	summary := sanitizeText(text.String())
	if over {
		capped, _ := capText(summary)
		summary = capped
		if !strings.Contains(summary, "[truncated]") {
			summary += "\n[truncated]"
		}
	}
	out := make([]protocol.ToolContentPart, 0, len(parts)+1)
	if summary != "" {
		out = append(out, protocol.ToolContentPart{Type: "text", Text: summary})
	}
	out = append(out, parts...)
	if len(out) == 0 {
		out = append(out, protocol.ToolContentPart{Type: "text", Text: "The resource is empty."})
	}
	return &tool.Result{Content: out}, nil
}

// sanitizeAttr escapes a value for a double-quoted attribute.
func sanitizeAttr(value string) string {
	return strings.NewReplacer(
		"&", "&amp;", "\"", "&quot;", "<", "&lt;", ">", "&gt;",
	).Replace(sanitizeText(value))
}
