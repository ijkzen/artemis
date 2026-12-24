package tool_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

type schemaTool struct {
	name         string
	inputSchema  string
	outputSchema json.RawMessage
	run          func(ctx context.Context, input json.RawMessage) (*tool.Result, error)
}

func (t *schemaTool) Name() string { return t.name }
func (t *schemaTool) Description() string {
	return "schema test tool " + t.name
}
func (t *schemaTool) InputSchema() json.RawMessage {
	if t.inputSchema == "" {
		return json.RawMessage(`{"type":"object"}`)
	}
	return json.RawMessage(t.inputSchema)
}
func (t *schemaTool) OutputSchema() json.RawMessage { return t.outputSchema }
func (t *schemaTool) Prepare(input json.RawMessage, _ *tool.Env) (*tool.Plan, error) {
	return &tool.Plan{Run: func(ctx context.Context) (*tool.Result, error) {
		return t.run(ctx, input)
	}}, nil
}

type schemaGate struct{}

func (schemaGate) Authorize(context.Context, permission.Request) error { return nil }

var objectOutputSchema = json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "required": ["count", "label"],
  "properties": {
    "count": {"type": "integer", "minimum": 0},
    "label": {"type": "string", "minLength": 2}
  }
}`)

func runSchemaTool(t *testing.T, impl tool.Tool, hooks *hook.Registry, input string) (*tool.Result, *tool.Failure) {
	t.Helper()
	runtime := tool.NewRuntime(tool.Options{Gate: schemaGate{}, Tools: []tool.Tool{impl}, Hooks: hooks})
	return runtime.Execute(context.Background(), &tool.Env{SessionID: "ses_1", WorkspaceID: "ws_1", MessageID: "msg_1"},
		tool.Call{ID: "call_1", Name: impl.Name(), Input: json.RawMessage(input)})
}

// Invariant: a declared JSON Schema validates Output with a real validator;
// valid Output with empty Content normalizes to V2 text while non-empty
// Content is preserved verbatim.
func TestRuntimeOutputSchemaAcceptsValidOutput(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		schema      string
		output      string
		content     []protocol.ToolContentPart
		wantText    string
		preserveLen int
	}{
		{
			name:     "object without content normalizes to json text",
			schema:   string(objectOutputSchema),
			output:   `{ "count": 3, "label": "ab" }`,
			wantText: `{"count":3,"label":"ab"}`,
		},
		{
			name:        "existing content is preserved",
			schema:      string(objectOutputSchema),
			output:      `{"count":1,"label":"ok"}`,
			content:     []protocol.ToolContentPart{{Type: "text", Text: "human summary"}},
			wantText:    "human summary",
			preserveLen: 1,
		},
		{
			name:     "string output normalizes without json quotes",
			schema:   `{"type":"string","minLength":2}`,
			output:   `"hello"`,
			wantText: "hello",
		},
		{
			name:     "draft-07 schema with internal ref",
			schema:   `{"$schema":"http://json-schema.org/draft-07/schema#","type":"object","required":["n"],"properties":{"n":{"$ref":"#/definitions/pos"}},"definitions":{"pos":{"type":"integer","minimum":1}}}`,
			output:   `{"n":7}`,
			wantText: `{"n":7}`,
		},
		{
			name:     "draft-2020-12 schema with $defs ref",
			schema:   `{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object","required":["items"],"properties":{"items":{"type":"array","items":{"$ref":"#/$defs/tag"}}},"$defs":{"tag":{"type":"string","minLength":1}}}`,
			output:   `{"items":["a","b"]}`,
			wantText: `{"items":["a","b"]}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			impl := &schemaTool{
				name: "structured", outputSchema: json.RawMessage(tc.schema),
				run: func(context.Context, json.RawMessage) (*tool.Result, error) {
					return &tool.Result{Content: tc.content, Output: json.RawMessage(tc.output)}, nil
				},
			}
			result, failure := runSchemaTool(t, impl, nil, `{}`)
			if failure != nil {
				t.Fatalf("unexpected failure: %+v", failure)
			}
			if len(result.Content) != (tc.preserveLen) && tc.preserveLen != 0 {
				t.Fatalf("content = %+v", result.Content)
			}
			if len(result.Content) != 1 || result.Content[0].Text != tc.wantText {
				t.Errorf("content = %+v, want single text %q", result.Content, tc.wantText)
			}
			if strings.TrimSpace(string(result.Output)) == "" {
				t.Error("result.Output was dropped")
			}
		})
	}
}

// Invariant: declared-but-missing, undeclared-but-present, schema-invalid, and
// non-JSON Output all fail closed as model-facing tool errors, never panics.
func TestRuntimeOutputSchemaRejectsInvalidOutput(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		schema  string
		hasImpl bool
		output  json.RawMessage
	}{
		{
			name:   "declared output missing",
			schema: string(objectOutputSchema), hasImpl: true,
			output: nil,
		},
		{
			name:   "declared output empty bytes",
			schema: string(objectOutputSchema), hasImpl: true,
			output: json.RawMessage(`  `),
		},
		{
			name: "undeclared output returned", hasImpl: false,
			output: json.RawMessage(`{"unexpected":true}`),
		},
		{
			name: "wrong field type", schema: string(objectOutputSchema), hasImpl: true,
			output: json.RawMessage(`{"count":"three","label":"ab"}`),
		},
		{
			name: "minimum violated", schema: string(objectOutputSchema), hasImpl: true,
			output: json.RawMessage(`{"count":-1,"label":"ab"}`),
		},
		{
			name: "additionalProperties forbidden", schema: string(objectOutputSchema), hasImpl: true,
			output: json.RawMessage(`{"count":1,"label":"ab","extra":1}`),
		},
		{
			name: "required property missing", schema: string(objectOutputSchema), hasImpl: true,
			output: json.RawMessage(`{"count":1}`),
		},
		{
			name: "non-JSON output bytes", schema: string(objectOutputSchema), hasImpl: true,
			output: json.RawMessage(`{not json`),
		},
		{
			name: "malformed output schema fails closed", schema: `{"type": 42}`, hasImpl: true,
			output: json.RawMessage(`{"count":1}`),
		},
		{
			name: "unresolvable remote ref fails closed", schema: `{"$ref":"https://example.com/nonexistent.json"}`, hasImpl: true,
			output: json.RawMessage(`{"count":1}`),
		},
		{
			name: "unsupported draft version fails closed", schema: `{"$schema":"http://json-schema.org/draft-04/schema#","type":"object"}`, hasImpl: true,
			output: json.RawMessage(`{"count":1}`),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var impl tool.Tool
			if tc.hasImpl {
				impl = &schemaTool{
					name: "structured", outputSchema: json.RawMessage(tc.schema),
					run: func(context.Context, json.RawMessage) (*tool.Result, error) {
						return &tool.Result{Output: tc.output}, nil
					},
				}
			} else {
				impl = &undeclaredOutputTool{output: tc.output}
			}
			result, failure := runSchemaTool(t, impl, nil, `{}`)
			if failure == nil || result != nil {
				t.Fatalf("expected fail-closed failure, got result=%+v failure=%+v", result, failure)
			}
			if failure.Type != "tool_error" || failure.Message == "" {
				t.Errorf("failure = %+v, want model-facing tool_error with message", failure)
			}
			if len(failure.Content) == 0 || failure.Content[0].Text != failure.Message {
				t.Errorf("failure content = %+v, want the error text", failure.Content)
			}
		})
	}
}

type plainTool struct{}

func (*plainTool) Name() string                 { return "plain" }
func (*plainTool) Description() string          { return "plain" }
func (*plainTool) InputSchema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (*plainTool) Prepare(json.RawMessage, *tool.Env) (*tool.Plan, error) {
	return &tool.Plan{Run: func(context.Context) (*tool.Result, error) {
		return &tool.Result{}, nil
	}}, nil
}

type undeclaredOutputTool struct {
	output json.RawMessage
}

func (*undeclaredOutputTool) Name() string        { return "undeclared" }
func (*undeclaredOutputTool) Description() string { return "undeclared" }
func (*undeclaredOutputTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object"}`)
}
func (t *undeclaredOutputTool) Prepare(json.RawMessage, *tool.Env) (*tool.Plan, error) {
	return &tool.Plan{Run: func(context.Context) (*tool.Result, error) {
		return &tool.Result{Output: t.output}, nil
	}}, nil
}

