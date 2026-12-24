package tool_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// echoTool is a minimal custom tool for hook tests. It records whether
// Prepare and Run ran and returns a fixed result or a tool error.
type echoTool struct {
	prepareCalled bool
	runCalled     bool
	failRun       bool
	outputSchema  json.RawMessage
	output        json.RawMessage
}

func (*echoTool) Name() string        { return "echo" }
func (*echoTool) Description() string { return "Echo the input" }
func (*echoTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object"}`)
}

func (e *echoTool) OutputSchema() json.RawMessage { return e.outputSchema }

func (e *echoTool) Prepare(input json.RawMessage, _ *tool.Env) (*tool.Plan, error) {
	e.prepareCalled = true
	plan := &tool.Plan{}
	plan.Run = func(context.Context) (*tool.Result, error) {
		e.runCalled = true
		if e.failRun {
			return nil, &tool.Error{Type: "echo_failed", Message: "original failure"}
		}
		return &tool.Result{
			Content:  []protocol.ToolContentPart{{Type: "text", Text: "echo:" + string(input)}},
			Metadata: json.RawMessage(`{"lines":1}`),
			Output:   e.output,
		}, nil
	}
	return plan, nil
}

// TestToolExecuteBeforeRewritesToolAndInput proves execute.before runs before
// tool resolution and Prepare, so a hook can repair the tool name and input
// the model emitted.
func TestToolExecuteBeforeRewritesToolAndInput(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	writeFile(t, root, "note.txt", "hooked content\n")
	env.AgentID = "plan"
	env.MessageID = "msg_1"

	registry := hook.NewRegistry()
	var seen hook.ToolExecuteBefore
	var originalPath string
	registry.OnToolExecuteBefore(func(event *hook.ToolExecuteBefore) error {
		seen = *event
		input := event.Input.(map[string]any)
		originalPath, _ = input["path"].(string)
		input["path"] = "note.txt"
		event.Tool = "read"
		return nil
	})
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}, Hooks: registry})
	result, failure := runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_1", Name: "nonexistent", Input: json.RawMessage(`{"path":"missing.txt"}`),
	})
	if failure != nil {
		t.Fatalf("repaired call failed: %+v", failure)
	}
	if got := resultText(t, result); !strings.Contains(got, "hooked content") {
		t.Errorf("read content = %q, want the file the hook selected", got)
	}
	if seen.Tool != "nonexistent" || seen.SessionID != "ses_1" || seen.Agent != "plan" ||
		seen.MessageID != "msg_1" || seen.ID != "call_1" {
		t.Errorf("before event = %+v, want the call identity before repair", seen)
	}
	if originalPath != "missing.txt" {
		t.Errorf("before event input path = %q, want the model's original input", originalPath)
	}
}

// TestToolExecuteBeforeRejectsCall proves a *hook.ToolError stops the call
// before Prepare or Run and becomes the model-facing failure.
func TestToolExecuteBeforeRejectsCall(t *testing.T) {
	t.Parallel()

	env, _ := newEnv(t)
	toolImpl := &echoTool{}
	registry := hook.NewRegistry()
	registry.OnToolExecuteBefore(func(*hook.ToolExecuteBefore) error {
		return &hook.ToolError{
			Tag:      "Tool.Error",
			Message:  "blocked by hook",
			Metadata: map[string]any{"reason": "test"},
		}
	})
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}, Tools: []tool.Tool{toolImpl}, Hooks: registry})
	_, failure := runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_1", Name: "echo", Input: json.RawMessage(`{"text":"hi"}`),
	})
	if failure == nil {
		t.Fatal("a rejected call succeeded")
	}
	if failure.Type != "tool_error" || failure.Message != "blocked by hook" {
		t.Errorf("failure = %+v, want tool_error / blocked by hook", failure)
	}
	if len(failure.Content) != 1 || failure.Content[0].Type != "text" || failure.Content[0].Text != "blocked by hook" {
		t.Errorf("failure content = %+v, want the hook message", failure.Content)
	}
	var metadata map[string]any
	if err := json.Unmarshal(failure.Metadata, &metadata); err != nil || metadata["reason"] != "test" {
		t.Errorf("failure metadata = %s, want the hook metadata", failure.Metadata)
	}
	if toolImpl.prepareCalled || toolImpl.runCalled {
		t.Errorf("rejected call reached the tool: prepare=%v run=%v", toolImpl.prepareCalled, toolImpl.runCalled)
	}
}

