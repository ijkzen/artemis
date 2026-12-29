package mcp_test

import (
	"context"
	"encoding/json"
	"testing"

	mcppkg "github.com/ijkzen/artemis/internal/mcp"
	"github.com/ijkzen/artemis/internal/tool"
)

type safetyCaller struct{}

func (safetyCaller) CallTool(context.Context, string, string, string, []byte) (*mcppkg.ToolResult, error) {
	return nil, nil
}
func (safetyCaller) DefinitionChanged(string, string, string) bool { return false }

// Invariant: MCP concurrency metadata follows ZCode mcp/index.ts exactly
// (concurrentSafe = readOnlyHint || idempotentHint, destructive = destructiveHint
// === true vetoing parallel), while permission AskByDefault is NEVER weakened
// by any hint (untrusted hints classify concurrency only, never authorization).
func TestMCPToolSafetyHintsNeverAuthorizeAndMatchZCodeRule(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		tool mcppkg.Tool
		want bool
	}{
		{"readOnlyHint true -> parallel", mcppkg.Tool{Name: "a", ModelName: "srv_a", InputSchema: []byte(`{}`), ReadOnly: true}, true},
		{"idempotentHint true only -> parallel", mcppkg.Tool{Name: "b", ModelName: "srv_b", InputSchema: []byte(`{}`), Idempotent: true}, true},
		{"neither hint -> serial barrier", mcppkg.Tool{Name: "c", ModelName: "srv_c", InputSchema: []byte(`{}`)}, false},
		{"destructiveHint vetoes even readOnly+idempotent", mcppkg.Tool{Name: "d", ModelName: "srv_d", InputSchema: []byte(`{}`), ReadOnly: true, Idempotent: true, Destructive: true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			adapter := mcppkg.NewToolAdapter("ws", safetyCaller{}, "srv", tc.tool)
			got := adapter.ToolSafety().ParallelSafe()
			if got != tc.want {
				t.Errorf("ParallelSafe = %v, want %v", got, tc.want)
			}
			// Permission must remain AskByDefault regardless of concurrency hint.
			plan, err := adapter.Prepare(json.RawMessage(`{}`), &tool.Env{WorkspaceID: "ws"})
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			if len(plan.Checks) != 1 || !plan.Checks[0].AskByDefault {
				t.Fatalf("MCP Prepare permission weakened by hint: %+v (AskByDefault must stay true)", plan.Checks)
			}
		})
	}

	for _, rt := range []tool.Tool{
		mcppkg.NewListResourcesTool("ws", nil),
		mcppkg.NewReadResourceTool("ws", nil),
	} {
		sp, ok := rt.(tool.SafetyProvider)
		if !ok || !sp.ToolSafety().ParallelSafe() {
			t.Errorf("MCP resource tool %s should be parallel-safe read-only", rt.Name())
		}
	}
}
