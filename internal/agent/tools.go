package agent

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// toolOutput is one call's result as the next provider request sees it.
type toolOutput struct {
	// CallID is the ID the provider request must use for this call: the
	// provider's own ID when it supplied one.
	CallID string
	Name   string
	Text   string
	// Parts are the media attachments the result produced.
	Parts []provider.ContentPart
}

// toolDefinitionsIn returns the tools advertised for one workspace: the static
// set plus that workspace's ready MCP tools. It is what a provider request
// carries, so a turn never sees a tool of a failed or pending server.
func (r *Runtime) toolDefinitionsIn(workspaceID string) []provider.ToolDefinition {
	if r.opts.Tools == nil {
		return nil
	}
	return r.opts.Tools.DefinitionsFor(workspaceID)
}

// toolProfile is the agent profile's tool filter: a deny wins over an allow,
// and a nil allow list means every tool.
type toolProfile struct {
	allow []string
	deny  []string
}

// allows reports whether name may be advertised and executed.
func (p toolProfile) allows(name string) bool {
	for _, denied := range p.deny {
		if denied == "*" || denied == name {
			return false
		}
	}
	if p.allow == nil {
		return true
	}
	for _, allowed := range p.allow {
		if allowed == name {
			return true
		}
	}
	return false
}

// toolDefinitionsFor filters the advertised tools for one agent profile. An
// automation turn also hides the mutation tools: a scheduled run may read its
// own task and pause itself, but must not create, change, or delete one.
func (r *Runtime) toolDefinitionsFor(profile toolProfile, workspaceID string, automationTurn bool, automationID string) []provider.ToolDefinition {
	definitions := r.toolDefinitionsIn(workspaceID)
	out := make([]provider.ToolDefinition, 0, len(definitions))
	for _, definition := range definitions {
		if automationTurn && tool.IsAutomationMutationTool(definition.Name) {
			continue
		}
		if strings.TrimSpace(automationID) == "" && definition.Name == tool.CronPauseSelfName {
			continue
		}
		if profile.allows(definition.Name) {
			out = append(out, definition)
		}
	}
	return out
}

// automationIDFromSource extracts the owning automation ID from a scheduled
// run's inbox source: the run ID starts with "<automationID>:".
func automationIDFromSource(sourceType, sourceID string) string {
	if sourceType != state.InboxSourceAutomation {
		return ""
	}
	id, ok := protocol.AutomationIDFromRunID(strings.TrimSpace(sourceID))
	if !ok {
		return ""
	}
	return id
}

