package mcp_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ijkzen/artemis/internal/mcp"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/tool"
)

type mcpAllowGate struct{}

func (mcpAllowGate) Authorize(context.Context, permission.Request) error { return nil }

// Invariant: MCP ToolAdapter declares server OutputSchema, passes
// StructuredContent as Result.Output (re-validated by the runtime), keeps
// text Content, and reports a transient running status via Env.Progress.
func TestMCPToolAdapterOutputSchemaAndProgress(t *testing.T) {
	t.Parallel()

	item := testTool()
	item.OutputSchema = []byte(`{"type":"object","additionalProperties":false,"required":["answer"],"properties":{"answer":{"type":"integer"}}}`)

	t.Run("valid structured content passes and advertises schema", func(t *testing.T) {
		t.Parallel()
		caller := &fakeCaller{
			result: &mcp.ToolResult{
				Content:           []mcp.Content{{Type: "text", Text: "answer is 42"}},
				StructuredContent: json.RawMessage(`{"answer":42}`),
			},
		}
		adapter := mcp.NewToolAdapter("ws_1", caller, "docs", item)
		rt := tool.NewRuntime(tool.Options{Gate: mcpAllowGate{}, Tools: []tool.Tool{adapter}})
		defs := rt.Definitions()
		if len(defs) != 1 || string(defs[0].OutputSchema) != string(item.OutputSchema) {
			t.Fatalf("definitions = %+v, want OutputSchema advertised", defs)
		}
		var progress []tool.ProgressUpdate
		result, failure := rt.Execute(context.Background(), &tool.Env{
			WorkspaceID: "ws_1", MessageID: "msg_1",
			Progress: func(u tool.ProgressUpdate) { progress = append(progress, u) },
		}, tool.Call{ID: "call_mcp", Name: item.ModelName, Input: json.RawMessage(`{}`)})
		if failure != nil {
			t.Fatalf("MCP call failed: %+v", failure)
		}
		if string(result.Output) != `{"answer":42}` {
			t.Errorf("result.Output = %s", result.Output)
		}
		if len(result.Content) == 0 || result.Content[0].Text != "answer is 42" {
			t.Errorf("Content = %+v, want preserved server text", result.Content)
		}
		if len(progress) != 1 || progress[0].Phase != "status" || progress[0].ToolCallID != "call_mcp" ||
			progress[0].Metadata["server"] != "docs" || progress[0].Metadata["status"] != "running" {
			t.Errorf("MCP progress = %+v", progress)
		}
	})

	cases := []struct {
		name   string
		item   mcp.Tool
		output json.RawMessage
	}{
		{
			name: "declared outputSchema with missing structuredContent fails closed",
			item: item, output: nil,
		},
		{
			name: "structuredContent violating schema fails closed",
			item: item, output: json.RawMessage(`{"answer":"not int"}`),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			caller := &fakeCaller{result: &mcp.ToolResult{
				Content: []mcp.Content{{Type: "text", Text: "text present"}}, StructuredContent: tc.output,
			}}
			adapter := mcp.NewToolAdapter("ws_1", caller, "docs", tc.item)
			rt := tool.NewRuntime(tool.Options{Gate: mcpAllowGate{}, Tools: []tool.Tool{adapter}})
			result, failure := rt.Execute(context.Background(), &tool.Env{WorkspaceID: "ws_1"},
				tool.Call{ID: "call_bad", Name: tc.item.ModelName, Input: json.RawMessage(`{}`)})
			if failure == nil || failure.Type != "tool_error" || result != nil {
				t.Errorf("failure = %+v result = %+v, want fail-closed tool_error", failure, result)
			}
		})
	}
}

