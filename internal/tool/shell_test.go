package tool_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/tool"
)

func TestShellInputValidation(t *testing.T) {
	env, _ := newEnv(t)
	gate := &fakeGate{}
	rt := tool.NewRuntime(tool.Options{Gate: gate})

	tests := []struct {
		name     string
		input    string
		failType string
	}{
		{"missing command", `{}`, "invalid_tool_input"},
		{"empty command", `{"command":""}`, "invalid_tool_input"},
		{"unknown field", `{"command":"ls","env":{"A":"B"}}`, "invalid_tool_input"},
		{"trailing data", `{"command":"ls"}{}`, "invalid_tool_input"},
		{"negative timeout", `{"command":"ls","timeout":-1}`, "invalid_tool_input"},
		{"timeout over max", `{"command":"ls","timeout":600001}`, "timeout_exceeds_max"},
		{"background", `{"command":"ls","background":true}`, "background_unsupported"},
		{"nul command", `{"command":"ls\u0000"}`, "invalid_tool_input"},
		{"long command", fmt.Sprintf(`{"command":%q}`, strings.Repeat("a", 65537)), "content_too_large"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, failure := executeTool(t, rt, env, "shell", tc.input)
			if failure == nil {
				t.Fatalf("%s succeeded", tc.name)
			}
			if failure.Type != tc.failType {
				t.Fatalf("failure type = %q, want %q (%s)", failure.Type, tc.failType, failure.Message)
			}
		})
	}
	if len(gate.requests) != 0 {
		t.Fatalf("invalid input reached the permission gate: %+v", gate.requests)
	}
}

func TestShellIsAdvertised(t *testing.T) {
	rt := tool.NewRuntime(tool.Options{Gate: &fakeGate{}})
	var names []string
	for _, definition := range rt.Definitions() {
		names = append(names, definition.Name)
	}
	found := false
	for _, name := range names {
		if name == "shell" {
			found = true
		}
	}
	if !found {
		t.Fatalf("definitions = %q, want shell", names)
	}
	for _, definition := range rt.Definitions() {
		if definition.Name != "shell" {
			continue
		}
		var schema map[string]any
		if err := json.Unmarshal(definition.InputSchema, &schema); err != nil {
			t.Fatalf("shell schema is not valid JSON: %v", err)
		}
		if schema["additionalProperties"] != false {
			t.Fatal("shell schema allows additional properties")
		}
	}
}
