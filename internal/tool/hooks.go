package tool

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/protocol"
)

// hookAgentID fills the agent ID a tool hook event carries. An empty profile
// on Env means the built-in default, matching the runtime's export.
func hookAgentID(agentID string) string {
	if agentID == "" {
		return DefaultAgentID
	}
	return agentID
}

// decodeHookValue decodes raw JSON into the mutable Go value a hook receives.
// Malformed model input stays nil; the tool's Prepare rejects it after the
// hook unless the hook supplies valid input.
func decodeHookValue(raw json.RawMessage) any {
	var value any
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil {
		return nil
	}
	return value
}

// hookToolResult raises a tool result to the hook schema. Attachment parts
// use an attachment:// URI so a hook round-trip keeps the attachment ID; the
// OpenCode Tool.FileContent schema has no attachment ID field.
func hookToolResult(content []protocol.ToolContentPart, metadata json.RawMessage) *hook.ToolResult {
	result := &hook.ToolResult{}
	if len(content) > 0 {
		parts := make([]hook.ToolContent, 0, len(content))
		for _, part := range content {
			if part.Type == "file" || part.AttachmentID != "" {
				parts = append(parts, &hook.ToolFileContent{
					Type: "file",
					URI:  "attachment://" + part.AttachmentID,
					MIME: part.MIME,
					Name: part.Name,
				})
				continue
			}
			parts = append(parts, &hook.ToolTextContent{Type: "text", Text: part.Text})
		}
		result.Content = hook.NewToolResultParts(parts)
	}
	result.Metadata = decodeMetadata(metadata)
	return result
}

func decodeMetadata(raw json.RawMessage) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil
	}
	return value
}

