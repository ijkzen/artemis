package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	artemismcp "github.com/ijkzen/artemis/internal/mcp"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/tool"
	"github.com/ijkzen/artemis/protocol"
)

// TestListResourcesToolPerServerChecksAndValidation pins the per-server
// permission shape and strict optional-server input validation.
func TestListResourcesToolPerServerChecksAndValidation(t *testing.T) {
	t.Parallel()

	caller := &scriptedResourceCaller{
		ready: []string{"beta", "alpha"},
		catalogs: map[string]artemismcp.ResourceCatalog{
			"alpha": {Resources: []artemismcp.CatalogResource{{Server: "alpha", URI: "a://1", Name: "a"}}},
			"beta": {
				Resources: []artemismcp.CatalogResource{{Server: "beta", URI: "b://1", Name: "b"}},
				Templates: []artemismcp.CatalogTemplate{{Server: "beta", URITemplate: "b://{id}", Name: "b-tmpl"}},
			},
		},
	}
	list := artemismcp.NewListResourcesTool("ws_fallback", caller)
	if list.Name() != permission.ActionMCPListResources {
		t.Fatalf("name = %q", list.Name())
	}

	plan, err := list.Prepare(json.RawMessage(`{}`), &tool.Env{WorkspaceID: "ws_1"})
	if err != nil {
		t.Fatalf("Prepare all: %v", err)
	}
	if len(plan.Checks) != 2 || plan.Checks[0].Resource != "alpha" || plan.Checks[1].Resource != "beta" {
		t.Fatalf("checks = %+v, want one check per server sorted", plan.Checks)
	}
	for _, check := range plan.Checks {
		if check.Action != permission.ActionMCPListResources || !check.AskByDefault ||
			check.ReasonHint != permission.ReasonMCPTool ||
			len(check.SavedPatterns) != 1 || check.SavedPatterns[0] != check.Resource {
			t.Errorf("check = %+v, want mcp_list_resources ask-by-default with server saved pattern", check)
		}
	}
	res, runErr := plan.Run(context.Background())
	if runErr != nil {
		t.Fatalf("Run all: %v", runErr)
	}
	var catalog artemismcp.ResourceCatalog
	if err := json.Unmarshal(res.Metadata, &catalog); err != nil {
		t.Fatalf("metadata catalog: %v", err)
	}
	if len(catalog.Resources) != 2 || len(catalog.Templates) != 1 {
		t.Fatalf("catalog = %+v, want 2 resources and 1 template", catalog)
	}
	text := res.Content[0].Text
	for _, want := range []string{"<server name=\"alpha\">", "b://{id}", "b-tmpl", "mcp_read_resource"} {
		if !strings.Contains(text, want) {
			t.Errorf("list text %q lacks %q", text, want)
		}
	}

	single, err := list.Prepare(json.RawMessage(`{"server":"beta"}`), &tool.Env{WorkspaceID: "ws_1"})
	if err != nil {
		t.Fatalf("Prepare single: %v", err)
	}
	if len(single.Checks) != 1 || single.Checks[0].Resource != "beta" {
		t.Fatalf("single checks = %+v", single.Checks)
	}
	before := caller.callCount()
	singleRes, runErr := single.Run(context.Background())
	if runErr != nil {
		t.Fatalf("Run single: %v", runErr)
	}
	if caller.callCount() != before+1 || caller.lastCalled() != "beta" {
		t.Errorf("single server listing called servers %v", caller.calledServers())
	}
	var singleCatalog artemismcp.ResourceCatalog
	_ = json.Unmarshal(singleRes.Metadata, &singleCatalog)
	if len(singleCatalog.Resources) != 1 || singleCatalog.Resources[0].Server != "beta" {
		t.Errorf("single catalog = %+v, want only beta", singleCatalog)
	}

	for _, bad := range []string{`{"server":""}`, `{"server":"  "}`, `{"server":123}`, `{"extra":1}`, `[1]`, `{"server":"alpha"} x`} {
		if _, err := list.Prepare(json.RawMessage(bad), &tool.Env{WorkspaceID: "ws_1"}); err == nil {
			t.Errorf("Prepare accepted %s", bad)
		} else {
			var toolErr *tool.Error
			if !errors.As(err, &toolErr) || toolErr.Type != "invalid_tool_input" {
				t.Errorf("Prepare %s error = %v, want invalid_tool_input", bad, err)
			}
		}
	}
}

