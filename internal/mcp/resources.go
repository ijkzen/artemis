package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// ResourceCaller is the resource half of a manager. *Manager satisfies it.
type ResourceCaller interface {
	// ReadyServers returns the workspace's ready server names in order.
	ReadyServers(workspaceID string) []string
	// ListResources returns one ready server's resources and templates.
	ListResources(ctx context.Context, workspaceID, server string) ([]Resource, error)
	// ReadResource reads one resource.
	ReadResource(ctx context.Context, workspaceID, server, uri string) ([]Content, error)
}

// ListResourcesTool lists the resources of every ready server. It asks once,
// with resource "*", and never touches a server that is not ready.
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

// Description implements tool.Tool.
func (*ListResourcesTool) Description() string {
	return "List the resources and resource templates every ready MCP server exposes. " +
		"Use mcp_read_resource to read one by its server and URI."
}

// InputSchema implements tool.Tool.
func (*ListResourcesTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{}}`)
}

// Prepare implements tool.Tool.
func (l *ListResourcesTool) Prepare(input json.RawMessage, env *tool.Env) (*tool.Plan, error) {
	if len(input) > 0 {
		var payload map[string]any
		if err := json.Unmarshal(input, &payload); err != nil {
			return nil, &tool.Error{
				Type:    "invalid_tool_input",
				Message: "Invalid input for tool mcp_list_resources: input must be an empty JSON object.",
			}
		}
		if len(payload) != 0 {
			return nil, &tool.Error{
				Type:    "invalid_tool_input",
				Message: "Invalid input for tool mcp_list_resources: it takes no arguments.",
			}
		}
	}
	workspaceID := env.WorkspaceID
	if workspaceID == "" {
		workspaceID = l.workspaceID
	}
	return &tool.Plan{
		Checks: []permission.Check{{
			Action:        permission.ActionMCPListResources,
			Resource:      "*",
			AskByDefault:  true,
			ReasonHint:    permission.ReasonMCPTool,
			SavedPatterns: []string{"*"},
		}},
		Run: func(ctx context.Context) (*tool.Result, error) {
			return l.list(ctx, workspaceID)
		},
	}, nil
}

// list renders every ready server's resources. The result is bounded at
// MaxResourcesPerServer entries per server and sorted by server then URI.
func (l *ListResourcesTool) list(ctx context.Context, workspaceID string) (*tool.Result, error) {
	servers := l.caller.ReadyServers(workspaceID)
	if len(servers) == 0 {
		return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text",
			Text: "No MCP server is ready."}}}, nil
	}
	var text strings.Builder
	total := 0
	for _, server := range servers {
		resources, err := l.caller.ListResources(ctx, workspaceID, server)
		if err != nil {
			text.WriteString("<server name=\"" + sanitizeAttr(server) + "\" state=\"failed\">\n")
			text.WriteString(boundedError(err))
			text.WriteString("\n</server>\n")
			continue
		}
		sort.SliceStable(resources, func(i, j int) bool { return resources[i].URI < resources[j].URI })
		if len(resources) > MaxResourcesPerServer {
			resources = resources[:MaxResourcesPerServer]
		}
		text.WriteString("<server name=\"" + sanitizeAttr(server) + "\">\n")
		if len(resources) == 0 {
			text.WriteString("No resources.\n")
		}
		for _, resource := range resources {
			description := strings.TrimSpace(sanitizeText(resource.Description))
			line := "- " + resource.URI
			if resource.Name != "" && resource.Name != resource.URI {
				line += " (" + sanitizeText(resource.Name) + ")"
			}
			if resource.MIMEType != "" {
				line += " [" + resource.MIMEType + "]"
			}
			if description != "" {
				line += ": " + description
			}
			text.WriteString(line + "\n")
			total++
		}
		text.WriteString("</server>\n")
	}
	if total == 0 {
		text.WriteString("No resources are available.\n")
	}
	return &tool.Result{Content: []protocol.ToolContentPart{{Type: "text", Text: text.String()}}}, nil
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

// Description implements tool.Tool.
func (*ReadResourceTool) Description() string {
	return "Read one MCP resource by server name and URI. Use mcp_list_resources to " +
		"discover what is available. Text is returned inline up to 50 KiB; larger " +
		"or binary content is attached."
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