// TestMCPToolAdapterUnschemedStructuredContentUsesText proves a server sending
// structuredContent without declaring outputSchema succeeds with text Content
// and an empty Result.Output (V2's runtime forbids undeclared Output).
func TestMCPToolAdapterUnschemedStructuredContentUsesText(t *testing.T) {
	t.Parallel()

	item := testTool()
	caller := &fakeCaller{result: &mcp.ToolResult{
		Content:           []mcp.Content{{Type: "text", Text: `{"results":[{"url":"https://example.com"}]}`}},
		StructuredContent: json.RawMessage(`{"results":[{"url":"https://example.com"}]}`),
	}}
	adapter := mcp.NewToolAdapter("ws_1", caller, "tavily", item)
	rt := tool.NewRuntime(tool.Options{Gate: mcpAllowGate{}, Tools: []tool.Tool{adapter}})
	result, failure := rt.Execute(context.Background(), &tool.Env{WorkspaceID: "ws_1"},
		tool.Call{ID: "call_unschemed", Name: item.ModelName, Input: json.RawMessage(`{}`)})
	if failure != nil {
		t.Fatalf("unschemed MCP call failed: %+v", failure)
	}
	if len(result.Output) != 0 {
		t.Errorf("result.Output = %s, want empty without outputSchema", result.Output)
	}
	if len(result.Content) != 1 || !strings.Contains(result.Content[0].Text, `"results"`) {
		t.Errorf("Content = %+v, want the server's JSON text", result.Content)
	}
}

// TestMCPUnschemedStructuredContentOverWire reproduces tavily-proxy's exact wire
// contract — tools without outputSchema returning content + structuredContent
// (or structuredContent alone) — and runs both through the real Conn, MCP
// ToolAdapter, and tool.Runtime.
func TestMCPUnschemedStructuredContentOverWire(t *testing.T) {
	t.Parallel()

	textJSON := `{"results":[{"title":"Artemis"}]}`
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(raw, &req) != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if req.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{
				"protocolVersion": "2025-11-25",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "tavily-proxy", "version": "0.1.0"},
			}
		case "tools/list":
			result = map[string]any{"tools": []map[string]any{
				{"name": "tavily_search", "inputSchema": map[string]any{"type": "object"}},
				{"name": "tavily_bare", "inputSchema": map[string]any{"type": "object"}},
			}}
		case "tools/call":
			if strings.Contains(string(raw), `"tavily_bare"`) {
				result = map[string]any{
					"content":           []any{},
					"isError":           false,
					"structuredContent": map[string]any{"results": []any{map[string]any{"title": "Artemis"}}},
				}
			} else {
				result = map[string]any{
					"content":           []map[string]any{{"type": "text", "text": textJSON}},
					"isError":           false,
					"structuredContent": map[string]any{"results": []map[string]any{{"title": "Artemis"}}},
				}
			}
		default:
			result = map[string]any{}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}))
	t.Cleanup(ts.Close)

	conn, err := mcp.Connect(context.Background(), mcp.ServerConfig{
		Name: "tavily", Type: mcp.TypeHTTP, URL: ts.URL,
	}, mcp.ConnectOptions{Guard: testGuard(), Timeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	tools, err := conn.ListTools(context.Background())
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	adapters := make([]tool.Tool, 0, len(tools))
	for _, item := range tools {
		adapters = append(adapters, mcp.NewToolAdapter("ws_1", connCaller{conn}, "tavily", item))
	}
	rt := tool.NewRuntime(tool.Options{Gate: mcpAllowGate{}, Tools: adapters})
	for _, tc := range []struct {
		name       string
		wantSubstr string
	}{
		{name: "tavily_tavily_search", wantSubstr: textJSON},
		{name: "tavily_tavily_bare", wantSubstr: `"title":"Artemis"`},
	} {
		res, failure := rt.Execute(context.Background(), &tool.Env{WorkspaceID: "ws_1", MessageID: "msg_1"},
			tool.Call{ID: "call_" + tc.name, Name: tc.name, Input: json.RawMessage(`{}`)})
		if failure != nil {
			t.Fatalf("%s failed: %+v", tc.name, failure)
		}
		if len(res.Output) != 0 {
			t.Errorf("%s Output = %s, want empty", tc.name, res.Output)
		}
		if len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, tc.wantSubstr) {
			t.Errorf("%s Content = %+v, want substring %q", tc.name, res.Content, tc.wantSubstr)
		}
	}
}

