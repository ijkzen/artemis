package mcp_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/mcp"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/tool"
)

// fakeCaller records calls and returns a canned result.
type fakeCaller struct {
	tools   []mcp.Tool
	result  *mcp.ToolResult
	err     error
	changed map[string]bool
	called  []string
}

func (f *fakeCaller) CallTool(_ context.Context, _, server, name string, arguments []byte) (*mcp.ToolResult, error) {
	f.called = append(f.called, server+"/"+name+" "+string(arguments))
	return f.result, f.err
}

func (f *fakeCaller) DefinitionChanged(_, server, name string) bool {
	return f.changed[server+"/"+name]
}

func (f *fakeCaller) Tools(workspaceID string) []mcp.CallableTool {
	out := make([]mcp.CallableTool, 0, len(f.tools))
	for _, item := range f.tools {
		out = append(out, mcp.CallableTool{
			Server: "docs", Tool: item,
			Changed: f.changed["docs/"+item.Name],
		})
	}
	return out
}

func testTool() mcp.Tool {
	schema := []byte(`{"type":"object","properties":{"text":{"type":"string"}}}`)
	return mcp.Tool{
		Name:           "search",
		ModelName:      "docs_search",
		Description:    "Search the documentation",
		InputSchema:    schema,
		DefinitionHash: mcp.DefinitionHash("docs_search", "Search the documentation", schema),
	}
}

func TestToolAdapterExposesTheModelVisibleNameAndAsksByDefault(t *testing.T) {
	t.Parallel()

	caller := &fakeCaller{
		tools:  []mcp.Tool{testTool()},
		result: &mcp.ToolResult{Content: []mcp.Content{{Type: "text", Text: "found it"}}},
	}
	adapter := mcp.NewToolAdapter("ws_1", caller, "docs", testTool())
	if adapter.Name() != "docs_search" {
		t.Errorf("Name() = %q, want docs_search", adapter.Name())
	}
	if adapter.Description() != "Search the documentation" {
		t.Errorf("Description() = %q", adapter.Description())
	}
	if string(adapter.InputSchema()) != `{"type":"object","properties":{"text":{"type":"string"}}}` {
		t.Errorf("InputSchema() = %s", adapter.InputSchema())
	}

	plan, err := adapter.Prepare(json.RawMessage(`{"text":"x"}`), &tool.Env{SessionID: "ses_1", WorkspaceID: "ws_1"})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if len(plan.Checks) != 1 {
		t.Fatalf("checks = %+v", plan.Checks)
	}
	check := plan.Checks[0]
	if check.Action != "docs_search" || check.Resource != "*" {
		t.Errorf("check = %+v, want the model name and *", check)
	}
	if !check.AskByDefault {
		t.Error("an MCP call does not ask by default")
	}
	if check.ReasonHint != permission.ReasonMCPTool {
		t.Errorf("reason hint = %q, want mcp_tool", check.ReasonHint)
	}
	if len(check.SavedPatterns) != 1 || check.SavedPatterns[0] != "*" {
		t.Errorf("saved patterns = %+v, want *", check.SavedPatterns)
	}
	if plan.Required {
		t.Error("an unchanged tool is required")
	}
	result, err := plan.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(result.Content) != 1 || result.Content[0].Text != "found it" {
		t.Fatalf("content = %+v", result.Content)
	}
	if len(caller.called) != 1 || !strings.Contains(caller.called[0], "docs/search") {
		t.Errorf("called = %+v", caller.called)
	}
}