// TestToolExecuteAfterMutatesResultAndError proves execute.after runs for
// both outcomes and its mutations reach the runtime result or failure.
func TestToolExecuteAfterMutatesResultAndError(t *testing.T) {
	t.Parallel()

	t.Run("completed", func(t *testing.T) {
		t.Parallel()
		env, _ := newEnv(t)
		env.MessageID = "msg_1"
		toolImpl := &echoTool{}
		registry := hook.NewRegistry()
		var seen hook.ToolExecuteAfter
		registry.OnToolExecuteAfter(func(event *hook.ToolExecuteAfter) {
			seen = *event
			event.Result.Content = hook.NewToolResultText("rewritten")
			event.Result.Metadata = map[string]any{"observed": true}
		})
		runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}, Tools: []tool.Tool{toolImpl}, Hooks: registry})
		result, failure := runtime.Execute(context.Background(), env, tool.Call{
			ID: "call_1", Name: "echo", Input: json.RawMessage(`{"text":"hi"}`),
		})
		if failure != nil {
			t.Fatalf("echo failed: %+v", failure)
		}
		if seen.Status != hook.ToolStatusCompleted || seen.Tool != "echo" || seen.SessionID != "ses_1" ||
			seen.MessageID != "msg_1" || seen.ID != "call_1" {
			t.Errorf("after event = %+v, want completed call identity", seen)
		}
		if got := resultText(t, result); got != "rewritten" {
			t.Errorf("result content = %q, want rewritten", got)
		}
		var metadata map[string]any
		if err := json.Unmarshal(result.Metadata, &metadata); err != nil || metadata["observed"] != true {
			t.Errorf("result metadata = %s, want observed=true", result.Metadata)
		}
	})

	t.Run("error", func(t *testing.T) {
		t.Parallel()
		env, _ := newEnv(t)
		toolImpl := &echoTool{failRun: true}
		registry := hook.NewRegistry()
		var seen hook.ToolExecuteAfter
		registry.OnToolExecuteAfter(func(event *hook.ToolExecuteAfter) {
			seen = *event
			original := *event.Error
			seen.Error = &original
			event.Error.Message = "changed failure"
			event.Error.Metadata = map[string]any{"hooked": true}
		})
		runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}, Tools: []tool.Tool{toolImpl}, Hooks: registry})
		_, failure := runtime.Execute(context.Background(), env, tool.Call{
			ID: "call_1", Name: "echo", Input: json.RawMessage(`{"text":"hi"}`),
		})
		if failure == nil {
			t.Fatal("a failing tool succeeded")
		}
		if seen.Status != hook.ToolStatusError || seen.Error == nil || seen.Error.Message != "original failure" {
			t.Errorf("after event = %+v, want status error with the original failure", seen)
		}
		if failure.Type != "echo_failed" || failure.Message != "changed failure" {
			t.Errorf("failure = %+v, want changed message under echo_failed", failure)
		}
		if len(failure.Content) != 1 || failure.Content[0].Text != "changed failure" {
			t.Errorf("failure content = %+v, want the changed message", failure.Content)
		}
		var metadata map[string]any
		if err := json.Unmarshal(failure.Metadata, &metadata); err != nil || metadata["hooked"] != true {
			t.Errorf("failure metadata = %s, want hooked=true", failure.Metadata)
		}
	})

	t.Run("prepare failure", func(t *testing.T) {
		t.Parallel()
		env, _ := newEnv(t)
		registry := hook.NewRegistry()
		var seen hook.ToolExecuteAfter
		registry.OnToolExecuteAfter(func(event *hook.ToolExecuteAfter) {
			seen = *event
			seen.Error = &hook.ToolError{Message: event.Error.Message}
			event.Error.Message = "hook saw validation failure"
		})
		runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}, Hooks: registry})
		_, failure := runtime.Execute(context.Background(), env, tool.Call{
			ID: "call_1", Name: "read", Input: json.RawMessage(`{}`),
		})
		if failure == nil || failure.Type != "invalid_tool_input" {
			t.Fatalf("failure = %+v, want invalid_tool_input", failure)
		}
		if seen.Status != hook.ToolStatusError || seen.Error == nil || seen.Error.Message == "" {
			t.Errorf("after event = %+v, want the validation failure", seen)
		}
		if failure.Message != "hook saw validation failure" {
			t.Errorf("failure message = %q, want the after hook's rewrite", failure.Message)
		}
	})

	t.Run("output only", func(t *testing.T) {
		t.Parallel()
		env, _ := newEnv(t)
		toolImpl := &echoTool{
			outputSchema: json.RawMessage(`{"type":"object","required":["answer"],"properties":{"answer":{"type":"string"}}}`),
			output:       json.RawMessage(`{"answer":"original"}`),
		}
		registry := hook.NewRegistry()
		registry.OnToolExecuteAfter(func(event *hook.ToolExecuteAfter) {
			event.Result.Content = nil
			event.Result.Output = map[string]any{"answer": "structured"}
		})
		runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}, Tools: []tool.Tool{toolImpl}, Hooks: registry})
		result, failure := runtime.Execute(context.Background(), env, tool.Call{
			ID: "call_1", Name: "echo", Input: json.RawMessage(`{"text":"hi"}`),
		})
		if failure != nil {
			t.Fatalf("echo failed: %+v", failure)
		}
		if got := resultText(t, result); got != `{"answer":"structured"}` {
			t.Errorf("result content = %q, want the lowered output JSON", got)
		}
	})
}