// Invariant: execute.before's post-rename tool schema governs validation and
// execute.after mutations to Output (replacement, in-place edit, clearing,
// or non-JSON values) are re-validated after the hook returns.
func TestRuntimeOutputSchemaEnforcedAcrossHooks(t *testing.T) {
	t.Parallel()

	impl := &schemaTool{
		name: "target", outputSchema: objectOutputSchema,
		run: func(context.Context, json.RawMessage) (*tool.Result, error) {
			return &tool.Result{
				Content: []protocol.ToolContentPart{{Type: "text", Text: "original"}},
				Output:  json.RawMessage(`{"count":2,"label":"ok"}`),
			}, nil
		},
	}
	other := &plainTool{}

	t.Run("before rename selects target output schema", func(t *testing.T) {
		t.Parallel()
		registry := hook.NewRegistry()
		registry.OnToolExecuteBefore(func(event *hook.ToolExecuteBefore) error {
			event.Tool = "target"
			return nil
		})
		// Renamed from plain (no schema) to target (declared schema): valid
		// target output passes under target's contract.
		runtime := tool.NewRuntime(tool.Options{Gate: schemaGate{}, Tools: []tool.Tool{impl, other}, Hooks: registry})
		result, failure := runtime.Execute(context.Background(), &tool.Env{}, tool.Call{
			ID: "call_1", Name: "plain", Input: json.RawMessage(`{}`),
		})
		if failure != nil || result == nil {
			t.Fatalf("result=%+v failure=%+v, want success under target schema", result, failure)
		}
	})

	t.Run("after sees tool output and valid replacement is re-normalized", func(t *testing.T) {
		t.Parallel()
		var sawOutput any
		registry := hook.NewRegistry()
		registry.OnToolExecuteAfter(func(event *hook.ToolExecuteAfter) {
			sawOutput = event.Result.Output
			event.Result.Output = map[string]any{"count": 9, "label": "hooked"}
			event.Result.Content = nil
		})
		result, failure := runSchemaTool(t, impl, registry, `{}`)
		if failure != nil {
			t.Fatalf("failure: %+v", failure)
		}
		if m, ok := sawOutput.(map[string]any); !ok || m["count"] != float64(2) {
			t.Errorf("hook saw output = %#v, want the tool's decoded Output", sawOutput)
		}
		if len(result.Content) != 1 || result.Content[0].Text != `{"count":9,"label":"hooked"}` {
			t.Errorf("content = %+v, want normalized hook output", result.Content)
		}
	})

	t.Run("after invalid replacement fails closed", func(t *testing.T) {
		t.Parallel()
		registry := hook.NewRegistry()
		registry.OnToolExecuteAfter(func(event *hook.ToolExecuteAfter) {
			event.Result.Output = map[string]any{"count": "not a number"}
		})
		_, failure := runSchemaTool(t, impl, registry, `{}`)
		if failure == nil || failure.Type != "tool_error" {
			t.Fatalf("failure = %+v, want tool_error after invalid hook output", failure)
		}
	})

	t.Run("after in-place map mutation is detected", func(t *testing.T) {
		t.Parallel()
		registry := hook.NewRegistry()
		registry.OnToolExecuteAfter(func(event *hook.ToolExecuteAfter) {
			event.Result.Output.(map[string]any)["label"] = "x"
		})
		_, failure := runSchemaTool(t, impl, registry, `{}`)
		if failure == nil || failure.Type != "tool_error" {
			t.Fatalf("failure = %+v, want in-place mutation to fail minLength", failure)
		}
	})

	t.Run("after clearing declared output fails closed", func(t *testing.T) {
		t.Parallel()
		registry := hook.NewRegistry()
		registry.OnToolExecuteAfter(func(event *hook.ToolExecuteAfter) {
			event.Result.Output = nil
		})
		_, failure := runSchemaTool(t, impl, registry, `{}`)
		if failure == nil || failure.Type != "tool_error" {
			t.Fatalf("failure = %+v, want tool_error for cleared output", failure)
		}
	})

	t.Run("after non-JSON output fails closed without panic", func(t *testing.T) {
		t.Parallel()
		registry := hook.NewRegistry()
		registry.OnToolExecuteAfter(func(event *hook.ToolExecuteAfter) {
			event.Result.Output = make(chan int)
		})
		_, failure := runSchemaTool(t, impl, registry, `{}`)
		if failure == nil || failure.Type != "tool_error" {
			t.Fatalf("failure = %+v, want tool_error for non-JSON hook output", failure)
		}
	})

	t.Run("hook injecting output without schema fails closed", func(t *testing.T) {
		t.Parallel()
		registry := hook.NewRegistry()
		registry.OnToolExecuteAfter(func(event *hook.ToolExecuteAfter) {
			event.Result.Output = map[string]any{"injected": true}
		})
		_, failure := runSchemaTool(t, other, registry, `{}`)
		if failure == nil || failure.Type != "tool_error" {
			t.Fatalf("failure = %+v, want undeclared hook output to fail closed", failure)
		}
	})

	t.Run("tool output schema failure reaches after hook as error", func(t *testing.T) {
		t.Parallel()
		badTool := &schemaTool{
			name: "badout", outputSchema: json.RawMessage(`{"type":"string"}`),
			run: func(context.Context, json.RawMessage) (*tool.Result, error) {
				return &tool.Result{Output: json.RawMessage(`{"not":"string"}`)}, nil
			},
		}
		seenStatus := ""
		registry := hook.NewRegistry()
		registry.OnToolExecuteAfter(func(event *hook.ToolExecuteAfter) {
			seenStatus = event.Status
		})
		_, failure := runSchemaTool(t, badTool, registry, `{}`)
		if failure == nil || failure.Type != "tool_error" || seenStatus != hook.ToolStatusError {
			t.Errorf("failure=%+v seenStatus=%q, want after hook to observe the validation error", failure, seenStatus)
		}
	})
}