// TestListResourcesPerServerRulesDenyAndAllow proves permission rules are
// evaluated per server and a deny stops listing before any server is queried.
func TestListResourcesPerServerRulesDenyAndAllow(t *testing.T) {
	t.Parallel()

	caller := &scriptedResourceCaller{
		ready: []string{"alpha", "beta"},
		catalogs: map[string]artemismcp.ResourceCatalog{
			"alpha": {Resources: []artemismcp.CatalogResource{{Server: "alpha", URI: "a://doc"}}},
			"beta":  {Resources: []artemismcp.CatalogResource{{Server: "beta", URI: "b://doc"}}},
		},
	}
	rules := []permission.Rule{
		{Action: permission.ActionMCPListResources, Resource: "*", Effect: permission.Allow, Layer: permission.LayerGlobal},
		{Action: permission.ActionMCPListResources, Resource: "beta", Effect: permission.Deny, Layer: permission.LayerGlobal},
	}
	gate := permission.NewGate(permission.Options{
		Config: permission.Config{Global: rules}, Logger: quietLogger(),
		Publish: func(string, string, string, protocol.EventData) {},
	})
	rt := tool.NewRuntime(tool.Options{
		Gate: gate, Tools: []tool.Tool{artemismcp.NewListResourcesTool("ws_1", caller)},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, input := range []string{`{"server":"beta"}`, `{}`} {
		_, failure := rt.Execute(ctx, &tool.Env{SessionID: "ses_1", WorkspaceID: "ws_1"}, tool.Call{
			ID: "call_deny", Name: permission.ActionMCPListResources, Input: json.RawMessage(input),
		})
		if failure == nil || failure.Type != "permission_denied" {
			t.Fatalf("deny input %s failure = %+v, want permission_denied", input, failure)
		}
	}
	if caller.callCount() != 0 {
		t.Errorf("denied listing queried servers %v", caller.calledServers())
	}

	// Per-server allow without a prompt: only alpha is allowed, so alpha's
	// filter succeeds while an unfiltered call would still ask for beta.
	allowAlpha := permission.NewGate(permission.Options{
		Config: permission.Config{Global: []permission.Rule{
			{Action: permission.ActionMCPListResources, Resource: "alpha", Effect: permission.Allow, Layer: permission.LayerGlobal},
		}},
		Logger: quietLogger(),
		Publish: func(string, string, string, protocol.EventData) {
			t.Error("single-server allow for alpha produced an unexpected permission ask")
		},
	})
	rtAlpha := tool.NewRuntime(tool.Options{
		Gate: allowAlpha, Tools: []tool.Tool{artemismcp.NewListResourcesTool("ws_1", caller)},
	})
	res, failure := rtAlpha.Execute(ctx, &tool.Env{SessionID: "ses_1", WorkspaceID: "ws_1"}, tool.Call{
		ID: "call_alpha", Name: permission.ActionMCPListResources, Input: json.RawMessage(`{"server":"alpha"}`),
	})
	if failure != nil || !strings.Contains(res.Content[0].Text, "a://doc") {
		t.Fatalf("allowed alpha listing = res %+v failure %+v", res, failure)
	}
}

// TestListResourcesDisconnectAndNotReady covers servers that disconnect before
// or during discovery, including a closed manager.
func TestListResourcesDisconnectAndNotReady(t *testing.T) {
	t.Parallel()

	caller := &scriptedResourceCaller{
		ready: []string{"alpha"},
		errByServer: map[string]error{
			"alpha": fmt.Errorf("%w: alpha dropped", artemismcp.ErrNotConnected),
		},
	}
	gate := permission.NewGate(permission.Options{
		Config: permission.Config{Global: []permission.Rule{
			{Action: permission.ActionMCPListResources, Resource: "*", Effect: permission.Allow, Layer: permission.LayerGlobal},
		}},
		Logger: quietLogger(),
	})
	rt := tool.NewRuntime(tool.Options{
		Gate: gate, Tools: []tool.Tool{artemismcp.NewListResourcesTool("ws_1", caller)},
	})
	ctx := context.Background()
	_, failure := rt.Execute(ctx, &tool.Env{SessionID: "ses_1", WorkspaceID: "ws_1"}, tool.Call{
		ID: "call_disc", Name: permission.ActionMCPListResources, Input: json.RawMessage(`{"server":"alpha"}`),
	})
	if failure == nil || failure.Type != "mcp_server_not_ready" ||
		!strings.Contains(failure.Message, "is not connected or does not expose resources") {
		t.Fatalf("disconnected server failure = %+v, want model-facing mcp_server_not_ready", failure)
	}
}

type scriptedResourceCaller struct {
	mu          sync.Mutex
	ready       []string
	catalogs    map[string]artemismcp.ResourceCatalog
	errByServer map[string]error
	called      []string
}

func (s *scriptedResourceCaller) ReadyServers(string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]string(nil), s.ready...)
	return out
}

