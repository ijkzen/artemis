package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/protocol"
)

// Subagent states a child session reports to its parent.
const (
	// SubagentStateStarted acknowledges a background spawn before the child
	// has produced a result.
	SubagentStateStarted = "started"
	// SubagentStateCompleted reports that the child's execution succeeded.
	SubagentStateCompleted = "completed"
	// SubagentStateFailed reports that the child's execution failed.
	SubagentStateFailed = "failed"
	// SubagentStateInterrupted reports that the child's execution stopped
	// before it finished.
	SubagentStateInterrupted = "interrupted"
)

// Subagent limits. The prompt cap bounds one spawn's durable event payload;
// the result cap is the shared tool-result budget.
const (
	maxSubagentDescriptionRunes = 120
	maxSubagentPromptBytes      = 64 << 10
)

// SubagentRequest asks a runtime to run a child session. A fresh child receives
// only Prompt as its user task; a continuation appends Prompt to that child's
// history. The parent's own conversation is never copied into a child.
type SubagentRequest struct {
	// ParentSessionID names the session that emitted the call.
	ParentSessionID string
	// Agent is the subagent profile ID to run. It must name a non-primary,
	// non-hidden profile.
	Agent string
	// SessionID continues an existing direct child session. Empty creates a
	// fresh child session.
	SessionID string
	// Description is the short label of this task and the child title for a new
	// child session.
	Description string
	// Prompt is the task the child receives.
	Prompt string
	// Background returns as soon as the child is admitted.
	Background bool
	// Model is an optional provider/model#variant override for the child. An
	// explicit override outranks the selected agent's model rule.
	Model string
	// AutomationTurn marks a child spawned during a scheduled automation run:
	// it inherits the mutation-tool restriction without a run identity.
	AutomationTurn bool
	// OnStarted, when non-nil, is called synchronously once the child session
	// is admitted and running, before StartSubagent blocks on a foreground
	// child. It is not called when admission fails.
	OnStarted func(childSessionID string)
}

// SubagentOutcome is one child's reported result.
type SubagentOutcome struct {
	SessionID string
	// State is one of the SubagentState values.
	State string
	// Text is the child's final assistant message.
	Text string
	// Code and Message explain a failed or interrupted execution.
	Code    string
	Message string
}

// SubagentStarter runs a child session for the subagent tool. The agent
// runtime satisfies it; tests substitute a fake.
type SubagentStarter interface {
	StartSubagent(ctx context.Context, req SubagentRequest) (*SubagentOutcome, error)
}

// SubagentAgentResolver optionally resolves and validates the selected agent
// profile before the permission gate evaluates action=subagent. It returns the
// canonical profile ID.
type SubagentAgentResolver interface {
	ResolveSubagentAgent(ctx context.Context, workspaceID, agentID string) (string, error)
}

// Subagent is the subagent tool: it delegates work to a child session with its
// own inbox, conversation, and permission decisions.
type Subagent struct{}

// Name implements Tool.
func (*Subagent) Name() string { return "subagent" }

// Description implements Tool.
func (*Subagent) Description() string {
	return "Spawns an agent in a child session to work on the specified task. " +
		"The result includes a sessionID you can pass back later to continue that " +
		"specific subagent conversation. New child sessions start with fresh " +
		"context, so include everything the subagent needs when you omit sessionID. " +
		"Foreground (default) runs the subagent to completion and returns its final " +
		"response. Background mode (background=true) launches it asynchronously and " +
		"returns immediately; you are notified when it finishes. Use background " +
		"only for independent work that can run while you continue elsewhere. A " +
		"subagent cannot nest deeper than the configured depth."
}

// InputSchema implements Tool.
func (*Subagent) InputSchema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "agent": {"type": "string", "minLength": 1, "maxLength": 128, "description": "The specialized subagent profile ID to use. Must name an available non-primary, non-hidden agent."},
    "description": {"type": "string", "minLength": 1, "maxLength": 120, "description": "Short title for the task, 1-120 characters."},
    "prompt": {"type": "string", "minLength": 1, "maxLength": 65536, "description": "The complete task for the subagent. New subagents see nothing else from this conversation."},
    "sessionID": {"type": "string", "maxLength": 128, "description": "Optional sessionID of a direct child session to continue. Omit to start a new conversation."},
    "background": {"type": "boolean", "description": "Run in the background and return immediately. Defaults to false."},
    "model": {"type": "string", "maxLength": 512, "description": "Optional model override, written as provider/model#variant. It must be an available selection and its pair (model and variant) outranks the agent's configured model and thought level."}
  },
  "required": ["agent", "description", "prompt"]
}`)
}

// OutputSchema implements OutputSchemaProvider with the V2 subagent output
// shape: the child session ID, lifecycle status, and final text.
func (*Subagent) OutputSchema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "sessionID": {"type": "string"},
    "status": {"type": "string", "enum": ["completed", "running"]},
    "output": {"type": "string"}
  },
  "required": ["sessionID", "status", "output"]
}`)
}