func TestChangedDefinitionBypassesSavedApprovalButStaysApprovable(t *testing.T) {
	t.Parallel()

	caller := &fakeCaller{
		tools:   []mcp.Tool{testTool()},
		changed: map[string]bool{"docs/search": true},
		result:  &mcp.ToolResult{Content: []mcp.Content{{Type: "text", Text: "ok"}}},
	}
	adapter := mcp.NewToolAdapter("ws_1", caller, "docs", testTool())
	plan, err := adapter.Prepare(json.RawMessage(`{}`), &tool.Env{SessionID: "ses_1", WorkspaceID: "ws_1"})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	// The ask must stay answerable with "always": a required ask refuses it,
	// which would leave a changed tool permanently unapprovable.
	if plan.Required {
		t.Error("a changed definition is marked required, which forbids always")
	}
	check := plan.Checks[0]
	if !check.IgnoreSaved {
		t.Error("a changed definition does not bypass the saved approval")
	}
	if len(check.SavedPatterns) != 1 || check.SavedPatterns[0] != "*" {
		t.Errorf("saved patterns = %+v, want a per-tool always pattern", check.SavedPatterns)
	}
	if check.ReasonHint != permission.ReasonMCPChanged {
		t.Errorf("reason hint = %q, want mcp_changed", check.ReasonHint)
	}
	if plan.Message == "" {
		t.Error("no changed-definition banner")
	}
}

func TestToolAdapterReportsAToolFailureAsModelContent(t *testing.T) {
	t.Parallel()

	caller := &fakeCaller{
		tools:  []mcp.Tool{testTool()},
		result: &mcp.ToolResult{IsError: true, Content: []mcp.Content{{Type: "text", Text: "bad input"}}},
	}
	adapter := mcp.NewToolAdapter("ws_1", caller, "docs", testTool())
	plan, err := adapter.Prepare(json.RawMessage(`{}`), &tool.Env{SessionID: "ses_1", WorkspaceID: "ws_1"})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	result, err := plan.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(result.Content) != 1 || result.Content[0].Text != "bad input" {
		t.Errorf("content = %+v", result.Content)
	}
	metadata := string(result.Metadata)
	if !strings.Contains(metadata, `"isError":true`) {
		t.Errorf("metadata = %s, want isError", metadata)
	}
}

func TestToolAdapterRejectsMalformedArguments(t *testing.T) {
	t.Parallel()

	adapter := mcp.NewToolAdapter("ws_1", &fakeCaller{tools: []mcp.Tool{testTool()}}, "docs", testTool())
	if _, err := adapter.Prepare(json.RawMessage(`{"text":`), &tool.Env{}); err == nil {
		t.Fatal("Prepare accepted malformed JSON")
	}
}

func TestResourceToolsListAndReadWithPerServerPermission(t *testing.T) {
	t.Parallel()

	list := mcp.NewListResourcesTool("ws_1", &resourceCaller{
		resources: map[string][]mcp.Resource{
			"docs": {{URI: "test://doc", Name: "doc"}},
		},
		ready: []string{"docs"},
	})
	if list.Name() != permission.ActionMCPListResources {
		t.Errorf("list name = %q", list.Name())
	}
	plan, err := list.Prepare(json.RawMessage(`{}`), &tool.Env{WorkspaceID: "ws_1"})
	if err != nil {
		t.Fatalf("list Prepare: %v", err)
	}
	if len(plan.Checks) != 1 || plan.Checks[0].Action != permission.ActionMCPListResources ||
		plan.Checks[0].Resource != "docs" || !plan.Checks[0].AskByDefault {
		t.Fatalf("list checks = %+v", plan.Checks)
	}
	result, err := plan.Run(context.Background())
	if err != nil {
		t.Fatalf("list Run: %v", err)
	}
	if !strings.Contains(result.Content[0].Text, "test://doc") {
		t.Errorf("list content = %+v", result.Content)
	}

	read := mcp.NewReadResourceTool("ws_1", &resourceCaller{
		resources: map[string][]mcp.Resource{"docs": {{URI: "test://doc", Name: "doc"}}},
		ready:     []string{"docs"},
		contents:  []mcp.Content{{Type: "text", Text: "body"}},
	})
	if read.Name() != permission.ActionMCPReadResource {
		t.Errorf("read name = %q", read.Name())
	}
	plan, err = read.Prepare(json.RawMessage(`{"server":"docs","uri":"test://doc"}`), &tool.Env{WorkspaceID: "ws_1"})
	if err != nil {
		t.Fatalf("read Prepare: %v", err)
	}
	if len(plan.Checks) != 1 || plan.Checks[0].Action != permission.ActionMCPReadResource {
		t.Fatalf("read checks = %+v", plan.Checks)
	}
	if plan.Checks[0].Resource != "docs:test://doc" {
		t.Errorf("read resource = %q, want <server>:<uri>", plan.Checks[0].Resource)
	}
	if len(plan.Checks[0].SavedPatterns) != 1 || plan.Checks[0].SavedPatterns[0] != "docs:*" {
		t.Errorf("saved patterns = %+v, want docs:*", plan.Checks[0].SavedPatterns)
	}
	result, err = plan.Run(context.Background())
	if err != nil {
		t.Fatalf("read Run: %v", err)
	}
	if !strings.Contains(result.Content[0].Text, "body") {
		t.Errorf("read content = %+v", result.Content)
	}
}