// runTools runs the tool calls of one step. Every call is recorded as called
// before any runs, so an interrupt cannot leave a call without a durable
// fact. A failed call is fed back to the model as its tool result and never
// fails its siblings or the turn.
func (r *Runtime) runTools(ctx context.Context, sessionID, workspaceID, messageID string, calls []provider.ToolCall,
	execution *activeExecution) ([]toolOutput, error) {
	skills := execution.skills
	profile := execution.profile
	agentRules := execution.agentRules
	outputs := make([]toolOutput, len(calls))
	callIDs := make([]string, len(calls))
	for i := range calls {
		callIDs[i] = protocol.NewID(protocol.PrefixToolCall)
	}

	var env *tool.Env
	if r.opts.Tools != nil {
		var err error
		env, err = r.toolEnv(ctx, sessionID, workspaceID, skills, agentRules)
		if err != nil {
			if ctx.Err() != nil {
				return nil, errInterrupted
			}
			r.log.Error("agent: prepare tool environment", "session", sessionID, "error", err)
			return nil, &turnFailure{code: "internal_error", message: "cannot prepare the session tools"}
		}
		env.MessageID = messageID
		env.Model = execution.model
		env.AutomationID = execution.automationID
		env.AutomationTurn = execution.automationTurn
	}

	inputs := make([]state.EventInput, len(calls))
	for i, call := range calls {
		input := json.RawMessage(call.Input)
		if !json.Valid(input) {
			// The called event payload must stay valid JSON; the malformed
			// input itself is rejected by the tool as invalid_tool_input.
			input = json.RawMessage("null")
		}
		inputs[i] = eventInput(protocol.EventToolCalled, &protocol.ToolCalledData{
			ToolCallID:     callIDs[i],
			Tool:           call.Name,
			Input:          input,
			MessageID:      messageID,
			ProviderCallID: call.ID,
			ProviderMeta:   providerMetaData(call.Meta),
		})
	}
	if len(inputs) > 0 {
		if _, err := r.appendEvents(ctx, sessionID, inputs...); err != nil {
			r.log.Error("agent: record tool calls", "session", sessionID, "error", err)
			return nil, &turnFailure{code: "internal_error", message: "cannot record the tool calls"}
		}
	}

	for i, call := range calls {
		outputID := call.ID
		if outputID == "" {
			outputID = callIDs[i]
		}
		outputs[i] = toolOutput{CallID: outputID, Name: call.Name}

		if ctx.Err() != nil {
			r.failTool(ctx, sessionID, callIDs[i], call.Name, "aborted", "The tool call was cancelled.", nil, nil, 0)
			outputs[i].Text = "The tool call was cancelled."
			continue
		}

		started := time.Now()
		var (
			result  *tool.Result
			failure *tool.Failure
		)
		if r.opts.Tools == nil {
			failure = &tool.Failure{
				Type:    "unknown_tool",
				Message: "Tools are not available in this build.",
				Content: []protocol.ToolContentPart{{Type: "text", Text: "Tools are not available in this build."}},
			}
		} else if !profile.allows(call.Name) {
			// A profile that does not advertise a tool must not run it either,
			// even if the model emits a call for it.
			failure = &tool.Failure{
				Type:    "unknown_tool",
				Message: "Unknown tool: " + call.Name,
				Content: []protocol.ToolContentPart{{Type: "text", Text: "Unknown tool: " + call.Name}},
			}
		} else {
			result, failure = r.opts.Tools.Execute(ctx, env, tool.Call{
				ID:         callIDs[i],
				ProviderID: call.ID,
				Name:       call.Name,
				Input:      json.RawMessage(call.Input),
			})
		}
		duration := time.Since(started).Milliseconds()

		if failure != nil {
			r.failTool(ctx, sessionID, callIDs[i], call.Name, failure.Type, failure.Message,
				failure.Content, failure.Metadata, duration)
			outputs[i].Text = contentText(failure.Content, failure.Message)
			continue
		}
		outputs[i].Text = contentText(result.Content, "")
		outputs[i].Parts = r.toolContentParts(ctx, result.Content)
		if err := r.recordToolSuccess(ctx, sessionID, callIDs[i], call.Name, result, duration); err != nil {
			r.log.Error("agent: record tool success", "session", sessionID, "error", err)
			return nil, &turnFailure{code: "internal_error", message: "cannot record the tool result"}
		}
	}

	if ctx.Err() != nil {
		return outputs, errInterrupted
	}
	return outputs, nil
}

// toolEnv builds the per-session environment for one step's tool batch.
func (r *Runtime) toolEnv(ctx context.Context, sessionID, workspaceID string, skills tool.SkillStore,
	agentRules []permission.Rule) (*tool.Env, error) {
	session, err := r.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	workspace, err := r.store.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	jail, err := pathjail.New(pathjail.Options{
		SessionDir:    session.Directory,
		WorkspaceRoot: workspace.Root,
		ReadOnlyRoots: []string{
			filepath.Join(r.store.Dir, "tool-output"),
			filepath.Join(r.store.Dir, "attachments"),
		},
	})
	if err != nil {
		return nil, err
	}
	return &tool.Env{
		SessionID:     sessionID,
		WorkspaceID:   workspaceID,
		AgentID:       session.AgentID,
		AgentRules:    agentRules,
		Subagents:     r,
		Skills:        skills,
		Jail:          jail,
		Tracker:       r.opts.Tools.Tracker(),
		ToolOutputDir: filepath.Join(r.store.Dir, "tool-output"),
	}, nil
}

// recordToolSuccess appends the successful terminal fact of one call.
func (r *Runtime) recordToolSuccess(ctx context.Context, sessionID, callID, name string, result *tool.Result, durationMs int64) error {
	content := result.Content
	if content == nil {
		content = []protocol.ToolContentPart{}
	}
	_, err := r.appendEvents(ctx, sessionID, eventInput(protocol.EventToolSuccess, &protocol.ToolSuccessData{
		ToolCallID: callID,
		Tool:       name,
		Content:    content,
		Metadata:   result.Metadata,
		DurationMs: durationMs,
	}))
	return err
}

// failTool appends the failed terminal fact of one call. A terminal write
// failure is logged: the execution is already ending or the store is broken.
func (r *Runtime) failTool(ctx context.Context, sessionID, callID, name, failureType, message string, content []protocol.ToolContentPart, metadata json.RawMessage, durationMs int64) {
	if content == nil {
		content = []protocol.ToolContentPart{{Type: "text", Text: message}}
	}
	if _, err := r.appendEvents(ctx, sessionID, eventInput(protocol.EventToolFailed, &protocol.ToolFailedData{
		ToolCallID: callID,
		Tool:       name,
		Error:      protocol.ToolErrorData{Type: failureType, Message: message, Metadata: metadata},
		Content:    content,
		DurationMs: durationMs,
	})); err != nil {
		r.log.Error("agent: record tool failure", "session", sessionID, "call", callID, "error", err)
	}
}