type subagentPayload struct {
	Agent       string `json:"agent"`
	Description string `json:"description"`
	Prompt      string `json:"prompt"`
	SessionID   string `json:"sessionID,omitempty"`
	Background  bool   `json:"background"`
	Model       string `json:"model,omitempty"`
}

// parseSubagentInput decodes the strict input shape and enforces the spawn
// limits before any side effect.
func parseSubagentInput(input json.RawMessage) (subagentPayload, *Error) {
	if len(input) == 0 {
		return subagentPayload{}, invalidInput("subagent", "input must be a JSON object")
	}
	if len(input) > maxSubagentPromptBytes+(4<<10) {
		return subagentPayload{}, &Error{Type: "content_too_large", Message: "The subagent payload is larger than 68 KiB."}
	}
	var payload subagentPayload
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return subagentPayload{}, invalidInput("subagent", "%v", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return subagentPayload{}, invalidInput("subagent", "unexpected trailing data")
	}
	switch {
	case strings.TrimSpace(payload.Agent) == "":
		return subagentPayload{}, invalidInput("subagent", "agent is required")
	case len(payload.Agent) > 128:
		return subagentPayload{}, invalidInput("subagent", "agent is longer than 128 bytes")
	case strings.TrimSpace(payload.Description) == "":
		return subagentPayload{}, invalidInput("subagent", "description is required")
	case utf8.RuneCountInString(payload.Description) > maxSubagentDescriptionRunes:
		return subagentPayload{}, invalidInput("subagent", "description is longer than %d characters", maxSubagentDescriptionRunes)
	case strings.TrimSpace(payload.Prompt) == "":
		return subagentPayload{}, invalidInput("subagent", "prompt is required")
	case len(payload.Prompt) > maxSubagentPromptBytes:
		return subagentPayload{}, invalidInput("subagent", "prompt is larger than %d bytes", maxSubagentPromptBytes)
	case len(payload.SessionID) > 128:
		return subagentPayload{}, invalidInput("subagent", "sessionID is longer than 128 bytes")
	case len(payload.Model) > 512:
		return subagentPayload{}, invalidInput("subagent", "model is longer than 512 bytes")
	}
	return payload, nil
}

// Prepare implements Tool.
func (s *Subagent) Prepare(input json.RawMessage, env *Env) (*Plan, error) {
	return s.PrepareContext(context.Background(), input, env)
}

// PrepareContext resolves and validates the selected profile before the gate
// runs, so action=subagent checks the target agent ID rather than the parent's.
func (*Subagent) PrepareContext(ctx context.Context, input json.RawMessage, env *Env) (*Plan, error) {
	payload, inputErr := parseSubagentInput(input)
	if inputErr != nil {
		return nil, inputErr
	}
	agentID := payload.Agent
	if env != nil && env.Subagents != nil {
		if resolver, ok := env.Subagents.(SubagentAgentResolver); ok {
			resolved, err := resolver.ResolveSubagentAgent(ctx, env.WorkspaceID, payload.Agent)
			if err != nil {
				return nil, err
			}
			if resolved != "" {
				agentID = resolved
			}
		}
	}
	return &Plan{
		Checks: []permission.Check{{Action: permission.ActionSubagent, Resource: agentID}},
		Run: func(ctx context.Context) (*Result, error) {
			if env == nil || env.Subagents == nil {
				return nil, &Error{Type: "internal_error", Message: "This build cannot start subagents."}
			}
			req := SubagentRequest{
				ParentSessionID: env.SessionID,
				Agent:           agentID,
				SessionID:       payload.SessionID,
				Description:     payload.Description,
				Prompt:          payload.Prompt,
				Background:      payload.Background,
				Model:           payload.Model,
				AutomationTurn:  env.AutomationTurn || strings.TrimSpace(env.AutomationID) != "",
			}
			if env.Progress != nil {
				req.OnStarted = func(childSessionID string) {
					env.Progress(ProgressUpdate{
						Phase:    "status",
						Metadata: map[string]any{"sessionID": childSessionID, "status": "running"},
					})
				}
			}
			outcome, err := env.Subagents.StartSubagent(ctx, req)
			if err != nil {
				return nil, err
			}
			return subagentResult(payload, outcome, env), nil
		},
	}, nil
}

// subagentMetadata is the structured result of one spawn.
type subagentMetadata struct {
	SessionID   string `json:"sessionID"`
	State       string `json:"state"`
	Background  bool   `json:"background"`
	Description string `json:"description"`
}