// TestResourceReadTextIsCappedInTotal pins the same total budget the tool
// results carry: a read split over many text parts shows the model at most
// MaxToolTextBytes, ending in the truncation marker.
func TestResourceReadTextIsCappedInTotal(t *testing.T) {
	t.Parallel()

	part := strings.Repeat("x", 30<<10)
	read := mcp.NewReadResourceTool("ws_1", &resourceCaller{
		resources: map[string][]mcp.Resource{"docs": {{URI: "test://doc", Name: "doc"}}},
		ready:     []string{"docs"},
		contents: []mcp.Content{
			{Type: "text", Text: part},
			{Type: "text", Text: part},
			{Type: "text", Text: part},
		},
	})
	plan, err := read.Prepare(json.RawMessage(`{"server":"docs","uri":"test://doc"}`), &tool.Env{WorkspaceID: "ws_1"})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	result, err := plan.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(result.Content) != 1 {
		t.Fatalf("content = %+v, want one text part", result.Content)
	}
	text := result.Content[0].Text
	if want := mcp.MaxToolTextBytes + len("\n[truncated]"); len(text) != want {
		t.Errorf("read text = %d bytes, want exactly %d", len(text), want)
	}
	if !strings.HasPrefix(text, part) {
		t.Error("the cap did not keep the first part's content")
	}
	if !strings.HasSuffix(text, "[truncated]") {
		t.Error("read text does not end in the truncation marker")
	}
}

// resourceCaller is the resource half of a manager.
type resourceCaller struct {
	resources map[string][]mcp.Resource
	templates map[string][]mcp.ResourceTemplate
	errs      map[string]error
	ready     []string
	contents  []mcp.Content
}

func (r *resourceCaller) ReadyServers(string) []string { return r.ready }

func (r *resourceCaller) Resources(_ context.Context, _ string, server string) (mcp.ResourceCatalog, error) {
	if err := r.errs[server]; err != nil {
		return mcp.ResourceCatalog{}, err
	}
	catalog := mcp.ResourceCatalog{Resources: []mcp.CatalogResource{}, Templates: []mcp.CatalogTemplate{}}
	for _, item := range r.resources[server] {
		catalog.Resources = append(catalog.Resources, mcp.CatalogResource{
			Server: server, URI: item.URI, Name: item.Name, Description: item.Description, MIMEType: item.MIMEType,
		})
	}
	for _, item := range r.templates[server] {
		catalog.Templates = append(catalog.Templates, mcp.CatalogTemplate{
			Server: server, URITemplate: item.URITemplate, Name: item.Name, Description: item.Description, MIMEType: item.MIMEType,
		})
	}
	return catalog, nil
}

func (r *resourceCaller) ResourceCatalog(ctx context.Context, workspaceID string) mcp.ResourceCatalog {
	out := mcp.ResourceCatalog{Resources: []mcp.CatalogResource{}, Templates: []mcp.CatalogTemplate{}}
	for _, server := range r.ready {
		part, err := r.Resources(ctx, workspaceID, server)
		if err != nil {
			continue
		}
		out.Resources = append(out.Resources, part.Resources...)
		out.Templates = append(out.Templates, part.Templates...)
	}
	return out
}

func (r *resourceCaller) ReadResource(_ context.Context, _, server, uri string) ([]mcp.Content, error) {
	return r.contents, nil
}