// TestToolExecuteAfterCoversUnknownTool proves execute.after observes the
// unknown-tool failure after execute.before and can rewrite it.
func TestToolExecuteAfterCoversUnknownTool(t *testing.T) {
	t.Parallel()

	env, _ := newEnv(t)
	registry := hook.NewRegistry()
	calls := 0
	var seen hook.ToolExecuteAfter
	registry.OnToolExecuteAfter(func(event *hook.ToolExecuteAfter) {
		calls++
		seen = *event
		seen.Error = &hook.ToolError{Message: event.Error.Message}
		event.Error.Message = "hooked unknown tool"
	})
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}, Hooks: registry})
	_, failure := runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_1", Name: "does_not_exist", Input: json.RawMessage(`{}`),
	})
	if failure == nil || failure.Type != "unknown_tool" {
		t.Fatalf("failure = %+v, want unknown_tool", failure)
	}
	if calls != 1 {
		t.Fatalf("after hook calls = %d, want 1", calls)
	}
	if seen.Status != hook.ToolStatusError || seen.Error == nil || seen.Error.Message == "" {
		t.Errorf("after event = %+v, want the unknown-tool error", seen)
	}
	if failure.Message != "hooked unknown tool" {
		t.Errorf("failure message = %q, want the after hook rewrite", failure.Message)
	}
}

// TestToolHooksStayOffWithoutRegistrations protects the hook-free path: a
// runtime with a registry and no tool hook leaves the result untouched.
func TestToolHooksStayOffWithoutRegistrations(t *testing.T) {
	t.Parallel()

	env, root := newEnv(t)
	writeFile(t, root, "plain.txt", "plain\n")
	registry := hook.NewRegistry()
	registry.OnSessionPrompt(func(*hook.SessionPrompt) {})
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}, Hooks: registry})
	result, failure := runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_1", Name: "read", Input: json.RawMessage(`{"path":"plain.txt"}`),
	})
	if failure != nil {
		t.Fatalf("read failed: %+v", failure)
	}
	if !strings.Contains(resultText(t, result), "plain") {
		t.Errorf("read content = %q, want the original file", resultText(t, result))
	}
}
