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

// SubagentRequest asks a runtime to run a child session. The child receives
// only Prompt; the parent's conversation is never copied into it.
type SubagentRequest struct {
	// ParentSessionID names the session that emitted the call.
	ParentSessionID string
	// Description is the short title the child session and the UI show.
	Description string
	// Prompt is the task the child receives as its only user message.
	Prompt string
	// Background returns as soon as the child is admitted.
	Background bool
	// Model is an optional provider/model#variant override for the child. It
	// outranks the inherited agent profile for every child turn.
	Model string
	// AutomationTurn marks a child spawned during a scheduled automation run:
	// it inherits the mutation-tool restriction without a run identity.
	AutomationTurn bool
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

// Subagent is the subagent tool: it delegates work to a child session with its
// own inbox, conversation, and permission decisions.
type Subagent struct{}

// Name implements Tool.
func (*Subagent) Name() string { return "subagent" }

// Description implements Tool.
func (*Subagent) Description() string {
	return "Delegate a self-contained task to a child agent (a subagent). The " +
		"child gets only the prompt you write, so include everything it needs: " +
		"context, files, constraints, and what to report back. A foreground call " +
		"waits and returns the child's result in this tool's result. A background " +
		"call returns immediately; the child's result arrives later as a session " +
		"message. Use background for long independent work and foreground when the " +
		"next step needs the answer. A subagent cannot nest deeper than the " +
		"configured depth."
}

// InputSchema implements Tool.
func (*Subagent) InputSchema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "description": {"type": "string", "minLength": 1, "maxLength": 120, "description": "Short title for the child session, 1-120 characters."},
    "prompt": {"type": "string", "minLength": 1, "maxLength": 65536, "description": "The complete task for the child; it sees nothing else from this conversation."},
    "background": {"type": "boolean", "description": "Return immediately and deliver the result as a session message. Defaults to false."},
    "model": {"type": "string", "maxLength": 512, "description": "Optional model override for the child, written as provider/model#variant. It must be an available selection."}
  },
  "required": ["description", "prompt"]
}`)
}

type subagentPayload struct {
	Description string `json:"description"`
	Prompt      string `json:"prompt"`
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
	case strings.TrimSpace(payload.Description) == "":
		return subagentPayload{}, invalidInput("subagent", "description is required")
	case utf8.RuneCountInString(payload.Description) > maxSubagentDescriptionRunes:
		return subagentPayload{}, invalidInput("subagent", "description is longer than %d characters", maxSubagentDescriptionRunes)
	case strings.TrimSpace(payload.Prompt) == "":
		return subagentPayload{}, invalidInput("subagent", "prompt is required")
	case len(payload.Prompt) > maxSubagentPromptBytes:
		return subagentPayload{}, invalidInput("subagent", "prompt is larger than %d bytes", maxSubagentPromptBytes)
	case len(payload.Model) > 512:
		return subagentPayload{}, invalidInput("subagent", "model is longer than 512 bytes")
	}
	return payload, nil
}

// Prepare implements Tool. The child inherits the parent's agent profile
// until agent selection lands, so the spawn is checked against that profile.
func (*Subagent) Prepare(input json.RawMessage, env *Env) (*Plan, error) {
	payload, inputErr := parseSubagentInput(input)
	if inputErr != nil {
		return nil, inputErr
	}
	agentID := DefaultAgentID
	if env != nil && env.AgentID != "" {
		agentID = env.AgentID
	}
	return &Plan{
		Checks: []permission.Check{{Action: permission.ActionSubagent, Resource: agentID}},
		Run: func(ctx context.Context) (*Result, error) {
			if env == nil || env.Subagents == nil {
				return nil, &Error{Type: "internal_error", Message: "This build cannot start subagents."}
			}
			outcome, err := env.Subagents.StartSubagent(ctx, SubagentRequest{
				ParentSessionID: env.SessionID,
				Description:     payload.Description,
				Prompt:          payload.Prompt,
				Background:      payload.Background,
				Model:           payload.Model,
				AutomationTurn:  env.AutomationTurn || strings.TrimSpace(env.AutomationID) != "",
			})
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
		Background:  payload.Background,
		Description: payload.Description,
	})
	if err != nil {
		// The metadata is a plain struct of strings and a bool; encoding
		// cannot fail.
		panic("tool: encode subagent metadata: " + err.Error())
	}
	outputPath := ""
	if env != nil && env.ToolOutputDir != "" && env.CallID != "" {
		body := strings.TrimRight(outcome.Text, "\n")
		if bounded := boundResultText(body); bounded.Truncated {
			outputPath = spillToolOutput(env.ToolOutputDir, env.CallID, body)
		}
	}
	return &Result{
		Content:  []protocol.ToolContentPart{{Type: "text", Text: SubagentResultText(payload.Description, outcome, outputPath)}},
		Metadata: metadata,
	}
}

// SubagentResultText renders the bounded <subagent> block the parent model
// reads. The agent runtime reuses it for a background completion note, so the
// foreground and background shapes stay identical. outputPath names the
// tool-output file holding a truncated child message; empty means the full
// message can be read from the child session.
func SubagentResultText(description string, outcome *SubagentOutcome, outputPath string) string {
	var text strings.Builder
	fmt.Fprintf(&text, "<subagent id=\"%s\" state=\"%s\" description=\"%s\">\n",
		escapeSubagentAttr(outcome.SessionID), escapeSubagentAttr(outcome.State),
		escapeSubagentAttr(description))
	switch outcome.State {
	case SubagentStateStarted:
		text.WriteString("The subagent is running in the background. Its result will arrive as a session message.\n")
	case SubagentStateFailed:
		writeSubagentBody(&text, outcome, outputPath)
		fmt.Fprintf(&text, "The subagent failed: %s: %s\n",
			escapeSubagentText(outcome.Code), escapeSubagentText(outcome.Message))
	case SubagentStateInterrupted:
		writeSubagentBody(&text, outcome, outputPath)
		fmt.Fprintf(&text, "The subagent was interrupted (%s).\n", escapeSubagentText(outcome.Message))
	default:
		writeSubagentBody(&text, outcome, outputPath)
	}
	text.WriteString("</subagent>\n")
	return text.String()
}

// writeSubagentBody appends the bounded final message of a finished child.
func writeSubagentBody(text *strings.Builder, outcome *SubagentOutcome, outputPath string) {
	body := strings.TrimRight(outcome.Text, "\n")
	if body == "" {
		text.WriteString("(The subagent finished without a final message.)\n")
		return
	}
	bounded := boundResultText(body)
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