func cloneMetadata(value map[string]any) map[string]any {
	if value == nil {
		return nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	return decodeMetadata(raw)
}

// applyHookToolResult lowers an execute.after result mutation back to the
// protocol shape. A nil Result leaves the original untouched.
func applyHookToolResult(event *hook.ToolExecuteAfter, originalContent []protocol.ToolContentPart,
	originalMetadata json.RawMessage, originalMap map[string]any) ([]protocol.ToolContentPart, json.RawMessage) {
	if event.Result == nil {
		return originalContent, originalMetadata
	}
	var content []protocol.ToolContentPart
	if event.Result.Content != nil {
		if event.Result.Content.Text != nil {
			content = []protocol.ToolContentPart{{Type: "text", Text: *event.Result.Content.Text}}
		} else {
			content = make([]protocol.ToolContentPart, 0, len(event.Result.Content.Parts))
			for _, item := range event.Result.Content.Parts {
				switch part := item.(type) {
				case *hook.ToolTextContent:
					content = append(content, protocol.ToolContentPart{Type: "text", Text: part.Text})
				case *hook.ToolFileContent:
					attachmentID := ""
					if strings.HasPrefix(part.URI, "attachment://") {
						attachmentID = strings.TrimPrefix(part.URI, "attachment://")
					}
					content = append(content, protocol.ToolContentPart{
						Type: "file", AttachmentID: attachmentID, MIME: part.MIME, Name: part.Name,
					})
				}
			}
		}
	}
	metadata := originalMetadata
	switch {
	case event.Result.Metadata == nil:
		metadata = nil
	case reflect.DeepEqual(originalMap, event.Result.Metadata):
		metadata = originalMetadata
	default:
		if raw, err := json.Marshal(event.Result.Metadata); err == nil {
			metadata = raw
		}
	}
	return content, metadata
}

// applyToolExecuteAfter runs tool.execute.after for a completed or failed call
// and lowers its mutations back to the runtime result. A hook-free or
// after-free registry returns the input unchanged.
func applyToolExecuteAfter(env *Env, toolName, callID string, input any,
	result *Result, failure *Failure) (*Result, *Failure) {
	if env.Hooks == nil || !env.Hooks.Has(hook.DomainTool, hook.HookExecuteAfter, "") {
		return result, failure
	}
	base := hook.ToolExecuteAfter{
		Tool:      toolName,
		SessionID: env.SessionID,
		Agent:     hookAgentID(env.AgentID),
		MessageID: env.MessageID,
		ID:        callID,
		Input:     input,
	}
	if failure != nil {
		originalMap := decodeMetadata(failure.Metadata)
		base.Status = hook.ToolStatusError
		base.Error = &hook.ToolError{
			Tag:      "Tool.Error",
			Message:  failure.Message,
			Metadata: cloneMetadata(originalMap),
		}
		env.Hooks.TriggerToolExecuteAfter(&base)
		updated := *failure
		if base.Error != nil {
			if base.Error.Message != "" && base.Error.Message != failure.Message {
				updated.Message = base.Error.Message
				updated.Content = []protocol.ToolContentPart{{Type: "text", Text: updated.Message}}
			}
			switch {
			case base.Error.Metadata == nil:
				updated.Metadata = nil
			case reflect.DeepEqual(originalMap, base.Error.Metadata):
				updated.Metadata = failure.Metadata
			default:
				if raw, err := json.Marshal(base.Error.Metadata); err == nil {
					updated.Metadata = raw
				}
			}
		}
		return nil, &updated
	}
	originalContent := result.Content
	originalMetadata := result.Metadata
	originalMap := decodeMetadata(originalMetadata)
	base.Status = hook.ToolStatusCompleted
	base.Result = hookToolResult(originalContent, originalMetadata)
	env.Hooks.TriggerToolExecuteAfter(&base)
	content, metadata := applyHookToolResult(&base, originalContent, originalMetadata, originalMap)
	return &Result{Content: content, Metadata: metadata}, nil
}

// failureFromHookError converts a rejecting execute.before hook error into a
// model-facing tool failure. A *hook.ToolError keeps its message and metadata;
// any other error uses its text.
func failureFromHookError(err error) *Failure {
	failure := &Failure{Type: "tool_error"}
	var toolErr *hook.ToolError
	if errors.As(err, &toolErr) {
		failure.Message = toolErr.Message
		if toolErr.Metadata != nil {
			if raw, marshalErr := json.Marshal(toolErr.Metadata); marshalErr == nil {
				failure.Metadata = raw
			}
		}
	} else {
		failure.Message = err.Error()
	}
	if failure.Message == "" {
		failure.Message = "The tool call was rejected by a hook."
	}
	failure.Content = []protocol.ToolContentPart{{Type: "text", Text: failure.Message}}
	return failure
}

// applyShellCreateHook runs shell.create.before and lowers its edits back to
// the invocation. The hook may change the command, working directory,
// timeout, shell, and child environment. A working-directory change must stay
// inside the session's trusted roots so a hook cannot bypass the permission
// check the gate already made.
func applyShellCreateHook(env *Env, shell ShellSpec, workdir *pathjail.Target, in shellInput,
	timeoutMs int64) (ShellSpec, *pathjail.Target, shellInput, int64, []string, *Error) {
	childEnv := shellChildEnv(env)
	if env.Hooks == nil || !env.Hooks.Has(hook.DomainShell, hook.HookCreateBefore, "") {
		return shell, workdir, in, timeoutMs, childEnv, nil
	}
	envMap := envSliceToMap(childEnv)
	originalEnv := cloneStringMap(envMap)
	event := &hook.ShellCreateBefore{
		Command: in.Command,
		Cwd:     workdir.Canonical,
		Timeout: float64(timeoutMs),
		Shell:   shell.Path,
		Env:     envMap,
	}
	env.Hooks.TriggerShellCreateBefore(event)

	if event.Command != in.Command {
		if err := validateHookCommand(event.Command); err != nil {
			return shell, workdir, in, timeoutMs, childEnv, err
		}
		in.Command = event.Command
	}
	if event.Shell != shell.Path {
		if event.Shell == "" || !filepath.IsAbs(event.Shell) {
			return shell, workdir, in, timeoutMs, childEnv, &Error{
				Type:    "spawn_failed",
				Message: fmt.Sprintf("Unable to start the shell: %s is not an absolute path.", event.Shell),
			}
		}
		spec := newShellSpec(filepath.Clean(event.Shell))
		shell = spec
	}
	if event.Cwd != workdir.Canonical {
		if env.Jail == nil {
			return shell, workdir, in, timeoutMs, childEnv, &Error{
				Type: "internal_error", Message: "The shell tool has no session context.",
			}
		}
		target, err := env.Jail.Resolve(event.Cwd)
		if err != nil || target.External {
			return shell, workdir, in, timeoutMs, childEnv, &Error{
				Type:    "invalid_workdir",
				Message: fmt.Sprintf("Working directory is outside the session's trusted roots: %s", event.Cwd),
			}
		}
		info, infoErr := target.Info()
		if infoErr != nil || !info.IsDir() {
			return shell, workdir, in, timeoutMs, childEnv, &Error{
				Type:    "invalid_workdir",
				Message: fmt.Sprintf("Working directory is no longer a directory: %s", event.Cwd),
			}
		}
		workdir = target
	}
	changedTimeout := event.Timeout != float64(timeoutMs)
	if changedTimeout {
		if math.IsNaN(event.Timeout) || math.IsInf(event.Timeout, 0) || event.Timeout < 0 ||
			event.Timeout > shellMaxTimeout {
			return shell, workdir, in, timeoutMs, childEnv, &Error{
				Type:    "invalid_tool_input",
				Message: fmt.Sprintf("Invalid input for tool shell: timeout must be between 0 and %d ms.", shellMaxTimeout),
			}
		}
		timeoutMs = int64(math.Ceil(event.Timeout))
	}
	if !reflect.DeepEqual(originalEnv, event.Env) {
		childEnv = envMapToSlice(event.Env)
	}
	return shell, workdir, in, timeoutMs, childEnv, nil
}

func validateHookCommand(command string) *Error {
	switch {
	case command == "":
		return &Error{Type: "invalid_tool_input", Message: "Invalid input for tool shell: command is required."}
	case len(command) > maxShellCommand:
		return &Error{Type: "invalid_tool_input", Message: "The shell command is larger than 64 KiB."}
	case strings.ContainsRune(command, 0):
		return &Error{Type: "invalid_tool_input", Message: "Invalid input for tool shell: command contains a NUL byte."}
	}
	return nil
}

func cloneStringMap(input map[string]string) map[string]string {
	out := make(map[string]string, len(input))
	for key, value := range input {
		out[key] = value
	}
	return out
}

func envSliceToMap(entries []string) map[string]string {
	out := make(map[string]string, len(entries))
	for _, entry := range entries {
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			out[entry] = ""
			continue
		}
		out[key] = value
	}
	return out
}

func envMapToSlice(env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, key+"="+env[key])
	}
	return out
}