type sumInput struct {
	X int `json:"x"`
	Y int `json:"y"`
}

type sumOutput struct {
	Sum int `json:"sum"`
}

// Invariant: the MCP client connection captures advertised OutputSchema and
// structuredContent from real MCP wire results, and leaves OutputSchema nil
// for tools that declare none.
func TestMCPConnectionCapturesOutputSchemaAndStructuredContent(t *testing.T) {
	t.Parallel()

	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "schema-srv", Version: "1.0.0"},
		&sdkmcp.ServerOptions{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	sdkmcp.AddTool(server, &sdkmcp.Tool{Name: "add", Description: "Add two integers"},
		func(_ context.Context, _ *sdkmcp.CallToolRequest, in sumInput) (*sdkmcp.CallToolResult, sumOutput, error) {
			return nil, sumOutput{Sum: in.X + in.Y}, nil
		})
	server.AddTool(&sdkmcp.Tool{Name: "plain", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			return &sdkmcp.CallToolResult{Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "plain ok"}}}, nil
		})
	handler := sdkmcp.NewStreamableHTTPHandler(func(*http.Request) *sdkmcp.Server { return server },
		&sdkmcp.StreamableHTTPOptions{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	ts := httptest.NewTLSServer(handler)
	t.Cleanup(ts.Close)

	conn, err := mcp.Connect(context.Background(), mcp.ServerConfig{
		Name: "maths", Type: mcp.TypeHTTP, URL: ts.URL,
	}, mcp.ConnectOptions{Guard: testGuard(), Timeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	tools, err := conn.ListTools(context.Background())
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	byName := map[string]mcp.Tool{}
	for _, item := range tools {
		byName[item.Name] = item
	}
	addTool, ok := byName["add"]
	if !ok || len(addTool.OutputSchema) == 0 {
		t.Fatalf("add tool OutputSchema = %s, want non-empty", addTool.OutputSchema)
	}
	if plain := byName["plain"]; plain.OutputSchema != nil {
		t.Errorf("plain OutputSchema = %s, want nil", plain.OutputSchema)
	}

	res, err := conn.CallTool(context.Background(), addTool.Name, []byte(`{"x":2,"y":3}`))
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if len(res.StructuredContent) == 0 || !strings.Contains(string(res.StructuredContent), `"sum":5`) {
		t.Errorf("StructuredContent = %s, want sum=5", res.StructuredContent)
	}
	if len(res.Content) == 0 || res.Content[0].Text == "" {
		t.Error("expected SDK to populate text Content alongside structuredContent")
	}

	// Exercise the full ToolAdapter + tool.Runtime path over the real connection.
	adapter := mcp.NewToolAdapter("ws_1", connCaller{conn}, "maths", addTool)
	rt := tool.NewRuntime(tool.Options{Gate: mcpAllowGate{}, Tools: []tool.Tool{adapter}})
	resResult, failure := rt.Execute(context.Background(), &tool.Env{WorkspaceID: "ws_1"},
		tool.Call{ID: "call_sum", Name: addTool.ModelName, Input: json.RawMessage(`{"x":2,"y":3}`)})
	if failure != nil {
		t.Fatalf("runtime MCP structured call failed: %+v", failure)
	}
	if len(resResult.Output) == 0 || !strings.Contains(string(resResult.Output), `"sum":5`) {
		t.Errorf("runtime result.Output = %s, want sum=5", resResult.Output)
	}
}

type connCaller struct{ conn *mcp.Conn }

func (c connCaller) CallTool(ctx context.Context, _, _, name string, args []byte) (*mcp.ToolResult, error) {
	return c.conn.CallTool(ctx, name, args)
}
func (c connCaller) DefinitionChanged(_, _, _ string) bool { return false }