func (s *scriptedResourceCaller) Resources(_ context.Context, _ string, server string) (artemismcp.ResourceCatalog, error) {
	s.mu.Lock()
	s.called = append(s.called, server)
	s.mu.Unlock()
	if err := s.errByServer[server]; err != nil {
		return artemismcp.ResourceCatalog{}, err
	}
	return s.catalogs[server], nil
}

func (s *scriptedResourceCaller) ResourceCatalog(ctx context.Context, ws string) artemismcp.ResourceCatalog {
	out := artemismcp.ResourceCatalog{Resources: []artemismcp.CatalogResource{}, Templates: []artemismcp.CatalogTemplate{}}
	for _, server := range s.ReadyServers(ws) {
		part, err := s.Resources(ctx, ws, server)
		if err != nil {
			continue
		}
		out.Resources = append(out.Resources, part.Resources...)
		out.Templates = append(out.Templates, part.Templates...)
	}
	return out
}

func (s *scriptedResourceCaller) ReadResource(context.Context, string, string, string) ([]artemismcp.Content, error) {
	return nil, nil
}

func (s *scriptedResourceCaller) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.called)
}

func (s *scriptedResourceCaller) lastCalled() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.called) == 0 {
		return ""
	}
	return s.called[len(s.called)-1]
}

func (s *scriptedResourceCaller) calledServers() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.called...)
}

func discoveryHTTPServer(t *testing.T, docURI, tmplURI string) string {
	t.Helper()
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "disc-" + docURI, Version: "1.0.0"},
		&sdkmcp.ServerOptions{Logger: quietLogger()})
	server.AddResource(&sdkmcp.Resource{
		URI: docURI, Name: "doc", Description: "A concrete document", MIMEType: "text/plain",
	}, func(context.Context, *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
		return &sdkmcp.ReadResourceResult{Contents: []*sdkmcp.ResourceContents{{
			URI: docURI, MIMEType: "text/plain", Text: "body of " + docURI,
		}}}, nil
	})
	server.AddResourceTemplate(&sdkmcp.ResourceTemplate{
		URITemplate: tmplURI, Name: "item-by-id", Description: "Item template", MIMEType: "text/plain",
	}, func(_ context.Context, req *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
		return &sdkmcp.ReadResourceResult{Contents: []*sdkmcp.ResourceContents{{
			URI: req.Params.URI, MIMEType: "text/plain", Text: "expanded body for " + req.Params.URI,
		}}}, nil
	})
	handler := sdkmcp.NewStreamableHTTPHandler(func(*http.Request) *sdkmcp.Server { return server },
		&sdkmcp.StreamableHTTPOptions{Logger: quietLogger()})
	ts := httptest.NewTLSServer(handler)
	t.Cleanup(ts.Close)
	return ts.URL
}