// contentText joins the text parts of a tool result, falling back to message.
func contentText(parts []protocol.ToolContentPart, fallback string) string {
	var text strings.Builder
	for _, part := range parts {
		if part.Type == "text" {
			text.WriteString(part.Text)
		}
	}
	if text.Len() == 0 {
		return fallback
	}
	return text.String()
}

// buildProviderMessages lowers the durable conversation for the model. Tool
// calls and results are rebuilt from the log and attached to the assistant
// message that emitted them, so a later turn sees the same exchange the
// model produced. Empty assistant messages (an interrupt before any text)
// carry nothing to replay unless they emitted tool calls. Attachments are
// resolved from the blob store at request build, after normalization.
func (r *Runtime) buildProviderMessages(ctx context.Context, messages []state.Message, exchanges []state.ToolExchange) []provider.Message {
	byMessage := map[string][]state.ToolExchange{}
	for _, exchange := range exchanges {
		byMessage[exchange.MessageID] = append(byMessage[exchange.MessageID], exchange)
	}

	request := make([]provider.Message, 0, len(messages))
	for _, message := range messages {
		if message.Status != protocol.MessageStatusComplete {
			continue
		}
		switch message.Role {
		case protocol.MessageRoleUser:
			entry := provider.Message{Role: provider.RoleUser, Text: message.Text}
			for _, attachment := range message.Attachments {
				entry.Parts = append(entry.Parts, r.attachmentPart(ctx, attachment))
			}
			request = append(request, entry)
		case protocol.MessageRoleAssistant:
			exchanges := byMessage[message.ID]
			if message.Text == "" && len(exchanges) == 0 && len(message.Reasoning) == 0 {
				continue
			}
			entry := provider.Message{Role: provider.RoleAssistant, Text: message.Text}
			entry.Reasoning = reasoningParts(message.Reasoning)
			for _, exchange := range exchanges {
				entry.ToolCalls = append(entry.ToolCalls, provider.ToolCall{
					ID:    exchangeCallID(exchange),
					Name:  exchange.Tool,
					Input: string(exchange.Input),
					Meta:  providerMeta(exchange.Meta),
				})
			}
			request = append(request, entry)
			for _, exchange := range exchanges {
				text := contentText(exchange.Content, "")
				if text == "" && exchange.Error != nil {
					text = exchange.Error.Message
				}
				if text == "" {
					text = "The tool call did not finish."
				}
				request = append(request, provider.Message{
					Role:       provider.RoleTool,
					ToolCallID: exchangeCallID(exchange),
					Text:       text,
					Parts:      r.toolContentParts(ctx, exchange.Content),
				})
			}
		}
	}
	return request
}

// reasoningParts lowers durable reasoning to the provider contract.
func reasoningParts(data []protocol.MessageReasoningData) []provider.ReasoningPart {
	if len(data) == 0 {
		return nil
	}
	out := make([]provider.ReasoningPart, 0, len(data))
	for _, item := range data {
		out = append(out, provider.ReasoningPart{Text: item.Text, Meta: providerMeta(item.Meta)})
	}
	return out
}

// providerMeta lowers opaque durable metadata to the provider contract.
func providerMeta(data *protocol.ProviderMetaData) *provider.ProviderMeta {
	if data == nil {
		return nil
	}
	return &provider.ProviderMeta{
		ProviderID:       data.ProviderID,
		ModelID:          data.ModelID,
		Protocol:         provider.Protocol(data.Protocol),
		Signature:        data.Signature,
		RedactedData:     data.RedactedData,
		ItemID:           data.ItemID,
		EncryptedContent: data.EncryptedContent,
	}
}

// providerMetaData raises provider metadata to the durable event shape.
func providerMetaData(meta *provider.ProviderMeta) *protocol.ProviderMetaData {
	if meta == nil {
		return nil
	}
	return &protocol.ProviderMetaData{
		ProviderID:       meta.ProviderID,
		ModelID:          meta.ModelID,
		Protocol:         string(meta.Protocol),
		Signature:        meta.Signature,
		RedactedData:     meta.RedactedData,
		ItemID:           meta.ItemID,
		EncryptedContent: meta.EncryptedContent,
	}
}

// exchangeCallID returns the ID a provider request uses for one call.
func exchangeCallID(exchange state.ToolExchange) string {
	if exchange.ProviderCallID != "" {
		return exchange.ProviderCallID
	}
	return exchange.ToolCallID
}
