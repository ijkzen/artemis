package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// ToolCaller runs a ready server's tool. *Manager satisfies the production
// path; a test supplies a fake.
type ToolCaller interface {
	CallTool(ctx context.Context, workspaceID, server, tool string, arguments []byte) (*ToolResult, error)
	// DefinitionChanged reports whether the definition changed after approval.
	DefinitionChanged(workspaceID, server, tool string) bool
}

// ToolAdapter exposes one MCP tool as an ordinary model tool. Its name, its
// permission action, and its saved-rule resource all share the model-visible
// "<server>_<tool>" name.
type ToolAdapter struct {
	workspaceID string
	caller      ToolCaller
	server      string
	tool        Tool
}

// NewToolAdapter returns the adapter for one advertised tool.
func NewToolAdapter(workspaceID string, caller ToolCaller, server string, item Tool) *ToolAdapter {
	return &ToolAdapter{workspaceID: workspaceID, caller: caller, server: server, tool: item}
}

// Name implements tool.Tool.
func (a *ToolAdapter) Name() string { return a.tool.ModelName }

// Description implements tool.Tool.
func (a *ToolAdapter) Description() string { return a.tool.Description }

// InputSchema implements tool.Tool.
func (a *ToolAdapter) InputSchema() json.RawMessage {
	return json.RawMessage(a.tool.InputSchema)
}

// ToolSafety implements tool.SafetyProvider for MCP concurrency scheduling
// only (ADR-0037, ZCode mcp/index.ts:176-246): concurrentSafe = readOnlyHint ||
// idempotentHint; destructive = destructiveHint === true (vetoes parallel in
// SafetyInfo.ParallelSafe); sideEffectScope = network. Permission remains
// AskByDefault on every MCP call regardless of these hints.
func (a *ToolAdapter) ToolSafety() tool.SafetyInfo {
	concurrentSafe := a.tool.ReadOnly || a.tool.Idempotent
	return tool.SafetyInfo{
		ReadOnly:          a.tool.ReadOnly,
		Destructive:       a.tool.Destructive,
		ConcurrentSafe:    concurrentSafe,
		ConcurrentSafeSet: true,
		SideEffectScope:   tool.ScopeNetwork,
	}
}

// OutputSchema implements tool.OutputSchemaProvider. A server that declares
// no output schema yields nil, so the runtime treats the tool as having no
// structured output contract.
func (a *ToolAdapter) OutputSchema() json.RawMessage {
	if len(a.tool.OutputSchema) == 0 {
		return nil
	}
	return json.RawMessage(a.tool.OutputSchema)
}

// changedBanner is the approval-sheet hint a changed definition carries.
const changedBanner = "The MCP server changed this tool's definition since it was approved. " +
	"Review the description and schema before approving it again."

// Prepare implements tool.Tool. Every MCP call asks by default; a changed
// definition additionally bypasses any saved approval, so the user must see
// what the server now claims to do.
func (a *ToolAdapter) Prepare(input json.RawMessage, env *tool.Env) (*tool.Plan, error) {
	if len(input) == 0 {
		input = json.RawMessage("{}")
	}
	var arguments map[string]any
	if err := json.Unmarshal(input, &arguments); err != nil {
		return nil, &tool.Error{
			Type:    "invalid_tool_input",
			Message: "Invalid input for tool " + a.tool.ModelName + ": input must be a JSON object.",
		}
	}
	workspaceID := env.WorkspaceID
	if workspaceID == "" {
		workspaceID = a.workspaceID
	}
	changed := a.caller.DefinitionChanged(workspaceID, a.server, a.tool.Name)
	check := permission.Check{
		Action:        a.tool.ModelName,
		Resource:      "*",
		AskByDefault:  true,
		ReasonHint:    permission.ReasonMCPTool,
		SavedPatterns: []string{"*"},
	}
	plan := &tool.Plan{Checks: []permission.Check{check}}
	if changed {
		// Only a durable saved approval is bypassed: a configured rule still
		// decides, and the ask stays answerable with "always" so the new
		// definition can be approved. Making the ask required would instead
		// refuse "always" and leave the tool permanently unapprovable.
		check.IgnoreSaved = true
		check.ReasonHint = permission.ReasonMCPChanged
		plan.Checks = []permission.Check{check}
		plan.Message = changedBanner
	}
	raw := append([]byte(nil), input...)
	plan.Run = func(ctx context.Context) (*tool.Result, error) {
		if env != nil && env.Progress != nil {
			env.Progress(tool.ProgressUpdate{
				Phase: "status",
				Metadata: map[string]any{
					"server": a.server, "mcpTool": a.tool.Name, "status": "running",
				},
			})
		}
		result, err := a.caller.CallTool(ctx, workspaceID, a.server, a.tool.Name, raw)
		if err != nil {
			return nil, mcpToolError(a.server, a.tool.Name, err)
		}
		return a.result(env, result)
	}
	plan.Metadata = a.metadata(env, changed)
	return plan, nil
}