// Invariant: static and dynamic tools advertise OutputSchema in their
// provider.ToolDefinition only when they declare a non-empty schema.
func TestToolDefinitionsAdvertiseDeclaredOutputSchema(t *testing.T) {
	t.Parallel()

	impl := &schemaTool{
		name: "static_out", outputSchema: objectOutputSchema,
		run: func(context.Context, json.RawMessage) (*tool.Result, error) { return &tool.Result{}, nil },
	}
	dynamicTool := &schemaTool{
		name: "dynamic_out", outputSchema: json.RawMessage(`{"type":"string"}`),
		run: func(context.Context, json.RawMessage) (*tool.Result, error) { return &tool.Result{}, nil },
	}
	runtime := tool.NewRuntime(tool.Options{
		Gate:    schemaGate{},
		Tools:   []tool.Tool{impl, &plainTool{}},
		Dynamic: dynamicMap{"ws_1": {dynamicTool}},
	})
	foundStatic := false
	for _, def := range runtime.Definitions() {
		if def.Name == "static_out" {
			foundStatic = true
			if string(def.OutputSchema) != string(objectOutputSchema) {
				t.Errorf("static OutputSchema = %s, want %s", def.OutputSchema, objectOutputSchema)
			}
		}
		if def.Name == "plain" && def.OutputSchema != nil {
			t.Errorf("plain OutputSchema = %s, want nil", def.OutputSchema)
		}
	}
	if !foundStatic {
		t.Fatal("static_out missing from Definitions")
	}
	foundDynamic := false
	for _, def := range runtime.DefinitionsFor("ws_1") {
		if def.Name == "dynamic_out" {
			foundDynamic = true
			if string(def.OutputSchema) != `{"type":"string"}` {
				t.Errorf("dynamic OutputSchema = %s", def.OutputSchema)
			}
		}
	}
	if !foundDynamic {
		t.Error("dynamic_out missing from DefinitionsFor")
	}
}

type dynamicMap map[string][]tool.Tool

func (d dynamicMap) Tools(workspaceID string) []tool.Tool { return d[workspaceID] }
