package hook

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// ToolResultContent is OpenCode's Tool.Result content shape:
// string | ReadonlyArray<Tool.Content>. Exactly one of Text and Parts is set.
type ToolResultContent struct {
	Text  *string
	Parts []ToolContent
}

// NewToolResultText builds a string Tool.Result content.
func NewToolResultText(text string) *ToolResultContent {
	return &ToolResultContent{Text: &text}
}

// NewToolResultParts builds a Tool.Content[] Tool.Result content.
func NewToolResultParts(parts []ToolContent) *ToolResultContent {
	if parts == nil {
		parts = []ToolContent{}
	}
	return &ToolResultContent{Parts: parts}
}

// MarshalJSON encodes the string or array variant.
func (c ToolResultContent) MarshalJSON() ([]byte, error) {
	if c.Text != nil && c.Parts != nil {
		return nil, fmt.Errorf("hook: tool result content sets both text and parts")
	}
	if c.Text != nil {
		return json.Marshal(*c.Text)
	}
	if c.Parts != nil {
		return json.Marshal(c.Parts)
	}
	return []byte("null"), nil
}

// UnmarshalJSON decodes the string or Tool.Content[] variant.
func (c *ToolResultContent) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		c.Text = nil
		c.Parts = nil
		return nil
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return err
		}
		c.Text = &text
		c.Parts = nil
		return nil
	}
	if trimmed[0] == '[' {
		parts, err := unmarshalToolContents(trimmed)
		if err != nil {
			return err
		}
		c.Text = nil
		c.Parts = parts
		return nil
	}
	return fmt.Errorf("hook: tool result content must be a string or Tool.Content[]")
}

// ToolResult is OpenCode's Tool.Result.
type ToolResult struct {
	Output   any                `json:"output,omitempty"`
	Content  *ToolResultContent `json:"content,omitempty"`
	Metadata map[string]any     `json:"metadata,omitempty"`
}

// ToolError is OpenCode's Tool.Error, a tagged error. Tag mirrors the
// TaggedError discriminator "_tag": "Tool.Error".
type ToolError struct {
	Tag      string         `json:"_tag,omitempty"`
	Message  string         `json:"message"`
	Cause    any            `json:"error,omitempty"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

// NewToolError builds a Tool.Error with the OpenCode tag.
func NewToolError(message string) *ToolError {
	return &ToolError{Tag: "Tool.Error", Message: message}
}

// Error implements the Go error interface so a tool.execute.before hook can
// reject the call by returning a *ToolError.
func (e *ToolError) Error() string {
	if e == nil {
		return "tool error"
	}
	return e.Message
}

// Tool execution statuses.
const (
	ToolStatusCompleted = "completed"
	ToolStatusError     = "error"
)

// ToolExecuteBefore is the tool.execute.before hook event. Tool and Input are
// mutable; the hook may reject the call with a *ToolError.
type ToolExecuteBefore struct {
	Tool      string `json:"tool"`
	SessionID string `json:"sessionID"`
	Agent     string `json:"agent"`
	MessageID string `json:"messageID"`
	ID        string `json:"id"`
	Input     any    `json:"input"`
}

// ToolExecuteAfter is the tool.execute.after hook event: the base fields plus
// the completed/error union discriminated by Status.
type ToolExecuteAfter struct {
	Tool      string      `json:"tool"`
	SessionID string      `json:"sessionID"`
	Agent     string      `json:"agent"`
	MessageID string      `json:"messageID"`
	ID        string      `json:"id"`
	Input     any         `json:"input"`
	Status    string      `json:"status"`
	Result    *ToolResult `json:"result,omitempty"`
	Error     *ToolError  `json:"error,omitempty"`
}

// ShellCreateBefore is the shell.create.before hook event. Timeout is in
// milliseconds. Env uses the present keys as the environment; removing a key
// removes it from the child environment.
type ShellCreateBefore struct {
	Command string            `json:"command"`
	Cwd     string            `json:"cwd"`
	Timeout float64           `json:"timeout"`
	Shell   string            `json:"shell"`
	Env     map[string]string `json:"env"`
}
