package tool_test

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/tool"
)

// mcpTool is a minimal dynamic tool.
type mcpTool struct {
	name   string
	schema string
}

func (m mcpTool) Name() string                 { return m.name }
func (m mcpTool) Description() string          { return "dynamic " + m.name }
func (m mcpTool) InputSchema() json.RawMessage { return json.RawMessage(m.schema) }
func (m mcpTool) Prepare(input json.RawMessage, env *tool.Env) (*tool.Plan, error) {
	return &tool.Plan{
		Checks: nil,
		Run: func(context.Context) (*tool.Result, error) {
			return &tool.Result{}, nil
		},
	}, nil
}

// dynamicTools returns one workspace's MCP tool set.
type dynamicTools struct {
	tools map[string][]tool.Tool
}

func (d *dynamicTools) Tools(workspaceID string) []tool.Tool { return d.tools[workspaceID] }

func TestDynamicToolsAppearPerWorkspaceAndFailClosedWhenAbsent(t *testing.T) {
	t.Parallel()

	dynamic := &dynamicTools{tools: map[string][]tool.Tool{
		"ws_1": {mcpTool{name: "docs_search", schema: `{"type":"object"}`}},
	}}
	runtime := tool.NewRuntime(tool.Options{Gate: &fakeGate{}, Dynamic: dynamic})

	definitions := runtime.DefinitionsFor("ws_1")
	var names []string
	for _, definition := range definitions {
		names = append(names, definition.Name)
	}
	sort.Strings(names)
	if !contains(names, "docs_search") {
		t.Fatalf("definitions = %+v, want the dynamic tool", names)
	}
	if !contains(names, "read") {
		t.Errorf("definitions = %+v, want the built-ins too", names)
	}
	if len(runtime.DefinitionsFor("ws_2")) != len(runtime.Definitions()) {
		t.Errorf("workspace ws_2 saw another workspace's dynamic tools")
	}

	env, _ := newEnv(t)
	// A dynamic tool runs through the same path as a built-in.
	if _, failure := runtime.Execute(context.Background(), env, tool.Call{
		ID: "call_1", Name: "docs_search", Input: json.RawMessage(`{}`),
	}); failure != nil {
		t.Fatalf("Execute dynamic tool: %v", failure)
	}
	// A tool absent from this workspace's set is unknown.
	other := &tool.Env{SessionID: "ses_2", WorkspaceID: "ws_2"}
	if _, failure := runtime.Execute(context.Background(), other, tool.Call{
		ID: "call_2", Name: "docs_search", Input: json.RawMessage(`{}`),
	}); failure == nil || failure.Type != "unknown_tool" {
		t.Fatalf("Execute on ws_2 = %+v, want unknown_tool", failure)
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

var _ = errors.Is
var _ = strings.Contains