// subagentResult formats one child outcome for the model. The full child
// transcript stays in the child session; only the final message is returned,
// bounded by the shared tool-result budget. A bounded result spills the full
// message to the call's tool-output file so the model can page the rest.
func subagentResult(payload subagentPayload, outcome *SubagentOutcome, env *Env) *Result {
	metadata, err := json.Marshal(subagentMetadata{
		SessionID:   outcome.SessionID,
		State:       outcome.State,
		Background:  payload.Background || outcome.State == SubagentStateStarted,
		Description: payload.Description,
	})
	if err != nil {
		// The metadata is a plain struct of strings and a bool; encoding
		// cannot fail.
		panic("tool: encode subagent metadata: " + err.Error())
	}
	maxLines, maxBytes := outputCaps(env)
	outputPath := ""
	if env != nil && env.ToolOutputDir != "" && env.CallID != "" {
		body := strings.TrimRight(outcome.Text, "\n")
		if bounded := boundResultText(body, maxLines, maxBytes); bounded.Truncated {
			outputPath = spillToolOutput(env.ToolOutputDir, env.CallID, body)
		}
	}
	status := "completed"
	if outcome.State == SubagentStateStarted {
		status = "running"
	}
	output, err := json.Marshal(struct {
		SessionID string `json:"sessionID"`
		Status    string `json:"status"`
		Text      string `json:"output"`
	}{SessionID: outcome.SessionID, Status: status, Text: outcome.Text})
	if err != nil {
		// The output is a plain struct of strings; encoding cannot fail.
		panic("tool: encode subagent output: " + err.Error())
	}
	return &Result{
		Content:  []protocol.ToolContentPart{{Type: "text", Text: subagentResultTextWithCaps(payload.Description, outcome, outputPath, maxLines, maxBytes)}},
		Metadata: metadata,
		Output:   output,
	}
}

// SubagentResultText renders the bounded <subagent> block the parent model
// reads. The agent runtime reuses it for a background completion note, so the
// foreground and background shapes stay identical. outputPath names the
// tool-output file holding a truncated child message; empty means the full
// message can be read from the child session.
func SubagentResultText(description string, outcome *SubagentOutcome, outputPath string) string {
	return subagentResultTextWithCaps(description, outcome, outputPath, maxResultLines, maxResultBytes)
}

func subagentResultTextWithCaps(description string, outcome *SubagentOutcome, outputPath string, maxLines, maxBytes int) string {
	var text strings.Builder
	fmt.Fprintf(&text, "<subagent id=\"%s\" state=\"%s\" description=\"%s\">\n",
		escapeSubagentAttr(outcome.SessionID), escapeSubagentAttr(outcome.State),
		escapeSubagentAttr(description))
	switch outcome.State {
	case SubagentStateStarted:
		text.WriteString("The subagent is running in the background. Its result will arrive as a session message.\n")
	case SubagentStateFailed:
		writeSubagentBody(&text, outcome, outputPath, maxLines, maxBytes)
		fmt.Fprintf(&text, "The subagent failed: %s: %s\n",
			escapeSubagentText(outcome.Code), escapeSubagentText(outcome.Message))
	case SubagentStateInterrupted:
		writeSubagentBody(&text, outcome, outputPath, maxLines, maxBytes)
		fmt.Fprintf(&text, "The subagent was interrupted (%s).\n", escapeSubagentText(outcome.Message))
	default:
		writeSubagentBody(&text, outcome, outputPath, maxLines, maxBytes)
	}
	text.WriteString("</subagent>\n")
	return text.String()
}

// writeSubagentBody appends the bounded final message of a finished child.
func writeSubagentBody(text *strings.Builder, outcome *SubagentOutcome, outputPath string, maxLines, maxBytes int) {
	body := strings.TrimRight(outcome.Text, "\n")
	if body == "" {
		text.WriteString("(The subagent finished without a final message.)\n")
		return
	}
	bounded := boundResultText(body, maxLines, maxBytes)
	if bounded.Truncated {
		if outputPath != "" {
			text.WriteString(truncatedNotice(bounded, outputPath))
		} else {
			text.WriteString(truncatedSubagentNotice(bounded))
		}
		return
	}
	text.WriteString(body)
	text.WriteString("\n")
}

// truncatedSubagentNotice bounds a long child message and points at the child
// session for the rest.
func truncatedSubagentNotice(bounded boundedText) string {
	prefix := bounded.Prefix
	if prefix != "" && !strings.HasSuffix(prefix, "\n") {
		prefix += "\n"
	}
	return prefix + fmt.Sprintf("[showing lines 1-%d of %d; the full result is in the child session]", bounded.Lines, bounded.Total)
}

// escapeSubagentAttr escapes a value for a double-quoted attribute.
func escapeSubagentAttr(value string) string {
	return strings.NewReplacer(
		"&", "&amp;",
		"\"", "&quot;",
		"<", "&lt;",
		">", "&gt;",
		"\n", " ",
		"\r", " ",
	).Replace(value)
}

// escapeSubagentText escapes text that is about to sit inside the block but
// must stay one line, such as a failure code or message.
func escapeSubagentText(value string) string {
	return strings.NewReplacer("\n", " ", "\r", " ").Replace(value)
}