// metadata is the approval sheet's opaque payload: the server, the raw
// arguments, and the changed flag.
func (a *ToolAdapter) metadata(env *tool.Env, changed bool) json.RawMessage {
	payload := map[string]any{
		"server":    a.server,
		"tool":      a.tool.Name,
		"modelName": a.tool.ModelName,
		"changed":   changed,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil
	}
	return raw
}

// result lowers the transport result into a tool result. Text stays inline;
// binary parts become attachments owned by the tool call.
func (a *ToolAdapter) result(env *tool.Env, result *ToolResult) (*tool.Result, error) {
	if result == nil {
		result = &ToolResult{}
	}
	content := make([]protocol.ToolContentPart, 0, len(result.Content)+1)
	var text strings.Builder
	var attachments []string
	for _, part := range result.Content {
		switch part.Type {
		case "text":
			if text.Len() > 0 {
				text.WriteString("\n")
			}
			text.WriteString(part.Text)
		case "file":
			stored, err := a.storeMedia(env, part)
			if err != nil {
				return nil, err
			}
			attachments = append(attachments, stored.ID)
			content = append(content, protocol.ToolContentPart{
				Type: "file", AttachmentID: stored.ID, MIME: stored.MIME, Name: stored.Filename,
			})
		}
	}
	summary := sanitizeText(text.String())
	if result.Truncated && !strings.Contains(summary, "[truncated]") {
		summary += "\n[truncated]"
	}
	if summary == "" && len(attachments) == 0 {
		summary = "The tool returned no content."
	}
	parts := make([]protocol.ToolContentPart, 0, len(content)+1)
	if summary != "" {
		parts = append(parts, protocol.ToolContentPart{Type: "text", Text: summary})
	}
	parts = append(parts, content...)

	metadata := map[string]any{
		"server":    a.server,
		"tool":      a.tool.Name,
		"modelName": a.tool.ModelName,
		"isError":   result.IsError,
	}
	if len(attachments) > 0 {
		metadata["attachmentIDs"] = attachments
	}
	raw, err := json.Marshal(metadata)
	if err != nil {
		raw = nil
	}
	// V2's runtime forbids Result.Output without a declared OutputSchema. Some
	// MCP servers (e.g. tavily-proxy) omit outputSchema yet still attach
	// structuredContent; surface their payload through Content text instead.
	var structuredOutput json.RawMessage
	if len(a.tool.OutputSchema) > 0 {
		structuredOutput = result.StructuredContent
	}
	return &tool.Result{Content: parts, Metadata: raw, Output: structuredOutput}, nil
}

// storeMedia stores one binary part as an attachment owned by the call.
func (a *ToolAdapter) storeMedia(env *tool.Env, part Content) (*tool.Attachment, error) {
	if env.Attachments == nil {
		return nil, &tool.Error{
			Type:    "internal_error",
			Message: "The tool runtime has no attachment store.",
		}
	}
	// The stored attachment's media type is classified from the bytes, so a
	// server-supplied type is never trusted over the content.
	stored, err := env.Attachments.StoreAttachment(context.Background(), tool.AttachmentInput{
		SessionID: env.SessionID,
		Filename:  part.Filename,
		Reader:    strings.NewReader(string(part.Data)),
		RefType:   tool.AttachmentRefToolCall,
		RefID:     env.CallID,
	})
	if err != nil {
		return nil, fmt.Errorf("tool: store MCP media attachment: %w", err)
	}
	return stored, nil
}

// mcpToolError maps a transport failure to the model-facing error.
func mcpToolError(server, name string, err error) *tool.Error {
	switch {
	case err == nil:
		return nil
	case isKind(err, ErrNotConnected), isKind(err, ErrServerLost):
		return &tool.Error{
			Type:    "mcp_server_lost",
			Message: "The MCP server " + server + " is not available; the call " + name + " was not completed.",
		}
	case isKind(err, ErrInputUnsupported):
		return &tool.Error{
			Type:    "mcp_input_unsupported",
			Message: "The MCP server asked for client input, which this agent does not offer.",
		}
	case isKind(err, ErrResponseTooLarge):
		return &tool.Error{
			Type:    "mcp_response_too_large",
			Message: "The MCP server returned a response larger than the supported limit.",
		}
	case isKind(err, ErrUnknownTool):
		return &tool.Error{
			Type:    "unknown_tool",
			Message: "The MCP server no longer exposes " + name + ".",
		}
	default:
		return &tool.Error{
			Type:    "mcp_call_failed",
			Message: "The MCP tool call failed: " + boundedError(err),
		}
	}
}

// isKind reports whether err wraps target.
func isKind(err, target error) bool {
	for err != nil {
		if err == target {
			return true
		}
		unwrapped, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = unwrapped.Unwrap()
	}
	return false
}
