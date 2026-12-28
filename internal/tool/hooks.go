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
func hookToolResult(content []protocol.ToolContentPart, output any, metadata json.RawMessage) *hook.ToolResult {
	result := &hook.ToolResult{Output: output}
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
	result.Metadata = hook.DecodeMetadata(metadata)
	return result
}

// mergeHookMetadata lowers a hook's metadata mutation. An untouched map keeps
// the original raw bytes; clearing it yields nil; an edited map is encoded.
func mergeHookMetadata(originalRaw json.RawMessage, originalMap, updated map[string]any) json.RawMessage {
	switch {
	case updated == nil:
		return nil
	case reflect.DeepEqual(originalMap, updated):
		return originalRaw
	default:
		if raw, err := json.Marshal(updated); err == nil {
			return raw
		}
		return originalRaw
	}
}

// hookOutputText renders a Tool.Result.Output as model-facing text when a
// hook supplies output without content, matching OpenCode's normalizeContent.
func hookOutputText(output any) string {
	if text, ok := output.(string); ok {
		return text
	}
	if raw, err := json.Marshal(output); err == nil {
		return string(raw)
	}
	return fmt.Sprint(output)
}

// applyHookToolResult lowers an execute.after result mutation back to the
// protocol shape. A nil Result leaves the original untouched. When the hook
// omits Content and supplies Output, the output becomes the text content.
func applyHookToolResult(event *hook.ToolExecuteAfter, originalContent []protocol.ToolContentPart,
	originalMetadata json.RawMessage, originalMap map[string]any) ([]protocol.ToolContentPart, json.RawMessage) {
	if event.Result == nil {
		return originalContent, originalMetadata
	}
	var content []protocol.ToolContentPart
	switch {
	case event.Result.Content != nil:
		if event.Result.Content.Text != nil {
			content = []protocol.ToolContentPart{{Type: "text", Text: *event.Result.Content.Text}}
			break
		}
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
	case event.Result.Output != nil:
		content = []protocol.ToolContentPart{{Type: "text", Text: hookOutputText(event.Result.Output)}}
	}
	metadata := mergeHookMetadata(originalMetadata, originalMap, event.Result.Metadata)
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
		originalMap := hook.DecodeMetadata(failure.Metadata)
		base.Status = hook.ToolStatusError
		base.Error = &hook.ToolError{
			Tag:      "Tool.Error",
			Message:  failure.Message,
			Metadata: hook.CloneMetadata(originalMap),
		}
		env.Hooks.TriggerToolExecuteAfter(&base)
		updated := *failure
		if base.Error != nil {
			if base.Error.Message != "" && base.Error.Message != failure.Message {
				updated.Message = base.Error.Message
				updated.Content = []protocol.ToolContentPart{{Type: "text", Text: updated.Message}}
			}
			updated.Metadata = mergeHookMetadata(failure.Metadata, originalMap, base.Error.Metadata)
		}
		return nil, &updated
	}
	originalContent := result.Content
	originalOutput := result.Output
	originalMetadata := result.Metadata
	originalMap := hook.DecodeMetadata(originalMetadata)
	// Decode twice like input: an in-place mutation of the hook's Output map
	// must differ from the pre-hook snapshot kept for comparison.
	originalOutputValue := decodeHookValue(originalOutput)
	hookOutputValue := decodeHookValue(originalOutput)
	base.Status = hook.ToolStatusCompleted
	base.Result = hookToolResult(originalContent, hookOutputValue, originalMetadata)
	env.Hooks.TriggerToolExecuteAfter(&base)
	content, metadata := applyHookToolResult(&base, originalContent, originalMetadata, originalMap)
	output, ok := mergeHookOutput(originalOutput, originalOutputValue, base.Result)
	if !ok {
		return nil, newFailure("tool_error", "The tool output hook produced output that is not valid JSON.")
	}
	return &Result{Content: content, Metadata: metadata, Output: output}, nil
}