// TestMCPDiscoveryWithManagerTemplatesAndRead exercises manager.ResourceCatalog
// and manager.Resources against live servers, and continues into mcp_read_resource.
func TestMCPDiscoveryWithManagerTemplatesAndRead(t *testing.T) {
	t.Parallel()

	store, workspace := managerStore(t)
	urlA := discoveryHTTPServer(t, "test://doc-a", "test://alpha-items/{id}")
	urlB := discoveryHTTPServer(t, "test://doc-b", "test://beta-items/{id}")
	manager := artemismcp.NewManager(artemismcp.ManagerOptions{
		Store: store, Logger: quietLogger(),
		ConnectOptions: artemismcp.ConnectOptions{Logger: quietLogger(), Guard: testGuard()},
	})
	t.Cleanup(manager.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := manager.Configure(ctx, workspace.ID, []artemismcp.ServerConfig{
		{Name: "beta", Type: artemismcp.TypeHTTP, URL: urlB},
		{Name: "alpha", Type: artemismcp.TypeHTTP, URL: urlA},
	}, nil); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if err := manager.ConnectAll(ctx); err != nil {
		t.Fatalf("ConnectAll: %v", err)
	}

	allCatalog := manager.ResourceCatalog(ctx, workspace.ID)
	if len(allCatalog.Resources) != 2 || len(allCatalog.Templates) != 2 {
		t.Fatalf("ResourceCatalog = %+v, want 2 concrete resources and 2 templates", allCatalog)
	}
	for _, r := range allCatalog.Resources {
		if r.URI != "test://doc-a" && r.URI != "test://doc-b" {
			t.Errorf("template leaked into resources: %+v", r)
		}
	}

	rules := []permission.Rule{
		{Action: permission.ActionMCPListResources, Resource: "*", Effect: permission.Allow, Layer: permission.LayerGlobal},
		{Action: permission.ActionMCPReadResource, Resource: "*", Effect: permission.Allow, Layer: permission.LayerGlobal},
	}
	gate := permission.NewGate(permission.Options{Config: permission.Config{Global: rules}, Logger: quietLogger()})
	rt := tool.NewRuntime(tool.Options{Gate: gate, Dynamic: dynamicBridge{manager: manager}})
	env := &tool.Env{SessionID: "ses_1", WorkspaceID: workspace.ID}

	advertised := map[string]bool{}
	for _, def := range rt.DefinitionsFor(workspace.ID) {
		advertised[def.Name] = true
	}
	if !advertised["mcp_list_resources"] || !advertised["mcp_read_resource"] {
		t.Fatalf("advertised MCP tools = %v, want both resource tools", advertised)
	}

	exec := func(name, input string) (*tool.Result, *tool.Failure) {
		return rt.Execute(ctx, env, tool.Call{ID: "c_" + name, Name: name, Input: json.RawMessage(input)})
	}
	res, failure := exec("mcp_list_resources", `{}`)
	if failure != nil {
		t.Fatalf("mcp_list_resources failed: %+v", failure)
	}
	var listed artemismcp.ResourceCatalog
	if err := json.Unmarshal(res.Metadata, &listed); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if len(listed.Resources) != 2 || len(listed.Templates) != 2 || !strings.Contains(res.Content[0].Text, "test://alpha-items/{id}") {
		t.Fatalf("listed catalog = %+v text=%q", listed, res.Content[0].Text)
	}

	single, failure := exec("mcp_list_resources", `{"server":"beta"}`)
	if failure != nil {
		t.Fatalf("single server list failed: %+v", failure)
	}
	var betaCatalog artemismcp.ResourceCatalog
	_ = json.Unmarshal(single.Metadata, &betaCatalog)
	if len(betaCatalog.Resources) != 1 || betaCatalog.Resources[0].Server != "beta" ||
		len(betaCatalog.Templates) != 1 || betaCatalog.Templates[0].Server != "beta" {
		t.Errorf("beta-only catalog = %+v", betaCatalog)
	}

	// Continue from discovery into the existing mcp_read_resource tool, both
	// for a concrete URI and for an expanded uriTemplate placeholder.
	read, failure := exec("mcp_read_resource", `{"server":"alpha","uri":"test://doc-a"}`)
	if failure != nil || !strings.Contains(read.Content[0].Text, "body of test://doc-a") {
		t.Fatalf("read concrete resource = %+v failure=%+v", read, failure)
	}
	expanded, failure := exec("mcp_read_resource", `{"server":"alpha","uri":"test://alpha-items/42"}`)
	if failure != nil || !strings.Contains(expanded.Content[0].Text, "expanded body for test://alpha-items/42") {
		t.Fatalf("read expanded template = %+v failure=%+v", expanded, failure)
	}
	if _, err := manager.ReadResource(ctx, workspace.ID, "alpha", "test://unadvertised"); !errors.Is(err, artemismcp.ErrUnknownResource) {
		t.Errorf("unadvertised non-template URI error = %v, want ErrUnknownResource", err)
	}

	// A single-server query for an unknown or disconnected server fails cleanly
	// at Run time after its per-server permission check.
	missingPlan, prepErr := artemismcp.NewListResourcesTool(workspace.ID, manager).Prepare(
		json.RawMessage(`{"server":"missing"}`), env)
	if prepErr != nil {
		t.Fatalf("Prepare missing server: %v", prepErr)
	}
	if len(missingPlan.Checks) != 1 || missingPlan.Checks[0].Resource != "missing" {
		t.Errorf("missing server checks = %+v", missingPlan.Checks)
	}
	if _, runErr := missingPlan.Run(ctx); runErr == nil {
		t.Fatal("missing server Run succeeded, want not-connected error")
	} else {
		var toolErr *tool.Error
		if !errors.As(runErr, &toolErr) || toolErr.Type != "mcp_server_not_ready" {
			t.Fatalf("missing server Run error = %v, want mcp_server_not_ready", runErr)
		}
	}

	// After disconnecting the manager, single-server discovery reports
	// not-connected and all-server discovery reports no ready server.
	manager.Close()
	afterClose := artemismcp.NewListResourcesTool(workspace.ID, manager)
	p, err := afterClose.Prepare(json.RawMessage(`{"server":"alpha"}`), env)
	if err != nil {
		t.Fatalf("Prepare after Close: %v", err)
	}
	if _, runErr := p.Run(ctx); runErr == nil {
		t.Fatal("after Close Run succeeded, want mcp_server_not_ready")
	}
	pAll, err := afterClose.Prepare(json.RawMessage(`{}`), env)
	if err != nil {
		t.Fatalf("Prepare all after Close: %v", err)
	}
	emptyRes, runErr := pAll.Run(ctx)
	if runErr != nil || !strings.Contains(emptyRes.Content[0].Text, "No MCP server is ready.") {
		t.Fatalf("all after Close = %+v err=%v", emptyRes, runErr)
	}
}