// mergeHookOutput lowers a hook's result.Output back to raw JSON, keeping the
// original bytes when the hook left Output untouched. A nil event.Result or
// nil Output clears the structured output.
func mergeHookOutput(originalRaw json.RawMessage, originalValue any, result *hook.ToolResult) (json.RawMessage, bool) {
	if result == nil {
		return originalRaw, true
	}
	updated := result.Output
	if updated == nil {
		return nil, true
	}
	if reflect.DeepEqual(originalValue, updated) {
		return originalRaw, true
	}
	raw, err := json.Marshal(updated)
	if err != nil {
		return nil, false
	}
	return raw, true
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

// shellInvocation is one shell call after shell.create.before has run. It
// carries every value the scan, permission checks, approval metadata, and
// execution share, so the approved invocation is exactly the executed one.
type shellInvocation struct {
	shell     ShellSpec
	workdir   *pathjail.Target
	in        shellInput
	timeoutMs int64
	childEnv  []string
}

// prepareShellInvocation resolves the invocation and runs shell.create.before
// during Prepare, before the command is scanned and permission checks are
// built. The hook may change the command, working directory, timeout, shell,
// and child environment; an external working directory it selects is
// authorized by the ordinary external_directory check.
func prepareShellInvocation(env *Env, shell ShellSpec, workdir *pathjail.Target, in shellInput) (shellInvocation, *Error) {
	defTimeoutMs, maxTimeoutMs := shellTimeoutLimits(env)
	timeoutMs := int64(0)
	if !in.Background {
		timeoutMs = defTimeoutMs
	}
	if in.Timeout != nil {
		timeoutMs = *in.Timeout
	}
	invocation := shellInvocation{
		shell: shell, workdir: workdir, in: in, timeoutMs: timeoutMs, childEnv: shellChildEnv(env),
	}
	if env.Hooks == nil || !env.Hooks.Has(hook.DomainShell, hook.HookCreateBefore, "") {
		return invocation, nil
	}
	envMap := envSliceToMap(invocation.childEnv)
	originalEnv := cloneStringMap(envMap)
	event := &hook.ShellCreateBefore{
		Command: invocation.in.Command,
		Cwd:     invocation.workdir.Canonical,
		Timeout: float64(invocation.timeoutMs),
		Shell:   invocation.shell.Path,
		Env:     envMap,
	}
	env.Hooks.TriggerShellCreateBefore(event)

	if event.Command != invocation.in.Command {
		if err := validateHookCommand(event.Command); err != nil {
			return shellInvocation{}, err
		}
		invocation.in.Command = event.Command
	}
	if event.Shell != invocation.shell.Path {
		if event.Shell == "" || !filepath.IsAbs(event.Shell) {
			return shellInvocation{}, &Error{
				Type:    "spawn_failed",
				Message: fmt.Sprintf("Unable to start the shell: %s is not an absolute path.", event.Shell),
			}
		}
		invocation.shell = newShellSpec(filepath.Clean(event.Shell))
	}
	if event.Cwd != invocation.workdir.Canonical {
		if env.Jail == nil {
			return shellInvocation{}, &Error{
				Type: "internal_error", Message: "The shell tool has no session context.",
			}
		}
		target, err := env.Jail.Resolve(event.Cwd)
		if err != nil {
			return shellInvocation{}, invalidWorkdirError(event.Cwd, err)
		}
		info, infoErr := target.Info()
		if infoErr != nil || !info.IsDir() {
			return shellInvocation{}, &Error{
				Type:    "invalid_workdir",
				Message: fmt.Sprintf("Working directory is no longer a directory: %s", event.Cwd),
			}
		}
		invocation.workdir = target
	}
	if event.Timeout != float64(invocation.timeoutMs) {
		if math.IsNaN(event.Timeout) || math.IsInf(event.Timeout, 0) || event.Timeout < 0 ||
			event.Timeout > float64(maxTimeoutMs) {
			return shellInvocation{}, &Error{
				Type:    "invalid_tool_input",
				Message: fmt.Sprintf("Invalid input for tool shell: timeout must be between 0 and %d ms.", maxTimeoutMs),
			}
		}
		invocation.timeoutMs = int64(math.Ceil(event.Timeout))
	}
	if !reflect.DeepEqual(originalEnv, event.Env) {
		invocation.childEnv = envMapToSlice(event.Env)
	}
	return invocation, nil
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
